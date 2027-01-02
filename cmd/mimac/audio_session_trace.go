// [INPUT] Session tokens, stage outcomes, editor and relay observations and audio and short-tail counters.
// [OUTPUT] Event-timed edge, microphone, write timing and bounded worker diagnostics without device names or content.
// [POS] Host audio-session tracing, including lease and worker failures.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/platform/audioroute"
)

// Resolve the packaged App's data directory on the host thread. Workers can
// append their fixed-code receipts using the path captured for that session.
func audioSessionTracePath() string {
	if !mygo.App.IsPackaged() {
		return ""
	}
	path, _ := hostDataPath("audio-session.log")
	return path
}

// The offline inspector accepts the fixed session log schema. Keep extended
// counters and editor receipts in a companion log keyed by the same session.
func audioSessionMetricsPath() string {
	if !mygo.App.IsPackaged() {
		return ""
	}
	path, _ := hostDataPath("audio-session-metrics.log")
	return path
}

// Only fixed stage and result codes leave the audio path. A target error may
// contain text from another application and must not be persisted verbatim.
func traceAudioSession(generation, press, session uint64, event string, err error) {
	traceAudioSessionAt(time.Now(), generation, press, session, event, err)
}

func traceAudioSessionAt(at time.Time, generation, press, session uint64, event string, err error) {
	if path := audioSessionTracePath(); path != "" {
		appendPrivateTrace(path, audioTraceRecord(at, os.Getpid(), generation, press, session, event, err))
	}
}

// Preserve the native callback counts without recording any composed text.
func traceIMECaptureSettlement(r *imeCaptureRelay, event string) {
	line := audioTraceRecord(time.Now(), os.Getpid(), r.token.Device().Generation(), 0, r.token.ID(), event, nil)
	if path := audioSessionTracePath(); path != "" {
		appendPrivateTrace(path, line)
	}
	if path := audioSessionMetricsPath(); path != "" {
		appendPrivateTrace(path, line+imeCaptureTraceFields(r))
	}
}

// A current AppKit input context is only local readiness. The first actual
// marked or inserted text is measured separately and may never arrive.
func imeCaptureTraceFields(r *imeCaptureRelay) string {
	fields := fmt.Sprintf(" marked_updates=%d insert_updates=%d", r.markedUpdates, r.insertUpdates)
	for _, step := range []struct {
		name       string
		start, end time.Time
	}{
		{"panel_open_ms", r.panelOpenAt, r.panelArmedAt},
		{"armed_to_shortcut_ms", r.panelArmedAt, r.shortcutAt},
		{"first_marked_from_shortcut_ms", r.shortcutAt, r.firstMarkedAt},
		{"first_insert_from_shortcut_ms", r.shortcutAt, r.firstInsertAt},
		{"last_insert_from_finish_ms", r.finishStartedAt, r.lastInsertAt},
	} {
		if !step.start.IsZero() && !step.end.IsZero() {
			fields += fmt.Sprintf(" %s=%.3f", step.name, audioMilliseconds(step.end.Sub(step.start)))
		}
	}
	return fields
}

// The editor settlement has its own receipt, even when no recognizer ran.
func traceDictationRelayDelivery(token bridge.SessionToken, outcome relayDeliveryOutcome, status textoutput.DeliveryStatus, d textoutput.RelayDiagnostic, suffix textoutput.SuffixStatus) {
	line := dictationRelayDeliveryTraceRecord(time.Now(), os.Getpid(), token, outcome)
	if path := audioSessionTracePath(); path != "" {
		appendPrivateTrace(path, line)
	}
	if path := audioSessionMetricsPath(); path != "" {
		if status == "" {
			status = textoutput.DeliveryBlockedBeforeSend
		}
		if d.FirstBlock == "" {
			d.FirstBlock = "none"
		}
		if d.DraftPhase == "" {
			d.DraftPhase = "none"
		}
		line += fmt.Sprintf(" delivery=%s first_block=%s ax_code=%d editor_process=%d editor_window=%d editor_field=%d draft_phase=%s draft_utf16=%d",
			status, d.FirstBlock, d.AXCode, d.Process, d.Window, d.Field, d.DraftPhase, d.DraftUTF16)
		if d.AXBlock != "" {
			line += " ax_block=" + d.AXBlock
		}
		if d.LastBlock != "" {
			line += " last_block=" + d.LastBlock
		}
		line += fmt.Sprintf(" ax_invalidated=%d ax_reanchored=%d", d.Invalidated, boolNumber(d.Reanchored))
		reason, reject := d.ObservationCodes()
		line += fmt.Sprintf(" observer_registered=%d observer_wakes=%d reanchor_reason=%s reanchor_reject=%s rescued_before_clear=%d",
			boolNumber(d.ObserverRegistered), d.ObserverWakes, reason, reject, boolNumber(d.RescuedBeforeClear))
		if suffix != "" {
			line += " suffix=" + string(suffix)
		}
		appendPrivateTrace(path, line)
	}
}

