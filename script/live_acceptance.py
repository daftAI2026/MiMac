#!/usr/bin/env python3
# [INPUT] Fixed Dev or installed identity and live acceptance request.
# [OUTPUT] Scoped fixture, remote preflight and per-session source coverage, audio, editor and local history evidence.
# [POS] Live voice acceptance runner.
"""Prepare and close a recorded live speech acceptance run; never opens a mic.

prepare builds the source lane or verifies a fixed Dev or installed Beta, opens a task-owned text
fixture and starts passive observations. Only READY permits asking for a remote
test. On BLOCKED follow its stage; do not keep asking the user to press again.
finish stops the owned run, checks full reports and reports each boundary.
"""
import argparse
import datetime as dt
import hashlib
import json
import math
import os
from pathlib import Path
import plistlib
import signal
import subprocess
import sys
import tempfile
import time

from inspect_voice_report import inspect as inspect_voice_report
from inspect_audio_session_trace import read_trace, attach_recognition_metrics
from acceptance_evidence import summarize_text_evidence, assess_utterance
from acceptance_observer import run_observer
from build_dev import launch_development, require_device_handoff
from verify_app_bundle import verify
from dev_bundle_path import development_bundle_path, legacy_development_bundle_path

ROOT = Path(__file__).resolve().parent.parent
CACHE = Path.home() / "Library/Caches/MiMac/live-acceptance"
SOURCES = ROOT / "script/fixtures"
INSTALLED_BETA = Path("/Applications/MiMac.app")
TOOL_INPUT_SOURCES = {
    "voice-doubao": "com.bytedance.inputmethod.doubaoime.pinyin",
    "voice-wetype": "com.tencent.inputmethod.wetype.pinyin",
}


def fixed_dev_bundle(arch):
    if arch not in ("arm64", "amd64"):
        raise RuntimeError("unsupported Dev architecture")
    return development_bundle_path(ROOT, arch)


def verify_fixed_dev(receipt_path):
    receipt = read(receipt_path)
    arch = receipt["arch"]
    bundle = fixed_dev_bundle(arch)
    receipt_bundle = Path(receipt["bundle"])
    legacy_bundle = legacy_development_bundle_path(ROOT, arch)
    # A receipt made before the protected-folder redirect still proves the
    # migrated cache bundle when every recorded payload hash matches it.
    if receipt_bundle not in (bundle, legacy_bundle) or bundle.resolve(strict=True) != bundle:
        raise RuntimeError("fixed Dev receipt does not identify this checkout's canonical bundle")
    profile = (receipt.get("offline_mlx") or {}).get("profile")
    options = {"offline_mlx_profile": profile} if profile is not None else {}
    checked = verify(bundle, arch, development=True, require_audio_installer=True, **options)
    if checked["sha256"] != receipt["sha256"]:
        raise RuntimeError("fixed Dev bundle differs from the verified receipt")
    return bundle, arch


def fixed_dev_local_model(go, model_root, bundle):
    # Reuse the resource root of the just-verified Dev. Don't launch a worker
    # or grab the device to decide whether this model can be opened.
    return run(go, "-C", ROOT, "run", "./script/fixtures/local-ready",
               model_root, bundle / "Contents/Resources", timeout=45, env={**os.environ, "GOWORK": "off"}).strip()


def read(path):
    return json.loads(Path(path).read_text())


def write(path, value):
    path = Path(path)
    temp = path.with_suffix(".tmp")
    temp.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")
    temp.replace(path)


def run(*args, **kwargs):
    return subprocess.check_output([str(a) for a in args], text=True, **kwargs)


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def verify_installed_beta(manifest_path, bundle):
    manifest = read(manifest_path)
    contents = bundle / "Contents"
    hashes = manifest["sha256"]
    resources = contents / "Resources"
    expected = {str(p.relative_to(contents)) for p in resources.glob("*.dylib")}
    recorded_libraries = {p for p in hashes if p.endswith(".dylib") and Path(p).parent == Path("Resources")}
    if not expected or manifest["native_libraries"] != len(expected) or expected != recorded_libraries:
        raise RuntimeError("installed Beta native libraries differ from the release manifest")
    offline_paths = {str(p.relative_to(contents)) for p in (resources / "OfflineASR").rglob("*") if p.is_file()}
    recorded_offline = {p for p in hashes if p.startswith("Resources/OfflineASR/")}
    if offline_paths != recorded_offline:
        raise RuntimeError("installed Beta offline ASR runtime differs from the release manifest")
    if not {"Info.plist", "MacOS/MiMac"} <= hashes.keys():
        raise RuntimeError("release manifest is missing the installed Beta identity files")
    for name, sha in hashes.items():
        payload = contents / name
        if not payload.resolve().is_relative_to(contents.resolve()) or digest(payload) != sha:
            raise RuntimeError(f"installed Beta differs from the release manifest: {name}")
    info = plistlib.loads((contents / "Info.plist").read_bytes())
    for field, expected_value in {
        "CFBundleIdentifier": "dev.mimac.app",
        "CFBundleExecutable": "MiMac",
        "CFBundleShortVersionString": manifest["version"],
        "CFBundleVersion": manifest["build_number"],
    }.items():
        if info.get(field) != expected_value:
            raise RuntimeError(f"installed Beta has a different {field}")
    if manifest["source"]["revision"] != manifest["binary"]["revision"]:
        raise RuntimeError("release manifest has mismatched source and executable revisions")
    run("/usr/bin/codesign", "--verify", "--deep", "--strict", bundle, stderr=subprocess.STDOUT)
    return manifest


def exact_pids(executable):
    rows = run("/bin/ps", "-axo", "pid=,comm=").splitlines()
    return [int(f[0]) for row in rows if len(f := row.strip().split(None, 1)) == 2 and f[1] == str(executable)]


def wait_for(check, seconds=12):
    end = time.monotonic() + seconds
    while True:
        value = check()
        if value:
            return value
        if time.monotonic() >= end:
            raise RuntimeError("bounded readiness observation expired")
        time.sleep(.05)


def one_pid(executable):
    pids = exact_pids(executable)
    if len(pids) > 1:
        raise RuntimeError(f"multiple instances: {pids}")
    return pids[0] if pids else None


def command(directory, action):
    directory = Path(directory)
    seq = time.monotonic_ns()
    write(directory / "command.json", {"seq": seq, "action": action})
    if action == "quit":
        return None
    def response():
        try:
            value = read(directory / "result.json")
        except (FileNotFoundError, json.JSONDecodeError):
            return None
        return value if value.get("seq") == seq else None
    result = wait_for(response, 3)
    if result.get("error"):
        raise RuntimeError(result["error"])
    return result


def check_fixture(value, pid, expected_source, prepared=False):
    if value.get("pid") != pid or value.get("window_title") != "MiMac 语音验收":
        raise RuntimeError("fixture identity mismatch")
    if not value.get("focused") or value.get("has_marked_text"):
        raise RuntimeError("fixture is not the focused, settled text client")
    if value.get("app_active") is not True or value.get("frontmost_pid") != pid:
        raise RuntimeError("fixture is not the actual foreground application")
    if prepared and not value.get("action_ready"):
        raise RuntimeError("fixture preparation handshake missing")
    if expected_source and value.get("input_source_id") != expected_source:
        raise RuntimeError("system input source does not match the selected tool")


def route_ready(log):
    # A previous generation's ready=true cannot override a later failure.
    events = [line for line in log.splitlines() if "audio route: ready=" in line]
    return bool(events and "ready=true error=<nil>" in events[-1])


