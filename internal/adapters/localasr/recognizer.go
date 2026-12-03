package localasr

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/audiosession"
)

type Recognizer interface {
	audiosession.Sink
	FinalText() (string, error)
	SetPartialHandler(func(stable, tentative string)) error
}

// Open revalidates the manifest and model files before each press. A refresh
// may select a different plugin; this instance remains bound to its path.
func (p *Plugin) Open(ctx context.Context, partials bool) (Recognizer, error) {
	return Open(ctx, p.Path, partials)
}

func Open(ctx context.Context, path string, partials bool) (Recognizer, error) {
	plugin, err := load(ctx, path)
	if err != nil {
		return nil, err
	}
	if plugin.Transport == "stdio_jsonl" {
		return openWorker(ctx, plugin, partials && plugin.Streaming)
	}
	cfg, err := plugin.httpConfig()
	if err != nil {
		return nil, err
	}
	client, err := openaispeech.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &httpRecognizer{Sink: client.NewSink(), session: ctx}, nil
}

type httpRecognizer struct {
	*openaispeech.Sink
	session context.Context
}

func (*httpRecognizer) SetPartialHandler(func(string, string)) error { return nil }

func (s *httpRecognizer) Drain(ctx context.Context) error {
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
