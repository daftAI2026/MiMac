"""Exercise the production Swift counter with synthetic times, without opening a transport."""
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


TRANSPORT = Path(__file__).resolve().parents[1] / "internal/adapters/xiaomi/atvv/native/Transport.swift"
PROBE = r"""
import Foundation

let origin: UInt64 = 19_999_999_999
var timing = AudioPacketTiming()

func report(_ w: AudioPacketTiming.Window, _ end: Int64, _ reason: AudioPacketTiming.Boundary) {
    print(reason.rawValue, w.startUS, end, w.packets, w.bytes, w.firstUS, w.lastUS,
          w.maxGapUS, w.goTotalNS, w.goMaxNS)
}

while let line = readLine() {
    let parts = line.split(separator: " ")
    let now = origin + UInt64(parts[1])! * 1_000
    switch parts[0] {
    case "start":
        timing = AudioPacketTiming(startedAt: now)
    case "packet":
        timing.received(at: now, bytes: Int(parts[2])!, goNanoseconds: UInt64(parts[3])!, report: report)
    case "totals":
        print("totals", timing.count, timing.longestGapMicroseconds, timing.lastToStopMicroseconds(at: now))
    default:
        timing.finish(at: now, boundary: .init(rawValue: String(parts[0]))!, report: report)
    }
}
"""


@unittest.skipUnless(sys.platform == "darwin", "macOS ATVV Swift contract")
class AudioPacketTimingTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        folder = tempfile.TemporaryDirectory(prefix="mimac-atvv-timing-")
        cls.addClassCleanup(folder.cleanup)
        main = Path(folder.name) / "main.swift"
        main.write_text(PROBE)
        cls.binary = main.with_name("timing")
        subprocess.run(["swiftc", "-swift-version", "5", "-O", str(TRANSPORT), str(main),
                        "-o", str(cls.binary)], check=True, timeout=90)

    def run_probe(self, *events):
        return subprocess.check_output([str(self.binary)], input="\n".join(events),
                                       text=True, timeout=5).splitlines()

    def test_dispatch_spanning_boundary_and_variable_packet_sizes(self):
        self.assertEqual(self.run_probe(
            "start 0", "packet 10 0 2000", "packet 2000 7 900", "packet 990000 113 40000000",
            "packet 1030000 1 500", "packet 1030001 2 700", "stop 1030001", "totals 1030001",
        ), [
            "window 0 1000000 2 120 2000 990000 988000 40000900 40000000",
            "stop 1000000 1030001 2 3 1030000 1030001 40000 1200 700",
            "totals 4 988000 0",
        ])

    def test_silence_coalesces_without_losing_cross_window_gap_or_stop_tail(self):
        self.assertEqual(self.run_probe(
            "start 0", "packet 2000000 60 0", "packet 86400000000 120 500",
            "stop 86402000000", "totals 86402000000",
        ), [
            "window 0 2000000 0 0 -1 -1 -1 0 0",
            "window 2000000 3000000 1 60 2000000 2000000 -1 0 0",
            "window 3000000 86400000000 0 0 -1 -1 -1 0 0",
            "window 86400000000 86401000000 1 120 86400000000 86400000000 86398000000 500 500",
            "stop 86401000000 86402000000 0 0 -1 -1 -1 0 0",
            "totals 2 86398000000 2000000",
        ])

    def test_missing_stop_duplicate_close_and_new_stream(self):
        self.assertEqual(self.run_probe(
            "packet 0 1 1", "start 50", "packet 60 20 30", "restart 150",
            "start 150", "disconnect 500", "close 600", "packet 700 12 34", "totals 700",
            "start 800", "packet 1000800 70 50", "close 1000800", "close 1000801",
        ), [
            "restart 0 100 1 20 10 10 -1 30 30",
            "disconnect 0 350 0 0 -1 -1 -1 0 0",
            "totals 0 -1 -1",
            "window 0 1000000 0 0 -1 -1 -1 0 0",
            "close 1000000 1000000 1 70 1000000 1000000 -1 50 50",
        ])

    def test_sparse_delivery_can_have_short_maximum_gap(self):
        # A synthetic distribution matching the old totals, not a packet trace.
        times = [12_000 + i * (8_034_000 - 123_453) // 188 for i in range(189)]
        times.append(8_046_000)
        rows = self.run_probe("start 0", *(f"packet {at} 120 1000" for at in times),
                              "stop 8088989", "totals 8088989")
        self.assertEqual(rows.pop(), "totals 190 123453 42989")
        self.assertEqual(len(rows), 9)
        self.assertEqual(sum(int(row.split()[4]) for row in rows), 22_800)
        self.assertTrue(all(0 < int(row.split()[3]) <= 24 for row in rows))
        self.assertTrue(all(int(row.split()[9]) == 1_000 for row in rows))

    def test_two_minutes_of_continuous_delivery_keep_one_report_per_second(self):
        rows = self.run_probe("start 0", *(f"packet {i * 15000} 120 500" for i in range(8000)),
                              "stop 120000000", "totals 120000000")
        self.assertEqual(rows.pop(), "totals 8000 15000 15000")
        self.assertEqual(len(rows), 120)
        for i, row in enumerate(rows):
            reason, start, end, count, size, _, _, gap, total, maximum = row.split()
            self.assertEqual(reason, "stop" if i == 119 else "window")
            self.assertEqual((int(start), int(end)), (i * 1_000_000, (i + 1) * 1_000_000))
            self.assertIn(int(count), (66, 67))
            self.assertEqual((int(size), int(gap), int(total), int(maximum)),
                             (120 * int(count), 15000, 500 * int(count), 500))


if __name__ == "__main__":
    unittest.main()