type dictationOutputTraceResult uint8

const (
	dictationOutputTraceUnknown dictationOutputTraceResult = iota
	dictationOutputTraceNoFinal
	dictationOutputTraceNotClaimed
	dictationOutputTraceAvailableToCopy
	dictationOutputTraceInserted
	dictationOutputTraceSentUnverified
	dictationOutputTraceClipboardRestoreFailed
	dictationOutputTraceFailed
	dictationOutputTraceSuperseded
)

type dictationOutputTrace struct {
	result               dictationOutputTraceResult
	status               dictation.DeliveryStatus
	attempted            bool
	clipboardHandled     bool
	menuAvailable        bool
	clipboardDisposition string
	recoveryCopy         string
	errorCode            string
	diagnostic           textoutput.DeliveryDiagnostic
	targetTiming         directTargetTiming
}

func dictationOutputTraceForOutcome(outcome dictationDelivery) dictationOutputTraceResult {
	switch outcome {
	case dictationInserted:
		return dictationOutputTraceInserted
	case dictationAvailableToCopy:
		return dictationOutputTraceAvailableToCopy
	case dictationSentUnverified:
		return dictationOutputTraceSentUnverified
	case dictationClipboardRestoreFailed:
		return dictationOutputTraceClipboardRestoreFailed
	case dictationDeliveryFailed:
		return dictationOutputTraceFailed
	default:
		return dictationOutputTraceUnknown
	}
}

func dictationOutputTraceResultCode(result dictationOutputTraceResult) string {
	switch result {
	case dictationOutputTraceSuperseded:
		return "superseded"
	case dictationOutputTraceNoFinal:
		return "no_final"
	case dictationOutputTraceNotClaimed:
		return "not_claimed"
	case dictationOutputTraceAvailableToCopy:
		return "available_to_copy"
	case dictationOutputTraceInserted:
		return "inserted"
	case dictationOutputTraceSentUnverified:
		return "sent_unverified"
	case dictationOutputTraceClipboardRestoreFailed:
		return "clipboard_restore_failed"
	case dictationOutputTraceFailed:
		return "failed"
	default:
		return "unknown"
	}
}

func dictationOutputDeliveryStatusCode(status dictation.DeliveryStatus) string {
	switch status {
	case "":
		return "none"
	case dictation.ConfirmedInserted:
		return "confirmed_inserted"
	case dictation.SentUnverified:
		return "sent_unverified"
	case dictation.BlockedBeforeSend:
		return "blocked_before_send"
	case dictation.ClipboardRestoreFailed:
		return "clipboard_restore_failed"
	case dictation.AvailableToCopy:
		return "available_to_copy"
	default:
		return "unknown"
	}
}

