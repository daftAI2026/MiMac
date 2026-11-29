package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

func TestAudioTraceRecordRedactsTargetPayload(t *testing.T) {
	at := time.Date(2026, 11, 24, 16, 0, 0, 0, time.FixedZone("local", 8*60*60))
	for _, test := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("example dictated text: %w", errCompatReceiverStopped), "target_stopped"},
		{fmt.Errorf("private packet detail: %w", atvv.ErrAudioBeforeStart), "source_audio_before_start"},
		{fmt.Errorf("private packet detail: %w", atvv.ErrAudioAfterStop), "source_audio_after_stop"},
		{fmt.Errorf("private packet detail: %w", atvv.ErrUnexpectedStop), "source_stop_without_active_stream"},
		{errors.New("private external payload"), "error"},
	} {
		got := audioTraceRecord(at, 42, 7, 3, 2, "failed", test.err)
		want := "time=2026-11-24T08:00:00Z pid=42 generation=7 press=3 session=2 event=failed stage= result=" + test.want
		if got != want {
			t.Errorf("record = %q, want %q", got, want)
		}
	}
}

func TestAudioCompletionTraceAddsOnlyFixedPCMReceipt(t *testing.T) {
	at := time.Date(2026, 11, 24, 16, 0, 0, 0, time.FixedZone("local", 8*60*60))
	receipt := audiosession.PCMReceipt{
		SampleRate: 16000, SourceSamples: 320, SinkSamples: 160, Cutoff: true,
	}
	got := audioCompletionTraceRecord(at, 42, 7, 2, "failed", errors.New("private dictated payload"), receipt)
	want := "time=2026-11-24T08:00:00Z pid=42 generation=7 press=0 session=2 event=failed stage= result=error " +
		"pcm_rate_hz=16000 pcm_source_samples=320 pcm_source_eof=0 pcm_sink_accepted_samples=160 pcm_cutoff=1"
	if got != want {
		t.Fatalf("completion receipt = %q, want %q", got, want)
	}
	prepared := audioCompletionTraceRecord(at, 42, 7, 2, "prepared", nil, receipt)
	if prepared != audioTraceRecord(at, 42, 7, 0, 2, "prepared", nil) {
		t.Fatalf("non-terminal completion unexpectedly recorded PCM receipt: %q", prepared)
	}
}

func TestReceiverStopReceiptNamesHostStageWithoutTargetPayload(t *testing.T) {
	for _, tc := range []struct {
		stop bool
		want string
	}{{false, "source_stop_requested=0"}, {true, "source_stop_requested=1"}} {
		r := audiosession.PCMReceipt{SourceStopRequested: tc.stop}
		line := audioCompletionTraceRecord(time.Unix(0, 0), 1, 2, 3, "failed",
			fmt.Errorf("private target text: %w", errCompatReceiverStopped), r)
		if !strings.Contains(line, tc.want) || strings.Contains(line, "private") {
			t.Fatalf("incorrect terminal receipt %q", line)
		}
		other := audioCompletionTraceRecord(time.Unix(0, 0), 1, 2, 3, "failed", errors.New("other"), r)
		if strings.Contains(other, "source_stop_requested") {
			t.Fatalf("unrelated completion changed: %q", other)
		}
	}
}

func TestVoiceShortcutReceiptIdentifiesHostSubmissionOnly(t *testing.T) {
	token := preparedAudioToken(t)
	for _, tt := range []struct {
		batch, tail []bridge.Effect
		event       string
	}{
		{[]bridge.Effect{bridge.KeyDownEffect{}, bridge.KeyDownEffect{}}, []bridge.Effect{bridge.PrepareSourceEffect{Token: token}}, "shortcut_down"},
		{[]bridge.Effect{bridge.KeyUpEffect{}}, []bridge.Effect{bridge.CloseGateEffect{Token: token}}, "shortcut_up"},
		{[]bridge.Effect{bridge.TargetTapEffect{}}, []bridge.Effect{bridge.CloseGateEffect{Token: token}}, "shortcut_tap"},
		{[]bridge.Effect{bridge.KeyUpEffect{}}, nil, ""},
		{[]bridge.Effect{bridge.KeyDownEffect{}, bridge.KeyUpEffect{}}, []bridge.Effect{bridge.StopSourceEffect{Token: token}}, ""},
	} {
		id, event := voiceShortcutReceipt(tt.batch, tt.tail)
		if event != tt.event || (event != "" && id != token) {
			t.Fatalf("got %v %q want %q", id, event, tt.event)
		}
	}
}
