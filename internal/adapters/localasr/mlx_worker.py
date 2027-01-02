"""Local Qwen, JSON Lines v3. Only the main thread touches MLX."""
import base64
import hashlib
import importlib.metadata
import json
import os
from pathlib import Path
import queue
import sys
import threading


# Validate all files consumed by the local loader before opening the model.
ASSETS = {
    "chat_template.json": "75a8cfca24f00de72d796fbfed6858fc9614ef3dabd8696684cc3bc03a9c58ff",
    "config.json": "923618cf5ca452fda0253a6be5c1a17f94a2e4851d3b98beb45848565587bd72",
    "generation_config.json": "1da527824d81e07118facff437e03f2e24a23311e3bdeb2368973fe77e5f275c",
    "merges.txt": "8831e4f1a044471340f7c0a83d7bd71306a5b867e95fd870f74d0c5308a904d5",
    "model.safetensors": "70c7e67e588062adce4f10796e47ad42ead51c6671eda61a0987eae38ca95ddf",
    "model.safetensors.index.json": "e3bb80ef0fd42a5be07b04e90c97d60460bbde8af3531e0bfe9100a61404d81a",
    "preprocessor_config.json": "45e120a4eda2c20c5d7f2ea9354e63536bf35e27aa573fb7cdf78017b378770d",
    "tokenizer_config.json": "4942d005604266809309cabc9f4e9cb89ce855d59b14681fdc0e1cc62ea26c4c",
    "vocab.json": "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910",
}


SMALL = "qwen3-asr-0-6b"
LARGE = "qwen3-asr-1-7b"
LARGE_ASSETS = {
    **ASSETS,
    "config.json": "1b76b3b6c655fc54595da025f7a96474ad9fa86363303fbdd61a7d8483ccfaf7",
    "model.safetensors": "bf304b009cc7eca79283056f787b44c952d24ac22cec787b39732bba3c23c13c",
    "model.safetensors.index.json": "0a5d0ec11188602242ff81a9969883d0fdeb98cd5d85cd1413089d897c201af5",
    "tokenizer_config.json": "4942d005604266809309cabc9f4e9cb89ce855d59b14681fdc0e1cc62ea26c4c",
}


def verify(root, model_id):
    manifest = {SMALL: ASSETS, LARGE: LARGE_ASSETS}[model_id]
    for name, version in (("mlx", "0.33.0"), ("mlx-metal", "0.33.0"),
                          ("mlx-qwen3-asr", "0.4.4")):
        if importlib.metadata.version(name) != version:
            raise ValueError("unsupported runtime")
    if root.is_symlink() or {p.name for p in root.iterdir()} != manifest.keys():
        raise ValueError("unexpected model layout")
    if any(p.is_symlink() or not p.is_file() for p in root.iterdir()):
        raise ValueError("unexpected model layout")
    for name, digest in manifest.items():
        with (root / name).open("rb") as fp:
            if hashlib.file_digest(fp, "sha256").hexdigest() != digest:
                raise ValueError("model mismatch")


class Cancelled(Exception):
    pass


def checkpoint(stop):
    if stop.is_set():
        raise Cancelled()


class Prefix:
    """One owner's exact prompt head and consecutive verified audio rows."""
    def __init__(self, owner, head, cache, taps, guess, shadow, parent):
        self.draft_cache = None
        self.owner, self.head = owner, head
        self.cache, self.taps = cache, taps
        self.guess, self.shadow, self.parent = guess, shadow, parent


def can_reuse_prefix_guesses(prefix, *, preview, has_draft, owner, windows,
                             parent, window_owner, request_parent):
    """Admit text guesses only for the same active press and caption window."""
    return (not preview and not has_draft and bool(owner) and bool(windows) and
            bool(parent) and parent == prefix.parent == request_parent and
            window_owner == prefix.owner == owner)