func dictationOutputErrorCode(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, textoutput.ErrProtectionUnknown):
		return "protection_unknown"
	case errors.Is(err, textoutput.ErrNoFrontmostApp):
		return "no_frontmost_app"
	case errors.Is(err, textoutput.ErrNoFocusedElement):
		return "no_focused_element"
	case errors.Is(err, textoutput.ErrSecureInput):
		return "secure_input"
	case errors.Is(err, textoutput.ErrPostEventPermissionDenied):
		return "post_event_permission_denied"
	case errors.Is(err, textoutput.ErrPermissionDenied):
		return "permission_denied"
	case errors.Is(err, textoutput.ErrFocusedElementChanged):
		return "focused_element_changed"
	case errors.Is(err, textoutput.ErrFocusedWindowChanged):
		return "focused_window_changed"
	case errors.Is(err, textoutput.ErrSelectionChanged):
		return "selection_changed"
	case errors.Is(err, textoutput.ErrTargetChanged):
		return "target_changed"
	case errors.Is(err, textoutput.ErrNotEditable):
		return "not_editable"
	case errors.Is(err, textoutput.ErrUnsupportedText):
		return "unsupported_text"
	case errors.Is(err, textoutput.ErrEventCreation):
		return "event_creation_failed"
	case errors.Is(err, textoutput.ErrEventPayload):
		return "event_payload"
	case errors.Is(err, textoutput.ErrNoInsertionTarget):
		return "no_insertion_target"
	case errors.Is(err, textoutput.ErrClipboardRestoreFailed):
		return "clipboard_restore_failed"
	case errors.Is(err, textoutput.ErrClipboardChanged):
		return "clipboard_changed"
	case errors.Is(err, textoutput.ErrClipboardSnapshotUnavailable):
		return "clipboard_snapshot_unavailable"
	case errors.Is(err, textoutput.ErrClipboardUnavailable):
		return "clipboard_unavailable"
	case errors.Is(err, textoutput.ErrSentUnverified):
		return "sent_unverified"
	case errors.Is(err, textoutput.ErrInsertionUnconfirmed):
		return "insertion_unconfirmed"
	case errors.Is(err, textoutput.ErrUnsupported):
		return "unsupported_platform"
	case errors.Is(err, textoutput.ErrUnsupportedTarget):
		return "unsupported_target"
	case errors.Is(err, textoutput.ErrInvalidTarget):
		return "invalid_target"
	case errors.Is(err, textoutput.ErrInvalidUTF8):
		return "invalid_utf8"
	case errors.Is(err, textoutput.ErrNUL):
		return "nul_text"
	case errors.Is(err, textoutput.ErrTooLarge):
		return "text_too_large"
	case errors.Is(err, textoutput.ErrClosed):
		return "target_closed"
	case errors.Is(err, textoutput.ErrAlreadySubmitted):
		return "already_submitted"
	case errors.Is(err, textoutput.ErrNativeAX):
		return "native_ax_failed"
	case errors.Is(err, textoutput.ErrNativeUnavailable):
		return "native_unavailable"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	default:
		return "delivery_failed"
	}
}

func dictationOutputTraceRecord(at time.Time, pid int, token bridge.SessionToken, receipt dictationOutputTrace) string {
	stage := "settlement"
	if receipt.attempted {
		stage = "delivery"
	}
	line := audioTraceLine(at, pid, token.Device().Generation(), 0, token.ID(),
		"dictation_output_delivery", stage, dictationOutputTraceResultCode(receipt.result))
	errorCode := receipt.errorCode
	if errorCode == "" {
		errorCode = "none"
	}
	line = fmt.Sprintf("%s delivery_status=%s delivery_attempted=%d clipboard_handled=%d delivery_error=%s", line,
		dictationOutputDeliveryStatusCode(receipt.status), boolNumber(receipt.attempted), boolNumber(receipt.clipboardHandled), errorCode)
	switch receipt.clipboardDisposition {
	case "none", "retained", "restored", "changed", "blocked", "failed":
		line += fmt.Sprintf(" menu_available=%d clipboard_disposition=%s", boolNumber(receipt.menuAvailable), receipt.clipboardDisposition)
	}
	switch receipt.recoveryCopy {
	case "copied", "changed", "failed", "blocked":
		line += " recovery_copy=" + receipt.recoveryCopy
	}
	d := receipt.diagnostic
	if receipt.status != dictation.BlockedBeforeSend && d.HasRejection {
		d.HasRejection, d.Reason = false, ""
	}
	if receipt.clipboardDisposition != "" && d == (textoutput.DeliveryDiagnostic{}) && receipt.status != dictation.ClipboardRestoreFailed {
		line += fmt.Sprintf(" sent=%d", boolNumber(receipt.status == dictation.SentUnverified || receipt.status == dictation.ConfirmedInserted))
	}
	if receipt.status == dictation.SentUnverified && d != (textoutput.DeliveryDiagnostic{}) {
		d.Sent, d.Readback = true, "unverified"
	}
	return line + directFinalTraceFields(d) + directTargetTimingFields(receipt.targetTiming)
}

func directTargetTimingFields(raw directTargetTiming) string {
	t := raw.sanitized()
	if !t.Measured {
		return ""
	}
	return fmt.Sprintf(" target_capture_us=%d capture_to_delivery_start_us=%d", t.CaptureUS, t.CaptureToDeliveryStartUS)
}