def prepare_fixture(field, pid, source):
    ready = command(field, "prepare")
    if (ready.get("pid") == pid and ready.get("window_title") == "MiMac 语音验收"
            and not ready.get("has_marked_text") and not ready.get("focused")):
        # AppKit can publish the new frontmost PID before the new app has a
        # key window. Observe our own window settling before reading its receipt.
        def settled():
            frame = command(field, "snapshot")
            if frame.get("pid") != pid or frame.get("window_title") != "MiMac 语音验收":
                raise RuntimeError("fixture identity changed during activation")
            return frame.get("focused") and frame.get("app_active") and frame.get("frontmost_pid") == pid
        wait_for(settled, 3)
        ready = command(field, "prepare")
    check_fixture(ready, pid, source, prepared=True)
    # The new native fixture starts empty. A keystroke during activation
    # must not become a prefix required of every later dictation.
    if ready.get("text"):
        raise RuntimeError("expected an initially empty fixture, found input during setup")
    return ready


def validate_audio_target(value, pid, bundle_id):
    if value.get("reported_pid") != pid or value.get("running_input_status") != 0:
        raise RuntimeError("target audio identity/status is unverified")
    if value.get("bundle_id") != bundle_id:
        raise RuntimeError("target PID does not belong to the selected tool")
    if value.get("running_input") != 0 or value.get("input_devices") != []:
        raise RuntimeError("target is not idle")


def check_permission_snapshot(snapshot):
    if snapshot.get("status") != "ok" or snapshot.get("truncated"):
        raise RuntimeError("permission state is unverified: AX snapshot is incomplete")
    for node in snapshot.get("nodes", []):
        label_key = {"AXGroup": "description", "AXStaticText": "value"}.get(node.get("role"))
        label = node.get(label_key)
        if label in ("需要输入监控权限", "需要辅助功能权限", "请允许蓝牙连接"):
            raise RuntimeError("permission blocked: " + label)


def check_idle_mapping(snapshot, pid):
    check_permission_snapshot(snapshot)
    nodes = snapshot.get("nodes", [])
    buttons = [n for n in nodes if n.get("role") == "AXButton"
               and "停用遥控器" in (n.get("title"), n.get("description"))]
    enabled = len(buttons) == 1 and buttons[0].get("enabled") is True
    idle = any(n.get("role") in ("AXGroup", "AXStaticText") and "已启用" in
               (n.get("value"), n.get("description"), n.get("title")) for n in nodes)
    if snapshot.get("pid") != pid or not enabled or not idle:
        raise RuntimeError("current remote mapping is not enabled and idle")


def enable_mapping_remote(probe, pid, evidence):
    before = evidence.with_name(evidence.stem + "-before.json")
    action_labels = {"启用遥控器", "停用遥控器", "准备中"}

    def check(destination):
        snapshot = json.loads(run(probe, pid, "snapshot", timeout=8))
        write(destination, snapshot)
        if snapshot.get("pid") != pid:
            raise RuntimeError("permission state is unverified: AX snapshot PID changed")
        check_permission_snapshot(snapshot)
        return snapshot.get("nodes", [])

    def buttons(nodes):
        matches = [
            (next(iter(actions)), node.get("enabled") is True)
            for node in nodes if node.get("role") == "AXButton"
            if (actions := action_labels.intersection((node.get("title"), node.get("description"))))
        ]
        if len(matches) > 1:
            raise RuntimeError("the Mapping remote control is ambiguous")
        return matches[0] if matches else None

    nodes = check(before)
    control = buttons(nodes)
    if control is None:
        tabs = [node for node in nodes if node.get("role") == "AXRadioButton" and
                "按键映射" in (node.get("title"), node.get("description"))]
        if len(tabs) != 1 or tabs[0].get("enabled") is not True:
            raise RuntimeError("the Mapping tab is unavailable or ambiguous")
        run(probe, pid, "press", "AXRadioButton", "按键映射", timeout=8)

    def ready():
        current = buttons(check(before))
        return current if current and (current[0] != "启用遥控器" or current[1]) else None

    if control is None or (control[0] == "启用遥控器" and not control[1]):
        control = wait_for(ready, seconds=5)
    if control[0] != "启用遥控器":
        check(evidence)
        return

    def enabled():
        current = buttons(check(evidence))
        return current is not None and current[0] in ("停用遥控器", "准备中")

    try:
        run(probe, pid, "press", "AXButton", "启用遥控器", timeout=8)
    except subprocess.CalledProcessError:
        # Authorization may have activated the remote between snapshot and press.
        if enabled():
            return
        raise
    wait_for(enabled)


def request_quit_once(directory, pid):
    # MyGo exits immediately on a second signal, bypassing all reports.
    marker = Path(directory) / "quit-request.json"
    if not marker.exists():
        write(marker, {"time": time.time(), "pid": pid, "method": "single_SIGTERM"})
        os.kill(pid, signal.SIGTERM)


def planned_text_values(value):
    if value is None:
        return []
    values = [value] if isinstance(value, str) else value
    if not isinstance(values, (list, tuple)):
        raise ValueError("expected text must be a sentence or a list of sentences")
    result = list(values)
    for text in result:
        if not isinstance(text, str):
            raise ValueError("expected text must be a sentence")
        assess_utterance("", "", text)
    return result


def expected_texts_from_state(state):
    # schema 1 runs stored one expected_text string; newer runs may store a list.
    return planned_text_values(state.get("expected_texts", state.get("expected_text")))


def validate_paste_field_plan(expected_texts, paste_field):
    if paste_field and len(expected_texts) != 1:
        raise RuntimeError("paste-field local ASR requires exactly one planned sentence")


def local_delivery_checks(voice, rows, history, model, appended, paste_shortcuts=None):
    sessions = voice["io"]["sessions"]
    session_keys = {(session["generation"], session["session"]) for session in sessions}
    observed_keys = {(row["generation"], row["session"]) for row in rows if row.get("session", 0) > 0}
    checks = {"session_trace_scope": bool(session_keys) and len(session_keys) == len(sessions)
              and observed_keys == session_keys,
              "remote_edges": bool(sessions), "local_worker": bool(sessions)}
    if paste_shortcuts is not None:
        checks["single_sent_unverified_paste"] = bool(sessions) and len(sessions) == 1
        checks["native_paste"] = len(sessions) == 1 and paste_shortcuts == 1
    else:
        checks["single_confirmed_delivery"] = bool(sessions)
    for session in sessions:
        own = [r for r in rows if (r["generation"], r["session"]) ==
               (session["generation"], session["session"])]
        edges = [r for r in own if r["event"] in ("press", "release")]
        checks["remote_edges"] &= (
            [r["event"] for r in edges] == ["press", "release"]
            and edges[0]["press"] == edges[1]["press"] > 0
            and all(not r.get("input_device") for r in edges))
        drains = [r["pcm_receipt"] for r in own if r["event"] == "drained"]
        # The worker accounts for delivered PCM only. Keep the source's own
        # sparse-stream verdict independent, and do not invent one for old logs.
        if len(drains) == 1 and drains[0] and "ble_sparse" in drains[0]:
            checks["remote_audio_not_sparse"] = (checks.get("remote_audio_not_sparse", True)
                                                 and drains[0]["ble_sparse"] is False)
        checks["local_worker"] &= len(drains) == 1 and bool(drains[0]) and (
            drains[0].get("worker_request_issued") is True and drains[0].get("worker_exit_reason") == "none"
            and drains[0].get("nonzero_pcm") is True and drains[0].get("digital_zero_skips") == 0
            and drains[0].get("localasr_audio_stats_samples") == drains[0]["sink_accepted_samples"]
            and drains[0]["source_eof"] and not drains[0]["cutoff"]
            and drains[0]["source_read_samples"] == drains[0]["sink_accepted_samples"]
            == session["source_read_samples"] > 0)
        deliveries = [r["delivery_receipt"] for r in own if r["event"] == "dictation_output_delivery"]
        if paste_shortcuts is not None:
            checks["single_sent_unverified_paste"] &= (
                len(deliveries) == 1 and deliveries[0].get("sent") is True
                and deliveries[0].get("status") == "sent_unverified"
                and deliveries[0].get("final_transport") == "pid_paste"
                and not deliveries[0].get("has_rejection", False)
                and not any(key.startswith("rejection_") for key in deliveries[0]))
        else:
            checks["single_confirmed_delivery"] &= (
                len(deliveries) == 1 and deliveries[0].get("sent") is True
                and deliveries[0]["status"] == "confirmed_inserted")
    checks["local_history"] = (
        len(history) == len(sessions) and all(
            r.get("tool_id") == "voice-local-asr" and r.get("transcript_source") == "provider"
            and r.get("transcript_plugin_id") == "localasr/" + model and r.get("transcript") for r in history)
        and "".join(r["transcript"] for r in history) == appended)
    return checks