def extend(model, cache, embeds, layers, taps):
    """Target decoding, collecting only the draft's requested layer outputs."""
    width = embeds.shape[1]
    pos = mx.broadcast_to(mx.arange(cache.offset, cache.offset + width), (1, 3, width))
    if not layers:
        return model.model(inputs_embeds=embeds, position_ids=pos, cache=cache), ()
    from mlx_qwen3_asr.decoder import _create_causal_mask, _create_causal_mask_with_prefix
    decoder = model.model
    cos, sin = decoder.rotary_emb(pos, dtype=embeds.dtype)
    mask = None
    if width > 1:
        mask = (_create_causal_mask_with_prefix(width, cache.offset, embeds.dtype)
                if cache.offset else _create_causal_mask(width, embeds.dtype))
    hidden = embeds
    added = []
    for i, layer in enumerate(decoder.layers):
        hidden = layer(hidden, cos, sin, mask=mask, cache=cache, layer_idx=i)
        if i in layers:
            added.append(hidden)
    if taps:
        added = [mx.concatenate((old, new), axis=1)
                 for old, new in zip(taps, added, strict=True)]
    return decoder.norm(hidden), tuple(added)


def slice_taps(taps, length):
    return tuple(t[:, :length] for t in taps)


def accept_block(anchor, proposed, predicted, eos):
    """The anchor and every returned token have won target argmax."""
    kept = [anchor]
    for candidate, actual in zip(proposed, predicted):
        if candidate != actual or actual in eos:
            break
        kept.append(actual)
    return kept


def append_verified(generated, kept, following):
    """Stop a stuck decoder without submitting a truncated transcript."""
    generated.extend(kept)
    # One window can still be a dictated number. Require two full windows
    # of identical target tokens and a matching next prediction.
    run = 2 * 24
    if len(generated) >= run and generated[-1] == following and generated[-run:].count(following) == run:
        raise ValueError("repeated token loop")


class HintDetector:
    """Local, request-scoped Silero v6. Only positive evidence enables hints."""

    def __init__(self, directory):
        import mlx.nn as nn
        pins = {
            "config.json": "9fe1befb9692a0d4135adadc33f8075ef6d350bd2391b88d750f2c233f97fa0b",
            "model.safetensors": "65b6c5f0293cbc44d109e58bef78b474d9c65dedbee814cf0b90ef5f0d9150ff",
        }
        if directory.is_symlink() or {p.name for p in directory.iterdir()} != pins.keys():
            raise ValueError("unexpected VAD layout")
        for name, digest in pins.items():
            f = directory / name
            if f.is_symlink() or not f.is_file():
                raise ValueError("unexpected VAD asset")
            with f.open("rb") as stream:
                if hashlib.file_digest(stream, "sha256").hexdigest() != digest:
                    raise ValueError("VAD asset mismatch")
        self.w = {k.removeprefix("vad_16k."): v for k, v in
                  mx.load(str(directory / "model.safetensors")).items()}
        self.rnn = nn.LSTM(128, 128)
        self.rnn.load_weights([(k, self.w["lstm." + k]) for k in ("Wx", "Wh", "bias")])

    def speech(self, pcm, stop):
        # Keep recurrent state local. Short batches bound cancellation cost.
        hidden = cell = None
        for start in range(0, len(pcm), 16 * 512):
            checkpoint(stop)
            end = min(len(pcm), start + 16 * 512)
            block = np.pad(pcm[max(0, start - 64):end], (0 if start else 64, -end % 512))
            windows = np.lib.stride_tricks.sliding_window_view(block, 576)[::512]
            windows = np.pad(windows, ((0, 0), (0, 64)), mode="reflect")
            spec = mx.conv1d(mx.array(windows[..., None]), self.w["stft_conv.weight"], stride=128)
            real, imag = mx.split(spec, 2, axis=-1)
            x = mx.sqrt(real * real + imag * imag)
            for i, stride in enumerate((1, 2, 2, 1), 1):
                name = f"conv{i}."
                x = mx.maximum(0, mx.conv1d(x, self.w[name + "weight"], stride=stride,
                                             padding=1) + self.w[name + "bias"])
            h, c = self.rnn(x[:, 0], hidden, cell)
            hidden, cell = h[-1], c[-1]
            logits = mx.maximum(0, h) @ self.w["final_conv.weight"][:, 0].T + self.w["final_conv.bias"]
            if mx.max(mx.sigmoid(logits)).item() >= 0.2:
                return True
        return False


