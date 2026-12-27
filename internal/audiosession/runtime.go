// [INPUT] Token-scoped resources and Core gate effects.
// [OUTPUT] Parallel capture and sink initialization with separate stop and drain budgets.
// [POS] Cancellable session I/O and resource cleanup.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
// Package audiosession executes the bridge's audio effects. Core remains the
// only voice state machine; this package owns cancellable I/O and its resources.
package audiosession

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/bridge"
)

// Source must permit Stop concurrently with Read. Stop requests a normal end;
// Read returns io.EOF only after the source's verified tail boundary. Read and
// Stop must respond to cancellation. Close owns native callback quiescence and
// must retain anything still live when it returns an error.
// An optional Err() error method reports asynchronous transport faults without
// starting capture or blocking; Runtime checks it around receiver preparation.
type Source interface {
	Read(context.Context, []int16) (int, error)
	Stop(context.Context) error
	Close() error
}

type Sink interface {
	TryWrite([]int16) error
	Drain(context.Context) error
	Close() error
}

// SessionSink defers expensive consumer preparation until a physical session.
// The source can already be armed without retaining a recognizer while idle.
type SessionSink interface{ StartSession(context.Context) error }

// TranscriptSink reports only completed output. Delivery belongs to the host,
// which must reject a result for a cancelled or retired SessionToken.
type TranscriptSink interface{ Transcript() (string, bool, error) }

type Transcript struct {
	Token bridge.SessionToken
	Text  string
}

// PCMObserver is an optional, bounded, in-process display tap. Calls are
// serialized on the existing PCM worker, outside Runtime.mu. Observe must not
// modify or retain its borrowed slice, block, do I/O, or dispatch to the UI.
// A bounded analysis window may own a copy; no sample history is persisted.
// Clear runs before drain and on every worker exit. It is idempotent.
// This tap neither owns the source nor acknowledges delivery to a receiver.
type PCMObserver interface {
	Observe([]int16, time.Time)
	Clear()
}

type Resources struct {
	// Direct capture publishes readiness on first source PCM. Delivery still
	// waits for both the token gate and successful sink initialization.
	ReadyOnPCM bool
	// Optional first source fault while the startup FIFO is full.
	SourceFault <-chan error
	// Bounded sink handshake that can stall the FIFO after Stop has returned.
	OpenTimeout time.Duration
	Source      Source
	Sink        Sink
	SampleRate  int
	Observer    PCMObserver
	// RetainRecording transfers source PCM to the host at normal completion.
	// The reader shares its bounded buffer with early receiver-stop recovery.
	RetainRecording bool
	// LongHistoryAudio opts explicitly retained recordings into a 40 MiB PCM
	// history limit. It has no effect unless RetainRecording is also true.
	// The default false keeps short recovery and relay captures at 16 MiB.
	LongHistoryAudio bool
	// DrainTimeout optionally extends the sink-finalization phase for adapters
	// whose documented finish operation may wait beyond the ordinary tail
	// deadline. Zero keeps the shared default. It does not extend Source.Stop.
	DrainTimeout time.Duration
	// WaitReceiver is supplied by an external-consumer adapter. It must verify
	// the session's exact input route and active consumer, not merely that a
	// shortcut was sent. Nil is for routes requiring no external readiness.
	// It runs before SourcePrepared and PCM delivery. Source.Read may already be
	// staging bounded PCM, but no output is delivered until Core opens the gate.
	// A recoverable receiver may signal ErrReceiverTransition on an unaccepted
	// block. The same check then runs under the original readiness deadline,
	// while Source.Read continues. It must honor cancellation in both phases.
	WaitReceiver func(context.Context) error
	// WatchReceiver runs for the rest of the session after WaitReceiver succeeds.
	// It should return a non-nil error when the verified receiver stops matching
	// this session. Returning nil before ctx is canceled is an error. Runtime
	// cancels and joins the watcher before closing Source or Sink.
	WatchReceiver func(context.Context) error
	// RecoverableReceiverStop is an opt-in classifier for a confirmed external
	// receiver stop. Runtime calls it only for WatchReceiver and Sink.TryWrite
	// errors. It must be safe for concurrent calls and return promptly. When it
	// accepts an error during capture, Runtime stops writing to Sink, reports one
	// ReceiverStopped event, and keeps reading Source until the physical stop
	// request and its EOF boundary. Nil preserves the ordinary fail-fast path.
	RecoverableReceiverStop func(error) bool

	// Optional in-memory snapshots from adapters for the terminal receipt.
	SourceMetrics    func() SourceMetrics
	ReceiverTimeline func() ReceiverTimeline
}

// Prepare may return partial resources with an error. Their ownership always
// transfers to Runtime, including when native preparation ignores cancellation.
type Prepare func(context.Context, bridge.SessionToken) (Resources, error)

type Completion struct {
	Event         bridge.Event
	Transcript    *Transcript
	Err           error
	CleanupFailed bool
	// SourceFinished is set at a verified Stop/EOF boundary, independently
	// of receiver success, retained samples or a provider transcript.
	SourceFinished bool
	// SourcePCMRead is true after this session's Source returned at least one
	// nonempty PCM block. It does not imply that the Sink accepted the block or
	// that a target consumed it.
	SourcePCMRead bool
	// PCMReceipt is a fixed numeric snapshot at the session's terminal event.
	// It records source frames returned and sink frames whose TryWrite succeeded;
	// it does not mean the target consumed the audio or produced text.
	PCMReceipt PCMReceipt
	// ReceiverPCM is present on a terminal SourceFailed completion for an
	// opted-in, confirmed receiver stop. Only complete samples are eligible for
	// interrupted-utterance recovery. The host must match Token and its current
	// draining session before using them.
	ReceiverPCM *ReceiverPCM
	// Recording is source PCM explicitly retained for local history. A terminal
	// source failure may carry a bounded prefix with SourceIncomplete status.
	// On failure after an early receiver stop only Recording may carry the
	// prefix. ReceiverPCM still reports the status to interrupted recovery.
	Recording *ReceiverPCM
}

