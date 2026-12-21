package keyboard

import (
	"testing"
	"time"
)

func TestGesture(t *testing.T) {
	type step struct {
		k    Kind
		ms   int
		want Decision
	}
	for _, tc := range []struct {
		name, mode string
		steps      []step
	}{
		{"hold", Hold, []step{{Down, 0, Wait}, {Up, 99, None}, {Down, 200, Wait}, {Confirm, 300, Start}, {Up, 301, Finish}}},
		{"lock", HoldOrTapLock, []step{{Down, 0, Wait}, {Confirm, 100, Start}, {Up, 299, Lock}, {Up, 300, None}, {Typing, 310, None}, {Down, 320, Stop}, {Up, 340, None}}},
		{"long", HoldOrTapLock, []step{{Down, 0, Wait}, {Confirm, 100, Start}, {Up, 300, Finish}}},
		{"quick", HoldOrTapLock, []step{{Down, 0, Wait}, {Up, 50, StartLocked}, {Confirm, 100, None}, {Escape, 120, Cancel}, {Escape, 150, None}}},
		{"double", DoubleTapLock, []step{{Down, 0, None}, {Up, 40, None}, {Down, 270, None}, {Up, 339, StartLocked}, {Down, 350, Stop}, {Up, 400, None}}},
		{"double boundary", DoubleTapLock, []step{{Down, 0, None}, {Up, 40, None}, {Down, 270, None}, {Up, 340, None}}},
		{"pollution", DoubleTapLock, []step{{Down, 0, None}, {Up, 40, None}, {Other, 60, None}, {Down, 70, None}, {Up, 90, None}}},
		{"idle", HoldOrTapLock, []step{{Typing, 0, None}, {Down, 149, None}, {Up, 180, None}, {Down, 210, Wait}, {Other, 240, None}, {Up, 280, None}, {Confirm, 310, None}}},
		{"cancel", HoldOrTapLock, []step{{Down, 0, Wait}, {Confirm, 100, Start}, {Other, 110, Cancel}, {Up, 150, None}, {Down, 300, Wait}, {Reset, 310, None}, {Up, 320, None}}},
		{"lost", HoldOrTapLock, []step{{Down, 0, Wait}, {Up, 40, StartLocked}, {Reset, 100, Cancel}, {Up, 120, None}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := Gesture{Mode: tc.mode}
			for _, s := range tc.steps {
				if got := g.Step(Event{s.k, time.Unix(1, 0).Add(time.Duration(s.ms) * time.Millisecond)}); got != s.want {
					t.Fatalf("at %d got %d want %d", s.ms, got, s.want)
				}
			}
		})
	}
}
