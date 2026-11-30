package main

import (
	"errors"
	"testing"

	"mimac.local/mimac/internal/adapters/textoutput"
)

func TestDirectDictationDeliversOnceAtCurrentFocus(t *testing.T) {
	origin, dest := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
	d := &directTranscript{preparation: origin, capture: func() (transcriptTarget, error) { return dest, nil }}
	if err := d.Insert(""); err != nil {
		t.Fatal(err)
	}
	if err := d.Insert("complete"); err != nil {
		t.Fatal(err)
	}
	if err := d.Insert("complete"); !errors.Is(err, textoutput.ErrAlreadySubmitted) {
		t.Fatal("final written twice")
	}
	if len(origin.inserted()) != 0 || !equalStrings(dest.inserted(), []string{"complete"}) {
		t.Fatal("wrong final destination")
	}
	if err := d.Close(); err != nil || origin.closeCalls.Load() != 1 || dest.closeCalls.Load() != 1 {
		t.Fatal("capture ownership leaked")
	}
	missing := &directTranscript{capture: func() (transcriptTarget, error) { return nil, textoutput.ErrNoFocusedElement }}
	if err := missing.Insert("keep"); !errors.Is(err, textoutput.ErrNoInsertionTarget) {
		t.Fatalf("no output destination: %v", err)
	}
}
