"""MLX DFlash proposals for the paired Qwen3-ASR draft checkpoints."""

from __future__ import annotations

import hashlib
import json
from pathlib import Path


_CONFIG_SHA256 = "de349d2f8494363a3a3641ca6554a3841e001f769de089974a5349c9580931da"
_WEIGHTS_SHA256 = "bbfc427b9e57cb3663d23ab796d05ca82070bbdfe4c42dc9a5813430a0ace219"
_CONFIG_BYTES = 1858
_WEIGHTS_BYTES = 262451248
_TAP_LAYERS = (1, 13, 24)
_LARGE_CONFIG = "890b34fd509f74fa8aeceaaea921d5d9a7110f177b75185aa54d4edb9f6af4e1"
_LARGE_WEIGHTS = "00c32b078e3613073c0437e69519eb7811cbf97fcbd0066d05d62be7273670b8"
_DRAFT_LAYERS = 5
_DRAFT_VOCAB_SIZE = 48000
_TARGET_VOCAB_SIZE = 151936
_BLOCK_SIZE = 8
_MASK_TOKEN_ID = 151705
_MAX_POSITION_EMBEDDINGS = 65536


def _sha256(path: Path, expected_size: int) -> str:
    if not path.is_file() or path.is_symlink() or path.stat().st_size != expected_size:
        raise ValueError("unexpected draft checkpoint file")
    with path.open("rb") as fp:
        return hashlib.file_digest(fp, "sha256").hexdigest()


def _check_config(config: object, width: int) -> None:
    if not isinstance(config, dict):
        raise ValueError("invalid draft checkpoint config")
    if (
        config.get("architectures") != ["DFlashDraftModel"]
        or config.get("speculators_model_type") != "dflash"
        or config.get("aux_hidden_state_layer_ids") != [2, 14, 25]
        or config.get("draft_vocab_size") != _DRAFT_VOCAB_SIZE
        or config.get("block_size") != _BLOCK_SIZE
        or config.get("mask_token_id") != _MASK_TOKEN_ID
        or config.get("sample_from_anchor") is not False
        or config.get("sliding_window_non_causal") is not False
    ):
        raise ValueError("unsupported draft checkpoint config")
    layer_config = config.get("transformer_layer_config")
    if not isinstance(layer_config, dict) or any(
        layer_config.get(key) != value
        for key, value in (
            ("hidden_size", width),
            ("intermediate_size", 3 * width),
            ("num_hidden_layers", _DRAFT_LAYERS),
            ("num_attention_heads", 16),
            ("num_key_value_heads", 8),
            ("head_dim", 128),
            ("vocab_size", _TARGET_VOCAB_SIZE),
            ("max_position_embeddings", _MAX_POSITION_EMBEDDINGS),
        )
    ):
        raise ValueError("unsupported draft transformer config")


