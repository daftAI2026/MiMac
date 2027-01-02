"""Hardware-independent contracts for the isolated ASR worker."""
import importlib.util
from pathlib import Path
import unittest
from unittest.mock import patch
import io
import json

SOURCE = Path(__file__).resolve().parents[1] / "internal/adapters/localasr/mlx_worker.py"
spec = importlib.util.spec_from_file_location("local_worker", SOURCE)
worker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(worker)


class DecoderTests(unittest.TestCase):
    def test_packaged_and_external_catalogs_use_the_same_decoder_files(self):
        import mlx_runtime
        self.assertEqual(worker.LARGE_ASSETS, mlx_runtime.LARGE_FILES)
        self.assertEqual(set(worker.ASSETS), set(worker.LARGE_ASSETS))
        for group in (worker.ASSETS, worker.LARGE_ASSETS):
            for digest in group.values():
                self.assertRegex(digest, r"^[a-f0-9]{64}$")


    def test_only_the_verified_prefix_survives(self):
        verify = worker.accept_block
        self.assertEqual(verify(9, [2, 3, 4], [2, 3, 4, 8], {0}), [9, 2, 3, 4])
        self.assertEqual(verify(9, [2, 3, 4], [2, 7, 4, 8], {0}), [9, 2])
        self.assertEqual(verify(9, [2, 3, 4], [5, 3, 4, 8], {0}), [9])
        self.assertEqual(verify(9, [2, 0, 4], [2, 0, 4, 8], {0}), [9, 2])
        self.assertEqual(verify(9, [], [6], {0}), [9])

    def test_a_new_chunk_preempts_background_only(self):
        for background in (True, False):
            jobs = worker.queue.Queue()
            messages = [
                dict(type="transcribe", id="a", sample_rate=16000, prefetch=background),
                dict(type="chunk", id="b", seq=0, pcm="AQA="),
            ]
            stream = io.BytesIO(b"".join((json.dumps(x) + "\n").encode() for x in messages))
            with patch.object(worker.sys, "stdin") as stdin:
                stdin.buffer = stream
                worker.receive(jobs)
            request, _, cancelled = jobs.get_nowait()
            self.assertEqual(request["id"], "a")
            self.assertEqual(cancelled.is_set(), background)
            if background:
                with self.assertRaises(worker.Cancelled):
                    worker.checkpoint(cancelled)

    def test_late_cancel_is_scoped(self):
        jobs = worker.queue.Queue()
        events = [dict(type="transcribe", id="next", sample_rate=16000),
                  dict(type="cancel", id="old")]
        with patch.object(worker.sys, "stdin") as stdin:
            stdin.buffer = io.BytesIO(b"".join((json.dumps(x) + "\n").encode() for x in events))
            worker.receive(jobs)
        self.assertFalse(jobs.get_nowait()[2].is_set())

    def test_hint_evidence_is_optional_and_cancellation_wins(self):
        from contextlib import nullcontext
        from unittest.mock import Mock
        stop = worker.threading.Event()
        detector = Mock()
        with patch.object(worker, "mx", create=True) as runtime:
            runtime.stream.return_value = nullcontext()
            for evidence in (False, True):
                detector.speech.return_value = evidence
                self.assertEqual(worker.speech_for_hints(detector, b"audio", stop), evidence)
            detector.speech.side_effect = RuntimeError()
            self.assertFalse(worker.speech_for_hints(detector, b"audio", stop))
            self.assertFalse(worker.speech_for_hints(None, b"audio", stop))
            detector.speech.side_effect = worker.Cancelled()
            with self.assertRaises(worker.Cancelled):
                worker.speech_for_hints(detector, b"audio", stop)
            stop.set()
            with self.assertRaises(worker.Cancelled):
                worker.speech_for_hints(None, b"audio", stop)

    def test_review_reuses_audio_but_not_prompted_decode_state(self):
        from unittest.mock import Mock
        for verify in (False, True):
            with self.subTest(verify=verify):
                features = object()
                stop = worker.threading.Event()
                jobs = worker.queue.Queue()
                jobs.put((dict(type="review", id="1", plain=verify), None, stop))
                decoder = Mock()
                decoder.decode.return_value = ("Today.", None)
                fields = dict(_review=(features, 16000), text="Today. Orbit.", decoder={"kv_reused": 12})
                with patch.object(worker, "emit") as emit:
                    worker.review_final(decoder, jobs, "1", fields, stop)
                    emit.assert_called_once_with("candidate", id="1", text="Today. Orbit.")
                self.assertNotIn("_review", fields)
                self.assertEqual(fields["decoder"]["kv_reused"], 12)
                self.assertEqual(fields["text"], "Today. Orbit.")
                if verify:
                    decoder.decode.assert_called_once_with(features, {}, 16000, stop, None, 0, 0,
                                                           {"kv_reused": 0})
                    self.assertEqual(fields["plain"], "Today.")
                else:
                    decoder.decode.assert_not_called()
                    self.assertNotIn("plain", fields)

    def test_review_failure_cancel_and_mismatched_decision(self):
        from unittest.mock import Mock
        stop = worker.threading.Event()
        for ident, failure in [("other", ValueError), ("id", RuntimeError), ("id", worker.Cancelled)]:
            jobs = worker.queue.Queue()
            jobs.put((dict(type="review", id=ident, plain=True), None, stop))
            fields = dict(_review=(object(), 3200), text="Keep.", decoder={})
            decoder = Mock()
            decoder.decode.side_effect = failure
            with patch.object(worker, "emit"):
                if failure is RuntimeError:
                    worker.review_final(decoder, jobs, "id", fields, stop)
                    self.assertEqual(fields, {"text": "Keep.", "decoder": {}})
                else:
                    with self.assertRaises(failure):
                        worker.review_final(decoder, jobs, "id", fields, stop)
                    if ident != "id":
                        decoder.decode.assert_not_called()
