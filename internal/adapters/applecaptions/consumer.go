// Package applecaptions provides an optional, volatile caption consumer for
// PCM already read by the host. It never opens an audio input or commits text.
package applecaptions

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/adapters/applespeech"
)

const (
	// MaxPendingSamples bounds the copied PCM waiting for Apple Speech. At
	// 16 kHz this is two seconds, including the block currently being retried.
	MaxPendingSamples = applespeech.NativeQueueSamples
	maxPendingBlocks  = 128
)

const (
	stateDormant uint32 = iota
	stateEligible
	stateStarting
	stateActive
	stateStopping
	stateStopped
)

var (
	ErrLocaleNotInstalled = errors.New("applecaptions: configured Apple Speech locale is not installed")
	ErrPendingOverflow    = errors.New("applecaptions: bounded PCM queue overflowed")
)

// StopReason records why one per-session consumer was retired. A stopped
// Consumer cannot be re-enabled; construct a new instance for a new session.
type StopReason uint32

const (
	Unknown StopReason = iota
	KeyReleased
	Disabled
	Canceled
	ObserverCleared
	Failure
)

type speechSink interface {
	TryWrite([]int16) error
	SetPartialHandler(func(stable, tentative string)) error
	Close() error
}

type localeProbe func(libraryPath string) ([]applespeech.Locale, error)
type speechOpen func(context.Context, applespeech.Config) (speechSink, error)
type consumerError struct{ err error }

// Consumer receives bounded copies from the host's existing PCM reader and
// forwards them to Apple Speech on its own worker. New does not inspect the
// native library or query model availability. SetEligible(true) gates it;
// the first subsequent nonempty Observe starts native setup.
//
// publish runs on Apple Speech's partial-result worker. It must return
// promptly and should only enqueue a volatile caption update. It must not
// write to an editor or history. Host integrations should close their
// SessionToken over this callback and reject updates for retired sessions.
type Consumer struct {
	slot        RecognizerSlot
	ctx         context.Context
	cancel      context.CancelFunc
	libraryPath string
	locale      string
	publish     func(stable, tentative string)
	probe       localeProbe
	open        speechOpen

	queue         chan []int16
	queuedSamples atomic.Int64
	state         atomic.Uint32
	reason        atomic.Uint32

	observeMu sync.RWMutex
	writeMu   sync.Mutex
	publishMu sync.Mutex
	published bool

	errState atomic.Pointer[consumerError]

	done     chan struct{}
	doneOnce sync.Once
	stopDone chan struct{}
}

// A host shares one native recognizer across its successive presses. A new
// press can already accept PCM while the previous recognizer is shutting down.
type RecognizerSlot struct{ busy chan struct{} }

func NewRecognizerSlot() RecognizerSlot { return RecognizerSlot{busy: make(chan struct{}, 1)} }

