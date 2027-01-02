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

    def test_loop_guard_checks_only_consecutive_verified_tokens(self):
        # Repeated words, dates and low-diversity numbers are valid dictation.
        for sequence in ([5] * 23 + [8], [7, 8, 9] * 12 + [1], [1, 0, 0, 1, 1, 0] * 10,
                         list(range(40)), [4] * 24 + [8], [9] * 30 + [8], [4] * 48 + [8]):
            generated = []
            for token, following in zip(sequence, sequence[1:]):
                worker.append_verified(generated, [token], following)
            self.assertEqual(generated, sequence[:-1])

        # A full second window must also be followed by the same target token.
        with self.assertRaisesRegex(ValueError, "repeated token loop"):
            worker.append_verified([9] * 47, [9], 9)
        # The target can mark several draft tokens as accepted at once.
        for step in (1, 2, 8):
            sequence = list(range(35)) + [99] * 172
            generated = []
            with self.subTest(step=step), self.assertRaisesRegex(ValueError, "repeated token loop"):
                for i in range(0, len(sequence) - step, step):
                    worker.append_verified(generated, sequence[i:i+step], sequence[i+step])
            self.assertIn(len(generated), range(35 + 48, 35 + 48 + step))
        proposal = worker.accept_block(3, [3] * 7, [3, 8] + [3] * 6, {0})
        generated = [3] * 45
        worker.append_verified(generated, proposal, 8)
        self.assertEqual(generated, [3] * 47)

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


class PrefixGuessEligibilityTest(unittest.TestCase):
    def test_requires_same_live_owner_and_window_parent(self):
        from types import SimpleNamespace
        prefix = SimpleNamespace(parent="caption-1", owner="press-1")
        base = dict(
            prefix=prefix,
            preview=False,
            has_draft=False,
            owner="press-1",
            windows=[object()],
            parent="caption-1",
            window_owner="press-1",
            request_parent="caption-1",
        )
        eligible = worker.can_reuse_prefix_guesses
        self.assertTrue(eligible(**base))

        for change in (
            {"preview": True},
            {"has_draft": True},
            {"owner": "press-2"},
            {"window_owner": "press-2"},
            {"prefix": SimpleNamespace(parent="caption-1", owner="press-2")},
            {"parent": "caption-2"},
            {"request_parent": None},
            {"windows": []},
        ):
            with self.subTest(change=change):
                case = base | change
                self.assertFalse(eligible(**case))

    def test_target_rejects_candidates_from_first_difference(self):
        self.assertEqual(
            worker.accept_block(10, [11, 12, 13], [11, 12, 99], set()),
            [10, 11, 12],
        )


