//go:build darwin

// [INPUT] Frozen leaf and replacement range observations.
// [OUTPUT] Conflict, drift and unchanged-editor decisions.
// [POS] Selection proof after a previous editor invalidation.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"testing"
)

// The responder has already ruled out a live predecessor. Destroying A
// and focusing sibling B can return the same range as rebuilding A.
func TestFrozenConcreteEditorReplacement(t *testing.T) {
	for _, phase := range []string{"capture_check", "before_borrow", "before_post"} {
		t.Run(phase, func(t *testing.T) {
			for _, tc := range []struct {
				name, role, key string
				offset          int64
				want            error
			}{
				{"equal range on new leaf", "editor", "B", 1, ErrFocusedElementChanged},
				{"same editor", "editor", "original-editor", 1, nil},
				{"moved range", "editor", "B", 2, ErrSelectionChanged},
				{"opaque wrapper", "container", "B", 1, nil},
			} {
				t.Run(tc.name, func(t *testing.T) {
					m := newMarkedMockAX("abc")
					a := m.newField(t, 0)
					selected := m.alloc(markedMockObject{kind: "axvalue", rangeValue: nativeRange{location: 1, length: 1}})
					state := snapshot{directFinal: true, directFinalRoute: "pid_paste", directFinalStep: phase, directFinalRole: tc.role, element: a.element, selection: selected}
					fresh := state
					fresh.element = m.alloc(markedMockObject{kind: "element", pid: m.pid, key: tc.key})
					fresh.selection = 0
					m.selectedRange = nativeRange{location: tc.offset, length: 1}
					err := pasteSelection(m.api, state, &fresh, fresh.element)
					defer releaseCFReferences(m.api, selected, fresh.element, fresh.selection)
					if !errors.Is(err, tc.want) || IsTransientFocusError(err) {
						t.Fatalf("got %v, want %v", err, tc.want)
					}
				})
			}
		})
	}
}
