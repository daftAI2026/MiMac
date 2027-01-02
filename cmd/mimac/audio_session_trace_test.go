// [INPUT] Synthetic session transitions and delivery errors.
// [OUTPUT] Trace-stage, receipt and redaction regressions.
// [POS] Host audio-session and bounded paste diagnostic tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/testutil"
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

func TestRecordedRecognitionTraceSeparatesUnavailableAssetsFromMissingText(t *testing.T) {
	cfg := applespeech.Config{Locale: "zh-CN", SampleRate: 16000}
	samples := []int16{1, -1}
	_, missingModel := transcribeInterruptedWithSession(context.Background(), cfg, samples,
		func(context.Context, applespeech.Config) (interruptedSpeechSession, error) {
			return nil, fmt.Errorf("private recognition detail: %w", applespeech.ErrAssetsUnavailable)
		})
	_, missingText := transcribeInterruptedWithSession(context.Background(), cfg, samples,
		func(context.Context, applespeech.Config) (interruptedSpeechSession, error) {
			return &interruptedSpeechSessionStub{text: " "}, nil
		})
	for _, tc := range []struct {
		err  error
		want string
	}{
		{missingModel, "stage=recognition_prepare result=apple_assets_unavailable"},
		{missingText, "stage=recognition_final result=recognition_no_text"},
	} {
		line := audioTraceRecord(time.Unix(0, 0), 1, 2, 0, 3, "interrupted_fallback_transcription", tc.err)
		if !strings.HasSuffix(line, tc.want) || strings.Contains(line, "private") {
			t.Errorf("receipt = %q, want %q", line, tc.want)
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

func TestDictationOutputTraceRecordsOnlyFixedDeliveryReceipt(t *testing.T) {
	at := time.Date(2026, 12, 14, 15, 25, 27, 0, time.UTC)
	token := preparedAudioToken(t)
	for _, tc := range []struct {
		name    string
		receipt dictationOutputTrace
		want    string
	}{
		{
			name: "confirmed paste",
			receipt: dictationOutputTrace{
				result: dictationOutputTraceInserted, status: dictation.ConfirmedInserted,
				attempted: true, clipboardHandled: true,
			},
			want: "stage=delivery result=inserted delivery_status=confirmed_inserted delivery_attempted=1 clipboard_handled=1 delivery_error=none",
		},
		{
			name: "blocked before write",
			receipt: dictationOutputTrace{
				result: dictationOutputTraceAvailableToCopy, status: dictation.BlockedBeforeSend,
				attempted: true, errorCode: "no_insertion_target",
			},
			want: "stage=delivery result=available_to_copy delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=0 delivery_error=no_insertion_target",
		},
		{
			name:    "no final",
			receipt: dictationOutputTrace{result: dictationOutputTraceNoFinal},
			want:    "stage=settlement result=no_final delivery_status=none delivery_attempted=0 clipboard_handled=0 delivery_error=none",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dictationOutputTraceRecord(at, 42, token, tc.receipt)
			want := "time=2026-12-14T15:25:27Z pid=42 generation=1 press=0 session=1 " +
				"event=dictation_output_delivery " + tc.want
			if got != want || strings.Contains(got, "private") {
				t.Fatalf("trace = %q, want %q", got, want)
			}
		})
	}
}

func TestDictationOutputTraceRedactsUnknownDeliveryError(t *testing.T) {
	token := preparedAudioToken(t)
	known := fmt.Errorf("private text: %w", textoutput.ErrTargetChanged)
	if got := dictationOutputErrorCode(known); got != "target_changed" {
		t.Fatalf("known delivery error code = %q", got)
	}
	unknown := errors.New("private target text")
	line := dictationOutputTraceRecord(time.Unix(0, 0), 42, token, dictationOutputTrace{
		result: dictationOutputTraceFailed, status: dictation.BlockedBeforeSend,
		attempted: true, errorCode: dictationOutputErrorCode(unknown), recoveryCopy: "private target text",
	})
	if !strings.Contains(line, "stage=delivery") || !strings.Contains(line, "delivery_error=delivery_failed") || strings.Contains(line, "private target text") {
		t.Fatalf("trace exposed or lost the fixed error code: %q", line)
	}
}

func TestDictationOutputErrorCodesIdentifyDeliveryFailures(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{textoutput.ErrPostEventPermissionDenied, "post_event_permission_denied"},
		{errors.Join(textoutput.ErrProtectionUnknown, textoutput.ErrSecureInput), "protection_unknown"},
		{errors.Join(textoutput.ErrNoInsertionTarget, textoutput.ErrFocusedElementChanged), "focused_element_changed"},
		{textoutput.ErrFocusedWindowChanged, "focused_window_changed"},
		{textoutput.ErrSelectionChanged, "selection_changed"},
		{textoutput.ErrEventCreation, "event_creation_failed"},
		{textoutput.ErrNativeAX, "native_ax_failed"},
		{textoutput.ErrNativeUnavailable, "native_unavailable"},
		{textoutput.ErrClipboardChanged, "clipboard_changed"},
		{textoutput.ErrClipboardUnavailable, "clipboard_unavailable"},
		{errors.Join(textoutput.ErrClipboardSnapshotUnavailable, textoutput.ErrClipboardUnavailable), "clipboard_snapshot_unavailable"},
		{errors.Join(textoutput.ErrClipboardRestoreFailed, textoutput.ErrClipboardUnavailable), "clipboard_restore_failed"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			if got := dictationOutputErrorCode(fmt.Errorf("private data: %w", tc.err)); got != tc.code {
				t.Fatalf("delivery error code = %q, want %q", got, tc.code)
			}
		})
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
		origin      bridge.Event
		event       string
	}{
		{[]bridge.Effect{bridge.KeyDownEffect{}, bridge.KeyDownEffect{}}, []bridge.Effect{bridge.PrepareSourceEffect{Token: token}}, nil, "shortcut_down"},
		{[]bridge.Effect{bridge.KeyUpEffect{}}, []bridge.Effect{bridge.CloseGateEffect{Token: token}}, nil, "shortcut_up"},
		{[]bridge.Effect{bridge.TargetTapEffect{}}, []bridge.Effect{bridge.CloseGateEffect{Token: token}}, nil, "shortcut_tap"},
		{[]bridge.Effect{bridge.KeyUpEffect{}}, nil, nil, ""},
		{[]bridge.Effect{bridge.KeyDownEffect{}, bridge.KeyUpEffect{}}, []bridge.Effect{bridge.StopSourceEffect{Token: token}}, nil, ""},
		{[]bridge.Effect{bridge.KeyUpEffect{}}, nil, bridge.ReceiverStopped(token), "shortcut_up"},
	} {
		id, event := voiceShortcutReceipt(tt.batch, tt.tail, tt.origin)
		if event != tt.event || (event != "" && id != token) {
			t.Fatalf("got %v %q want %q", id, event, tt.event)
		}
	}
}