func directFinalTraceFields(raw textoutput.DeliveryDiagnostic) string {
	d := raw.Sanitized()
	if d == (textoutput.DeliveryDiagnostic{}) {
		return ""
	}
	code := func(value string) string {
		if value == "" {
			return "unknown"
		}
		return value
	}
	var fields string
	if d.HasRejection {
		fields = fmt.Sprintf(" rejection_stage=%s rejection_role=%s rejection_reason=%s", code(d.Stage), code(d.Role), code(d.Reason))
	} else {
		fields = fmt.Sprintf(" ax_stage=%s ax_role=%s ax_reason=%s", code(d.Stage), code(d.Role), code(d.Reason))
	}
	fields += fmt.Sprintf(" ax_operation=%s ax_code=%d focus_refetches=%d final_transport=%s", code(d.Operation), d.AXCode, d.FocusRefetches, code(d.FinalTransport)) +
		fmt.Sprintf(" step=%s first_ax_code=%d last_ax_code=%d remaining_ms=%d refetch_attempted=%d refetch_adopted=%d refetch_skip=%s sent=%d readback=%s", code(d.Step), d.FirstAXCode, d.LastAXCode, d.RemainingMS, d.FocusRefetches, boolNumber(d.RefetchAdopted), code(d.RefetchSkip), boolNumber(d.Sent), code(d.Readback))
	if d.FollowedClick {
		fields += " followed_click=1"
	}
	if d.HasRejection && !d.Sent && (d.ObservedClick || d.ObservedScroll) {
		fields += fmt.Sprintf(" left_down_seen=%d wheel_seen=%d", boolNumber(d.ObservedClick), boolNumber(d.ObservedScroll))
	}
	if d.FirstAXStep != "" {
		fields += " first_ax_step=" + d.FirstAXStep
	}
	if d.CaptureCheckStep != "" || d.CaptureCheckAXCalls != 0 || d.CaptureCheckReject != "" || d.CaptureCheckStartRemainingMS != 0 {
		reject := d.CaptureCheckReject
		if reject == "" && !d.HasRejection {
			reject = "none"
		}
		fields += fmt.Sprintf(" capture_check_step=%s capture_check_ax_calls=%d capture_check_slowest_ms=%d refetch_start_remaining_ms=%d capture_check_reject=%s", code(d.CaptureCheckStep), d.CaptureCheckAXCalls, d.CaptureCheckSlowestMS, d.CaptureCheckStartRemainingMS, code(reject))
	}
	if d.GapSkip != "" || d.PasteOnlyReason != "" || d.RetryReadResult != "" {
		fields += fmt.Sprintf(" gap_skip=%s paste_only_reason=%s range_source=%s same_leaf=%s same_root=%s retry_read_result=%s",
			code(d.GapSkip), code(d.PasteOnlyReason), code(d.RangeSource), code(d.SameLeaf), code(d.SameRoot), code(d.RetryReadResult))
		if d.PreviousEditor != "" {
			fields += " previous_editor=" + d.PreviousEditor
		}
	}
	if t := d.Timing; t.Measured {
		fields += fmt.Sprintf(" write_prepare_us=%d", t.PrepareUS)
		if d.Sent {
			fields += fmt.Sprintf(" write_call_us=%d write_finish_us=%d", t.CallUS, t.FinishUS)
		}
	}
	if d.ClipboardSnapshotMS > 0 {
		fields += fmt.Sprintf(" clipboard_snapshot_ms=%d", d.ClipboardSnapshotMS)
	}
	if d.AXDepth > 0 {
		fields += fmt.Sprintf(" ax_depth=%d", d.AXDepth)
	}
	return fields
}

// Confirmed writes have no error to carry the adapter receipt to settlement.
// Record the same generation and session while their target is still leased.
func traceDirectFinalSuccess(token bridge.SessionToken, diagnostic textoutput.DeliveryDiagnostic, timing directTargetTiming) {
	if diagnostic.FinalTransport == "" {
		return
	}
	if path := audioSessionMetricsPath(); path != "" {
		line := audioTraceLine(time.Now(), os.Getpid(), token.Device().Generation(), 0, token.ID(), "direct_final", "delivery", "inserted")
		appendPrivateTrace(path, line+directFinalTraceFields(diagnostic)+directTargetTimingFields(timing))
	}
}

func traceDictationOutputDelivery(token bridge.SessionToken, receipt dictationOutputTrace) {
	line := dictationOutputTraceRecord(time.Now(), os.Getpid(), token, receipt)
	if path := audioSessionTracePath(); path != "" {
		appendPrivateTrace(path, line)
	}
	if path := audioSessionMetricsPath(); path != "" {
		appendPrivateTrace(path, line)
	}
}

func dictationRelayDeliveryTraceRecord(at time.Time, pid int, token bridge.SessionToken, outcome relayDeliveryOutcome) string {
	return audioTraceLine(at, pid, token.Device().Generation(), 0, token.ID(), "dictation_relay_delivery", "", strings.ReplaceAll(string(outcome), "-", "_"))
}

