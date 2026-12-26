// [INPUT] 多条目剪贴板及原生格式标记
// [OUTPUT] 临时借用、换代和部分写入后的精确恢复
// [POS] nativeFlags 保留与比较回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"reflect"
	"testing"
)

func pasteItemsWithNativeFlags() []pasteboardItem {
	return []pasteboardItem{
		{
			{kind: "public.utf8-plain-text", data: []byte("first item"), nativeFlags: 0x80000001},
			{kind: "public.rtf", data: []byte{0, 1, 0xff}, nativeFlags: 0x40000002},
		},
		{
			{kind: "public.png", data: []byte{0x89, 0x50, 0x4e, 0x47}, nativeFlags: 0xffffffff},
			{kind: "test.empty", data: []byte{}, nativeFlags: 0x00010000},
		},
	}
}

func TestPasteTransactionRestoresNativeFlagsAcrossItemsAndFormats(t *testing.T) {
	original := pasteItemsWithNativeFlags()
	board := &pasteBoardFixture{count: 70, items: original}
	posted := false
	pass := func() error { return nil }
	tx := pasteTransaction{wait: func() {}}
	err := tx.run(board, "temporary transcript", false, pass, func() error {
		posted = true
		if len(board.items) != 1 || len(board.items[0]) != 4 {
			t.Fatalf("temporary paste items = %v", board.items)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("temporary paste = %v", err)
	}
	if !posted {
		t.Fatal("temporary paste was not posted")
	}
	if !reflect.DeepEqual(board.items, original) || !samePasteboardItems(original, board.items) {
		t.Fatalf("restored items = %#v, want %#v", board.items, original)
	}
}

func TestPasteTransactionPreservesNewGenerationOverNativeFlagSnapshot(t *testing.T) {
	original := pasteItemsWithNativeFlags()
	newCopy := []pasteboardItem{
		{
			{kind: "public.utf8-plain-text", data: []byte("new user copy"), nativeFlags: 0x20000001},
			{kind: "public.rtf", data: []byte{0x7b, 0x7d}, nativeFlags: 0x20000002},
		},
		{
			{kind: "public.tiff", data: []byte{3, 2, 1}, nativeFlags: 0x20000003},
		},
	}
	board := &pasteBoardFixture{count: 80, items: original}
	pass := func() error { return nil }
	tx := pasteTransaction{wait: func() {
		board.count++
		board.items = newCopy
	}}
	if err := tx.run(board, "temporary transcript", false, pass, pass); err != nil {
		t.Fatalf("temporary paste = %v", err)
	}
	if !reflect.DeepEqual(board.items, newCopy) || !samePasteboardItems(newCopy, board.items) {
		t.Fatalf("new user copy was overwritten or changed: got %#v, want %#v", board.items, newCopy)
	}
}

func TestPasteTransactionRestoresNativeFlagsAfterPartialWriteFailure(t *testing.T) {
	original := pasteItemsWithNativeFlags()
	board := &partialCopyBoard{pasteBoardFixture{count: 1, items: original}}
	pass := func() error { return nil }
	tx := pasteTransaction{wait: func() {}}
	err := tx.run(board, "temporary transcript", false, pass, pass)
	if !errors.Is(err, ErrClipboardUnavailable) {
		t.Fatalf("partial write error = %v, want %v", err, ErrClipboardUnavailable)
	}
	if tx.pending != nil {
		t.Fatal("partial write left a pending restoration")
	}
	if !reflect.DeepEqual(board.items, original) || !samePasteboardItems(original, board.items) {
		t.Fatalf("partially written board restored as %#v, want %#v", board.items, original)
	}
}

func TestSamePasteboardItemsTreatsNativeFlagsAsContent(t *testing.T) {
	original := []pasteboardItem{{
		{kind: "public.rtf", data: []byte{0x7b, 0x7d}, nativeFlags: 0x80000001},
	}}
	flagsChanged := []pasteboardItem{{
		{kind: "public.rtf", data: []byte{0x7b, 0x7d}, nativeFlags: 0x80000002},
	}}
	if samePasteboardItems(original, flagsChanged) {
		t.Fatal("items differing only in nativeFlags compared equal")
	}
	if !samePasteboardItems(original, original) {
		t.Fatal("identical item compared unequal")
	}
}
