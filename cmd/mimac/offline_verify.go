// [INPUT] Explicit isolated Dev check, the installed managed Qwen 0.6B and bundled resources.
// [OUTPUT] Actual worker selection for one synthetic decode, without recording or text.
// [POS] Pre-UI diagnostic. Does not initialize a device or write settings.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
)

func verifyOfflineASR(out io.Writer) error {
	root, err := localASRSettingsRoot(nil)
	if err != nil {
		return err
	}
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), localasr.DrainTimeout)
	defer cancel()
	const id = "qwen3-asr-0-6b"
	plugin, err := localasr.InspectModelWithResources(ctx, root, resources, id)
	if err != nil {
		return err
	}
	if !managedQwen(plugin) || plugin.ID != id {
		return errors.New("verification requires managed Qwen 0.6B")
	}
	r := localasr.NewRuntime(resources, nil)
	defer r.Close()
	recognizer, err := r.OpenVerifiedWithOptions(ctx, plugin, localasr.RequestOptions{DFlashEnabled: draftPreference(ctx, root, id)})
	if err != nil {
		return err
	}
	defer recognizer.Close()
	// A nonzero pulse makes the real worker run. A silence-only check would
	// complete locally without submitting a single foreground request.
	pcm := make([]int16, localasr.SampleRate)
	pcm[len(pcm)/2] = 128
	if err = recognizer.TryWrite(pcm); err != nil {
		return err
	}
	if err = recognizer.Drain(ctx); err != nil {
		return err
	}
	meta := recognizer.WorkerMetadata()
	if !meta.RequestIssued || meta.Timing.Requests != 1 || meta.Audio.ReceivedSamples != len(pcm) || meta.Backend == "" {
		return errors.New("worker did not confirm the synthetic request")
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"decoder": meta.Decoder, "pid": os.Getpid(), "model": id, "backend": meta.Backend, "mlx_fallback": meta.MLXFallback,
		"dflash_requested": meta.DFlashRequested, "dflash_loaded": meta.DFlashLoaded,
		"samples": meta.Audio.ReceivedSamples, "requests": meta.Timing.Requests, "startup_ms": meta.Timing.Startup.Milliseconds(), "decode_ms": meta.Timing.Decode.Milliseconds(),
	})
}