type recognitionFinalReceipt struct {
	worker   localasr.WorkerMetadata
	metrics  volcasr.FinalMetrics
	accepted int64
}

// Called on the session worker before Runtime publishes a successful drain.
// The host only reads this snapshot after receiving that same completion.
func (p *historyPress) recordRecognitionTrace(recognizer localRecognizer, accepted int64) {
	if leased, ok := recognizer.(*leasedRecognizer); ok {
		if local, ok := leased.localRecognizer.(*localasr.Recognizer); ok {
			if m := local.WorkerMetadata(); m.Generation != 0 {
				p.recognitionTrace = &recognitionFinalReceipt{worker: m}
			}
		}
		return
	}
	seed, ok := recognizer.(*volcasr.Sink)
	if !ok {
		return
	}
	p.recognitionTrace = &recognitionFinalReceipt{metrics: seed.FinalMetrics(), accepted: accepted}
}

func (r *recognitionFinalReceipt) fields() string {
	if r == nil {
		return ""
	}
	if r.worker.Generation != 0 {
		s := r.worker.ShortTail
		w := r.worker.Windows
		return workerTraceFields(r.worker) + fmt.Sprintf(" localasr_audio_stats_samples=%d digital_zero_skips=%d nonzero_pcm=%d", r.worker.Audio.ReceivedSamples, r.worker.Audio.DigitalZeroSkips, boolNumber(r.worker.Audio.HasNonZeroPCM)) +
			fmt.Sprintf(" window_eligible=%d window_parents=%d window_reported=%d window_hits=%d window_reused=%d", w.Eligible, w.Parents, w.Reported, w.Hits, w.Reused) +
			fmt.Sprintf(" window_miss_empty=%d window_miss_owner=%d window_miss_short=%d window_miss_features=%d", w.MissEmpty, w.MissOwner, w.MissShort, w.MissFeatures) +
			fmt.Sprintf(" tail_parents=%d tail_reported=%d tail_checked=%d tail_kept=%d", s.Parents, s.Reported, s.Checked, s.Kept)
	}
	m := r.metrics
	return fmt.Sprintf(" seed_frames=%d seed_samples=%d seed_tail_samples=%d seed_reported_audio_ms=%d seed_gap_min_ms=%.3f seed_gap_max_ms=%.3f seed_tail_to_final_ms=%.3f"+
		" seed_subscribed=%d seed_partials=%d seed_partials_accepted=%d seed_final_kind=%s seed_final_bytes=%d pcm_peak=%d pcm_rms=%.1f",
		m.Frames, m.Samples, m.TailSamples, m.ReportedAudioMillis, audioMilliseconds(m.MinGap), audioMilliseconds(m.MaxGap), audioMilliseconds(m.FinalLatency),
		boolNumber(m.Subscribed), m.Partials, r.accepted, m.FinalKind(), m.FinalBytes, m.Peak, m.RMS)
}

func workerTraceFields(m localasr.WorkerMetadata) string {
	if m.Generation == 0 {
		return ""
	}
	reason := m.ExitReason
	switch reason {
	case localasr.WorkerExitReasonNone, localasr.WorkerExitReasonUnexpected, localasr.WorkerExitReasonInferenceFailed,
		localasr.WorkerExitReasonReclaimed,
		localasr.WorkerExitReasonRetired, localasr.WorkerExitReasonIdleTimeout, localasr.WorkerExitReasonContextCancelled,
		localasr.WorkerExitReasonDeadlineExceeded, localasr.WorkerExitReasonProtocolCancelled, localasr.WorkerExitReasonRuntimeClosed:
	default:
		reason = "unknown"
	}
	fields := fmt.Sprintf(" worker_generation=%d worker_request_issued=%d worker_exit_reason=%s", m.Generation, boolNumber(m.RequestIssued), reason)
	if m.RecoveryFrom != 0 {
		fields += fmt.Sprintf(" worker_recovery_from=%d", m.RecoveryFrom)
	}
	if t := m.Timing; t != (localasr.WorkerTiming{}) {
		fields += fmt.Sprintf(" worker_start_ms=%d worker_queue_ms=%d worker_ready_wait_ms=%d worker_decode_ms=%d worker_tail_ms=%d worker_requests=%d",
			t.Startup.Milliseconds(), t.Queue.Milliseconds(), t.ReadyWait.Milliseconds(), t.Decode.Milliseconds(), t.Tail.Milliseconds(), t.Requests)
	}
	if m.Backend == "mlx" && !m.MLXFallback && (!m.DFlashLoaded || m.DFlashRequested) {
		fields += fmt.Sprintf(" dflash_requested=%d dflash_loaded=%d", boolNumber(m.DFlashRequested), boolNumber(m.DFlashLoaded))
	}
	fields += workerBackendTraceFields(m)
	fields += workerDecoderTraceFields(m)
	return fields
}

