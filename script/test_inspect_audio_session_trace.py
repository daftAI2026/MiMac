#!/usr/bin/env python3
# [INPUT] Synthetic audio-session logs, delivery records and write timings.
# [OUTPUT] Device isolation, microphone allowlist and summary regressions.
# [POS] Offline audio trace inspector and fixed diagnostic tests.
# [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from inspect_audio_session_trace import inspect, parse_trace_line
from test_inspect_voice_report import report as valid_voice_report


SCRIPT = Path(__file__).with_name("inspect_audio_session_trace.py")
PID = 41001


def row(at, *, pid=PID, generation=4, press=0, session=0, event="route_unavailable", stage="", result="ok"):
    return (f"time={at} pid={pid} generation={generation} press={press} session={session} "
            f"event={event} stage={stage} result={result}")


def pcm_fields(*, rate=16000, source=12, eof=1, sink=12, cutoff=0):
    return (f" pcm_rate_hz={rate} pcm_source_samples={source} pcm_source_eof={eof} "
            f"pcm_sink_accepted_samples={sink} pcm_cutoff={cutoff}")


class AudioSessionTraceInspectionTests(unittest.TestCase):
    def inspect_rows(self, rows, *, start="2026-11-28T10:00:00Z", end="2026-11-28T10:01:00Z",
                     pid=PID, voice_report_path=None):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "audio-session.log"
            path.write_text("\n".join(rows) + "\n")
            return inspect(path, pid=pid, start=start, end=end, voice_report_path=voice_report_path)

    def test_keyboard_mic_receipt_and_colliding_remote_press(self):
        press = row("2026-11-28T10:00:01Z", press=1, session=8, event="press")
        prepared = row("2026-11-28T10:00:02Z", session=8, event="prepared")
        release = row("2026-11-28T10:00:03Z", press=1, session=8, event="release")
        mic = " input_device=keyboard mic_policy=fixed mic_transport=bluetooth"
        edge = " input_device=keyboard end_policy=audio_only"
        result = self.inspect_rows([press + edge, prepared + mic, release + edge,
                                    row("2026-11-28T10:00:04Z", session=8, event="drained") + pcm_fields(),
                                    row("2026-11-28T10:00:05Z", press=1, session=9, event="press")])
        keyboard, remote = result["presses"]
        self.assertEqual((keyboard["input_device"], keyboard["mic_policy"], keyboard["mic_transport"]),
                         ("keyboard", "fixed", "bluetooth"))
        self.assertEqual((keyboard["terminal"], keyboard["end_policy"]), ("drained", "audio_only"))
        self.assertIsNotNone(keyboard["release_at"])
        self.assertEqual(remote["accepted_session_id"], 9)
        self.assertNotIn("mic_transport", remote)
        for bad in (prepared + mic.replace("fixed", "private"), prepared + mic.replace("bluetooth", "/private"),
                    prepared + mic.replace("keyboard", "other"), prepared + " input_device=keyboard",
                    press + mic, release + " end_policy=audio_only", prepared + mic + " mic_name=private"):
            with self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_keyboard_caption_watch_uses_the_same_press(self):
        edge = " input_device=keyboard end_policy=toggle"
        rows = [row("2026-11-28T10:00:01Z", press=2, session=9, event="press") + edge,
                row("2026-11-28T10:00:02Z", press=2, session=9, event="caption_watch", stage="ax_marked_text"),
                row("2026-11-28T10:00:03Z", press=2, session=9, event="release") + edge]
        self.assertEqual(self.inspect_rows(rows)["press_count"], 1)

    def test_prompt_receipts_are_scoped_and_typed(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="prompt_skipped")
        skip = (" prompt_hide_enabled=false prompt_skip_reason=disabled prompt_candidate_count=0"
                " prompt_reject_geometry=false prompt_reject_layer=false prompt_reject_children=false"
                " prompt_reject_identity=false prompt_reject_capability=false prompt_reject_visibility=false"
                " prompt_reject_ambiguous=false prompt_reject_other=false")
        press = row("2026-11-28T10:00:01Z", press=1, session=8, event="press")
        result = self.inspect_rows([press, base + skip])["presses"][0]["prompt_receipts"][0]
        self.assertIs(result["prompt_hide_enabled"], False)
        self.assertEqual(result["prompt_skip_reason"], "disabled")
        for bad in (base + skip.replace("disabled", "private"), press + skip, base + skip.replace("count=0", "count=-1"),
                    base + " prompt_hide_enabled=true"):
            with self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_worker_and_selection_diagnostics_are_closed_sets(self):
        failure = row("2026-11-28T10:00:04Z", session=8, event="failed", result="worker_exited") + pcm_fields(cutoff=1)
        worker = " worker_generation=2 worker_request_issued=0 worker_exit_reason=unexpected_exit"
        receipt = parse_trace_line(failure + worker, 1)["pcm_receipt"]
        self.assertEqual(receipt["worker_generation"], 2)
        self.assertIs(receipt["worker_request_issued"], False)
        self.assertIs(receipt["cutoff"], True)
        line = (row("2026-11-28T10:00:04Z", session=9, event="direct_final", stage="delivery", result="inserted")
                + " ax_stage=post ax_role=editor ax_reason=unknown ax_operation=pid_paste ax_code=0"
                  " focus_refetches=0 final_transport=pid_paste step=readback first_ax_code=0 last_ax_code=0"
                  " remaining_ms=81 refetch_attempted=0 refetch_adopted=0 refetch_skip=none sent=1 readback=confirmed")
        gap = (" gap_skip=none paste_only_reason=range_adopted range_source=leaf same_leaf=yes"
               " same_root=not_applicable retry_read_result=recovered")
        self.assertEqual(parse_trace_line(line + gap, 1)["direct_final"]["retry_read_result"], "recovered")
        for bad in (failure + worker.replace("unexpected_exit", "private"), failure + worker.replace("issued=0", "issued=2"),
                    failure + " worker_generation=2", line + gap.replace("recovered", "private"), line + " same_leaf=yes"):
            with self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_worker_timing_metrics_are_optional_atomic_and_nonnegative_integers(self):
        failure = row("2026-11-28T10:00:04Z", session=8, event="failed", result="worker_exited") + pcm_fields(cutoff=1)
        worker = " worker_generation=2 worker_request_issued=1 worker_exit_reason=none"
        legacy = parse_trace_line(failure + worker, 1)["pcm_receipt"]
        self.assertNotIn("worker_start_ms", legacy)

        timing = (" worker_start_ms=2 worker_queue_ms=99 worker_ready_wait_ms=0"
                  " worker_decode_ms=0 worker_tail_ms=7 worker_requests=0")
        receipt = parse_trace_line(failure + worker + timing, 1)["pcm_receipt"]
        self.assertEqual({key: receipt[key] for key in (
            "worker_start_ms", "worker_queue_ms", "worker_ready_wait_ms",
            "worker_decode_ms", "worker_tail_ms", "worker_requests",
        )}, {
            "worker_start_ms": 2, "worker_queue_ms": 99, "worker_ready_wait_ms": 0,
            "worker_decode_ms": 0, "worker_tail_ms": 7, "worker_requests": 0,
        })

        tokens = timing.split()
        for missing in ("worker_start_ms", "worker_queue_ms", "worker_ready_wait_ms",
                        "worker_decode_ms", "worker_tail_ms", "worker_requests"):
            partial = " " + " ".join(token for token in tokens if not token.startswith(missing + "="))
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                parse_trace_line(failure + worker + partial, 1)

        for field, invalid in (("worker_start_ms", "-1"), ("worker_queue_ms", "1.0"),
                               ("worker_ready_wait_ms", "+1"),
                               ("worker_decode_ms", "18446744073709551616"),
                               ("worker_tail_ms", "private"), ("worker_requests", "-0")):
            malformed = timing.replace(field + "=" + next(
                token.split("=", 1)[1] for token in tokens if token.startswith(field + "=")),
                field + "=" + invalid)
            with self.subTest(field=field, invalid=invalid), self.assertRaises(ValueError):
                parse_trace_line(failure + worker + malformed, 1)

        with self.assertRaises(ValueError):
            parse_trace_line(failure + timing, 1)

    def test_worker_backend_receipt_is_optional_closed_and_scoped(self):
        failure = row("2026-11-28T10:00:04Z", session=8, event="failed", result="worker_exited") + pcm_fields(cutoff=1)
        worker = " worker_generation=2 worker_request_issued=1 worker_exit_reason=none"
        legacy = parse_trace_line(failure + worker, 1)["pcm_receipt"]
        self.assertNotIn("worker_backend", legacy)
        self.assertNotIn("worker_mlx_fallback", legacy)

        for backend, fallback in (("mlx", "0"), ("gguf", "0"), ("gguf", "1"),
                                  ("whisper", "0"), ("sherpa", "0")):
            with self.subTest(backend=backend, fallback=fallback):
                receipt = parse_trace_line(
                    failure + worker + f" worker_backend={backend} worker_mlx_fallback={fallback}", 1
                )["pcm_receipt"]
                self.assertEqual(receipt["worker_backend"], backend)
                self.assertIs(receipt["worker_mlx_fallback"], fallback == "1")

        for extra in (
            " worker_backend=mlx",
            " worker_mlx_fallback=0",
            " worker_backend=private-input worker_mlx_fallback=0",
            " worker_backend=mlx worker_mlx_fallback=2",
            " worker_backend=mlx worker_mlx_fallback=1",
            " worker_backend=whisper worker_mlx_fallback=1",
            " worker_backend=sherpa worker_mlx_fallback=1",
        ):
            with self.subTest(extra=extra), self.assertRaises(ValueError):
                parse_trace_line(failure + worker + extra, 1)

        with self.assertRaises(ValueError):
            parse_trace_line(failure + " worker_backend=gguf worker_mlx_fallback=0", 1)

    def test_inference_failure_is_distinct_from_a_process_exit(self):
        line = row("2026-11-28T10:00:04Z", session=8, event="failed", result="error") + pcm_fields(cutoff=1)
        line += " worker_generation=1 worker_request_issued=1 worker_exit_reason=inference_failed"
        self.assertEqual(parse_trace_line(line, 1)["pcm_receipt"]["worker_exit_reason"], "inference_failed")

    def test_mlx_dflash_flags_are_optional_and_atomic(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="drained", result="ok") + pcm_fields()
        worker = " worker_generation=1 worker_request_issued=1 worker_exit_reason=none"
        mlx = " worker_backend=mlx worker_mlx_fallback=0"
        self.assertNotIn("dflash_requested", parse_trace_line(base + worker + mlx, 1)["pcm_receipt"])
        for requested, loaded in ((0, 0), (1, 0), (1, 1)):
            flags = f" dflash_requested={requested} dflash_loaded={loaded}"
            receipt = parse_trace_line(base + worker + flags + mlx, 1)["pcm_receipt"]
            self.assertIs(receipt["dflash_requested"], bool(requested))
            self.assertIs(receipt["dflash_loaded"], bool(loaded))
        for bad in (" dflash_requested=0", " dflash_loaded=1", " dflash_requested=0 dflash_loaded=1",
                    " dflash_requested=2 dflash_loaded=0", " dflash_requested=1 dflash_loaded=true"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                parse_trace_line(base + worker + bad + mlx, 1)
        for backend in ("", " worker_backend=gguf worker_mlx_fallback=1", " worker_backend=whisper worker_mlx_fallback=0"):
            with self.subTest(backend=backend), self.assertRaises(ValueError):
                parse_trace_line(base + worker + " dflash_requested=0 dflash_loaded=0" + backend, 1)
        with self.assertRaises(ValueError):
            parse_trace_line(base + " dflash_requested=1 dflash_loaded=1", 1)

    def test_mlx_decoder_receipt_is_optional_atomic_and_consistent(self):
        failure = row("2026-11-28T10:00:04Z", session=8, event="failed", result="worker_exited") + pcm_fields(cutoff=1)
        worker = " worker_generation=2 worker_request_issued=1 worker_exit_reason=none"
        mlx = " worker_backend=mlx worker_mlx_fallback=0"
        legacy = parse_trace_line(failure + worker + mlx, 1)["pcm_receipt"]
        self.assertNotIn("decoder_reports", legacy)

        decoder = (" decoder_reports=2 kv_reused=9 prefilled=4 guess_checked=7 guess_accepted=5"
                   " shadow_checked=3 dflash_proposed=8 dflash_accepted=6 dflash_failed=2")
        receipt = parse_trace_line(failure + worker + mlx + decoder, 1)["pcm_receipt"]
        expected = {
            "decoder_reports": 2, "kv_reused": 9, "prefilled": 4, "guess_checked": 7,
            "guess_accepted": 5, "shadow_checked": 3, "dflash_proposed": 8,
            "dflash_accepted": 6, "dflash_failed": 2,
        }
        self.assertEqual({key: receipt[key] for key in expected}, expected)
        self.assertNotIn("recognized_text", receipt)
        self.assertNotIn("transcript", receipt)

        zero_counts = (" decoder_reports=1 kv_reused=0 prefilled=0 guess_checked=0 guess_accepted=0"
                       " shadow_checked=0 dflash_proposed=0 dflash_accepted=0 dflash_failed=0")
        self.assertEqual(parse_trace_line(failure + worker + mlx + zero_counts, 1)["pcm_receipt"]["decoder_reports"], 1)

        tokens = decoder.split()
        for missing in expected:
            partial = " " + " ".join(token for token in tokens if not token.startswith(missing + "="))
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                parse_trace_line(failure + worker + mlx + partial, 1)

        for field, invalid in (("decoder_reports", "0"), ("kv_reused", "-1"), ("prefilled", "1.0"),
                               ("guess_checked", "+1"), ("guess_accepted", "18446744073709551616"),
                               ("shadow_checked", "-0"), ("dflash_proposed", "private"),
                               ("dflash_accepted", "-2"), ("dflash_failed", "99999999999999999999")):
            original = next(token.split("=", 1)[1] for token in tokens if token.startswith(field + "="))
            malformed = decoder.replace(field + "=" + original, field + "=" + invalid)
            with self.subTest(field=field, invalid=invalid), self.assertRaises(ValueError):
                parse_trace_line(failure + worker + mlx + malformed, 1)

        for bad in (decoder,
                    failure + worker + decoder,
                    failure + worker + " worker_backend=gguf worker_mlx_fallback=0" + decoder,
                    failure + worker + " worker_backend=whisper worker_mlx_fallback=0" + decoder,
                    failure + " worker_backend=mlx worker_mlx_fallback=0" + decoder,
                    failure + worker + mlx + decoder.replace("prefilled=4", "prefilled=10"),
                    failure + worker + mlx + decoder.replace("guess_accepted=5", "guess_accepted=8"),
                    failure + worker + mlx + decoder.replace("shadow_checked=3", "shadow_checked=8"),
                    failure + worker + mlx + decoder.replace("dflash_accepted=6", "dflash_accepted=9"),
                    failure + worker + mlx + decoder + " transcript=private_words"):
            with self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_seed_final_and_failure_are_typed_and_scoped(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="drained") + pcm_fields()
        final = (" seed_frames=3 seed_samples=12 seed_tail_samples=2 seed_reported_audio_ms=-1"
                 " seed_gap_min_ms=0.020 seed_gap_max_ms=1.234 seed_tail_to_final_ms=0.301"
                 " seed_subscribed=1 seed_partials=2 seed_partials_accepted=1 seed_final_kind=text"
                 " seed_final_bytes=17 pcm_peak=32768 pcm_rms=12.3")
        failed = base.replace("drained", "failed").replace("cutoff=0", "cutoff=1").replace("result=ok", "result=seed_connect")
        failure = (" seed_phase=upgrade seed_http_status=401 seed_dial_ms=1.100 seed_upgrade_ms=0.100"
                   " seed_init_write_ms=0.000 seed_ack_ms=0.000 seed_final_wait_ms=0.000")
        self.assertEqual(parse_trace_line(failed + failure, 1)["pcm_receipt"]["seed_http_status"], 401)
        parsed = parse_trace_line(base + final, 1)["pcm_receipt"]
        self.assertIs(parsed["seed_subscribed"], True)
        self.assertEqual(parsed["seed_reported_audio_ms"], -1)
        self.assertEqual(parsed["seed_gap_max_ms"], 1.234)
        self.assertEqual(parsed["pcm_rms"], 12.3)
        for kind in ("blank", "no_payload", "missing_text"):
            empty = final.replace("=text", "=" + kind).replace("bytes=17", "bytes=0")
            self.assertEqual(parse_trace_line(base + empty, 1)["pcm_receipt"]["seed_final_kind"], kind)
        for bad in (base + failure, failed + final, failed + failure.replace("upgrade ", "secret "),
                    failed + failure.replace("401", "1000"), base + final + " seed_unknown=x",
                    base + final + " seed_frames=2", base + final.split(" pcm_rms")[0],
                    base + final.replace("=text", "=secret"), base + final.replace("=-1", "=-2"),
                    base + final.replace("=1.234", "=nan"), base + final.replace("=12.3", "=1e2"),
                    base + final.replace("accepted=1", "accepted=3"), base + final.replace("subscribed=1", "subscribed=2"),
                    base + final.replace("samples=2", "samples=13"), base + final.replace("32768", "32769")):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_seed_companion_joins_exact_completion_without_remote_audio(self):
        edge = row("2026-11-28T10:00:01Z", press=1, session=8, event="press")
        base = row("2026-11-28T10:00:04Z", session=8, event="drained") + pcm_fields()
        metrics = (base + " seed_frames=1 seed_samples=12 seed_tail_samples=12 seed_reported_audio_ms=10"
                   " seed_gap_min_ms=0.000 seed_gap_max_ms=0.000 seed_tail_to_final_ms=1.301"
                   " seed_subscribed=1 seed_partials=2 seed_partials_accepted=0 seed_final_kind=blank"
                   " seed_final_bytes=0 pcm_peak=9 pcm_rms=0.2")
        with tempfile.TemporaryDirectory() as tmp:
            trace, companion = Path(tmp) / "trace", Path(tmp) / "metrics"
            trace.write_text(edge + "\n" + base + "\n")

            def read(lines):
                companion.write_text(lines + "\n")
                return inspect(trace, pid=PID, start="2026-11-28T10:00:00Z", end="2026-11-28T10:01:00Z",
                               metrics_path=companion)["presses"][0]["pcm_receipt"]

            local = base + " worker_generation=7 worker_request_issued=1 worker_exit_reason=none"
            self.assertEqual(read(local)["worker_generation"], 7)
            stats = " localasr_audio_stats_samples=12 digital_zero_skips=0 nonzero_pcm=1"
            self.assertTrue(read(local + stats)["nonzero_pcm"])
            tail = " tail_parents=1 tail_reported=1 tail_checked=8 tail_kept=7"
            self.assertNotIn("tail_kept", read(local + stats))
            self.assertEqual(read(local + stats + tail)["tail_kept"], 7)
            windows = " window_eligible=4 window_parents=3 window_reported=2 window_hits=1 window_reused=2"
            self.assertNotIn("window_hits", read(local + stats + tail))
            self.assertEqual(read(local + stats + windows + tail)["window_hits"], 1)
            misses = (" window_miss_empty=1 window_miss_owner=0"
                      " window_miss_short=0 window_miss_features=0")
            with_misses = read(local + stats + windows + misses + tail)
            self.assertEqual({key: with_misses[key] for key in (
                "window_miss_empty", "window_miss_owner", "window_miss_short", "window_miss_features",
            )}, {
                "window_miss_empty": 1, "window_miss_owner": 0,
                "window_miss_short": 0, "window_miss_features": 0,
            })
            no_misses = misses.replace("empty=1", "empty=0")
            self.assertEqual(read(local + stats + windows + no_misses)["window_miss_empty"], 0)
            unknown_zero_reuse = windows.replace("hits=1", "hits=0").replace("reused=2", "reused=0")
            unknown_zero_receipt = read(local + stats + unknown_zero_reuse)
            self.assertNotIn("window_miss_empty", unknown_zero_receipt)
            for bad in (windows.replace("eligible=4", "eligible=2"), windows.replace("reported=2", "reported=0"),
                        windows.replace("hits=1", "hits=0"), windows.replace("reused=2", "reused=0"),
                        windows.replace("reported=2", "reported=4"), windows.split(" window_hits")[0]):
                with self.assertRaises(ValueError):
                    read(local + stats + bad)
            for bad in (windows + misses.replace("features=0", "features=1"),
                        windows + misses.replace("empty=1", "empty=-1"),
                        windows + misses.replace("owner=0", "owner=-0"),
                        windows + misses.replace("short=0", "short=1.0"),
                        windows + misses.replace("empty=1", "empty=2"),
                        windows + misses.split(" window_miss_features")[0],
                        local + stats + misses):
                with self.assertRaises(ValueError):
                    read(local + stats + bad)
            unknown = " tail_parents=1 tail_reported=0 tail_checked=0 tail_kept=0"
            self.assertEqual(read(local + stats + unknown)["tail_reported"], 0)
            for bad in (local + tail, local + stats + tail.replace("=8", "=6"),
                        local + stats + tail.replace("reported=1", "reported=0"),
                        local + stats + tail.replace("parents=1", "parents=0"),
                        local + stats + tail.replace("kept=7", "kept=-1"),
                        local + stats + tail.split(" tail_kept")[0],
                        local.replace("issued=1", "issued=0") + stats + tail):
                with self.assertRaises(ValueError):
                    parse_trace_line(bad, 1)
            quiet = stats.replace("skips=0", "skips=1").replace("pcm=1", "pcm=0")
            self.assertEqual(read(local.replace("issued=1", "issued=0") + quiet)["digital_zero_skips"], 1)
            for bad in (base + stats, local + stats.replace("pcm=1", "pcm=0"), local + stats.split(" digital")[0], local + stats.replace("=12", "=-1"),
                        local + stats.replace("pcm=1", "pcm=2"), local + stats.replace("skips=0", "skips=1")):
                with self.assertRaises(ValueError):
                    parse_trace_line(bad, 1)
            self.assertNotIn("worker_generation", read(local.replace("session=8", "session=9")))
            with self.assertRaises(ValueError):
                read(local + "\n" + metrics)
            self.assertEqual(read(metrics)["seed_final_kind"], "blank")
            offset = " ble_first_packet_from_admission_ms="
            joined = read(metrics + offset + "-4.125")
            self.assertEqual(joined["ble_first_packet_from_admission_ms"], -4.125)
            self.assertEqual(joined["seed_final_kind"], "blank")
            for invalid in ("--1", "-1.1234", "-nan", "-1e2", "+1"):
                with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                    read(metrics + offset + invalid)
            with self.assertRaises(ValueError):
                read(metrics + " ble_packet_span_ms=-1.000")
            for wrong in ("session=8", "generation=4", "pid=41001", "10:00:04"):
                self.assertNotIn("seed_final_kind", read(metrics.replace(wrong, wrong[:-1] + "9")))
            for bad in (metrics + "\n" + metrics, metrics + " seed_other=1", metrics.replace("source_samples=12", "source_samples=8")):
                with self.assertRaises(ValueError):
                    read(bad)

    def test_atvv_and_relay_metrics_are_scoped_and_typed(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="drained") + pcm_fields()
        metrics = (" ble_connection=1 ble_stream_id=2 ble_packets=12 ble_sync_count=2"
                   " ble_first_sync_seq=255 ble_last_sync_seq=0 ble_packet_span_ms=2240.100"
                   " ble_last_to_stop_ms=3.000 ble_span_shortfall_ms=1222.000 ble_sparse=1")
        audio = parse_trace_line(base + metrics, 1)["pcm_receipt"]
        self.assertEqual(audio["ble_packet_span_ms"], 2240.1)
        self.assertTrue(audio["ble_sparse"])
        relay = row("2026-11-28T10:00:04Z", session=8, event="dictation_relay_delivery")
        old = (" delivery=confirmed_inserted first_block=container_only ax_code=-25202"
               " editor_process=1 editor_window=1 editor_field=2 draft_phase=anchored_change draft_utf16=3")
        extra = " ax_block=read_failed last_block=read_failed ax_invalidated=1 ax_reanchored=1"
        self.assertFalse("ax_reanchored" in parse_trace_line(relay + old, 1)["relay_receipt"])
        self.assertTrue(parse_trace_line(relay + old + extra, 1)["relay_receipt"]["ax_reanchored"])
        for bad in (base + extra, relay + metrics, relay + old + extra.replace("read_failed", "other"),
                    relay + old + extra.replace("reanchored=1", "reanchored=2"),
                    base + metrics.replace("2240.100", "nan"), base + metrics.replace("sparse=1", "sparse=2")):
            with self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_delivery_facts_and_capture_check_round_trip(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                   stage="delivery", result="available_to_copy")
        old = (" delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=1"
               " delivery_error=selection_changed rejection_stage=capture rejection_role=editor"
               " rejection_reason=range_changed ax_operation=read_selection ax_code=-25204"
               " focus_refetches=1 final_transport=pid_paste step=capture_check first_ax_code=-25204"
               " last_ax_code=-25204 remaining_ms=9 refetch_attempted=1 refetch_adopted=0"
               " refetch_skip=none sent=0 readback=none")
        facts = " menu_available=1 clipboard_disposition=restored"
        timing = (" capture_check_step=selection capture_check_ax_calls=6 capture_check_slowest_ms=122"
                  " refetch_start_remaining_ms=97 capture_check_reject=timeout")
        identity = (base + old.replace("range_changed", "target_changed") +
                    " gap_skip=identity paste_only_reason=range_adopted range_source=leaf same_leaf=no"
                    " same_root=not_applicable retry_read_result=skipped")
        self.assertNotIn("previous_editor", parse_trace_line(identity, 1)["delivery_receipt"])
        for probe in ("live", "invalidated"):
            parsed = parse_trace_line(identity + " previous_editor=" + probe, 1)["delivery_receipt"]
            self.assertEqual(parsed["previous_editor"], probe)
            self.assertEqual(parsed["last_ax_code"], -25204)
        for bad in (identity + " previous_editor=private", base + old + " previous_editor=live",
                    identity.replace("sent=0", "sent=1") + " previous_editor=invalidated"):
            with self.assertRaises(ValueError):
                parse_trace_line(bad, 1)
        compact = base + old.split(" rejection_stage=")[0] + facts + " sent=0"
        self.assertFalse(parse_trace_line(compact, 1)["delivery_receipt"]["sent"])
        with self.assertRaises(ValueError):
            parse_trace_line(compact.replace("sent=0", "sent=2"), 1)
        for reason in ("range_changed", "marker_changed"):
            line = base + old.replace("range_changed", reason)
            self.assertNotIn("menu_available", parse_trace_line(line, 1)["delivery_receipt"])
            receipt = parse_trace_line(line + facts + timing, 1)["delivery_receipt"]
            self.assertEqual(receipt["capture_check_ax_calls"], 6)
            self.assertEqual(receipt["refetch_start_remaining_ms"], 97)
            snapshot = line.replace("step=capture_check", "step=borrow") + facts + timing + " clipboard_snapshot_ms="
            self.assertEqual(parse_trace_line(snapshot + "410", 1)["delivery_receipt"]["clipboard_snapshot_ms"], 410)
            for invalid in ("-1", "60001", "private"):
                with self.assertRaises(ValueError):
                    parse_trace_line(snapshot + invalid, 1)
            for elapsed in (250, 251, 570, 600):
                full = line + facts + timing.replace("=97", f"={elapsed}").replace("=122", f"={elapsed}")
                decoded = parse_trace_line(full, 1)["delivery_receipt"]
                self.assertEqual(decoded["refetch_start_remaining_ms"], elapsed)
                self.assertEqual(decoded["capture_check_slowest_ms"], elapsed)
            self.assertTrue(receipt["menu_available"])
            self.assertFalse(receipt["sent"])
            self.assertEqual(receipt["clipboard_disposition"], "restored")
        for disposition in ("retained", "restored", "changed", "none", "blocked", "failed"):
            parse_trace_line(base + old + facts.replace("restored", disposition), 1)
        for recovery in ("copied", "changed", "failed", "blocked"):
            parse_trace_line(base + old + " recovery_copy=" + recovery, 1)
        for bad in (" recovery_copy=private", " clipboard_disposition=private", " menu_available=2",
                    " clipboard_owner=private", " capture_check_step=selection", timing.replace("=6", "=-1"),
                    timing.replace("=97", "=601"), timing.replace("=122", "=601"), timing.replace("=selection", "=private"),
                    timing.replace("=timeout", "=private"), timing.replace("=122", "=nan")):
            with self.assertRaises(ValueError):
                parse_trace_line(base + old + bad, 1)

    def test_early_stop_preserves_explicit_false_and_older_receipts(self):
        failed = row("2026-12-01T14:28:40Z", session=21, event="failed", result="target_stopped")
        terminal = failed + pcm_fields(source=122880, sink=38160, cutoff=1)
        receipt = parse_trace_line(terminal + " receiver_stopped_early=1 source_stop_requested=0", 1)["pcm_receipt"]
        self.assertTrue(receipt["receiver_stopped_early"])
        self.assertFalse(receipt["source_stop_requested"])
        self.assertNotIn("source_stop_requested", parse_trace_line(terminal, 1)["pcm_receipt"])
        with self.assertRaises(ValueError):
            parse_trace_line(terminal + " source_stop_requested=maybe", 1)

    def test_direct_delivery_receipt_joins_by_accepted_session_without_text(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", session=8, event="prepared"),
            row("2026-11-28T10:00:03Z", session=8, event="drained"),
            row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery", stage="delivery",
                result="inserted") +
            " delivery_status=confirmed_inserted delivery_attempted=1 clipboard_handled=1 delivery_error=none",
        ])
        receipt = result["presses"][0]["delivery_receipts"][0]
        self.assertEqual(receipt["result"], "inserted")
        self.assertEqual(receipt["status"], "confirmed_inserted")
        self.assertEqual(receipt["error_code"], "none")
        self.assertEqual(receipt["stage"], "delivery")
        self.assertTrue(receipt["attempted"])
        self.assertTrue(receipt["clipboard_handled"])
        self.assertNotIn("recognized_text", receipt)
        with self.assertRaisesRegex(ValueError, "unexpected fixed-field shape"):
            parse_trace_line(
                row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery", stage="delivery",
                    result="inserted") +
                " delivery_status=confirmed_inserted delivery_attempted=1 clipboard_handled=1 "
                "delivery_error=none transcript=private_words",
                1,
            )
        with self.assertRaisesRegex(ValueError, "invalid output receipt"):
            parse_trace_line(
                row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery", stage="delivery",
                    result="failed") +
                " delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=0 "
                "delivery_error=private_words",
                1,
            )

    def test_output_rejection_uses_complete_anonymous_codes(self):
        line = row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                   stage="delivery", result="failed")
        line += " delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=0 delivery_error=not_editable"
        fields = " rejection_stage=capture rejection_role=container rejection_reason=missing_selection"
        receipt = parse_trace_line(line + fields, 1)["delivery_receipt"]
        self.assertEqual(receipt["rejection_stage"], "capture")
        self.assertEqual(receipt["rejection_role"], "container")
        self.assertEqual(receipt["rejection_reason"], "missing_selection")
        for rejected in (fields.replace("container", "private"), " rejection_stage=capture"):
            with self.assertRaisesRegex(ValueError, "invalid output rejection codes"):
                parse_trace_line(line + rejected, 1)

    def test_direct_write_timing_requires_the_recorded_send_phase(self):
        event = row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                    stage="delivery", result="inserted")
        facts = (" delivery_status=confirmed_inserted delivery_attempted=1 clipboard_handled=0"
                 " delivery_error=none menu_available=0 clipboard_disposition=none")
        detail = (" ax_stage=post ax_role=editor ax_reason=unknown ax_operation=ax_selected_text ax_code=0"
                  " focus_refetches=0 final_transport=ax_selected_text step=readback first_ax_code=0 last_ax_code=0"
                  " remaining_ms=437 refetch_attempted=0 refetch_adopted=0 refetch_skip=none sent=1 readback=confirmed")
        line = event + facts + detail
        timing = " write_prepare_us=4428 write_call_us=97307 write_finish_us=56701"
        self.assertNotIn("write_call_us", parse_trace_line(line, 1)["delivery_receipt"])
        parsed = parse_trace_line(line + timing + " ax_depth=4", 1)["delivery_receipt"]
        self.assertEqual([parsed[k] for k in ("write_prepare_us", "write_call_us", "write_finish_us")],
                         [4428, 97307, 56701])
        direct = row("2026-11-28T10:00:05Z", session=8, event="direct_final", stage="delivery", result="inserted")
        self.assertEqual(parse_trace_line(direct + detail + timing, 1)["direct_final"]["write_call_us"], 97307)
        target = " target_capture_us=0 capture_to_delivery_start_us=60000000"
        self.assertEqual(parse_trace_line(direct + detail + target, 1)["direct_final"]["target_capture_us"], 0)
        self.assertEqual(parse_trace_line(event + facts + target, 1)["delivery_receipt"]["capture_to_delivery_start_us"], 60000000)
        for bad in (event + facts + " target_capture_us=15", event + facts + target.replace("60000000", "60000001"),
                    event + facts.replace("attempted=1", "attempted=0") + target, direct + target):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                parse_trace_line(bad, 1)
        blocked = (row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                       stage="delivery", result="failed")
                   + " delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=1"
                     " delivery_error=deadline_exceeded rejection_stage=post rejection_role=container"
                     " rejection_reason=expired ax_operation=pid_paste ax_code=0 focus_refetches=0"
                     " final_transport=pid_paste step=before_borrow first_ax_code=0 last_ax_code=0"
                     " remaining_ms=0 refetch_attempted=0 refetch_adopted=0 refetch_skip=expired sent=0 readback=none")
        for n in (0, 60000000):
            observed = parse_trace_line(blocked + f" write_prepare_us={n}", 1)["delivery_receipt"]
            self.assertEqual(observed["write_prepare_us"], n)
            self.assertNotIn("write_call_us", observed)
        for bad in (blocked + timing, line + " write_call_us=1", line + " write_prepare_us=1",
                    line + timing.replace(" write_call_us=97307", ""), event + facts + timing,
                    line + timing.replace("4428", "-1"), line + timing.replace("97307", "60000001"),
                    line + timing.replace("56701", "draft"), line + timing + " write_finish_us=2",
                    line + timing + " write_text=unknown"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_ax_depth_is_optional_bounded_and_keeps_legacy_receipts_readable(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                   stage="delivery", result="failed")
        failure = (" delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=0"
                   " delivery_error=protection_unknown rejection_stage=capture rejection_role=editor"
                   " rejection_reason=protection_missing ax_operation=capture_focus ax_code=-25204"
                   " focus_refetches=0 final_transport=unknown")
        legacy = failure.replace("protection_unknown", "secure_input").replace("protection_missing", "secure_input")
        old = parse_trace_line(base + legacy, 1)["delivery_receipt"]
        self.assertEqual(old["rejection_reason"], "secure_input")
        self.assertNotIn("ax_depth", old)
        new = parse_trace_line(base + failure + " ax_depth=512", 1)["delivery_receipt"]
        self.assertEqual(new["ax_depth"], 512)
        for value in ("-1", "513", "private"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                parse_trace_line(base + failure + " ax_depth=" + value, 1)

    def test_new_rejection_reasons_are_allowed_and_private_codes_rejected(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                   stage="delivery", result="failed")
        prefix = (" delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=0"
                  " delivery_error=protection_unknown rejection_stage=revalidate rejection_role=editor")
        reasons = ("secure_event", "secure_field", "protected_content", "protection_missing", "protection_invalid",
                   "path_cycle", "path_invalid", "path_limit")
        for reason in reasons:
            line = base + prefix + " rejection_reason=" + reason
            self.assertEqual(parse_trace_line(line, 1)["delivery_receipt"]["rejection_reason"], reason)
        with self.assertRaisesRegex(ValueError, "invalid output rejection codes"):
            parse_trace_line(base + prefix + " rejection_reason=private_text", 1)

    def test_direct_final_reports_expiry_and_post_without_exposing_free_text(self):
        base = row("2026-11-28T10:00:04Z", session=8, event="dictation_output_delivery",
                   stage="delivery", result="failed")
        failure = (" delivery_status=blocked_before_send delivery_attempted=1 clipboard_handled=1"
                   " delivery_error=deadline_exceeded rejection_stage=post rejection_role=container"
                   " rejection_reason=expired")
        transport = " ax_operation=pid_paste ax_code=0 focus_refetches=0 final_transport=pid_paste"
        detail = (" step=before_borrow first_ax_code=0 last_ax_code=0 remaining_ms=0 refetch_attempted=0"
                  " refetch_adopted=0 refetch_skip=expired sent=0 readback=none")
        line = base + failure + transport + detail
        result = self.inspect_rows([row("2026-11-28T10:00:01Z", press=1, session=8, event="press"), line])
        receipt = result["presses"][0]["delivery_receipts"][0]
        self.assertEqual(receipt["step"], "before_borrow")
        self.assertEqual(receipt["remaining_ms"], 0)
        for remaining in (250, 251, 570, 600):
            sample = line.replace("remaining_ms=0", f"remaining_ms={remaining}")
            self.assertEqual(parse_trace_line(sample, 1)["delivery_receipt"]["remaining_ms"], remaining)
        self.assertFalse(receipt["sent"])
        self.assertTrue(receipt["clipboard_handled"])
        with_depth = parse_trace_line(line + " ax_depth=12", 1)["delivery_receipt"]
        self.assertEqual(with_depth["ax_depth"], 12)
        first = parse_trace_line(line.replace("first_ax_code=0", "first_ax_code=-25202")
                                 + " first_ax_step=editable_root", 1)["delivery_receipt"]
        self.assertEqual(first["first_ax_step"], "editable_root")
        with self.assertRaises(ValueError):
            parse_trace_line(line + " first_ax_step=untrusted", 1)
        old = parse_trace_line(base + failure + transport.replace("ax_code=0", "ax_code=-25204"), 1)
        self.assertEqual(old["delivery_receipt"]["ax_code"], -25204)
        sent = (base.replace("result=failed", "result=sent_unverified")
                + " delivery_status=sent_unverified delivery_attempted=1 clipboard_handled=1"
                + " delivery_error=sent_unverified ax_stage=post ax_role=container ax_reason=unknown"
                + transport + " step=readback first_ax_code=0 last_ax_code=0 remaining_ms=52 refetch_attempted=0"
                + " refetch_adopted=0 refetch_skip=sent sent=1 readback=unverified")
        self.assertTrue(parse_trace_line(sent, 1)["delivery_receipt"]["sent"])
        for bad in (base + transport, base + failure + detail, line + " ax_stage=post",
                    base + failure.replace("rejection_", "ax_"), line.replace("refetch_adopted=0", "refetch_adopted=1"),
                    line.replace("refetch_attempted=0", "refetch_attempted=1"),
                    line.replace("step=before_borrow", "step=private_words"), line.replace(" sent=0", ""),
                    line.replace("remaining_ms=0", "remaining_ms=601"), line.replace("sent=0", "sent=2"),
                    line.replace("ax_code=0 ", "ax_code=private "), sent.replace("ax_role=container", "ax_role=private")):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                parse_trace_line(bad, 1)

    def test_legacy_hyphenated_delivery_result_remains_readable(self):
        record = parse_trace_line(
            row("2026-11-28T10:00:04Z", session=8, event="dictation_relay_delivery",
                result="available-to-copy"),
            1,
        )
        self.assertEqual(record["result"], "available_to_copy")

    def test_unrelated_legacy_schema_is_filtered_before_full_validation(self):
        result = self.inspect_rows([
            row("2026-12-03T08:17:36Z", pid=PID + 1, session=1,
                event="prompt_suppressed") + " discover_us=14",
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
        ])
        self.assertEqual(result["press_count"], 1)
        self.assertEqual(result["presses"][0]["accepted_session_id"], 8)

    def test_accepted_press_owns_its_terminal_and_during_press_does_not_steal_it(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", session=8, event="prepared"),
            row("2026-11-28T10:00:03Z", press=2, session=8, event="press_during_session"),
            row("2026-11-28T10:00:04Z", press=2, session=8, event="release"),
            row("2026-11-28T10:00:05Z", press=1, session=8, event="release"),
            row("2026-11-28T10:00:06Z", session=8, event="drained"),
        ])
        first, second = result["presses"]
        self.assertEqual((first["press_id"], first["accepted_session_id"], first["terminal"]), (1, 8, "drained"))
        self.assertEqual(second["press_id"], 2)
        self.assertIsNone(second["accepted_session_id"])
        self.assertEqual(second["session_field_reference_id"], 8)
        self.assertEqual(second["terminal"], "not_accepted")
        self.assertEqual(result["failure_count"], 0)

    def test_during_press_failure_does_not_receive_previous_session_terminal(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", session=8, event="prepared"),
            row("2026-11-28T10:00:03Z", press=2, event="audio_binding_unready", result="error"),
            row("2026-11-28T10:00:04Z", press=2, session=8, event="press_during_session"),
            row("2026-11-28T10:00:05Z", session=8, event="drained"),
        ])
        first, second = result["presses"]
        self.assertEqual(first["terminal"], "drained")
        self.assertEqual(second["press_id"], 2)
        self.assertIsNone(second["accepted_session_id"])
        self.assertEqual(second["session_field_reference_id"], 8)
        self.assertEqual(second["terminal"], "failed_before_session")
        self.assertIsNone(second["terminal_event"])
        self.assertEqual(second["failure_codes"][0]["event"], "audio_binding_unready")
        self.assertEqual(result["failure_count"], 1)

    def test_deferred_press_promotes_to_its_new_session_after_old_drain(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", session=8, event="prepared"),
            row("2026-11-28T10:00:03Z", press=2, session=8, event="press_deferred"),
            row("2026-11-28T10:00:04Z", session=8, event="drained"),
            row("2026-11-28T10:00:05Z", press=2, session=9, event="press_promoted"),
            row("2026-11-28T10:00:06Z", session=9, event="prepared"),
            row("2026-11-28T10:00:07Z", session=9, event="drained"),
        ])
        first, second = result["presses"]
        self.assertEqual((first["accepted_session_id"], first["terminal"]), (8, "drained"))
        self.assertEqual(second["press_event"], "press_deferred")
        self.assertEqual(second["session_field_reference_id"], 8)
        self.assertEqual(second["accepted_session_id"], 9)
        self.assertEqual(second["acceptance_event"], "press_promoted")
        self.assertEqual(second["terminal"], "drained")
        self.assertEqual(result["failure_count"], 0)
        self.assertEqual(result["unknown_count"], 0)

    def test_deferred_release_stays_unaccepted_when_old_drain_arrives(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", press=2, session=8, event="press_deferred"),
            row("2026-11-28T10:00:03Z", session=8, event="drained"),
            row("2026-11-28T10:00:04Z", press=2, session=8, event="press_deferred_released"),
        ])
        first, second = result["presses"]
        self.assertEqual(first["terminal"], "drained")
        self.assertEqual(second["session_field_reference_id"], 8)
        self.assertIsNone(second["accepted_session_id"])
        self.assertEqual(second["resolution_event"], "press_deferred_released")
        self.assertEqual(second["terminal"], "not_accepted")
        self.assertEqual(result["failure_count"], 0)

    def test_legacy_press_receipt_can_resolve_deferred_press(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=2, session=8, event="press_deferred"),
            row("2026-11-28T10:00:02Z", session=8, event="drained"),
            row("2026-11-28T10:00:03Z", press=2, session=9, event="press"),
            row("2026-11-28T10:00:04Z", session=9, event="prepared"),
            row("2026-11-28T10:00:05Z", session=9, event="drained"),
        ])
        pending = result["presses"][0]
        self.assertEqual(pending["accepted_session_id"], 9)
        self.assertEqual(pending["acceptance_event"], "press")
        self.assertEqual(pending["terminal"], "drained")

    def test_deferred_promotion_cannot_reuse_old_session_reference(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=2, session=8, event="press_deferred"),
            row("2026-11-28T10:00:02Z", press=2, session=8, event="press_promoted"),
            row("2026-11-28T10:00:03Z", session=8, event="drained"),
        ])
        pending = result["presses"][0]
        self.assertIsNone(pending["accepted_session_id"])
        self.assertEqual(pending["terminal"], "unknown")
        self.assertEqual(result["unmatched_lifecycle_event_count"], 1)
        self.assertEqual(result["unknown_count"], 1)

    def test_deferred_pending_without_promotion_or_release_is_unknown(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", press=2, session=8, event="press_deferred"),
            row("2026-11-28T10:00:03Z", session=8, event="drained"),
        ])
        first, second = result["presses"]
        self.assertEqual(first["terminal"], "drained")
        self.assertIsNone(second["accepted_session_id"])
        self.assertEqual(second["terminal"], "unknown")
        self.assertEqual(result["unknown_count"], 1)

    def test_pending_error_without_final_receipt_stays_unknown(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=2, session=8, event="press_deferred"),
            row("2026-11-28T10:00:02Z", press=2, event="route_preflight_rejected", result="error"),
        ])
        pending = result["presses"][0]
        self.assertEqual(pending["terminal"], "unknown")
        self.assertEqual(pending["failure_codes"][0]["event"], "route_preflight_rejected")
        self.assertEqual(result["failure_count"], 0)
        self.assertEqual(result["unknown_count"], 1)

    def test_deferred_cancel_with_error_is_one_pre_session_failure(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=2, event="press_deferred"),
            row("2026-11-28T10:00:02Z", press=2, event="press_deferred_cancelled",
                stage="action_preflight", result="error"),
        ])
        pending = result["presses"][0]
        self.assertIsNone(pending["accepted_session_id"])
        self.assertEqual(pending["resolution_event"], "press_deferred_cancelled")
        self.assertEqual(pending["terminal"], "failed_before_session")
        self.assertEqual(result["failure_count"], 1)

    def test_missing_terminal_is_unknown_even_after_prepared(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=3, session=9, event="press"),
            row("2026-11-28T10:00:02Z", session=9, event="prepared"),
        ])
        self.assertEqual(result["presses"][0]["prepared_count"], 1)
        self.assertEqual(result["presses"][0]["terminal"], "unknown")
        self.assertEqual(result["unknown_count"], 1)
        self.assertEqual(result["diagnostic_state"], "unknown")

    def test_session_failure_and_pre_session_failure_count_once_per_press(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=13, session=11, event="press"),
            row("2026-11-28T10:00:02Z", session=11, event="prepared"),
            row("2026-11-28T10:00:03Z", session=11, event="failed", stage="sink_write", result="target_stopped"),
            row("2026-11-28T10:00:04Z", press=13, event="release"),
            row("2026-11-28T10:00:05Z", press=14, event="audio_binding_unready", result="error"),
            row("2026-11-28T10:00:06Z", press=14, event="press_without_session"),
            row("2026-11-28T10:00:07Z", press=14, event="release"),
        ])
        self.assertEqual([item["terminal"] for item in result["presses"]], ["failed", "failed_before_session"])
        self.assertEqual(result["failure_count"], 2)
        self.assertEqual(result["diagnostic_state"], "failure")
        self.assertEqual(result["presses"][0]["failure_codes"][0]["stage"], "sink_write")
        self.assertEqual(result["presses"][1]["failure_codes"][0]["event"], "audio_binding_unready")

    def test_pid_and_time_filter_keep_reopened_generation_separate(self):
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", generation=1, press=1, session=1, event="press"),
            row("2026-11-28T10:00:02Z", generation=1, session=1, event="drained"),
            row("2026-11-28T10:00:11Z", generation=2, press=1, session=1, event="press"),
            row("2026-11-28T10:00:12Z", generation=2, session=1, event="failed", stage="sink_drain", result="error"),
            row("2026-11-28T10:00:11Z", pid=PID + 1, generation=2, press=2, session=2, event="press"),
        ], start="2026-11-28T10:00:10Z", end="2026-11-28T10:00:20Z")
        self.assertEqual(len(result["presses"]), 1)
        self.assertEqual((result["presses"][0]["generation"], result["presses"][0]["terminal"]), (2, "failed"))

    def test_existing_voice_report_parser_stays_unlinked_without_process_identity(self):
        with tempfile.TemporaryDirectory() as directory:
            report_path = Path(directory) / "voice.json"
            report_path.write_text(json.dumps(valid_voice_report()))
            result = self.inspect_rows([
                row("2026-11-28T10:00:01Z", generation=2, press=5, session=1, event="press"),
                row("2026-11-28T10:00:02Z", generation=2, session=1, event="drained"),
            ], voice_report_path=report_path)
            self.assertNotIn("voice_io", result["presses"][0])
            context = result["voice_report_context"]
            self.assertEqual(context["local_delivery"], "complete")
            self.assertFalse(context["linked_to_per_press"])
            self.assertIn("no PID", context["reason"])
            self.assertEqual(len(context["sha256"]), 64)

    def test_unknown_trace_fields_are_rejected_without_echoing_values(self):
        line = row("2026-11-28T10:00:01Z") + " transcript=private_words"
        with self.assertRaisesRegex(ValueError, "unexpected fixed-field shape") as caught:
            parse_trace_line(line, 1)
        self.assertNotIn("private", str(caught.exception))

    def test_old_eight_field_trace_remains_compatible(self):
        parsed = parse_trace_line(row("2026-11-28T10:00:01Z", press=1, session=8, event="press"), 1)
        self.assertIsNone(parsed["end_policy"])

    def test_new_ninth_field_accepts_only_known_end_policies(self):
        for policy in ("release_edge", "release_after_drain", "toggle", "audio_only"):
            with self.subTest(policy=policy):
                parsed = parse_trace_line(
                    row("2026-11-28T10:00:01Z", press=1, session=8, event="press") +
                    f" end_policy={policy}", 1)
                self.assertEqual(parsed["end_policy"], policy)
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press") +
            " end_policy=release_after_drain",
            row("2026-11-28T10:00:02Z", session=8, event="drained"),
        ])
        self.assertEqual(result["presses"][0]["end_policy"], "release_after_drain")
        with self.assertRaisesRegex(ValueError, "invalid end policy"):
            parse_trace_line(row("2026-11-28T10:00:01Z", event="press") + " end_policy=unknown", 1)
        with self.assertRaisesRegex(ValueError, "end policy on non-acceptance"):
            parse_trace_line(row("2026-11-28T10:00:01Z", event="release") + " end_policy=toggle", 1)
        with self.assertRaisesRegex(ValueError, "end policy on non-acceptance"):
            parse_trace_line(row("2026-11-28T10:00:01Z", event="press") + " end_policy=toggle", 1)

    def test_pcm_receipt_is_fixed_numeric_and_attaches_to_unique_accepted_terminal(self):
        fields = pcm_fields(source=123, sink=123)
        parsed = parse_trace_line(
            row("2026-11-28T10:00:02Z", session=8, event="drained") + fields, 1)
        self.assertEqual(parsed["pcm_receipt"], {
            "sample_rate_hz": 16000,
            "source_read_samples": 123,
            "source_eof": True,
            "sink_accepted_samples": 123,
            "cutoff": False,
        })
        result = self.inspect_rows([
            row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
            row("2026-11-28T10:00:02Z", session=8, event="drained") + fields,
        ])
        self.assertEqual(result["presses"][0]["pcm_receipt"]["source_read_samples"], 123)
        self.assertEqual(result["presses"][0]["pcm_receipt"]["sink_accepted_samples"], 123)

    def test_failed_pcm_receipt_is_lower_bound_and_requires_cutoff(self):
        parsed = parse_trace_line(
            row("2026-11-28T10:00:02Z", session=8, event="failed", stage="sink_write", result="error") +
            pcm_fields(source=320, eof=0, sink=160, cutoff=1), 1)
        self.assertEqual(parsed["pcm_receipt"]["source_read_samples"], 320)
        self.assertEqual(parsed["pcm_receipt"]["sink_accepted_samples"], 160)
        self.assertTrue(parsed["pcm_receipt"]["cutoff"])
        with self.assertRaisesRegex(ValueError, "failed PCM receipt lacks cutoff"):
            parse_trace_line(
                row("2026-11-28T10:00:02Z", session=8, event="failed") +
                pcm_fields(source=320, eof=0, sink=160, cutoff=0), 1)

    def test_pcm_receipt_rejects_partial_shape_and_nonterminal_attachment(self):
        with self.assertRaisesRegex(ValueError, "invalid PCM receipt field shape"):
            parse_trace_line(row("2026-11-28T10:00:02Z", session=8, event="drained") +
                             " pcm_rate_hz=16000", 1)
        with self.assertRaisesRegex(ValueError, "PCM receipt on non-terminal event"):
            parse_trace_line(row("2026-11-28T10:00:02Z", press=1, session=8, event="press") +
                             pcm_fields(), 1)

    def test_cli_requires_explicit_process_and_time_scope_and_emits_no_payload(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "audio-session.log"
            path.write_text("\n".join([
                row("2026-11-28T10:00:01Z", press=1, session=8, event="press"),
                row("2026-11-28T10:00:02Z", session=8, event="drained"),
            ]) + "\n")
            value = valid_voice_report()
            value["unrelated_text"] = "private dictated words"
            report_path = Path(directory) / "voice.json"
            report_path.write_text(json.dumps(value))
            command = [sys.executable, str(SCRIPT), "--trace", str(path), "--pid", str(PID),
                       "--start", "2026-11-28T10:00:00Z", "--end", "2026-11-28T10:01:00Z",
                       "--voice-report", str(report_path)]
            good = subprocess.run(command, capture_output=True, text=True)
            self.assertEqual(good.returncode, 0, good.stderr)
            self.assertNotIn(value["unrelated_text"], good.stdout)
            self.assertIn('"terminal": "drained"', good.stdout)
            missing_scope = subprocess.run([sys.executable, str(SCRIPT), "--trace", str(path), "--pid", str(PID)],
                                           capture_output=True, text=True)
            self.assertEqual(missing_scope.returncode, 2)


if __name__ == "__main__":
    unittest.main()
