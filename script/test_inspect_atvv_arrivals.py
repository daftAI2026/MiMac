"""Offline cross-checks of the existing per-press inspector. No system log access."""

from itertools import combinations
import json
import subprocess
import sys
from pathlib import Path
import tempfile
import unittest

from inspect_audio_session_trace import inspect
from test_inspect_audio_session_trace import PID, SCRIPT, pcm_fields, row


START = "2026-11-28T10:00:00Z"
END = "2026-11-28T10:01:00Z"
KEY = " connection=3 stream_id=0"
OPEN = "Remote audio started" + KEY + " codec=2"
WINDOW = ("Audio arrival window" + KEY + " start_us=0 end_us=1000000 packets=2 received_bytes=240"
          " first_us=2000 last_us=78000 max_packet_gap_us=76000 go_total_us=30 go_max_us=20 boundary=window")
TAIL = ("Audio arrival window" + KEY + " start_us=1000000 end_us=2100000 packets=0 received_bytes=0"
        " first_us=-1 last_us=-1 max_packet_gap_us=-1 go_total_us=0 go_max_us=0 boundary=stop")
STOP = ("Remote audio stopped connection=3 received_bytes=240 stop_reason=2 host_close_sent=false"
        " packets=2 max_packet_gap_us=76000 last_packet_to_stop_us=2022000 stream_id=0")
IDENTITY = " ble_connection=3 ble_stream_id=0 ble_packets=2"


