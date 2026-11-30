package main

import (
	"errors"
	"testing"

	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/textoutput"
)

func TestDirectDictationDeliversOnceAtCurrentFocus(t *testing.T) {
	origin, dest := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
	d := &directTranscript{preparation: origin, capture: func() (transcriptTarget, error) { return dest, nil }}
	if err := d.Insert(""); err != nil {
		t.Fatal(err)
	}
	bindFinalTranscriptTarget(d, "complete")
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
	bindFinalTranscriptTarget(missing, "keep")
	if err := missing.Insert("keep"); !errors.Is(err, textoutput.ErrNoInsertionTarget) {
		t.Fatalf("no output destination: %v", err)
	}
}

func TestDirectRecognitionBindsAtFinalBeforeQueuedDelivery(t *testing.T) {
	for _, route := range []string{"Apple", "Hex final event", "Hex finish response"} {
		t.Run(route, func(t *testing.T) {
			atRelease, atFinal, afterFinal := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
			focus := atRelease
			var captured *transcriptTargetTestStub
			captures := 0
			draft := &directTranscript{capture: func() (transcriptTarget, error) {
				captures++
				selected := focus
				captured = selected
				return &checkedFinalField{transcriptTargetTestStub: selected, isFocused: func() bool { return focus == selected }}, nil
			}}
			defer draft.Close()

			var result interface{ Transcript() (string, bool, error) }
			focus = atFinal
			if route == "Apple" {
				result = &appleSessionSink{target: draft, recognizer: &appleRecognizerTestStub{text: "final"}}
			} else {
				hex := &hexSessionSink{target: draft}
				if route == "Hex final event" {
					hex.receiveEvent(hexapi.Event{Type: "final", Text: "final"})
				} else if err := hex.setFinal("final"); err != nil {
					t.Fatal(err)
				}
				focus = afterFinal
				// Finish and the event stream can return the same result.
				if err := hex.setFinal("final"); err != nil {
					t.Fatal(err)
				}
				result = hex
			}
			text, present, err := result.Transcript()
			if err != nil || !present || text != "final" {
				t.Fatalf("result = %q, %v, %v", text, present, err)
			}
			if captures != 1 || captured != atFinal || len(atFinal.inserted()) != 0 {
				t.Errorf("at final: captures=%d, writes=%v", captures, atFinal.inserted())
			}
			// The main queue can be busy while the user moves on to another field.
			focus = afterFinal
			if err := draft.Insert(text); !errors.Is(err, textoutput.ErrNoInsertionTarget) {
				t.Errorf("focus changed after final, got %v", err)
			}
			if captures != 1 || len(atFinal.inserted()) != 0 || len(afterFinal.inserted()) != 0 || len(atRelease.inserted()) != 0 {
				t.Errorf("queued delivery changed destination: captures=%d release=%v final=%v later=%v", captures, atRelease.inserted(), atFinal.inserted(), afterFinal.inserted())
			}
		})
	}
}

type checkedFinalField struct {
	*transcriptTargetTestStub
	isFocused func() bool
}

func (f *checkedFinalField) Insert(text string) error {
	if !f.isFocused() {
		return textoutput.ErrNoInsertionTarget
	}
	return f.transcriptTargetTestStub.Insert(text)
}
