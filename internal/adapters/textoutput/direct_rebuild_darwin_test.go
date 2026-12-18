//go:build darwin

package textoutput

import (
	"errors"
	"testing"
	"time"
)

func TestDirectCapabilityRebuildAfterInvalidLeaf(t *testing.T) {
	for _, mode := range []string{"same_root", "old_live", "same_leaf", "ancestor", "other_root", "no_root", "unknown_identity", "cross_window", "protected", "secure_input", "input_changed", "wrong_role", "marker_changed", "range_changed", "expired", "already_retried", "restarted"} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("前😀后")
			m.role = "AXTextField"
			m.selectedRange = nativeRange{location: 3}
			obj := func(key string) uintptr { return m.alloc(markedMockObject{kind: "element", pid: m.pid, key: key}) }
			old, root, window := obj("old"), obj("root"), obj("window")
			m.focusedKey = "replacement"
			if mode == "same_leaf" {
				m.focusedKey = "old"
			}
			m.api.eventCounter = func(int32, uint32) uint32 { return 0 }
			m.api.axElementGetTypeID = func() uintptr { return 14 }
			m.api.isProcessTrusted = func() uint8 { return 1 }
			reads := 0
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				name := m.objects[a].text
				key := m.objects[e].key
				if name == "AXFocusedUIElement" {
					reads++
				}
				if key == "old" && (name == "AXSubrole" || name == "AXRole") {
					if mode == "ancestor" && name == "AXSubrole" {
						return axErrorNoValue
					}
					if name == "AXSubrole" || mode != "old_live" && mode != "ancestor" {
						return axErrorInvalidUIElement
					}
				}
				if mode == "ancestor" && key == "old" && name == "AXParent" {
					*out = obj("ancestor")
					return 0
				}
				if key == "ancestor" {
					return axErrorInvalidUIElement
				}
				if name == "AXEditableAncestor" {
					if mode == "other_root" {
						*out = obj("other")
					} else {
						*out = obj("root")
					}
					return 0
				}
				if name == "AXWindow" {
					if mode == "cross_window" {
						*out = obj("other-window")
					} else {
						*out = obj("window")
					}
					return 0
				}
				return m.copyAttributeValue(e, a, out)
			}
			api := budgetDirectFinalAX(m.api, 250*time.Millisecond)
			s := snapshot{element: old, processID: m.pid, processStart: 1, window: window, directFinalRoot: root, directFinal: true, verifyAX: true, axTimeout: 250 * time.Millisecond, directFinalDeadline: api.directDeadline, directFinalStep: "capability"}
			defer func() {
				releaseCFReferences(api, s.element, root, window, s.selection, s.marker)
				for id, n := range m.refs {
					if n != 0 {
						t.Errorf("leaked ref %d: %d", id, n)
					}
				}
				if len(m.doubleReleases) > 0 {
					t.Errorf("double releases %v", m.doubleReleases)
				}
			}()
			_, cause := captureDirectCapability(api, &s)
			if DeliveryDiagnostics(cause).AXCode != axErrorInvalidUIElement {
				t.Fatalf("bad fault: %v", cause)
			}
			switch mode {
			case "unknown_identity":
				s.processStart = 0
			case "no_root":
				s.directFinalRoot = 0
			case "protected":
				m.secureSubrole = true
			case "secure_input":
				m.secureEventInput = true
			case "input_changed":
				api.directInput[0]++
			case "wrong_role":
				m.role = "AXButton"
			case "expired":
				api.directDeadline = time.Now().Add(-time.Second)
			case "already_retried":
				s.directFinalReads = 1
			case "marker_changed":
				s.marker = obj("marker")
			case "range_changed":
				s.selection = m.alloc(markedMockObject{kind: "axvalue", rangeValue: nativeRange{location: 1}})
			}
			s.unicodeText = true
			element := old
			err := retryDirectFinalRead(api, &s, &element, cause, func() error { t.Fatal("reused failed closure"); return nil }, func(_ *nativeAPI, a directFinalAnchor, _ time.Duration) error {
				if a.processID != m.pid || a.window != window || a.processStart != 1 || mode == "restarted" {
					return ErrTargetChanged
				}
				return nil
			})
			if mode == "same_root" {
				if err != nil || !s.directPasteOnly || s.unicodeText || !s.pasteText || s.element == old || element != s.element || s.directFinalReads != 1 || reads != 1 || s.directFinalDeadline != api.directDeadline {
					t.Fatalf("rebuild err=%v reads=%d pasteOnly=%t", err, reads, s.directPasteOnly)
				}
			} else if err == nil || s.element != old || element != old || reads > 1 || s.directFinalSent || errors.Is(err, ErrSentUnverified) {
				t.Fatalf("unsafe replacement: %v", err)
			}
		})
	}
}
