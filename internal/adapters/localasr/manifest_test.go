package localasr

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelFileVerificationInvalidatesFileIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "model")
	want := ModelFile{Bytes: 4, SHA256: "61be55a8e2f6b4e172338bddf184d6dbee29c98853e0a0485ecee7f27b9af0b4"} // SHA-256 of aaaa
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(ctx context.Context, valid bool) {
		t.Helper()
		if err := checkModelFile(ctx, path, want); (err == nil) != valid {
			t.Fatalf("verification valid=%t: %v", valid, err)
		}
	}

	write(path, "aaaa")
	verify(t.Context(), true)
	verify(t.Context(), true)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mtime := info.ModTime()
	stamp := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	tmp := filepath.Join(dir, "next")
	write(tmp, "bbbb")
	stamp(tmp)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	verify(t.Context(), false)
	write(path, "aaaa")
	verify(t.Context(), true)
	write(path, "bbbb")
	stamp(path)
	verify(t.Context(), false)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	write(path, "aaaa")
	verify(cancelled, false)
	verify(t.Context(), true)
	verify(cancelled, false)
	want.SHA256 = strings.Repeat("0", 64)
	verify(t.Context(), false)
}

type cancellingDigestReader struct {
	cancel context.CancelFunc
}

func (r cancellingDigestReader) Read(p []byte) (int, error) {
	n := copy(p, "aaaa")
	r.cancel()
	return n, io.EOF
}

func TestModelFileDigestCancellationAtEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	valid := "61be55a8e2f6b4e172338bddf184d6dbee29c98853e0a0485ecee7f27b9af0b4"
	if err := verifyModelDigest(ctx, cancellingDigestReader{cancel}, valid); !errors.Is(err, context.Canceled) {
		t.Fatalf("digest completed after verification was cancelled: %v", err)
	}
}