// Backend details are fixed receipt codes. Unknown values and impossible
// fallback combinations are omitted rather than copied into the diagnostic.
func workerBackendTraceFields(m localasr.WorkerMetadata) string {
	switch m.Backend {
	case "mlx", "gguf", "whisper", "sherpa":
	default:
		return ""
	}
	if m.MLXFallback && m.Backend != "gguf" {
		return ""
	}
	return fmt.Sprintf(" worker_backend=%s worker_mlx_fallback=%d", m.Backend, boolNumber(m.MLXFallback))
}

// Decoder statistics are optional cumulative counts. Keep the entire group
// out of the trace when the worker identity or any count invariant is unknown.
func workerDecoderTraceFields(m localasr.WorkerMetadata) string {
	if m.Backend != "mlx" || m.MLXFallback {
		return ""
	}
	s := m.Decoder
	if s.Reports <= 0 || s.KVReused < 0 || s.Prefilled < 0 || s.Prefilled > s.KVReused ||
		s.GuessChecked < 0 || s.GuessAccepted < 0 || s.GuessAccepted > s.GuessChecked ||
		s.ShadowChecked < 0 || s.ShadowChecked > s.GuessChecked ||
		s.DFlashProposed < 0 || s.DFlashAccepted < 0 || s.DFlashAccepted > s.DFlashProposed || s.DFlashFailed < 0 {
		return ""
	}
	return fmt.Sprintf(" decoder_reports=%d kv_reused=%d prefilled=%d guess_checked=%d guess_accepted=%d shadow_checked=%d dflash_proposed=%d dflash_accepted=%d dflash_failed=%d",
		s.Reports, s.KVReused, s.Prefilled, s.GuessChecked, s.GuessAccepted, s.ShadowChecked,
		s.DFlashProposed, s.DFlashAccepted, s.DFlashFailed)
}

func traceAudioCompletionAt(at time.Time, generation, session uint64, event string, err error, receipt audiosession.PCMReceipt, recognition *recognitionFinalReceipt) {
	path := audioSessionTracePath()
	if path == "" {
		return
	}
	line := audioCompletionTraceRecord(at, os.Getpid(), generation, session, event, err, receipt)
	appendPrivateTrace(path, line)
	if metricsPath := audioSessionMetricsPath(); metricsPath != "" {
		details := recognition.fields()
		if m, ok := localasr.FailureInfo(err); ok {
			details = workerTraceFields(m)
		}
		appendPrivateTrace(metricsPath, line+audioSourceTraceFields(receipt)+seedTraceFields(err)+details)
	}
}

// Keep the session log schema stable. Only the companion metrics log gets
// adapter stages and timings, never the raw transport or provider response.
func seedTraceFields(err error) string {
	info, ok := volcasr.FailureInfo(err)
	if !ok {
		return ""
	}
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	return fmt.Sprintf(" seed_phase=%s seed_http_status=%d seed_dial_ms=%.3f seed_upgrade_ms=%.3f seed_init_write_ms=%.3f seed_ack_ms=%.3f seed_final_wait_ms=%.3f",
		info.Phase, info.HTTPStatus, ms(info.Dial), ms(info.Upgrade), ms(info.InitWrite), ms(info.Ack), ms(info.FinalWait))
}

func audioCompletionTraceRecord(at time.Time, pid int, generation, session uint64, event string, err error, receipt audiosession.PCMReceipt) string {
	line := audioTraceRecord(at, pid, generation, 0, session, event, err)
	if event == "drained" || event == "failed" {
		line += fmt.Sprintf(" pcm_rate_hz=%d pcm_source_samples=%d pcm_source_eof=%d pcm_sink_accepted_samples=%d pcm_cutoff=%d",
			receipt.SampleRate, receipt.SourceSamples, boolNumber(receipt.SourceEOF),
			receipt.SinkSamples, boolNumber(receipt.Cutoff))
	}
	if receipt.ReceiverStoppedEarly {
		line += " receiver_stopped_early=1"
	}
	if event == "failed" && retainSourceAfterReceiverLoss(err) {
		line += fmt.Sprintf(" source_stop_requested=%d", boolNumber(receipt.SourceStopRequested))
	}
	return line
}