// PCMReceipt contains only fixed per-session counter snapshots. On failed
// sessions, counts are the confirmed lower bounds captured at termination;
// Cutoff marks that the terminal row may omit late or partially accepted work.
// SourceEOF separately reports whether the source returned EOF. A drained
// receipt is exact through source EOF and successful sink drain.
type PCMReceipt struct {
	SampleRate    int
	SourceSamples uint64
	SourceEOF     bool
	SinkSamples   uint64
	Cutoff        bool

	// SourceStopRequested records whether Runtime accepted StopSourceEffect
	// before claiming this result.
	SourceStopRequested bool
	// ReceiverStoppedEarly is latched at the first confirmed receiver stop and
	// remains true on the final completion after physical release.
	ReceiverStoppedEarly bool
	AdmittedAt           time.Time
	HeldFor              time.Duration
	LongestQuietSamples  uint64
	SourceMetrics        SourceMetrics
	ReceiverTimeline     ReceiverTimeline
}

// SourceMetrics counts decoded frames and callback timing when the adapter
// can distinguish those from frames read through the source interface.
type SourceMetrics struct {
	Known             bool
	ConnectionID      uint64
	StreamID          uint64
	Packets           uint64
	DecodedSamples    uint64
	FirstPacketAt     time.Time
	LastPacketAt      time.Time
	StreamStoppedAt   time.Time
	SyncCount         uint64
	FirstSyncSequence uint16
	LastSyncSequence  uint16
	StreamStartedAt   time.Time
	MaxPacketInterval time.Duration
}

type ReceiverTimeline struct {
	FirstReady, FirstFalse, TransientRecovered, SustainedStop time.Time
}

var (
	// ErrReceiverTransition means this PCM block was not accepted while the
	// same receiver was rebuilding its input. Reuse its readiness check once.
	ErrReceiverTransition    = errors.New("audiosession: receiver input is transitioning")
	ErrClosed                = errors.New("audiosession: runtime is closed")
	ErrResourceBusy          = errors.New("audiosession: previous resources are still owned")
	ErrCleanupPending        = errors.New("audiosession: cleanup has not completed")
	errReceiverWatchReturned = errors.New("audiosession: receiver watcher returned before cancellation")
)

const resourceID = "audio-stream"

const receiverWaitBudget = 2 * time.Second

// Runtime starts no goroutine until PrepareSource. The two-slot completion
// channel carries control events only. A consumer must process these on the
// Core's owner thread; it must not block PCM callbacks on that thread.
type Runtime struct {
	mu          sync.Mutex
	prepare     Prepare
	completions chan Completion
	ctx         context.Context
	cancel      context.CancelFunc
	active      *resource
	pending     *resource // One next request while successful disposal finishes.
	lastSession uint64
	closed      bool
}

type resource struct {
	token                bridge.SessionToken
	admittedAt           time.Time
	releasedAt           time.Time
	longestQuietSamples  atomic.Uint64
	ctx                  context.Context
	cancel               context.CancelFunc
	gate                 chan struct{}
	ready                chan struct{}
	done                 chan struct{}
	resources            Resources // Immutable until the Read/Stop tasks have finished.
	gateOpened           bool
	stopStarted          bool
	stopDone             chan struct{}
	stopCtx              context.Context
	stopCancel           context.CancelFunc
	stopWatch            func() bool
	sourceEOF            bool
	stopReturned         bool
	sinkOpeningUntil     time.Time
	receiverStopEOFReady bool
	tailSamples          int
	pcmRate              int
	sourceSamples        atomic.Uint64
	sinkSamples          atomic.Uint64
	cause                error
	terminalSent         bool // Protected by Runtime.mu; arbitrates Core terminal events.
	finished             bool
	cleanupErr           error
	inputLevel           InputLevel // Protected by Runtime.mu; never contains PCM.
	// Runtime.mu serializes the phase and its error; the PCM writer reads the
	// phase atomically so mutually exclusive receiver-stop states stay coupled.
	receiverStopState atomic.Int32
	receiverStopErr   error
	receiverPCM       *pcmHistory
	sinkWriteMu       sync.RWMutex
	completionMu      sync.Mutex
	sinkWriteCtx      context.Context
	sinkWriteCancel   context.CancelFunc
}

type receiverStopPhase int32

const (
	receiverStopNone = iota
	receiverStoppedWhileHeld
	receiverStopConfirmedAtDrain
	receiverStopFinishingAtDrain
)

type receiverWatch struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (w *receiverWatch) cancelAndWait() {
	if w == nil {
		return
	}
	w.cancel()
	<-w.done
}

func New(prepare Prepare) (*Runtime, error) {
	if prepare == nil {
		return nil, errors.New("audiosession: prepare factory is required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Runtime{prepare: prepare, completions: make(chan Completion, 2), ctx: ctx, cancel: cancel}, nil
}

func (r *Runtime) Completions() <-chan Completion { return r.completions }

// Owns checks that a delayed cleanup failure still belongs to this runtime.
func (r *Runtime) Owns(token bridge.SessionToken) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil && r.active.token == token
}

// OwnedByOther includes cancelled resources until Close actually succeeds.
// The host checks before desktop preflight. Prepare repeats the check under mu.
func (r *Runtime) OwnedByOther(device bridge.Device) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil && r.active.token.Device() != device
}

