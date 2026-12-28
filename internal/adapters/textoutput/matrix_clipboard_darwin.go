//go:build darwin && mimac_direct_matrix

// Test-only access to the same byte-preserving native pasteboard operations
// used by the adapter. Never expose the original clipboard to the host test.
// [INPUT] 隔离夹具剪贴板和写入时机
// [OUTPUT] 外部复制故障注入与观察
// [POS] 仅在完整宿主测试中启用的剪贴板夹具。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ebitengine/purego/objc"
)

type MatrixClipboard struct {
	board      nativePasteboard
	expected   []pasteboardItem
	generation int
	sentence   string
}

func SeedMatrixClipboard(t *testing.T, sentence string) *MatrixClipboard {
	t.Helper()
	runtime.LockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	t.Cleanup(func() { pool.Send(objc.RegisterName("drain")); runtime.UnlockOSThread() })
	b := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	if b == 0 || pool == 0 {
		t.Fatal("pasteboard unavailable")
	}
	generation := b.changeCount()
	original, err := b.readItems()
	if err != nil {
		t.Fatal("cannot snapshot clipboard", err)
	}
	m := &MatrixClipboard{board: b, generation: generation, sentence: sentence}
	t.Cleanup(func() {
		if m.expected == nil {
			return
		}
		count := b.changeCount()
		items, err := b.readItems()
		if err != nil || (!samePasteboardItems(m.expected, items) && !m.retained(items)) {
			t.Error("clipboard no longer owned by fixture, leaving it untouched")
			return
		}
		if _, err := b.replace(count, original); err != nil {
			t.Error("restore clipboard", err)
			return
		}
		restored, err := b.readItems()
		if err != nil || !samePasteboardItems(original, restored) {
			t.Error("original clipboard not restored", err)
		}
	})
	m.Copy(t, "baseline")
	return m
}

func (m *MatrixClipboard) Copy(t *testing.T, label string) {
	t.Helper()
	items := []pasteboardItem{
		{{kind: pasteTextType, data: []byte(fmt.Sprintf("matrix %d %s", os.Getpid(), label))}, {kind: "test.matrix.binary", data: []byte{0, 42, 255}}},
		{{kind: "test.matrix.secondary", data: []byte{1, 3, 5}}, {kind: "test.matrix.empty"}},
	}
	if label == "legacy" {
		// Use a binary legacy flavor with attributes on the same board as
		// ordinary opaque data. No system-generated text aliases are needed.
		items[0][0].kind = "test.matrix.data"
		items[0][1].kind = "test.matrix.legacy_type"
		items[0][1].nativeFlags = pasteboardFlavorNotSaved
		if err := validateLegacyPasteboardSnapshot(legacySnapshotFromItems(items)); err != nil {
			t.Fatal("legacy fixture failed isolated round trip", err)
		}
	}
	count, err := m.board.replace(m.generation, items)
	if err != nil || count <= m.generation {
		t.Fatal("fixture copy failed", err)
	}
	m.expected, m.generation = items, count
	m.Check(t, "unchanged")
}

func (m *MatrixClipboard) retained(items []pasteboardItem) bool {
	if len(items) != 1 {
		return false
	}
	text, lease := false, false
	for _, flavor := range items[0] {
		switch flavor.kind {
		case pasteTextType:
			text = string(flavor.data) == m.sentence
		case pasteLeaseType:
			lease = strings.HasPrefix(string(flavor.data), fmt.Sprintf("%d:", os.Getpid()))
		}
	}
	return text && lease
}

func (m *MatrixClipboard) Check(t *testing.T, want string) {
	t.Helper()
	count := m.board.changeCount()
	items, err := m.board.readItems()
	if err != nil || count != m.board.changeCount() {
		t.Fatal("unstable clipboard", err)
	}
	exact := samePasteboardItems(m.expected, items)
	if want == "retained" {
		exact = m.retained(items)
	}
	if !exact || (want == "unchanged") != (count == m.generation) {
		t.Fatalf("clipboard want=%s exact=%t changeCount=%d->%d", want, exact, m.generation, count)
	}
	t.Logf("clipboard=%s exact=true changeCount=%d->%d", want, m.generation, count)
}

// OnBorrow runs on the delivery thread at the first guard after the lease
// was installed. Do not move focus until this fixture owns that exact lease.
func (m *MatrixClipboard) OnBorrow(g *ClipboardGuard, transition func() bool) {
	allowed := g.allowed
	var triggered, ok bool
	g.allowed = func() bool {
		if !allowed() {
			return false
		}
		if triggered {
			return ok
		}
		pending := finalPasteTransaction.pending
		if pending == nil || pending.count <= m.generation {
			return true
		}
		if !m.board.owns(pending.count, pending.lease) {
			return false
		}
		triggered = true
		ok = transition()
		return ok && allowed()
	}
}

// The matrix runs one foreground case at a time on the MyGo thread.
var copyAtFinalCheck *MatrixClipboard

func (m *MatrixClipboard) CopyBeforePost() { copyAtFinalCheck = m }
func matrixFinalCheck(check func() bool) func() bool {
	m := copyAtFinalCheck
	if m == nil {
		return check
	}
	copyAtFinalCheck = nil
	return func() bool {
		if check != nil && !check() {
			return false
		}
		lease := finalPasteTransaction.pending
		if lease == nil || !m.board.owns(lease.count, lease.lease) {
			return false
		}
		items := []pasteboardItem{{{kind: pasteTextType, data: []byte("matrix external copy")}}}
		count, err := m.board.replace(lease.count, items)
		if err != nil {
			return false
		}
		m.expected, m.generation = items, count
		return true
	}
}

// A separate application copies once after the stable snapshot, before the
// temporary lease. Never overwrite an actual intervening clipboard owner.
type matrixBeforeBorrow struct {
	read, copied atomic.Bool
}

var beforeBorrowCopy atomic.Pointer[matrixBeforeBorrow]

func (m *MatrixClipboard) CopyBeforeBorrow(g *ClipboardGuard) func() bool {
	plan := new(matrixBeforeBorrow)
	allowed := g.allowed
	g.allowed = func() bool {
		if !allowed() {
			return false
		}
		if !plan.read.Swap(false) || plan.copied.Load() {
			return true
		}
		items := []pasteboardItem{{{kind: pasteTextType, data: []byte("matrix independent copy")}}}
		count, err := m.board.replace(m.generation, items)
		if err != nil {
			return false
		}
		m.expected, m.generation = items, count
		plan.copied.Store(true)
		return allowed()
	}
	beforeBorrowCopy.Store(plan)
	return func() bool {
		beforeBorrowCopy.CompareAndSwap(plan, nil)
		return plan.copied.Load()
	}
}