def local_acceptance_bounds(state):
    try:
        start = dt.datetime.fromisoformat(state["local_start"])
        end = dt.datetime.fromisoformat(state["local_end"])
    except (KeyError, TypeError, ValueError) as error:
        raise RuntimeError("local ASR acceptance needs a saved start and cleanup boundary") from error
    if (start.tzinfo is None or start.utcoffset() is None or end.tzinfo is None
            or end.utcoffset() is None or start > end):
        raise RuntimeError("local ASR acceptance has an invalid time boundary")
    return start.astimezone(dt.timezone.utc), end.astimezone(dt.timezone.utc)


def freeze_local_cleanup_boundary(directory, state):
    if not state.get("local_start") or state.get("local_end"):
        return
    state["local_end"] = dt.datetime.now(dt.timezone.utc).isoformat()
    write(directory / "state.json", state)


def paste_history_matches(directory, record):
    path = directory / "outcome.json"
    if (directory.name != record.get("id") or not record.get("started_at")
            or path.is_symlink() or not path.is_file() or path.stat().st_size > 1024):
        return False
    return read(path) == {"version": 1, "id": record["id"], "started_at": record["started_at"],
                          "delivery": "sent_unverified"}


def assess_local_delivery(state, voice, final, timeline):
    data = Path.home() / "Library/Application Support/MiMac Dev"
    pid = state["app_pid"]
    start, end = local_acceptance_bounds(state)
    rows = read_trace(data / "audio-session.log", pid, start, end)
    attach_recognition_metrics(rows, data / "audio-session-metrics.log", pid, start, end)
    history, outcomes = [], []
    for path in (data / "DictationHistory").glob("*/record.json"):
        if path.is_symlink() or path.parent.is_symlink() or path.stat().st_mtime < start.timestamp():
            continue
        record = read(path)["record"]
        # The history worker can flush during quit. Bound the logical
        # start and end as well as the independently timestamped delivery.
        if (record.get("ended_at") and start <= dt.datetime.fromisoformat(record["started_at"])
                <= dt.datetime.fromisoformat(record["ended_at"]) <= end):
            history.append(record)
            if state.get("paste_field"):
                outcomes.append(paste_history_matches(path.parent, record))
    history.sort(key=lambda r: dt.datetime.fromisoformat(r["started_at"]))
    appended = final["text"].removeprefix(state["baseline_text"])
    shortcuts = final.get("paste_shortcuts", -1) if state.get("paste_field") else None
    checks = local_delivery_checks(voice, rows, history, state["local_model"], appended, shortcuts)
    if state.get("paste_field"):
        checks["history_paste_outcome"] = outcomes == [True]
    bounded_timeline = [row for row in timeline if (at := timeline_time(row)) is not None
                        and start.timestamp() <= at <= end.timestamp()]
    checks["direct_input_source_unchanged"] = bool(bounded_timeline) and all(
        row.get("field", {}).get("input_source_id") == state["direct_input_source"] for row in bounded_timeline)
    return checks