// Prepare reports whether this call admitted a new session. Hosts can bind
// per-press resources to that decision without duplicating Runtime's token state.
func (r *Runtime) Prepare(token bridge.SessionToken) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false, ErrClosed
	}
	if token.ID() == 0 || token.Device().Generation() == 0 {
		return false, errors.New("audiosession: invalid session token")
	}
	if token.ID() <= r.lastSession {
		return false, nil // A repeated/retired Core effect cannot reopen resources.
	}
	if r.active != nil && (r.active.token.Device() != token.Device() || r.active.ctx.Err() == nil || r.active.cleanupErr != nil || r.pending != nil) {
		return false, errors.Join(ErrResourceBusy, r.active.cleanupErr)
	}
	ctx, cancel := context.WithCancel(r.ctx)
	s := &resource{token: token, admittedAt: time.Now(), ctx: ctx, cancel: cancel, gate: make(chan struct{}), ready: make(chan struct{}), done: make(chan struct{})}
	r.lastSession = token.ID()
	if r.active != nil {
		r.pending = s
		return true, nil
	}
	r.active = s
	go r.run(s)
	return true, nil
}

// Submit only accepts control requests; it never waits for native Open, Read,
// Stop, Drain or Close. Success means accepted, not completed or recognized.
func (r *Runtime) Submit(effect bridge.Effect) error {
	if e, ok := effect.(bridge.PrepareSourceEffect); ok {
		_, err := r.Prepare(e.Token)
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch e := effect.(type) {
	case bridge.OpenGateEffect:
		if s := r.match(e.Token); s != nil && !s.finished && !s.gateOpened && s.ctx.Err() == nil {
			s.gateOpened = true
			close(s.gate)
		}
	case bridge.StopSourceEffect:
		if s := r.match(e.Token); s != nil && !s.finished && !s.stopStarted && s.ctx.Err() == nil {
			s.stopStarted = true
			s.releasedAt = time.Now()
			s.stopDone = make(chan struct{})
			r.armStopDeadlineLocked(s, 2*time.Second)
			go r.stop(s)
		}
	case bridge.CloseGateEffect:
		if s := r.match(e.Token); s != nil {
			s.cancel()
			if r.pending == s {
				r.cancelPendingLocked()
			}
		}
	case bridge.DisposeResourceEffect:
		if s := r.match(e.Token); s != nil && e.ResourceID == resourceID {
			s.cancel()
			if r.pending == s {
				r.cancelPendingLocked()
				return nil
			}
			if s.finished && s.cleanupErr != nil {
				r.retryCleanupLocked(s)
			}
		}
	default:
		return fmt.Errorf("audiosession: unsupported effect %T", effect)
	}
	return nil
}

func (r *Runtime) match(token bridge.SessionToken) *resource {
	if r.active != nil && r.active.token == token {
		return r.active
	}
	if r.pending != nil && r.pending.token == token {
		return r.pending
	}
	return nil
}

func (r *Runtime) cancelPendingLocked() *resource {
	s := r.pending
	if s != nil {
		s.cancel()
		s.finished = true
		close(s.done)
		r.pending = nil
	}
	return s
}

func (r *Runtime) fail(s *resource, err error) {
	r.mu.Lock()
	if !s.finished && !s.terminalSent && s.receiverStopState.Load() != receiverStopFinishingAtDrain && s.ctx.Err() == nil && s.cause == nil {
		s.cause = err
		s.cancel()
	}
	completion, claimed := r.claimFailureLocked(s)
	r.mu.Unlock()
	if claimed {
		r.emitResource(s, completion)
	}
}

// confirmReceiverStop classifies a receiver error without holding a runtime or
// sink lock while invoking adapter code. A confirmed recovery cancels only the
// sink-write context; source capture and the session gate remain alive until
// physical Stop/EOF. The returned bool is also true for a duplicate error
// arriving after this session already entered recovery.
func (r *Runtime) confirmReceiverStop(s *resource, err error) bool {
	if s == nil {
		return false
	}
	if s.receiverStopState.Load() != receiverStopNone {
		return true
	}
	classifier := s.resources.RecoverableReceiverStop
	if classifier == nil || err == nil || !classifier(err) {
		return s.receiverStopState.Load() == receiverStoppedWhileHeld
	}

	// Serializing terminal and early emissions guarantees that the
	// receiver_stopped event cannot appear after SourceFailed for this token.
	s.completionMu.Lock()
	completion, newlyConfirmed, active := r.confirmReceiverStopLocked(s, err)
	if newlyConfirmed {
		// Cancel backpressure retries before waiting for an in-flight writer.
		// The source reader never takes this lock and continues into its bounded
		// FIFO while the sink worker winds down.
		if s.sinkWriteCancel != nil {
			s.sinkWriteCancel()
		}
		if completion.Event == nil {
			// A late observer result is held until Drain decides whether the
			// target accepted the complete source. It is not a second early event.
			s.completionMu.Unlock()
			return active
		}
		s.sinkWriteMu.Lock()
		s.sinkWriteMu.Unlock()
		r.emit(completion)
	}
	s.completionMu.Unlock()
	return active
}

// confirmReceiverStopLocked publishes the one nonterminal event only if Core
// has not already requested physical stop. Runtime.mu is the linearization
// point shared with Submit(StopSourceEffect).
func (r *Runtime) confirmReceiverStopLocked(s *resource, err error) (Completion, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.receiverStopState.Load() != receiverStopNone {
		return Completion{}, false, true
	}
	if s.finished || s.terminalSent || s.ctx.Err() != nil || !s.gateOpened {
		return Completion{}, false, false
	}
	if s.stopStarted || s.sourceEOF {
		s.receiverStopErr = err
		s.receiverStopState.Store(receiverStopConfirmedAtDrain)
		return Completion{}, true, true
	}
	s.receiverStopErr = err
	s.receiverStopState.Store(receiverStoppedWhileHeld)
	receipt := pcmReceiptLocked(s, true)
	return Completion{
		Event: bridge.ReceiverStopped(s.token), Err: err,
		SourcePCMRead: receipt.SourceSamples > 0, PCMReceipt: receipt,
	}, true, true
}

func (r *Runtime) emitResource(s *resource, completion Completion) {
	s.completionMu.Lock()
	r.emit(completion)
	s.completionMu.Unlock()
}

// claimFailureLocked is the single arbiter for terminal SourceFailed events.
// Resource cleanup faults remain a separate CleanupFailed completion.
func (r *Runtime) claimFailureLocked(s *resource) (Completion, bool) {
	if s.finished || s.terminalSent || s.receiverStopState.Load() == receiverStopFinishingAtDrain || s.cause == nil {
		return Completion{}, false
	}
	s.terminalSent = true
	r.stopDeadlineLocked(s)
	receipt := pcmReceiptLocked(s, true)
	completion := Completion{
		Event: bridge.SourceFailed(s.token), Err: s.cause,
		SourcePCMRead: receipt.SourceSamples > 0, PCMReceipt: receipt,
	}
	complete := s.stopStarted && s.stopReturned && s.sourceEOF
	if s.receiverStopState.Load() == receiverStoppedWhileHeld {
		completion.Err = errors.Join(s.receiverStopErr, s.cause)
		if s.resources.RetainRecording {
			prefix := s.receiverPCM.takeForHistory(s.token, s.pcmRate, false)
			completion.ReceiverPCM = &ReceiverPCM{Token: prefix.Token, SampleRate: prefix.SampleRate, Status: prefix.Status}
			if len(prefix.Samples) > 0 {
				completion.Recording = prefix
			}
		} else {
			completion.ReceiverPCM = s.receiverPCM.take(s.token, s.pcmRate, false)
		}
	} else if s.resources.RetainRecording {
		completion.Recording = s.receiverPCM.takeForHistory(s.token, s.pcmRate, complete)
	}
	return completion, true
}

func pcmReceiptLocked(s *resource, cutoff bool) PCMReceipt {
	receipt := PCMReceipt{
		SampleRate:           s.pcmRate,
		SourceSamples:        s.sourceSamples.Load(),
		SourceEOF:            s.sourceEOF,
		SinkSamples:          s.sinkSamples.Load(),
		Cutoff:               cutoff,
		SourceStopRequested:  s.stopStarted,
		ReceiverStoppedEarly: s.receiverStopState.Load() == receiverStoppedWhileHeld,
		AdmittedAt:           s.admittedAt,
		LongestQuietSamples:  s.longestQuietSamples.Load(),
	}
	if !s.releasedAt.IsZero() {
		receipt.HeldFor = s.releasedAt.Sub(s.admittedAt)
	}
	if s.resources.SourceMetrics != nil {
		receipt.SourceMetrics = s.resources.SourceMetrics()
	}
	if s.resources.ReceiverTimeline != nil {
		receipt.ReceiverTimeline = s.resources.ReceiverTimeline()
	}
	return receipt
}

func (r *Runtime) stopDeadlineLocked(s *resource) {
	if s.stopWatch != nil {
		s.stopWatch()
		s.stopWatch = nil
	}
	if s.stopCancel != nil {
		s.stopCancel()
		s.stopCancel = nil
	}
}

func (r *Runtime) startReceiverWatch(s *resource, watch func(context.Context) error) *receiverWatch {
	if watch == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	watcher := &receiverWatch{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(watcher.done)
		err := watch(ctx)
		// Native metadata calls can return after the session has already been
		// canceled. Such a late result belongs to this retired session only.
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errReceiverWatchReturned
		}
		staged := atStage("receiver_watch", err)
		if r.confirmReceiverStop(s, staged) {
			return
		}
		r.fail(s, staged)
	}()
	return watcher
}

