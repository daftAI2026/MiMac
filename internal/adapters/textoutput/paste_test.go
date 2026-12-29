// [INPUT] 剪贴板代次和目标资格
// [OUTPUT] 借板、提交与有条件恢复
// [POS] 剪贴板租约和恢复事务回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

type pasteBoardFixture struct {
	count int
	items []pasteboardItem
	log   []string
	read  func()
	err   error
}

func (b *pasteBoardFixture) changeCount() int { return b.count }

func (b *pasteBoardFixture) readItems() ([]pasteboardItem, error) {
	b.log = append(b.log, "snapshot")
	items := b.items
	if b.read != nil {
		b.read()
	}
	return items, b.err
}

func (b *pasteBoardFixture) replace(expected int, items []pasteboardItem) (int, error) {
	if expected != b.count {
		return expected, ErrClipboardChanged
	}
	b.count++
	b.items = items
	b.log = append(b.log, "write")
	return b.count, nil
}

func (b *pasteBoardFixture) owns(count int, lease string) bool {
	return count == b.count && len(b.items) == 1 &&
		slices.ContainsFunc(b.items[0], func(f pasteboardFlavor) bool {
			return f.kind == pasteLeaseType && string(f.data) == lease
		})
}

func TestPasteTransaction(t *testing.T) {
	original := []pasteboardItem{
		{{kind: "public.utf8-plain-text", data: []byte("原文")}, {kind: "public.rtf", data: []byte{0, 1, 255}}},
		{{kind: "public.png", data: []byte{0, 3}}, {kind: "test.empty", data: []byte{}}},
	}
	for _, tc := range []struct {
		name        string
		keep        bool
		initialErr  error
		focusError  error
		postErr     error
		snapshotErr error
		driftOnRead bool
		userCopy    bool
		wantErr     error
		wantLog     []string
	}{
		{name: "round trip", wantLog: []string{"check", "snapshot", "write", "check", "post", "wait", "write", "snapshot"}},
		{name: "keep transcript", keep: true, wantLog: []string{"check", "snapshot", "write", "check", "post", "wait"}},
		{name: "user copy during wait", userCopy: true, wantLog: []string{"check", "snapshot", "write", "check", "post", "wait"}},
		{name: "user copy with keep", keep: true, userCopy: true, wantLog: []string{"check", "snapshot", "write", "check", "post", "wait"}},
		{name: "selection moved with retention", keep: true, focusError: ErrSelectionChanged, wantErr: ErrSelectionChanged, wantLog: []string{"check", "snapshot", "write", "check"}},
		{name: "selection moved without retention", focusError: ErrSelectionChanged, wantErr: ErrSelectionChanged, wantLog: []string{"check", "snapshot", "write", "check", "write", "snapshot"}},
		{name: "secure input with retention", keep: true, focusError: ErrSecureInput, wantErr: ErrSecureInput, wantLog: []string{"check", "snapshot", "write", "check", "write", "snapshot"}},
		{name: "focus moved after write", keep: true, focusError: ErrTargetChanged, wantErr: ErrTargetChanged, wantLog: []string{"check", "snapshot", "write", "check", "write", "snapshot"}},
		{name: "permission denied before snapshot", initialErr: ErrPostEventPermissionDenied, wantErr: ErrPostEventPermissionDenied, wantLog: []string{"check"}},
		{name: "password before snapshot", initialErr: ErrSecureInput, wantErr: ErrSecureInput, wantLog: []string{"check"}},
		{name: "final PID moved before key pair", postErr: ErrTargetChanged, wantErr: ErrTargetChanged, wantLog: []string{"check", "snapshot", "write", "check", "post", "write", "snapshot"}},
		{name: "password after write", focusError: ErrSecureInput, wantErr: ErrSecureInput, wantLog: []string{"check", "snapshot", "write", "check", "write", "snapshot"}},
		{name: "unavailable flavor", snapshotErr: ErrClipboardUnavailable, wantErr: ErrClipboardSnapshotUnavailable, wantLog: []string{"check", "snapshot"}},
		{name: "user copy during snapshot", driftOnRead: true, wantErr: ErrClipboardChanged, wantLog: []string{"check", "snapshot"}},
		{name: "user copy during unavailable snapshot", driftOnRead: true, snapshotErr: ErrClipboardUnavailable, wantErr: ErrClipboardChanged, wantLog: []string{"check", "snapshot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := &pasteBoardFixture{count: 4, items: original, err: tc.snapshotErr}
			var guard *ClipboardGuard
			if tc.keep {
				guard = newClipboardGuard(board, func() bool { return true }, func() bool { return true }, func() error { return nil }, nil)
			}
			external := []pasteboardItem{{{kind: pasteTextType, data: []byte("新复制")}}}
			copyNew := func() { board.count++; board.items = external }
			if tc.driftOnRead {
				board.read = copyNew
			}
			checks := 0
			check := func() error {
				board.log = append(board.log, "check")
				checks++
				if checks == 2 {
					return tc.focusError
				}
				return tc.initialErr
			}
			post := func() error {
				board.log = append(board.log, "post")
				if len(board.items) != 1 || len(board.items[0]) != 4 {
					t.Fatalf("paste flavors = %v", board.items)
				}
				got := map[string]string{}
				for _, f := range board.items[0] {
					got[f.kind] = string(f.data)
				}
				if got["public.utf8-plain-text"] != "听写" || got[pasteLeaseType] == "" {
					t.Fatalf("paste values = %v", got)
				}
				for _, kind := range []string{"org.nspasteboard.TransientType", "org.nspasteboard.ConcealedType"} {
					if _, ok := got[kind]; !ok {
						t.Fatalf("missing marker %q", kind)
					}
				}
				return tc.postErr
			}
			tx := pasteTransaction{wait: func() {
				board.log = append(board.log, "wait")
				if tc.userCopy {
					copyNew()
				}
			}}
			if err := tx.runWithReadWaitGuarded(board, "听写", tc.keep, check, post, tx.wait, pasteChecks{guard: guard, safeToRetain: func() error { return nil }}); !errors.Is(err, tc.wantErr) {
				t.Fatalf("run error = %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(board.log, tc.wantLog) {
				t.Fatalf("operations = %v, want %v", board.log, tc.wantLog)
			}
			if tc.userCopy || tc.driftOnRead {
				if !reflect.DeepEqual(board.items, external) {
					t.Fatalf("external copy overwritten: %v", board.items)
				}
			} else if tc.keep && (tc.wantErr == nil || tc.wantErr == ErrSelectionChanged) {
				if string(board.items[0][0].data) != "听写" {
					t.Fatalf("transcript missing: %v", board.items)
				}
			} else if !reflect.DeepEqual(board.items, original) {
				t.Fatalf("original changed: %v", board.items)
			}
		})
	}
}

func TestPasteKeepRequiresPressGenerationAndCurrentAuthorization(t *testing.T) {
	original := []pasteboardItem{{{kind: "public.rtf", data: []byte("copied before final")}}}
	for _, tc := range []struct {
		name            string
		external        bool
		allowed         bool
		keep            bool
		revokeAfterSend string
		wantStatus      string
	}{
		{name: "current opt in retains", allowed: true, keep: true, wantStatus: "retained"},
		{name: "preference revoked restores", allowed: true, keep: false, wantStatus: "restored"},

		{name: "new copy after press restores newer source", external: true, allowed: true, keep: true, wantStatus: "restored"},
		{name: "preference revoked after dispatch", allowed: true, keep: true, revokeAfterSend: "keep", wantStatus: "restored"},
		{name: "press revoked after dispatch", allowed: true, keep: true, revokeAfterSend: "allowed", wantStatus: "restored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := &pasteBoardFixture{count: 20, items: original}
			allowed, keep := tc.allowed, tc.keep
			guard := newClipboardGuard(board, func() bool { return allowed }, func() bool { return keep }, func() error { return nil }, nil)
			if tc.external {
				board.count++
				board.items = []pasteboardItem{{{kind: pasteTextType, data: []byte("new user copy")}}}
			}
			tx := pasteTransaction{wait: func() {
				switch tc.revokeAfterSend {
				case "keep":
					keep = false
				case "allowed":
					allowed = false
				}
			}}
			err := tx.runWithReadWaitGuarded(board, "synthetic final", true, func() error { return nil }, func() error { return nil }, tx.wait, pasteChecks{guard: guard, safeToRetain: func() error { return nil }})
			if err != nil {
				t.Fatalf("transaction = %v", err)
			}
			if got := guard.Disposition(); got != tc.wantStatus {
				t.Fatalf("disposition = %q, want %q", got, tc.wantStatus)
			}
			if tc.wantStatus == "retained" {
				if got := string(board.items[0][0].data); got != "synthetic final" {
					t.Fatalf("clipboard = %q", got)
				}
			} else {
				want := original
				if tc.external {
					want = []pasteboardItem{{{kind: pasteTextType, data: []byte("new user copy")}}}
				}
				if !samePasteboardItems(want, board.items) {
					t.Fatalf("clipboard = %v, want %v", board.items, want)
				}
			}
		})
	}
}

