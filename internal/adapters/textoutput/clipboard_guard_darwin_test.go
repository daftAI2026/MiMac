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
