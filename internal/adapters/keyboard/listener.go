// [INPUT] A single validated logical trigger and normalized events.
// [OUTPUT] One cancellable selective input listener per keyboard profile.
// [POS] emit runs on a background dispatcher, never on the native event thread.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrInvalidTrigger     = errors.New("keyboard: invalid trigger")
	ErrUnsupportedTrigger = errors.New("keyboard: trigger is not observable on this platform")
	ErrListenerClosed     = errors.New("keyboard: listener is closed")
)

const eventQueueLimit = 64

// Listener owns one native tap. Close stops the tap and returns
// without waiting for an emit callback that is blocked by the host's main loop.
type Listener struct {
	recording atomic.Bool
	snapshot  *atomic.Uint32
	closeFn   func() error
	close     sync.Once
	closeErr  error
}

// SetPaused passes events through while the host records a shortcut.
func (l *Listener) SetPaused(paused bool) {
	if l != nil {
		l.recording.Store(paused)
	}
}

// PressedMask contains only the configured trigger members, in binding order.
func (l *Listener) PressedMask() uint32 {
	if l == nil || l.snapshot == nil {
		return 0
	}
	return l.snapshot.Load()
}

func Listen(trigger string, emit func(Event)) (*Listener, error) {
	return ListenWithFeedback(trigger, emit, nil, false)
}

// Close releases the native listener. Calling it more than once is safe.
func (l *Listener) Close() error {
	if l == nil {
		return nil
	}
	l.close.Do(func() {
		if l.closeFn != nil {
			l.closeErr = l.closeFn()
			if l.snapshot != nil {
				l.snapshot.Store(0)
			}
		}
	})
	return l.closeErr
}

type eventDispatcher struct {
	snapshot atomic.Uint32
	feedback func()
	mu       sync.Mutex
	queue    []Event
	closed   bool
	wake     chan struct{}
	stop     chan struct{}
	emit     func(Event)
}

func newEventDispatcher(emit func(Event), feedback func()) *eventDispatcher {
	d := &eventDispatcher{wake: make(chan struct{}, 1), stop: make(chan struct{}), emit: emit, feedback: feedback}
	go d.run()
	return d
}

func (d *eventDispatcher) push(event Event) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	if event.Kind == Reset {
		// A reset invalidates every queued edge from the old tap generation.
		d.queue = d.queue[:0]
		d.queue = append(d.queue, event)
	} else if len(d.queue) >= eventQueueLimit {
		// Losing a balanced edge pair is unsafe; discard the batch and make the
		// consumer start from a neutral state before accepting more edges.
		d.queue = d.queue[:0]
		d.queue = append(d.queue, Event{Kind: Reset, At: time.Now()})
	} else {
		d.queue = append(d.queue, event)
	}
	d.mu.Unlock()
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *eventDispatcher) publish(mask uint32) {
	if d.snapshot.Swap(mask) != mask && d.feedback != nil {
		select {
		case d.wake <- struct{}{}:
		default:
		}
	}
}

func (d *eventDispatcher) run() {
	var prior uint32
	for {
		select {
		case <-d.stop:
			return
		case <-d.wake:
		}
		if mask := d.snapshot.Load(); mask != prior && d.feedback != nil {
			prior = mask
			d.feedback()
		}
		for {
			d.mu.Lock()
			if d.closed || len(d.queue) == 0 {
				d.mu.Unlock()
				break
			}
			event := d.queue[0]
			copy(d.queue, d.queue[1:])
			d.queue = d.queue[:len(d.queue)-1]
			d.mu.Unlock()
			d.emit(event)
		}
	}
}

// Close stops queue delivery without joining the worker. If emit is blocked,
// the worker exits as soon as that callback returns.
func (d *eventDispatcher) Close() {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		d.queue = nil
		close(d.stop)
	}
	d.mu.Unlock()
}