type capturedShortcutTrace struct {
	generation uint64
	press      uint64
	session    uint64
	event      string
	err        error
}

func captureShortcutTrace(dst *[]capturedShortcutTrace) func(uint64, uint64, uint64, string, error) {
	return func(generation, press, session uint64, event string, err error) {
		*dst = append(*dst, capturedShortcutTrace{
			generation: generation,
			press:      press,
			session:    session,
			event:      event,
			err:        err,
		})
	}
}

func stepWithShortcutTrace(d *deviceCoordinator, event bridge.Event, traces *[]capturedShortcutTrace) error {
	return d.stepWithAudioTrace(event, captureShortcutTrace(traces))
}

func TestVoicePromptShortcutStartsDiscoveryBeforeSynchronousReceipt(t *testing.T) {
	d, device := newEffectsTestCoordinator(t, bridge.PolicyAfterDrain, "RightCommand")
	var discovered bridge.SessionToken
	d.afterVoiceShortcut = func(token bridge.SessionToken) { discovered = token }
	press, err := bridge.NewPressToken(device, "voice", 1)
	testutil.NoError(t, err)
	var traced bool
	testutil.NoError(t, d.stepWithAudioTrace(bridge.VoiceBegan(press), func(_, _, id uint64, event string, err error) {
		if event != "shortcut_down" || err != nil {
			return
		}
		traced = true
		if discovered == (bridge.SessionToken{}) || discovered.ID() != id {
			t.Errorf("shortcut receipt ran before discovery was scheduled for session %d", id)
		}
	}))
	if !traced {
		t.Fatal("missing shortcut receipt")
	}
}