func (r *Runtime) emit(c Completion) {
	select {
	case r.completions <- c:
	case <-r.ctx.Done(): // Cleanup never depends on a quitting UI consumer.
	}
}

func (r *Runtime) stop(s *resource) {
	defer close(s.stopDone)
	select {
	case <-s.ready:
	case <-s.ctx.Done():
		return
	}
	if s.ctx.Err() != nil || s.resources.Source == nil {
		return
	}
	if err := s.resources.Source.Stop(s.stopCtx); err != nil {
		if s.ctx.Err() == nil {
			r.fail(s, atStage("source_stop", err))
		}
		return
	}
	r.mu.Lock()
	s.stopReturned = true
	if !s.sourceEOF && s.stopCtx.Err() == nil && time.Until(s.sinkOpeningUntil) > 0 {
		// Stop has completed. A full startup FIFO cannot read EOF until the
		// sink is open. Preserve the native Stop budget and the separate Drain budget.
		r.armStopDeadlineLocked(s, time.Until(s.sinkOpeningUntil)+2*time.Second)
	}
	var completion Completion
	var claimed bool
	if s.receiverStopState.Load() == receiverStoppedWhileHeld {
		completion, claimed = r.advanceReceiverStopLocked(s)
	} else {
		completion, claimed = r.advanceStopDeadlineLocked(s)
	}
	r.mu.Unlock()
	if claimed {
		r.emitResource(s, completion)
	}
}