func audioSourceTraceFields(receipt audiosession.PCMReceipt) string {
	var fields string
	if receipt.SampleRate > 0 {
		rate := float64(receipt.SampleRate)
		sourceSamples := receipt.SourceSamples
		if receipt.SourceMetrics.Known {
			sourceSamples = receipt.SourceMetrics.DecodedSamples
			fields += fmt.Sprintf(" pcm_source_decoded_samples=%d", sourceSamples)
		}
		sourceMS := float64(sourceSamples) * 1000 / rate
		fields += fmt.Sprintf(" source_duration_ms=%.3f source_longest_quiet_ms=%.3f",
			sourceMS, float64(receipt.LongestQuietSamples)*1000/rate)
		if receipt.HeldFor > 0 {
			heldMS := audioMilliseconds(receipt.HeldFor)
			fields += fmt.Sprintf(" press_held_ms=%.3f source_coverage_pct=%.3f source_gap_ms=%.3f",
				heldMS, sourceMS*100/heldMS, max(0, heldMS-sourceMS))
		}
	}
	source := receipt.SourceMetrics
	if source.Known && source.ConnectionID != 0 && !source.StreamStartedAt.IsZero() {
		fields += fmt.Sprintf(" ble_connection=%d ble_stream_id=%d ble_packets=%d",
			source.ConnectionID, source.StreamID, source.Packets)
		fields += fmt.Sprintf(" ble_sync_count=%d", source.SyncCount)
		if source.SyncCount > 0 {
			fields += fmt.Sprintf(" ble_first_sync_seq=%d ble_last_sync_seq=%d", source.FirstSyncSequence, source.LastSyncSequence)
		}
	}
	if !source.FirstPacketAt.IsZero() && !source.StreamStartedAt.IsZero() {
		fields += fmt.Sprintf(" ble_first_packet_ms=%.3f ble_max_callback_interval_ms=%.3f",
			audioMilliseconds(source.FirstPacketAt.Sub(source.StreamStartedAt)), audioMilliseconds(source.MaxPacketInterval))
		if !source.LastPacketAt.Before(source.FirstPacketAt) {
			span := source.LastPacketAt.Sub(source.FirstPacketAt)
			fields += fmt.Sprintf(" ble_packet_span_ms=%.3f", audioMilliseconds(span))
			if !source.StreamStoppedAt.Before(source.LastPacketAt) {
				fields += fmt.Sprintf(" ble_last_to_stop_ms=%.3f", audioMilliseconds(source.StreamStoppedAt.Sub(source.LastPacketAt)))
			}
			if source.Known && receipt.SampleRate > 0 && receipt.SourceEOF && !receipt.Cutoff {
				decodedMS := float64(source.DecodedSamples) * 1000 / float64(receipt.SampleRate)
				fields += fmt.Sprintf(" ble_span_shortfall_ms=%.3f ble_sparse=%d",
					max(0, audioMilliseconds(span)-decodedMS), boolNumber(sparseAudioSource(receipt)))
			}
		}
		if !receipt.AdmittedAt.IsZero() {
			fields += fmt.Sprintf(" ble_first_packet_from_admission_ms=%.3f", audioMilliseconds(source.FirstPacketAt.Sub(receipt.AdmittedAt)))
		}
	}
	t := receipt.ReceiverTimeline
	for _, point := range []struct {
		name string
		at   time.Time
	}{
		{"first_ready", t.FirstReady},
		{"first_false", t.FirstFalse},
		{"transient_recovered", t.TransientRecovered},
		{"sustained_stop", t.SustainedStop},
	} {
		if !point.at.IsZero() && !receipt.AdmittedAt.IsZero() {
			fields += fmt.Sprintf(" %s_ms=%.3f", point.name, audioMilliseconds(point.at.Sub(receipt.AdmittedAt)))
		}
	}
	return fields
}

func audioMilliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func boolNumber(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (h *audioSessionHost) tracePrepared(token bridge.SessionToken, plan sessionPlan, err error) {
	if h.tracePath == "" {
		return
	}
	line := audioTraceRecord(time.Now(), os.Getpid(), token.Device().Generation(), 0, token.ID(), "prepared", err)
	if plan.system != nil && token.Device().ID() == keyboard.ProfileID {
		line += plan.micTraceFields()
	}
	appendPrivateTrace(h.tracePath, line)
}

// Write the accepted binding with the existing press receipt. It is the plan
// adopted by this particular gesture, even if the user later changes tools.
func traceVoiceEdge(press bridge.PressToken, state bridge.Snapshot, event string, err error) {
	traceVoiceEdgeTo(audioSessionTracePath(), press, state, event, err)
}

func traceVoiceEdgeTo(path string, press bridge.PressToken, state bridge.Snapshot, event string, err error) {
	if path == "" {
		return
	}
	record := audioTraceRecord(time.Now(), os.Getpid(), press.Device().Generation(), press.PressID(), state.Session.Token.ID(), event, err)
	keyboardEdge := press.Device().ID() == keyboard.ProfileID && (event == "press" || event == "release")
	if (keyboardEdge || event == "press" || event == "press_promoted") && state.HasSession && state.Session.Press == press {
		if keyboardEdge {
			record += " input_device=keyboard"
		}
		switch state.Session.Binding.Policy() {
		case bridge.PolicyExactEdge:
			record += " end_policy=release_edge"
		case bridge.PolicyAfterDrain:
			record += " end_policy=release_after_drain"
		case bridge.PolicyToggle:
			record += " end_policy=toggle"
		case bridge.PolicyAudio:
			record += " end_policy=audio_only"
		}
	}
	appendPrivateTrace(path, record)
}

func audioTraceRecord(at time.Time, pid int, generation, press, session uint64, event string, err error) string {
	stage := audiosession.FailureStage(err)
	if stage == "" {
		var recognition *recordedRecognitionFailure
		if errors.As(err, &recognition) {
			stage = recognition.stage
		}
	}
	return audioTraceLine(at, pid, generation, press, session, event, stage, audioTraceResult(err))
}

func audioTraceLine(at time.Time, pid int, generation, press, session uint64, event, stage, result string) string {
	return fmt.Sprintf("time=%s pid=%d generation=%d press=%d session=%d event=%s stage=%s result=%s",
		at.UTC().Format(time.RFC3339Nano), pid, generation, press, session, event, stage, result)
}

func audioTraceResult(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, errOfflinePressure):
		return "pressure_critical"
	case errors.Is(err, errOfflineRetire):
		return "retire"
	case errors.Is(err, errOfflineParent):
		return "parent_canceled"
	case errors.Is(err, localasr.ErrWorkerExited):
		return "worker_exited"
	case errors.Is(err, localasr.ErrWorkerGenerationInvalid):
		return "worker_generation_invalid"
	case errors.Is(err, localasr.ErrWorkerProtocolCancelled):
		return "worker_protocol_cancelled"
	case errors.Is(err, errActionInputSourceRead):
		return "input_source_read_failed"
	case errors.Is(err, errActionInputSource):
		return "input_source_mismatch"
	case errors.Is(err, errCompatRouteTargetBusy):
		return "target_busy"
	case errors.Is(err, errCompatReceiverStopped):
		return "target_stopped"
	case errors.Is(err, errCompatRouteTargetMissing):
		return "target_missing"
	case errors.Is(err, audioroute.ErrInputRouteMismatch):
		return "wrong_input"
	case errors.Is(err, atvv.ErrTransportStopTimeout):
		return "source_stop_timeout"
	case errors.Is(err, atvv.ErrRemoteNotConnected):
		return "remote_disconnected"
	case errors.Is(err, atvv.ErrUnexpectedStream):
		return "source_second_start"
	case errors.Is(err, atvv.ErrAudioBeforeStart):
		return "source_audio_before_start"
	case errors.Is(err, atvv.ErrAudioAfterStop):
		return "source_audio_after_stop"
	case errors.Is(err, atvv.ErrUnexpectedStop):
		return "source_stop_without_active_stream"
	case errors.Is(err, atvv.ErrTransportFault):
		return "source_transport"
	case errors.Is(err, atvv.ErrSourceQueueFull):
		return "source_overflow"
	case errors.Is(err, applespeech.ErrAssetsUnavailable):
		return "apple_assets_unavailable"
	case errors.Is(err, applespeech.ErrInvalidLocale):
		return "apple_invalid_locale"
	case errors.Is(err, applespeech.ErrNativeFailure):
		return "apple_native_failure"
	case errors.Is(err, applespeech.ErrUnsupported):
		return "apple_unsupported"
	case errors.Is(err, errInterruptedTranscriptionSilent):
		return "recognition_silent"
	case errors.Is(err, errInterruptedTranscriptionNoText):
		return "recognition_no_text"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, volcasr.ErrServer):
		return "seed_server"
	case errors.Is(err, volcasr.ErrConnect):
		return "seed_connect"
	case errors.Is(err, volcasr.ErrTransport):
		return "seed_transport"
	case errors.Is(err, volcasr.ErrProtocol):
		return "seed_protocol"
	default:
		return "error"
	}
}