func TestReceiverStoppedShortcutReceiptUsesExactEventToken(t *testing.T) {
	d, device := newEffectsTestCoordinator(t, bridge.PolicyAfterDrain, "RightCommand")
	keys := d.sink.(*routedEffectsKeySink)
	audio := d.audio.(*routedEffectsAudioSink)
	var traces []capturedShortcutTrace

	press, err := bridge.NewPressToken(device, "voice", 1)
	testutil.NoError(t, err)
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.VoiceBegan(press), &traces))
	token := d.core.Snapshot().Session.Token
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.SourcePrepared(token, "first-source"), &traces))
	if got := len(audio.effects); got != 2 {
		t.Fatalf("prepare/open effects = %d, want 2", got)
	}

	testutil.NoError(t, stepWithShortcutTrace(d, bridge.ReceiverStopped(token), &traces))
	if len(keys.batches) != 2 || !reflect.DeepEqual(keys.batches[1], []bridge.Effect{bridge.KeyUpEffect{Key: "RightCommand"}}) {
		t.Fatalf("receiver stop key batches = %#v, want one KeyUp", keys.batches)
	}
	if got := len(audio.effects); got != 2 {
		t.Fatalf("ReceiverStopped submitted audio tail: %d effects", got-2)
	}
	if got := traces[len(traces)-1]; got.event != "shortcut_up" || got.session != token.ID() || got.generation != token.Device().Generation() || got.err != nil {
		t.Fatalf("successful receiver-stop receipt = %+v, want exact token and ok result", got)
	}

	traceCount, keyBatchCount := len(traces), len(keys.batches)
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.ReceiverStopped(token), &traces))
	if len(traces) != traceCount || len(keys.batches) != keyBatchCount {
		t.Fatalf("duplicate ReceiverStopped produced receipt/key output: traces=%d keys=%d", len(traces), len(keys.batches))
	}

	testutil.NoError(t, stepWithShortcutTrace(d, bridge.VoiceEnded(press), &traces))
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.SourceFailed(token), &traces))
	secondPress, err := bridge.NewPressToken(device, "voice", 2)
	testutil.NoError(t, err)
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.VoiceBegan(secondPress), &traces))
	secondToken := d.core.Snapshot().Session.Token
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.SourcePrepared(secondToken, "second-source"), &traces))
	traceCount, keyBatchCount = len(traces), len(keys.batches)
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.ReceiverStopped(token), &traces))
	if len(traces) != traceCount || len(keys.batches) != keyBatchCount {
		t.Fatalf("stale ReceiverStopped affected current session: traces=%d keys=%d", len(traces), len(keys.batches))
	}
	if state := d.core.Snapshot(); !state.HasSession || state.Session.Token != secondToken || len(state.HeldKeys) != 1 {
		t.Fatalf("stale ReceiverStopped changed current owner: %+v", state)
	}
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.ReceiverStopped(secondToken), &traces))
	if got := traces[len(traces)-1]; got.event != "shortcut_up" || got.session != secondToken.ID() || got.generation != secondToken.Device().Generation() {
		t.Fatalf("current receiver-stop receipt = %+v, want current exact token", got)
	}

	ordinaryPress, err := bridge.NewPressToken(device, "ordinary", 3)
	testutil.NoError(t, err)
	traceCount = len(traces)
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.OrdinaryBegan(ordinaryPress, "A"), &traces))
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.OrdinaryEnded(ordinaryPress), &traces))
	if len(traces) != traceCount {
		t.Fatalf("ordinary key generated voice shortcut receipt: %+v", traces[traceCount:])
	}
}

func TestReceiverStoppedShortcutReceiptKeepsNativeSubmitFailure(t *testing.T) {
	d, device := newEffectsTestCoordinator(t, bridge.PolicyAfterDrain, "RightCommand")
	keys := d.sink.(*routedEffectsKeySink)
	var traces []capturedShortcutTrace

	press, err := bridge.NewPressToken(device, "voice", 1)
	testutil.NoError(t, err)
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.VoiceBegan(press), &traces))
	token := d.core.Snapshot().Session.Token
	testutil.NoError(t, stepWithShortcutTrace(d, bridge.SourcePrepared(token, "source"), &traces))
	nativeErr := errors.New("private keyboard submission detail")
	keys.failAt = map[int]error{2: nativeErr}
	if err := stepWithShortcutTrace(d, bridge.ReceiverStopped(token), &traces); !errors.Is(err, nativeErr) {
		t.Fatalf("ReceiverStopped submit error = %v, want native error", err)
	}
	var shortcutUps []capturedShortcutTrace
	for _, got := range traces {
		if got.event == "shortcut_up" {
			shortcutUps = append(shortcutUps, got)
		}
	}
	if len(shortcutUps) != 1 {
		t.Fatalf("failed receiver-stop shortcut_up receipts = %+v, want exactly one", shortcutUps)
	}
	if got := shortcutUps[0]; got.session != token.ID() || got.generation != token.Device().Generation() || !errors.Is(got.err, nativeErr) {
		t.Fatalf("failed receiver-stop receipt = %+v, want exact token and native result", got)
	}
	line := audioTraceRecord(time.Unix(0, 0), 1, shortcutUps[0].generation, shortcutUps[0].press, shortcutUps[0].session, shortcutUps[0].event, shortcutUps[0].err)
	if !strings.Contains(line, "event=shortcut_up") || !strings.Contains(line, "result=error") || strings.Contains(line, "private keyboard submission detail") {
		t.Fatalf("native failure receipt is not fixed-code/redacted: %q", line)
	}
}

