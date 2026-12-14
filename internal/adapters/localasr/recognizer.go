// [INPUT] A press context, the selected manifest and its route-owned runtime.
// [OUTPUT] A bounded PCM sink and a final local or loopback transcript.
// [POS] Per-press adapter entry point. Update CLAUDE.md when this changes.
package localasr

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

// Open retains the standalone loopback plugin entry point.
func Open(ctx context.Context, path string) (*Recognizer, error) {
	return (*Runtime)(nil).Open(ctx, path)
}

// Open freezes the manifest for one press. Imported HTTP plugins revalidate
// files immediately. The managed worker validates files before a cold load.
func (r *Runtime) Open(ctx context.Context, path string) (*Recognizer, error) {
	plugin, err := readManifest(ctx, path)
	if err != nil {
		return nil, err
	}
	if model, managed := plugin.managedModel(); managed {
		if r == nil {
			return nil, errors.New("local ASR: managed runtime unavailable")
		}
		load, release, err := r.beginPress(ctx, plugin, model)
		if err != nil {
			return nil, err
		}
		sink := openaispeech.NewBatchSink(func(ctx context.Context, pcm []byte) (string, error) {
			return r.transcribe(ctx, pcm, load)
		})
		return &Recognizer{Sink: sink, session: ctx, release: release}, nil
	}
	if err := plugin.checkAssets(ctx); err != nil {
		return nil, err
	}
	cfg, err := plugin.httpConfig()
	if err != nil {
		return nil, err
	}
	client, err := openaispeech.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Recognizer{Sink: client.NewSink(), session: ctx}, nil
}

type Recognizer struct {
	*openaispeech.Sink
	session context.Context
	release func()
}

func (s *Recognizer) Drain(ctx context.Context) error {
	if err := s.session.Err(); err != nil {
		return err
	}
	drain, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.session, cancel)
	defer stop()
	defer cancel()
	err := s.Sink.Drain(drain)
	return errors.Join(err, s.session.Err())
}

func (s *Recognizer) Close() error {
	err := s.Sink.Close()
	if s.release != nil {
		s.release()
	}
	return err
}
