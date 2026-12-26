//go:build darwin

package textoutput

import (
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"
)

func uniqueLegacyTestBoard(t *testing.T) (nativePasteboard, *legacyPasteboardAPI, uintptr) {
	t.Helper()
	if _, err := loadNativeAPI(); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		t.Fatal("create autorelease pool")
	}
	t.Cleanup(func() { pool.Send(objc.RegisterName("drain")) })
	raw := objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("pasteboardWithUniqueName"))
	if raw == 0 {
		t.Fatal("create unique pasteboard")
	}
	t.Cleanup(func() { raw.Send(objc.RegisterName("releaseGlobally")) })
	api, err := loadLegacyPasteboardAPI()
	if err != nil {
		t.Fatal(err)
	}
	name := objc.Send[uintptr](raw, objc.RegisterName("name"))
	ref, err := api.createPasteboard(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { api.releasePasteboard(ref) })
	return nativePasteboard(raw), api, ref
}

func putLegacyTestFlavor(t *testing.T, api *legacyPasteboardAPI, ref, itemID uintptr, kind string, data []byte, flags uint32) {
	t.Helper()
	typeRef, err := api.createString(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer api.cfRelease(typeRef)
	dataRef, err := api.createData(data)
	if err != nil {
		t.Fatal(err)
	}
	defer api.cfRelease(dataRef)
	if status := api.putItemFlavor(ref, itemID, typeRef, dataRef, flags); status != 0 {
		t.Fatalf("test PasteboardPutItemFlavor status %d", status)
	}
}

// Synchronize the fixture writer with AppKit before taking a baseline.
// The delivery and recovery checks below must succeed on their first attempt.
func waitLegacyTestSeed(t *testing.T, board nativePasteboard, api *legacyPasteboardAPI, ref uintptr, count int) {
	t.Helper()
	api.synchronize(ref)
	for limit := time.Now().Add(250 * time.Millisecond); ; {
		objects := objc.ID(board).Send(objc.RegisterName("pasteboardItems"))
		if objects != 0 && objc.Send[int](objects, objc.RegisterName("count")) == count {
			return
		}
		if time.Now().After(limit) {
			t.Fatal("fixture owner failed to publish items")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLegacyPasteboardRoundTripAndNewCopyWins(t *testing.T) {
	board, api, ref := uniqueLegacyTestBoard(t)
	if err := api.clearPasteboard(ref); err != nil {
		t.Fatal(err)
	}
	putLegacyTestFlavor(t, api, ref, 1, "public.utf8-plain-text", []byte("legacy text"), 0)
	putLegacyTestFlavor(t, api, ref, 1, "test.matrix.legacy_type", []byte{0, 127, 255}, pasteboardFlavorSenderTranslated|pasteboardFlavorNotSaved)
	putLegacyTestFlavor(t, api, ref, 2, "test.second", []byte{1, 2, 3}, 0)
	putLegacyTestFlavor(t, api, ref, 2, "test.empty", nil, 0)

	waitLegacyTestSeed(t, board, api, ref, 2)
	original, err := board.readItems()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := legacySnapshotFromItems(original)
	want := []pasteboardItem{
		{{kind: "public.utf8-plain-text", data: []byte("legacy text")}, {kind: "test.matrix.legacy_type", data: []byte{0, 127, 255}, nativeFlags: pasteboardFlavorSenderTranslated | pasteboardFlavorNotSaved}},
		{{kind: "test.second", data: []byte{1, 2, 3}}, {kind: "test.empty", data: []byte{}}},
	}
	if len(original) != 2 || len(original[0]) < 2 || len(original[1]) != 2 ||
		original[0][0].kind != want[0][0].kind || string(original[0][0].data) != string(want[0][0].data) ||
		original[0][1].kind != want[0][1].kind || string(original[0][1].data) != string(want[0][1].data) || original[0][1].nativeFlags != want[0][1].nativeFlags ||
		!samePasteboardItems(want[1:], original[1:]) {
		t.Fatalf("snapshot did not retain the seed formats and order: got %#v, seed %#v", original, want)
	}

	// Use the actual AppKit lease writer and validate ownership just as
	// the product does. Carbon-only seeding can defer its generation change.
	owned, err := board.replace(board.changeCount(), []pasteboardItem{{
		{kind: pasteTextType, data: []byte("temporary")},
		{kind: pasteLeaseType, data: []byte("test-lease")},
	}})
	if err != nil || !board.owns(owned, "test-lease") {
		t.Fatalf("lease acquisition failed: %v", err)
	}
	count, err := board.replace(owned, []pasteboardItem(*snapshot))
	if err != nil {
		t.Fatal(err)
	}
	if count != board.changeCount() {
		t.Fatalf("restore generation = %d, actual %d", count, board.changeCount())
	}
	restored, err := board.readItems()
	if err != nil || !samePasteboardItems(original, restored) {
		t.Fatalf("restored = %#v, err=%v; want original %#v", restored, err, original)
	}

	prior := board.changeCount()
	copied := []pasteboardItem{{{kind: "test.new.owner", data: []byte("new copy")}}}
	newCopyCount, err := board.replace(prior, copied)
	if err != nil || newCopyCount == prior || board.changeCount() != newCopyCount {
		t.Fatalf("new owner did not publish copy: %v", err)
	}
	if _, err := board.replace(prior, []pasteboardItem(*snapshot)); !errors.Is(err, ErrClipboardChanged) {
		t.Fatalf("restore over new copy error = %v, want ErrClipboardChanged", err)
	}
	newCopy, err := board.readItems()
	if err != nil || !samePasteboardItems(copied, newCopy) || board.changeCount() != newCopyCount {
		t.Fatalf("new copy changed after refused restore: %#v err=%v generation=%d want=%d", newCopy, err, board.changeCount(), newCopyCount)
	}
}

func TestLegacyPasteboardRejectsFilePromiseWithoutMaterializing(t *testing.T) {
	board, api, ref := uniqueLegacyTestBoard(t)
	if err := api.clearPasteboard(ref); err != nil {
		t.Fatal(err)
	}
	putLegacyTestFlavor(t, api, ref, 1, pasteboardFileURLPromise, []byte("promise metadata"), 0)
	waitLegacyTestSeed(t, board, api, ref, 1)
	before := board.changeCount()
	if _, err := board.readItems(); !errors.Is(err, ErrClipboardUnavailable) {
		t.Fatalf("promise snapshot error = %v, want ErrClipboardUnavailable", err)
	}
	if board.changeCount() != before {
		t.Fatalf("promise refusal changed the isolated board: got %d want %d", board.changeCount(), before)
	}
}

func TestNeedsLegacyPasteboardOnlyForNonUTIStrings(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{name: "public.utf8-plain-text"},
		{name: "com.apple.pasteboard.promised-file-url"},
		{name: "test.matrix.legacy_type", want: true},
		{name: "legacy/type", want: true},
		{name: "", want: true},
	} {
		if got := needsLegacyPasteboard(tc.name); got != tc.want {
			t.Errorf("needsLegacyPasteboard(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