func TestR7TraceExposesSourceGapOnSuccessfulDrain(t *testing.T) {
	at := time.Now()
	receipt := audiosession.PCMReceipt{
		SampleRate: 16000, SourceSamples: 48240, SourceEOF: true, SinkSamples: 48240,
		AdmittedAt: at, HeldFor: 7250 * time.Millisecond, LongestQuietSamples: 160,
		SourceMetrics: audiosession.SourceMetrics{
			Known: true, DecodedSamples: 48240, StreamStartedAt: at.Add(30 * time.Millisecond),
			FirstPacketAt: at.Add(75 * time.Millisecond), MaxPacketInterval: 53 * time.Millisecond,
		},
		ReceiverTimeline: audiosession.ReceiverTimeline{
			FirstReady: at.Add(200 * time.Millisecond), FirstFalse: at.Add(time.Second),
			TransientRecovered: at.Add(1030 * time.Millisecond), SustainedStop: at.Add(7200 * time.Millisecond),
		},
	}
	trace := audioCompletionTraceRecord(at, 42, 1, 2, "drained", nil, receipt) + audioSourceTraceFields(receipt)
	for _, want := range []string{
		"pcm_source_samples=48240", "pcm_sink_accepted_samples=48240", "pcm_source_decoded_samples=48240",
		"press_held_ms=7250.000", "source_duration_ms=3015.000", "source_coverage_pct=41.586", "source_gap_ms=4235.000",
		"ble_first_packet_ms=45.000", "ble_first_packet_from_admission_ms=75.000", "ble_max_callback_interval_ms=53.000",
		"source_longest_quiet_ms=10.000", "first_ready_ms=200.000", "first_false_ms=1000.000",
		"transient_recovered_ms=1030.000", "sustained_stop_ms=7200.000",
	} {
		if !strings.Contains(trace, want) {
			t.Errorf("trace field missing: %s", want)
		}
	}
}

func TestDirectFinalDiagnosticSharesDeliveryTraceAndRedactsValues(t *testing.T) {
	for _, reason := range []string{"secure_input", "editable_false", "readonly_true", "setter_unavailable", "secure_event", "secure_field",
		"protected_content", "protection_missing", "protection_invalid", "path_cycle", "path_invalid", "path_limit"} {
		d := textoutput.DeliveryDiagnostic{Stage: "revalidate", Role: "editor", Operation: "read_selection", Reason: reason, AXCode: -25202, AXDepth: 12, FocusRefetches: 1, FinalTransport: "pid_paste", HasRejection: true}
		line := dictationOutputTraceRecord(time.Unix(0, 0), 42, preparedAudioToken(t), dictationOutputTrace{attempted: true, status: dictation.BlockedBeforeSend, diagnostic: d})
		if !strings.Contains(line, "rejection_stage=revalidate rejection_role=editor rejection_reason="+reason+" ax_operation=read_selection ax_code=-25202 focus_refetches=1 final_transport=pid_paste") || !strings.Contains(line, "ax_depth=12") {
			t.Fatal(line)
		}
	}
	d := textoutput.DeliveryDiagnostic{Stage: "private", Role: "private", Operation: "private", Reason: "private", FocusRefetches: 25, FinalTransport: "private", HasRejection: true}
	if line := directFinalTraceFields(d); strings.Contains(line, "private") || strings.Contains(line, "ax_depth=") || !strings.Contains(line, "focus_refetches=1") {
		t.Fatal(line)
	}
}