// Each deadline belongs to one I/O phase. A retired timer must never fail the
// following phase, including when its callback was already queued.
func (r *Runtime) armStopDeadlineLocked(s *resource, budget time.Duration) {
	if s.stopWatch != nil {
		s.stopWatch()
	}
	if s.stopCancel != nil {
		s.stopCancel()
	}
	ctx, cancel := context.WithTimeout(s.ctx, budget)
	s.stopCtx, s.stopCancel = ctx, cancel
	s.stopWatch = context.AfterFunc(ctx, func() {
		r.mu.Lock()
		var completion Completion
		claimed := false
		if s.stopCtx == ctx && errors.Is(ctx.Err(), context.DeadlineExceeded) && !s.finished && !s.terminalSent && s.ctx.Err() == nil && s.cause == nil {
			s.cause = atStage("stop_deadline", context.DeadlineExceeded)
			s.cancel()
			completion, claimed = r.claimFailureLocked(s)
		}
		r.mu.Unlock()
		if claimed {
			r.emitResource(s, completion)
		}
	})
}

func (r *Runtime) sourceReachedEOF(s *resource, queued int) {
	r.mu.Lock()
	s.sourceEOF = true
	// The copy worker can have one block outside the FIFO. The sink's accepted
	// buffers and finalization remain covered by the existing I/O allowance.
	s.tailSamples = queued + s.resources.SampleRate/50
	var completion Completion
	var claimed bool
	if s.receiverStopState.Load() == receiverStoppedWhileHeld {
		completion, claimed = r.advanceReceiverStopLocked(s)
	} else {
		completion, claimed = r.advanceStopDeadlineLocked(s)
	}
	r.mu.Unlock()
	if claimed {
		r.emitResource(s, completion)
	}
}

// advanceReceiverStopLocked records the source's successful stop/EOF boundary
// before retiring its deadline. The source buffer may still be moving through
// the in-memory stage, so completion is emitted later by drainEOF.
func (r *Runtime) advanceReceiverStopLocked(s *resource) (Completion, bool) {
	if !s.sourceEOF || !s.stopReturned || s.ctx.Err() != nil || !s.stopStarted {
		return Completion{}, false
	}
	if err := s.stopCtx.Err(); err != nil {
		if s.cause == nil {
			s.cause = atStage("stop_deadline", err)
			s.cancel()
		}
		return r.claimFailureLocked(s)
	}
	s.receiverStopEOFReady = true
	r.stopDeadlineLocked(s)
	return Completion{}, false
}

func (r *Runtime) advanceStopDeadlineLocked(s *resource) (Completion, bool) {
	if !s.sourceEOF || !s.stopReturned || s.ctx.Err() != nil {
		return Completion{}, false
	}
	if err := s.stopCtx.Err(); err != nil {
		if s.cause == nil {
			s.cause = err
			s.cancel()
		}
		return r.claimFailureLocked(s)
	}
	playout := time.Duration(s.tailSamples) * time.Second / time.Duration(s.resources.SampleRate)
	drainTimeout := s.resources.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = 2 * time.Second
	}
	r.armStopDeadlineLocked(s, playout+drainTimeout)
	return Completion{}, false
}

