// [INPUT] Ordered edges and host-supplied monotonic deadlines.
// [OUTPUT] One decision per edge, with no timers or resources of its own.
// [POS] Single configured voice gesture.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import "time"

const (
	Hold          = "hold"
	HoldOrTapLock = "hold_or_tap_lock"
	DoubleTapLock = "double_tap_lock"
	HoldDelay     = 100 * time.Millisecond
	tapWindow     = 300 * time.Millisecond
)

type Kind uint8

const (
	Down Kind = iota + 1
	Up
	Typing
	Other
	Escape
	Reset
	Confirm // Only the host can confirm the current press at its deadline.
)

type Event struct {
	Kind Kind
	At   time.Time
}
type Decision uint8

const (
	None Decision = iota
	Wait
	Start
	StartLocked
	Lock
	Finish
	Stop
	Cancel
)

type Gesture struct {
	Mode                      string
	PriorIdle                 time.Duration
	down, firstUp, lastTyping time.Time
	started, locked           bool
}

// Clear drops an expired candidate or a session already retired by Core.
func (g *Gesture) Clear() {
	g.down, g.firstUp = time.Time{}, time.Time{}
	g.started, g.locked = false, false
}

func (g *Gesture) Step(e Event) Decision {
	if e.Kind == Typing {
		g.lastTyping = e.At
	}
	switch e.Kind {
	case Escape, Reset, Typing, Other:
		if g.locked && (e.Kind == Typing || e.Kind == Other) {
			return None
		}
		active := g.started || g.locked
		g.Clear()
		if active {
			return Cancel
		}
	case Down:
		if g.locked {
			g.Clear()
			return Stop
		}
		idle := g.PriorIdle
		if idle == 0 {
			idle = 150 * time.Millisecond
		}
		if !g.down.IsZero() || e.At.Sub(g.lastTyping) < idle {
			return None
		}
		g.down = e.At
		if g.Mode == Hold || g.Mode == HoldOrTapLock {
			return Wait
		}
	case Confirm:
		if !g.down.IsZero() && !g.started && e.At.Sub(g.down) >= HoldDelay && (g.Mode == Hold || g.Mode == HoldOrTapLock) {
			g.started = true
			return Start
		}
	case Up:
		if g.down.IsZero() {
			return None
		}
		duration := e.At.Sub(g.down)
		started := g.started
		g.down, g.started = time.Time{}, false
		if duration < 0 {
			g.Clear()
			if started {
				return Cancel
			}
			return None
		}
		if g.Mode == DoubleTapLock {
			gap := e.At.Sub(g.firstUp)
			g.firstUp = time.Time{}
			if duration >= tapWindow {
				return None
			}
			if gap < 0 || gap >= tapWindow {
				g.firstUp = e.At
				return None
			}
		} else if g.Mode != HoldOrTapLock || duration >= tapWindow {
			if started {
				return Finish
			}
			return None
		}
		g.locked = true
		if started {
			return Lock
		}
		return StartLocked
	}
	return None
}
