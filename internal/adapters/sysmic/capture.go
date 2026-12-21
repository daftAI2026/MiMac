// [INPUT] HAL input inventory, one pinned input queue or synthetic PCM callbacks.
// [OUTPUT] Bounded 16 kHz mono PCM16 with one transfer of ownership.
// [POS] Capture owns native lifetime until Claim transfers it to Runtime.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package sysmic

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const Rate = 16000

// Runtime stages another 2 s. A longer stall must fail explicitly on overflow.
const capacity = 3 * Rate

var ErrOverflow = errors.New("system microphone: capture buffer overflow")
var errOwnership = errors.New("system microphone: ownership already transferred")
var errDevice = errors.New("system microphone: input unavailable or changed")

type Device struct {
	UID, Name, Transport string
	Channels             int
	Default              bool
}

func (d Device) usable() bool {
	uid := strings.TrimSpace(d.UID)
	if uid == "" || d.Channels < 1 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(d.Name), "MiMac Input") || strings.EqualFold(uid, "MiMac Input") ||
		uid == "dev.mimac.audio.compat" || strings.HasPrefix(uid, "dev.mimac.audio.compat.") {
		return false
	}
	switch d.Transport {
	case "built-in", "usb", "wired", "bluetooth":
		return true
	}
	return false
}

// Select never substitutes another input for an explicit UID. In automatic
// mode the system default only breaks ties between Bluetooth inputs.
func Select(devices []Device, uid string) (Device, error) {
	var wired, wireless Device
	for _, d := range devices {
		if uid != "" && d.UID != uid || !d.usable() {
			continue
		}
		if uid != "" || d.Transport == "built-in" {
			return d, nil
		}
		if d.Transport == "bluetooth" {
			if wireless.UID == "" || d.Default {
				wireless = d
			}
		} else if wired.UID == "" {
			wired = d
		}
	}
	if wired.UID != "" {
		return wired, nil
	}
	if wireless.UID != "" {
		return wireless, nil
	}
	return Device{}, errDevice
}

type Stats struct {
	Started, FirstCallback, FirstNonzero, LastCallback time.Time
	Samples, Read                                      int
	Closed                                             bool
}

// Fence is marked synchronously on physical release, even while Prepare or
// Start is blocked. It never waits for the native queue.
type Fence struct{ at atomic.Pointer[time.Time] }

func (f *Fence) Release() { now := time.Now(); f.at.CompareAndSwap(nil, &now) }
func (f *Fence) released() time.Time {
	if f != nil {
		if t := f.at.Load(); t != nil {
			return *t
		}
	}
	return time.Time{}
}

type Capture struct {
	device                                         Device
	op                                             sync.Mutex // native calls only, never taken by the callback
	start, stop, dispose, check                    func() error
	monitorCancel                                  context.CancelFunc
	monitorDone                                    chan struct{}
	mu                                             sync.Mutex
	ctx                                            context.Context
	fence                                          *Fence
	claimed, discarded, stopping, stopped, aborted bool
	stats                                          Stats
	fault                                          error
	faults                                         chan error
	ring                                           []int16
	head, size                                     int
	wake                                           chan struct{}
}

// Device is immutable after queue creation.
func (c *Capture) Device() Device { return c.device }

type Source struct{ *Capture }

func newCapture(f *Fence) *Capture {
	if f == nil {
		f = &Fence{}
	}
	return &Capture{faults: make(chan error, 1), ring: make([]int16, capacity), wake: make(chan struct{}, 1), fence: f}
}

func NewReplay(f *Fence) (*Capture, func([]int16)) {
	c := newCapture(f)
	return c, func(samples []int16) { c.receive(samples, time.Time{}) }
}

func (c *Capture) Claim() (*Source, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.claimed || c.discarded || c.aborted {
		return nil, errOwnership
	}
	c.claimed = true
	return &Source{c}, nil
}

func (c *Capture) Discard() error {
	c.mu.Lock()
	if c.claimed {
		c.mu.Unlock()
		return errOwnership
	}
	c.discarded = true
	c.mu.Unlock()
	return c.close()
}

func (s *Source) Close() error  { return s.close() }
func (s *Source) Cancel() error { return s.close() }

func (c *Capture) Stats() Stats { c.mu.Lock(); defer c.mu.Unlock(); return c.stats }
func (c *Capture) Err() error   { c.mu.Lock(); defer c.mu.Unlock(); return c.fault }
func (c *Capture) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Faults wakes the session reader even when it is waiting for FIFO space.
func (c *Capture) Faults() <-chan error { return c.faults }

func (c *Capture) failLocked(err error) {
	if c.stopped || c.aborted || c.fault != nil {
		return
	}
	c.fault = err
	select {
	case c.faults <- err:
	default:
	}
	c.notify()
}

func (c *Capture) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failLocked(err)
}

