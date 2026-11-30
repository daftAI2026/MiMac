package main

import (
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/textoutput"
)

func TestVoiceCaptionMarkedStatusTraceRecordUsesOnlyFixedCodes(t *testing.T) {
	got := voiceCaptionMarkedStatusTraceRecord(
		time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC), 42, 7, 8, 9,
		textoutput.MarkedTextWatchUnsupported,
	)
	for _, field := range []string{
		"event=caption_watch", "stage=ax_marked_text", "result=unsupported",
		"generation=7", "press=8", "session=9",
	} {
		if !strings.Contains(got, field) {
			t.Fatalf("caption status trace missing %q: %s", field, got)
		}
	}
	for _, forbidden := range []string{"text=", "draft=", "transcript=", "utterance="} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("caption status trace contains content field %q: %s", forbidden, got)
		}
	}
}
