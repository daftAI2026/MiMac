package main

import (
	"errors"
	"testing"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

// Hold the actual runtime completion after claimDrain but before MyGo runs it.
// CancelDrain can no longer cancel the old result at this point.
func TestDeferredPressRevokesQueuedDelivery(t *testing.T) {
	for _, mode := range []string{"deferred", "released", "ignored_local", "invalid_identity", "invalid_binding"} {
		t.Run(mode, func(t *testing.T) {
			s, tasks, source, sink, delivered := newTranscriptAudioHost(t, nil)
			s.tools, s.currentVoiceTool = builtInVoiceTools(), openAISpeechToolID
			s.audioSession.toolID = s.currentVoiceTool
			s.preferencesState.value.KeepDictationText = true
			s.preferencesState.value.CopyDictationToClipboard = true
			s.historyJobs = newHistoryJobQueue()
			writes := 0
			s.clipboardWrite = func(string) error { writes++; return nil }
			view := &voiceOverlayOutcomeSpy{}
			d := s.coordinator
			d.voiceButton = "voice"
			d.resolveLocalVoice = func() (bridge.Binding, bool, error) { return bridge.NewAudioBinding(), true, nil }
			d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
				return deferredAudioRouteIdentity{generation: 1, toolID: s.currentVoiceTool}, mode != "invalid_identity"
			}
			if mode != "ignored_local" {
				d.cancelDrainingVoice = s.cancelDrainingCloudSpeech
			}
			first, token := beginTranscriptAudioSession(t, s)
			original := s.clipboardPress
			runHostTask(t, tasks)
			waitHostSignal(t, source.reading)
			testutil.NoError(t, d.step(bridge.VoiceEnded(first)))
			waitHostSignal(t, sink.drainStarted)
			queued := runAndReturnHostTask(t, tasks)
			if sink.transcriptCalls.Load() != 1 || !original.released.Load() {
				t.Fatal("missing queued final")
			}
			next, err := bridge.NewPressToken(first.Device(), "voice", 2)
			testutil.NoError(t, err)
			if mode == "invalid_binding" {
				rejected := errors.New("invalid binding")
				d.resolveLocalVoice = func() (bridge.Binding, bool, error) { return bridge.Binding{}, true, rejected }
				if _, deferred, err := d.voiceInput(next); deferred || !errors.Is(err, rejected) {
					t.Error("rejected press displaced the active result")
				}
			} else {
				acceptVoiceAudioEdge(t, d, first.Device(), next, devices.EdgeDown)
			}
			snap := d.core.Snapshot()
			preempted := mode == "deferred" || mode == "released"
			if snap.HasDeferredVoice != preempted || snap.Session.Token != token || snap.Session.Phase != bridge.PhaseDraining {
				t.Fatalf("unexpected admission: %+v", snap)
			}
			if mode == "released" {
				acceptVoiceAudioEdge(t, d, first.Device(), next, devices.EdgeUp)
			}
			s.uninsertedDictation = "current"
			s.voiceOverlay.view = view
			queued()
			waitHostSignal(t, sink.closed)
			want := boolNumber(!preempted)
			if len(delivered.entries()) != want || writes != want || view.outcomes != want || preempted && (s.uninsertedDictation != "current" || s.dictationDeliveryNotice != nil) {
				t.Errorf("delivered=%d copied=%d HUD=%d menu changed=%v", len(delivered.entries()), writes, view.outcomes, s.uninsertedDictation != "current")
			}
			if historyJobCountForTest(s.historyJobs) != 1+boolNumber(preempted) {
				t.Fatal("missing original history")
			}
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			runHistoryJobForTest(t, s.historyJobs, store)
			wantDelivery := ""
			if preempted {
				runHistoryJobForTest(t, s.historyJobs, store)
				wantDelivery = dictationhistory.DeliveryAvailable
			}
			row, err := store.Get(original.id)
			if err != nil || row.Transcript != sink.text || row.Outcome.Delivery != wantDelivery {
				t.Fatalf("lost old final: %v", err)
			}
		})
	}
}
