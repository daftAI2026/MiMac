//go:build darwin

// [INPUT] Incomplete numeric range with a confirmed selection marker.
// [OUTPUT] One bounded, read-only proof or an unchanged rejection.
// [POS] Direct marker delivery regression cases.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"testing"
	"time"
)

func TestDirectMarkerRangeProof(t *testing.T) {
	for _, mode := range []string{"same", "moved", "focus", "persistent", "consumed", "input", "expired", "revoked", "secure", "unbound", "no_counter", "already_sent", "strict"} {
		t.Run(mode, func(t *testing.T) {
			deadline := time.Now().Add(time.Second)
			api := &nativeAPI{directDeadline: deadline, eventCounter: func(int32, uint32) uint32 { return 0 }}
			s := snapshot{directFinal: true, verifyAX: true, directFinalStep: "write", directFinalRoute: "ax_text_operation", directFinalDeadline: deadline, directFinalRole: "editor", processID: 42, processStart: 1, element: 3, window: 4, marker: 5, selection: 6}
			missing := rejectDelivery(ErrSelectionChanged, "", "editor", "missing_selection")
			var next error
			reads := 0
			switch mode {
			case "moved":
				next = ErrSelectionChanged
			case "focus":
				next = ErrFocusedElementChanged
			case "secure":
				next = ErrSecureInput
			case "persistent":
				next = missing
			case "consumed":
				s.directFinalReads = 1
			case "input":
				api.eventCounter = func(int32, uint32) uint32 { return 1 }
			case "expired":
				api.directDeadline = time.Now().Add(-time.Second)
				s.directFinalDeadline = api.directDeadline
			case "revoked":
				api.directGuard = &ClipboardGuard{allowed: func() bool { return false }}
			case "unbound":
				s.selection = 0
			case "no_counter":
				api.eventCounter = nil
			case "already_sent":
				s.directFinalSent = true
			case "strict":
				s.directGuard = &ClipboardGuard{strict: true}
			}
			confirm := func() error { reads++; return next }
			err := confirmMissingMarkerRange(api, &s, missing, confirm)
			if (mode == "same") != (err == nil) || next != nil && !errors.Is(err, next) {
				t.Fatalf("proof=%v", err)
			}
			if err := confirmMissingMarkerRange(api, &s, missing, confirm); err == nil {
				t.Fatal("retry used twice")
			}
			want := 0
			if mode == "same" || next != nil {
				want = 1
			}
			if reads != want || s.element != 3 || s.window != 4 || api.directDeadline != s.directFinalDeadline {
				t.Fatalf("reads=%d want=%d", reads, want)
			}
		})
	}
}