func TestDirectFinalSentTraceDoesNotReportARejection(t *testing.T) {
	d := textoutput.DeliveryDiagnostic{HasRejection: true, Reason: "lookup_failed", Operation: "pid_paste", FinalTransport: "pid_paste"}
	line := dictationOutputTraceRecord(time.Unix(0, 0), 42, preparedAudioToken(t), dictationOutputTrace{attempted: true, status: dictation.SentUnverified, diagnostic: d})
	if strings.Contains(line, "rejection_") || !strings.Contains(line, "sent=1") || !strings.Contains(line, "readback=unverified") {
		t.Fatal(line)
	}
}

func TestFirstAXStepOnlyReportsKnownCaptureStages(t *testing.T) {
	for _, step := range []string{"editable_root", "private-data", ""} {
		fields := directFinalTraceFields(textoutput.DeliveryDiagnostic{FirstAXCode: -25202, FirstAXStep: step, Step: "before_borrow"})
		if strings.Contains(fields, "private-data") || strings.Contains(fields, " first_ax_step=") != (step == "editable_root") {
			t.Fatal(fields)
		}
	}
}

func TestDirectFinalTraceOnlyBlockedHasRejection(t *testing.T) {
	for _, status := range []dictation.DeliveryStatus{dictation.ConfirmedInserted, dictation.ClipboardRestoreFailed, dictation.SentUnverified, dictation.BlockedBeforeSend} {
		d := textoutput.DeliveryDiagnostic{HasRejection: true, Reason: "lookup_failed", Step: "before_post", FirstAXCode: -25202, LastAXCode: -25204, FocusRefetches: 1, RemainingMS: 87, RefetchSkip: "private", Readback: "private"}
		line := dictationOutputTraceRecord(time.Unix(0, 0), 42, preparedAudioToken(t), dictationOutputTrace{attempted: true, status: status, diagnostic: d})
		if strings.Contains(line, "rejection_") != (status == dictation.BlockedBeforeSend) || strings.Contains(line, "private") || !strings.Contains(line, "step=before_post first_ax_code=-25202 last_ax_code=-25204 remaining_ms=87 refetch_attempted=1 refetch_adopted=0") {
			t.Fatal(line)
		}
	}
}

func TestSourceMetricsIdentifyOnlyStartedNativeStreams(t *testing.T) {
	receipt := audiosession.PCMReceipt{SourceMetrics: audiosession.SourceMetrics{
		Known: true, ConnectionID: 7, StreamID: 0, Packets: 2,
	}}
	if line := audioSourceTraceFields(receipt); strings.Contains(line, "ble_connection=") {
		t.Fatal(line)
	}
	receipt.SourceMetrics.StreamStartedAt = time.Unix(123, 0)
	line := audioSourceTraceFields(receipt)
	if !strings.Contains(line, " ble_connection=7 ble_stream_id=0 ble_packets=2") {
		t.Fatal(line)
	}
	if strings.Contains(audioCompletionTraceRecord(time.Now(), 11, 2, 3, "drained", nil, receipt), "ble_") {
		t.Fatal("native diagnostics changed the main trace schema")
	}
	receipt.SourceMetrics.ConnectionID = 0
	if strings.Contains(audioSourceTraceFields(receipt), "ble_connection=") {
		t.Fatal("no connection ID available")
	}
}

func TestIMECaptureTraceDistinguishesLocalReadinessFromNativeEdits(t *testing.T) {
	start := time.Unix(1234, 0)
	r := &imeCaptureRelay{panelOpenAt: start, panelArmedAt: start.Add(51 * time.Millisecond),
		shortcutAt: start.Add(53 * time.Millisecond)}
	empty := imeCaptureTraceFields(r)
	if empty != " marked_updates=0 insert_updates=0 panel_open_ms=51.000 armed_to_shortcut_ms=2.000" {
		t.Fatal(empty)
	}
	r.markedUpdates, r.insertUpdates = 36, 2
	r.firstMarkedAt = r.shortcutAt.Add(104 * time.Millisecond)
	r.firstInsertAt = r.shortcutAt.Add(703 * time.Millisecond)
	r.finishStartedAt = r.shortcutAt.Add(time.Second)
	r.lastInsertAt = r.finishStartedAt.Add(677 * time.Millisecond)
	got := imeCaptureTraceFields(r)
	for _, field := range []string{"first_marked_from_shortcut_ms=104.000", "first_insert_from_shortcut_ms=703.000", "last_insert_from_finish_ms=677.000"} {
		if !strings.Contains(got, field) {
			t.Fatal(got)
		}
	}
}

