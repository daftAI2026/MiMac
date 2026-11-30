package main

import (
	"sync"

	"mimac.local/mimac/internal/adapters/textoutput"
)

// Direct recognizers return text to MiMac. Prepare accessibility while the user
// speaks, then resolve the actual insertion point when the final result arrives.
type directTranscript struct {
	mu          sync.Mutex
	preparation transcriptTarget
	destination transcriptTarget
	capture     func() (transcriptTarget, error)
	consumed    bool
}

func beginDirectTranscript() (transcriptTarget, error) {
	return &directTranscript{preparation: textoutput.BeginDictation(), capture: func() (transcriptTarget, error) {
		t, err := textoutput.CaptureFocusedDictationTarget()
		if err != nil {
			return nil, err
		}
		return t, nil
	}}, nil
}

// A fixed target supplied by a caller already owns its insertion point.
// Direct recognizers bind when the route first receives the final text, before
// the completion is queued for delivery on the Core owner.
func bindFinalTranscriptTarget(target transcriptTarget, text string) {
	d, ok := target.(*directTranscript)
	if !ok || text == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.consumed || d.capture == nil {
		return
	}
	captured, err := d.capture()
	d.capture = nil
	d.releasePreparation()
	if err == nil {
		d.destination = captured
	} else if captured != nil {
		_ = captured.Close()
	}
}

func (d *directTranscript) Insert(text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if text == "" {
		return nil
	}
	if d.consumed {
		return textoutput.ErrAlreadySubmitted
	}
	d.consumed = true
	if d.destination == nil {
		return textoutput.ErrNoInsertionTarget
	}
	return d.destination.Insert(text)
}

func (d *directTranscript) releasePreparation() {
	if d.preparation != nil {
		_ = d.preparation.Close()
		d.preparation = nil
	}
}

func (d *directTranscript) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.consumed = true
	d.releasePreparation()
	if d.destination != nil {
		err := d.destination.Close()
		d.destination = nil
		return err
	}
	return nil
}
