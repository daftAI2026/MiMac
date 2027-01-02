#!/usr/bin/env python3
# [INPUT] Fixed-schema audio-session log events with optional previous-editor evidence and native write and short-tail diagnostics.
# [OUTPUT] Per-device summaries of capture, microphone selection and delivery.
# [POS] Bounded delivery, selection and worker receipt inspection.
# [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
"""Summarize fixed per-press audio-session records offline; never opens MiMac."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
import re
import sys

from inspect_atvv_arrivals import attach_arrivals
from inspect_voice_report import inspect as inspect_voice_report


# Matches textoutput.directFinalBudgetMS and all three clamped receipt timings.
DIRECT_FINAL_BUDGET_MS = 600
TRACE_FIELDS = {"time", "pid", "generation", "press", "session", "event", "stage", "result"}
PCM_TRACE_FIELDS = {
    "pcm_rate_hz", "pcm_source_samples", "pcm_source_eof",
    "pcm_sink_accepted_samples", "pcm_cutoff",
}
STOP_TRACE_FIELDS = {"receiver_stopped_early", "source_stop_requested"}
OUTPUT_TRACE_FIELDS = {"delivery_status", "delivery_attempted", "clipboard_handled", "delivery_error"}
REJECTION_CODES = {
    "rejection_stage": {"capture", "revalidate", "post", "unknown"},
    "rejection_role": {"editor", "container", "other", "unknown"},
    "rejection_reason": {
        "secure_input", "not_editable", "disabled", "unfocused", "missing_selection", "range_changed", "marker_changed",
        "invalid_attribute", "unsupported_role", "target_changed", "permission",
        "no_focus", "lookup_failed", "editable_false", "readonly_true", "setter_unavailable",
        "expired", "unsupported_text", "clipboard_changed", "secure_event", "secure_field",
        "protected_content", "protection_missing", "protection_invalid", "path_cycle", "path_invalid",
        "path_limit", "unknown",
    },
}
# Keep the three receipt versions emitted by directFinalTraceFields readable.
# The adapter sanitizes its codes in internal/adapters/textoutput/receipt.go.
AX_CODES = {key.replace("rejection_", "ax_"): values for key, values in REJECTION_CODES.items()}
TRANSPORTS = {"ax_selected_text", "ax_text_operation", "unicode_event", "pid_paste", "unknown"}
TRANSPORT_FIELDS = {"ax_operation", "ax_code", "focus_refetches", "final_transport"}
DELIVERY_STEPS = {"anchor", "focus", "capability", "selection", "capture_check", "before_borrow",
                  "borrow", "before_post", "prepare", "write", "readback", "unknown"}
DETAIL_FIELDS = {"step", "first_ax_code", "last_ax_code", "remaining_ms", "refetch_attempted",
                 "refetch_adopted", "refetch_skip", "sent", "readback"}
CHECK_STEPS = {"identity", "permission", "secure_input", "foreground", "focus", "window", "role",
               "protection", "editable_root", "selection", "marker", "empty_field", "text", "anchor",
               "input", "unknown"}
CHECK_REJECTIONS = {"identity_unknown", "cross_window", "old_control_live", "second_field", "protected",
                    "input_changed", "permission", "role_denied", "selection_changed", "marker_changed",
                    "timeout", "lookup_failed", "none", "unknown"}
CHECK_FIELDS = {"capture_check_step", "capture_check_ax_calls", "capture_check_slowest_ms",
                "refetch_start_remaining_ms", "capture_check_reject"}
TARGET_TIMING_FIELDS = {"target_capture_us", "capture_to_delivery_start_us"}
WRITE_TIMING_FIELDS = {"write_prepare_us", "write_call_us", "write_finish_us"}
OPTIONAL_TIMING_FIELDS = {"ax_depth", "clipboard_snapshot_ms"} | WRITE_TIMING_FIELDS
GAP_CODES = {
    "gap_skip": {"none", "wrong_step", "retry_used", "input_changed", "no_counter", "expired", "not_direct",
                 "strict_route", "empty_field", "no_frozen_range", "identity", "range_source", "protection",
                 "control_changed", "root_required", "marker_missing", "other"},
    "paste_only_reason": {"none", "range_adopted", "control_changed", "root_required", "legacy_gap", "other"},
    "range_source": {"leaf", "root", "none"},
    "same_leaf": {"yes", "no", "not_applicable"},
    "same_root": {"yes", "no", "not_applicable"},
    "retry_read_result": {"not_attempted", "recovered", "still_missing", "changed", "failed", "skipped"},
}
OUTPUT_FACTS = {"recovery_copy": {"copied", "changed", "blocked", "failed"},
                "menu_available": {"0", "1"},
                "clipboard_disposition": {"none", "retained", "restored", "changed", "blocked", "failed"}}
DIAGNOSTIC_FIELDS = REJECTION_CODES.keys() | AX_CODES.keys() | TRANSPORT_FIELDS | DETAIL_FIELDS | CHECK_FIELDS | OPTIONAL_TIMING_FIELDS | GAP_CODES.keys() | {"previous_editor", "first_ax_step"}
MIC_CODES = {"mic_policy": {"auto", "fixed"},
             "mic_transport": {"builtin", "usb", "wired", "bluetooth", "unknown"}}
OPTIONAL_TRACE_FIELDS = (MIC_CODES.keys() | {"input_device", "end_policy"} | OUTPUT_FACTS.keys()
                         | PCM_TRACE_FIELDS | STOP_TRACE_FIELDS | OUTPUT_TRACE_FIELDS | DIAGNOSTIC_FIELDS | TARGET_TIMING_FIELDS)
END_POLICIES = {"release_edge", "release_after_drain", "toggle", "audio_only"}
OUTPUT_TRACE_RESULTS = {
    "no_final", "not_claimed", "superseded", "available_to_copy", "inserted", "sent_unverified",
    "clipboard_restore_failed", "failed", "unknown",
}
OUTPUT_DELIVERY_STATUSES = {
    "none", "confirmed_inserted", "sent_unverified", "blocked_before_send",
    "clipboard_restore_failed", "available_to_copy", "unknown",
}
OUTPUT_DELIVERY_ERRORS = {
    "none", "no_frontmost_app", "no_focused_element", "secure_input", "permission_denied",
    "target_changed", "not_editable", "unsupported_text", "event_payload", "no_insertion_target",
    "clipboard_restore_failed", "sent_unverified", "insertion_unconfirmed", "unsupported_platform",
    "unsupported_target", "invalid_target", "invalid_utf8", "nul_text", "text_too_large",
    "target_closed", "already_submitted", "unknown",
    "post_event_permission_denied", "focused_element_changed", "focused_window_changed",
    "selection_changed", "event_creation_failed", "clipboard_changed",
    "clipboard_snapshot_unavailable", "clipboard_unavailable", "native_ax_failed",
    "native_unavailable", "cancelled", "deadline_exceeded", "protection_unknown", "delivery_failed",
}
OUTPUT_DELIVERY_STAGES = {"settlement", "delivery"}
PRESS_EDGE_EVENTS = {"press", "press_during_session", "press_without_session", "press_deferred"}
ACCEPTANCE_EVENTS = {"press", "press_promoted"}
DEFERRED_RESOLUTION_EVENTS = {"press_deferred_released", "press_deferred_cancelled"}
PRE_SESSION_FAILURE_EVENTS = {
    "local_binding_rejected", "local_audio_unavailable", "audio_unavailable",
    "action_unavailable", "action_preflight_rejected", "audio_binding_unready",
    "route_preflight_rejected",
}
TERMINAL_EVENTS = {"drained", "failed", "cleanup_failed"}
CODE = re.compile(r"^[a-z][a-z0-9_]*$")


SOURCE_COUNTS = {"pcm_source_decoded_samples", "ble_connection", "ble_stream_id", "ble_packets",
                 "ble_sync_count", "ble_first_sync_seq", "ble_last_sync_seq"}
SOURCE_TIMES = {"source_duration_ms", "source_longest_quiet_ms", "press_held_ms", "source_coverage_pct",
                "source_gap_ms", "ble_first_packet_ms", "ble_max_callback_interval_ms", "ble_packet_span_ms",
                "ble_last_to_stop_ms", "ble_span_shortfall_ms", "ble_first_packet_from_admission_ms",
                "first_ready_ms", "first_false_ms", "transient_recovered_ms", "sustained_stop_ms"}
SOURCE_FIELDS = SOURCE_COUNTS | SOURCE_TIMES | {"ble_sparse"}
RELAY_BLOCKS = {"none", "read_failed", "protected_input", "permission", "target_changed", "explicit_deny",
                "no_focus", "delivery_failed", "session_ineligible", "unverified_origin", "no_attributable_text",
                "invalid_text", "source_commit_retained", "container_only", "renderer_prepare_failed"}
RELAY_CODES = {
    "delivery": {"blocked_before_send", "sent_unverified", "confirmed_inserted", "clipboard_restore_failed"},
    "first_block": RELAY_BLOCKS, "last_block": RELAY_BLOCKS, "ax_block": RELAY_BLOCKS,
    "draft_phase": {"none", "baseline", "marked", "committed", "anchored_change"},
    "suffix": {"inserted", "ready", "already_complete", "no_alignment", "ambiguous_anchor",
               "unverified_editor", "session_ineligible", "delivery_unconfirmed", "capture_slot_only",
               "fallback_unavailable", "cross_editor_moved", "cross_editor_source_retained"},
}
RELAY_REQUIRED = {"delivery", "first_block", "ax_code", "editor_process", "editor_window", "editor_field",
                  "draft_phase", "draft_utf16"}
RELAY_FIELDS = RELAY_REQUIRED | RELAY_CODES.keys() | {"ax_invalidated", "ax_reanchored"}
OPTIONAL_TRACE_FIELDS |= SOURCE_FIELDS | RELAY_FIELDS


def metric_integer(value, line_number, low=0, high=2**64 - 1):
    if not re.fullmatch(r"-?[0-9]{1,20}", value) or not low <= int(value) <= high:
        raise ValueError(f"line {line_number}: invalid metric count")
    return int(value)


SEED_FINAL = {"seed_frames", "seed_samples", "seed_tail_samples", "seed_reported_audio_ms",
              "seed_gap_min_ms", "seed_gap_max_ms", "seed_tail_to_final_ms", "seed_subscribed",
              "seed_partials", "seed_partials_accepted", "seed_final_kind", "seed_final_bytes",
              "pcm_peak", "pcm_rms"}
SEED_FAILURE = {"seed_phase", "seed_http_status", "seed_dial_ms", "seed_upgrade_ms",
                "seed_init_write_ms", "seed_ack_ms", "seed_final_wait_ms"}
SEED_FIELDS = SEED_FINAL | SEED_FAILURE
WORKER_FIELDS = {"worker_generation", "worker_request_issued", "worker_exit_reason"}
WORKER_BACKEND_FIELDS = {"worker_backend", "worker_mlx_fallback"}
DFLASH_FLAGS = {"dflash_requested", "dflash_loaded"}
WORKER_BACKENDS = {"mlx", "gguf", "whisper", "sherpa"}
WORKER_TIMING_FIELDS = {"worker_start_ms", "worker_queue_ms", "worker_ready_wait_ms",
                        "worker_decode_ms", "worker_tail_ms", "worker_requests"}
DECODER_FIELDS = {"decoder_reports", "kv_reused", "prefilled", "guess_checked", "guess_accepted",
                  "shadow_checked", "dflash_proposed", "dflash_accepted", "dflash_failed"}
WINDOW_FIELDS = {"window_eligible", "window_parents", "window_reported", "window_hits", "window_reused"}
WINDOW_MISS_FIELDS = {"window_miss_empty", "window_miss_owner", "window_miss_short", "window_miss_features"}
TAIL_FIELDS = {"tail_parents", "tail_reported", "tail_checked", "tail_kept"}
LOCAL_AUDIO_FIELDS = {"localasr_audio_stats_samples", "digital_zero_skips", "nonzero_pcm"}
WORKER_EXITS = {"none", "unexpected_exit", "inference_failed", "reclaimed", "idle_timeout", "context_cancelled",
                "deadline_exceeded", "protocol_cancelled", "retired", "runtime_closed", "unknown"}
OPTIONAL_TRACE_FIELDS |= (SEED_FIELDS | WORKER_FIELDS | WORKER_TIMING_FIELDS | LOCAL_AUDIO_FIELDS
                          | WORKER_BACKEND_FIELDS | DFLASH_FLAGS | DECODER_FIELDS
                          | TAIL_FIELDS | WINDOW_FIELDS | WINDOW_MISS_FIELDS)


def parse_seed(fields, record, line_number):
    present = fields.keys() & SEED_FIELDS
    if not present:
        return
    receipt = record["pcm_receipt"]
    final = present == SEED_FINAL and record["event"] == "drained" and record["result"] == "ok"
    failure = present == SEED_FAILURE and record["event"] == "failed"
    if receipt is None or record["press"] or not (final or failure):
        raise ValueError(f"line {line_number}: invalid Seed receipt")
    for key in present:
        value = fields[key]
        if key == "seed_final_kind":
            if value not in {"text", "blank", "missing_text", "no_payload"}:
                raise ValueError(f"line {line_number}: invalid Seed final kind")
            receipt[key] = value
        elif key == "seed_phase":
            if value not in {"dial", "upgrade", "init_write", "init_ack", "stream", "drain", "final"}:
                raise ValueError(f"line {line_number}: invalid Seed phase")
            receipt[key] = value
        elif key == "seed_subscribed":
            if value not in {"0", "1"}:
                raise ValueError(f"line {line_number}: invalid Seed flag")
            receipt[key] = value == "1"
        elif key == "seed_reported_audio_ms":
            receipt[key] = metric_integer(value, line_number, -1, 2**63 - 1)
        elif key.endswith("_ms") or key == "pcm_rms":
            if not re.fullmatch(r"[0-9]{1,20}([.][0-9]{1,3})?", value):
                raise ValueError(f"line {line_number}: invalid Seed measurement")
            receipt[key] = float(value)
        else:
            limit = {"pcm_peak": 32768, "seed_http_status": 999}.get(key, 2**63 - 1)
            receipt[key] = metric_integer(value, line_number, high=limit)
    if final and (not receipt["seed_frames"] or receipt["seed_gap_min_ms"] > receipt["seed_gap_max_ms"]
                  or receipt["seed_tail_samples"] > receipt["seed_samples"]
                  or receipt["seed_partials_accepted"] > receipt["seed_partials"]
                  or receipt["pcm_rms"] > receipt["pcm_peak"]
                  or (receipt["seed_final_kind"] == "text" and not receipt["seed_final_bytes"])
                  or (receipt["seed_final_kind"] in {"no_payload", "missing_text"} and receipt["seed_final_bytes"])):
        raise ValueError(f"line {line_number}: inconsistent Seed metrics")


PROMPT_TIMES = {"discover_us", "detect_us", "guard_us", "set_begin_us", "set_done_us", "readback_us",
                "cleanup_us", "notice_us", "classify_begin_us", "classify_done_us", "focus_begin_us",
                "focus_done_us", "notice_to_set_us"}
PROMPT_TIMING = PROMPT_TIMES | {"verified_after_show", "action"}
PROMPT_FLAGS = {"prompt_hide_enabled"} | {
    "prompt_reject_" + reason for reason in ("geometry", "layer", "children", "identity", "capability",
                                             "visibility", "ambiguous", "other")}
PROMPT_DETAIL = PROMPT_FLAGS | {"prompt_skip_reason", "prompt_candidate_count"}
PROMPT_SKIPS = {"none", "disabled", "not_ready", "retiring", "style_ineligible", "target_unavailable",
                "identity_mismatch", "overlay_unavailable", "baseline_unavailable", "observer_unavailable"}
OPTIONAL_TRACE_FIELDS |= PROMPT_TIMING | PROMPT_DETAIL


def parse_prompt(fields, record, line_number):
    present = fields.keys() & (PROMPT_TIMING | PROMPT_DETAIL)
    if not present:
        return
    if (not record["event"].startswith("prompt_") or not record["session"] or record["press"]
            or present not in (PROMPT_TIMING, PROMPT_DETAIL, PROMPT_TIMING | PROMPT_DETAIL)
            or fields.keys() - TRACE_FIELDS - present):
        raise ValueError(f"line {line_number}: invalid prompt receipt")
    receipt = {}
    if present & PROMPT_DETAIL:
        if fields["prompt_skip_reason"] not in PROMPT_SKIPS:
            raise ValueError(f"line {line_number}: invalid prompt skip")
        receipt["prompt_skip_reason"] = fields["prompt_skip_reason"]
        receipt["prompt_candidate_count"] = metric_integer(fields["prompt_candidate_count"], line_number)
    if present & PROMPT_TIMING:
        if fields["action"] not in {"none", "position", "hidden"}:
            raise ValueError(f"line {line_number}: invalid prompt action")
        receipt["action"] = fields["action"]
        for key in PROMPT_TIMES:
            receipt[key] = metric_integer(fields[key], line_number, -(2**63), 2**63 - 1)
    for key in present & (PROMPT_FLAGS | {"verified_after_show"}):
        if fields[key] not in {"true", "false"}:
            raise ValueError(f"line {line_number}: invalid prompt flag")
        receipt[key] = fields[key] == "true"
    record["prompt_receipt"] = receipt


def parse_metrics(fields, record, line_number):
    parse_seed(fields, record, line_number)
    parse_prompt(fields, record, line_number)
    worker = fields.keys() & WORKER_FIELDS
    if worker:
        receipt = record["pcm_receipt"]
        if (worker != WORKER_FIELDS or receipt is None or record["press"] or fields.keys() & SEED_FIELDS
                or fields["worker_exit_reason"] not in WORKER_EXITS or fields["worker_request_issued"] not in {"0", "1"}):
            raise ValueError(f"line {line_number}: invalid worker receipt")
        receipt["worker_generation"] = metric_integer(fields["worker_generation"], line_number, low=1)
        receipt["worker_request_issued"] = fields["worker_request_issued"] == "1"
        receipt["worker_exit_reason"] = fields["worker_exit_reason"]
    worker_timing = fields.keys() & WORKER_TIMING_FIELDS
    if worker_timing:
        if worker != WORKER_FIELDS or worker_timing != WORKER_TIMING_FIELDS:
            raise ValueError(f"line {line_number}: incomplete worker timing receipt")
        for key in WORKER_TIMING_FIELDS:
            value = fields[key]
            if not re.fullmatch(r"[0-9]{1,20}", value):
                raise ValueError(f"line {line_number}: invalid worker timing metric")
            receipt[key] = metric_integer(value, line_number)
    backend = fields.keys() & WORKER_BACKEND_FIELDS
    if backend:
        if (backend != WORKER_BACKEND_FIELDS or worker != WORKER_FIELDS
                or fields["worker_backend"] not in WORKER_BACKENDS
                or fields["worker_mlx_fallback"] not in {"0", "1"}
                or (fields["worker_mlx_fallback"] == "1" and fields["worker_backend"] != "gguf")):
            raise ValueError(f"line {line_number}: invalid worker backend receipt")
        receipt["worker_backend"] = fields["worker_backend"]
        receipt["worker_mlx_fallback"] = fields["worker_mlx_fallback"] == "1"
    # Older workers report decoder counts without the draft model state.
    flags = fields.keys() & DFLASH_FLAGS
    if flags:
        if (flags != DFLASH_FLAGS or fields.get("worker_backend") != "mlx"
                or any(fields[key] not in {"0", "1"} for key in DFLASH_FLAGS)
                or (fields["dflash_loaded"] == "1" and fields["dflash_requested"] != "1")):
            raise ValueError(f"line {line_number}: invalid MLX draft state")
        for key in DFLASH_FLAGS:
            receipt[key] = fields[key] == "1"
    decoder = fields.keys() & DECODER_FIELDS
    if decoder:
        if (decoder != DECODER_FIELDS or worker != WORKER_FIELDS or receipt is None
                or receipt.get("worker_backend") != "mlx"):
            raise ValueError(f"line {line_number}: incomplete or non-MLX decoder receipt")
        if any(not re.fullmatch(r"[0-9]{1,19}", fields[key]) for key in DECODER_FIELDS):
            raise ValueError(f"line {line_number}: invalid decoder count")
        counts = {key: metric_integer(fields[key], line_number, high=2**63 - 1) for key in DECODER_FIELDS}
        if (counts["decoder_reports"] == 0
                or counts["prefilled"] > counts["kv_reused"]
                or counts["guess_accepted"] > counts["guess_checked"]
                or counts["shadow_checked"] > counts["guess_checked"]
                or counts["dflash_accepted"] > counts["dflash_proposed"]):
            raise ValueError(f"line {line_number}: inconsistent decoder receipt")
        receipt.update(counts)
    audio = fields.keys() & LOCAL_AUDIO_FIELDS
    if audio:
        if not worker or audio != LOCAL_AUDIO_FIELDS or fields["nonzero_pcm"] not in {"0", "1"}:
            raise ValueError(f"line {line_number}: incomplete local audio receipt")
        count = metric_integer(fields["localasr_audio_stats_samples"], line_number, high=2**63 - 1)
        skips = metric_integer(fields["digital_zero_skips"], line_number, high=1)
        nonzero = fields["nonzero_pcm"] == "1"
        if ((nonzero and not count) or (receipt["worker_request_issued"] and not nonzero)
                or (skips and (nonzero or not count))):
            raise ValueError(f"line {line_number}: conflicting local audio receipt")
        receipt.update(localasr_audio_stats_samples=count, digital_zero_skips=skips, nonzero_pcm=nonzero)
    windows = fields.keys() & WINDOW_FIELDS
    window_misses = fields.keys() & WINDOW_MISS_FIELDS
    if window_misses and window_misses != WINDOW_MISS_FIELDS:
        raise ValueError(f"line {line_number}: incomplete acoustic window miss receipt")
    if windows:
        if not audio or windows != WINDOW_FIELDS:
            raise ValueError(f"line {line_number}: incomplete acoustic window receipt")
        counts = {key: metric_integer(fields[key], line_number) for key in WINDOW_FIELDS}
        if (not counts["window_hits"] <= counts["window_reported"] <= counts["window_parents"] <= counts["window_eligible"]
                or counts["window_reused"] < counts["window_hits"]
                or (counts["window_reused"] and not counts["window_hits"])
                or (counts["window_eligible"] and not receipt["worker_request_issued"])):
            raise ValueError(f"line {line_number}: conflicting acoustic window receipt")
        if window_misses:
            miss_counts = {}
            for key in WINDOW_MISS_FIELDS:
                value = fields[key]
                if not re.fullmatch(r"[0-9]{1,20}", value):
                    raise ValueError(f"line {line_number}: invalid acoustic window miss count")
                miss_counts[key] = metric_integer(value, line_number)
            if sum(miss_counts.values()) > counts["window_reported"] - counts["window_hits"]:
                raise ValueError(f"line {line_number}: conflicting acoustic window miss receipt")
            counts.update(miss_counts)
        receipt.update(counts)
    elif window_misses:
        raise ValueError(f"line {line_number}: incomplete acoustic window receipt")
    tail = fields.keys() & TAIL_FIELDS
    if tail:
        if not audio or tail != TAIL_FIELDS:
            raise ValueError(f"line {line_number}: incomplete short-tail receipt")
        counts = {key: metric_integer(fields[key], line_number) for key in TAIL_FIELDS}
        if (counts["tail_reported"] > counts["tail_parents"]
                or counts["tail_kept"] > counts["tail_checked"]
                or (counts["tail_checked"] and not counts["tail_reported"])
                or (counts["tail_parents"] and not receipt["worker_request_issued"])):
            raise ValueError(f"line {line_number}: conflicting short-tail receipt")
        receipt.update(counts)
    source = fields.keys() & SOURCE_FIELDS
    if source:
        receipt = record["pcm_receipt"]
        if receipt is None:
            raise ValueError(f"line {line_number}: misplaced source metrics")
        for key in source & SOURCE_TIMES:
            # The BLE stream may deliver its first packet before host admission.
            value = fields[key]
            if key == "ble_first_packet_from_admission_ms":
                value = value.removeprefix("-")
            if not re.fullmatch(r"[0-9]{1,20}([.][0-9]{1,3})?", value):
                raise ValueError(f"line {line_number}: invalid source measurement")
            receipt[key] = float(fields[key])
        for key in source & SOURCE_COUNTS:
            limit = 65535 if key.endswith("_seq") else 2**64 - 1
            receipt[key] = metric_integer(fields[key], line_number, high=limit)
        if "ble_sparse" in source:
            receipt["ble_sparse"] = bool(metric_integer(fields["ble_sparse"], line_number, high=1))
    relay = fields.keys() & RELAY_FIELDS
    if relay - {"ax_code"}:
        if (record["event"] != "dictation_relay_delivery" or not RELAY_REQUIRED <= relay
                or ("ax_reanchored" in relay) != ("ax_invalidated" in relay)):
            raise ValueError(f"line {line_number}: invalid relay metrics")
        receipt = {}
        for key in relay & RELAY_CODES.keys():
            if fields[key] not in RELAY_CODES[key]:
                raise ValueError(f"line {line_number}: invalid relay code")
            receipt[key] = fields[key]
        for key in relay - RELAY_CODES.keys():
            if key == "ax_code":
                receipt[key] = metric_integer(fields[key], line_number, -2**31, 2**31 - 1)
            elif key == "ax_reanchored":
                receipt[key] = bool(metric_integer(fields[key], line_number, high=1))
            else:
                receipt[key] = metric_integer(fields[key], line_number)
        record["relay_receipt"] = receipt


def parse_time(value: str) -> datetime:
    parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if parsed.tzinfo is None or parsed.utcoffset() is None:
        raise ValueError("timestamps must include a UTC offset")
    return parsed.astimezone(timezone.utc)


def format_time(value: datetime) -> str:
    return value.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")


def trace_identity(line: str, line_number: int) -> tuple[int, datetime]:
    identity = {}
    for token in line.split():
        key, separator, value = token.partition("=")
        if not separator:
            raise ValueError(f"line {line_number}: expected fixed key=value fields")
        if key in {"time", "pid"}:
            if key in identity:
                raise ValueError(f"line {line_number}: duplicate identity field")
            identity[key] = value
    if identity.keys() != {"time", "pid"}:
        raise ValueError(f"line {line_number}: missing trace identity")
    try:
        at = parse_time(identity["time"])
        pid = int(identity["pid"])
    except (TypeError, ValueError) as error:
        raise ValueError(f"line {line_number}: invalid trace identity") from error
    if pid <= 0:
        raise ValueError(f"line {line_number}: invalid trace identity")
    return pid, at


def delivery_diagnostics(fields: dict, line_number: int) -> dict:
    present = fields.keys() & DIAGNOSTIC_FIELDS
    if not present or (fields.get("event") == "dictation_relay_delivery" and present == {"ax_code"} and "delivery" in fields):
        return {}
    if present == {"sent"} and "menu_available" in fields and fields["sent"] in {"0", "1"}:
        return {"sent": fields["sent"] == "1"}
    codes = REJECTION_CODES if present & REJECTION_CODES.keys() else AX_CODES
    shape = codes.keys() | TRANSPORT_FIELDS
    success = fields.get("event") == "direct_final" and fields.get("result") == "inserted"
    allowed_shapes = (REJECTION_CODES.keys(), shape, shape | DETAIL_FIELDS, shape | DETAIL_FIELDS | CHECK_FIELDS)
    if present & GAP_CODES.keys():
        if (not GAP_CODES.keys() <= present or not DETAIL_FIELDS <= present
                or any(fields[k] != "unknown" and fields[k] not in allowed for k, allowed in GAP_CODES.items())):
            raise ValueError(f"line {line_number}: invalid selection receipt")
    if "first_ax_step" in present and (not DETAIL_FIELDS <= present or fields["first_ax_step"] not in {
            "anchor", "focus", "leaf_metadata", "editable_root", "capability", "text_capability", "selection"}):
        raise ValueError(f"line {line_number}: invalid first AX substage")
    if "previous_editor" in present and (not GAP_CODES.keys() <= present or fields.get("sent") != "0"
            or fields.get("final_transport") != "pid_paste" or "rejection_stage" not in fields
            or fields["previous_editor"] not in {"live", "invalidated"}):
        raise ValueError(f"line {line_number}: invalid previous editor probe")
    if ((not success and not OUTPUT_TRACE_FIELDS.issubset(fields))
            or present - OPTIONAL_TIMING_FIELDS - GAP_CODES.keys() - {"previous_editor", "first_ax_step"} not in allowed_shapes
            or any(fields[key] not in values for key, values in codes.items())):
        raise ValueError(f"line {line_number}: invalid output rejection codes")
    result = {key: fields[key] for key in present}
    # Match directFinalTraceFields. A measured pre-send rejection has only
    # preparation time. Older receipts may omit the entire timing group.
    write_times = present & WRITE_TIMING_FIELDS
    if write_times:
        expected = WRITE_TIMING_FIELDS if fields.get("sent") == "1" else {"write_prepare_us"}
        if not DETAIL_FIELDS <= present or write_times != expected:
            raise ValueError(f"line {line_number}: invalid write timing phases")
        for key in write_times:
            result[key] = metric_integer(fields[key], line_number, high=60_000_000)
    if "clipboard_snapshot_ms" in present:
        if not DETAIL_FIELDS <= present or fields.get("final_transport") != "pid_paste":
            raise ValueError(f"line {line_number}: misplaced clipboard timing")
        result["clipboard_snapshot_ms"] = metric_integer(fields["clipboard_snapshot_ms"], line_number, high=60000)
    if "ax_depth" in present:
        result["ax_depth"] = metric_integer(fields["ax_depth"], line_number, high=512)
    if present & CHECK_FIELDS:
        if fields["capture_check_step"] not in CHECK_STEPS or fields["capture_check_reject"] not in CHECK_REJECTIONS:
            raise ValueError(f"line {line_number}: invalid capture check")
        for key in ("capture_check_ax_calls", "capture_check_slowest_ms", "refetch_start_remaining_ms"):
            high = 512 if key == "capture_check_ax_calls" else DIRECT_FINAL_BUDGET_MS
            result[key] = metric_integer(fields[key], line_number, high=high)
    if not present & TRANSPORT_FIELDS:
        return result
    operations = TRANSPORTS | {"capture_focus", "focus_anchor", "read_role", "read_selection", "clipboard_borrow"}
    if fields["ax_operation"] not in operations or fields["final_transport"] not in TRANSPORTS:
        raise ValueError(f"line {line_number}: invalid delivery transport")
    if present & DETAIL_FIELDS:
        if (fields["step"] not in DELIVERY_STEPS or fields["readback"] not in {"unknown", "none", "unverified", "confirmed"}
                or fields["refetch_skip"] not in {"unknown", "none", "no_anchor", "expired", "already_retried",
                                                  "not_transient", "sent", "input_changed"}):
            raise ValueError(f"line {line_number}: invalid delivery step")
    for key in present & {"ax_code", "first_ax_code", "last_ax_code", "remaining_ms"}:
        low, high = (0, DIRECT_FINAL_BUDGET_MS) if key == "remaining_ms" else (-2**31, 2**31 - 1)
        if not re.fullmatch(r"-?[0-9]{1,10}", fields[key]) or not low <= int(fields[key]) <= high:
            raise ValueError(f"line {line_number}: invalid delivery measurement")
        result[key] = int(fields[key])
    for key in present & {"focus_refetches", "refetch_attempted", "refetch_adopted", "sent"}:
        if fields[key] not in {"0", "1"}:
            raise ValueError(f"line {line_number}: invalid delivery flag")
        result[key] = int(fields[key]) if key == "focus_refetches" else fields[key] == "1"
    if present & DETAIL_FIELDS and (result["refetch_attempted"] != bool(result["focus_refetches"])
                                    or (result["refetch_adopted"] and not result["refetch_attempted"])):
        raise ValueError(f"line {line_number}: inconsistent refetch receipt")
    return result


def parse_trace_line(line: str, line_number: int) -> dict:
    fields = {}
    for token in line.split():
        if "=" not in token:
            raise ValueError(f"line {line_number}: expected fixed key=value fields")
        key, value = token.split("=", 1)
        if key in fields:
            raise ValueError(f"line {line_number}: duplicate field")
        fields[key] = value
    if not TRACE_FIELDS.issubset(fields) or fields.keys() - TRACE_FIELDS - OPTIONAL_TRACE_FIELDS:
        raise ValueError(f"line {line_number}: unexpected fixed-field shape")
    present_pcm_fields = fields.keys() & PCM_TRACE_FIELDS
    if present_pcm_fields and present_pcm_fields != PCM_TRACE_FIELDS:
        raise ValueError(f"line {line_number}: invalid PCM receipt field shape")
    present_output_fields = fields.keys() & OUTPUT_TRACE_FIELDS
    if present_output_fields and present_output_fields != OUTPUT_TRACE_FIELDS:
        raise ValueError(f"line {line_number}: invalid output receipt field shape")
    if present_output_fields and fields.get("event") != "dictation_output_delivery":
        raise ValueError(f"line {line_number}: output receipt on non-delivery event")
    facts = fields.keys() & OUTPUT_FACTS.keys()
    if facts and (not present_output_fields or any(fields[key] not in OUTPUT_FACTS[key] for key in facts)
                  or ("menu_available" in facts) != ("clipboard_disposition" in facts)):
        raise ValueError(f"line {line_number}: invalid clipboard receipt")
    diagnostics = delivery_diagnostics(fields, line_number)
    target_times = fields.keys() & TARGET_TIMING_FIELDS
    if target_times:
        attempted = present_output_fields and fields.get("delivery_attempted") == "1"
        direct = fields.get("event") == "direct_final" and diagnostics and fields.get("result") == "inserted"
        if target_times != TARGET_TIMING_FIELDS or not (attempted or direct):
            raise ValueError(f"line {line_number}: invalid target timing phases")
        for key in target_times:
            diagnostics[key] = metric_integer(fields[key], line_number, high=60_000_000)
    # Older relay rows used a hyphen in this one enum. Normalize that known
    # legacy value while continuing to reject arbitrary non-code payloads.
    if (fields.get("event") in {"dictation_relay_delivery", "dictation_direct_delivery"}
            and fields.get("result") == "available-to-copy"):
        fields["result"] = "available_to_copy"
    try:
        record = {
            "at": parse_time(fields["time"]),
            "timestamp": fields["time"],
            "pid": int(fields["pid"]),
            "generation": int(fields["generation"]),
            "press": int(fields["press"]),
            "session": int(fields["session"]),
            "event": fields["event"],
            "stage": fields["stage"],
            "result": fields["result"],
            "end_policy": fields.get("end_policy"),
            "pcm_receipt": None,
            "delivery_receipt": None,
        }
    except (TypeError, ValueError) as error:
        raise ValueError(f"line {line_number}: invalid fixed-field value") from error
    if record["pid"] <= 0 or any(record[key] < 0 for key in ("generation", "press", "session")):
        raise ValueError(f"line {line_number}: invalid identity")
    for key in ("event", "stage", "result"):
        if record[key] and not CODE.fullmatch(record[key]):
            raise ValueError(f"line {line_number}: invalid code field")
    if record["end_policy"] is not None and record["end_policy"] not in END_POLICIES:
        raise ValueError(f"line {line_number}: invalid end policy")
    if "input_device" in fields or fields.keys() & MIC_CODES.keys():
        if fields.get("input_device") != "keyboard" or not record["session"] or not record["generation"]:
            raise ValueError(f"line {line_number}: invalid keyboard identity")
        record["input_device"] = "keyboard"
        if record["event"] == "prepared":
            if record["press"] or any(fields.get(k) not in codes for k, codes in MIC_CODES.items()):
                raise ValueError(f"line {line_number}: invalid microphone receipt")
            record.update({key: fields[key] for key in MIC_CODES})
        elif (record["event"] not in {"press", "release"} or not record["press"]
              or not record["end_policy"] or fields.keys() & MIC_CODES.keys()):
            raise ValueError(f"line {line_number}: invalid keyboard edge")
    keyboard_release = record["event"] == "release" and record.get("input_device") == "keyboard"
    if record["end_policy"] is not None and not keyboard_release and (
            record["event"] not in ACCEPTANCE_EVENTS or record["session"] == 0):
        raise ValueError(f"line {line_number}: end policy on non-acceptance event")
    if present_output_fields:
        try:
            attempted = int(fields["delivery_attempted"])
            clipboard_handled = int(fields["clipboard_handled"])
        except ValueError as error:
            raise ValueError(f"line {line_number}: invalid output receipt value") from error
        if (record["session"] == 0 or record["press"] != 0
                or record["stage"] not in OUTPUT_DELIVERY_STAGES
                or record["result"] not in OUTPUT_TRACE_RESULTS
                or fields["delivery_status"] not in OUTPUT_DELIVERY_STATUSES
                or fields["delivery_error"] not in OUTPUT_DELIVERY_ERRORS
                or attempted not in (0, 1) or clipboard_handled not in (0, 1)):
            raise ValueError(f"line {line_number}: invalid output receipt")
        record["delivery_receipt"] = {
            "result": record["result"],
            "stage": record["stage"],
            "status": fields["delivery_status"],
            "error_code": fields["delivery_error"],
            "attempted": bool(attempted),
            "clipboard_handled": bool(clipboard_handled),
        }
        record["delivery_receipt"].update(diagnostics)
        for key in facts:
            record["delivery_receipt"][key] = fields[key] == "1" if key == "menu_available" else fields[key]
    elif diagnostics:
        record["direct_final"] = diagnostics
    if present_pcm_fields:
        try:
            values = {key: int(fields[key]) for key in PCM_TRACE_FIELDS}
        except ValueError as error:
            raise ValueError(f"line {line_number}: invalid PCM receipt value") from error
        boolean_fields = {"pcm_source_eof", "pcm_cutoff"}
        if any(values[key] not in (0, 1) for key in boolean_fields):
            raise ValueError(f"line {line_number}: invalid PCM receipt flag")
        if values["pcm_source_samples"] < 0 or values["pcm_sink_accepted_samples"] < 0:
            raise ValueError(f"line {line_number}: invalid PCM receipt count")
        if values["pcm_rate_hz"] not in (0, 8000, 16000):
            raise ValueError(f"line {line_number}: invalid PCM sample rate")
        if values["pcm_rate_hz"] == 0 and any(values[key] for key in (
                "pcm_source_samples", "pcm_source_eof", "pcm_sink_accepted_samples")):
            raise ValueError(f"line {line_number}: uninitialized PCM receipt has measurements")
        if record["event"] not in {"drained", "failed"} or record["session"] == 0:
            raise ValueError(f"line {line_number}: PCM receipt on non-terminal event")
        if record["event"] == "failed" and not values["pcm_cutoff"]:
            raise ValueError(f"line {line_number}: failed PCM receipt lacks cutoff")
        if record["event"] == "drained" and (
                values["pcm_rate_hz"] == 0 or not values["pcm_source_eof"] or values["pcm_cutoff"]):
            raise ValueError(f"line {line_number}: drained PCM receipt is incomplete")
        record["pcm_receipt"] = {
            "sample_rate_hz": values["pcm_rate_hz"],
            "source_read_samples": values["pcm_source_samples"],
            "source_eof": bool(values["pcm_source_eof"]),
            "sink_accepted_samples": values["pcm_sink_accepted_samples"],
            "cutoff": bool(values["pcm_cutoff"]),
        }
    for key in fields.keys() & STOP_TRACE_FIELDS:
        if (not present_pcm_fields or fields[key] not in {"0", "1"}
                or (key == "source_stop_requested" and record["event"] != "failed")):
            raise ValueError(f"line {line_number}: invalid stop receipt")
        record["pcm_receipt"][key] = fields[key] == "1"
    parse_metrics(fields, record, line_number)
    return record


def read_trace(path: Path, pid: int, start: datetime, end: datetime) -> list[dict]:
    if pid <= 0:
        raise ValueError("PID must be positive")
    if start > end:
        raise ValueError("start must not be after end")
    records = []
    try:
        with path.open("r", encoding="utf-8") as stream:
            for line_number, line in enumerate(stream, 1):
                if not line.strip():
                    continue
                record_pid, at = trace_identity(line, line_number)
                if record_pid == pid and start <= at <= end:
                    records.append(parse_trace_line(line, line_number))
    except UnicodeDecodeError as error:
        raise ValueError("trace is not UTF-8 fixed-field text") from error
    return sorted(records, key=lambda row: (row["at"], row["generation"], row["press"], row["session"]))


def record_code(row: dict) -> dict:
    return {"at": format_time(row["at"]), "event": row["event"],
            "stage": row["stage"], "result": row["result"]}


def load_voice_report(path: Path) -> tuple[str, dict]:
    raw = path.read_bytes()
    report = json.loads(raw)
    inspected = inspect_voice_report(report)
    return hashlib.sha256(raw).hexdigest(), inspected


def accepted_receipt(rows: list[dict], edge: dict | None) -> tuple[dict | None, bool]:
    receipts = [row for row in rows if row["event"] in ACCEPTANCE_EVENTS]
    candidates = [row for row in receipts if row["session"] > 0]
    if len(candidates) != 1 or len(receipts) != len(candidates):
        return None, bool(receipts)
    accepted = candidates[0]
    if (edge and edge["event"] == "press_deferred" and edge["session"] > 0
            and accepted["session"] == edge["session"]):
        # A deferred row's session is only a reference to the old draining
        # session. It can never prove that the pending press was promoted.
        return None, True
    return accepted, False


def summarize(records: list[dict], *, pid: int, start: datetime, end: datetime,
              trace_sha256: str, voice_report: tuple[str, dict] | None = None) -> dict:
    # Caption diagnostics carry the session and press, but no device tag.
    keyboard_edges = {(r["generation"], r["press"], r["session"]) for r in records
                      if r.get("input_device") == "keyboard" and r["press"]}
    presses: dict[tuple[str, int, int], list[dict]] = {}
    for row in records:
        if row["press"]:
            device = row.get("input_device", "")
            if row["event"] == "caption_watch" and (row["generation"], row["press"], row["session"]) in keyboard_edges:
                device = "keyboard"
            presses.setdefault((device, row["generation"], row["press"]), []).append(row)

    press_details = {}
    owners: dict[tuple[int, int], list[tuple[str, int, int]]] = {}
    for key, rows in presses.items():
        rows.sort(key=lambda row: row["at"])
        edge = next((row for row in rows if row["event"] in PRESS_EDGE_EVENTS), None)
        accepted, acceptance_conflict = accepted_receipt(rows, edge)
        press_details[key] = (edge, accepted, acceptance_conflict)
        if accepted and not acceptance_conflict:
            owners.setdefault((accepted["generation"], accepted["session"]), []).append(key)

    lifecycle = [row for row in records if row["session"] and row["event"] in ({"prepared"} | TERMINAL_EVENTS)]
    lifecycle_by_session: dict[tuple[int, int], list[dict]] = {}
    for row in lifecycle:
        lifecycle_by_session.setdefault((row["generation"], row["session"]), []).append(row)
    delivery_by_session: dict[tuple[int, int], list[dict]] = {}
    prompts = {}
    for row in records:
        if "prompt_receipt" in row:
            prompts.setdefault((row["generation"], row["session"]), []).append(
                {"at": format_time(row["at"]), "event": row["event"], **row["prompt_receipt"]})
        if row["delivery_receipt"] is not None:
            delivery_by_session.setdefault((row["generation"], row["session"]), []).append(row)

    voice_hash = None
    voice_summary = None
    if voice_report is not None:
        voice_hash, voice_summary = voice_report

    results = []
    attached_sessions = set()
    for (device, generation, press), rows in sorted(presses.items(), key=lambda item: min(r["at"] for r in item[1])):
        rows = sorted(rows, key=lambda row: row["at"])
        edge, accepted, acceptance_conflict = press_details[(device, generation, press)]
        failures = [row for row in rows if row["event"] in PRE_SESSION_FAILURE_EVENTS or
                    row["result"] not in ("", "ok")]
        deferred_resolutions = [row for row in rows if row["event"] in DEFERRED_RESOLUTION_EVENTS]
        result = {
            "generation": generation,
            "press_id": press,
            "first_record_at": format_time(rows[0]["at"]),
            "press_event": edge["event"] if edge else None,
            "press_event_at": format_time(edge["at"]) if edge else None,
            "session_field_reference_id": edge["session"] if edge and edge["session"] else None,
            "accepted_session_id": None,
            "acceptance_event": None,
            "acceptance_event_at": None,
            "end_policy": None,
            "resolution_event": None,
            "resolution_at": None,
            "prepared_count": 0,
            "terminal": "unknown",
            "terminal_event": None,
            "failure_codes": [record_code(row) for row in failures],
            "release_at": None,
            "delivery_receipts": [],
        }
        if device:
            result["input_device"] = device
        releases = [row for row in rows if row["event"] in {"release", "press_deferred_released"}]
        if releases:
            result["release_at"] = format_time(releases[-1]["at"])

        if accepted and not acceptance_conflict:
            accepted_session = accepted["session"]
            result["accepted_session_id"] = accepted_session
            result["acceptance_event"] = accepted["event"]
            result["acceptance_event_at"] = format_time(accepted["at"])
            result["end_policy"] = accepted["end_policy"]
            result["resolution_event"] = accepted["event"]
            result["resolution_at"] = format_time(accepted["at"])
            session_key = (generation, accepted_session)
            if len(owners.get(session_key, [])) != 1:
                result["terminal"] = "unknown"
                result["failure_codes"].append({"event": "session_owner_conflict", "stage": "", "result": ""})
            else:
                attached_sessions.add(session_key)
                if session_key in prompts:
                    result["prompt_receipts"] = prompts[session_key]
                result["delivery_receipts"] = [
                    {"at": format_time(row["at"]), **row["delivery_receipt"]}
                    for row in delivery_by_session.get(session_key, [])
                ]
                session_rows = lifecycle_by_session.get(session_key, [])
                prepared = [row for row in session_rows if row["event"] == "prepared"]
                terminal_rows = [row for row in session_rows if row["event"] in TERMINAL_EVENTS]
                result["prepared_count"] = len(prepared)
                if device and len(prepared) == 1 and prepared[0].get("input_device") == device:
                    result.update({key: prepared[0][key] for key in MIC_CODES})
                if len(terminal_rows) == 1:
                    terminal_row = terminal_rows[0]
                    if terminal_row["event"] == "drained" and terminal_row["result"] == "ok":
                        result["terminal"] = "drained"
                    elif terminal_row["event"] in {"failed", "cleanup_failed"} or terminal_row["result"] not in ("", "ok"):
                        result["terminal"] = "failed"
                        result["failure_codes"].append(record_code(terminal_row))
                    result["terminal_event"] = record_code(terminal_row)
                    if terminal_row["pcm_receipt"] is not None:
                        result["pcm_receipt"] = terminal_row["pcm_receipt"]
                elif len(terminal_rows) > 1:
                    result["failure_codes"].append({"event": "multiple_terminal_events", "stage": "", "result": ""})
        elif acceptance_conflict:
            result["failure_codes"].append({"event": "acceptance_receipt_conflict", "stage": "", "result": ""})
        elif edge and edge["event"] == "press_deferred":
            if len(deferred_resolutions) > 1:
                result["failure_codes"].append({"event": "multiple_deferred_resolutions", "stage": "", "result": ""})
            elif deferred_resolutions:
                resolution = deferred_resolutions[0]
                result["resolution_event"] = resolution["event"]
                result["resolution_at"] = format_time(resolution["at"])
                result["terminal"] = "failed_before_session" if failures else "not_accepted"
            else:
                # Compatibility with traces that recorded only the physical
                # release edge while the press was still deferred.
                deferred_releases = [row for row in rows if row["event"] == "release"]
                if deferred_releases:
                    result["resolution_event"] = "release"
                    result["resolution_at"] = format_time(deferred_releases[-1]["at"])
                    result["terminal"] = "failed_before_session" if failures else "not_accepted"
        elif edge and edge["event"] == "press_during_session":
            if failures:
                result["terminal"] = "failed_before_session"
            else:
                result["terminal"] = "not_accepted"
        elif edge and edge["event"] == "press_without_session":
            result["terminal"] = "failed_before_session" if failures else "not_accepted"
        elif deferred_resolutions:
            if len(deferred_resolutions) == 1:
                resolution = deferred_resolutions[0]
                result["resolution_event"] = resolution["event"]
                result["resolution_at"] = format_time(resolution["at"])
                result["terminal"] = "failed_before_session" if failures else "not_accepted"
            elif failures:
                result["terminal"] = "failed_before_session"
        elif failures:
            result["terminal"] = "failed_before_session"
        results.append(result)

    unmatched = [record_code(row) | {"generation": row["generation"], "session_id": row["session"],
                                      "press_field": row["press"]}
                 for row in lifecycle if (row["generation"], row["session"]) not in attached_sessions]
    attached_delivery_sessions = {
        (row["generation"], row["session"])
        for row in records
        if row["delivery_receipt"] is not None and (row["generation"], row["session"]) in attached_sessions
    }
    unmatched_deliveries = [
        {"at": format_time(row["at"]), "generation": row["generation"],
         "session_id": row["session"], **row["delivery_receipt"]}
        for row in records if row["delivery_receipt"] is not None
        and (row["generation"], row["session"]) not in attached_delivery_sessions
    ]
    failed_count = sum(row["terminal"] in {"failed", "failed_before_session"} for row in results)
    unknown_count = sum(row["terminal"] == "unknown" for row in results)
    not_accepted_count = sum(row["terminal"] == "not_accepted" for row in results)
    diagnostic_state = "failure" if failed_count else "unknown" if unknown_count or unmatched or unmatched_deliveries or not records else "observed"
    output = {
        "scope": "fixed_audio_session_log_fields_only",
        "diagnostic_state": diagnostic_state,
        "filter": {"pid": pid, "start": format_time(start), "end": format_time(end)},
        "trace_sha256": trace_sha256,
        "records_in_window": len(records),
        "press_count": len(results),
        "failure_count": failed_count,
        "unknown_count": unknown_count,
        "not_accepted_count": not_accepted_count,
        "unmatched_lifecycle_event_count": len(unmatched),
        "unmatched_delivery_receipt_count": len(unmatched_deliveries),
        "presses": results,
        "unmatched_lifecycle_events": unmatched,
        "unmatched_delivery_receipts": unmatched_deliveries,
        "not_read": ["audio", "recognized_text", "other_app_content"],
    }
    if voice_report is not None:
        output["voice_report_context"] = {
            "sha256": voice_hash,
            "linked_to_per_press": False,
            "reason": "schema 2 voice report has no PID; session numbers can repeat after process reopen",
            "scope": voice_summary["scope"],
            "session_summary_coverage": voice_summary["session_summary_coverage"],
            "session_overflow_calls": voice_summary["session_overflow_calls"],
            "local_delivery": voice_summary["local_delivery"],
        }
    return output


def attach_recognition_metrics(records, path, pid, start, end):
    # The host copies the exact completion into the companion log. Other
    # adapters also write independent records there, without a press edge.
    def identity(row):
        return row["timestamp"], row["generation"], row["session"], row["event"]

    owners = {identity(row): row for row in records if row["pcm_receipt"] is not None}
    with path.open(encoding="utf-8") as stream:
        for number, line in enumerate(stream, 1):
            if not re.search(r"(?:^|\s)(?:seed_|worker_generation=|pcm_peak=|pcm_rms=)", line):
                continue
            record_pid, at = trace_identity(line, number)
            if record_pid != pid or not start <= at <= end:
                continue
            row = parse_trace_line(line, number)
            owner = owners.get(identity(row))
            if owner is None:
                continue
            pcm = owner["pcm_receipt"]
            extra = row["pcm_receipt"]
            if (any(owner[k] != row[k] for k in ("press", "stage", "result"))
                    or pcm.keys() & (SEED_FIELDS | WORKER_FIELDS) or not pcm.items() <= extra.items()):
                raise ValueError(f"line {number}: conflicting recognition completion")
            pcm.update(extra)


def inspect(path: Path, *, pid: int, start: str, end: str,
            voice_report_path: Path | None = None, metrics_path: Path | None = None,
            remote_audio_path: Path | None = None) -> dict:
    if remote_audio_path is not None and metrics_path is None:
        raise ValueError("--remote-audio requires --metrics")
    start_time, end_time = parse_time(start), parse_time(end)
    records = read_trace(path, pid, start_time, end_time)
    if metrics_path is not None:
        attach_recognition_metrics(records, metrics_path, pid, start_time, end_time)
    voice_report = load_voice_report(voice_report_path) if voice_report_path else None
    raw_hash = hashlib.sha256(path.read_bytes()).hexdigest()
    result = summarize(records, pid=pid, start=start_time, end=end_time,
                       trace_sha256=raw_hash, voice_report=voice_report)
    if metrics_path is not None:
        result["metrics_sha256"] = hashlib.sha256(metrics_path.read_bytes()).hexdigest()
    if remote_audio_path is not None:
        attach_arrivals(result["presses"], metrics_path, remote_audio_path, pid, start_time, end_time)
    return result


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--trace", required=True, type=Path, help="one existing fixed-field audio-session.log")
    parser.add_argument("--pid", required=True, type=int, help="exact process ID from the trace")
    parser.add_argument("--start", required=True, help="inclusive RFC3339 timestamp with UTC offset")
    parser.add_argument("--end", required=True, help="inclusive RFC3339 timestamp with UTC offset")
    parser.add_argument("--metrics", type=Path, help="matching audio-session-metrics.log")
    parser.add_argument("--remote-audio", type=Path, help="matching remote-audio log show --style ndjson export")
    parser.add_argument("--voice-report", type=Path,
                        help="optional schema 2 report; parsed independently by inspect_voice_report.py (never joined by session number)")
    args = parser.parse_args(argv)
    try:
        result = inspect(args.trace, pid=args.pid, start=args.start, end=args.end,
                         voice_report_path=args.voice_report, metrics_path=args.metrics,
                         remote_audio_path=args.remote_audio)
    except (OSError, ValueError, TypeError, KeyError, json.JSONDecodeError) as error:
        print(json.dumps({"error": str(error)}, ensure_ascii=False), file=sys.stderr)
        return 2
    print(json.dumps(result, ensure_ascii=False, indent=2))
    return 1 if result["diagnostic_state"] in {"failure", "unknown"} else 0


if __name__ == "__main__":
    raise SystemExit(main())
