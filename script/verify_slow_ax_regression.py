#!/usr/bin/env python3
"""Compare pre-fix delivery with the working tree in one native host fixture.

Run with --baseline <trusted local git revision>. Uses the current tests,
Go module, input gate, paste transaction and metadata cleanup helpers for both builds. A tool failure,
unrelated focus change or green baseline is not a reproduction.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
ADAPTER = Path("internal/adapters/textoutput")
IMPLEMENTATION = [
    ADAPTER / name for name in ("native_darwin.go", "responder_darwin.go")
] + [Path("cmd/mimac/dictation_result.go")]


def fingerprint():
    digest = hashlib.sha256()
    for pattern in ("cmd/mimac/*.go", "internal/adapters/textoutput/*.go",
                    "internal/adapters/textoutput/testdata/TextMatrix.swift",
                    "script/verify_text_output.py", "go.mod", "go.sum"):
        for file in sorted(ROOT.glob(pattern)):
            digest.update(str(file.relative_to(ROOT)).encode())
            digest.update(hashlib.sha256(file.read_bytes()).digest())
    return digest.hexdigest()


def matched_failure(output):
    receipt = next((line for line in output.splitlines() if "session=1 delivery=" in line), "")
    fields = dict(re.findall(r"(\w+)=([^\s]+)", receipt))
    expected = {"result": "deadline_exceeded", "final_transport": "pid_paste",
                "rejection_role": "editor", "range_source": "leaf",
                "remaining_ms": "0", "sent": "0"}
    return (all(fields.get(k) == v for k, v in expected.items())
            and fields.get("step") in {"before_borrow", "before_post"}
            and "slow_ax_injected_calls=" in output and "budget_ms=600" in output
            and "field=field failed exact result, keys=0 pastes=0" in output
            and "--- FAIL: TestNativeDirectSlowAXRegression/slow_ax_spike_52ms" in output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", required=True, help="local Git revision before the repair")
    args = parser.parse_args()
    if sys.platform != "darwin":
        parser.error("macOS is required")
    go = shutil.which(os.environ.get("MIMAC_GO", "go"))
    if not go:
        parser.error("set MIMAC_GO to the Go toolchain")
    revision = subprocess.check_output(
        ["git", "rev-parse", "--verify", "--end-of-options", args.baseline + "^{commit}"],
        cwd=ROOT, text=True).strip()
    env = dict(os.environ, MIMAC_GO=go, GOWORK="off", GOFLAGS="")
    version = subprocess.check_output([go, "version"], env=env, cwd=ROOT, text=True).strip()
    frozen = fingerprint()
    print(f"baseline={revision} fixture_and_candidate={frozen} toolchain={version}", flush=True)
    host = [sys.executable, "script/verify_text_output.py", "--direct-workflow",
            "--short-first", "--slow-ax-only"]
    component = [go, "test", "-count=1", "-v", "./internal/adapters/textoutput",
                 "-run", "^TestDirectEditorPasteBudget$/^slow$"]
    with tempfile.TemporaryDirectory(prefix="mimac-read-regression-") as tmp:
        paths = {}
        for path in IMPLEMENTATION:
            old = Path(tmp) / path.name
            old.write_bytes(subprocess.check_output(["git", "show", f"{revision}:{path}"], cwd=ROOT))
            paths[str(ROOT / path)] = str(old)
        overlay = Path(tmp) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": paths}))
        for baseline in (True, False):
            for command in (component, host):
                if fingerprint() != frozen:
                    raise SystemExit("candidate or fixture changed during comparison")
                run_env = dict(env, GOFLAGS=f"-overlay={overlay}" if baseline else "")
                result = subprocess.run(command, cwd=ROOT, env=run_env, text=True,
                                        stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
                log = result.stdout
                print(log, flush=True)
                if baseline:
                    proof = (re.search(r"phase=before_borrow batches=\d+ elapsed=\S+ err=context deadline exceeded", log)
                             if command is component else matched_failure(log))
                    if result.returncode != 1 or not proof:
                        raise SystemExit("baseline failed to reproduce the expected delivery fault")
                elif (result.returncode or "SKIP" in log or
                      (command is component and "phase=before_post" not in log) or
                      (command is host and not all(f"--- PASS: TestNativeDirectSlowAXRegression/{name}" in log
                                                   for name in ("slow_ax_spike_52ms", "slow_ax_overdeadline",
                                                                "slow_board_snapshot", "slow_board_expired",
                                                                "input_counter_same_leaf_same_range",
                                                                "input_counter_focus_drift", "input_counter_selection_drift",
                                                                "legacy_formats")))):
                    raise SystemExit("candidate failed a required check")
            print("RED verified" if baseline else "GREEN verified", flush=True)


if __name__ == "__main__":
    main()
