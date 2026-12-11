package main

import (
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/applespeech"

	"context"
	"slices"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/bridge"
)

func TestLocalCaptionFallbackIsOffByDefault(t *testing.T) {
	preferences := defaultHostPreferences()
	if preferences.LocalCaptionFallback {
		t.Fatal("local caption fallback defaulted on")
	}
	s := &shell{preferencesState: preferencesState{value: preferences}}
	if press := s.newLocalCaptionPress(nil, bridge.SessionToken{}, applecaptions.RecognizerSlot{}); press != nil {
		t.Fatal("disabled fallback created a per-press consumer")
	}
}

func TestLocalCaptionConsumerIsCreatedOnlyForAdmittedToken(t *testing.T) {
	s, tasks, source, sink := newSessionHostTest(t)
	reader := applecaptions.New(context.Background(), "", "", nil)
	var policyTokens []bridge.SessionToken
	s.audioSession.captionPolicy = func(token bridge.SessionToken) *localCaptionPress {
		policyTokens = append(policyTokens, token)
		return &localCaptionPress{token: token, reader: reader}
	}

	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	waitHostSignal(t, source.reading)
	token := s.coordinator.core.Snapshot().Session.Token
	if len(policyTokens) != 1 || policyTokens[0] != token {
		t.Fatalf("caption policy tokens = %v, want only admitted token %v", policyTokens, token)
	}
	if got := s.audioSession.localCaptionFor(token); got != reader {
		t.Fatal("caption consumer was not bound to the admitted token")
	}
	if got := s.audioSession.localCaptionFor(bridge.SessionToken{}); got != nil {
		t.Fatal("caption consumer was returned for a different token")
	}

	if err := s.audioSession.Submit(bridge.PrepareSourceEffect{Token: token}); err != nil {
		t.Fatal(err)
	}
	if len(policyTokens) != 1 {
		t.Fatalf("duplicate PrepareSourceEffect created %d consumers, want 1", len(policyTokens))
	}

	if err := s.coordinator.step(bridge.VoiceEnded(press)); err != nil {
		t.Fatal(err)
	}
	if reader.Reason() != applecaptions.KeyReleased {
		t.Fatalf("caption reader after physical release = %v", reader.Reason())
	}
	runHostTask(t, tasks)
	waitHostSignal(t, sink.closed)
}

type captionPrimaryObserver struct {
	pcm     []int16
	at      time.Time
	cleared int
}

func (o *captionPrimaryObserver) Observe(pcm []int16, at time.Time) {
	o.pcm = append(o.pcm, pcm...)
	o.at = at
}
func (o *captionPrimaryObserver) Clear() { o.cleared++ }

func TestPrimaryObserverContinuesAfterCaptionStops(t *testing.T) {
	reader := applecaptions.New(context.Background(), "", "", nil)
	primary := &captionPrimaryObserver{}
	observer := captionedPCMObserver{primary: primary, captions: reader}
	now := time.Now()
	observer.Observe([]int16{12, 23}, now)
	reader.Stop(applecaptions.Disabled)
	observer.Observe([]int16{34}, now.Add(time.Second))
	observer.Clear()
	if !slices.Equal(primary.pcm, []int16{12, 23, 34}) || primary.at != now.Add(time.Second) || primary.cleared != 1 {
		t.Fatalf("primary observer lost source data or lifetime: %+v", primary)
	}
}

func TestLocalCaptionCaptureSlotKeepsLiveDraftWhenProviderIsSilent(t *testing.T) {
	token := voiceInterimTestToken(t, 1)
	s := &shell{audioSession: &audioSessionHost{}}
	reader := applecaptions.New(context.Background(), "", "", nil)
	defer reader.Stop(applecaptions.Canceled)
	s.audioSession.localCaption.Store(&localCaptionPress{token: token, reader: reader})
	r := newIMECaptureRelay(token, &captureTestTarget{open: new(bool)}, func() bool { return true }, func(fn func()) { fn() })
	r.sink.Arm()
	s.stagedIMECapture = r
	p := &historyPress{token: token}
	p.observed, p.cancel = context.WithCancel(context.Background())
	defer p.cancel()
	feed := &s.voiceOverlay.interim
	feed.SetEnabled(true)
	s.beginDictationRelay(p)

	// An overlarge synthetic block fails before any native initialization and
	// distinguishes an eligible PCM observer from a dormant observer.
	reader.Observe(make([]int16, applespeech.MaxBlockSamples+1), time.Now())
	if err := reader.Err(); err == nil {
		t.Fatal("capturing slot left the optional PCM caption reader ineligible")
	}
	feed.Publish(token, "", "synthetic local draft")
	if got := feed.Snapshot(token); got.Tentative != "synthetic local draft" {
		t.Fatalf("silent slot hid the local draft: %+v", got)
	}
	r.sink.SetMarkedText(nil, "synthetic native draft", ui.TextInputRange{})
	feed.Publish(token, "", "later local draft")
	if got := feed.Snapshot(token); got.Tentative != "synthetic native draft" {
		t.Fatalf("local draft replaced native draft: %+v", got)
	}
	r.interrupt()
	<-r.Done()
	if feed.Publish(token, "", "late local draft") || !feed.Snapshot(token).Clear {
		t.Fatal("interrupted slot accepted stale caption text")
	}
}