func (s RecognizerSlot) acquire(ctx context.Context) bool {
	if s.busy == nil {
		return true
	}
	select {
	case s.busy <- struct{}{}:
		return true
	default:
	}
	select {
	case s.busy <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s RecognizerSlot) release() {
	if s.busy != nil {
		<-s.busy
	}
}

// WaitIdle joins any retired press still closing its native handle.
func (s RecognizerSlot) WaitIdle(ctx context.Context) error {
	if !s.acquire(ctx) {
		return ctx.Err()
	}
	s.release()
	return nil
}

func (s RecognizerSlot) NewConsumer(ctx context.Context, path, locale string, publish func(string, string)) *Consumer {
	c := New(ctx, path, locale, publish)
	c.slot = s
	return c
}

// New creates a dormant per-session consumer. It does not load the speech
// library, inspect installed locales, open a recognizer, or capture a device.
// A nil parent context is treated as context.Background.
func New(parent context.Context, libraryPath, locale string, publish func(stable, tentative string)) *Consumer {
	return newConsumer(parent, libraryPath, locale, publish, applespeech.SupportedLocales, func(ctx context.Context, cfg applespeech.Config) (speechSink, error) {
		return applespeech.Open(ctx, cfg)
	})
}

func newConsumer(parent context.Context, libraryPath, locale string, publish func(stable, tentative string), probe localeProbe, open speechOpen) *Consumer {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &Consumer{
		ctx:         ctx,
		cancel:      cancel,
		libraryPath: libraryPath,
		locale:      locale,
		publish:     publish,
		probe:       probe,
		open:        open,
		queue:       make(chan []int16, maxPendingBlocks),
		done:        make(chan struct{}),
		stopDone:    make(chan struct{}),
	}
}

// SetEligible(true) arms this session without doing native work. False before
// the first true is a no-op for initial/default UI state. False after arming
// permanently stops the consumer with Disabled.
func (c *Consumer) SetEligible(eligible bool) {
	if c == nil {
		return
	}
	if eligible {
		if c.ctx.Err() != nil {
			c.Stop(Canceled)
			return
		}
		c.state.CompareAndSwap(stateDormant, stateEligible)
		return
	}
	if c.state.Load() != stateDormant {
		c.Stop(Disabled)
	}
}

// Observe copies one borrowed source PCM block into a bounded nonblocking
// queue. It never waits for Apple Speech, native setup, or disk/network I/O.
// The source's main sink remains independent if this sidecar drops itself.
func (c *Consumer) Observe(pcm []int16, _ time.Time) {
	if c == nil || len(pcm) == 0 || !c.observeMu.TryRLock() {
		return
	}
	state := c.state.Load()
	if state != stateEligible && state != stateStarting && state != stateActive {
		c.observeMu.RUnlock()
		return
	}
	if len(pcm) > applespeech.MaxBlockSamples {
		c.observeMu.RUnlock()
		c.failFromObserver(fmt.Errorf("%w: block has %d samples", applespeech.ErrBlockTooLarge, len(pcm)))
		return
	}
	if state == stateEligible && c.state.CompareAndSwap(stateEligible, stateStarting) {
		state = stateStarting
		go c.run()
	}
	if state != stateStarting && state != stateActive {
		c.observeMu.RUnlock()
		return
	}
	if c.ctx.Err() != nil {
		c.observeMu.RUnlock()
		c.stopFromObserver(Canceled, nil)
		return
	}
	owned := append([]int16(nil), pcm...)
	pending := c.queuedSamples.Add(int64(len(owned)))
	if pending > MaxPendingSamples {
		c.queuedSamples.Add(-int64(len(owned)))
		c.observeMu.RUnlock()
		c.failFromObserver(ErrPendingOverflow)
		return
	}
	select {
	case c.queue <- owned:
		c.observeMu.RUnlock()
	default:
		c.queuedSamples.Add(-int64(len(owned)))
		c.observeMu.RUnlock()
		c.failFromObserver(ErrPendingOverflow)
	}
}

// Clear marks that the PCM observer's upstream worker has exited. Runtime calls
// Clear for EOF, cancellation, and source failure, so this does not identify
// which one occurred. The host must call Stop(KeyReleased) at physical release
// and Stop(Disabled) when focus/eligibility is revoked before that point.
func (c *Consumer) Clear() { c.Stop(ObserverCleared) }

// Stop retires the consumer and prevents queued blocks from being written.
// It waits only for a currently executing TryWrite, whose public contract is
// nonblocking; it does not wait for native teardown. Call Wait to join cleanup.
func (c *Consumer) Stop(reason StopReason) {
	if c == nil {
		return
	}
	if reason == Unknown {
		reason = Canceled
	}
	previous, started := c.beginStop(reason)
	if started {
		c.finishStop(previous)
		return
	}
	<-c.stopDone
}

func (c *Consumer) beginStop(reason StopReason) (uint32, bool) {
	for {
		previous := c.state.Load()
		if previous == stateStopping || previous == stateStopped {
			return previous, false
		}
		if !c.state.CompareAndSwap(previous, stateStopping) {
			continue
		}
		c.reason.CompareAndSwap(uint32(Unknown), uint32(reason))
		c.cancel()
		return previous, true
	}
}

func (c *Consumer) finishStop(previous uint32) {
	// Close admission before joining any already admitted bounded copy. Observe
	// uses TryRLock, so callbacks never wait for this shutdown path.
	c.observeMu.Lock()
	c.writeMu.Lock()
	c.writeMu.Unlock()
	c.observeMu.Unlock()

	// Physical key release ends capture, but the last volatile partial may
	// still be the only useful text to show while the owning session drains.
	// The host retires that token-scoped draft when the session ends. Revocation,
	// cancellation, observer clear, and failure still publish an immediate clear.
	if StopReason(c.reason.Load()) != KeyReleased {
		c.clearPublished()
	}

	if previous == stateDormant || previous == stateEligible {
		c.closeDone()
	}
	c.state.Store(stateStopped)
	close(c.stopDone)
}

// Wait waits for native cleanup and queue release. If ctx expires while Close
// reports ErrCleanupPending, the worker retains the sink and keeps retrying.
func (c *Consumer) Wait(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if ctx == nil {
		return errors.New("applecaptions: nil wait context")
	}
	if c.ctx.Err() != nil {
		c.Stop(Canceled)
	}
	select {
	case <-c.done:
		return c.Err()
	default:
	}
	select {
	case <-c.done:
		return c.Err()
	case <-c.ctx.Done():
		c.Stop(Canceled)
		select {
		case <-c.done:
			return c.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Err returns the first setup, feed, or cleanup error, if any.
func (c *Consumer) Err() error {
	if c == nil {
		return nil
	}
	current := c.errState.Load()
	if current == nil {
		return nil
	}
	return current.err
}

func (c *Consumer) Reason() StopReason {
	if c == nil {
		return Unknown
	}
	return StopReason(c.reason.Load())
}

// Done closes only after the consumer worker and any opened native handle have
// finished teardown. Model-unavailable errors close Done immediately because
// no recognizer handle was opened; pending native cleanup keeps it open.
func (c *Consumer) Done() <-chan struct{} {
	if c == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return c.done
}

func (c *Consumer) run() {
	var sink speechSink
	acquired := false
	defer func() {
		c.discardQueue()
		if sink != nil {
			c.closeSink(sink)
		}
		if acquired {
			c.slot.release()
		}
		c.closeDone()
	}()
	acquired = c.slot.acquire(c.ctx)
	if c.ctx.Err() != nil {
		c.Stop(Canceled)
		return
	}
	locales, err := c.probe(c.libraryPath)
	if err != nil {
		if c.ctx.Err() != nil {
			c.Stop(Canceled)
			return
		}
		c.fail(fmt.Errorf("applecaptions: query installed locales: %w", err))
		return
	}
	installed := false
	for _, item := range locales {
		if item.Identifier == c.locale && item.Installed {
			installed = true
			break
		}
	}
	if !installed {
		if c.ctx.Err() != nil {
			c.Stop(Canceled)
			return
		}
		c.fail(ErrLocaleNotInstalled)
		return
	}
	if c.ctx.Err() != nil {
		c.Stop(Canceled)
		return
	}

	opened, openErr := c.open(c.ctx, applespeech.Config{
		LibraryPath:    c.libraryPath,
		Locale:         c.locale,
		SampleRate:     applespeech.RequiredSampleRate,
		EnablePartials: true,
		InstallAssets:  false,
	})
	sink = opened
	if openErr != nil {
		if c.ctx.Err() != nil {
			c.Stop(Canceled)
			return
		}
		c.fail(fmt.Errorf("applecaptions: open recognizer: %w", openErr))
		return
	}
	if sink == nil {
		c.fail(errors.New("applecaptions: open recognizer returned a nil sink"))
		return
	}
	if c.ctx.Err() != nil {
		c.Stop(Canceled)
		return
	}
	if err := sink.SetPartialHandler(c.publishPartial); err != nil {
		if c.ctx.Err() != nil || c.state.Load() != stateStarting {
			c.Stop(Canceled)
			return
		}
		c.fail(fmt.Errorf("applecaptions: subscribe to partial results: %w", err))
		return
	}
	if !c.state.CompareAndSwap(stateStarting, stateActive) {
		return
	}

	for {
		select {
		case <-c.ctx.Done():
			c.Stop(Canceled)
			return
		case block := <-c.queue:
			if c.state.Load() != stateActive {
				c.queuedSamples.Add(-int64(len(block)))
				continue
			}
			if err := c.write(sink, block); err != nil {
				if c.ctx.Err() != nil || c.state.Load() != stateActive {
					c.Stop(Canceled)
					return
				}
				c.fail(fmt.Errorf("applecaptions: feed recognizer: %w", err))
				return
			}
			c.queuedSamples.Add(-int64(len(block)))
		}
	}
}

func (c *Consumer) write(sink speechSink, block []int16) error {
	for {
		c.writeMu.Lock()
		if c.state.Load() != stateActive || c.ctx.Err() != nil {
			c.writeMu.Unlock()
			return context.Canceled
		}
		err := sink.TryWrite(block)
		c.writeMu.Unlock()
		if err == nil {
			return nil
		}
		if !errors.Is(err, applespeech.ErrQueueFull) {
			return err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return context.Canceled
		case <-timer.C:
		}
	}
}

func (c *Consumer) publishPartial(stable, tentative string) {
	if c.publish == nil {
		return
	}
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	if c.state.Load() != stateActive || c.ctx.Err() != nil {
		return
	}
	c.publish(stable, tentative)
	if stable != "" || tentative != "" {
		c.published = true
	}
}

// clearPublished serializes the tombstone behind any in-flight update. After
// it returns, publishPartial can no longer invoke the callback for this token.
func (c *Consumer) clearPublished() {
	if c.publish == nil {
		return
	}
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	if c.published {
		c.publish("", "")
		c.published = false
	}
}

func (c *Consumer) fail(err error) {
	previous, started := c.beginStop(Failure)
	if !started {
		return
	}
	if err != nil {
		c.recordError(err)
	}
	c.finishStop(previous)
}

// failFromObserver hands exceptional shutdown to a goroutine so even the
// overflow path never waits for a callback, native writer, or teardown.
func (c *Consumer) failFromObserver(err error) {
	c.stopFromObserver(Failure, err)
}

func (c *Consumer) stopFromObserver(reason StopReason, err error) {
	previous, started := c.beginStop(reason)
	if started {
		c.recordError(err)
		go c.finishStop(previous)
	}
}

func (c *Consumer) closeSink(sink speechSink) {
	for {
		err := sink.Close()
		if err == nil {
			return
		}
		if errors.Is(err, applespeech.ErrCleanupPending) {
			timer := time.NewTimer(100 * time.Millisecond)
			<-timer.C
			continue
		}
		c.recordError(fmt.Errorf("applecaptions: close recognizer: %w", err))
		return
	}
}

func (c *Consumer) recordError(err error) {
	if err == nil {
		return
	}
	c.errState.CompareAndSwap(nil, &consumerError{err: err})
}

func (c *Consumer) discardQueue() {
	for {
		select {
		case block := <-c.queue:
			c.queuedSamples.Add(-int64(len(block)))
		default:
			return
		}
	}
}

func (c *Consumer) closeDone() { c.doneOnce.Do(func() { close(c.done) }) }
