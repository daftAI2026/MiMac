package main

import (
	"fmt"
	"os"
	"time"

	"mimac.local/mimac/internal/adapters/textoutput"
)

func traceVoiceCaptionMarkedStatus(generation, press, session uint64, status textoutput.MarkedTextWatchStatus) {
	path := audioSessionTracePath()
	if path == "" || status == textoutput.MarkedTextWatchNone {
		return
	}
	appendPrivateTrace(path, voiceCaptionMarkedStatusTraceRecord(time.Now(), os.Getpid(), generation, press, session, status))
}

func voiceCaptionMarkedStatusTraceRecord(at time.Time, pid int, generation, press, session uint64, status textoutput.MarkedTextWatchStatus) string {
	return fmt.Sprintf("time=%s pid=%d generation=%d press=%d session=%d event=caption_watch stage=ax_marked_text result=%s",
		at.UTC().Format(time.RFC3339Nano), pid, generation, press, session, status.Code())
}