def speech_for_hints(detector, pcm, stop):
    # With no speech evidence a language model may echo the dictionary.
    # Always leave the original PCM available for unprompted recognition.
    checkpoint(stop)
    if detector is None:
        return False
    try:
        with mx.stream(mx.cpu):
            return detector.speech(pcm, stop)
    except Cancelled:
        raise
    except Exception:
        return False


class Decoder:
    def __init__(self, root, draft=None):
        self.prefix, self.final_prefix, self.draft = None, None, draft
        self.draft_failed = False
        self.detector = None
        from mlx_qwen3_asr.session import Session
        self.session = Session(str(root))
        self.encoder = self.session.model.audio_tower
        self.block = self.encoder.attention_window_frames
        self.parent, self.windows, self.window_owner = None, [], None
        if self.block != 800:
            raise ValueError("unexpected encoder window")

    def recognize(self, request, data, stop):
        from mlx_qwen3_asr.audio import compute_features
        checkpoint(stop)
        owner = request.get("decode_owner")
        hint = request.get("prefetch", False)
        preview = hint or request.get("preview", False)
        if ((self.prefix and self.prefix.owner != owner) or
                (self.final_prefix and self.final_prefix.owner != owner) or
                (self.parent and self.window_owner != owner)):
            self.prefix = self.final_prefix = self.parent = self.window_owner = None
            self.windows = []
        pcm = np.frombuffer(data, "<i2").astype(np.float32) / 32768
        if request.get("prompt") and not speech_for_hints(self.detector, pcm, stop):
            request = dict(request, prompt="")
        prefix = self.prefix
        if request.get("prompt") and (hint or not preview):
            prefix = self.final_prefix or prefix
        if not preview:
            self.prefix = self.final_prefix = None
        if not pcm.any():
            return dict(text="", reused_windows=0, held_windows=0)
        mel = compute_features(pcm)[0][0].astype(self.session.dtype)
        # Normalization depends on the peak of the whole request. Compare the
        # actual encoder inputs, not a PCM length/hash or a matching id alone.
        parent = request.get("window_parent")
        borrowed = self.windows if self.parent and parent == self.parent else []
        miss = None
        if parent and not borrowed:
            miss = "owner" if self.parent and parent != self.parent else "empty"
        retain = hint or request.get("retain_windows", False)
        rows, saved, reused = [], [], 0
        contiguous = 0
        frames = mel.shape[1]
        for i, start in enumerate(range(0, frames, self.block)):
            checkpoint(stop)
            cacheable = i < 2 and start + self.block < frames
            if i == 0 and borrowed and not cacheable:
                miss = "short"
            block = mel[:, start:start+self.block]
            key = None
            if cacheable and (retain or i < len(borrowed)):
                key = np.asarray(block).tobytes()
            if key is not None and i < len(borrowed) and borrowed[i][0] == key:
                row = borrowed[i][1]
                reused += 1
                if contiguous == i:
                    contiguous += 1
            else:
                if i == 0 and borrowed and cacheable:
                    miss = "features"
                row = self.encoder.encode_frames(block)
                checkpoint(stop)
                mx.eval(row)
            rows.append(row)
            if retain and cacheable:
                saved.append((key, row))
                if hint and owner:
                    # Commit the acoustic stage independently. Immediate
                    # preemption during shadow decoding must not discard it.
                    self.parent, self.windows, self.window_owner = request["id"], saved, owner
        checkpoint(stop)
        stats = dict(kv_reused=0, prefilled=0, guess_checked=0, guess_accepted=0,
                     shadow_checked=0, dflash_proposed=0, dflash_accepted=0,
                     dflash_failed=int(self.draft_failed))
        shared = sum(row.shape[0] for row in rows[:contiguous])
        keep = sum(row.shape[0] for _, row in saved)
        features = mx.concatenate(rows)[None, :, :]
        text, next_prefix = self.decode(features, request, len(pcm), stop, prefix, shared, keep, stats)
        checkpoint(stop)
        if retain:
            self.parent, self.windows, self.window_owner = request["id"], saved, owner
        elif not preview:
            self.parent, self.windows, self.window_owner = None, [], None
        if preview and owner:
            if hint and request.get("prompt"):
                self.final_prefix = next_prefix
            elif retain or not (self.windows and prefix and prefix.parent == self.parent):
                # A rolling caption saves only the prompt. Keep the aligned
                # audio KV until a new window replaces it or the piece ends.
                self.prefix = next_prefix
        result = dict(text=text, reused_windows=reused, held_windows=len(saved), decoder=stats)
        if not preview and request.get("review_echo") and request.get("prompt") and text:
            result["_review"] = (features, len(pcm))
        if request.get("final_prompt") and not hint and preview and owner and keep:
            # Reuse this graph's audio rows only after delivering the normal
            # caption. The next chunk can preempt this optional decoder pass.
            work = dict(request, prompt=request["final_prompt"], prefetch=True)
            result["_prefill"] = (pcm, (features, work, len(pcm), stop, self.final_prefix,
                                       shared, keep, dict.fromkeys(stats, 0)))
        if miss and not reused:
            result["window_miss"] = miss
        return result

    def decode(self, features, request, samples, stop, prefix, shared, keep, stats):
        from mlx_qwen3_asr.generate import GenerationConfig, resolve_max_new_tokens
        from mlx_qwen3_asr.tokenizer import parse_asr_output
        model, tokenizer = self.session.model, self.session.tokenizer
        ids = tokenizer.build_prompt_tokens(features.shape[1], context=request.get("prompt", ""))
        start = ids.index(model.audio_token_id)
        end = start + features.shape[1]
        if ids[start:end] != [model.audio_token_id] * features.shape[1]:
            raise ValueError("audio prompt shape mismatch")
        head = ids[:start]
        owner = request.get("decode_owner")
        hint = request.get("prefetch", False)
        preview = hint or request.get("preview", False)
        layers = self.draft.layers if self.draft else ()
        draft_cache = None
        guesses, taps, shadow = [], (), False
        if prefix and prefix.head == head:
            cache = prefix.cache.fork()
            if prefix.parent != request.get("window_parent"):
                shared = 0
            reuse = min(cache.offset, start + shared)
            cache.trim(cache.offset - reuse)
            taps = slice_taps(prefix.taps, reuse)
            stats["kv_reused"] = reuse
            if self.draft and prefix.draft_cache:
                draft_cache = prefix.draft_cache.fork()
                draft_cache.trim(draft_cache.offset - reuse)
            if shared and reuse > start:
                guesses, shadow = prefix.guess, prefix.shadow
                if shadow:
                    stats["prefilled"] = reuse
            elif can_reuse_prefix_guesses(
                    prefix, preview=preview, has_draft=bool(self.draft), owner=owner,
                    windows=self.windows, parent=self.parent,
                    window_owner=self.window_owner,
                    request_parent=request.get("window_parent")):
                # Recheck these guesses against the new audio with the target.
                # Only matching prompt KV survives a feature miss.
                guesses = prefix.guess
        else:
            cache = model.create_cache()
        checkpoint(stop)
        embed = model.model.embed_tokens
        pieces = []
        if not cache.offset:
            pieces.append(embed(mx.array([head])))
        pieces.append(features[:, max(0, cache.offset - start):])
        pieces.append(embed(mx.array([ids[end:]])))
        inputs = mx.concatenate(pieces, axis=1)
        # Bound attention workspace and check for preemption throughout long
        # dictionary prompts. The final position alone determines the anchor.
        for offset in range(0, inputs.shape[1], 512):
            checkpoint(stop)
            hidden, taps = extend(model, cache, inputs[:, offset:offset + 512], layers, taps)
            if offset + 512 < inputs.shape[1]:
                mx.eval(hidden, taps, cache.keys, cache.values)
        logits = model.lm_head(hidden[:, -1:, :])
        anchor = int(mx.argmax(logits).item())
        checkpoint(stop)
        saved = None
        if preview and owner:
            fixed = cache.fork()
            fixed.trim(cache.offset - start - keep)
            saved = Prefix(owner, head, fixed, slice_taps(taps, fixed.offset),
                           [], hint, request["id"])
            if hint:
                # Publish the verified prefill before optional guesses. All
                # worker state is consumed by this one inference thread.
                if request.get("prompt"):
                    self.final_prefix = saved
                else:
                    self.prefix = saved
            if self.draft and keep:
                try:
                    saved.draft_cache = self.draft.context(saved.taps, draft_cache)
                    mx.eval(saved.draft_cache.keys, saved.draft_cache.values)
                    draft_cache = saved.draft_cache.fork()
                except Exception:
                    self.draft, self.draft_failed = None, True
                    layers, taps, saved.taps, saved.draft_cache = (), (), (), None
                    stats["dflash_failed"] = 1
                checkpoint(stop)
        limit = resolve_max_new_tokens(None, audio_duration_sec=samples / 16000)
        eos = GenerationConfig().eos_token_ids
        generated = []
        while len(generated) < limit:
            checkpoint(stop)
            if anchor in eos:
                break
            if hint and len(generated) >= 8:
                break
            proposed, method = [], None
            if guesses:
                if guesses[0] == anchor:
                    proposed = guesses[1:8]
                    method = "guess"
                guesses = []
            if not proposed and self.draft and not hint and limit - len(generated) > 1:
                try:
                    draft_cache = self.draft.context(taps, draft_cache)
                    proposed = self.draft.propose(model, draft_cache, anchor)
                    if len(proposed) != 7 or any(not 0 <= t < model.config.text_config.vocab_size for t in proposed):
                        raise ValueError("invalid draft tokens")
                    method = "dflash"
                except Exception:
                    # A failed optional proposer cannot invalidate target KV.
                    self.draft = None
                    self.draft_failed = True
                    proposed, layers, taps = [], (), ()
                    stats["dflash_failed"] = 1
                checkpoint(stop)

            proposed = proposed[:limit - len(generated) - 1]
            tokens = [anchor, *proposed]
            old = cache.offset
            hidden, taps = extend(model, cache, embed(mx.array([tokens])), layers, taps)
            prediction = mx.argmax(model.lm_head(hidden), axis=-1)[0].tolist()
            kept = accept_block(anchor, proposed, prediction, eos)
            cache.trim(len(tokens) - len(kept))
            if len(tokens) != len(kept):
                taps = slice_taps(taps, old + len(kept))
            if method == "dflash":
                stats["dflash_proposed"] += len(proposed)
                stats["dflash_accepted"] += len(kept) - 1
            elif method == "guess":
                stats["guess_checked"] += len(proposed)
                stats["guess_accepted"] += len(kept) - 1
                if shadow:
                    stats["shadow_checked"] += len(proposed)
            anchor = prediction[len(kept) - 1]
            append_verified(generated, kept, anchor)
        else:
            raise ValueError("decode budget exceeded")
        if saved and keep:
            saved.guess = generated[:8]
        if hint:
            return "", saved
        return parse_asr_output(tokenizer.decode(generated), user_language=None)[1], saved


