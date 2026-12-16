package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestWriteAtomicFileRetainsDestinationForEveryWriteFailurePrefix(t *testing.T) {
	old := []byte("last complete settings")
	for prefixLen := 0; prefixLen <= 32; prefixLen++ {
		t.Run(strconv.Itoa(prefixLen), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "nested", "settings.json")
			testutil.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			testutil.NoError(t, os.WriteFile(path, old, 0600))
			newValue := bytes.Repeat([]byte("x"), 32)
			writeErr := errors.New("injected serialization failure")
			err := writeAtomicFile(path, ".settings-*", func(file *os.File) error {
				if _, err := file.Write(newValue[:prefixLen]); err != nil {
					return err
				}
				return writeErr
			})
			if !errors.Is(err, writeErr) {
				t.Fatalf("writeAtomicFile error = %v, want injected failure", err)
			}
			got, err := os.ReadFile(path)
			testutil.NoError(t, err)
			if !bytes.Equal(got, old) {
				t.Fatalf("failed write changed destination: got %q, want %q", got, old)
			}
			leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".settings-*"))
			testutil.NoError(t, err)
			if len(leftovers) != 0 {
				t.Fatalf("failed write left temporary files: %v", leftovers)
			}
		})
	}
}

func TestWriteAtomicFilePublishesPrivateCompleteValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "settings.json")
	want := []byte(`{"version":1,"enabled":["local"]}`)
	testutil.NoError(t, writeAtomicFile(path, ".settings-*", func(file *os.File) error {
		_, err := file.Write(append(want, '\n'))
		return err
	}))
	got, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if !bytes.Equal(got, append(want, '\n')) {
		t.Fatalf("published value = %q, want %q", got, append(want, '\n'))
	}
	info, err := os.Stat(path)
	testutil.NoError(t, err)
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("published permissions = %04o, want 0600", got)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	testutil.NoError(t, err)
	if got := dirInfo.Mode().Perm(); got != 0700 {
		t.Fatalf("created directory permissions = %04o, want 0700", got)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".settings-*"))
	testutil.NoError(t, err)
	if len(leftovers) != 0 {
		t.Fatalf("successful write left temporary files: %v", leftovers)
	}
}
