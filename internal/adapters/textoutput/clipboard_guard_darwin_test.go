//go:build darwin

package textoutput

import (
	"errors"
	"testing"
	"time"
)

func TestDirectClipboardRequiresKnownUnprotectedFocus(t *testing.T) {
	for _, mode := range []string{"safe", "unknown", "secure_subrole", "secure_role", "secure_event", "protected", "ancestor", "read_error"} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("")
			m.role = "AXTextField"
			m.secureEventInput = mode == "secure_event"
			m.secureSubrole = mode == "secure_subrole"
			if mode == "secure_role" {
				m.role = "AXSecureTextField"
			}
			f := m.newField(t, 0)
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				switch m.objects[a].text {
				case "AXContainsProtectedContent":
					if mode == "unknown" {
						return axErrorNoValue
					}
					if mode == "read_error" {
						return axErrorCannotComplete
					}
					var b uint8
					if mode == "protected" || e != f.element {
						b = 1
					}
					*out = m.alloc(markedMockObject{kind: "boolean", boolean: b})
					return 0
				case "AXParent":
					if mode == "ancestor" && e == f.element {
						*out = m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "parent"})
						return 0
					}
				}
				return m.copyAttributeValue(e, a, out)
			}
			err := requireExplicitlyUnprotectedPath(m.api, f.element)
			if mode == "safe" && err != nil || mode != "safe" && !errors.Is(err, ErrSecureInput) {
				t.Fatalf("retention safety: %v", err)
			}
		})
	}
}

func TestDirectRevokedBeforeAXWrite(t *testing.T) {
	allowed := true
	base := &nativeAPI{
		setMessagingTimeout: func(uintptr, float32) int32 { allowed = false; return 0 },
		setAttributeValue:   func(uintptr, uintptr, uintptr) int32 { t.Fatal("AX request after revocation"); return 0 },
	}
	api := budgetDirectFinalAX(base, 250*time.Millisecond)
	api.directGuard = &ClipboardGuard{allowed: func() bool { return allowed }}
	if err := nativeAXError("write", api.setAttributeValue(1, 2, 3)); !errors.Is(err, ErrTargetChanged) || api.directDeadline.IsZero() {
		t.Fatalf("write evidence %v", err)
	}
}

func TestSentWebPasteRetentionRequiresProtectedContentEvidence(t *testing.T) {
	for _, mode := range []string{"structural_unsupported", "leaf_unknown", "web_unknown", "group_unknown", "scroll_no_value", "window_error", "protected_window", "secure_leaf", "other_pid", "other_window", "no_web", "no_app"} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("")
			roles := map[string]string{"leaf": "AXGroup", "web": "AXWebArea", "scroll": "AXScrollArea", "group": "AXGroup", "window": "AXWindow", "app": "AXApplication"}
			parents := map[string]string{"leaf": "web", "web": "scroll", "scroll": "group", "group": "window", "window": "app"}
			if mode == "no_app" {
				delete(parents, "window")
			}
			if mode == "no_web" {
				parents["leaf"] = "scroll"
			}
			node := func(key string) uintptr {
				pid := m.pid
				if mode == "other_pid" && key == "scroll" {
					pid++
				}
				return m.alloc(markedMockObject{kind: "element", pid: pid, key: key})
			}
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				key := m.objects[e].key
				switch m.objects[a].text {
				case "AXRole":
					*out = m.alloc(markedMockObject{kind: "string", text: roles[key]})
				case "AXSubrole":
					if mode != "secure_leaf" || key != "leaf" {
						return axErrorNoValue
					}
					*out = m.alloc(markedMockObject{kind: "string", text: "AXSecureTextField"})
				case "AXParent":
					if parents[key] == "" {
						return axErrorNoValue
					}
					*out = node(parents[key])
				case "AXContainsProtectedContent":
					switch {
					case mode == key+"_unknown":
						return axErrorAttrUnsupported
					case key == "scroll" && mode == "scroll_no_value":
						return axErrorNoValue
					case key == "window" && mode == "window_error":
						return axErrorCannotComplete
					case key == "window" && mode == "protected_window":
						*out = m.alloc(markedMockObject{kind: "boolean", boolean: 1})
					case key == "scroll" || key == "window" || key == "app":
						return axErrorAttrUnsupported
					default:
						*out = m.alloc(markedMockObject{kind: "boolean"})
					}
				default:
					return axErrorAttrUnsupported
				}
				return axErrorSuccess
			}
			window := "window"
			if mode == "other_window" {
				window = "other"
			}
			leaf := node("leaf")
			err := requireUnprotectedWebPaste(m.api, leaf, m.pid, node(window))
			if (mode == "structural_unsupported") != (err == nil) {
				t.Fatalf("web retention: %v", err)
			}
			if !errors.Is(requireExplicitlyUnprotectedPath(m.api, leaf), ErrSecureInput) {
				t.Fatal("unsent automatic copy accepted incomplete protection evidence")
			}
		})
	}
}
