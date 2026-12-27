//go:build darwin

// [INPUT] Synthetic AX focus, frozen selection and an in-memory board.
// [OUTPUT] One-shot transaction and fixed identity rejection evidence.
// [POS] Direct paste identity regression.
package textoutput

import (
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

func TestPasteFrozenLeafIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Only the fixture knows which logical field owns the new AX leaf.
		// A switch can be programmatic and can remove the previous field.
		type observation struct {
			receipt      DeliveryDiagnostic
			reads, board []string
			posts        int
		}
		run := func(step string, adopted, sameField, oldLive bool) observation {
			t.Helper()
			m := newMarkedMockAX("abc")
			m.role = "AXTextField"
			m.selectedRange = nativeRange{location: 1, length: 1}
			element := func(key string) uintptr { return m.alloc(markedMockObject{kind: "element", pid: m.pid, key: key}) }
			var o observation
			m.api.eventCounter = func(int32, uint32) uint32 { return 0 }
			m.api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				name := m.objects[a].text
				key := m.objects[e].key
				o.reads = append(o.reads, key+"/"+name)
				if key == "A" && name == "AXRole" && !oldLive {
					return axErrorInvalidUIElement
				}
				if key == "B" && name == "AXSelectedTextRange" && !adopted {
					return axErrorNoValue
				}
				return m.copyAttributeValue(e, a, out)
			}
			api := budgetDirectFinalAX(m.api, directFinalAXBudget)
			// One possible origin of the refetch. The original receipt does not
			// establish which AX operation failed.
			attempts := 0
			leaf, pid, reads, code, err := focusedDirectFinalElementWith(directFinalAXBudget, func(time.Duration) (uintptr, int32, error) {
				attempts++
				if adopted && attempts == 1 {
					return 0, 0, nativeAXError("focus", axErrorInvalidUIElement)
				}
				return element("A"), m.pid, nil
			})
			if err != nil || (reads == 1) != adopted || (code == -25202) != adopted {
				t.Fatal("refetch setup", err)
			}
			s := snapshot{
				processID: pid, processStart: 1, window: element("window"), element: leaf,
				directFinal: true, verifyAX: true, pasteText: true, directFinalDeadline: api.directDeadline,
				directFinalReads: reads, directFinalAXCode: code, directFinalRole: "editor",
				directFinalRoute: "pid_paste", directFinalStep: "capture_check",
			}
			defer func() {
				releaseCFReferences(api, s.element, s.window, s.selection)
				for id, n := range m.refs {
					if n != 0 {
						t.Errorf("ref %d balance %d", id, n)
					}
				}
				if len(m.doubleReleases) != 0 {
					t.Errorf("double releases %v", m.doubleReleases)
				}
			}()
			check := func(key string) error {
				fresh := s
				fresh.element, fresh.selection = element(key), 0
				err := firstDirectRead(api, &s, func() error { return checkPasteEditorSelection(api, &s, &fresh, fresh.element) })
				if err != nil {
					releaseCFReferences(api, fresh.element, fresh.selection)
					return err
				}
				releaseCFReferences(api, s.element, s.selection)
				s = fresh
				return nil
			}
			remaining, snapshotMS := int64(488), int64(27)
			expectedFlags := pasteOnlyRangeAdopted
			if !adopted {
				remaining, snapshotMS, expectedFlags = 371, 7, 0
				s.selection = m.alloc(markedMockObject{kind: "axvalue", rangeValue: m.selectedRange})
			}
			if err := check("A"); err != nil || s.selection == 0 || s.directPasteOnlyReasons != expectedFlags {
				t.Fatal("wrong initial selection", err)
			}
			// Model the observed remainder, not a measured duration for any one operation.
			elapsed := directFinalAXBudget - time.Duration(remaining)*time.Millisecond
			if adopted {
				elapsed -= time.Duration(snapshotMS) * time.Millisecond
			}
			time.Sleep(elapsed)
			board := &pasteBoardFixture{}
			board.read = func() { board.read = nil; time.Sleep(time.Duration(snapshotMS) * time.Millisecond) }
			tx := pasteTransaction{}
			key := "A"
			gate := func() error {
				s.directFinalStep = "before_borrow"
				if tx.pending != nil {
					s.directFinalStep = "before_post"
				}
				if step == s.directFinalStep {
					key = "B"
				}
				if err := beginDirectWriteProof(api, &s); err != nil {
					return err
				}
				return check(key)
			}
			post := func() error {
				o.posts++
				if key == "B" && !sameField {
					t.Error("paste reached a different field")
				}
				return nil
			}
			err = tx.runWithReadWaitGuarded(board, "x", false, gate, post, func() {}, pasteChecks{
				beforeSnapshot: func() error { return checkDirectFinalBudget(api) },
				afterSnapshot:  func(start time.Time, elapsed time.Duration) error { return checkPasteSnapshot(api, &s, start, elapsed) },
			})
			o.board = board.log
			if tx.pending != nil || len(board.items) != 0 {
				t.Fatal("board lease survived")
			}
			if step == "" {
				if err != nil || o.posts != 1 || board.count != 2 {
					t.Fatal("stable editor", err, o)
				}
				return o
			}
			err = annotateDirectFinalError(err, s, "post", "pid_paste", "pid_paste")
			d := DeliveryDiagnostics(err)
			o.receipt = d
			t.Logf("step=%s sameField=%t oldLive=%t posts=%d board=%v reads=%v receipt=%+v", step, sameField, oldLive, o.posts, o.board, o.reads, d)
			wantErr := ErrFocusedElementChanged
			if !adopted && !oldLive {
				wantErr = ErrSelectionChanged
			}
			if !errors.Is(err, wantErr) || IsTransientFocusError(err) || !d.PasteRejectedBeforeSend() || d.Step != step || o.posts != 0 ||
				d.RefetchAdopted != adopted || d.FirstAXCode != code || d.RemainingMS != remaining || d.ClipboardSnapshotMS != snapshotMS ||
				step == "before_borrow" && board.count != 0 || step == "before_post" && board.count != 2 {
				t.Fatal("unexpected gate", err, o)
			}
			var replacementReads int
			for _, name := range o.reads {
				if name == "B/AXSelectedTextRange" {
					replacementReads++
				}
			}
			if replacementReads != 0 && (oldLive || adopted) || !oldLive && !adopted && replacementReads != 1 {
				t.Fatal("unexpected range read on replacement", o.reads)
			}
			if !oldLive && (d.GapSkip != "identity" || d.SameLeaf != "no" || d.SameRoot != "not_applicable" || d.RangeSource != "leaf" || d.RetryReadResult != "skipped") {
				t.Fatal("wrong identity path", d)
			}
			return o
		}
		for _, adopted := range []bool{true, false} {
			run("", adopted, true, true)
			for _, step := range []string{"before_borrow", "before_post"} {
				rebuild := run(step, adopted, true, false)
				switched := run(step, adopted, false, false)
				live := run(step, adopted, false, true)
				if !reflect.DeepEqual(rebuild, switched) {
					t.Fatal("indistinguishable AX histories diverged")
				}
				reason, pasteOnly := "missing_selection", "control_changed"
				if adopted {
					reason, pasteOnly = "target_changed", "range_adopted"
				}
				d := rebuild.receipt
				if d.Reason != reason || d.PasteOnlyReason != pasteOnly || d.PreviousEditor != "invalidated" || d.LastAXCode != d.FirstAXCode {
					t.Errorf("%s: lost frozen range or invalid predecessor evidence: %+v", step, d)
				}
				if d := live.receipt; d.PreviousEditor != "live" || d.SameLeaf != "no" || d.SameRoot != "not_applicable" || d.GapSkip != "none" || d.Reason != "target_changed" {
					t.Errorf("%s: lost live field conflict: %+v", step, d)
				}
			}
		}
	})
}