def emit(kind, **fields):
    print(json.dumps(dict(type=kind, **fields), ensure_ascii=True), flush=True)


def receive(jobs):
    # The host serializes foreground requests and drains each terminal reply.
    # While inference is running only a cancel (or work after an ack) can arrive.
    current = None
    data = bytearray()
    seq = 0
    background = False
    running = None
    stop = threading.Event()
    for line in sys.stdin.buffer:
        message = json.loads(line)
        kind, ident = message["type"], message["id"]
        if kind == "cancel":
            if current == ident:
                current, seq, data = None, 0, bytearray()
                emit("cancelled", id=ident)
            elif running == ident:
                stop.set()
            continue
        if kind == "review":
            if running != ident or current is not None or type(message.get("plain")) is not bool:
                raise ValueError("unexpected review")
            jobs.put((message, None, stop))
            continue
        if background and running != ident:
            stop.set()
        if current not in (None, ident):
            raise ValueError("overlapping requests")
        if kind == "chunk":
            if message["seq"] != seq:
                raise ValueError("bad sequence")
            current = ident
            data.extend(base64.b64decode(message["pcm"], validate=True))
            if len(data) > 16 << 20:
                raise ValueError("PCM limit")
            seq += 1
            continue
        if kind != "transcribe" or message["sample_rate"] != 16000 or len(data) % 2:
            raise ValueError("invalid request")
        running, stop = ident, threading.Event()
        background = message.get("prefetch", False) or bool(message.get("final_prompt"))
        jobs.put((message, data, stop))
        current, seq, data = None, 0, bytearray()
        del message, line