func TestPasteSafetyRefusalAfterDispatchOnlyRestores(t *testing.T) {
	original := []pasteboardItem{{{kind: "public.rtf", data: []byte("source")}}}
	board := &pasteBoardFixture{count: 41, items: original}
	guard := newClipboardGuard(board, func() bool { return true }, func() bool { return true }, nil, nil)
	posts := 0
	tx := pasteTransaction{wait: func() {}}
	err := tx.runWithReadWaitGuarded(board, "already posted", true, func() error { return nil }, func() error {
		posts++
		return nil
	}, tx.wait, pasteChecks{guard: guard, safeToRetain: func() error { return ErrSecureInput }})
	if err != nil || posts != 1 {
		t.Fatalf("result=%v, post count=%d, want successful cleanup after one post", err, posts)
	}
	if !samePasteboardItems(board.items, original) || guard.Disposition() != "restored" {
		t.Fatalf("cleanup left %v with disposition %q", board.items, guard.Disposition())
	}
}

func TestClipboardGuardCopyUsesPressGenerationAndDynamicGuards(t *testing.T) {
	original := []pasteboardItem{{{kind: "public.rtf", data: []byte("source")}}}
	for _, tc := range []struct {
		name       string
		changed    bool
		allowed    bool
		keep       bool
		safeErr    error
		wantErr    error
		wantStatus string
	}{
		{name: "copy with live opt in", allowed: true, keep: true, wantStatus: "retained"},
		{name: "new copy after press", changed: true, allowed: true, keep: true, wantErr: ErrClipboardChanged, wantStatus: "changed"},
		{name: "press revoked", allowed: false, keep: true, wantErr: ErrTargetChanged, wantStatus: "blocked"},
		{name: "preference revoked", allowed: true, keep: false, wantErr: ErrTargetChanged, wantStatus: "blocked"},
		{name: "secure input unknown or active", allowed: true, keep: true, safeErr: ErrSecureInput, wantErr: ErrSecureInput, wantStatus: "blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := &pasteBoardFixture{count: 31, items: original}
			allowed, keep := tc.allowed, tc.keep
			tx := pasteTransaction{wait: func() {}}
			guard := newClipboardGuard(board, func() bool { return allowed }, func() bool { return keep }, func() error { return tc.safeErr }, nil)

			if tc.changed {
				board.count++
				board.items = []pasteboardItem{{{kind: pasteTextType, data: []byte("external")}}}
			}
			// Exercise the same generation, lease and revalidation rules without
			// touching a system clipboard.
			err := guard.copyUsingTransaction(&tx, "recovery")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("copy error = %v, want %v", err, tc.wantErr)
			}
			if status := guard.Disposition(); status != tc.wantStatus {
				t.Fatalf("disposition = %q, want %q", status, tc.wantStatus)
			}
			if tc.changed {
				if got := string(board.items[0][0].data); got != "external" {
					t.Fatalf("new external copy was overwritten: %q", got)
				}
			} else if tc.wantErr == nil {
				if got := string(board.items[0][0].data); got != "recovery" {
					t.Fatalf("recovery copy = %q", got)
				}
			} else if !samePasteboardItems(original, board.items) {
				t.Fatalf("blocked recovery changed clipboard: %v", board.items)
			}
		})
	}
}