func TestSparseSourceRequiresSustainedShortfallInsidePacketSpan(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		name           string
		heldMS, spanMS int
		packets        uint64
		want           bool
	}{
		{"slow tail", 14270, 14309, 801, true},
		{"near nominal", 5003, 5017, 323, false},
		{"slow throughout", 5750, 5592, 236, true},
		{"late start or early stop only", 5750, 3530, 236, false},
		{"short hold inside a longer stream", 3550, 5750, 236, false},
		{"near boundary", 10000, 10000, 600, true},
		{"long low drift", 120000, 120000, 7900, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := tc.packets * 240
			last := at.Add(time.Duration(tc.spanMS) * time.Millisecond)
			r := audiosession.PCMReceipt{
				SourceEOF: true, SourceSamples: n, SinkSamples: n, SampleRate: 16000,
				HeldFor: time.Duration(tc.heldMS) * time.Millisecond,
				SourceMetrics: audiosession.SourceMetrics{
					Known: true, ConnectionID: 1, StreamStartedAt: at, FirstPacketAt: at, LastPacketAt: last,
					StreamStoppedAt: last.Add(20 * time.Millisecond), DecodedSamples: n, Packets: tc.packets,
					SyncCount: 2, FirstSyncSequence: 65535, LastSyncSequence: 0,
				},
			}
			line := audioSourceTraceFields(r)
			for _, want := range []string{
				fmt.Sprintf("ble_packet_span_ms=%d.000", tc.spanMS),
				fmt.Sprintf("ble_sparse=%d", boolNumber(tc.want)),
				"ble_last_to_stop_ms=20.000", "ble_sync_count=2 ble_first_sync_seq=65535 ble_last_sync_seq=0",
			} {
				if !strings.Contains(line, want) {
					t.Fatalf("missing %s in %s", want, line)
				}
			}
			r.Cutoff = true
			if sparseAudioSource(r) {
				t.Fatal("classified a cutoff")
			}
			r.Cutoff = false
			r.SourceSamples--
			if sparseAudioSource(r) {
				t.Fatal("classified inconsistent receipts")
			}
		})
	}
}

func TestDirectDeliveryTraceSeparatesMenuRetentionAndSend(t *testing.T) {
	for _, tc := range []struct {
		disposition string
		sent        bool
	}{{"retained", false}, {"restored", true}, {"changed", true}, {"blocked", false}} {
		d := textoutput.DeliveryDiagnostic{Step: "capture_check", CaptureCheckStep: "selection", CaptureCheckAXCalls: 6, CaptureCheckSlowestMS: 122, CaptureCheckStartRemainingMS: 97, CaptureCheckReject: "timeout", Sent: tc.sent}
		line := dictationOutputTraceRecord(time.Unix(0, 0), 42, preparedAudioToken(t), dictationOutputTrace{clipboardHandled: true, menuAvailable: true, clipboardDisposition: tc.disposition, diagnostic: d})
		for _, want := range []string{"menu_available=1 clipboard_disposition=" + tc.disposition, fmt.Sprintf("sent=%d", boolNumber(tc.sent)), "capture_check_step=selection capture_check_ax_calls=6 capture_check_slowest_ms=122 refetch_start_remaining_ms=97 capture_check_reject=timeout"} {
			if !strings.Contains(line, want) {
				t.Fatalf("missing %q: %s", want, line)
			}
		}
	}
}

func TestDirectFinalSelectionTraceOnlyContainsFixedCodes(t *testing.T) {
	d := textoutput.DeliveryDiagnostic{FinalTransport: "pid_paste", GapSkip: "none", PasteOnlyReason: "range_adopted", RangeSource: "leaf", SameLeaf: "yes", SameRoot: "not_applicable", RetryReadResult: "recovered"}
	if got := directFinalTraceFields(d); !strings.Contains(got, " gap_skip=none paste_only_reason=range_adopted range_source=leaf same_leaf=yes same_root=not_applicable retry_read_result=recovered") {
		t.Error(got)
	}
	d.HasRejection = true
	for _, probe := range []string{"invalidated", "live", "private"} {
		d.PreviousEditor = probe
		if got := directFinalTraceFields(d); strings.Contains(got, " previous_editor="+probe) != (probe != "private") {
			t.Error(got)
		}
	}
	d.PreviousEditor, d.Sent = "invalidated", true
	if got := directFinalTraceFields(d); strings.Contains(got, "previous_editor=") {
		t.Error(got)
	}
	d.GapSkip, d.PasteOnlyReason, d.RangeSource, d.SameLeaf, d.SameRoot, d.RetryReadResult = "private", "private", "private", "private", "private", "private"
	if got := directFinalTraceFields(d); strings.Contains(got, "private") {
		t.Error(got)
	}
}

