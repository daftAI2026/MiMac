package localasr

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

// Open revalidates the selected manifest and model files before each press.
// The HTTP request is deferred until Drain.
func Open(ctx context.Context, path string) (*Recognizer, error) {
	plugin, err := load(ctx, path)
	if err != nil {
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
