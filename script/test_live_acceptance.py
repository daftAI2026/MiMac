#!/usr/bin/env python3
# [INPUT] Mock fixed bundles, permission snapshots and run reports.
# [OUTPUT] Acceptance preflight, source coverage, ownership and cleanup regressions.
# [POS] Live voice acceptance runner tests.
import unittest
from unittest.mock import patch
from pathlib import Path
import contextlib
import copy
from datetime import datetime, timedelta, timezone
import io
import json
import os
import subprocess
import plistlib
import signal
import tempfile
import live_acceptance
from dev_bundle_path import legacy_development_bundle_path

from live_acceptance import assess, check_fixture, route_ready, validate_audio_target, finish, assess_source_diagnostic
from test_inspect_voice_report import report


class LocalDeliveryTests(unittest.TestCase):
    def test_local_readiness_probes_verified_bundle_and_model_root_together(self):
        bundle = Path("/isolated/MiMac Dev.app")
        root = Path("/isolated/asr-plugins")
        with patch.object(live_acceptance, "run", return_value="qwen3-asr-0-6b\n") as run:
            self.assertEqual(live_acceptance.fixed_dev_local_model("go", root, bundle), "qwen3-asr-0-6b")
        self.assertEqual(run.call_args.args[-3:], ("./script/fixtures/local-ready", root,
                                                  bundle / "Contents/Resources"))

    def test_readiness_requires_new_focus_query_after_mapping_probe(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "timeline.jsonl"
            def publish(started, **extra):
                row = {"time": 10, "field_query_start_monotonic_ns": started, **extra}
                path.write_text(json.dumps(row) + "\n")
            publish(19)
            with patch.object(live_acceptance.time, "time", return_value=10.1), \
                    patch.object(live_acceptance.time, "sleep", side_effect=lambda _: publish(21)):
                self.assertEqual(live_acceptance.latest_field_observation(path, 20)["field_query_start_monotonic_ns"], 21)
                publish(22, error="fixture lost")
                with self.assertRaisesRegex(RuntimeError, "stale or failed"):
                    live_acceptance.latest_field_observation(path, 20)

    def test_prior_ready_log_cannot_replace_current_mapping_state(self):
        button = {"role": "AXButton", "title": "停用遥控器", "enabled": True}
        label = {"role": "AXStaticText", "value": "已启用"}
        good = {"pid": 23, "status": "ok", "nodes": [button, label]}
        live_acceptance.check_idle_mapping(good, 23)
        for wrong in (dict(good, pid=24), dict(good, status="partial"),
                      dict(good, nodes=[button, dict(label, value="正在连接")]),
                      dict(good, nodes=[dict(button, title="启用遥控器"), label]),
                      dict(good, nodes=[dict(button, enabled=False), label]),
                      dict(good, nodes=[{"role": "AXButton", "title": "停用遥控器"}, label]),
                      dict(good, nodes=[button, button, label])):
            with self.assertRaises(RuntimeError):
                live_acceptance.check_idle_mapping(wrong, 23)

    def test_local_requires_this_remote_worker_delivery_and_model_history(self):
        voice = report()
        trace = [{"generation": 2, "session": 1, "event": event, "press": press}
                 for event, press in (("press", 8), ("release", 8), ("drained", 0), ("dictation_output_delivery", 0))]
        trace[2]["pcm_receipt"] = {"source_read_samples": 480, "sink_accepted_samples": 480,
                                  "source_eof": True, "cutoff": False, "worker_request_issued": True,
                                  "worker_exit_reason": "none", "localasr_audio_stats_samples": 480,
                                  "digital_zero_skips": 0, "nonzero_pcm": True}
        trace[3]["delivery_receipt"] = {"status": "confirmed_inserted", "sent": True}
        history = [{"tool_id": "voice-local-asr", "transcript_source": "provider",
                    "transcript_plugin_id": "localasr/test", "transcript": "新句"}]

        def passed(rows, records=history):
            return all(live_acceptance.local_delivery_checks(voice, rows, records, "test", "新句").values())

        self.assertTrue(passed(trace))
        # A complete queue and an exact transcript cannot certify the source rate.
        self.assertNotIn("remote_audio_not_sparse",
                         live_acceptance.local_delivery_checks(voice, trace, history, "test", "新句"))
        for sparse in (True, False):
            other = copy.deepcopy(trace)
            other[2]["pcm_receipt"]["ble_sparse"] = sparse
            checks = live_acceptance.local_delivery_checks(voice, other, history, "test", "新句")
            self.assertEqual(checks.get("remote_audio_not_sparse"), not sparse)
            self.assertTrue(checks["local_worker"] and checks["single_confirmed_delivery"] and checks["local_history"])
            self.assertEqual(passed(other), not sparse)
        for key, value in (("nonzero_pcm", False), ("localasr_audio_stats_samples", 0), ("localasr_audio_stats_samples", 1), ("digital_zero_skips", 1)):
            other = copy.deepcopy(trace)
            other[2]["pcm_receipt"][key] = value
            self.assertFalse(passed(other))
            del other[2]["pcm_receipt"][key]
            self.assertFalse(passed(other))

        def native(shortcuts):
            return all(live_acceptance.local_delivery_checks(voice, trace, history, "test", "新句", shortcuts).values())

        self.assertFalse(native(1))
        trace[-1]["delivery_receipt"].update(status="sent_unverified", final_transport="pid_paste")
        self.assertTrue(native(1))
        self.assertFalse(native(0))
        self.assertFalse(native(2))
        self.assertFalse(passed(trace + trace[-1:]))
        self.assertFalse(passed(trace, []))
        self.assertFalse(passed(trace, [dict(history[0], transcript="旧句")]))
        self.assertFalse(passed(trace, [dict(history[0], transcript_plugin_id="localasr/other")]))
        for index, change in [(0, {"input_device": "keyboard"}), (1, {"press": 10}), (3, {"generation": 3}),
                              (2, {"pcm_receipt": dict(trace[2]["pcm_receipt"], worker_request_issued=False)}),
                              (2, {"pcm_receipt": dict(trace[2]["pcm_receipt"], source_eof=False)}),
                              (3, {"delivery_receipt": {"status": "blocked_before_send", "sent": False}})]:
            other = copy.deepcopy(trace)
            other[index].update(change)
            self.assertFalse(passed(other))

    def test_paste_field_requires_single_sent_unverified_pid_paste_without_rejection(self):
        voice = report()
        trace = [{"generation": 2, "session": 1, "event": event, "press": press}
                 for event, press in (("press", 8), ("release", 8), ("drained", 0), ("dictation_output_delivery", 0))]
        trace[2]["pcm_receipt"] = {"source_read_samples": 480, "sink_accepted_samples": 480,
                                  "source_eof": True, "cutoff": False, "worker_request_issued": True,
                                  "worker_exit_reason": "none", "localasr_audio_stats_samples": 480,
                                  "digital_zero_skips": 0, "nonzero_pcm": True}
        trace[3]["delivery_receipt"] = {
            "status": "sent_unverified", "sent": True, "final_transport": "pid_paste",
            "ax_stage": "post", "ax_role": "editor", "ax_reason": "unknown",
        }
        history = [{"tool_id": "voice-local-asr", "transcript_source": "provider",
                    "transcript_plugin_id": "localasr/test", "transcript": "新句"}]

        checks = live_acceptance.local_delivery_checks(voice, trace, history, "test", "新句", 1)
        self.assertTrue(all(checks.values()))
        self.assertTrue(checks["single_sent_unverified_paste"])
        self.assertNotIn("single_confirmed_delivery", checks)

        for changes, shortcuts in (
            ({"status": "confirmed_inserted"}, 1),
            ({"sent": False}, 1),
            ({"final_transport": "unicode_event"}, 1),
            ({"rejection_stage": "post"}, 1),
            ({}, 0),
            ({}, 2),
        ):
            with self.subTest(changes=changes, shortcuts=shortcuts):
                other = copy.deepcopy(trace)
                other[3]["delivery_receipt"].update(changes)
                result = live_acceptance.local_delivery_checks(voice, other, history, "test", "新句", shortcuts)
                self.assertFalse(all(result.values()))

        two_sessions = copy.deepcopy(voice)
        two_sessions["io"]["sessions"].append(copy.deepcopy(two_sessions["io"]["sessions"][0]))
        multi = live_acceptance.local_delivery_checks(two_sessions, trace, history, "test", "新句", 1)
        self.assertFalse(multi["native_paste"])

    def test_local_history_and_trace_are_capped_at_saved_cleanup_boundary(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            data = root / "Library/Application Support/MiMac Dev"
            history_root = data / "DictationHistory"
            first = history_root / "first"
            later = history_root / "later"
            first.mkdir(parents=True)
            later.mkdir()
            now = datetime.now(timezone.utc)
            start = now - timedelta(seconds=20)
            cutoff = now - timedelta(seconds=3)
            in_scope = {"started_at": (start + timedelta(seconds=1)).isoformat(),
                        "ended_at": (start + timedelta(seconds=2)).isoformat(),
                        "tool_id": "voice-local-asr", "transcript_source": "provider",
                        "transcript_plugin_id": "localasr/test", "transcript": "新句"}
            after_cutoff = {**in_scope, "started_at": (now - timedelta(seconds=1)).isoformat(),
                            "transcript": "后续按压"}
            (first / "record.json").write_text(json.dumps({"record": in_scope}))
            stamp = (cutoff - timedelta(seconds=1)).timestamp()
            os.utime(first / "record.json", (stamp, stamp))
            (later / "record.json").write_text(json.dumps({"record": after_cutoff}))

            voice = report()
            trace = [{"generation": 2, "session": 1, "event": event, "press": press}
                     for event, press in (("press", 8), ("release", 8), ("drained", 0), ("dictation_output_delivery", 0))]
            trace[2]["pcm_receipt"] = {"source_read_samples": 480, "sink_accepted_samples": 480,
                                      "source_eof": True, "cutoff": False, "worker_request_issued": True,
                                      "worker_exit_reason": "none", "localasr_audio_stats_samples": 480,
                                      "digital_zero_skips": 0, "nonzero_pcm": True}
            trace[3]["delivery_receipt"] = {"status": "confirmed_inserted", "sent": True}
            state = {"app_pid": 23, "local_start": start.isoformat(), "local_end": cutoff.isoformat(),
                     "local_model": "test", "baseline_text": "前缀", "direct_input_source": "local.source"}
            timeline = [
                {"time": (start + timedelta(seconds=2)).timestamp(),
                 "field": {"input_source_id": "local.source"}},
                {"time": (cutoff + timedelta(seconds=1)).timestamp(),
                 "field": {"input_source_id": "after.cleanup.source"}},
            ]
            with patch.object(live_acceptance.Path, "home", return_value=root), \
                    patch.object(live_acceptance, "read_trace", return_value=trace) as read_trace, \
                    patch.object(live_acceptance, "attach_recognition_metrics") as attach_metrics:
                checks = live_acceptance.assess_local_delivery(state, voice, {"text": "前缀新句"}, timeline)

            audio_log = data / "audio-session.log"
            metrics_log = data / "audio-session-metrics.log"
            read_trace.assert_called_once_with(audio_log, 23, start, cutoff)
            attach_metrics.assert_called_once_with(trace, metrics_log, 23, start, cutoff)
            self.assertTrue(checks["local_history"])
            self.assertTrue(checks["direct_input_source_unchanged"])
            for ended, written, accepted in ((now, stamp, False), (start, stamp, False),
                                             (start + timedelta(seconds=2), now.timestamp(), True)):
                record = dict(in_scope, ended_at=ended.isoformat())
                (first / "record.json").write_text(json.dumps({"record": record}))
                os.utime(first / "record.json", (written, written))
                with patch.object(live_acceptance.Path, "home", return_value=root), \
                        patch.object(live_acceptance, "read_trace", return_value=trace), \
                        patch.object(live_acceptance, "attach_recognition_metrics"):
                    changed = live_acceptance.assess_local_delivery(state, voice, {"text": "前缀新句"}, timeline)
                self.assertIs(changed["local_history"], accepted)

    def test_paste_history_requires_this_records_own_unverified_receipt(self):
        with tempfile.TemporaryDirectory() as folder:
            directory = Path(folder) / "press-a"
            directory.mkdir()
            record = {"id": directory.name, "started_at": "2026-12-26T10:00:00Z"}
            path = directory / "outcome.json"
            match = live_acceptance.paste_history_matches
            self.assertFalse(match(directory, record))
            expected = dict(record, version=1, delivery="sent_unverified")
            for delta in ({"id": "press-b"}, {"version": 2}, {"started_at": "2026-12-26T10:01:00Z"},
                          {"delivery": "blocked_before_send"}, {"detail": "selection_changed"}, {}):
                path.write_text(json.dumps(dict(expected, **delta)))
                self.assertEqual(match(directory, record), not delta)
            path.unlink()
            target = Path(folder) / "old.json"
            target.write_text(json.dumps(expected))
            path.symlink_to(target)
            self.assertFalse(match(directory, record))

    def test_paste_field_plan_requires_one_explicit_sentence(self):
        live_acceptance.validate_paste_field_plan(["本轮预期"], True)
        for plan in ([], ["第一轮", "第二轮"]):
            with self.assertRaisesRegex(RuntimeError, "exactly one planned sentence"):
                live_acceptance.validate_paste_field_plan(plan, True)
        live_acceptance.validate_paste_field_plan(["第一轮", "第二轮"], False)

    def test_finish_persists_local_boundary_before_cleanup(self):
        with tempfile.TemporaryDirectory() as folder:
            directory = Path(folder)
            state = {"run": folder, "status": "READY", "app_pid": 11,
                     "app_executable": "/app/MiMac Dev", "local_start": datetime.now(timezone.utc).isoformat(),
                     "baseline_text": ""}
            alive = True
            observed_boundary = []

            def pids(_path):
                return [11] if alive else []

            def request_quit(_directory, _pid):
                self.assertTrue(alive)

            def stop(_directory, prepared, _errors):
                self.assertIn("local_end", prepared)
                observed_boundary.append(prepared["local_end"])
                return True

            def fake_read(path):
                if Path(path).name == "host.json":
                    return self.host
                if Path(path).name == "voice.json":
                    return self.voice
                return live_acceptance.read(path)

            def assess_local(prepared, _voice, _final, _timeline):
                self.assertEqual(prepared["local_end"], observed_boundary[0])
                return {"local_history": True}

            with patch("live_acceptance.managed_run", return_value=(directory, state)), \
                    patch("live_acceptance.stop_observer", side_effect=stop), \
                    patch("live_acceptance.exact_pids", side_effect=pids), \
                    patch("live_acceptance.request_quit_once", side_effect=request_quit), \
                    patch("live_acceptance.wait_for", side_effect=lambda check, *_args: check()), \
                    patch("live_acceptance.read", side_effect=fake_read), \
                    patch("live_acceptance.assess", return_value={"status": "NOT_PASSED", "checks": {}}), \
                    patch("live_acceptance.assess_local_delivery", side_effect=assess_local), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(finish(directory), 1)
                self.assertEqual(state["status"], "BLOCKED")
                first_boundary = state["local_end"]
                alive = False
                self.assertEqual(finish(directory), 1)

            self.assertEqual(state["status"], "FINISHED")
            self.assertEqual(observed_boundary, [first_boundary, first_boundary])
            self.assertEqual(state["local_end"], first_boundary)
            self.assertEqual(live_acceptance.read(directory / "state.json")["local_end"], first_boundary)


class InstalledBetaTests(unittest.TestCase):
    def test_release_manifest_binds_installed_files_and_native_libraries(self):
        with tempfile.TemporaryDirectory() as root:
            bundle = Path(root) / "MiMac.app"
            contents = bundle / "Contents"
            for directory in ["MacOS", "Resources"]:
                (contents / directory).mkdir(parents=True)
            (contents / "MacOS/MiMac").write_bytes(b"frozen executable")
            (contents / "Resources/libMiMacSettings.dylib").write_bytes(b"frozen library")
            (contents / "Info.plist").write_bytes(plistlib.dumps({
                "CFBundleIdentifier": "dev.mimac.app", "CFBundleExecutable": "MiMac",
                "CFBundleShortVersionString": "2026.11.18", "CFBundleVersion": "47",
            }))
            path = Path(root) / "release.json"
            manifest = {"source": {"revision": "test"}, "binary": {"revision": "test"},
                        "version": "2026.11.18", "build_number": "47", "native_libraries": 1,
                        "sha256": {str(p.relative_to(contents)): live_acceptance.digest(p)
                                   for p in contents.rglob("*") if p.is_file()}}
            path.write_text(json.dumps(manifest))
            with patch.object(live_acceptance, "run") as run:
                self.assertEqual(live_acceptance.verify_installed_beta(path, bundle), manifest)
                run.assert_called_once_with("/usr/bin/codesign", "--verify", "--deep", "--strict", bundle, stderr=live_acceptance.subprocess.STDOUT)
                offline = contents / "Resources/OfflineASR/lib/libonnxruntime.dylib"
                offline.parent.mkdir(parents=True)
                offline.write_bytes(b"frozen offline library")
                with self.assertRaisesRegex(RuntimeError, "offline ASR runtime differs"):
                    live_acceptance.verify_installed_beta(path, bundle)
                manifest["sha256"][str(offline.relative_to(contents))] = live_acceptance.digest(offline)
                path.write_text(json.dumps(manifest))
                self.assertEqual(live_acceptance.verify_installed_beta(path, bundle), manifest)
                (contents / "MacOS/MiMac").write_bytes(b"another build")
                with self.assertRaisesRegex(RuntimeError, "MacOS/MiMac"):
                    live_acceptance.verify_installed_beta(path, bundle)
                (contents / "Resources/extra.dylib").touch()
                with self.assertRaisesRegex(RuntimeError, "native libraries differ"):
                    live_acceptance.verify_installed_beta(path, bundle)


class FixedDevTests(unittest.TestCase):
    def test_receipt_pins_checkout_and_payloads(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            with patch.object(live_acceptance, "ROOT", root):
                bundle = live_acceptance.fixed_dev_bundle("arm64")
                bundle.mkdir(parents=True)
                path = root / "receipt.json"
                receipt = {"arch": "arm64", "bundle": str(bundle), "sha256": {"MacOS/MiMac Dev": "known"}}
                path.write_text(json.dumps(receipt))
                with patch.object(live_acceptance, "verify", return_value=receipt) as verify:
                    self.assertEqual(live_acceptance.verify_fixed_dev(path), (bundle, "arm64"))
                    verify.assert_called_once_with(bundle, "arm64", development=True, require_audio_installer=True)
                with patch.object(live_acceptance, "verify", return_value={"sha256": {}}):
                    with self.assertRaisesRegex(RuntimeError, "differs from the verified receipt"):
                        live_acceptance.verify_fixed_dev(path)
                receipt["bundle"] = str(root / "other/MiMac Dev.app")
                path.write_text(json.dumps(receipt))
                with self.assertRaisesRegex(RuntimeError, "checkout's canonical bundle"):
                    live_acceptance.verify_fixed_dev(path)

    def test_receipt_pins_stable_cache_bundle_for_protected_checkout(self):
        with tempfile.TemporaryDirectory() as temporary:
            home = Path(temporary).resolve()
            root = home / "Desktop" / "source"
            with patch.object(live_acceptance.Path, "home", return_value=home), \
                    patch.object(live_acceptance, "ROOT", root):
                bundle = live_acceptance.fixed_dev_bundle("arm64")
                bundle.mkdir(parents=True)
                receipt = {"arch": "arm64", "bundle": str(bundle), "sha256": {"MacOS/MiMac Dev": "known"}}
                receipt_path = home / "receipt.json"
                receipt_path.write_text(json.dumps(receipt))
                with patch.object(live_acceptance, "verify", return_value=receipt) as verify:
                    self.assertEqual(live_acceptance.verify_fixed_dev(receipt_path), (bundle, "arm64"))
                    verify.assert_called_once_with(bundle, "arm64", development=True, require_audio_installer=True)
                with patch.object(live_acceptance, "verify", return_value={"sha256": {"MacOS/MiMac Dev": "different-bytes"}}):
                    with self.assertRaisesRegex(RuntimeError, "differs from the verified receipt"):
                        live_acceptance.verify_fixed_dev(receipt_path)

    def test_pre_migration_receipt_can_verify_byte_identical_cache_bundle(self):
        with tempfile.TemporaryDirectory() as temporary:
            home = Path(temporary).resolve()
            root = home / "Desktop" / "source"
            with patch.object(live_acceptance.Path, "home", return_value=home), \
                    patch.object(live_acceptance, "ROOT", root):
                bundle = live_acceptance.fixed_dev_bundle("arm64")
                bundle.mkdir(parents=True)
                old_path = legacy_development_bundle_path(root, "arm64")
                receipt = {"arch": "arm64", "bundle": str(old_path), "sha256": {"MacOS/MiMac Dev": "same-bytes"}}
                receipt_path = home / "receipt.json"
                receipt_path.write_text(json.dumps(receipt))
                with patch.object(live_acceptance, "verify", return_value=receipt) as verify:
                    self.assertEqual(live_acceptance.verify_fixed_dev(receipt_path), (bundle, "arm64"))
                    verify.assert_called_once_with(bundle, "arm64", development=True, require_audio_installer=True)


class AcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.voice = report()
        self.voice["io"]["sessions"][0].update(first_started_at="2026-11-06T10:00:00+00:00", last_finished_at="2026-11-06T10:00:02+00:00")
        self.host = {"normal_exit": True, "core": {"pressed": 0}}
        self.source = "com.bytedance.inputmethod.doubaoime.pinyin"
        self.field = {"pid": 42, "window_title": "MiMac 语音验收", "focused": True, "app_active": True, "frontmost_pid": 42, "has_marked_text": False, "action_ready": True, "input_source_id": self.source}
        self.target = {"reported_pid": 99, "bundle_id": self.source.removesuffix(".pinyin"), "running_input_status": 0, "running_input": 1, "input_devices": [{"uid": "dev.mimac.audio.compat.v1"}]}
        self.timeline = [{"time": 1793959200 + i / 5, "field": self.field, "target": self.target} for i in range(11)]

    def result(self, final="前文新增"):
        return assess(self.host, self.voice, "前文", final, self.timeline, self.source)

    def test_complete_evidence_passes(self):
        self.assertEqual(self.result()["status"], "PASS")

    def test_key_window_loss_between_focused_samples_fails_the_affected_session(self):
        start = self.timeline[0]["time"]
        for row in self.timeline[1:]:
            row["field"] = {**self.field, "last_key_window_loss_time": start + 0.1}
        self.assertFalse(self.result()["checks"]["session_focus_evidence"])
        for row in self.timeline[1:]:
            row["field"]["last_key_window_loss_time"] = start - 1
        self.assertTrue(self.result()["checks"]["session_focus_evidence"])

    def test_planned_utterance_checks_the_whole_append_not_only_new_text(self):
        expected = "声音来自遥控器，最后是测试完成。"
        for text, passed in [
            ("声音来自遥控器 最后是测试完成", True),
            ("声音来自遥控器", False),
            ("最后是测试完成", False),
            ("声音来自最后是测试完成", False),
            ("声音来自遥控器最后是测试完成旧结果", False),
        ]:
            with self.subTest(text=text):
                result = assess(self.host, self.voice, "前文", "前文" + text,
                                self.timeline, self.source, expected_text=expected)
                self.assertEqual(result["checks"]["planned_text_complete"], passed)
                self.assertEqual(result["status"], "PASS" if passed else "NOT_PASSED")

    def test_expected_text_never_matches_the_existing_prefix(self):
        result = assess(self.host, self.voice, "原有内容", "原有内容新增",
                        self.timeline, self.source, expected_text="原有内容新增")
        self.assertFalse(result["checks"]["planned_text_complete"])

    def test_no_scripted_utterance_is_not_an_accuracy_pass(self):
        result = self.result()
        self.assertNotIn("planned_text_complete", result["checks"])
        self.assertEqual(result["utterance"]["status"], "NOT_REQUESTED")

    def test_no_text_does_not_pass_audio_delivery(self):
        self.assertTrue(self.result("前文")["checks"]["audio_delivery"])
        self.assertEqual(self.result("前文")["status"], "NOT_PASSED")

    def test_changed_prefix_does_not_count_as_append(self):
        self.assertFalse(self.result("其他内容")["checks"]["new_text"])

    def test_equal_counts_do_not_hide_unknown_acceptance(self):
        self.voice["io"]["sessions"][0]["sink_accepted_samples_known"] = False
        self.assertEqual(self.result()["status"], "NOT_PASSED")

    def test_focused_preflight_cannot_replace_session_coverage(self):
        self.timeline = [{**row, "time": row["time"] - 100} for row in self.timeline]
        self.assertFalse(self.result()["checks"]["session_focus_evidence"])

    def test_focus_change_and_input_source_change_fail(self):
        for key, value in [("focused", False), ("input_source_id", "other")]:
            with self.subTest(key=key):
                previous = self.field[key]
                self.field[key] = value
                self.assertEqual(self.result()["status"], "NOT_PASSED")
                self.field[key] = previous

    def test_wrong_audio_receiver_does_not_pass(self):
        self.target["input_devices"] = [{"uid": "other-input"}]
        self.assertFalse(self.result()["checks"]["target_route_evidence"])

    def test_one_text_result_cannot_pass_multiple_sessions(self):
        self.voice["io"]["sessions"].append({**self.voice["io"]["sessions"][0], "session": 2})
        self.assertFalse(self.result()["checks"]["single_planned_session"])
        self.assertEqual(self.result()["status"], "NOT_PASSED")

    def test_sparse_focus_points_do_not_prove_interval_coverage(self):
        self.timeline = self.timeline[5:6]
        self.assertFalse(self.result()["checks"]["session_focus_evidence"])

    def test_foreground_identity_must_match_fixture(self):
        self.field["frontmost_pid"] = 123
        self.assertFalse(self.result()["checks"]["session_focus_evidence"])

    def test_target_stream_is_independent_and_query_must_fit_session(self):
        focus = [{"time": row["time"], "field": row["field"]} for row in self.timeline]
        target = {"status": "ok", "query_start_time": 1793959200.5, "query_end_time": 1793959201.1, "target": self.target}
        result = assess(self.host, self.voice, "前文", "前文新增", focus, self.source, 42, [target])
        self.assertEqual(result["status"], "PASS")
        for changes in [{"query_start_time": 1793959199.9}, {"query_end_time": 1793959202.1}, {"error": "query failed"}]:
            with self.subTest(changes=changes):
                result = assess(self.host, self.voice, "前文", "前文新增", focus, self.source, 42, [{**target, **changes}])
                self.assertFalse(result["checks"]["target_route_evidence"])
                self.assertTrue(result["checks"]["session_focus_evidence"])

    def test_latest_target_error_or_stale_query_cannot_reuse_success(self):
        good = {"status": "ok", "query_start_time": 100, "query_end_time": 100.1, "target": self.target}
        self.assertEqual(live_acceptance.fresh_target([good], 100.2), self.target)
        slow = {**good, "query_end_time": 100.7}
        self.assertEqual(live_acceptance.fresh_target([slow], 100.8), self.target)
        for rows, now in [([], 100.2), ([good], 100.7), ([good, {"status": "error", "error": "failed", "query_start_time": 100.1, "query_end_time": 100.2}], 100.3)]:
            with self.subTest(rows=rows), self.assertRaises(RuntimeError):
                live_acceptance.fresh_target(rows, now)

    def test_status_rejects_a_stopped_observer_before_reading_fresh_samples(self):
        state = {"status": "READY", "app_pid": 11, "app_executable": "/app/MiMac", "fixture_pid": 42, "fixture_executable": "/fixture", "observer_pid": 15, "observer_schema": 2}
        with patch("live_acceptance.managed_run", return_value=(Path("/owned/run"), state)), patch("live_acceptance.exact_pids", side_effect=lambda path: [11] if path == "/app/MiMac" else [42]), patch("live_acceptance.observer_alive", return_value=False), self.assertRaisesRegex(RuntimeError, "observer is not running"):
            live_acceptance.status("/owned/run")

    def test_source_diagnostic_is_independent_of_primary_text(self):
        value = {"session_count": 1, "session_token_id": 1, "device_generation": 2, "source_eof": True, "source_close_succeeded": True, "complete_capture": True, "replay_started": True, "replay_completed": True, "replay_sample_count": 480, "secondary_text": "", "stats": {"ObservedSamples": 480, "RetainedSamples": 480, "OverflowSamples": 0}}
        self.assertTrue(assess_source_diagnostic(value, self.voice))
        self.assertFalse(self.result("前文")["checks"]["new_text"])
        for field, wrong in [("session_token_id", 2), ("replay_sample_count", 479), ("replay_completed", False), ("apple_sink_retained", True), ("errors", ["native failure"])]:
            with self.subTest(field=field):
                self.assertFalse(assess_source_diagnostic({**value, field: wrong}, self.voice))

    def test_current_connection_readiness_is_required(self):
        self.assertTrue(route_ready("audio route: ready=false error=<nil>\naudio route: ready=true error=<nil>"))
        self.assertFalse(route_ready("audio route: ready=true error=<nil>\naudio route: ready=false error=failed"))

    def test_new_fixture_cannot_freeze_input_from_setup(self):
        for text in (" ", "a", "试"):
            with self.subTest(text=text), patch.object(live_acceptance, "command", return_value={**self.field, "text": text}):
                with self.assertRaisesRegex(RuntimeError, "initially empty"):
                    live_acceptance.prepare_fixture("field", 42, self.source)

    def test_prepare_handshake_is_required(self):
        check_fixture(self.field, 42, self.source, prepared=True)
        for key, value in [("action_ready", False), ("pid", 43), ("focused", False), ("has_marked_text", True)]:
            candidate = {**self.field, key: value}
            with self.subTest(key=key), self.assertRaises(RuntimeError):
                check_fixture(candidate, 42, self.source, prepared=True)

    def test_newly_frontmost_fixture_waits_for_appkit_key_window(self):
        pending = {**self.field, "focused": False, "app_active": False, "action_ready": False}
        settled = {**self.field, "action_ready": None}
        with patch.object(live_acceptance, "command", side_effect=[pending, settled, self.field]) as rpc:
            self.assertEqual(live_acceptance.prepare_fixture("field", 42, self.source), self.field)
        self.assertEqual([c.args[1] for c in rpc.call_args_list], ["prepare", "snapshot", "prepare"])

    def test_fixture_settling_rejects_unrelated_process(self):
        pending = {**self.field, "focused": False, "app_active": False, "action_ready": False}
        with patch.object(live_acceptance, "command", side_effect=[pending, {**self.field, "pid": 43}]):
            with self.assertRaisesRegex(RuntimeError, "identity changed"):
                live_acceptance.prepare_fixture("field", 42, self.source)

    def test_target_identity_is_required_even_when_idle(self):
        idle = {**self.target, "running_input": 0, "input_devices": []}
        validate_audio_target(idle, 99, self.target["bundle_id"])
        with self.assertRaises(RuntimeError):
            validate_audio_target({**idle, "bundle_id": "another.app"}, 99, self.target["bundle_id"])

    def test_permission_snapshot_explains_exact_refusal(self):
        for text in ["需要输入监控权限", "需要辅助功能权限", "请允许蓝牙连接"]:
            with self.subTest(text=text), self.assertRaisesRegex(RuntimeError, text):
                live_acceptance.check_permission_snapshot({"status": "ok", "nodes": [{"role": "AXStaticText", "value": text}]})
        live_acceptance.check_permission_snapshot({"status": "ok", "nodes": [{"role": "AXStaticText", "value": "已启用"}]})
        with self.assertRaisesRegex(RuntimeError, "unverified"):
            live_acceptance.check_permission_snapshot({"status": "partial"})

    def test_native_permission_status_group_blocks_voice_preparation(self):
        snapshot = {"status": "ok", "nodes": [
            {"role": "AXGroup", "description": "需要输入监控权限"},
            {"role": "AXButton", "title": "启用遥控器"},
        ]}
        with self.assertRaisesRegex(RuntimeError, "需要输入监控权限"):
            live_acceptance.check_permission_snapshot(snapshot)

    def test_mapping_permission_gate_checks_before_enabling_remote(self):
        blocked = {"status": "ok", "pid": 42, "nodes": [
            {"role": "AXButton", "title": "打开设置"},
            {"role": "AXGroup", "description": "需要辅助功能权限"},
        ]}
        with tempfile.TemporaryDirectory() as directory, patch.object(
            live_acceptance, "run", return_value=json.dumps(blocked)
        ) as ax:
            evidence = Path(directory) / "permission-check.json"
            with self.assertRaisesRegex(RuntimeError, "需要辅助功能权限"):
                live_acceptance.enable_mapping_remote("probe", 42, evidence)
            ax.assert_called_once_with("probe", 42, "snapshot", timeout=8)
            self.assertEqual(json.loads(evidence.with_name("permission-check-before.json").read_text()), blocked)
            ready = {"status": "ok", "pid": 42, "nodes": [{"role": "AXButton", "title": "启用遥控器", "enabled": True}]}
            enabled = {"status": "ok", "pid": 42, "nodes": [{"role": "AXButton", "title": "停用遥控器"}]}
            ax.reset_mock()
            ax.side_effect = [json.dumps(ready), "{}", json.dumps(enabled)]
            live_acceptance.enable_mapping_remote("probe", 42, evidence)
            self.assertEqual([call.args[2] for call in ax.call_args_list], ["snapshot", "press", "snapshot"])
            ax.reset_mock()
            ax.side_effect = [json.dumps(enabled), json.dumps(enabled)]
            live_acceptance.enable_mapping_remote("probe", 42, evidence)
            self.assertEqual([call.args[2] for call in ax.call_args_list], ["snapshot", "snapshot"])
            ax.reset_mock()
            ax.side_effect = [json.dumps(ready), subprocess.CalledProcessError(1, "probe"), json.dumps(enabled)]
            live_acceptance.enable_mapping_remote("probe", 42, evidence)
            self.assertEqual([call.args[2] for call in ax.call_args_list], ["snapshot", "press", "snapshot"])


    def test_mapping_remote_waits_for_unique_enabled_control_after_sidebar_navigation(self):
        def snapshot(*nodes):
            return json.dumps({"status": "ok", "pid": 42, "nodes": nodes})

        tab = {"role": "AXRadioButton", "title": "按键映射", "enabled": True}
        ready = {"role": "AXButton", "title": "启用遥控器", "enabled": True}
        active = {"role": "AXButton", "title": "停用遥控器", "enabled": True}
        with tempfile.TemporaryDirectory() as directory, patch.object(live_acceptance, "run") as ax:
            evidence = Path(directory) / "permission-check.json"
            ax.side_effect = [snapshot(tab), "{}", snapshot(ready), "{}", snapshot(active)]
            live_acceptance.enable_mapping_remote("probe", 42, evidence)
            self.assertEqual([call.args[2:] for call in ax.call_args_list if call.args[2] == "press"], [
                ("press", "AXRadioButton", "按键映射"), ("press", "AXButton", "启用遥控器"),
            ])
            self.assertEqual(json.loads(evidence.read_text())["nodes"], [active])
            ax.reset_mock()
            ax.side_effect = [snapshot(ready, ready)]
            with self.assertRaisesRegex(RuntimeError, "ambiguous"):
                live_acceptance.enable_mapping_remote("probe", 42, evidence)
            ax.assert_called_once_with("probe", 42, "snapshot", timeout=8)

    def test_quit_marker_prevents_a_second_signal_after_interruption(self):
        # The signal may have been consumed even if the caller never saw a return.
        for interrupted in (False, True):
            with self.subTest(interrupted=interrupted), tempfile.TemporaryDirectory() as directory:
                marker = Path(directory) / "quit-request.json"

                def signal_after_marker(pid, sig):
                    self.assertEqual(live_acceptance.read(marker)["pid"], pid)
                    if interrupted:
                        raise InterruptedError

                with patch("live_acceptance.os.kill", side_effect=signal_after_marker) as kill:
                    with self.assertRaises(InterruptedError) if interrupted else contextlib.nullcontext():
                        live_acceptance.request_quit_once(directory, 11)
                    for retry in (11, 12, 11):
                        live_acceptance.request_quit_once(directory, retry)
                    kill.assert_called_once_with(11, signal.SIGTERM)
                    self.assertEqual(live_acceptance.read(marker)["pid"], 11)

    def test_finish_uses_one_cleanup_owner(self):
        state = {"run": "/owned/run", "status": "READY", "app_pid": 11, "app_executable": "/app/MiMac", "probe": "/probe"}
        alive = True
        def pids(path):
            return [11] if alive else []
        def quit_once(pid, sig):
            nonlocal alive
            self.assertEqual((pid, sig), (11, signal.SIGTERM))
            alive = False
        with patch("live_acceptance.managed_run", return_value=(Path("/owned/run"), state)), patch("live_acceptance.exact_pids", side_effect=pids), patch("live_acceptance.os.kill", side_effect=quit_once) as kill, patch("live_acceptance.run", return_value='{"nodes":[{"title":"停用遥控器"}]}') as action, patch("live_acceptance.read", side_effect=lambda path: self.host if Path(path).name == "host.json" else self.voice), patch("live_acceptance.write"), patch("live_acceptance.assess", return_value={"status": "PASS", "checks": {}}), contextlib.redirect_stdout(io.StringIO()):
            finish("/owned/run")
            kill.assert_called_once()
            action.assert_not_called()  # App quit owns cleanup; no overlapping AX stop.

    def test_finish_keeps_a_post_cleanup_snapshot_and_late_events(self):
        with tempfile.TemporaryDirectory() as folder:
            directory = Path(folder)
            field = directory / "field"
            field.mkdir()
            state = {"run": folder, "status": "READY", "app_pid": 11, "app_executable": "/app/MiMac", "fixture_pid": 42, "fixture_executable": "/fixture", "field": str(field), "baseline_text": "前文", "expected_text": "迟到"}
            alive = {"/app/MiMac": True, "/fixture": True}
            before = {"pid": 42, "text": "前文", "has_marked_text": False, "monotonic_ns": 100}
            late = {**before, "text": "前文迟到", "monotonic_ns": 200}
            def request(directory, pid):
                alive["/app/MiMac"] = False
                (field / "events.jsonl").write_text(live_acceptance.json.dumps({**late, "event": "text_did_change"}) + "\n")
            def command(folder, action):
                if action == "quit":
                    alive["/fixture"] = False
                    return None
                return before if alive["/app/MiMac"] else late
            def read(path):
                name = Path(path).name
                if name == "host.json": return self.host
                if name == "voice.json": return self.voice
                return live_acceptance.json.loads(Path(path).read_text())
            with patch("live_acceptance.managed_run", return_value=(directory, state)), patch("live_acceptance.exact_pids", side_effect=lambda path: ([11] if str(path) == "/app/MiMac" else [42]) if alive[str(path)] else []), patch("live_acceptance.request_quit_once", side_effect=request), patch("live_acceptance.command", side_effect=command) as rpc, patch("live_acceptance.read", side_effect=read), contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(finish(directory), 1)
            result = live_acceptance.json.loads((directory / "acceptance.json").read_text())
            self.assertFalse(result["checks"]["new_text"])
            self.assertFalse(result["checks"]["planned_text_complete"])
            self.assertEqual(result["utterance"]["expected"], "迟到")
            self.assertTrue(result["text_evidence"]["new_text_after_cleanup"])
            self.assertEqual(result["text_evidence"]["commits"]["after_boundary"][0]["text"], "前文迟到")
            self.assertEqual([call.args[1] for call in rpc.call_args_list], ["snapshot", "snapshot", "quit"])

    def test_pending_cleanup_retains_fixture_and_original_boundary_on_retry(self):
        with tempfile.TemporaryDirectory() as folder:
            directory = Path(folder)
            field = directory / "field"
            field.mkdir()
            state = {"run": folder, "status": "READY", "app_pid": 11, "app_executable": "/app/MiMac", "fixture_pid": 42, "fixture_executable": "/fixture", "field": str(field), "baseline_text": "前文"}
            alive = {"/app/MiMac": True, "/fixture": True}
            before = {"pid": 42, "text": "前文", "has_marked_text": False, "monotonic_ns": 100}
            late = {**before, "text": "前文迟到", "monotonic_ns": 200}
            snapshots = 0
            def command(folder, action):
                nonlocal snapshots
                if action == "quit":
                    alive["/fixture"] = False
                    return None
                snapshots += 1
                if snapshots == 1: return before
                (field / "events.jsonl").write_text(live_acceptance.json.dumps({**late, "event": "text_did_change"}) + "\n")
                return late
            def read(path):
                if Path(path).name == "host.json": return self.host
                if Path(path).name == "voice.json": return self.voice
                return live_acceptance.json.loads(Path(path).read_text())
            def bounded(check, seconds=12):
                value = check()
                if not value: raise RuntimeError("test cleanup still pending")
                return value
            with patch("live_acceptance.managed_run", return_value=(directory, state)), patch("live_acceptance.exact_pids", side_effect=lambda path: ([11] if str(path) == "/app/MiMac" else [42]) if alive[str(path)] else []), patch("live_acceptance.os.kill") as kill, patch("live_acceptance.command", side_effect=command) as rpc, patch("live_acceptance.read", side_effect=read), patch("live_acceptance.wait_for", side_effect=bounded), contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(finish(directory), 1)
                self.assertEqual(state["status"], "BLOCKED")
                self.assertTrue(alive["/fixture"])
                self.assertNotIn("quit", [call.args[1] for call in rpc.call_args_list])
                alive["/app/MiMac"] = False  # A native Quit completes outside the signal path.
                self.assertEqual(finish(directory), 1)
                kill.assert_called_once_with(11, signal.SIGTERM)
            result = live_acceptance.json.loads((directory / "acceptance.json").read_text())
            self.assertEqual(state["status"], "FINISHED")
            self.assertEqual(result["text_evidence"]["before_cleanup"]["text"], "前文")
            self.assertFalse(result["checks"]["new_text"])
            self.assertTrue(result["text_evidence"]["new_text_after_cleanup"])

    def test_stuck_observer_blocks_before_fixture_rpc_and_saves_result(self):
        with tempfile.TemporaryDirectory() as folder:
            directory = Path(folder)
            state = {"run": folder, "status": "READY", "observer_pid": 15, "app_pid": 11, "app_executable": "/app/MiMac", "fixture_pid": 42, "fixture_executable": "/fixture"}
            process = live_acceptance.subprocess.CompletedProcess([], 0, stdout="python live_acceptance.py observe " + folder)
            with patch("live_acceptance.managed_run", return_value=(directory, state)), patch("live_acceptance.subprocess.run", return_value=process), patch("live_acceptance.wait_for", side_effect=RuntimeError("still active")), patch("live_acceptance.os.getpgid", return_value=15), patch("live_acceptance.os.killpg", side_effect=PermissionError("group kill refused")), patch("live_acceptance.exact_pids", side_effect=lambda path: [11] if path == "/app/MiMac" else [42]), patch("live_acceptance.command") as rpc, patch("live_acceptance.request_quit_once") as quit_app, contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(finish(directory), 1)
                rpc.assert_not_called()
                quit_app.assert_not_called()
            result = live_acceptance.read(directory / "acceptance.json")
            self.assertEqual(result["stage"], "observer_cleanup")
            self.assertTrue(any("group kill refused" in message for message in result["cleanup_errors"]))
            self.assertEqual(state["status"], "BLOCKED")

    def test_finish_preserves_an_already_recorded_result(self):
        for saved_status, expected_exit in [("PASS", 0), ("NOT_PASSED", 1)]:
            with self.subTest(saved_status=saved_status), patch("live_acceptance.managed_run", return_value=(Path("/owned/run"), {"status": "FINISHED"})), patch("live_acceptance.read", return_value={"status": saved_status}), patch("live_acceptance.write") as write, contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(finish("/owned/run"), expected_exit)
                write.assert_not_called()

    def test_finish_preserves_registration_failure_before_process_ownership(self):
        with tempfile.TemporaryDirectory() as folder:
            directory = Path(folder)
            error = "another Dev registration is outside the verified worktrees"
            state = {"status": "BLOCKED", "stage": "fixed_dev_launch", "error": error}
            with patch("live_acceptance.managed_run", return_value=(directory, state)), \
                 patch("live_acceptance.exact_pids") as exact_pids, \
                 patch("live_acceptance.stop_observer") as stop_observer, \
                 contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(finish(directory), 1)
                self.assertEqual(finish(directory), 1)
                exact_pids.assert_not_called()
                stop_observer.assert_not_called()
            self.assertEqual(live_acceptance.read(directory / "acceptance.json"), {
                "status": "NOT_PASSED", "stage": "fixed_dev_launch", "error": error,
                "remaining_app_pids": [], "remaining_fixture_pids": [],
            })
            self.assertEqual(live_acceptance.read(directory / "state.json")["status"], "FINISHED")


class MultiplePlannedUtteranceTests(unittest.TestCase):
    def evidence(self, merge_both_before_second=False, wrong_target_pid=False, lose_focus=False):
        base_time = datetime.now(timezone.utc)
        stamp = lambda offset: (base_time + timedelta(seconds=offset)).timestamp()
        iso = lambda offset: (base_time + timedelta(seconds=offset)).isoformat()
        voice = report()
        first = copy.deepcopy(voice["io"]["sessions"][0])
        first.update(session=21, generation=8, first_started_at=iso(.5), last_finished_at=iso(1.3))
        second = copy.deepcopy(first)
        second.update(session=22, first_started_at=iso(2.0), last_finished_at=iso(2.8))
        voice["io"]["sessions"] = [first, second]
        source = "com.bytedance.inputmethod.doubaoime.pinyin"
        fixture_pid = live_acceptance.os.getpid()
        target_pid = fixture_pid + 1
        base_field = {"pid": fixture_pid, "window_title": "MiMac 语音验收", "focused": True,
                      "app_active": True, "frontmost_pid": fixture_pid, "has_marked_text": False,
                      "input_source_id": source, "status": "ok"}

        def text_at(offset):
            if merge_both_before_second and offset >= 1.6:
                return "prefixalphabeta"
            if offset >= 3.0:
                return "prefixalphabeta"
            if offset >= 1.6:
                return "prefixalpha"
            return "prefix"

        timeline = []
        for tick in range(1, 17):
            offset = tick * .2
            field = {**base_field, "time": stamp(offset), "text": text_at(offset)}
            if lose_focus and offset == .8:
                field["focused"] = False
            timeline.append({"time": stamp(offset), "field": field})
        target = {"reported_pid": target_pid + 1 if wrong_target_pid else target_pid,
                  "bundle_id": source.removesuffix(".pinyin"),
                  "running_input_status": 0, "running_input": 1,
                  "input_devices": [{"uid": "dev.mimac.audio.compat.v1"}]}
        target_timeline = [
            {"query_start_time": stamp(offset - .01), "query_end_time": stamp(offset + .01),
             "target": target}
            for offset in (.7, 1.1, 2.2, 2.6)
        ]
        final_field = {**base_field, "time": stamp(3.2), "text": "prefixalphabeta"}
        result = live_acceptance.assess(
            {"normal_exit": True, "core": {"pressed": 0}}, voice, "prefix", final_field["text"],
            timeline, source, fixture_pid, target_timeline,
            expected_texts=["alpha", "beta"], final_field=final_field,
            expected_target_pid=target_pid,
        )
        return result

    def test_each_press_has_its_own_audio_route_focus_and_exact_text(self):
        result = self.evidence()
        self.assertEqual(result["status"], "PASS", result)
        self.assertEqual([item["text"]["status"] for item in result["planned_utterances"]], ["PASS", "PASS"])
        self.assertTrue(result["checks"]["session_audio_evidence"])
        self.assertTrue(result["checks"]["target_route_evidence"])
        self.assertTrue(result["checks"]["session_focus_evidence"])
        self.assertTrue(result["checks"]["committed_before_next_session"])

    def test_correct_total_text_cannot_hide_a_missing_per_session_boundary(self):
        result = self.evidence(merge_both_before_second=True)
        self.assertEqual(result["planned_utterances"][-1]["text"]["expected"], "beta")
        self.assertFalse(result["checks"]["planned_text_complete"])
        self.assertFalse(result["checks"]["committed_before_next_session"])
        self.assertEqual(result["status"], "NOT_PASSED")

    def test_legacy_state_and_single_cli_value_remain_one_sentence(self):
        self.assertEqual(live_acceptance.expected_texts_from_state({"schema": 1, "expected_text": "alpha"}), ["alpha"])
        self.assertEqual(live_acceptance.expected_texts_from_state({"schema": 1, "expected_text": None}), [])
        self.assertEqual(live_acceptance.planned_text_values("alpha"), ["alpha"])
        self.assertEqual(live_acceptance.expected_texts_from_state({
            "schema": 1, "expected_text": "alphabeta", "expected_texts": ["alpha", "beta"]
        }), ["alpha", "beta"])

    def test_cli_collects_each_predeclared_sentence_in_order(self):
        argv = ["live_acceptance.py", "prepare", "--expected-text", "alpha", "--expected-text", "beta"]
        with patch.object(live_acceptance.sys, "argv", argv), patch.object(live_acceptance, "prepare", return_value=0) as prepare:
            self.assertEqual(live_acceptance.main(), 0)
            self.assertEqual(prepare.call_args.args[0].expected_text, ["alpha", "beta"])

    def test_multi_session_target_pid_mismatch_fails_route_evidence(self):
        result = self.evidence(wrong_target_pid=True)
        self.assertFalse(result["checks"]["target_route_evidence"])
        self.assertEqual(result["status"], "NOT_PASSED")

    def test_focus_loss_in_a_planned_session_fails_the_pair(self):
        result = self.evidence(lose_focus=True)
        self.assertFalse(result["checks"]["session_focus_evidence"])
        self.assertEqual(result["status"], "NOT_PASSED")


if __name__ == "__main__":
    unittest.main()
