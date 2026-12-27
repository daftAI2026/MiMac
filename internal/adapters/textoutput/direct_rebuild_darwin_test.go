//go:build darwin

package textoutput

import (
	"errors"
	"testing"
	"time"
)

func TestDirectCapabilityRebuildAfterInvalidNode(t *testing.T) {
	for _, mode := range []string{
		"same_root", "same_leaf", "ancestor", "ancestor_same", "no_root", "native_setter", "marker_probe", "dead_root", "wrapper_root",
		"old_live", "old_unknown", "ancestor_live", "other_root", "cross_pid", "cross_window", "restarted",
		"protected", "protected_parent", "secure_input", "wrong_role", "readonly", "disabled", "menu_parent",
		"marker_changed", "range_changed", "unknown_identity", "expired", "already_retried", "second_failure",
		"input_changed", "input_during", "already_sent", "locked", "timeout_switch",
	} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("前😀后")
			m.role = "AXTextField"
			m.selectedRange = nativeRange{location: 3}
			obj := func(key string) uintptr { return m.alloc(markedMockObject{kind: "element", pid: m.pid, key: key}) }
			old, window := obj("old"), obj("window")
			m.focusedKey = "replacement"
			parent := mode == "ancestor" || mode == "ancestor_live" || mode == "ancestor_same"
			if mode == "same_leaf" || mode == "ancestor_same" {
				m.focusedKey = "old"
			}
			var events uint32
			m.api.eventCounter = func(int32, uint32) uint32 { return events }
			m.selectedTextSettable = mode == "native_setter" || mode == "marker_probe" || mode == "menu_parent"
			m.api.copyParameterizedNames = func(e uintptr, _ *uintptr) int32 {
				if mode == "marker_probe" && e == old {
					return axErrorInvalidUIElement
				}
				return axErrorNoValue
			}
			m.api.axElementGetTypeID = func() uintptr { return 14 }
			m.api.isProcessTrusted = func() uint8 { return 1 }
			reads := 0
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				name := m.objects[a].text
				key := m.objects[e].key
				if name == "AXFocusedUIElement" {
					reads++
				}
				if name == "AXFocusedUIElement" && mode == "cross_pid" {
					*out = m.alloc(markedMockObject{kind: "element", pid: m.pid + 1, key: "replacement"})
					return 0
				}
				if key == "old" && reads == 0 {
					if !parent && mode != "marker_probe" && name == "AXSubrole" {
						return axErrorInvalidUIElement
					}
					if parent && name == "AXParent" {
						*out = obj("ancestor")
						return 0
					}
				}
				if key == "ancestor" || mode == "second_failure" && key == "replacement" {
					return axErrorInvalidUIElement
				}
				if reads > 0 && key == "old" && name == "AXRole" && m.focusedKey != "old" {
					switch mode {
					case "old_unknown":
						return axErrorCannotComplete
					case "old_live", "ancestor_live":
					default:
						return axErrorInvalidUIElement
					}
				}
				if key == "replacement" && name == "AXParent" && (mode == "protected_parent" || mode == "menu_parent") {
					*out = obj("secret")
					return 0
				}
				if key == "secret" && name == "AXRole" && mode == "menu_parent" {
					*out = m.alloc(markedMockObject{kind: "string", text: "AXMenuItem"})
					return 0
				}
				if key == "replacement" && name == "AXReadOnly" && mode == "readonly" {
					*out = m.alloc(markedMockObject{kind: "boolean", boolean: 1})
					return 0
				}
				if key == "replacement" && name == "AXEnabled" && mode == "disabled" {
					*out = m.alloc(markedMockObject{kind: "boolean"})
					return 0
				}
				if key == "secret" && name == "AXSubrole" && mode == "protected_parent" {
					*out = m.alloc(markedMockObject{kind: "string", text: "AXSecureTextField"})
					return 0
				}
				if key == "root" && name == "AXRole" {
					switch mode {
					case "dead_root":
						return axErrorInvalidUIElement
					case "wrapper_root":
						*out = m.alloc(markedMockObject{kind: "string", text: "AXGroup"})
						return 0
					}
				}
				if name == "AXEditableAncestor" && mode == "no_root" {
					return axErrorAttrUnsupported
				}
				if name == "AXWindow" && mode == "input_during" {
					events++
				}
				if name == "AXEditableAncestor" {
					if (mode == "other_root" || mode == "dead_root" || mode == "wrapper_root") && reads > 0 {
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
			s := snapshot{element: old, processID: m.pid, processStart: 1, window: window, directFinal: true, verifyAX: true, axTimeout: 250 * time.Millisecond, directFinalDeadline: api.directDeadline, directFinalStep: "capability"}
			defer func() {
				releaseCFReferences(api, s.element, s.directFinalRoot, s.editableRoot, window, s.selection, s.marker)
				for id, n := range m.refs {
					if n != 0 {
						t.Errorf("leaked ref %d: %d", id, n)
					}
				}
				if len(m.doubleReleases) > 0 {
					t.Errorf("double releases %v", m.doubleReleases)
				}
			}()
			cause := readDirectCapability(api, &s)
			if DeliveryDiagnostics(cause).AXCode != axErrorInvalidUIElement {
				t.Fatalf("bad fault: %v", cause)
			}
			if parent && api.directAXDepth != 2 {
				t.Fatalf("fault depth=%d", api.directAXDepth)
			}
			switch mode {
			case "unknown_identity":
				s.processStart = 0
			case "already_sent":
				s.directFinalSent = true
			case "locked":
				s.capturedAt = time.Now()
			case "timeout_switch":
				cause = nativeAXError("timeout", axErrorCannotComplete)
			case "protected":
				m.secureSubrole = true
			case "secure_input":
				m.secureEventInput = true
			case "input_changed":
				events++
			case "wrong_role":
				m.role = "AXButton"
			case "expired":
				api.directDeadline = time.Now().Add(-time.Second)
				s.directFinalDeadline = api.directDeadline
			case "already_retried":
				s.directFinalReads = 1
			case "marker_changed":
				s.marker = obj("marker")
			case "range_changed":
				s.selection = m.alloc(markedMockObject{kind: "axvalue", rangeValue: nativeRange{location: 1}})
			}
			wantFirstAXStep := "capability"
			if mode == "marker_probe" {
				wantFirstAXStep = "text_capability"
			}
			if s.directFinalFirstAXStep != wantFirstAXStep {
				t.Fatalf("first AX step=%q, want %q source", s.directFinalFirstAXStep, wantFirstAXStep)
			}
			s.unicodeText = true
			element := old
			err := retryDirectFinalRead(api, &s, &element, cause, func() error { t.Fatal("reused failed closure"); return nil }, func(_ *nativeAPI, a directFinalAnchor, _ time.Duration) error {
				if a.processID != m.pid || a.window != window || a.processStart != 1 || mode == "restarted" {
					return ErrTargetChanged
				}
				return nil
			})
			switch mode {
			case "same_root", "same_leaf", "ancestor_same", "ancestor", "no_root", "native_setter", "marker_probe", "dead_root", "wrapper_root":
				paste := !m.selectedTextSettable
				if err != nil || s.directPasteOnly != paste || s.unicodeText || s.pasteText != paste ||
					(s.directFinalRoot == 0) != (mode == "no_root") || s.element == old || element != s.element ||
					s.directFinalReads != 1 || reads != 1 || s.directFinalDeadline != api.directDeadline || s.directFinalFirstAXStep != wantFirstAXStep {
					t.Fatalf("rebuild err=%v reads=%d pasteOnly=%t", err, reads, s.directPasteOnly)
				}
			default:
				if err == nil || s.element != old || element != old || reads > 1 || s.directFinalSent != (mode == "already_sent") || errors.Is(err, ErrSentUnverified) {
					t.Fatalf("unsafe replacement: %v", err)
				}
				if (mode == "protected" || mode == "secure_input" || mode == "protected_parent") && !errors.Is(err, ErrSecureInput) {
					t.Fatalf("lost protection rejection: %v", err)
				}
			}
		})
	}
}