func (c *Capture) Start(ctx context.Context) error {
	c.op.Lock()
	defer c.op.Unlock()
	c.mu.Lock()
	if c.fault != nil {
		err := c.fault
		c.mu.Unlock()
		return err
	}
	if c.aborted || c.stopping || c.stopped || c.discarded || !c.stats.Started.IsZero() || !c.fence.released().IsZero() || ctx.Err() != nil {
		c.mu.Unlock()
		return context.Canceled
	}
	c.ctx = ctx
	c.stats.Started = time.Now()
	c.mu.Unlock()
	if c.start != nil {
		if ctx.Err() != nil || !c.fence.released().IsZero() {
			c.mu.Lock()
			c.aborted = true
			c.stopped = true
			c.notify()
			c.mu.Unlock()
			return context.Canceled
		}
		if err := c.start(); err != nil {
			c.fail(err)
			return err
		}
	}
	if ctx.Err() != nil || !c.fence.released().IsZero() {
		return errors.Join(context.Canceled, c.stopLocked(true))
	}
	if c.check != nil {
		if err := c.check(); err != nil {
			c.fail(err)
			return err
		}
		watch, cancel := context.WithCancel(ctx)
		c.monitorCancel = cancel
		c.monitorDone = make(chan struct{})
		go c.monitor(watch)
	}
	return c.Err()
}

func (c *Capture) monitor(ctx context.Context) {
	defer close(c.monitorDone)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := c.check(); err != nil {
				c.fail(err)
				return
			}
			stats := c.Stats()
			last := stats.LastCallback
			if last.IsZero() {
				last = stats.Started
			}
			if now.Sub(last) > 2*time.Second {
				c.fail(errDevice)
				return
			}
		}
	}
}

// A stopping queue may return a partly filled buffer. Keep only samples
// timestamped before release. Untimed callbacks after the edge are rejected.
func (c *Capture) receive(p []int16, first time.Time) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.aborted || c.stopped || c.fault != nil || c.ctx == nil || c.ctx.Err() != nil {
		return false
	}
	end := c.fence.released()
	if !end.IsZero() {
		if first.IsZero() || !first.Before(end) {
			return false
		}
		p = p[:min(len(p), int(end.Sub(first)*Rate/time.Second))]
	}
	if len(p) > capacity-c.size {
		c.failLocked(ErrOverflow)
		return false
	}
	if len(p) > 0 {
		if c.stats.FirstCallback.IsZero() {
			c.stats.FirstCallback = now
		}
		if c.stats.FirstNonzero.IsZero() {
			for _, v := range p {
				if v != 0 {
					c.stats.FirstNonzero = now
					break
				}
			}
		}
		c.stats.LastCallback = now
		c.stats.Samples += len(p)
		n := copy(c.ring[(c.head+c.size)%capacity:], p)
		copy(c.ring, p[n:])
		c.size += len(p)
		c.notify()
	}
	return !c.stopping && end.IsZero()
}

func (s *Source) Read(ctx context.Context, dst []int16) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		s.mu.Lock()
		switch {
		case s.fault != nil:
			err := s.fault
			s.mu.Unlock()
			return 0, err
		case s.aborted:
			s.mu.Unlock()
			return 0, context.Canceled
		case s.size > 0:
			n := min(len(dst), s.size)
			first := copy(dst[:n], s.ring[s.head:])
			copy(dst[first:n], s.ring)
			s.size -= n
			s.head = (s.head + n) % capacity
			s.stats.Read += n
			s.mu.Unlock()
			return n, nil
		case s.stopped:
			s.mu.Unlock()
			return 0, io.EOF
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-s.wake:
		}
	}
}

func (s *Source) Stop(ctx context.Context) error {
	s.fence.Release()
	s.op.Lock()
	defer s.op.Unlock()
	return errors.Join(s.stopLocked(ctx.Err() != nil), ctx.Err())
}

func (c *Capture) stopLocked(abort bool) error {
	c.mu.Lock()
	if abort {
		c.aborted = true
		c.notify()
	}
	if c.stopped {
		c.mu.Unlock()
		return nil
	}
	c.stopping = true
	started := !c.stats.Started.IsZero()
	c.mu.Unlock()
	if c.monitorCancel != nil {
		c.monitorCancel()
		<-c.monitorDone
	}
	var err error
	if started && c.stop != nil {
		err = c.stop()
	}
	c.mu.Lock()
	c.stopped = true
	if err != nil && c.fault == nil {
		c.fault = err
	}
	c.notify()
	c.mu.Unlock()
	return err
}

func (c *Capture) close() error {
	c.op.Lock()
	defer c.op.Unlock()
	if c.Stats().Closed {
		return nil
	}
	err := c.stopLocked(true)
	if c.dispose != nil {
		if e := c.dispose(); e != nil {
			return errors.Join(err, e)
		}
	}
	c.mu.Lock()
	clear(c.ring)
	c.ring = nil
	c.size = 0
	c.stats.Closed = true
	c.mu.Unlock()
	return err
}
