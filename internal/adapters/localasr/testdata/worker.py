import base64
import hashlib
import json
import os
import signal
import sys
import time


def emit(kind, text):
    print(json.dumps({"type": kind, "text": text}), flush=True)


mode, pid_file = sys.argv[1:]
if mode == "stubborn":
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
with open(pid_file, "w") as marker:
    marker.write(str(os.getpid()))

start = json.loads(sys.stdin.readline())
assert start == {"type": "start", "sample_rate": 16000, "streaming": start["streaming"]}
first = json.loads(sys.stdin.readline())
assert first["type"] == "audio"
audio = base64.b64decode(first["pcm"], validate=True)
assert len(audio) == 16000
if mode == "crash":
    sys.exit(9)
if mode == "stubborn":
    time.sleep(60)
if start["streaming"]:
    emit("draft", "离线草稿")
second = json.loads(sys.stdin.readline())
assert second["type"] == "audio"
audio += base64.b64decode(second["pcm"], validate=True)
assert len(audio) == 32000
assert hashlib.sha256(audio).hexdigest() == "db996fddb5537e57f1e5ab012699dbb838abc54f3d63946771f3b1f691415f37"
assert json.loads(sys.stdin.readline()) == {"type": "end"}
assert sys.stdin.read() == ""
emit("final", "离线定稿")
if mode == "duplicate":
    emit("final", "重复定稿")
