"""Compose late-text and identity boundaries from 3c1f178 and fdcbb43."""
from copy import deepcopy
from datetime import datetime, timezone
import unittest
from pathlib import Path
from unittest.mock import patch

from acceptance_evidence import summarize_text_evidence
from live_acceptance import assess, check_fixture, validate_audio_target
from test_inspect_voice_report import report
from verify_audio_backend_restart import checked_app_name


class AcceptancePropertyTests(unittest.TestCase):
    def test_backend_restart_receipt_never_selects_another_bundle(self):
        dev = Path("/verified/MiMac Dev.app")
        receipt = Path("/verified/bundle-verification.json")
        with patch("live_acceptance.verify_fixed_dev", return_value=(dev, "arm64")) as verify:
            self.assertEqual(checked_app_name(Path("/Applications/MiMac.app"), None), "MiMac")
            verify.assert_not_called()
            self.assertEqual(checked_app_name(dev, receipt), "MiMac Dev")
            verify.assert_called_once_with(receipt)
            for other in [dev.with_name("MiMac.app"), Path("/other") / dev.name, dev.parent]:
                with self.subTest(bundle=other), self.assertRaisesRegex(RuntimeError, "same bundle"):
                    checked_app_name(other, receipt)
            verify.side_effect = RuntimeError("invalid receipt")
            with self.assertRaisesRegex(RuntimeError, "invalid receipt"):
                checked_app_name(dev, receipt)

    def test_late_append_cannot_complete_next_session_or_override_identity(self):
        source, fixture_pid, target_pid = "tool.pinyin", 42, 99
        fixture = {"pid": fixture_pid, "window_title": "MiMac 语音验收", "focused": True,
                   "app_active": True, "frontmost_pid": fixture_pid, "has_marked_text": False,
                   "action_ready": True, "input_source_id": source}
        check_fixture(fixture, fixture_pid, source, prepared=True)
        with self.assertRaisesRegex(RuntimeError, "identity"):
            check_fixture({**fixture, "pid": fixture_pid + 1}, fixture_pid, source, prepared=True)
        idle = {"reported_pid": target_pid, "bundle_id": "tool", "running_input_status": 0,
                "running_input": 0, "input_devices": []}
        validate_audio_target(idle, target_pid, "tool")
        with self.assertRaisesRegex(RuntimeError, "identity"):
            validate_audio_target({**idle, "reported_pid": target_pid + 1}, target_pid, "tool")

        stamp = lambda value: datetime.fromtimestamp(value, timezone.utc).isoformat()
        voice = report()
        first = voice["io"]["sessions"][0]
        first.update(generation=7, first_started_at=stamp(100), last_finished_at=stamp(100.6))
        second = deepcopy(first)
        second.update(session=2, first_started_at=stamp(101), last_finished_at=stamp(101.6))
        voice["io"]["sessions"].append(second)
        def field(when, value):
            return {**fixture, "text": value, "status": "ok", "time": when}

        timeline = [{"time": when, "field": field(when, "base alpha")}
                    for when in (99.8, 100, 100.2, 100.4, 100.6, 100.8, 101, 101.2, 101.4)]
        target = {"reported_pid": target_pid, "target_pid": target_pid, "bundle_id": "tool",
                  "running_input_status": 0, "running_input": 1,
                  "input_devices": [{"uid": "dev.mimac.audio.compat.v1"}]}
        target_rows = [{"query_start_time": start + .1, "query_end_time": start + .2,
                        "status": "ok", "target": target} for start in (100, 101)]
        cases = 0
        for event_ns in (199, 200, 201):  # before, exactly at, and after the boundary
            for event_pid in (fixture_pid, fixture_pid + 1):
                committed = event_ns <= 200 and event_pid == fixture_pid
                final = "base alpha beta" if committed else "base alpha"
                event = {**field(101.5, "base alpha beta"), "pid": event_pid,
                         "event": "text_did_change", "monotonic_ns": event_ns}
                evidence = summarize_text_evidence("base", {"pid": fixture_pid, "text": final,
                    "has_marked_text": False, "monotonic_ns": 200}, {"pid": fixture_pid,
                    "text": "base alpha beta" if event_pid == fixture_pid else "base alpha",
                    "has_marked_text": False, "monotonic_ns": 300}, [event], fixture_pid)
                group = ("unclassified" if event_pid != fixture_pid else
                         "before_boundary" if event_ns <= 200 else "after_boundary")
                self.assertEqual(len(evidence["commits"][group]), 1)
                for pid_field in ("reported_pid", "target_pid"):
                    for wrong_target_pid in (False, True):
                        rows = deepcopy(target_rows)
                        if wrong_target_pid:
                            for row in rows:
                                row["target"][pid_field] += 1
                        args = ({"normal_exit": True, "core": {"pressed": 0}}, voice, "base", final,
                                timeline + [{"time": 101.6, "field": field(101.6, final)}], source)
                        result = assess(*args, fixture_pid=fixture_pid, target_timeline=rows,
                                        expected_texts=["alpha", "beta"], final_field=field(101.6, final),
                                        expected_target_pid=target_pid)
                        want = committed and not wrong_target_pid
                        self.assertEqual(result["status"] == "PASS", want,
                                         (event_ns, event_pid, pid_field, wrong_target_pid, result["checks"]))
                        cases += 1
        self.assertEqual(cases, 24)


if __name__ == "__main__":
    unittest.main()