func (r *Runtime) run(s *resource) {
	resources, err := r.prepare(s.ctx, s.token)
	validPCM := err == nil && resources.Source != nil && resources.Sink != nil &&
		(resources.SampleRate == 8000 || resources.SampleRate == 16000)
	s.resources = resources
	if validPCM {
		s.pcmRate = resources.SampleRate
		if resources.RecoverableReceiverStop != nil || resources.RetainRecording {
			s.receiverPCM = newPCMHistory(resources.RetainRecording, resources.LongHistoryAudio)
		}
		if resources.RecoverableReceiverStop != nil {
			s.sinkWriteCtx, s.sinkWriteCancel = context.WithCancel(s.ctx)
		}
	}
	if validPCM && resources.OpenTimeout > 0 {
		r.mu.Lock()
		s.sinkOpeningUntil = time.Now().Add(resources.OpenTimeout)
		r.mu.Unlock()
	}
	close(s.ready)
	if err == nil && !validPCM {
		err = errors.New("audiosession: incomplete resources or unsupported PCM format")
	}
	err = atStage("prepare", err)
	if s.ctx.Err() == nil && err == nil {
		// The resources now belong to Runtime and have a valid negotiated PCM
		// format. Consume an armed source before sink setup or receiver readiness
		// can leave its bounded producer queue idle; the reader can only stage.
		err = atStage("source_ready", sourceHealth(resources.Source))
	}
	var reader *startupReader
	if s.ctx.Err() == nil && err == nil {
		reader = newStartupReader(r, s)
		reader.start()
	}
	if s.ctx.Err() == nil && err == nil {
		if sink, ok := resources.Sink.(SessionSink); ok {
			err = atStage("sink_start", sink.StartSession(s.ctx))
			if resources.OpenTimeout > 0 {
				r.mu.Lock()
				s.sinkOpeningUntil = time.Time{}
				if s.stopReturned && !s.sourceEOF && s.ctx.Err() == nil && s.stopCtx.Err() == nil {
					r.armStopDeadlineLocked(s, 2*time.Second)
				}
				r.mu.Unlock()
			}
		}
	}
	if s.ctx.Err() == nil && err == nil && resources.WaitReceiver != nil {
		// This is a failure deadline, not a startup delay. Core decides whether
		// physical release cancels this wait or keeps the prepared source alive
		// long enough to open the gate and drain its captured tail.
		readyCtx, cancelReady := context.WithTimeout(s.ctx, receiverWaitBudget)
		err = resources.WaitReceiver(readyCtx)
		err = atStage("receiver_wait", errors.Join(err, readyCtx.Err()))
		cancelReady()
	}
	if s.ctx.Err() == nil && err == nil {
		// Native callbacks can fault a pre-armed source while the receiver waits.
		// Do not publish readiness for a source already known to have failed.
		err = atStage("source_ready", sourceHealth(resources.Source))
	}
	var watcher *receiverWatch
	if s.ctx.Err() == nil && err == nil {
		if !resources.ReadyOnPCM {
			r.emit(Completion{Event: bridge.SourcePrepared(s.token, resourceID)})
		}
		select {
		case <-s.gate:
			if s.ctx.Err() == nil {
				// A source can fault asynchronously while the Core gate is closed.
				// Recheck it before the first staged sample can reach the sink.
				err = atStage("source_ready", sourceHealth(resources.Source))
				if err == nil {
					// Start watching only after Core has opened this token's gate,
					// so a recoverable receiver stop cannot race !s.gateOpened and
					// fall through to terminal cancellation of a healthy source.
					watcher = r.startReceiverWatch(s, resources.WatchReceiver)
					reader.openDelivery()
					err = r.copyPCM(s, reader, watcher)
				}
			}
		case <-s.ctx.Done():
		}
	}
	r.mu.Lock()
	if !s.terminalSent && s.cause == nil && err != nil && s.ctx.Err() == nil {
		s.cause = err
	}
	completion, claimed := r.claimFailureLocked(s)
	r.mu.Unlock()
	// Cancel before notifying Core, so a blocked startup read cannot continue
	// producing while the failure event releases the target's held shortcut.
	s.cancel()
	if claimed {
		r.emitResource(s, completion)
	}
	// The reader owns Source.Read until it joins. Never wait under Runtime.mu.
	if reader != nil {
		<-reader.done
		reader.stage.release()
	}
	if s.receiverPCM != nil {
		s.receiverPCM.clear()
	}
	r.clearInputLevel(s)
	if resources.Observer != nil {
		// Includes failed preparation/receiver readiness and gate cancellation.
		resources.Observer.Clear()
	}
	watcher.cancelAndWait()
	r.mu.Lock()
	stopDone := s.stopDone
	r.mu.Unlock()
	if stopDone != nil {
		// A source that ignores cancellation remains owned; Close's caller
		// gets its deadline error rather than freeing memory still in use.
		<-stopDone
	}
	r.cleanup(s)
}

