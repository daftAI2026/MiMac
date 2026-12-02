package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"

	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

// A supplement renders only during one admitted press. The selected input
// method retains the original PCM sink and is the sole owner of its edits.
type localCaptionPress struct {
	token  bridge.SessionToken
	reader *applecaptions.Consumer
}

func (s *shell) applyLocalCaptionPreference(enabled bool) error {
	next := s.preferencesState.value
	next.LocalCaptionFallback = enabled
	if err := s.savePreferences(next); err != nil {
		return err
	}
	if !enabled && s.audioSession != nil {
		if active := s.audioSession.localCaption.Load(); active != nil {
			active.reader.Stop(applecaptions.Disabled)
		}
	}
	s.syncVoiceOverlay()
	return nil
}

func (s *shell) newLocalCaptionPress(ctx context.Context, token bridge.SessionToken, slot applecaptions.RecognizerSlot) *localCaptionPress {
	if r := s.stagedIMECapture; r != nil && r.token == token {
		return nil
	}
	prefs := s.preferencesState.value
	tool := s.selectedVoiceTool()
	if s.closing || s.preferencesState.loadFailed || !s.voicePresentationActive() || s.voiceOverlay.err != nil ||
		!prefs.LocalCaptionFallback || !prefs.ShowLiveText ||
		prefs.VoicePresentation != voicePresentationDotBar || !voiceToolUsesNativeMarkedText(tool) ||
		tool.id != s.liveAudio.toolID || token.Device().Generation() != s.liveAudio.generation {
		return nil
	}
	path, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return nil
	}
	locale, err := currentAppleSpeechLocale()
	if err != nil {
		return nil
	}
	feed := &s.voiceOverlay.interim
	reader := slot.NewConsumer(ctx, filepath.Join(path, "libMiMacSpeech.dylib"), locale, func(stable, tentative string) {
		feed.publish(ctx, token, stable, tentative)
	})
	return &localCaptionPress{token: token, reader: reader}
}

func (h *audioSessionHost) localCaptionFor(token bridge.SessionToken) *applecaptions.Consumer {
	if h != nil {
		if press := h.localCaption.Load(); press != nil && press.token == token {
			return press.reader
		}
	}
	return nil
}

type captionedPCMObserver struct {
	primary  audiosession.PCMObserver
	captions *applecaptions.Consumer
}

func (o captionedPCMObserver) Observe(pcm []int16, at time.Time) {
	if o.primary != nil {
		o.primary.Observe(pcm, at)
	}
	o.captions.Observe(pcm, at)
}

func (o captionedPCMObserver) Clear() {
	if o.primary != nil {
		o.primary.Clear()
	}
	o.captions.Clear()
}