def load_draft(path: str | Path, *, large=False) -> Draft:
    """Verify and load the fixed draft checkpoint from a local directory."""
    width = 2048 if large else 1024
    config_sha = _LARGE_CONFIG if large else _CONFIG_SHA256
    weights_sha = _LARGE_WEIGHTS if large else _WEIGHTS_SHA256
    weights_size = 725684336 if large else _WEIGHTS_BYTES
    root = Path(path)
    if root.is_symlink() or not root.is_dir():
        raise ValueError("draft checkpoint directory is missing")
    entries = tuple(root.iterdir())
    if {entry.name for entry in entries} != {"config.json", "model.safetensors"}:
        raise ValueError("unexpected draft checkpoint layout")

    config_path = root / "config.json"
    weights_path = root / "model.safetensors"
    if _sha256(config_path, _CONFIG_BYTES) != config_sha:
        raise ValueError("draft checkpoint config mismatch")
    if _sha256(weights_path, weights_size) != weights_sha:
        raise ValueError("draft checkpoint weights mismatch")
    with config_path.open("r", encoding="utf-8") as fp:
        _check_config(json.load(fp), width)

    import mlx.nn as nn
    from mlx_qwen3_asr.config import TextDecoderConfig
    from mlx_qwen3_asr.decoder import TextDecoderLayer
    from mlx_qwen3_asr.mrope import InterleavedMRoPE

    class _Network(nn.Module):
        def __init__(self) -> None:
            super().__init__()
            decoder_config = TextDecoderConfig(
                vocab_size=_TARGET_VOCAB_SIZE,
                hidden_size=width,
                intermediate_size=3 * width,
                num_hidden_layers=_DRAFT_LAYERS,
                num_attention_heads=16,
                num_key_value_heads=8,
                head_dim=128,
                rope_theta=1_000_000.0,
                rms_norm_eps=1e-6,
                attention_bias=False,
                tie_word_embeddings=False,
            )
            self.fc = nn.Linear(3 * width, width, bias=False)
            self.hidden_norm = nn.RMSNorm(width, eps=1e-6)
            self.layers = [TextDecoderLayer(decoder_config) for _ in range(_DRAFT_LAYERS)]
            self.rotary_emb = InterleavedMRoPE(
                head_dim=128,
                base=1_000_000.0,
                mrope_section=[24, 20, 20],
            )
            self.norm = nn.RMSNorm(width, eps=1e-6)
            self.lm_head = nn.Linear(width, _DRAFT_VOCAB_SIZE, bias=False)

    weights = mx.load(str(weights_path))
    if not isinstance(weights, dict):
        raise ValueError("invalid draft checkpoint weights")
    offsets = weights.pop("d2t", None)
    reverse_map = weights.pop("t2d", None)
    expected = {
        "fc.weight",
        "hidden_norm.weight",
        "norm.weight",
        "lm_head.weight",
        *(
            f"layers.{index}.{name}.weight"
            for index in range(_DRAFT_LAYERS)
            for name in (
                "input_layernorm",
                "post_attention_layernorm",
                "self_attn.q_proj",
                "self_attn.k_proj",
                "self_attn.v_proj",
                "self_attn.o_proj",
                "self_attn.q_norm",
                "self_attn.k_norm",
                "mlp.gate_proj",
                "mlp.up_proj",
                "mlp.down_proj",
            )
        ),
    }
    if offsets is None or reverse_map is None or set(weights) != expected:
        raise ValueError("unexpected draft checkpoint tensors")
    token_offsets = np.asarray(offsets, dtype=np.int64)
    if token_offsets.shape != (_DRAFT_VOCAB_SIZE,) or reverse_map.shape != (
        _TARGET_VOCAB_SIZE,
    ):
        raise ValueError("invalid draft token map")
    draft_to_target = token_offsets + np.arange(_DRAFT_VOCAB_SIZE, dtype=np.int64)
    if (
        draft_to_target.min(initial=0) < 0
        or draft_to_target.max(initial=0) >= _TARGET_VOCAB_SIZE
        or np.unique(draft_to_target).size != _DRAFT_VOCAB_SIZE
    ):
        raise ValueError("invalid draft token map")

    network = _Network()
    network.load_weights(
        [
            (name, value.astype(mx.float16) if mx.issubdtype(value.dtype, mx.floating) else value)
            for name, value in weights.items()
        ]
    )
    mx.eval(network.parameters())
    network.eval()
    return Draft(network, draft_to_target)


class Draft:
    """Stateless, blockwise DFlash proposer."""

    layers = _TAP_LAYERS

    def __init__(self, network: object, draft_to_target: object) -> None:
        self._network = network
        self._draft_to_target = draft_to_target

    def context(self, taps, cache=None):
        """Every layer receives the same projection of confirmed target states."""
        from mlx_qwen3_asr.decoder import KVCache
        from mlx_qwen3_asr.mrope import apply_rotary_pos_emb

        if cache is None:
            cache = KVCache(_DRAFT_LAYERS)
        start, end = cache.offset, taps[0].shape[1]
        if start == end:
            return cache
        if start > end or end + _BLOCK_SIZE > _MAX_POSITION_EMBEDDINGS:
            raise ValueError("invalid draft prefix")
        net = self._network
        ctx = net.hidden_norm(net.fc(mx.concatenate([tap[:, start:] for tap in taps], axis=-1)))
        cos, sin = net.rotary_emb(positions(start, end - start), dtype=ctx.dtype)
        for i, layer in enumerate(net.layers):
            attn = layer.self_attn
            shape = (1, end - start, attn.num_kv_heads, attn.head_dim)
            k = attn.k_norm(attn.k_proj(ctx).reshape(shape)).transpose(0, 2, 1, 3)
            v = attn.v_proj(ctx).reshape(shape).transpose(0, 2, 1, 3)
            _, k = apply_rotary_pos_emb(k, k, cos, sin)
            cache.update(k, v, i)
        return cache

    def propose(self, model, context, anchor):
        """Read proposals from mask positions and discard the scratch block."""
        from mlx_qwen3_asr.decoder import _create_causal_mask_with_prefix

        ids = mx.array([[anchor] + [_MASK_TOKEN_ID] * (_BLOCK_SIZE - 1)], dtype=mx.int32)
        hidden = model.model.embed_tokens(ids)
        net = self._network
        cos, sin = net.rotary_emb(positions(context.offset, _BLOCK_SIZE), dtype=hidden.dtype)
        mask = _create_causal_mask_with_prefix(_BLOCK_SIZE, context.offset, hidden.dtype)
        cache = context.fork()
        for i, layer in enumerate(net.layers):
            hidden = layer(hidden, cos, sin, mask=mask, cache=cache, layer_idx=i)
        logits = net.lm_head(net.norm(hidden[:, 1:]))
        index = np.asarray(mx.argmax(logits, axis=-1))[0]
        return self._draft_to_target[index].tolist()


def positions(offset, width):
    return mx.broadcast_to(mx.arange(offset, offset + width), (1, 3, width))