func (r *Runtime) copyPCM(s *resource, reader *startupReader, watcher *receiverWatch) error {
	defer r.clearInputLevel(s)
	if reader == nil {
		return errors.New("audiosession: missing session PCM reader")
	}
	var storage [320]int16
	pcm := storage[:s.resources.SampleRate/50]
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		n, readErr := reader.read(pcm)
		if n < 0 || n > len(pcm) {
			return errors.New("audiosession: invalid PCM block length")
		}
		if n > 0 {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			observedAt := time.Now()
			r.recordInputLevel(s, pcm[:n], observedAt)
			if s.resources.Observer != nil {
				s.resources.Observer.Observe(pcm[:n], observedAt)
			}
			if err := r.writeReceiverPCM(s, pcm[:n]); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return r.drainEOF(s, reader, watcher)
		}
		if readErr != nil {
			return atStage("source_read", readErr)
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
}

// writeReceiverPCM preserves a lock-free per-block path for ordinary
// resources. For opted-in resources, the cancellable sink context stops any
// backpressure retry after the receiver-stop transition without stopping the
// independent source reader.
func (r *Runtime) writeReceiverPCM(s *resource, pcm []int16) error {
	if s.resources.RecoverableReceiverStop == nil {
		if err := writePCM(s.ctx, s.resources.Sink, pcm); err != nil {
			return atStage("sink_write", err)
		}
		s.sinkSamples.Add(uint64(len(pcm)))
		return nil
	}
	if s.receiverStopState.Load() != receiverStopNone {
		return nil
	}
	writeCtx := s.sinkWriteCtx
	if writeCtx == nil {
		writeCtx = s.ctx
	}
	s.sinkWriteMu.RLock()
	if s.receiverStopState.Load() != receiverStopNone {
		s.sinkWriteMu.RUnlock()
		return nil
	}
	err := writePCM(writeCtx, s.resources.Sink, pcm)
	if errors.Is(err, ErrReceiverTransition) && s.resources.WaitReceiver != nil {
		// The adapter retains its original startup deadline and checks the
		// same target identity/route. Earlier accepted blocks stay accepted.
		err = s.resources.WaitReceiver(writeCtx)
		if err == nil {
			err = writePCM(writeCtx, s.resources.Sink, pcm)
		}
	}
	if err != nil {
		s.sinkWriteMu.RUnlock()
		staged := atStage("sink_write", err)
		if r.confirmReceiverStop(s, staged) {
			return nil
		}
		return staged
	}
	s.sinkSamples.Add(uint64(len(pcm)))
	s.sinkWriteMu.RUnlock()
	return nil
}

func (r *Runtime) drainEOF(s *resource, reader *startupReader, watcher *receiverWatch) error {
	// The source has ended even if the output still needs time to drain.
	r.clearInputLevel(s)
	if s.resources.Observer != nil {
		s.resources.Observer.Clear()
	}
	r.mu.Lock()
	stopDone := s.stopDone
	receiverStoppedEarly := s.receiverStopState.Load() == receiverStoppedWhileHeld
	r.mu.Unlock()
	if stopDone == nil {
		return errors.New("audiosession: source ended without a stop request")
	}
	select {
	case <-stopDone:
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
	// Stop may complete after the reader reaches EOF. Read the final phase's
	// context only after joining Stop, rather than retaining the retired timer.
	r.mu.Lock()
	stopCtx := s.stopCtx
	r.mu.Unlock()
	if receiverStoppedEarly {
		watcher.cancelAndWait()
		<-reader.done
		if err := r.finishReceiverStopBoundary(s, stopCtx, s.receiverStopErr); err != nil {
			return err
		}
		<-s.ctx.Done() // Core retires the failed target session before disposal.
		return nil
	}
	if err := s.resources.Sink.Drain(stopCtx); err != nil {
		staged := atStage("sink_drain", err)
		if r.finishReceiverStopAtDrain(s, stopCtx, watcher, staged) {
			<-s.ctx.Done() // Core retires the failed target session before disposal.
			return nil
		}
		return staged
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	watcher.cancelAndWait()
	r.mu.Lock()
	lateStopErr := s.receiverStopErr
	lateStopLostSource := s.receiverStopState.Load() == receiverStopConfirmedAtDrain && s.sourceSamples.Load() > s.sinkSamples.Load()
	r.mu.Unlock()
	if lateStopLostSource && r.finishReceiverStopAtDrain(s, stopCtx, watcher, lateStopErr) {
		<-s.ctx.Done() // Core retires the failed target session before disposal.
		return nil
	}
	completion := Completion{Event: bridge.SourceDrained(s.token)}
	if sink, ok := s.resources.Sink.(TranscriptSink); ok {
		text, present, err := sink.Transcript()
		if err != nil {
			return atStage("transcript", err)
		}
		if present {
			completion.Transcript = &Transcript{Token: s.token, Text: text}
		}
	}
	if !r.claimDrain(s, stopCtx, completion) {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		r.mu.Lock()
		cause := s.cause
		r.mu.Unlock()
		if cause != nil {
			return cause
		}
		return errors.New("audiosession: terminal result was already claimed")
	}
	<-s.ctx.Done() // Core decides when to close its gate and resource.
	return nil
}

// finishReceiverStopAtDrain handles a receiver stop that the target-specific
// sink discovers only after physical release. The source has already reached
// its verified EOF boundary, so this is recoverable without claiming the stop
// was observed while the shortcut was held.
func (r *Runtime) finishReceiverStopAtDrain(s *resource, stopCtx context.Context, watcher *receiverWatch, err error) bool {
	classifier := s.resources.RecoverableReceiverStop
	if classifier == nil || err == nil || !classifier(err) {
		return false
	}
	r.mu.Lock()
	if s.finished || s.terminalSent || s.ctx.Err() != nil || s.cause != nil || stopCtx == nil ||
		stopCtx.Err() != nil || !s.stopStarted || !s.stopReturned || !s.sourceEOF {
		r.mu.Unlock()
		return false
	}
	s.receiverStopErr = err
	s.receiverStopState.Store(receiverStopFinishingAtDrain)
	r.stopDeadlineLocked(s)
	r.mu.Unlock()
	if watcher != nil {
		watcher.cancel()
	}
	_ = r.finishReceiverStopBoundary(s, stopCtx, err)
	return true
}

// finishReceiverStopBoundary is shared by a stop observed while held and one
// confirmed by the final drain. It performs the same source health and verified
// Stop/EOF checks before taking the complete PCM snapshot.
func (r *Runtime) finishReceiverStopBoundary(s *resource, stopCtx context.Context, receiverErr error) error {
	healthErr := atStage("source_read", sourceHealth(s.resources.Source))
	r.mu.Lock()
	phase := receiverStopPhase(s.receiverStopState.Load())
	reserved := phase == receiverStopFinishingAtDrain
	if s.finished || s.terminalSent || (phase != receiverStoppedWhileHeld && !reserved) {
		r.mu.Unlock()
		return errors.New("audiosession: receiver stop terminal result was already claimed")
	}
	if err := s.ctx.Err(); err != nil {
		if reserved {
			s.receiverStopState.Store(receiverStopConfirmedAtDrain)
			if s.cause == nil {
				s.cause = err
			}
			s.cancel()
			completion, claimed := r.claimFailureLocked(s)
			r.mu.Unlock()
			if claimed {
				r.emitResource(s, completion)
			}
			return err
		}
		r.mu.Unlock()
		return err
	}
	if healthErr != nil && s.cause == nil {
		s.cause = healthErr
	}
	validStopBoundary := stopCtx != nil && s.stopStarted && s.stopReturned && s.sourceEOF &&
		(phase != receiverStoppedWhileHeld || s.receiverStopEOFReady)
	if !validStopBoundary || s.cause != nil {
		if s.cause == nil {
			s.cause = errors.New("audiosession: source did not reach the requested stop EOF boundary")
		}
		if reserved {
			s.receiverStopState.Store(receiverStopConfirmedAtDrain)
		}
		s.cancel()
		completion, claimed := r.claimFailureLocked(s)
		err := s.cause
		r.mu.Unlock()
		if claimed {
			r.emitResource(s, completion)
		}
		return err
	}
	s.terminalSent = true
	if reserved {
		s.receiverStopState.Store(receiverStopConfirmedAtDrain)
	}
	r.stopDeadlineLocked(s)
	receipt := pcmReceiptLocked(s, true)
	completion := Completion{
		Event:          bridge.SourceFailed(s.token),
		SourceFinished: true,
		Err:            receiverErr,
		PCMReceipt:     receipt,
		ReceiverPCM:    s.receiverPCM.take(s.token, s.pcmRate, true),
		SourcePCMRead:  receipt.SourceSamples > 0,
	}
	// Retire the old session before notifying the host, so a next press can use
	// Runtime's existing one-pending-session cleanup protocol immediately.
	s.cancel()
	r.mu.Unlock()
	r.emitResource(s, completion)
	return nil
}

// claimDrain serializes success with deadline/watch failures. In particular,
// it checks the phase context while holding Runtime.mu so a late nil Drain
// cannot win merely because context.AfterFunc has not run yet.
func (r *Runtime) claimDrain(s *resource, stopCtx context.Context, completion Completion) bool {
	r.mu.Lock()
	if s.finished || s.terminalSent {
		r.mu.Unlock()
		return false
	}
	if s.cause != nil {
		failed, claimed := r.claimFailureLocked(s)
		r.mu.Unlock()
		if claimed {
			r.emitResource(s, failed)
		}
		return false
	}
	if s.ctx.Err() != nil {
		r.mu.Unlock()
		return false
	}
	if stopCtx.Err() != nil {
		s.cause = stopCtx.Err()
		s.cancel()
		failed, claimed := r.claimFailureLocked(s)
		r.mu.Unlock()
		if claimed {
			r.emitResource(s, failed)
		}
		return false
	}
	s.terminalSent = true
	completion.SourceFinished = true
	completion.PCMReceipt = pcmReceiptLocked(s, false)
	completion.SourcePCMRead = completion.PCMReceipt.SourceSamples > 0
	if s.resources.RetainRecording {
		completion.Recording = s.receiverPCM.take(s.token, s.pcmRate, s.sourceEOF)
	}
	r.stopDeadlineLocked(s)
	r.mu.Unlock()
	r.emitResource(s, completion)
	return true
}

func sourceHealth(source Source) error {
	if health, ok := source.(interface{ Err() error }); ok {
		return health.Err()
	}
	return nil
}

func writePCM(ctx context.Context, sink Sink, pcm []int16) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sink.TryWrite(pcm); !errors.Is(err, audiooutput.ErrBackpressure) {
		return err
	}
	// The steady path allocates no timer. Retry timing exists only while the
	// bounded native queue is full, and cannot extend indefinitely.
	deadline := time.NewTimer(250 * time.Millisecond)
	ticker := time.NewTicker(2 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			return fmt.Errorf("%w: %w", audiooutput.ErrBackpressure, context.DeadlineExceeded)
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := sink.TryWrite(pcm); !errors.Is(err, audiooutput.ErrBackpressure) {
				return err
			}
		}
	}
}

func (r *Runtime) cleanup(s *resource) {
	var closeErr error
	if s.resources.Source != nil {
		if err := s.resources.Source.Close(); err != nil {
			closeErr = errors.Join(closeErr, err)
		} else {
			s.resources.Source = nil
		}
	}
	if s.resources.Sink != nil {
		if err := s.resources.Sink.Close(); err != nil {
			closeErr = errors.Join(closeErr, err)
		} else {
			s.resources.Sink = nil
		}
	}
	r.mu.Lock()
	if s.stopWatch != nil {
		s.stopWatch()
	}
	if s.stopCancel != nil {
		s.stopCancel()
	}
	s.cleanupErr = closeErr
	s.finished = true
	var rejected *resource
	if closeErr != nil {
		rejected = r.cancelPendingLocked()
	}
	if closeErr == nil && r.active == s {
		r.active = nil
		if r.pending != nil && !r.closed {
			next := r.pending
			r.pending = nil
			r.active = next
			go r.run(next)
		}
	}
	close(s.done)
	r.mu.Unlock()
	if closeErr != nil {
		r.emitResource(s, Completion{Event: bridge.SourceFailed(s.token), Err: closeErr, CleanupFailed: true})
		if rejected != nil {
			r.emitResource(rejected, Completion{
				Event: bridge.SourceFailed(rejected.token), Err: errors.Join(ErrResourceBusy, closeErr),
				PCMReceipt: PCMReceipt{Cutoff: true},
			})
		}
	}
}

func (r *Runtime) retryCleanupLocked(s *resource) {
	s.finished = false
	s.done = make(chan struct{})
	go r.cleanup(s)
}

// Close cancels first, then waits on the caller's context. Call it from a host
// shutdown task, never its UI thread. A timeout leaves native resources owned;
// a late Open result is cleaned locally even if nobody consumes completions.
func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	r.cancel()
	r.cancelPendingLocked()
	s := r.active
	if s == nil {
		r.mu.Unlock()
		return nil
	}
	s.cancel()
	if s.finished && s.cleanupErr != nil {
		r.retryCleanupLocked(s)
	}
	done := s.done
	r.mu.Unlock()
	// Prefer a completed cleanup even if the caller's context is already
	// cancelled (the synchronous plugin-stop path uses exactly that check).
	select {
	case <-done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return s.cleanupErr
	default:
	}
	select {
	case <-done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return s.cleanupErr
	case <-ctx.Done():
		return errors.Join(ErrCleanupPending, ctx.Err())
	}
}
