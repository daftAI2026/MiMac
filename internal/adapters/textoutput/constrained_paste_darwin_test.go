package textoutput

import (
	"errors"
	"testing"
	"time"
)

func TestDirectMissingProtectionPaste(t *testing.T) {
	for _, mode := range []string{"unsupported", "no_value", "AXWebArea", "AXScrollArea", "AXUnknown", "null", "self", "sibling", "other_pid", "other_window", "container_root", "root_unfocused", "root_unknown", "protected", "button", "disabled", "readonly", "non_direct", "marker", "unicode", "AXFocused", "AXIsEditable", "AXEnabled", "AXReadOnly", "AXContainsProtectedContent", "AXRole", "AXSubrole", "capture_check", "before_borrow", "before_post"} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("")
			api := m.api
			api.axElementGetTypeID = func() uintptr { return 14 }
			node := func(key string) uintptr { return m.alloc(markedMockObject{kind: "element", pid: m.pid, key: key}) }
			secure := false
			api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				k, name := m.objects[e].key, m.objects[a].text
				str := func(s string) { *out = m.alloc(markedMockObject{kind: "string", text: s}) }
				boolean := func(b bool) {
					v := uint8(0)
					if b {
						v = 1
					}
					*out = m.alloc(markedMockObject{kind: "boolean", boolean: v})
				}
				if k == "leaf" && mode == name {
					if name == "AXRole" || name == "AXSubrole" {
						boolean(true)
					} else {
						str("invalid")
					}
					return 0
				}
				switch name {
				case "AXRole":
					switch {
					case k == "leaf" && (mode == "AXUnknown" || mode == "AXWebArea" || mode == "AXScrollArea"):
						str(mode)
					case k == "root" && mode != "container_root":
						str("AXTextArea")
					case k == "middle" && mode == "button":
						str("AXButton")
					default:
						str("AXGroup")
					}
				case "AXSubrole":
					if secure && k == "root" {
						str("AXSecureTextField")
					} else {
						return axErrorNoValue
					}
				case "AXContainsProtectedContent":
					if k == "leaf" {
						switch mode {
						case "no_value":
							return axErrorNoValue
						case "null":
							return 0
						default:
							return axErrorAttrUnsupported
						}
					}
					if k == "root" && mode == "root_unknown" {
						return axErrorNoValue
					}
					boolean(k == "root" && mode == "protected")
				case "AXWindow":
					if mode == "other_window" && k == "root" {
						*out = node("wrong")
					} else {
						*out = node("window")
					}
				case "AXParent":
					switch k {
					case "leaf":
						*out = node("middle")
					case "middle":
						*out = node("root")
					default:
						return axErrorNoValue
					}
				case "AXIsEditable":
					boolean(true)
				case "AXFocused":
					boolean(k != "root" || mode != "root_unfocused")
				case "AXEnabled":
					boolean(k != "middle" || mode != "disabled")
				case "AXReadOnly":
					boolean(k == "middle" && mode == "readonly")
				default:
					return axErrorAttrUnsupported
				}
				return 0
			}
			root := node("root")
			switch mode {
			case "self", "sibling":
				m.release(root)
				key := "leaf"
				if mode == "sibling" {
					key = "sibling"
				}
				root = node(key)
			case "other_pid":
				m.release(root)
				root = m.alloc(markedMockObject{kind: "element", pid: m.pid + 1, key: "root"})
			}
			s := snapshot{directFinal: mode != "non_direct", verifyAX: true, element: node("leaf"), window: node("window"), processID: m.pid, directFinalRoot: root, axTimeout: 250 * time.Millisecond, unicodeText: mode == "unicode"}
			if mode == "marker" {
				s.marker = node("marker")
			}
			defer func() {
				releaseCFReferences(api, s.element, s.window, root, s.marker)
				for ref, n := range m.refs {
					if n != 0 {
						t.Errorf("leaked ref=%d", ref)
					}
				}
				if len(m.doubleReleases) > 0 {
					t.Fatal(m.doubleReleases)
				}
			}()
			probe, err := captureDirectCapability(api, &s)
			switch mode {
			case "unsupported", "no_value", "AXWebArea", "AXScrollArea", "AXUnknown", "capture_check", "before_borrow", "before_post":
				if err != nil || probe || !s.directPasteOnly || !s.directRequiresRoot || directFinalTransport(s) != "pid_paste" || !errors.Is(safePasteboardRetention(api, s, true), ErrProtectionUnknown) {
					t.Fatal("missing PID-only restriction", err)
				}
				lost := annotateDirectFinalError(ErrNoFocusedElement, s, "capture", "capture_focus", "pid_paste")
				if !errors.Is(lost, ErrProtectionUnknown) || !errors.Is(lost, ErrNoFocusedElement) || DeliveryDiagnostics(lost).Reason != "no_focus" {
					t.Fatal("lost focus allowed recovery", lost)
				}
				for _, step := range []string{"capture_check", "before_borrow", "before_post"} {
					s.directFinalStep = step
					secure = mode == step
					fresh := s
					err := validateContainerPaste(api, &s, &fresh)
					if secure {
						if !errors.Is(err, ErrSecureInput) || DeliveryDiagnostics(err).Reason != "secure_field" {
							t.Fatalf("missed password: %v", err)
						}
						break
					}
					if err != nil || !fresh.directPasteOnly {
						t.Fatal(err)
					}
				}
			case "AXEnabled", "AXIsEditable", "AXReadOnly", "AXFocused":
				if DeliveryDiagnostics(err).Reason != "invalid_attribute" || errors.Is(err, ErrSecureInput) {
					t.Fatal(DeliveryDiagnostics(err))
				}
			default:
				if err == nil || probe || s.pasteText {
					t.Fatal("unsafe fallback", err)
				}
			}
		})
	}
}
