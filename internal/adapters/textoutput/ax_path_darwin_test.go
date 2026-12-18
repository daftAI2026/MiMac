package textoutput

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// Every parent lookup creates a new reference, even when an edge loops.
func TestDirectProtectionPath(t *testing.T) {
	for _, tc := range []struct {
		name   string
		depth  int
		cause  error
		reason string
	}{
		{"clean", 31, nil, ""}, {"clean", 32, nil, ""}, {"clean", 33, nil, ""}, {"clean", 48, nil, ""}, {"clean", 64, nil, ""},
		{"cycle", 3, ErrProtectionUnknown, "path_cycle"}, {"malformed", 34, ErrProtectionUnknown, "path_invalid"},
		{"secure", 48, ErrSecureInput, "secure_field"}, {"protected", 48, ErrSecureInput, "protected_content"},
		{"readonly", 48, ErrNotEditable, ""}, {"button", 48, ErrNotEditable, ""}, {"disabled", 48, ErrNotEditable, ""},
		{"invalid", 48, ErrProtectionUnknown, "protection_invalid"}, {"limit", 600, ErrProtectionUnknown, "path_limit"},
		{"expired", 48, context.DeadlineExceeded, ""},
	} {
		t.Run(tc.name+strconv.Itoa(tc.depth), func(t *testing.T) {
			m := newMarkedMockAX("")
			m.role = "AXGroup"
			m.api.axElementGetTypeID = func() uintptr { return 14 }
			node := func(n int) uintptr {
				return m.alloc(markedMockObject{kind: "element", pid: m.pid, key: strconv.Itoa(n)})
			}
			count := 0
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				n, _ := strconv.Atoi(m.objects[e].key)
				name := m.objects[a].text
				if name == "AXParent" {
					count++
					switch {
					case count > tc.depth+1:
						t.Fatal("unbounded walk")
					case n == tc.depth && tc.name == "cycle":
						*out = node(2)
					case n == tc.depth:
						return axErrorNoValue
					case n == 33 && tc.name == "malformed":
						*out = m.alloc(markedMockObject{kind: "string"})
					default:
						*out = node(n + 1)
					}
					return 0
				}
				if n == 33 {
					switch tc.name + "/" + name {
					case "secure/AXSubrole":
						*out = m.alloc(markedMockObject{kind: "string", text: "AXSecureTextField"})
					case "button/AXRole":
						*out = m.alloc(markedMockObject{kind: "string", text: "AXButton"})
					case "protected/AXContainsProtectedContent", "readonly/AXReadOnly":
						*out = m.alloc(markedMockObject{kind: "boolean", boolean: 1})
					case "disabled/AXEnabled":
						*out = m.alloc(markedMockObject{kind: "boolean"})
					case "invalid/AXContainsProtectedContent":
						*out = m.alloc(markedMockObject{kind: "string"})
					default:
						return m.copyAttributeValue(e, a, out)
					}
					return 0
				}
				return m.copyAttributeValue(e, a, out)
			}
			if tc.name == "expired" {
				m.api.directDeadline = time.Now().Add(-time.Millisecond)
			}
			leaf := node(1)
			defer m.release(leaf)
			err := m.api.checkProtectedPath(leaf, true)
			if !errors.Is(err, tc.cause) || tc.reason != "" && DeliveryDiagnostics(err).Reason != tc.reason || err == nil && count != tc.depth || len(m.doubleReleases) > 0 {
				t.Fatalf("nodes=%d err=%v diagnostic=%+v double=%v", count, err, DeliveryDiagnostics(err), m.doubleReleases)
			}
			if tc.name == "clean" {
				count = 0
				window := node(tc.depth)
				defer m.release(window)
				if err := verifyWindowAncestor(m.api, leaf, window); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
