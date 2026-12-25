//go:build darwin

// [INPUT] A frozen range and marker obtained on the first editor revalidation.
// [OUTPUT] Only one unchanged, independently verified reread may succeed.
// [POS] Direct paste preflight regression cases.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"testing"
	"time"
)

func TestAdoptedRangeRetryRequiresUnchangedEvidence(t *testing.T) {
	for _, mode := range []string{"unchanged", "position", "length", "marker_drift", "marker_missing",
		"key", "click", "revoked", "expired", "secure_input", "no_counter", "spent", "refetched", "replaced", "root_required"} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("")
			field := m.newField(t, 0)
			m.selectedRange = nativeRange{location: 4, length: 2}
			m.api.directDeadline = time.Now().Add(250 * time.Millisecond)
			state := snapshot{
				element: field.element, directFinal: true, directFinalRoute: "pid_paste",
				directFinalStep: "before_borrow", directFinalRole: "editor", directFinalDeadline: m.api.directDeadline,
				selection: m.alloc(markedMockObject{kind: "axvalue", rangeValue: m.selectedRange}),
				marker:    m.alloc(markedMockObject{kind: "string", text: "original"}),
			}
			defer releaseCFReferences(m.api, state.selection, state.marker)
			if mode == "replaced" {
				markDirectPasteOnly(&state, "control_changed")
			}
			if mode == "root_required" {
				markDirectPasteOnly(&state, "root_required")
			}
			markDirectPasteOnly(&state, "range_adopted")
			var reads, markers int
			m.api.eventCounter = func(_ int32, kind uint32) uint32 {
				if reads != 0 && (mode == "key" && kind == 10 || mode == "click" && kind == 1) {
					return 1
				}
				return 0
			}
			switch mode {
			case "position":
				m.selectedRange.location++
			case "length":
				m.selectedRange.length--
			case "secure_input":
				m.api.isSecureEventInputOn = func() uint8 { return 1 }
			case "revoked":
				m.api.directGuard = &ClipboardGuard{allowed: func() bool { return reads == 0 }}
			case "no_counter":
				m.api.eventCounter = nil
			case "spent":
				state.directSelectionRetryUsed = true
			case "refetched":
				state.directFinalReads = 1
			}
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				switch m.objects[a].text {
				case "AXSelectedTextRange":
					reads++
					if reads == 1 {
						if mode == "expired" {
							m.api.directDeadline = time.Now().Add(-time.Millisecond)
						}
						return axErrorNoValue
					}
				case "AXSelectedTextMarkerRange":
					markers++
					if mode == "marker_missing" {
						return axErrorNoValue
					}
					text := "original"
					if mode == "marker_drift" {
						text = "different"
					}
					*out = m.alloc(markedMockObject{kind: "string", text: text})
					return axErrorSuccess
				}
				return m.copyAttributeValue(e, a, out)
			}
			fresh := state
			fresh.selection = 0
			err := firstDirectRead(m.api, &state, func() error {
				return pasteSelection(m.api, state, &fresh, fresh.element)
			})
			defer releaseCFReferences(m.api, fresh.selection)
			wantReads, wantMarkers := 1, 0
			switch mode {
			case "unchanged", "replaced", "marker_drift", "marker_missing":
				wantReads, wantMarkers = 2, 1
			case "position", "length":
				wantReads = 2
			}
			wantOK := mode == "unchanged" || mode == "replaced"
			if (err == nil) != wantOK || reads != wantReads || markers != wantMarkers || fresh.selection == state.selection {
				t.Fatalf("range reads=%d marker reads=%d result=%v", reads, markers, err)
			}
		})
	}
}

func TestSelectionRetryConsumesFocusRetry(t *testing.T) {
	state := snapshot{directFinal: true, directSelectionRetryUsed: true, directFinalStep: "before_post"}
	initial := nativeAXError("synthetic focus read", axErrorCannotComplete)
	err := retryPasteResponderRead(&nativeAPI{}, &state, initial, func() error {
		t.Fatal("reused the selection retry for a focus refresh")
		return nil
	})
	if err != initial {
		t.Fatalf("lost original failure: %v", err)
	}
}