class WindowReuseTests(unittest.TestCase):
    """Real worker handoff with synthetic mel blocks, no model or MLX import."""

    def setUp(self):
        from types import SimpleNamespace
        from unittest.mock import MagicMock, Mock

        self.stop = worker.threading.Event()
        decoder = self.decoder = worker.Decoder.__new__(worker.Decoder)
        decoder.prefix = decoder.final_prefix = decoder.parent = decoder.window_owner = None
        decoder.block, decoder.windows, decoder.draft_failed = 800, [], False
        decoder.session = SimpleNamespace(dtype="float16")
        self.rows = []
        decoder.encoder = Mock()
        decoder.encoder.encode_frames.side_effect = lambda block: SimpleNamespace(shape=(104, 1), key=block)
        decoder.decode = Mock(side_effect=self.record)
        self.mel = MagicMock()
        self.mel.astype.return_value = self.mel
        self.mel.__getitem__.side_effect = lambda index: self.keys[index[1].start // 800]
        audio = Mock()
        audio.compute_features.return_value = ([self.mel], None)
        self.enterContext(patch.dict(worker.sys.modules, {"mlx_qwen3_asr.audio": audio}))
        numpy = MagicMock()
        numpy.asarray.side_effect = lambda block: SimpleNamespace(tobytes=lambda: block)
        self.enterContext(patch.object(worker, "np", numpy, create=True))
        mlx = MagicMock()
        mlx.concatenate.side_effect = lambda rows: self.rows.extend(r.key for r in rows) or MagicMock()
        self.enterContext(patch.object(worker, "mx", mlx, create=True))

    def record(self, features, request, samples, stop, prefix, shared, keep, stats):
        # Record exactly what the causal decoder is offered, including the window identity.
        self.link = (prefix.parent if prefix else None, shared, keep)
        return "text", worker.Prefix(request["decode_owner"], [1], object(), None,
                                     [], False, request["id"])

    def request(self, ident, frames, keys, owner="press", **options):
        self.keys, self.mel.shape = keys, (128, frames)
        self.rows.clear()
        self.decoder.encoder.reset_mock()
        return self.decoder.recognize(dict(id=ident, decode_owner=owner, **options), b"ab", self.stop)

    def test_rolling_caption_cannot_displace_the_last_aligned_prefix(self):
        self.request("1", 801, "At", preview=True, retain_windows=True)
        aligned = self.decoder.prefix
        self.request("2", 600, "X", preview=True)
        self.assertIs(self.decoder.prefix, aligned)
        result = self.request("3", 902, "Au", window_parent="1")
        self.assertEqual(result["reused_windows"], 1)
        self.assertEqual(self.link, ("1", 104, 0))
        self.assertIsNone(self.decoder.prefix)
        self.assertEqual(self.decoder.windows, [])

    def test_reuse_rows_independently_but_only_offer_contiguous_audio_to_kv(self):
        for keys, hits, shared in (("ABt", 2, 208), ("AXt", 1, 104),
                                   ("XBt", 1, 0), ("XYt", 0, 0)):
            with self.subTest(keys=keys):
                self.request("1", 1601, "ABu", preview=True, retain_windows=True)
                result = self.request("2", 1610, keys, window_parent="1")
                self.assertEqual(result["reused_windows"], hits)
                self.assertEqual(self.rows, list(keys))
                self.assertEqual(self.decoder.encoder.encode_frames.call_count, 3 - hits)
                self.assertEqual(self.link, ("1", shared, 0))
                if not hits:
                    self.assertEqual(result["window_miss"], "features")

    def test_window_needs_right_context_owner_and_matching_parent(self):
        for owner, parent, frames in (("press", "1", 800), ("other", "1", 801),
                                      ("press", "wrong", 801)):
            with self.subTest(owner=owner, parent=parent, frames=frames):
                self.request("1", 801, "At", preview=True, retain_windows=True)
                result = self.request("2", frames, "Au", owner, window_parent=parent)
                self.assertEqual(result["reused_windows"], 0)
                self.assertEqual(self.link[1], 0)
                if owner == "other":
                    self.assertIsNone(self.link[0])

    def test_new_aligned_caption_replaces_the_old_window_and_its_prefix(self):
        self.request("1", 801, "At", preview=True, retain_windows=True)
        self.request("2", 600, "X", preview=True)
        self.request("3", 1000, "Bu", preview=True, retain_windows=True, window_parent="1")
        self.assertEqual(self.link, ("1", 0, 104))
        self.assertEqual(self.decoder.prefix.parent, "3")
        self.request("4", 600, "Y", preview=True)
        self.request("5", 1030, "Bv", window_parent="3")
        self.assertEqual(self.link, ("3", 104, 0))

    def test_interrupted_rolling_caption_leaves_the_aligned_owner_intact(self):
        self.request("1", 801, "At", preview=True, retain_windows=True)
        with patch.object(self.decoder, "decode", side_effect=worker.Cancelled):
            with self.assertRaises(worker.Cancelled):
                self.request("2", 600, "X", preview=True)
        self.request("3", 810, "Au", window_parent="1")
        self.assertEqual(self.link, ("1", 104, 0))
