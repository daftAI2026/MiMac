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
	d.releasePreparation()
	target, err := d.capture()
	if err != nil || target == nil {
		// No write was attempted. The existing output menu can retain the sentence.
		return textoutput.ErrNoInsertionTarget
	}
	defer target.Close()
	return target.Insert(text)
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
	return nil
}
