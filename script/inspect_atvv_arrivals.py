"""Join numerical ATVV window receipts to uniquely identified host completions."""

from collections import defaultdict
from datetime import datetime
import json
from pathlib import Path
import re


START = "Remote audio started"
WINDOW = "Audio arrival window"
STOP = "Remote audio stopped"
WINDOW_FIELDS = ("start_us", "end_us", "packets", "received_bytes", "first_us", "last_us",
                 "max_packet_gap_us", "go_total_us", "go_max_us")


def _fields(line):
    fields = {}
    for token in line.split():
        name, sep, value = token.partition("=")
        if not sep or name in fields:
            raise ValueError("malformed receipt")
        fields[name] = value
    return fields


def _number(value, minimum=0):
    if not re.fullmatch(r"-?[0-9]{1,20}", value):
        raise ValueError("invalid counter")
    n = int(value)
    if n < minimum:
        raise ValueError("counter out of range")
    return n


def _time(value):
    t = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if t.tzinfo is None:
        raise ValueError("missing offset")
    return t


def _native_events(path, pid, start, end):
    streams = defaultdict(list)
    with path.open(encoding="utf-8") as data:
        for line in data:
            if not line.strip():
                continue
            event = json.loads(line)
            if (not isinstance(event, dict) or event.get("processID") != pid
                    or event.get("category") != "remote-audio"
                    or event.get("subsystem") not in {"dev.mimac.app", "dev.mimac.app.dev"}):
                continue
            msg = event.get("eventMessage")
            if not isinstance(msg, str) or not start <= _time(event["timestamp"]) <= end:
                continue
            for code in (START, WINDOW, STOP):
                if msg.startswith(code + " "):
                    f = _fields(msg[len(code):])
                    streams[_number(f["connection"], 1), _number(f["stream_id"])].append((code, f))
                    break
    return streams


def _windows(events, result):
    # STOP and the final window may be emitted in either order.
    if sum(code == START for code, _ in events) > 1:
        result["state"] = "ambiguous"
        return
    if not events or events[0][0] != START:
        return
    windows = result["windows"] = []
    stop = boundary = None
    end = 0
    for code, fields in events[1:]:
        if code == STOP:
            if stop is not None:
                return
            stop = fields
            continue
        if boundary is not None:
            return
        w = {k: _number(fields[k], -1 if k in ("first_us", "last_us", "max_packet_gap_us") else 0)
             for k in WINDOW_FIELDS}
        if (w["start_us"] != end or w["end_us"] < end or w["go_total_us"] < w["go_max_us"]
                or (w["packets"] == 0) != (w["received_bytes"] == 0)):
            return
        end = w["end_us"]
        if w["packets"]:
            if not w["start_us"] <= w["first_us"] <= w["last_us"] <= end:
                return
        elif (w["first_us"], w["last_us"], w["max_packet_gap_us"], w["go_total_us"]) != (-1, -1, -1, 0):
            return
        if fields["boundary"] != "window":
            boundary = fields["boundary"]
        windows.append(w)
    if stop is None:
        if boundary in {"restart", "disconnect", "close"}:
            result["state"] = boundary
        return
    packets = _number(stop["packets"])
    size = _number(stop["received_bytes"])
    max_gap = _number(stop["max_packet_gap_us"], -1)
    if (boundary != "stop" or packets != sum(w["packets"] for w in windows)
            or size != sum(w["received_bytes"] for w in windows)
            or max_gap != max(w["max_packet_gap_us"] for w in windows)
            or stop["host_close_sent"] not in {"true", "false"}):
        return
    result.update(state="complete", packets=packets, received_bytes=size,
                  host_close_sent=stop["host_close_sent"] == "true",
                  max_packet_gap_us=max_gap)
    rate = {"1": 8000, "2": 16000}.get(events[0][1].get("codec"))
    if rate:
        # Use byte totals, even for variable-length notifications. Compare
        # complete windows separately from the partial tail and idle edges.
        for w in windows:
            w["audio_us"] = w["received_bytes"] * 2_000_000 // rate
        active = [w for w in windows if w["packets"]]
        if active:
            span = active[-1]["last_us"] - active[0]["first_us"]
            result["packet_span_us"] = span
            result["span_shortfall_us"] = max(0, span - size * 2_000_000 // rate)
            result["last_to_stop_us"] = end - active[-1]["last_us"]
        result["sample_counts_match"] = (size * 2 == result["decoded_samples"]
                                         == result["source_read_samples"] == result["sink_accepted_samples"])
    result["packet_counts_match"] = packets == result["source_packets"]


def attach_arrivals(presses: list, metrics: Path, remote_audio: Path, pid: int, start: datetime, end: datetime):
    """Never match by proximity. A stream byte can wrap, even on one connection."""
    owners = {(p["generation"], p["accepted_session_id"], _time(p["terminal_event"]["at"])): p
              for p in presses if p.get("terminal_event") and p.get("pcm_receipt")}
    streams = _native_events(remote_audio, pid, start, end)
    candidates = defaultdict(list)
    with metrics.open(encoding="utf-8") as data:
        for line in data:
            if " ble_connection=" not in line:
                continue
            f = _fields(line)
            if f["pid"] != str(pid):
                continue
            press = owners.get((_number(f["generation"]), _number(f["session"]), _time(f["time"])))
            if not press or press["terminal_event"]["event"] != f["event"]:
                continue
            key = _number(f["ble_connection"], 1), _number(f["ble_stream_id"])
            candidates[key].append((press, f))
    for (conn, stream), group in candidates.items():
        for press, f in group:
            if len(group) != 1 or "atvv" in press:
                press["atvv"] = {"state": "ambiguous"}
                continue
            pcm = press["pcm_receipt"]
            result = press["atvv"] = dict(state="incomplete", connection=conn, stream_id=stream,
                                          source_packets=_number(f["ble_packets"]),
                                          decoded_samples=_number(f["pcm_source_decoded_samples"]),
                                          source_read_samples=pcm["source_read_samples"],
                                          sink_accepted_samples=pcm["sink_accepted_samples"])
            if re.fullmatch(r"[0-9]{1,15}\.[0-9]{3}", f.get("source_gap_ms", "")):
                result["source_gap_ms"] = float(f["source_gap_ms"])
            try:
                _windows(streams.get((conn, stream), ()), result)
            except (KeyError, ValueError):
                result["state"] = "incomplete"
