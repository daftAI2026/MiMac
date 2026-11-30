package main

import (
	"context"
	"path/filepath"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

// The menu owns the result separately from live dictation. A later successful
// press can finish while this older, interrupted recording is being transcribed.
type interruptedDictation struct {
	cancel context.CancelFunc
	text   string
}

const recoveredDictationAvailable = "中断的听写已恢复，可从菜单栏复制"

func (s *shell) forgetInterruptedDictation() {
	if previous := s.interruptedDictation; previous != nil {
		previous.cancel()
		s.interruptedDictation = nil
		if s.voiceStartBlocked == recoveredDictationAvailable {
			s.voiceStartBlocked = ""
		}
	}
}

func (c *liveAudioConnection) takeInterruptedOrigin(token bridge.SessionToken) recoverySelectionObserver {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.closing || c.isClosed {
		return nil
	}
	if route, ok := c.route.(interface {
		takeInterruptedOrigin(bridge.SessionToken) recoverySelectionObserver
	}); ok {
		return route.takeInterruptedOrigin(token)
	}
	return nil
}

// Audio host owns the original observer only after the receiver has stopped.
// Normal presses keep using the route's existing editor-reconnect lifecycle.
type interruptedFocusWatch struct {
	token  bridge.SessionToken
	origin recoverySelectionObserver
	stop   func() bool
}

func (w *interruptedFocusWatch) start(token bridge.SessionToken, origin recoverySelectionObserver, observe func(int32) func() bool) {
	if origin == nil {
		return
	}
	w.close()
	w.token, w.origin = token, origin
	if pid := origin.CapturedProcessID(); pid > 0 {
		w.stop = observe(pid)
	}
}

func (w *interruptedFocusWatch) close() {
	if w.stop != nil {
		w.stop()
	}
	if w.origin != nil {
		_ = w.origin.Close()
	}
	*w = interruptedFocusWatch{}
}

func (w *interruptedFocusWatch) take(token bridge.SessionToken) (recoverySelectionObserver, bool) {
	if w.origin == nil || w.token != token {
		return nil, false
	}
	left := w.stop != nil && w.stop()
	origin := w.origin
	*w = interruptedFocusWatch{}
	return origin, left
}

func transcribeWithInstalledModel(ctx context.Context, rate int, samples []int16) (string, error) {
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return "", err
	}
	locale, err := selectedAppleSpeechRouteLocale()
	if err != nil {
		return "", err
	}
	return transcribeInterruptedLocally(ctx, filepath.Join(resources, "libMiMacSpeech.dylib"), locale, rate, samples)
}

func (s *shell) recoverInterruptedDictation(recording *audiosession.ReceiverPCM, switched func() bool,
	transcribe func(context.Context, int, []int16) (string, error), post func(func())) {
	// The caller has admitted a complete recording. The worker owns its copy
	// while the menu may concurrently save or replace its original.
	audio, _ := snapshotInterruptedRecording(recording)
	ctx, cancel := context.WithCancel(context.Background())
	job := &interruptedDictation{cancel: cancel}
	s.interruptedDictation = job
	if s.interruptedRecognizer == nil {
		s.interruptedRecognizer = make(chan struct{}, 1)
	}
	gate := s.interruptedRecognizer
	token := recording.Token
	go func() {
		defer clear(audio.samples)
		defer cancel()
		// The one-shot check releases the original editor anchor, including on
		// cancellation. No recognition or keyboard event touches the new field.
		if !switched() || ctx.Err() != nil {
			return
		}
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			return
		}
		text, err := transcribe(ctx, audio.sampleRate, audio.samples)
		if ctx.Err() != nil {
			return
		}
		post(func() {
			if s.closing || s.interruptedDictation != job {
				return
			}
			traceAudioSession(token.Device().Generation(), 0, token.ID(), "interrupted_local_transcription", err)
			if err != nil || text == "" {
				return
			}
			job.text = text
			if s.voiceStartBlocked == interruptedRecordingAvailable {
				s.voiceStartBlocked = recoveredDictationAvailable
			}
			s.invalidateDeviceView()
		})
	}()
}