func TestDirectWriteTimingTrace(t *testing.T) {
	d := textoutput.DeliveryDiagnostic{Timing: textoutput.WriteTiming{Measured: true, PrepareUS: 15, CallUS: 70_000_000, FinishUS: -1}}
	if s := directFinalTraceFields(d); !strings.Contains(s, " write_prepare_us=15") || strings.Contains(s, " write_call_us=") || strings.Contains(s, " write_finish_us=") {
		t.Fatal(s)
	}
	d.Sent = true
	if s := directFinalTraceFields(d); !strings.Contains(s, " write_prepare_us=15 write_call_us=60000000 write_finish_us=0") {
		t.Fatal(s)
	}
	d.Timing.Measured = false
	if s := directFinalTraceFields(d); strings.Contains(s, " write_prepare_us=") {
		t.Fatal(s)
	}
}

func TestDirectTargetTimingTraceIsNumericAndIndependent(t *testing.T) {
	token := preparedAudioToken(t)
	receipt := dictationOutputTrace{
		targetTiming: directTargetTiming{Measured: true, CaptureUS: 1234, CaptureToDeliveryStartUS: 5678},
	}
	line := dictationOutputTraceRecord(time.Unix(0, 0), 42, token, receipt)
	if !strings.Contains(line, " target_capture_us=1234 capture_to_delivery_start_us=5678") {
		t.Fatal(line)
	}
	if line := directTargetTimingFields(directTargetTiming{}); line != "" {
		t.Fatalf("unmeasured timing was emitted: %s", line)
	}
	clamped := directTargetTimingFields(directTargetTiming{Measured: true, CaptureUS: -2, CaptureToDeliveryStartUS: 70_000_000})
	if !strings.Contains(clamped, " target_capture_us=0 capture_to_delivery_start_us=60000000") {
		t.Fatal(clamped)
	}
}

func TestWorkerTraceBackendReceiptUsesKnownCodes(t *testing.T) {
	for _, tc := range []struct {
		backend  string
		fallback bool
	}{
		{backend: "mlx"},
		{backend: "gguf"},
		{backend: "gguf", fallback: true},
		{backend: "whisper"},
		{backend: "sherpa"},
	} {
		got := workerTraceFields(localasr.WorkerMetadata{
			Generation: 1, Backend: tc.backend, MLXFallback: tc.fallback,
		})
		want := fmt.Sprintf(" worker_backend=%s worker_mlx_fallback=%d", tc.backend, boolNumber(tc.fallback))
		if !strings.HasSuffix(got, want) {
			t.Errorf("backend receipt = %q, want suffix %q", got, want)
		}
	}

	for _, tc := range []struct {
		name     string
		backend  string
		fallback bool
	}{
		{name: "unknown backend", backend: "private-input"},
		{name: "empty backend"},
		{name: "mlx cannot be fallback", backend: "mlx", fallback: true},
		{name: "whisper cannot be fallback", backend: "whisper", fallback: true},
		{name: "sherpa cannot be fallback", backend: "sherpa", fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := workerTraceFields(localasr.WorkerMetadata{
				Generation: 1, Backend: tc.backend, MLXFallback: tc.fallback,
			})
			if strings.Contains(got, "worker_backend=") || strings.Contains(got, "worker_mlx_fallback=") ||
				strings.Contains(got, "private-input") {
				t.Fatalf("invalid or unbounded backend receipt: %q", got)
			}
		})
	}
	if got := workerTraceFields(localasr.WorkerMetadata{Backend: "mlx"}); got != "" {
		t.Fatalf("backend without a worker generation was recorded: %q", got)
	}
}

