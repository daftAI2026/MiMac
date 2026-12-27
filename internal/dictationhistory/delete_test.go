// [INPUT] Private history directories interrupted during whole-record removal.
// [OUTPUT] Recovery, index and scope checks for user deletion and retention.
// [POS] History store tests.
package dictationhistory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestOpenFinishesInterruptedDeletion(t *testing.T) {
	for _, removed := range []string{"", "record.json", "audio.wav", "outcome.json"} {
		t.Run("removed_"+removed, func(t *testing.T) {
			root := t.TempDir()
			store, err := Open(root, Options{})
			testutil.NoError(t, err)
			for i, id := range []string{"old", "live"} {
				testutil.NoError(t, store.Save(Record{ID: id, StartedAt: time.Unix(int64(i+1), 0), Transcript: id, Outcome: Outcome{Delivery: DeliveryUnverified}}, &WAV{SampleRate: 16000, Samples: []int16{1, 2}}))
			}
			// The directory move has committed but the ordering index is stale.
			dir := filepath.Join(root, ".deleting-"+strings.Repeat("ab", 16))
			testutil.NoError(t, os.Rename(filepath.Join(root, "old"), dir))
			if removed != "" {
				testutil.NoError(t, os.Remove(filepath.Join(dir, removed)))
			}
			for range 2 {
				reopened, err := Open(root, Options{})
				testutil.NoError(t, err)
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("deletion remains: %v", err)
				}
				if _, err := reopened.Get("old"); !errors.Is(err, ErrRecordNotFound) {
					t.Fatalf("deleted record: %v", err)
				}
				page, cursor, err := reopened.ListPage(nil, 10)
				testutil.NoError(t, err)
				if len(page) != 1 || cursor != nil || page[0].ID != "live" || !page[0].HasAudio() || page[0].Outcome.Delivery != DeliveryUnverified {
					t.Fatalf("page = %+v", page)
				}
				keys, err := os.ReadDir(filepath.Join(root, historyIndexDirectory))
				testutil.NoError(t, err)
				if len(keys) != 1 {
					t.Fatalf("keys = %d", len(keys))
				}
			}
		})
	}
}

func TestDeletionRecoveryOnlyRemovesOwnedRootDirectories(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root, Options{})
	testutil.NoError(t, err)
	testutil.NoError(t, store.Save(Record{ID: "kept", Transcript: "kept"}, nil))
	prefix := ".deleting-"
	files := []string{
		filepath.Join(root, prefix+strings.Repeat("z", 32)),
		filepath.Join(root, prefix+"unrelated"),
		filepath.Join(root, "kept", prefix+strings.Repeat("ab", 16)),
		filepath.Join(root, ".pending-new"),
	}
	for _, p := range files {
		testutil.NoError(t, os.Mkdir(p, 0700))
	}
	regular := filepath.Join(root, prefix+strings.Repeat("11", 16))
	testutil.NoError(t, os.WriteFile(regular, []byte("kept"), 0600))
	link := filepath.Join(root, prefix+strings.Repeat("22", 16))
	testutil.NoError(t, os.Symlink(files[0], link))
	_, err = Open(root, Options{})
	testutil.NoError(t, err)
	for _, p := range append(files, regular, link) {
		_, err := os.Lstat(p)
		testutil.NoError(t, err)
	}
}