def reader(jobs):
    try:
        receive(jobs)
    except Exception:
        os._exit(1)
    os._exit(0)


def review_final(decoder, jobs, ident, fields, stop):
    # Only the current foreground call owns this exchange. The host fences
    # it with the original deadline and kills the worker on cancellation.
    features, samples = fields.pop("_review")
    emit("candidate", id=ident, text=fields["text"])
    command, _, token = jobs.get()
    if command["type"] != "review" or command["id"] != ident or token is not stop:
        raise ValueError("invalid review decision")
    checkpoint(stop)
    if not command["plain"]:
        return
    try:
        # Same encoder output, independent decoder. No prompted KV or guess.
        fields["plain"], _ = decoder.decode(features, {}, samples, stop, None, 0, 0,
                                             dict.fromkeys(fields["decoder"], 0))
    except Cancelled:
        raise
    except Exception:
        # Optional evidence is unavailable. Preserve the primary transcript.
        checkpoint(stop)


def serve(decoder, model_id, dflash_requested):
    jobs = queue.Queue(maxsize=1)
    threading.Thread(target=reader, args=(jobs,), daemon=True).start()
    emit("ready", protocol=3, model_id=model_id, backend="mlx",
         prefix_windows=1, decoder_prefix=1, tail_prefetch=1, defaults={},
         dflash_requested=dflash_requested, dflash_loaded=decoder.draft is not None,
         model=dict(architecture="qwen3-asr", size_label="1.7B" if model_id == LARGE else "0.6B",
                    sample_rate=16000,
                    options=[dict(name="prompt", type="string", required=False,
                                  steers=True, default="")]))
    while True:
        request, data, stop = jobs.get()
        ident, hint = request["id"], request.get("prefetch", False)
        if hint:
            emit("end", id=ident, text="")
        try:
            fields = decoder.recognize(request, data, stop)
            if "_review" in fields:
                review_final(decoder, jobs, ident, fields, stop)
            work = fields.pop("_prefill", None)
            if not hint:
                emit("end", id=ident, **fields)
            del fields
            if work:
                # The terminal has already been sent. Optional work can only
                # publish a verified prefix, never a second terminal or text.
                try:
                    if speech_for_hints(decoder.detector, work[0], stop):
                        decoder.decode(*work[1])
                except Exception:
                    pass
                finally:
                    del work
        except Cancelled:
            if not hint:
                emit("cancelled", id=ident)
        except Exception:
            if not hint:
                emit("error", id=ident)
        finally:
            del data, request