func TestWorkerTraceDecoderReceiptIsOptionalAndMLXOnly(t *testing.T) {
	stats := localasr.DecoderStats{
		Reports: 2, KVReused: 9, Prefilled: 4, GuessChecked: 7, GuessAccepted: 5,
		ShadowChecked: 3, DFlashProposed: 8, DFlashAccepted: 6, DFlashFailed: 2,
	}
	want := " decoder_reports=2 kv_reused=9 prefilled=4 guess_checked=7 guess_accepted=5 shadow_checked=3 dflash_proposed=8 dflash_accepted=6 dflash_failed=2"
	got := workerTraceFields(localasr.WorkerMetadata{Generation: 1, Backend: "mlx", Decoder: stats})
	if !strings.HasSuffix(got, want) {
		t.Fatalf("decoder receipt = %q, want suffix %q", got, want)
	}
	if strings.Contains(got, "recognized_text") || strings.Contains(got, "transcript") {
		t.Fatalf("decoder receipt contains content: %q", got)
	}

	legacy := workerTraceFields(localasr.WorkerMetadata{Generation: 1, Backend: "mlx"})
	if strings.Contains(legacy, "decoder_reports=") {
		t.Fatalf("empty optional decoder receipt was emitted: %q", legacy)
	}

	for _, tc := range []struct {
		name string
		meta localasr.WorkerMetadata
	}{
		{name: "zero reports", meta: localasr.WorkerMetadata{Generation: 1, Backend: "mlx", Decoder: localasr.DecoderStats{Reports: 0}}},
		{name: "non MLX", meta: localasr.WorkerMetadata{Generation: 1, Backend: "gguf", Decoder: stats}},
		{name: "unknown backend", meta: localasr.WorkerMetadata{Generation: 1, Backend: "private", Decoder: stats}},
		{name: "invalid fallback identity", meta: localasr.WorkerMetadata{Generation: 1, Backend: "mlx", MLXFallback: true, Decoder: stats}},
		{name: "no worker generation", meta: localasr.WorkerMetadata{Backend: "mlx", Decoder: stats}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := workerTraceFields(tc.meta); strings.Contains(got, "decoder_reports=") {
				t.Fatalf("invalid or unavailable decoder receipt was emitted: %q", got)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		stats localasr.DecoderStats
	}{
		{name: "negative KV reused", stats: localasr.DecoderStats{Reports: 1, KVReused: -1}},
		{name: "negative prefill", stats: localasr.DecoderStats{Reports: 1, Prefilled: -1}},
		{name: "prefill exceeds reused KV", stats: localasr.DecoderStats{Reports: 1, KVReused: 1, Prefilled: 2}},
		{name: "negative guess checked", stats: localasr.DecoderStats{Reports: 1, GuessChecked: -1}},
		{name: "guess accepted exceeds checked", stats: localasr.DecoderStats{Reports: 1, GuessChecked: 1, GuessAccepted: 2}},
		{name: "negative shadow checked", stats: localasr.DecoderStats{Reports: 1, ShadowChecked: -1}},
		{name: "shadow checked exceeds guesses", stats: localasr.DecoderStats{Reports: 1, GuessChecked: 1, ShadowChecked: 2}},
		{name: "negative DFlash proposed", stats: localasr.DecoderStats{Reports: 1, DFlashProposed: -1}},
		{name: "DFlash accepted exceeds proposed", stats: localasr.DecoderStats{Reports: 1, DFlashProposed: 1, DFlashAccepted: 2}},
		{name: "negative DFlash failed", stats: localasr.DecoderStats{Reports: 1, DFlashFailed: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := workerTraceFields(localasr.WorkerMetadata{Generation: 1, Backend: "mlx", Decoder: tc.stats})
			if strings.Contains(got, "decoder_reports=") {
				t.Fatalf("invalid decoder receipt was emitted: %q", got)
			}
		})
	}
}

func TestDraftReceiptSeparatesSelectionFromLoad(t *testing.T) {
	for _, tc := range []struct {
		requested, loaded bool
		want              string
	}{
		{false, false, "dflash_requested=0 dflash_loaded=0"},
		{true, false, "dflash_requested=1 dflash_loaded=0"},
		{true, true, "dflash_requested=1 dflash_loaded=1"},
		{false, true, ""},
	} {
		m := localasr.WorkerMetadata{Generation: 1, Backend: "mlx", DFlashRequested: tc.requested, DFlashLoaded: tc.loaded}
		line := workerTraceFields(m)
		if !strings.Contains(line, tc.want) || tc.want == "" && strings.Contains(line, "dflash_loaded") {
			t.Fatalf("incorrect draft receipt %q", line)
		}
		m.Backend = "gguf"
		if strings.Contains(workerTraceFields(m), "dflash_loaded") {
			t.Error("reported a draft on an unrelated backend")
		}
	}
}

func TestWorkerTraceInferenceFailure(t *testing.T) {
	got := workerTraceFields(localasr.WorkerMetadata{Generation: 1, Backend: "mlx", ExitReason: "inference_failed"})
	if !strings.Contains(got, " worker_exit_reason=inference_failed ") {
		t.Fatalf("missing inference failure code: %s", got)
	}
}