def prepare(args):
    expected_texts = planned_text_values(getattr(args, "expected_text", None))
    paste_field = getattr(args, "paste_field", False)
    validate_paste_field_plan(expected_texts, paste_field)
    CACHE.mkdir(parents=True, exist_ok=True)
    directory = Path(tempfile.mkdtemp(prefix="run-", dir=CACHE))
    stage = "preflight"
    state = {"schema": 1, "run": str(directory), "status": "PREPARING", "source_check": args.source_check,
             "expected_text": "".join(expected_texts) if expected_texts else None}
    if len(expected_texts) > 1:
        state["expected_texts"] = expected_texts
    write(directory / "state.json", state)
    try:
        # Validate the written plan before building or touching any application.
        for expected_text in expected_texts:
            assess_utterance("", "", expected_text)
        if sys.platform != "darwin":
            raise RuntimeError("macOS required")
        dev_receipt = getattr(args, "fixed_dev_receipt", None)
        app_name = "MiMac Dev" if dev_receipt else "MiMac"
        user_data = Path.home() / "Library/Application Support" / app_name
        tools = read(user_data / "tools.json")
        tool = tools.get("current")
        if paste_field:
            if tool != "voice-local-asr":
                raise RuntimeError("paste-field requires local recognition")
            state["paste_field"] = True
        if tool not in tools.get("enabled", []):
            raise RuntimeError("current voice tool is not enabled")
        expected_source = TOOL_INPUT_SOURCES.get(tool)
        if tool == "voice-local-asr":
            if not dev_receipt or args.target_pid is not None or args.audio_backend is not None:
                raise RuntimeError("local ASR requires fixed Dev with no external target or audio override")
            if not expected_texts or not read(user_data / "preferences.json").get("keep_dictation_text"):
                raise RuntimeError("local delivery verification needs a planned sentence and enabled text history")
        elif tool not in [*TOOL_INPUT_SOURCES, "voice-apple-speech", "voice-hex-stream"]:
            raise RuntimeError("this tool has no acceptance contract yet")
        if tool in TOOL_INPUT_SOURCES and not args.target_pid:
            raise RuntimeError("--target-pid is required for input-method receiver evidence")
        if args.target_pid is not None and args.target_pid <= 0:
            raise RuntimeError("target PID must be positive")
        beta_manifest_path = getattr(args, "installed_beta_manifest", None)
        backend = args.audio_backend
        if dev_receipt and (beta_manifest_path or args.reuse_build or args.previous_run):
            raise RuntimeError("fixed Dev cannot be combined with an installed Beta or source-build reuse")
        if beta_manifest_path and (backend is not None or args.reuse_build or args.previous_run):
            raise RuntimeError("installed Beta cannot use a backend override or source-build reuse")
        if (not beta_manifest_path and tool in TOOL_INPUT_SOURCES and backend != "mimac-compat"
                and not (dev_receipt and backend is None)):
            raise RuntimeError("input-method route requires explicit --audio-backend mimac-compat")
        recovery = user_data / "voice-mapping-recovery.plist"
        if recovery.exists():
            raise RuntimeError("disable the remote and finish its cleanup before building")
        if tool == "voice-hex-stream":
            if args.target_pid is not None or args.audio_backend is not None:
                raise RuntimeError("Hex uses its local stream, omit --target-pid and --audio-backend")
            stage = "hex_engine_readiness"
            # Reserve and immediately cancel an empty stream before taking the device.
            # /capabilities alone is also true when the engine has no loaded model.
            try:
                run(args.go or os.environ.get("MIMAC_GO", "go"), "-C", ROOT, "run", "./script/fixtures/hex-ready", timeout=30,
                    stderr=subprocess.STDOUT, env={**os.environ, "GOWORK": "off"})
            except subprocess.CalledProcessError as error:
                raise RuntimeError(error.output.strip() or "Hex readiness probe failed") from error
            write(directory / "hex-before.json", {"empty_stream_created_and_cancelled": True})
        if beta_manifest_path:
            stage = "installed_beta_identity"
            bundle = INSTALLED_BETA
            if bundle != bundle.resolve():
                raise RuntimeError("installed Beta path is not canonical")
            beta_manifest = verify_installed_beta(beta_manifest_path, bundle)
            write(directory / "release-manifest.json", beta_manifest)
        elif dev_receipt:
            stage = "fixed_dev_identity"
            bundle, arch = verify_fixed_dev(dev_receipt)
            if tool == "voice-local-asr":
                stage = "local_model"
                state["local_model"] = fixed_dev_local_model(
                    args.go or os.environ.get("MIMAC_GO", "go"), user_data / "asr-plugins", bundle)
            stage = "device_handoff"
            require_device_handoff()
        else:
            go = args.go or os.environ.get("MIMAC_GO", "go")
            arch = run(go, "env", "GOARCH").strip()
            bundle = ROOT / f"dist/darwin-{arch}/MiMac.app"
        executable = bundle / "Contents/MacOS" / app_name
        if args.reuse_build:
            if not args.previous_run:
                raise RuntimeError("--reuse-build requires --previous-run to prove the fixed bundle is unchanged")
            previous = read(args.previous_run / "identity.json")
            for name, expected in previous["bundle"].items():
                if digest(bundle / name) != expected:
                    raise RuntimeError(f"fixed bundle changed since previous run: {name}")
        if bundle.exists() and not args.reuse_build and not beta_manifest_path and not dev_receipt:
            stage = "backup"
            run("ditto", "-c", "-k", "--sequesterRsrc", "--keepParent", bundle, directory / "previous-app.zip")
        stage = "installed_beta_launch" if beta_manifest_path else "build"
        with (directory / "build.log").open("w") as log:
            app_arguments = ["--show-settings", "--host-report", str(directory / "host.json"), "--voice-overlay-report", str(directory / "voice.json")]
            if not beta_manifest_path and (not dev_receipt or backend is not None):
                app_arguments += ["--audio-backend", backend or ""]
            if args.source_check:
                app_arguments += ["--source-check-report", str(directory / "source-check.json")]
            if beta_manifest_path:
                if exact_pids(executable):
                    raise RuntimeError("quit the installed Beta before starting its acceptance run")
                run("open", "-n", "--stdout", directory / "stdout.log", "--stderr", directory / "stderr.log", bundle, "--args", *app_arguments)
            elif dev_receipt:
                stage = "fixed_dev_launch"
                if exact_pids(executable):
                    raise RuntimeError("quit the already running Dev before starting the device test")
                launch_development(
                    bundle, ROOT, arch,
                    ["-n", "--stdout", str(directory / "stdout.log"), "--stderr", str(directory / "stderr.log")],
                    ["--device-access", *app_arguments], device_access=True,
                )
            elif args.reuse_build:
                if exact_pids(executable):
                    raise RuntimeError("finish the previous App run before reusing its fixed binary")
                stage = "fixed_bundle_verification"
                subprocess.run([sys.executable, str(ROOT / "script/check_app_identity.py"), "--project-root", str(ROOT), "--arch", arch], stdout=log, stderr=subprocess.STDOUT, check=True)
                subprocess.run([sys.executable, str(ROOT / "script/verify_app_bundle.py"), str(bundle), "--arch", arch], stdout=log, stderr=subprocess.STDOUT, check=True)
                run("open", "-n", "--stdout", directory / "stdout.log", "--stderr", directory / "stderr.log", bundle, "--args", *app_arguments)
            else:
                environment = dict(os.environ, MIMAC_GO=go, MIMAC_RUN_STDOUT=str(directory / "stdout.log"), MIMAC_RUN_STDERR=str(directory / "stderr.log"))
                subprocess.run([str(ROOT / "script/build_and_run.sh"), "run", "--", *app_arguments], env=environment, cwd=ROOT, stdout=log, stderr=subprocess.STDOUT, check=True)
        app_pid = wait_for(lambda: one_pid(executable))
        state.update(app_pid=app_pid, app_executable=str(executable), app_bundle=str(bundle), tool=tool, input_source=expected_source, target_pid=args.target_pid, audio_backend=backend)
        if beta_manifest_path:
            state.update(lane="installed-beta", release_revision=beta_manifest["source"]["revision"])
        elif dev_receipt:
            state.update(lane="fixed-dev", architecture=arch)
        write(directory / "state.json", state)  # Persist process ownership before further probes.
        stage = "freeze"
        source_files = run("git", "-C", ROOT, "ls-files", "-co", "--exclude-standard").splitlines()
        resources = bundle / "Contents/Resources"
        native_payloads = [*resources.glob("*.dylib"), *(resources / "OfflineASR").rglob("*")]
        write(directory / "identity.json", {
            "head": run("git", "-C", ROOT, "rev-parse", "HEAD").strip(),
            "dirty": run("git", "-C", ROOT, "status", "--porcelain"),
            "sources": {name: digest(ROOT / name) for name in sorted(set(source_files)) if (ROOT / name).is_file()},
            "bundle": ({"Contents/" + name: sha for name, sha in beta_manifest["sha256"].items()} if beta_manifest_path else
                       {str(p.relative_to(bundle)): digest(p) for p in [executable, *sorted(native_payloads)] if p.is_file()}),
            "app_pid": app_pid, "executable_inode": executable.stat().st_ino,
            "system": run("sw_vers"),
        })
        mapped = run("lsof", "-a", "-p", app_pid, "-d", "txt", "-Fi")
        if f"i{executable.stat().st_ino}" not in mapped.splitlines():
            raise RuntimeError("App PID does not map the frozen executable inode")
        stage = "diagnostic_tools"
        fixture = CACHE / "MiMacLiveSpeechHost.app"
        host_exe = fixture / "Contents/MacOS/MiMacLiveSpeechHost"
        if exact_pids(host_exe):
            raise RuntimeError("another live acceptance fixture is active; finish it first")
        host_exe.parent.mkdir(parents=True, exist_ok=True)
        (fixture / "Contents/Info.plist").write_bytes(plistlib.dumps({"CFBundleIdentifier": "dev.mimac.verification.live-speech", "CFBundleExecutable": host_exe.name, "CFBundleName": "MiMac 语音验收", "CFBundlePackageType": "APPL", "NSHighResolutionCapable": True}))
        probe = CACHE / "LiveAcceptanceAX"
        frozen = directory / "diagnostic-sources"
        frozen.mkdir()
        for name in ["LiveSpeechHost.swift", "LiveAcceptanceAX.swift"]:
            (frozen / name).write_bytes((SOURCES / name).read_bytes())
        run("swiftc", frozen / "LiveSpeechHost.swift", "-o", host_exe)
        run("swiftc", frozen / "LiveAcceptanceAX.swift", "-o", probe)
        run("codesign", "--force", "--sign", "-", fixture, stderr=subprocess.STDOUT)
        state.update(probe=str(probe), fixture_executable=str(host_exe), fixture_bundle=str(fixture))
        write(directory / "diagnostics.json", {"host_sha256": digest(host_exe), "probe_sha256": digest(probe), "compiled_sources": {p.name: digest(p) for p in frozen.glob("*.swift")}})
        stage = "permission_and_connection"
        # --show-settings starts on Key Mapping, which owns the remote toggle.
        enable_mapping_remote(probe, app_pid, directory / "permission-check.json")
        def connected():
            log = (directory / "stderr.log").read_text() if (directory / "stderr.log").exists() else ""
            # Persistent errors are recorded, never worked around by another toggle.
            return route_ready(log)
        wait_for(connected, 15)
        if args.source_check and "source check: model_ready=true" not in (directory / "stderr.log").read_text():
            raise RuntimeError("local source-check model was not verified ready")
        stage = "target_idle"
        if args.target_pid:
            target = json.loads(run(probe, args.target_pid, "audio", timeout=3))
            validate_audio_target(target, args.target_pid, expected_source.removesuffix(".pinyin"))
            write(directory / "target-before.json", target)
            target_executable = Path(run("ps", "-p", args.target_pid, "-o", "comm=").strip())
            state.update(target_executable=str(target_executable), target_executable_sha256=digest(target_executable))
        stage = "fixture_prepare"
        field = directory / "field"
        field.mkdir()
        state.update(field=str(field))
        write(directory / "state.json", state)
        fixture_args = ["--paste-field"] if state.get("paste_field") else []
        run("open", "-n", fixture, "--args", field, *fixture_args)
        fixture_pid = wait_for(lambda: one_pid(host_exe))
        state.update(fixture_pid=fixture_pid)
        write(directory / "state.json", state)
        wait_for(lambda: (field / "pid").exists())
        ready = prepare_fixture(field, fixture_pid, expected_source)
        if state.get("paste_field"):
            capability = json.loads(run(probe, fixture_pid, "paste-capability", timeout=8))
            write(directory / "paste-capability.json", capability)
            if (not ready.get("paste_field") or ready.get("paste_shortcuts") != 0
                    or capability.get("pid") != fixture_pid or capability.get("paste_only") is not True):
                raise RuntimeError("fixture must expose a selection without direct editing or marker support")
        if tool == "voice-local-asr":
            if not ready.get("input_source_id") or read(user_data / "tools.json").get("current") != tool:
                raise RuntimeError("local recognition selection or direct input source is unavailable")
            state.update(direct_input_source=ready["input_source_id"], local_start=dt.datetime.now(dt.timezone.utc).isoformat())
        if not route_ready((directory / "stderr.log").read_text()):
            raise RuntimeError("audio route changed during fixture preparation")
        state.update(fixture_pid=fixture_pid, field=str(field), baseline_text=ready["text"])
        write(directory / "prepared.json", ready)
        stage = "observe"
        state["observer_schema"] = 2
        write(directory / "state.json", state)
        with (directory / "observer.log").open("w") as log:
            observer = subprocess.Popen([sys.executable, str(Path(__file__).resolve()), "observe", str(directory)], stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
        state.update(observer_pid=observer.pid)
        write(directory / "state.json", state)
        def sampled():
            if observer.poll() is not None:
                raise RuntimeError("observer exited before first sample")
            paths = ["timeline.jsonl"] + (["target-timeline.jsonl"] if args.target_pid else [])
            return all((directory / path).is_file() and (directory / path).stat().st_size for path in paths)
        wait_for(sampled)
        current_observation(directory, state)
        state.update(status="READY", stage="awaiting_user", note="No microphone or shortcut was triggered. Keep this fixture focused while testing.")
        write(directory / "state.json", state)
        print(json.dumps(state, ensure_ascii=False))
        return 0
    except Exception as error:
        state.update(status="BLOCKED", stage=stage, error=str(error), note="Do not notify the user to press. Inspect this stage, then use finish to retire owned processes; permission refresh requires the App stopped.")
        write(directory / "state.json", state)
        print(json.dumps(state, ensure_ascii=False))
        return 1


def observe(directory):
    directory = Path(directory)
    state = read(directory / "state.json")
    result_path = directory / "observer-result.json"
    write(result_path, {"status": "RUNNING", "worker_joined": False})
    try:
        run_observer(
            directory, state,
            read_fixture=lambda value: command(value["field"], "snapshot"),
            read_target=(lambda value: json.loads(run(value["probe"], value["target_pid"], "audio", timeout=3))) if state.get("target_pid") else None,
            stop=lambda: (directory / "stop-observer").exists(),
            max_duration=1800,
        )
    except BaseException as error:
        write(result_path, {"status": "FAILED", "worker_joined": False, "error": str(error)})
        raise
    write(result_path, {"status": "STOPPED", "worker_joined": True, "time": time.time()})


def target_interval(row):
    # New rows bound the actual query. Legacy rows have only their recorded time.
    start, end = row.get("query_start_time", row.get("time", 0)), row.get("query_end_time", row.get("time", 0))
    if any(type(value) not in (int, float) or not math.isfinite(value) for value in (start, end)):
        raise RuntimeError("target query timestamps are unverified")
    return start, end


def fresh_target(rows, now):
    if not rows:
        raise RuntimeError("no target audio observation yet")
    row = rows[-1]
    start, end = target_interval(row)
    if "error" in row or row.get("status", "ok") != "ok" or not (0 <= now - end <= .5 and start <= end <= now):
        raise RuntimeError("target audio observation is stale or failed")
    return row["target"]


def assess(host, voice, baseline, final, timeline, expected_source, fixture_pid=None, target_timeline=None, expected_text=None, expected_texts=None, final_field=None, focus_through=None, expected_target_pid=None):
    planned = planned_text_values(expected_texts if expected_texts is not None else expected_text)
    if len(planned) > 1:
        return assess_planned_sessions(host, voice, baseline, final, timeline, expected_source,
                                       fixture_pid, target_timeline, planned, final_field, expected_target_pid)
    expected_text = planned[0] if planned else None
    checks = {"normal_exit": host.get("normal_exit") is True, "keys_released": host.get("core", {}).get("pressed") == 0, "new_text": isinstance(final, str) and final.startswith(baseline) and len(final) > len(baseline)}
    sessions = voice.get("io", {}).get("sessions", [])
    checks["sessions_present"] = bool(sessions)
    checks["single_planned_session"] = len(sessions) == 1
    checks["audio_delivery"] = inspect_voice_report(voice)["local_delivery"] == "complete"
    coverage = []
    for session in sessions:
        start = dt.datetime.fromisoformat(session["first_started_at"]).timestamp()
        end = dt.datetime.fromisoformat(session["last_finished_at"]).timestamp()
        commits = [row.get("time", 0) for row in timeline if row.get("time", 0) >= start and isinstance(row.get("field", {}).get("text"), str) and row["field"]["text"].startswith(baseline) and len(row["field"]["text"]) > len(baseline) and row["field"].get("has_marked_text") is False]
        if commits:
            end = max(end, min(commits))
        if focus_through is not None:
            end = max(end, focus_through)
        samples = [x for x in timeline if start - .3 <= x.get("time", 0) <= end + .3]
        times = sorted(x["time"] for x in samples)
        covers_interval = bool(times) and times[0] <= start + .3 and times[-1] >= end - .3 and all(b - a <= .5 for a, b in zip(times, times[1:]))
        losses = (row.get("field", {}).get("last_key_window_loss_time") for row in samples)
        lost_key_window = any(isinstance(loss, (int, float)) and start <= loss <= end for loss in losses)
        coverage.append(covers_interval and not lost_key_window and all(x.get("field", {}).get("focused") is True and x["field"].get("app_active") is True and x["field"].get("window_title") == "MiMac 语音验收" and x["field"].get("frontmost_pid") == x["field"].get("pid") and (fixture_pid is None or x["field"].get("pid") == fixture_pid) and (not expected_source or x["field"].get("input_source_id") == expected_source) and "error" not in x for x in samples))
    checks["session_focus_evidence"] = bool(coverage) and all(coverage)
    if expected_source:
        target_rows = timeline if target_timeline is None else target_timeline
        bundle = expected_source.removesuffix(".pinyin")
        checks["target_route_evidence"] = bool(sessions) and all(
            any(
                dt.datetime.fromisoformat(s["first_started_at"]).timestamp() <= target_interval(row)[0] <= target_interval(row)[1] <= dt.datetime.fromisoformat(s["last_finished_at"]).timestamp()
                and "error" not in row and row.get("status", "ok") == "ok"
                and row.get("target", {}).get("bundle_id") == bundle
                and row.get("target", {}).get("running_input_status") == 0
                and row.get("target", {}).get("running_input") == 1
                and [d.get("uid") for d in row.get("target", {}).get("input_devices", [])] == ["dev.mimac.audio.compat.v1"]
                for row in target_rows
            ) for s in sessions
        )
    utterance = assess_utterance(baseline, final, expected_text)
    if expected_text is not None:
        checks["planned_text_complete"] = utterance["status"] == "PASS"
    return {"status": "PASS" if all(checks.values()) else "NOT_PASSED", "checks": checks, "utterance": utterance, "scope": "one planned voice session: actual text append, local audio acceptance, bounded sampled focus and cleanup; optional exact planned utterance, not every target-consumed sample, general ASR accuracy or Siri appearance"}


def session_bounds(session):
    return (dt.datetime.fromisoformat(session["first_started_at"]).timestamp(),
            dt.datetime.fromisoformat(session["last_finished_at"]).timestamp())


def timeline_time(row):
    value = row.get("time", row.get("field", {}).get("time", 0))
    if type(value) not in (int, float) or not math.isfinite(value):
        return None
    return value


def committed_text(row):
    field = row.get("field", {})
    return (isinstance(field.get("text"), str)
            and field.get("has_marked_text") is False
            and field.get("status", "ok") == "ok")


def committed_field_is_focused(field, expected_source, fixture_pid):
    return (field.get("focused") is True and field.get("app_active") is True
            and field.get("window_title") == "MiMac 语音验收"
            and field.get("frontmost_pid") == field.get("pid")
            and (fixture_pid is None or field.get("pid") == fixture_pid)
            and (not expected_source or field.get("input_source_id") == expected_source))


def session_target_pid_evidence(rows, session, expected_target_pid):
    if expected_target_pid is None:
        return False
    start, end = session_bounds(session)
    for row in rows:
        query_start, query_end = target_interval(row)
        target = row.get("target", {})
        if (start <= query_start <= query_end <= end
                and "error" not in row and row.get("status", "ok") == "ok"
                and target.get("reported_pid") == expected_target_pid
                and target.get("target_pid", expected_target_pid) == expected_target_pid):
            return True
    return False


def assess_planned_sessions(host, voice, baseline, final, timeline, expected_source,
                            fixture_pid, target_timeline, planned, final_field, expected_target_pid):
    sessions = voice.get("io", {}).get("sessions", [])
    voice_inspection = inspect_voice_report(voice)
    checks = {
        "normal_exit": host.get("normal_exit") is True,
        "keys_released": host.get("core", {}).get("pressed") == 0,
        "new_text": isinstance(final, str) and final.startswith(baseline) and len(final) > len(baseline),
        "sessions_present": bool(sessions),
        "planned_session_count_matches": len(sessions) == len(planned),
        "audio_delivery": voice_inspection["local_delivery"] == "complete",
    }
    if sessions:
        identities = [(s.get("generation"), s.get("session")) for s in sessions]
        checks["distinct_same_generation_sessions"] = (
            len(set(identities)) == len(sessions)
            and len({generation for generation, _ in identities}) == 1
        )
        bounds = [session_bounds(session) for session in sessions]
        checks["sessions_sequential"] = all(
            bounds[index][0] <= bounds[index][1]
            and (index + 1 == len(bounds) or bounds[index][1] <= bounds[index + 1][0])
            for index in range(len(bounds))
        )
    else:
        checks["distinct_same_generation_sessions"] = False
        checks["sessions_sequential"] = False

    utterances = []
    previous_text = baseline
    for index, expected in enumerate(planned):
        if index >= len(sessions):
            utterances.append({"index": index + 1, "status": "NOT_PASSED",
                               "reason": "planned session is missing", "expected": expected})
            continue
        session = sessions[index]
        start, end = session_bounds(session)
        next_start = session_bounds(sessions[index + 1])[0] if index + 1 < len(sessions) else None
        rows = []
        for row in timeline:
            stamp = timeline_time(row)
            if stamp is not None and start - .3 <= stamp and (next_start is None or stamp < next_start):
                rows.append(row)

        checkpoint = None
        if next_start is not None:
            candidates = [row for row in rows if start <= timeline_time(row) < next_start and committed_text(row)]
            if candidates:
                checkpoint = max(candidates, key=timeline_time)
            segment_final = checkpoint.get("field", {}).get("text") if checkpoint else None
        else:
            segment_final = final
            if final_field and committed_text({"field": final_field}):
                checkpoint = {"time": final_field.get("time", final_field.get("timestamp", 0)),
                              "field": final_field}

        session_report = {**voice, "io": {**voice.get("io", {}), "sessions": [session]}}
        session_local = inspect_voice_report(session_report)["sessions"][0]
        checkpoint_time = timeline_time(checkpoint) if checkpoint else None
        segment = assess(host, session_report, previous_text, segment_final, rows,
                         expected_source, fixture_pid, target_timeline, expected_text=expected,
                         focus_through=checkpoint_time if next_start is not None else None)
        focus_at_commit = bool(checkpoint) and committed_field_is_focused(
            checkpoint.get("field", {}), expected_source, fixture_pid)
        committed_before_next = (next_start is not None and (
            checkpoint is not None
            and timeline_time(checkpoint) is not None
            and timeline_time(checkpoint) < next_start
            and committed_text(checkpoint)
            and focus_at_commit
            and segment["utterance"]["status"] == "PASS"
        ))
        session_checks = segment.get("checks", {})
        target_rows = timeline if target_timeline is None else target_timeline
        target_pid_evidence = (session_target_pid_evidence(target_rows, session, expected_target_pid)
                               if expected_source else "NOT_APPLICABLE")
        utterance = {
            "index": index + 1,
            "session": session.get("session"),
            "generation": session.get("generation"),
            "status": "PASS" if segment["status"] == "PASS" and (next_start is None or committed_before_next) else "NOT_PASSED",
            "actual_audio": session_local,
            "target_route_evidence": (session_checks.get("target_route_evidence")
                                      if expected_source else "NOT_APPLICABLE"),
            "target_pid_evidence": target_pid_evidence,
            "focus_evidence": session_checks.get("session_focus_evidence", False) and (next_start is None or focus_at_commit),
            "committed_before_next_session": committed_before_next if next_start is not None else None,
            "final_text_committed": (None if next_start is not None else (
                final_field is not None and final_field.get("text") == final
                and committed_text({"field": final_field})
                and committed_field_is_focused(final_field, expected_source, fixture_pid)
            )),
            "text": segment["utterance"],
            "checks": session_checks,
        }
        utterances.append(utterance)
        if segment["utterance"]["status"] == "PASS" and isinstance(segment_final, str):
            previous_text = segment_final
        else:
            # Do not let a later correct total append hide a missed prior boundary.
            previous_text = segment_final if isinstance(segment_final, str) else previous_text

    checks["session_audio_evidence"] = len(utterances) == len(planned) and all(
        item.get("actual_audio", {}).get("local_delivery") == "complete"
        and item.get("actual_audio", {}).get("source_samples", 0) > 0
        for item in utterances
    )
    checks["session_focus_evidence"] = len(utterances) == len(planned) and all(
        item.get("focus_evidence") is True for item in utterances
    )
    if expected_source:
        checks["target_route_evidence"] = len(utterances) == len(planned) and all(
            item.get("target_route_evidence") is True and item.get("target_pid_evidence") is True
            for item in utterances
        )
    prior_utterances = utterances[:-1]
    checks["committed_before_next_session"] = len(utterances) == len(planned) and all(
        item.get("committed_before_next_session") is True for item in prior_utterances
    )
    checks["final_text_committed"] = bool(utterances) and utterances[-1].get("final_text_committed") is True
    checks["planned_text_complete"] = len(utterances) == len(planned) and all(
        item.get("text", {}).get("status") == "PASS" for item in utterances
    )
    return {
        "status": "PASS" if all(checks.values()) else "NOT_PASSED",
        "checks": checks,
        "utterance": {"status": "PASS" if checks["planned_text_complete"] else "NOT_PASSED",
                      "expected": planned, "scope": "each planned phrase is checked against its own session boundary"},
        "planned_utterances": utterances,
        "scope": "predeclared voice sessions: each session's source PCM delivery, target route when applicable, sampled focus, exact committed text before the next session and final append; not every target-consumed sample, general ASR accuracy or Siri appearance",
    }


def assess_source_diagnostic(diagnostic, voice):
    sessions = voice.get("io", {}).get("sessions", [])
    if len(sessions) != 1:
        return False
    session = sessions[0]
    expected = session.get("source_read_samples", 0)
    stats = diagnostic.get("stats", {})
    return (
        expected > 0
        and diagnostic.get("session_count") == 1
        and diagnostic.get("session_token_id") == session.get("session")
        and diagnostic.get("device_generation") == session.get("generation")
        and diagnostic.get("source_eof") is True
        and diagnostic.get("source_close_succeeded") is True
        and diagnostic.get("complete_capture") is True
        and diagnostic.get("replay_started") is True
        and diagnostic.get("replay_completed") is True
        and diagnostic.get("replay_sample_count") == expected
        and stats.get("ObservedSamples") == stats.get("RetainedSamples") == expected
        and stats.get("OverflowSamples") == 0
        and not diagnostic.get("errors")
        and not diagnostic.get("apple_sink_retained")
    )


def observer_alive(directory, pid):
    result = subprocess.run(["ps", "-p", str(pid), "-o", "args="], capture_output=True, text=True, timeout=3)
    return result.returncode == 0 and str(directory) in result.stdout and "live_acceptance.py observe" in result.stdout


def status(directory):
    directory, state = managed_run(directory)
    if state.get("status") != "READY":
        raise RuntimeError("prepared App/fixture run is not active")
    latest = current_observation(directory, state)
    print(json.dumps({"status": "READY", "run": str(directory), "observation": latest}, ensure_ascii=False))
    return 0


def latest_field_observation(path, after_ns=None):
    # Only the observer writes fixture commands. Require a sample begun
    # after the mapping check without trying to acquire focus.
    def sample():
        rows = path.read_text().splitlines()
        if not rows:
            raise RuntimeError("no live observation yet")
        latest = json.loads(rows[-1])
        if "error" in latest:
            raise RuntimeError("live observation is stale or failed")
        if after_ns is not None and latest.get("field_query_start_monotonic_ns", 0) < after_ns:
            return None
        if not 0 <= time.time() - latest["time"] <= .5:
            raise RuntimeError("live observation is stale or failed")
        return latest
    return wait_for(sample, seconds=.5)


def current_observation(directory, state):
    if exact_pids(state["app_executable"]) != [state["app_pid"]] or exact_pids(state["fixture_executable"]) != [state["fixture_pid"]]:
        raise RuntimeError("prepared App/fixture run is not active")
    if state.get("observer_schema") == 2:
        if not state.get("observer_pid") or not observer_alive(directory, state["observer_pid"]) or read(directory / "observer-result.json").get("status") != "RUNNING":
            raise RuntimeError("live observer is not running")
    if state.get("local_start"):
        mapping = json.loads(run(state["probe"], state["app_pid"], "snapshot", timeout=8))
        write(directory / "mapping-now.json", mapping)
        check_idle_mapping(mapping, state["app_pid"])
    after_ns = time.monotonic_ns() if state.get("local_start") else None
    latest = latest_field_observation(directory / "timeline.jsonl", after_ns)
    check_fixture(latest["field"], state["fixture_pid"], state.get("input_source") or state.get("direct_input_source"))
    if not route_ready((directory / "stderr.log").read_text()):
        raise RuntimeError("current audio connection is not ready")
    if state.get("target_pid"):
        if digest(state["target_executable"]) != state["target_executable_sha256"]:
            raise RuntimeError("target executable changed after preparation")
        target_path = directory / "target-timeline.jsonl"
        target_rows = [json.loads(line) for line in target_path.read_text().splitlines()] if target_path.exists() else [latest]
        target = fresh_target(target_rows, time.time())
        validate_audio_target(target, state["target_pid"], state["input_source"].removesuffix(".pinyin"))
        latest = {**latest, "target": target, "target_observation": target_rows[-1]}
    return latest


def managed_run(directory):
    directory = Path(directory).resolve()
    if directory.parent != CACHE.resolve():
        raise RuntimeError("not a managed live-acceptance run")
    state = read(directory / "state.json")
    if Path(state.get("run", "")).resolve() != directory:
        raise RuntimeError("run identity mismatch")
    if state.get("app_executable"):
        executable = Path(state["app_executable"]).resolve()
        expected_name = "MiMac"
        if state.get("lane") == "installed-beta":
            if executable != INSTALLED_BETA / "Contents/MacOS/MiMac" or Path(state["app_bundle"]) != INSTALLED_BETA:
                raise RuntimeError("unexpected installed Beta path")
        elif state.get("lane") == "fixed-dev":
            bundle = fixed_dev_bundle(state.get("architecture"))
            expected_name = "MiMac Dev"
            if executable != bundle / "Contents/MacOS" / expected_name or Path(state["app_bundle"]) != bundle:
                raise RuntimeError("unexpected fixed Dev path")
        else:
            executable.relative_to((ROOT / "dist").resolve())
        if executable.name != expected_name or executable.parent.name != "MacOS":
            raise RuntimeError("unexpected App executable")
    return directory, state


def stop_observer(directory, state, errors):
    write(directory / "stop-observer", {"at": time.time()})
    pid = state.get("observer_pid")
    if not pid:
        return True

    def alive():
        return observer_alive(directory, pid)

    try:
        if not alive():
            return True
        try:
            # A fixture RPC (3s) plus target-worker join (4s) may be active.
            wait_for(lambda: not alive(), 8)
            return True
        except Exception as error:
            errors.append("observer graceful cleanup: " + str(error))
        try:
            if alive():
                # Only this diagnostic session group; never the MyGo App/target.
                if os.getpgid(pid) != pid:
                    raise RuntimeError("observer session group identity mismatch")
                if alive():
                    os.killpg(pid, signal.SIGTERM)
                wait_for(lambda: not alive(), 2)
        except ProcessLookupError:
            pass  # Exited between identity check and process-group lookup.
        except Exception as error:
            errors.append("observer forced cleanup: " + str(error))
        return not alive()
    except Exception as error:
        errors.append("observer cleanup identity: " + str(error))
        return False


def finish(directory):
    directory, state = managed_run(directory)
    if state.get("status") == "FINISHED":
        result = read(directory / "acceptance.json")
        print(json.dumps(result, ensure_ascii=False))
        return 0 if result["status"] == "PASS" else 1
    if state.get("status") == "BLOCKED" and not any(
            state.get(key) for key in ("app_pid", "fixture_pid", "observer_pid")):
        result = {
            "status": "NOT_PASSED", "stage": state.get("stage"), "error": state.get("error"),
            "remaining_app_pids": [], "remaining_fixture_pids": [],
        }
        write(directory / "acceptance.json", result)
        state.update(status="FINISHED", acceptance=result["status"])
        write(directory / "state.json", state)
        print(json.dumps(result, ensure_ascii=False))
        return 1
    if state.get("app_bundle") and (directory / "identity.json").exists():
        identity = read(directory / "identity.json")
        for name, expected in identity["bundle"].items():
            if digest(Path(state["app_bundle"]) / name) != expected:
                raise RuntimeError("frozen bundle changed; preserve run before cleanup")
    freeze_local_cleanup_boundary(directory, state)
    errors = []
    if not stop_observer(directory, state, errors):
        # An active observer still owns fixture RPC. Never create a second writer.
        result = {"status": "NOT_PASSED", "stage": "observer_cleanup", "cleanup_errors": errors,
                  "remaining_app_pids": exact_pids(state["app_executable"]) if state.get("app_executable") else [],
                  "remaining_fixture_pids": exact_pids(state["fixture_executable"]) if state.get("fixture_executable") else []}
        write(directory / "acceptance.json", result)
        state.update(status="BLOCKED", stage="observer_cleanup", acceptance="NOT_PASSED")
        write(directory / "state.json", state)
        print(json.dumps(result, ensure_ascii=False))
        return 1
    final = None
    post_cleanup = None
    text_events = []
    fixture_owned = state.get("fixture_pid") and exact_pids(state["fixture_executable"]) == [state["fixture_pid"]]
    try:
        if fixture_owned:
            # A retry must not reclassify late text as pre-cleanup success.
            final_path = directory / "final-field.json"
            if final_path.exists():
                final = read(final_path)
            else:
                final = command(state["field"], "snapshot")
                write(final_path, final)
    except Exception as error:
        errors.append("final field: " + str(error))
    try:
        if state.get("app_pid") in exact_pids(state["app_executable"]):
            # App.OnBeforeQuit owns the audio shutdown. An AX remote stop here
            # races that same owner. MyGo's SECOND signal exits immediately,
            # so persist the attempt before sending and never send it twice.
            request_quit_once(directory, state["app_pid"])
            wait_for(lambda: state["app_pid"] not in exact_pids(state["app_executable"]), 45 if state.get("source_check") else 12)
    except Exception as error:
        errors.append("App cleanup: " + str(error))
    finally:
        if fixture_owned:
            try:
                post_cleanup = command(state["field"], "snapshot")
                write(directory / "post-cleanup-field.json", post_cleanup)
            except Exception as error:
                errors.append("post-cleanup field: " + str(error))
            # Keep a failed App's text client alive for late results/recovery.
            # A later finish waits on the original single quit, never signals twice.
            if state.get("app_pid") not in exact_pids(state["app_executable"]):
                try:
                    command(state["field"], "quit")
                    wait_for(lambda: state["fixture_pid"] not in exact_pids(state["fixture_executable"]), 5)
                except Exception as error:
                    errors.append("fixture cleanup: " + str(error))
            try:
                events_path = Path(state["field"]) / "events.jsonl"
                text_events = [json.loads(line) for line in events_path.read_text().splitlines()] if events_path.exists() else []
            except Exception as error:
                errors.append("text event evidence: " + str(error))
    try:
        def reports():
            try:
                return read(directory / "host.json"), read(directory / "voice.json")
            except (FileNotFoundError, json.JSONDecodeError):
                return None
        host, voice = wait_for(reports, 5)
        timeline_path = directory / "timeline.jsonl"
        timeline = [json.loads(line) for line in timeline_path.read_text().splitlines()] if timeline_path.exists() else []
        target_path = directory / "target-timeline.jsonl"
        target_timeline = [json.loads(line) for line in target_path.read_text().splitlines()] if target_path.exists() else None
        planned = expected_texts_from_state(state)
        result = assess(host, voice, state.get("baseline_text", ""), final.get("text") if final else None,
                        timeline, state.get("input_source"), state.get("fixture_pid"), target_timeline,
                        state.get("expected_text"), expected_texts=planned if len(planned) > 1 else None,
                        final_field=final, expected_target_pid=state.get("target_pid"))
        result["checks"]["final_text_settled"] = final is not None and final.get("has_marked_text") is False
        if state.get("local_start"):
            result["checks"].update(assess_local_delivery(state, voice, final, timeline))
        if state.get("target_pid") and state.get("probe"):
            target = json.loads(run(state["probe"], state["target_pid"], "audio", timeout=3))
            write(directory / "target-after.json", target)
            validate_audio_target(target, state["target_pid"], state["input_source"].removesuffix(".pinyin"))
        if state.get("source_check"):
            diagnostic = read(directory / "source-check.json")
            result["source_check"] = diagnostic
            result["checks"]["source_diagnostic_complete"] = assess_source_diagnostic(diagnostic, voice)
        if not all(result["checks"].values()):
            result["status"] = "NOT_PASSED"
    except Exception as error:
        result = {"status": "NOT_PASSED", "error": str(error), "stage": "report_analysis"}
    if state.get("observer_schema") == 2:
        try:
            observer = read(directory / "observer-result.json")
            result["observer"] = observer
            result.setdefault("checks", {})["observer_stopped_cleanly"] = observer.get("status") == "STOPPED" and observer.get("worker_joined") is True
        except Exception as error:
            result.setdefault("checks", {})["observer_stopped_cleanly"] = False
            errors.append("observer result: " + str(error))
        if not result["checks"]["observer_stopped_cleanly"]:
            result["status"] = "NOT_PASSED"
    result["text_evidence"] = summarize_text_evidence(state.get("baseline_text", ""), final, post_cleanup, text_events, state.get("fixture_pid"))
    if errors:
        result.update(status="NOT_PASSED", cleanup_errors=errors)
    result["remaining_app_pids"] = exact_pids(state["app_executable"]) if state.get("app_executable") else []
    result["remaining_fixture_pids"] = exact_pids(state["fixture_executable"]) if state.get("fixture_executable") else []
    if result["remaining_app_pids"] or result["remaining_fixture_pids"]:
        result["status"] = "NOT_PASSED"
    write(directory / "acceptance.json", result)
    if result["remaining_app_pids"] or result["remaining_fixture_pids"]:
        state.update(status="BLOCKED", stage="cleanup", acceptance=result["status"], note="Owned cleanup is pending. Preserve the fixture and original boundary; do not send a second quit signal.")
    else:
        state.update(status="FINISHED", acceptance=result["status"])
    write(directory / "state.json", state)
    print(json.dumps(result, ensure_ascii=False))
    return 0 if result["status"] == "PASS" else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    p = commands.add_parser("prepare", help="build, verify and prepare; no microphone/shortcut")
    p.add_argument("--go")
    p.add_argument("--paste-field", action="store_true", help="require one native paste shortcut per local session")
    p.add_argument("--expected-text", action="append", help="planned spoken sentence; repeat once per intended press for a multi-session run")
    p.add_argument("--source-check", action="store_true", help="explicit in-memory same-source local ASR diagnostic on App exit; never writes PCM")
    p.add_argument("--reuse-build", action="store_true", help="verify/relaunch the existing stopped binary after permission refresh; never rebuild")
    p.add_argument("--previous-run", type=Path, help="previous run whose bundle SHA values must match for --reuse-build")
    p.add_argument("--audio-backend", choices=["", "mimac-compat"])
    p.add_argument("--installed-beta-manifest", type=Path, help="verify the installed app against this release manifest; never build or override its audio backend")
    p.add_argument("--fixed-dev-receipt", type=Path, help="use the same verified Dev executable and its own settings for an explicit device handoff")
    p.add_argument("--target-pid", type=int)
    for action in ["observe", "finish", "status"]:
        commands.add_parser(action).add_argument("directory", type=Path)
    args = parser.parse_args()
    if args.action == "prepare":
        return prepare(args)
    if args.action == "observe":
        observe(args.directory)
        return 0
    if args.action == "status":
        return status(args.directory)
    return finish(args.directory)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (RuntimeError, OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        print(json.dumps({"status": "BLOCKED", "error": str(error)}, ensure_ascii=False))
        raise SystemExit(1)