if __name__ == "__main__":
    import argparse
    parser = argparse.ArgumentParser()
    parser.add_argument("--cache-limit-mb", type=int, required=True)
    parser.add_argument("--model-id", choices=(SMALL, LARGE), default=SMALL)
    parser.add_argument("--dflash-enabled", choices=("false", "true"), required=True)
    parser.add_argument("--draft", type=Path)
    parser.add_argument("--vad", type=Path)
    parser.add_argument("model", type=Path)
    args = parser.parse_args()
    if args.cache_limit_mb <= 0:
        parser.error("expected a positive MLX cache size")
    path = args.model
    verify(path, args.model_id)
    import mlx.core as mx
    import numpy as np
    # Bound unused Metal allocations across variable-length captions. This
    # pool is independent of the two live encoder windows and the retained KV prefix.
    mx.set_cache_limit(args.cache_limit_mb << 20)
    decoder = Decoder(path)
    large = args.model_id == LARGE
    dflash_requested = args.dflash_enabled == "true"
    if args.vad is not None and args.vad.exists():
        try:
            with mx.stream(mx.cpu):
                decoder.detector = HintDetector(args.vad)
        except Exception:
            # Optional data can never prevent a normal speech request.
            decoder.detector = None
    if dflash_requested and args.draft is not None and args.draft.exists():
        try:
            decoder.draft = load_draft(args.draft, large=large)
        except Exception:
            decoder.draft_failed = True
    serve(decoder, args.model_id, dflash_requested)