class ArrivalTests(unittest.TestCase):
    def check(self, messages, *, identity=IDENTITY, extra="", decoded=480, cli=False):
        with tempfile.TemporaryDirectory() as folder:
            trace, metrics, remote = (Path(folder) / k for k in ("trace", "metrics", "remote"))
            press = row("2026-11-28T10:00:02Z", press=9, session=8, event="press")
            terminal = row("2026-11-28T10:00:04Z", session=8, event="drained") + pcm_fields(source=480, sink=480)
            trace.write_text(press + "\n" + terminal + "\n")
            metrics.write_text(f"{terminal} pcm_source_decoded_samples={decoded} press_held_ms=2100.000"
                               f" source_gap_ms=2070.000{identity} private_marker=private_words\n" + extra)
            def record(message, pid=PID, at="2026-11-28 10:00:01.123456+0000"):
                return json.dumps(dict(timestamp=at, processID=pid, category="remote-audio",
                                       subsystem="dev.mimac.app.dev", eventMessage=message)) + "\n"
            remote.write_text(record(OPEN, PID + 1) + record(OPEN, at="2026-11-28T09:59:59Z") +
                              "".join(record(m) for m in messages))
            if cli:
                run = subprocess.run([sys.executable, SCRIPT, "--trace", trace, "--pid", str(PID),
                                      "--start", START, "--end", END, "--metrics", metrics,
                                      "--remote-audio", remote], capture_output=True, text=True)
                self.assertIn(run.returncode, (0, 1), run.stderr)
                result = json.loads(run.stdout)
            else:
                result = inspect(trace, pid=PID, start=START, end=END, metrics_path=metrics, remote_audio_path=remote)
            self.assertNotIn("private_words", json.dumps(result))
            return result["presses"][0].get("atvv")

    def test_cli_joins_companion_logs(self):
        self.assertEqual(self.check([OPEN, WINDOW, STOP, TAIL], cli=True),
                         self.check([OPEN, WINDOW, STOP, TAIL]))

    def test_pre_admission_stream_zero_matches_by_identity_and_preserves_empty_window(self):
        for lines in ([OPEN, WINDOW, TAIL, STOP], [OPEN, WINDOW, STOP, TAIL]):
            a = self.check(lines)
            self.assertEqual(a["state"], "complete")
            self.assertEqual(a["windows"][1]["packets"], 0)
            self.assertEqual(a["windows"][0]["go_max_us"], 20)
            self.assertEqual(a["source_gap_ms"], 2070)
            self.assertEqual(a["packet_span_us"], 76000)
            self.assertEqual(a["span_shortfall_us"], 46000)
            self.assertEqual(a["last_to_stop_us"], 2022000)
            self.assertEqual([w["audio_us"] for w in a["windows"]], [30000, 0])
            self.assertEqual(a["max_packet_gap_us"], 76000)
            self.assertTrue(a["sample_counts_match"])
            self.assertFalse(a["host_close_sent"])

    def test_every_proper_subsequence_lacks_complete_evidence(self):
        for events in ((OPEN, WINDOW, TAIL, STOP), (OPEN, WINDOW, STOP, TAIL)):
            for n in range(len(events)):
                for subset in combinations(events, n):
                    with self.subTest(subset=subset):
                        result = self.check(subset)
                        self.assertEqual(result["state"], "incomplete")
                        self.assertNotIn("sample_counts_match", result)
                        self.assertNotIn("packet_counts_match", result)

    def test_slow_arrivals_accumulate_without_a_long_pause(self):
        windows = []
        for i in range(5):
            start = i * 1000000
            windows.append(f"Audio arrival window{KEY} start_us={start} end_us={start+1000000}"
                           f" packets=40 received_bytes=4800 first_us={start+10000} last_us={start+985000}"
                           " max_packet_gap_us=25000 go_total_us=500 go_max_us=30 boundary=" +
                           ("stop" if i == 4 else "window"))
        stop = ("Remote audio stopped connection=3 received_bytes=24000 stop_reason=2 host_close_sent=false"
                " packets=200 max_packet_gap_us=25000 last_packet_to_stop_us=15000 stream_id=0")
        a = self.check([OPEN, *windows, stop], identity=IDENTITY.replace("packets=2", "packets=200"), decoded=48000)
        self.assertEqual(a["span_shortfall_us"], 1975000)
        self.assertEqual(a["max_packet_gap_us"], 25000)
        self.assertEqual([w["audio_us"] for w in a["windows"]], [600000] * 5)
        self.assertFalse(a["sample_counts_match"])

    def test_disagreement_is_visible(self):
        a = self.check([OPEN, WINDOW, STOP, TAIL], decoded=400)
        self.assertFalse(a["sample_counts_match"])
        self.assertEqual(a["decoded_samples"], 400)

    def test_missing_or_repeated_boundaries_and_reused_ids_do_not_claim_success(self):
        for lines in ([OPEN, TAIL, STOP], [OPEN, WINDOW, STOP], [OPEN, WINDOW, TAIL],
                      [OPEN, WINDOW, TAIL, STOP, OPEN], [OPEN, WINDOW, WINDOW, TAIL, STOP],
                      [OPEN, WINDOW, TAIL, STOP.replace("packets=2", "packets=3")],
                      [OPEN, WINDOW, TAIL, STOP.replace("gap_us=76000", "gap_us=70000")],
                      [OPEN, WINDOW, TAIL, STOP.replace("connection=3", "connection=4")],
                      [OPEN, WINDOW, TAIL.replace("=stop", "=disconnect")]):
            with self.subTest(lines=lines):
                self.assertNotIn("sample_counts_match", self.check(lines))
        self.assertIsNone(self.check([OPEN, WINDOW, TAIL, STOP], identity=""))

    def test_cutoff_reports_available_windows_without_inventing_stop(self):
        a = self.check([OPEN, WINDOW, TAIL.replace("=stop", "=disconnect")])
        self.assertEqual(a["state"], "disconnect")
        self.assertEqual(len(a["windows"]), 2)
        self.assertNotIn("host_close_sent", a)

    def test_missing_identity_or_truncated_records_are_not_guessed(self):
        self.assertIsNone(self.check([OPEN, WINDOW, STOP, TAIL], identity=" ble_stream_id=0"))
        for value in ("5", "private_words"):
            a = self.check([OPEN, WINDOW, STOP, TAIL.replace("packets=0", "packets=" + value)])
            self.assertNotIn("sample_counts_match", a)