func TestPasteKeepSelectionConflictRejectsUnsafeRetention(t *testing.T) {
	original := []pasteboardItem{{{kind: "public.rtf", data: []byte("original")}}}
	board := &pasteBoardFixture{count: 12, items: original}
	tx := pasteTransaction{wait: func() {}}
	guard := newClipboardGuard(board, func() bool { return true }, func() bool { return true }, nil, nil)
	err := tx.runWithReadWaitGuarded(board, "synthetic final", true, func() error {
		if tx.pending != nil {
			// Simulate a selected-range conflict after the payload was acquired.
			return ErrSelectionChanged
		}
		return nil
	}, func() error { return nil }, tx.wait, pasteChecks{guard: guard, safeToRetain: func() error { return ErrSecureInput }})
	if !errors.Is(err, ErrSelectionChanged) || !errors.Is(err, ErrSecureInput) {
		t.Fatalf("paste result = %v, want selection conflict and unsafe protection", err)
	}
	if !samePasteboardItems(board.items, original) {
		t.Fatalf("unsafe retention left the transcript on the pasteboard: %v", board.items)
	}
}

func TestPasteTransactionSerializesRapidFinals(t *testing.T) {
	original := []pasteboardItem{{{kind: "public.png", data: []byte{1, 3, 5}}}}
	board := &pasteBoardFixture{count: 4, items: original}
	board.read = func() {
		if !reflect.DeepEqual(board.items, original) {
			t.Error("temporary transcript was captured as user clipboard")
		}
	}
	firstSent, releaseFirst := make(chan struct{}), make(chan struct{})
	firstReturned := make(chan struct{})
	tx := pasteTransaction{wait: func() {
		if string(board.items[0][0].data) == "first" {
			close(firstSent)
			<-releaseFirst
		}
	}}
	run := func(sentence string) {
		err := tx.run(board, sentence, false, func() error { return nil }, func() error {
			if string(board.items[0][0].data) != sentence {
				t.Error("paste carried another transaction's text")
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	go func() {
		defer close(firstReturned)
		run("first")
	}()
	select {
	case <-firstSent:
	case <-firstReturned:
		t.Fatal("first transaction returned without posting")
	}
	var wg sync.WaitGroup
	secondStarted := make(chan struct{})
	wg.Go(func() {
		close(secondStarted)
		run("second")
	})
	<-secondStarted
	if tx.mu.TryLock() {
		t.Error("first transaction released ownership before restoration")
		tx.mu.Unlock()
	}
	close(releaseFirst)
	<-firstReturned
	wg.Wait()
	if !reflect.DeepEqual(board.items, original) {
		t.Fatalf("final clipboard = %v", board.items)
	}
}

func TestPasteQueuedFinalInheritsOriginalSnapshot(t *testing.T) {
	for _, scenario := range []string{"handoff", "user copy", "secure successor"} {
		t.Run(scenario, func(t *testing.T) {
			original := []pasteboardItem{{{kind: "public.png", data: []byte{1, 3, 5}}}}
			copied := []pasteboardItem{{{kind: pasteTextType, data: []byte("user copy")}}}
			board := &pasteBoardFixture{count: 4, items: original}
			firstPosted, releaseFirst := make(chan struct{}), make(chan struct{})
			tx := pasteTransaction{wait: func() {
				if string(board.items[0][0].data) == "first" {
					close(firstPosted)
					<-releaseFirst
					if scenario == "user copy" {
						board.count++
						board.items = copied
					}
				}
			}}
			pass := func() error { return nil }
			var first, second error
			firstDone, secondDone := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(firstDone)
				first = tx.run(board, "first", false, pass, pass)
			}()
			<-firstPosted
			go func() {
				defer close(secondDone)
				second = tx.run(board, "second", false, func() error {
					if scenario == "secure successor" {
						return ErrSecureInput
					}
					return nil
				}, func() error {
					if got := string(board.items[0][0].data); got != "second" {
						t.Errorf("posted %q", got)
					}
					return nil
				})
			}()
			deadline := time.Now().Add(time.Second)
			for tx.queued.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			queued := tx.queued.Load()
			close(releaseFirst)
			<-firstDone
			<-secondDone
			if queued != 1 {
				t.Fatal("second transaction never queued behind first")
			}
			wantLog, wantItems := []string{"snapshot", "write", "write", "write", "snapshot"}, original
			var wantErr error
			switch scenario {
			case "user copy":
				wantLog, wantItems = []string{"snapshot", "write", "snapshot", "write", "write", "snapshot"}, copied
			case "secure successor":
				wantLog, wantErr = []string{"snapshot", "write", "write", "snapshot"}, ErrSecureInput
			}
			if first != nil || !errors.Is(second, wantErr) || !slices.Equal(board.log, wantLog) ||
				!reflect.DeepEqual(board.items, wantItems) {
				t.Fatalf("results %v / %v, operations %v (want %v), clipboard %v", first, second, board.log, wantLog, board.items)
			}
		})
	}
}

type pasteTargetFixture struct {
	native
	axCalls    int
	pasteCalls int
	axErr      error
	focusErr   error
}

func (f *pasteTargetFixture) insert(snapshot, string) error {
	f.axCalls++
	return f.axErr
}

func (f *pasteTargetFixture) paste(_ snapshot, _ string, _ bool, _ func() bool) (bool, error) {
	f.pasteCalls++
	return true, f.focusErr
}

func TestPasteFinalTargetChoosesOneTransport(t *testing.T) {
	uncertain := errors.New("AX write outcome unknown")
	for _, tc := range []struct {
		name     string
		usePaste bool
		axErr    error
		pasteErr error
	}{
		{name: "AX success"},
		{name: "AX write uncertain", axErr: uncertain},
		{name: "explicitly unsupported AX", usePaste: true},
		{name: "focus drift", usePaste: true, pasteErr: ErrTargetChanged},
		{name: "password", usePaste: true, pasteErr: ErrSecureInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &pasteTargetFixture{axErr: tc.axErr, focusErr: tc.pasteErr}
			target := &Target{native: n, snapshot: snapshot{pasteText: tc.usePaste}}
			want := tc.axErr
			if tc.usePaste {
				want = tc.pasteErr
			}
			pasted, err := target.insertFinal("听写", true)
			if pasted != tc.usePaste || !errors.Is(err, want) {
				t.Fatalf("paste=%v, error=%v", pasted, err)
			}
			if _, err := target.insertFinal("retry", false); !errors.Is(err, ErrAlreadySubmitted) {
				t.Fatalf("retry = %v", err)
			}
			if n.axCalls+n.pasteCalls != 1 || (n.pasteCalls == 1) != tc.usePaste {
				t.Fatalf("attempts AX=%d paste=%d", n.axCalls, n.pasteCalls)
			}
		})
	}
}

func TestPasteFinalDeliveryDistinguishesFocusDriftAfterAXWrite(t *testing.T) {
	for _, afterWrite := range []bool{false, true} {
		var nativeErr error = ErrTargetChanged
		if afterWrite {
			nativeErr = errors.Join(ErrInsertionUnconfirmed, nativeErr)
		}
		n := &pasteTargetFixture{axErr: nativeErr}
		d := &DictationTarget{target: &Target{native: n}}
		handled, err := d.InsertFinal("听写", false)
		if handled || n.axCalls != 1 || n.pasteCalls != 0 {
			t.Fatalf("after write=%v, handled=%v, AX calls=%d, paste calls=%d", afterWrite, handled, n.axCalls, n.pasteCalls)
		}
		if errors.Is(err, ErrInsertionUnconfirmed) != afterWrite || errors.Is(err, ErrNoInsertionTarget) == afterWrite {
			t.Fatalf("after write=%v, error=%v", afterWrite, err)
		}
	}
}

type corruptRestoreBoard struct{ pasteBoardFixture }

func (b *corruptRestoreBoard) replace(expected int, items []pasteboardItem) (int, error) {
	if expected == 2 {
		items = []pasteboardItem{{{kind: "test.original", data: []byte{99}}}}
	}
	return b.pasteBoardFixture.replace(expected, items)
}

func TestPasteTransactionVerifiesActualRestoredBytes(t *testing.T) {
	board := &corruptRestoreBoard{pasteBoardFixture{count: 1,
		items: []pasteboardItem{{{kind: "test.original", data: []byte{42}}}},
	}}
	tx := pasteTransaction{wait: func() {}}
	pass := func() error { return nil }
	if err := tx.run(board, "synthetic", false, pass, pass); !errors.Is(err, ErrClipboardRestoreFailed) {
		t.Fatal("corrupted restore passed without an error")
	}
}

func TestDirectCopyProtectsNewGenerationAndPendingLease(t *testing.T) {
	board := &pasteBoardFixture{count: 23}
	var tx pasteTransaction
	if err := tx.copyIfUnchangedGuarded(board, 23, "final", func() bool { return true }, func() bool { return true }, func() error { return nil }); err != nil || len(board.items) != 1 || len(board.items[0]) != 1 || string(board.items[0][0].data) != "final" {
		t.Fatal(err)
	}
	if err := tx.copyIfUnchangedGuarded(board, 23, "late", func() bool { return true }, func() bool { return true }, func() error { return nil }); !errors.Is(err, ErrClipboardChanged) {
		t.Fatal(err)
	}
	tx.pending = &pasteRestore{count: 24, lease: "active"}
	if err := tx.copyIfUnchangedGuarded(board, 24, "next", func() bool { return true }, func() bool { return true }, func() error { return nil }); !errors.Is(err, ErrClipboardChanged) {
		t.Fatal(err)
	}
	if board.count != 24 || tx.pending == nil || !slices.Equal(board.log, []string{"snapshot", "write"}) {
		t.Fatal("replaced newer copy or pending lease")
	}
}

type partialCopyBoard struct{ pasteBoardFixture }

func (b *partialCopyBoard) replace(expected int, items []pasteboardItem) (int, error) {
	if expected == 1 {
		b.count++
		b.items = nil
		return b.count, ErrClipboardUnavailable
	}
	return b.pasteBoardFixture.replace(expected, items)
}

func TestDirectCopyRestoresPartialWrite(t *testing.T) {
	original := []pasteboardItem{{{kind: "original", data: []byte("original")}}}
	board := &partialCopyBoard{pasteBoardFixture{count: 1, items: original}}
	var tx pasteTransaction
	if err := tx.copyIfUnchangedGuarded(board, 1, "new", func() bool { return true }, func() bool { return true }, func() error { return nil }); !errors.Is(err, ErrClipboardUnavailable) || tx.pending != nil || !samePasteboardItems(board.items, original) {
		t.Fatalf("copy failed to restore original: %v", err)
	}
}

func TestDirectRevokedDuringBorrowOrRecoveryNeverPosts(t *testing.T) {
	for _, phase := range []string{"read", "post", "recovery"} {
		t.Run(phase, func(t *testing.T) {
			board := &pasteBoardFixture{count: 3, items: []pasteboardItem{{{kind: pasteTextType, data: []byte("user")}}}}
			allowed := true
			guard := newClipboardGuard(board, func() bool { return allowed }, func() bool { return true }, func() error { allowed = false; return nil }, nil)
			tx := pasteTransaction{wait: func() {}}
			if phase == "read" {
				board.read = func() { allowed = false }
			}
			var err error
			if phase == "recovery" {
				err = guard.copyUsingTransaction(&tx, "new")
			} else {
				err = tx.runWithReadWaitGuarded(board, "new", true, func() error {
					if phase == "post" && tx.pending != nil {
						allowed = false
					}
					return nil
				}, func() error { t.Error("posted after revocation"); return nil }, tx.wait, pasteChecks{guard: guard, safeToRetain: func() error { return nil }})
			}
			if !errors.Is(err, ErrTargetChanged) || phase != "post" && board.count != 3 || string(board.items[0][0].data) != "user" {
				t.Fatalf("unsafe operation: %v count=%d", err, board.count)
			}
		})
	}
}

func TestDirectPasteConflictPreservesNewUserCopy(t *testing.T) {
	for _, during := range []bool{false, true} {
		board := &pasteBoardFixture{count: 3}
		tx := pasteTransaction{}
		guard := newClipboardGuard(board, func() bool { return true }, func() bool { return true }, nil, nil)
		user := []pasteboardItem{{{kind: "public.rtf", data: []byte("user")}}}
		copyUser := func() { board.items = user; board.count++ }
		if !during {
			copyUser()
		}
		err := tx.runWithReadWaitGuarded(board, "final", true, func() error {
			if tx.pending == nil {
				return nil
			}
			if during {
				copyUser()
			}
			return ErrSelectionChanged
		}, func() error { t.Fatal("conflict posted"); return nil }, nil, pasteChecks{guard: guard, safeToRetain: func() error { return nil }})
		want := "restored"
		if during {
			want = "changed"
		}
		if !errors.Is(err, ErrSelectionChanged) || guard.Disposition() != want || !samePasteboardItems(board.items, user) || tx.pending != nil {
			t.Fatalf("during=%v err=%v disposition=%s", during, err, guard.Disposition())
		}
	}
}

func TestPasteBoardChangesDuringFinalFocus(t *testing.T) {
	board := &pasteBoardFixture{count: 5}
	tx := &pasteTransaction{wait: func() { t.Error("sent") }}
	other := []pasteboardItem{{{kind: pasteTextType, data: []byte("new")}}}
	err := tx.run(board, "final", false, func() error { return nil }, func() error {
		return tx.checkBeforePost(board, func() bool { board.items = other; board.count++; return true })
	})
	if !errors.Is(err, ErrClipboardChanged) || !reflect.DeepEqual(other, board.items) || tx.pending != nil {
		t.Fatalf("err=%v log=%v", err, board.log)
	}
}

func TestClipboardRecoveryDoesNotBorrowNewGeneration(t *testing.T) {
	board := &pasteBoardFixture{}
	g := newClipboardGuard(board, func() bool { return true }, func() bool { return true }, nil, nil).Recovery()
	if !g.Unchanged() {
		t.Fatal("fresh guard")
	}
	board.count++
	tx := &pasteTransaction{}
	err := tx.runWithReadWaitGuarded(board, "fallback", false, func() error { return nil }, func() error { t.Fatal("sent"); return nil }, nil, pasteChecks{guard: g})
	if !errors.Is(err, ErrClipboardChanged) || len(board.log) != 0 {
		t.Fatal("borrowed user copy")
	}
}

func TestDirectSelectionLostBeforeBorrow(t *testing.T) {
	for _, scenario := range []string{"keep", "off", "secure", "unknown", "new copy", "revoked", "other field", "superseded"} {
		t.Run(scenario, func(t *testing.T) {
			initial := []pasteboardItem{{{kind: "public.rtf", data: []byte("original")}}}
			board := &pasteBoardFixture{count: 31, items: initial}
			allowed, keep := true, scenario != "off"
			guard := newClipboardGuard(board, func() bool { return allowed }, func() bool { return keep }, nil, nil)
			tx := pasteTransaction{}
			checks := pasteChecks{guard: guard, beforeSnapshot: func() error { return nil }, safeToRetain: func() error {
				switch scenario {
				case "secure":
					return ErrSecureInput
				case "unknown":
					return ErrProtectionUnknown
				case "new copy":
					board.count++
					board.items = []pasteboardItem{{{kind: pasteTextType, data: []byte("external")}}}
				case "revoked":
					keep = false
				case "superseded":
					allowed = false
				case "off", "other field":
					t.Fatal("unexpected recovery")
				}
				return nil
			}}
			block := ErrSelectionChanged
			if scenario == "other field" {
				block = ErrFocusedElementChanged
			}
			err := tx.runWithReadWaitGuarded(board, "synthetic final", keep, func() error { return block }, func() error { t.Fatal("unexpected key"); return nil }, func() { t.Fatal("unexpected wait") }, checks)
			if !errors.Is(err, block) || tx.pending != nil {
				t.Fatalf("block=%v pending=%v", err, tx.pending)
			}
			want := initial
			if scenario == "keep" {
				if len(board.items) != 1 || len(board.items[0]) != 4 || string(board.items[0][0].data) != "synthetic final" || board.items[0][3].kind != pasteLeaseType || guard.Disposition() != "retained" {
					t.Fatal("missing opt-in clipboard payload or ownership marker")
				}
				return
			}
			if scenario == "new copy" {
				want = []pasteboardItem{{{kind: pasteTextType, data: []byte("external")}}}
			}
			if !samePasteboardItems(board.items, want) || guard.Disposition() == "retained" {
				t.Fatalf("clipboard=%v disposition=%s", board.items, guard.Disposition())
			}
		})
	}
}
