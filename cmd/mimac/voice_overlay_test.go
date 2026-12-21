// [INPUT] Synthetic devices, overlay renderer and host sessions.
// [OUTPUT] Token-scoped presentation and cleanup checks.
// [POS] Host voice overlay regressions.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/dotscope"
	"mimac.local/mimac/internal/platform/siriglass"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/testutil/dotfixture"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testDotView(t *testing.T) *voiceDotView {
	t.Helper()
	model, err := dotscope.Open(dotfixture.Library(t, "../.."))
	testutil.NoError(t, err)
	t.Cleanup(model.Close)
	return &voiceDotView{model: model, visible: true}
}

type fakeVoiceOverlay struct {
	frames              []voiceOverlayFrame
	hides, closes       int
	updateErr, closeErr error
}

func (v *fakeVoiceOverlay) Update(f voiceOverlayFrame) error {
	v.frames = append(v.frames, f)
	return v.updateErr
}
func (v *fakeVoiceOverlay) Hide() error  { v.hides++; return nil }
func (v *fakeVoiceOverlay) Close() error { v.closes++; return v.closeErr }

func TestVoiceOverlayTracksRealSessionWithoutOwningAudio(t *testing.T) {
	s, tasks, source, sink := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	view := &fakeVoiceOverlay{}
	opened := 0
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) { opened++; return view, nil }
	s.syncVoiceOverlay()
	if opened != 0 {
		t.Fatal("idle created a renderer")
	}
	press := beginHostVoice(t, s)
	s.syncVoiceOverlay()
	if opened != 1 || len(view.frames) != 1 || view.frames[0].Label != "正在准备语音" {
		t.Fatalf("preparation not presented: opens=%d frames=%+v", opened, view.frames)
	}
	runHostTask(t, tasks)
	source.samples <- []int16{-32768, 0, 0, 0}
	select {
	case <-sink.writes:
	case <-time.After(time.Second):
		t.Fatal("source did not reach sink")
	}
	f := s.voiceOverlayFrameAt(time.Now())
	if !f.Visible || f.Label != "正在收音" || f.DB < -6.1 || f.DB > -5.9 || f.Token != s.coordinator.core.Snapshot().Session.Token {
		t.Fatalf("current PCM not presented: %+v", f)
	}
	if stale := s.voiceOverlayFrameAt(time.Now().Add(time.Second)); !stale.Visible || stale.DB != -60 {
		t.Fatalf("stale level remained loud: %+v", stale)
	}
	before := s.coordinator.core.Snapshot()
	s.closeVoiceOverlay()
	if after := s.coordinator.core.Snapshot(); !after.HasSession || after.Session.Token != before.Session.Token {
		t.Fatal("closing display changed audio session")
	}
	if view.closes != 1 {
		t.Fatal("display did not release renderer")
	}
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
	s.syncVoiceOverlay()
	if opened != 1 || s.voiceOverlayFrameAt(time.Now()).Visible {
		t.Fatal("drained session recreated the renderer")
	}
}

func TestVoiceOverlayShortPressCoreProjection(t *testing.T) {
	for _, tc := range []struct {
		name           string
		policy         bridge.EndPolicy
		prepared       bool
		drainOnRelease bool
	}{
		{"exact edge released before prepared", bridge.PolicyExactEdge, false, false},
		{"after drain released before prepared", bridge.PolicyAfterDrain, false, true},
		{"exact edge released from capture", bridge.PolicyExactEdge, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, _ := newSessionHostTest(t)
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.VoicePresentation = voicePresentationDotBar
			s.applyVoicePresentationSelection()
			core := s.coordinator.core
			binding, err := bridge.NewBinding(tc.policy, "Space")
			testutil.NoError(t, err)
			device, err := bridge.NewDevice("short-press-test", 1)
			testutil.NoError(t, err)
			press, err := bridge.NewPressToken(device, "voice", 1)
			testutil.NoError(t, err)
			step := func(events ...bridge.Event) {
				t.Helper()
				for _, event := range events {
					// Replay the Core events without dispatching hardware or source effects.
					if _, err := core.Step(event); err != nil {
						t.Fatal(err)
					}
				}
			}
			step(bridge.Configure(binding), bridge.RouteAvailable(true), bridge.ScopeAvailable(true),
				bridge.DeviceConnected(device), bridge.VoiceBegan(press))
			token := core.Snapshot().Session.Token
			assertFrame := func(phase bridge.Phase, wantToken bridge.SessionToken) {
				t.Helper()
				frame := s.voiceOverlayFrameAt(time.Now())
				if frame.Visible != (phase != 0) || frame.Phase != phase || frame.Token != wantToken {
					t.Fatalf("overlay present=%v phase=%v token=%v, want phase=%v token=%v", frame.Visible, frame.Phase, frame.Token, phase, wantToken)
				}
			}
			assertFrame(bridge.PhasePreparing, token)
			if tc.prepared {
				step(bridge.SourcePrepared(token, "fixture"))
				assertFrame(bridge.PhaseCapturing, token)
			}
			step(bridge.VoiceEnded(press))
			if tc.drainOnRelease {
				assertFrame(bridge.PhaseDraining, token)
				if !tc.prepared {
					step(bridge.SourcePrepared(token, "fixture"))
					assertFrame(bridge.PhaseDraining, token)
				}
				step(bridge.SourceDrained(token))
				assertFrame(0, bridge.SessionToken{})
			} else {
				assertFrame(0, bridge.SessionToken{})
				step(bridge.SourcePrepared(token, "late"))
				assertFrame(0, bridge.SessionToken{})
			}
		})
	}
}

func TestVoiceOverlayFailureDoesNotFailAudioOrRetry(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	opened := 0
	failed := errors.New("display unavailable")
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) { opened++; return nil, failed }
	press := beginHostVoice(t, s)
	s.syncVoiceOverlay()
	s.syncVoiceOverlay()
	if opened != 1 || s.voiceOverlay.err == nil {
		t.Fatal("renderer failure retried or was not recorded")
	}
	if !s.coordinator.core.Snapshot().HasSession || s.report.AudioError != "" || s.report.Error != "" {
		t.Fatal("display failure contaminated business result")
	}
	runHostTask(t, tasks)
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
}

func TestVoiceOverlayRenderFailureDoesNotStartTargetSuppression(t *testing.T) {
	for _, mode := range []voicePresentationMode{voicePresentationMiMacSphere, voicePresentationDotBar} {
		t.Run(string(mode), func(t *testing.T) {
			s, tasks, _, _ := newSessionHostTest(t)
			suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), blockFor: time.Second}
			setupVoicePromptSessionTarget(t, s, mode, suppressor)
			view := &fakeVoiceOverlay{updateErr: errors.New("local surface failed")}
			s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
				return view, nil
			}

			press := beginHostVoice(t, s)
			runHostTask(t, tasks)
			if phase := s.coordinator.core.Snapshot().Session.Phase; phase != bridge.PhaseCapturing {
				t.Fatalf("test did not reach the first capturing render: %v", phase)
			}
			s.syncVoiceOverlay()
			if s.voiceOverlay.err == nil || view.closes != 1 {
				t.Fatal("failed local surface was not retired")
			}
			if len(s.voiceOverlay.voicePrompt.jobs) != 0 || s.voiceOverlay.voicePrompt.baseline != nil {
				t.Fatal("target suppression started before the first local render succeeded")
			}
			select {
			case <-suppressor.called:
				t.Fatal("target suppressor was called for a failed local surface")
			default:
			}
			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			runHostTask(t, tasks)
		})
	}
}

func TestVoiceOverlayRenderDoesNotWaitForTargetWindowDiscovery(t *testing.T) {
	for _, mode := range []voicePresentationMode{voicePresentationMiMacSphere, voicePresentationDotBar} {
		t.Run(string(mode), func(t *testing.T) {
			s, tasks, _, _ := newSessionHostTest(t)
			suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), blockFor: 800 * time.Millisecond}
			setupVoicePromptSessionTarget(t, s, mode, suppressor)
			view := &fakeVoiceOverlay{}
			s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
				return view, nil
			}

			press := beginHostVoice(t, s)
			s.syncVoiceOverlay() // The initial preparing frame makes the local surface visible.
			if len(view.frames) != 1 || view.frames[0].Phase != bridge.PhasePreparing {
				t.Fatalf("local surface was not shown during preparation: %+v", view.frames)
			}
			runHostTask(t, tasks)
			s.syncVoiceOverlay()
			waitForVoicePromptSignal(t, suppressor.called)
			started := time.Now()
			s.syncVoiceOverlay()
			if elapsed := time.Since(started); elapsed >= suppressor.blockFor/2 {
				t.Fatalf("local render waited for target-window discovery: %s", elapsed)
			}
			if len(view.frames) < 2 || view.frames[len(view.frames)-1].Phase != bridge.PhaseCapturing {
				t.Fatalf("local surface did not update while target discovery was active: %+v", view.frames)
			}

			s.closeVoiceOverlay() // Cancels and joins the deliberately blocked lookup.
			if !s.coordinator.core.Snapshot().HasSession {
				t.Fatal("closing the local display ended the audio session")
			}
			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			runHostTask(t, tasks)
		})
	}
}

func TestFollowToolKeepsNativePromptAndDoesNotCaptureBaseline(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{})}
	setupVoicePromptSessionTarget(t, s, voicePresentationFollowTool, suppressor)
	if s.voicePresentationActive() || s.voiceOverlay.voicePrompt.baseline != nil {
		t.Fatal("follow-tool mode enabled a local surface or captured a suppression baseline")
	}
	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	s.syncVoiceOverlay()
	select {
	case <-suppressor.called:
		t.Fatal("follow-tool mode suppressed the native input-method prompt")
	default:
	}
	if !s.coordinator.core.Snapshot().HasSession {
		t.Fatal("follow-tool display mode changed the voice session")
	}
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
}

func TestLocalPresentationStyleSwapKeepsTheSessionPromptLease(t *testing.T) {
	for _, transition := range [][2]voicePresentationMode{
		{voicePresentationMiMacSphere, voicePresentationDotBar},
		{voicePresentationDotBar, voicePresentationMiMacSphere},
	} {
		name := string(transition[0]) + "-to-" + string(transition[1])
		t.Run(name, func(t *testing.T) {
			s, tasks, _, _ := newSessionHostTest(t)
			lease := newVoicePromptTestLease()
			suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), lease: lease}
			setupVoicePromptSessionTarget(t, s, transition[0], suppressor)
			var views []*fakeVoiceOverlay
			s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
				view := &fakeVoiceOverlay{}
				views = append(views, view)
				return view, nil
			}

			press := beginHostVoice(t, s)
			s.syncVoiceOverlay()
			runHostTask(t, tasks)
			s.syncVoiceOverlay()
			waitForVoicePromptSignal(t, suppressor.called)
			token := s.coordinator.core.Snapshot().Session.Token
			job := s.voiceOverlay.voicePrompt.jobs[token]
			if job == nil {
				t.Fatal("capturing session did not own its target lease")
			}

			testutil.NoError(t, s.applyVoicePresentationPreference(transition[1]))
			if !s.voicePresentationActive() || s.voiceOverlay.mode != transition[1] || len(views) != 2 || views[0].closes != 1 {
				t.Fatal("local style replacement did not install the next display")
			}
			if s.voiceOverlay.voicePrompt.jobs[token] != job || job.explicitStop || suppressor.calls.Load() != 1 || lease.restoreCalls.Load() != 0 {
				t.Fatal("local style replacement retired or duplicated the same session prompt lease")
			}
			if !s.coordinator.core.Snapshot().HasSession || s.coordinator.core.Snapshot().Session.Token != token {
				t.Fatal("local style replacement changed the audio session")
			}

			s.finishVoicePromptPresentation(token)
			waitForVoicePromptSignal(t, lease.dismissStarted)
			close(lease.allowDismiss)
			s.waitVoicePromptPresentationRestore()
			if lease.dismissCalls.Load() != 1 || lease.restoreCalls.Load() != 0 {
				t.Fatal("natural end did not preserve the lease's dismissal path")
			}
			s.closeVoiceOverlay()
			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			runHostTask(t, tasks)
		})
	}
}

func TestFailedLocalStyleReplacementRestoresTargetPrompt(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	lease := newVoicePromptTestLease()
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), lease: lease}
	setupVoicePromptSessionTarget(t, s, voicePresentationMiMacSphere, suppressor)
	var views []*fakeVoiceOverlay
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
		view := &fakeVoiceOverlay{}
		if len(views) == 1 {
			view.updateErr = errors.New("replacement local surface failed")
		}
		views = append(views, view)
		return view, nil
	}

	press := beginHostVoice(t, s)
	s.syncVoiceOverlay()
	runHostTask(t, tasks)
	s.syncVoiceOverlay()
	waitForVoicePromptSignal(t, suppressor.called)
	token := s.coordinator.core.Snapshot().Session.Token
	testutil.NoError(t, s.applyVoicePresentationPreference(voicePresentationDotBar))
	waitForVoicePromptSignal(t, lease.restoreStarted)
	if s.voiceOverlay.err == nil || s.voiceOverlay.view != nil || !s.voiceOverlay.voicePrompt.jobs[token].explicitStop {
		t.Fatal("failed replacement did not retire the local view and restore the target prompt")
	}
	if !s.coordinator.core.Snapshot().HasSession || s.coordinator.core.Snapshot().Session.Token != token {
		t.Fatal("local renderer failure changed the audio session")
	}
	s.closeVoiceOverlay()
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
}

func TestSwitchingToFollowToolImmediatelyRestoresTargetPrompt(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	lease := newVoicePromptTestLease()
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), lease: lease}
	setupVoicePromptSessionTarget(t, s, voicePresentationDotBar, suppressor)
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
		return &fakeVoiceOverlay{}, nil
	}

	press := beginHostVoice(t, s)
	s.syncVoiceOverlay()
	runHostTask(t, tasks)
	s.syncVoiceOverlay()
	waitForVoicePromptSignal(t, suppressor.called)
	token := s.coordinator.core.Snapshot().Session.Token
	testutil.NoError(t, s.applyVoicePresentationPreference(voicePresentationFollowTool))
	waitForVoicePromptSignal(t, lease.restoreStarted)
	if s.voicePresentationActive() || !s.voiceOverlay.voicePrompt.jobs[token].explicitStop {
		t.Fatal("follow-tool mode did not immediately retire local presentation ownership")
	}
	if suppressor.calls.Load() != 1 {
		t.Fatal("follow-tool mode started a new native-prompt suppression")
	}
	s.closeVoiceOverlay()
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
}

func setupVoicePromptSessionTarget(t *testing.T, s *shell, mode voicePresentationMode, suppressor voicePromptSuppressor) {
	t.Helper()
	const toolID = "voice-doubao"
	const bundleID = "test.voice.inputmethod"
	tool := &voiceTool{
		id: toolID, voicePromptBundleID: bundleID,
		voicePromptSuppressor: func(int32, string) voicePromptSuppressor { return suppressor },
	}
	s.voiceToolsState = voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: toolID}
	s.liveAudio.toolID = toolID
	s.liveAudio.appPath = "/Applications/DoubaoIme.app"
	connection := newLiveAudioConnection(func(context.Context) (liveAudioRoute, error) {
		return &voicePromptTestRoute{bundleID: bundleID, pid: 42, executable: "DoubaoIme"}, nil
	})
	waitForVoicePromptSignal(t, connection.Done())
	s.liveAudio.connection = connection
	s.audioSession.connection = connection
	s.audioSession.toolID = toolID
	owner, err := bridge.NewDevice("synthetic-source", 1)
	testutil.NoError(t, err)
	s.liveAudio.owner, s.audioSession.owner = owner, owner
	s.liveAudio.generation = owner.Generation()
	t.Cleanup(func() {
		s.stopVoicePromptPresentation()
		s.waitVoicePromptPresentationRestore()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := connection.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.VoicePresentation = mode
	s.preferencesState.value.OnlyShowMiMacVoicePrompt = true
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	s.applyVoicePresentationSelection()
	s.prepareVoicePromptPresentation()
}

func TestVoiceOverlayCancelHidesAndCloseFailureRetainsOwner(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	view := &fakeVoiceOverlay{}
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) { return view, nil }
	beginHostVoice(t, s)
	s.syncVoiceOverlay()
	runHostTask(t, tasks)
	testutil.NoError(t, s.coordinator.step(bridge.RouteAvailable(false)))
	s.syncVoiceOverlay()
	if view.hides == 0 || s.voiceOverlayFrameAt(time.Now()).Visible {
		t.Fatal("cancelled session stayed visible")
	}
	view.closeErr = errors.New("pending native cleanup")
	s.closeVoiceOverlay()
	if s.voiceOverlay.view != view || s.voiceOverlay.err == nil {
		t.Fatal("failed close discarded renderer owner")
	}
	view.closeErr = nil
	s.closeVoiceOverlay()
	s.closeVoiceOverlay()
	if s.voiceOverlay.view != nil || view.closes != 2 {
		t.Fatal("successful retry did not release once")
	}
}

func TestVoiceOverlayPreferenceOnlyChangesDisplay(t *testing.T) {
	s, tasks, source, sink := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	opens := 0
	views := []*fakeVoiceOverlay{}
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
		opens++
		v := &fakeVoiceOverlay{}
		views = append(views, v)
		return v, nil
	}
	press := beginHostVoice(t, s)
	s.syncVoiceOverlay()
	runHostTask(t, tasks)
	token := s.coordinator.core.Snapshot().Session.Token
	testutil.NoError(t, s.applyVoicePresentationPreference(voicePresentationFollowTool))
	if s.voicePresentationActive() || !s.plugins.Active(audioSessionPlugin) ||
		views[0].closes != 1 || s.voiceOverlayFrameAt(time.Now()).Visible {
		t.Fatal("off preference did not retire the visible resources")
	}
	source.samples <- []int16{16000, 0}
	select {
	case <-sink.writes:
	case <-time.After(time.Second):
		t.Fatal("turning off display stopped PCM")
	}
	if !s.coordinator.core.Snapshot().HasSession || s.coordinator.core.Snapshot().Session.Token != token {
		t.Fatal("preference replaced the audio session")
	}
	testutil.NoError(t, s.applyVoicePresentationPreference(voicePresentationMiMacSphere))
	if !s.voicePresentationActive() || opens != 2 || len(views[1].frames) != 1 || views[1].frames[0].Token != token {
		t.Fatal("re-enable did not render the same live session")
	}
	testutil.NoError(t, s.applyVoicePresentationPreference(voicePresentationDotBar))
	if opens != 3 || views[1].closes != 1 || views[2].frames[0].Token != token || s.voiceOverlay.meter.enabled {
		t.Fatal("dot selection must replace the sphere on the same token without its spectrum analysis")
	}
	source.samples <- []int16{16384, -16384}
	select {
	case output := <-sink.writes:
		if len(output) != 2 || output[0] != 16384 || output[1] != -16384 {
			t.Fatalf("switch altered PCM: %v", output)
		}
	case <-time.After(time.Second):
		t.Fatal("dot selection interrupted delivery")
	}
	now := time.Now()
	reading := s.voiceOverlayFrameAt(now)
	if reading.Phase != bridge.PhaseCapturing || reading.Token != token || reading.CenteredRMS != .5 {
		t.Fatalf("dot input did not read this audio session: %+v", reading)
	}
	if stale := s.voiceOverlayFrameAt(now.Add(time.Second)); stale.CenteredRMS != 0 {
		t.Fatalf("dot reused stale input: %v", stale.CenteredRMS)
	}
	dot := testDotView(t)
	dot.project(reading, now, false)
	for i := 0; i < 45; i++ {
		dot.advance(now.Add(time.Duration(i)*voiceDotPeriod), reading, false)
	}
	if dot.model.Snapshot().Pose.Level <= 0 || dot.model.Snapshot().Pose.Opacity < 0.95 {
		t.Fatal("dot field did not react to the captured PCM")
	}
	badPath := filepath.Join(t.TempDir(), "directory")
	testutil.NoError(t, os.Mkdir(badPath, 0700))
	s.preferencesState.path = badPath
	if err := s.applyVoicePresentationPreference(voicePresentationFollowTool); err == nil {
		t.Fatal("write failure was ignored")
	}
	if s.preferencesState.value.VoicePresentation != voicePresentationDotBar || views[2].closes != 0 {
		t.Fatal("failed save changed visible state")
	}
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
	s.closeVoiceOverlay()
}

func TestLiveTextPreferencePublishesOnlyForTheCurrentDotSession(t *testing.T) {
	s, _, _, _ := newSessionHostTest(t)
	s.tools, s.currentVoiceTool = builtInVoiceTools(), appleSpeechToolID
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.VoicePresentation = voicePresentationDotBar
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	testutil.NoError(t, s.applyLiveTextPreference(true))
	s.applyVoicePresentationSelection()
	press := beginHostVoice(t, s)
	first := s.coordinator.core.Snapshot().Session.Token
	if frame := s.voiceOverlayFrameAt(time.Now()); !frame.ShowLiveText || frame.Token != first {
		t.Fatalf("live text was not bound to the active dot session: %+v", frame)
	}
	if !s.voiceOverlay.interim.Publish(first, "first stable", " tentative") {
		t.Fatal("active interim publication was rejected")
	}
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.InterimStable != "first stable" || frame.InterimTentative != " tentative" {
		t.Fatalf("live text frame = %+v, want current draft", frame)
	}
	testutil.NoError(t, s.coordinator.step(bridge.RouteAvailable(false)))
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.InterimStable != "" || frame.InterimTentative != "" {
		t.Fatalf("cancelled session retained text: %+v", frame)
	}
	if s.voiceOverlay.interim.Publish(first, "late canceled draft", "") {
		t.Fatal("cancelled session publication was accepted")
	}
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	testutil.NoError(t, s.coordinator.step(bridge.RouteAvailable(true)))
	device, err := bridge.NewDevice("synthetic-source", 1)
	testutil.NoError(t, err)
	secondPress, err := bridge.NewPressToken(device, "voice", 2)
	testutil.NoError(t, err)
	testutil.NoError(t, s.coordinator.step(bridge.VoiceBegan(secondPress)))
	second := s.coordinator.core.Snapshot().Session.Token
	if second == first || second.ID() == first.ID() {
		t.Fatal("Core reused the retired session ID")
	}
	frame := s.voiceOverlayFrameAt(time.Now())
	if !frame.ShowLiveText || frame.InterimStable != "" || frame.InterimTentative != "" || frame.Token != second {
		t.Fatalf("new session did not start with an empty live-text buffer: %+v", frame)
	}
	if s.voiceOverlay.interim.Publish(first, "late old draft", "") || s.voiceOverlay.interim.Snapshot(second) != (voiceInterimDraft{}) {
		t.Fatal("late old-session text crossed into the new session")
	}
	testutil.NoError(t, s.coordinator.step(bridge.RouteAvailable(false)))
}

type capturedMarkedTextWatch struct {
	ctx    context.Context
	draft  func(string)
	status func(textoutput.MarkedTextWatchStatus)
}

func TestNativeMarkedTextWatchIsScopedToDoubaoAndWeTypeDotSessions(t *testing.T) {
	for _, toolID := range []string{"voice-doubao", "voice-wetype"} {
		t.Run(toolID, func(t *testing.T) {
			s, _, _, _ := newSessionHostTest(t)
			s.tools = builtInVoiceTools()
			s.currentVoiceTool = toolID
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.VoicePresentation = voicePresentationDotBar
			s.preferencesState.value.ShowLiveText = true
			watches := make([]capturedMarkedTextWatch, 0, 1)
			s.voiceOverlay.watchMarked = func(ctx context.Context, onDraft func(string), onStatus func(textoutput.MarkedTextWatchStatus)) {
				watches = append(watches, capturedMarkedTextWatch{ctx: ctx, draft: onDraft, status: onStatus})
			}
			s.applyVoicePresentationSelection()
			press := beginHostVoice(t, s)
			token := s.coordinator.core.Snapshot().Session.Token
			s.liveAudio.toolID = s.currentVoiceTool
			s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
			if frame := s.voiceOverlayFrameAt(time.Now()); !frame.Visible || frame.Token != token || len(watches) != 1 {
				t.Fatalf("marked-text watch did not start for active %s session: frame=%+v watches=%d", toolID, frame, len(watches))
			}
			watches[0].status(textoutput.MarkedTextWatchUnsupported)
			s.voiceOverlayFrameAt(time.Now())
			if got := textoutput.MarkedTextWatchStatus(s.voiceOverlay.markedText.reportedStatus.Load()); got != textoutput.MarkedTextWatchUnsupported {
				t.Fatalf("caption watch status = %q, want current-session unsupported", got.Code())
			}
			watches[0].draft("合成预编辑")
			if frame := s.voiceOverlayFrameAt(time.Now()); frame.InterimStable != "" || frame.InterimTentative != "合成预编辑" || frame.InterimClear {
				t.Fatalf("marked text did not reach the caption frame: %+v", frame)
			}
			watches[0].draft("")
			if frame := s.voiceOverlayFrameAt(time.Now()); !frame.InterimClear || frame.InterimStable != "" {
				t.Fatalf("empty marked range did not clear the caption: %+v", frame)
			}

			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			frame := s.voiceOverlayFrameAt(time.Now())
			if !frame.InterimClear || len(watches) != 1 {
				t.Fatalf("physical key release did not clear the caption: %+v watches=%d", frame, len(watches))
			}
			select {
			case <-watches[0].ctx.Done():
			default:
				t.Fatal("physical key release did not cancel the native marked-text watcher")
			}
			watches[0].draft("stale after keyup")
			if got := s.voiceOverlay.interim.Snapshot(token); got != (voiceInterimDraft{}) {
				t.Fatalf("retired watcher republished text after keyup: %+v", got)
			}
		})
	}
}

func TestNativeMarkedTextWatchStopsOnPreferenceOrToolChange(t *testing.T) {
	s, _, _, _ := newSessionHostTest(t)
	s.tools = builtInVoiceTools()
	s.currentVoiceTool = "voice-doubao"
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.VoicePresentation = voicePresentationDotBar
	s.preferencesState.value.ShowLiveText = true
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	watches := make([]capturedMarkedTextWatch, 0, 1)
	s.voiceOverlay.watchMarked = func(ctx context.Context, onDraft func(string), onStatus func(textoutput.MarkedTextWatchStatus)) {
		watches = append(watches, capturedMarkedTextWatch{ctx: ctx, draft: onDraft, status: onStatus})
	}
	s.applyVoicePresentationSelection()
	beginHostVoice(t, s)
	token := s.coordinator.core.Snapshot().Session.Token
	s.liveAudio.toolID = s.currentVoiceTool
	s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
	s.voiceOverlayFrameAt(time.Now())
	if len(watches) != 1 {
		t.Fatalf("watch count before changes = %d, want 1", len(watches))
	}

	s.currentVoiceTool = appleSpeechToolID
	s.voiceOverlayFrameAt(time.Now())
	select {
	case <-watches[0].ctx.Done():
	default:
		t.Fatal("tool change retained the old provider watcher")
	}
	if got := s.voiceOverlay.interim.Snapshot(token); got != (voiceInterimDraft{}) {
		t.Fatalf("tool change retained prior marked text: %+v", got)
	}
	watches[0].draft("stale after tool change")
	if got := s.voiceOverlay.interim.Snapshot(token); got != (voiceInterimDraft{}) {
		t.Fatalf("stale callback after tool change was accepted: %+v", got)
	}

	s.currentVoiceTool = "voice-doubao"
	s.voiceOverlayFrameAt(time.Now())
	if len(watches) != 2 {
		t.Fatalf("watch count after returning to Doubao = %d, want 2", len(watches))
	}
	testutil.NoError(t, s.applyLiveTextPreference(false))
	select {
	case <-watches[1].ctx.Done():
	default:
		t.Fatal("turning off dot captions retained the native watcher")
	}
	watches[1].draft("stale after preference off")
	if got := s.voiceOverlay.interim.Snapshot(token); got != (voiceInterimDraft{}) {
		t.Fatalf("preference-off callback republished text: %+v", got)
	}
}

func TestVoiceOverlayRetainsDraftThroughDrainingAndPresentsSameTokenFinal(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.tools, s.currentVoiceTool = builtInVoiceTools(), appleSpeechToolID
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.VoicePresentation = voicePresentationDotBar
	s.preferencesState.value.ShowLiveText = true
	s.applyVoicePresentationSelection()
	view := testDotView(t)
	caption := &fakeVoiceCaption{}
	view.caption = caption
	s.voiceOverlay.view = view

	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	token := s.coordinator.core.Snapshot().Session.Token
	view.visible, view.token = true, token
	if frame := s.voiceOverlayFrameAt(time.Now()); !frame.Visible || frame.Token != token {
		t.Fatalf("active overlay frame = %+v", frame)
	}
	if !s.voiceOverlay.interim.Publish(token, "同一句草稿", "") {
		t.Fatal("active session rejected its interim")
	}
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.InterimStable != "同一句草稿" || frame.InterimClear {
		t.Fatalf("capture frame lost interim: %+v", frame)
	}
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	drain := s.voiceOverlayFrameAt(time.Now())
	if drain.Phase != bridge.PhaseDraining || drain.InterimStable != "同一句草稿" || drain.InterimClear {
		t.Fatalf("draining frame did not retain the released sentence: %+v", drain)
	}

	s.presentDictationFinal(token, "权威最终文本")
	if view.captionDraft.Stable != "权威最终文本" || view.captionFinalToken != token {
		t.Fatalf("same-token final was not presented: draft=%+v owner=%+v", view.captionDraft, view.captionFinalToken)
	}
	wrong := voiceInterimTestToken(t, 2)
	s.presentDictationFinal(wrong, "过期结果")
	if view.captionDraft.Stable != "权威最终文本" || len(caption.updates) == 0 || caption.updates[len(caption.updates)-1].stable != "权威最终文本" {
		t.Fatal("an unrelated token replaced the displayed final")
	}
	s.voiceOverlay.view = nil // The test helper owns the model's cleanup.
}

func TestDisablingCaptionsStopsOnlyCaptionOwnedHistoryObservation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		textRetention bool
		relay         bool
		wantStopped   bool
	}{
		{name: "caption-only", wantStopped: true},
		{name: "retained-text", textRetention: true},
		{name: "relay-delivery", relay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, _ := newSessionHostTest(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			press := &historyPress{text: tc.textRetention, observed: ctx, cancel: cancel}
			if tc.relay {
				press.relay = &readyDictationRelay{}
			}
			s.historyObserved = press
			s.preferencesState.value = defaultHostPreferences()
			s.configureVoiceInterim()
			stopped := ctx.Err() != nil
			if stopped != tc.wantStopped || (tc.wantStopped && s.historyObserved != nil) || (!tc.wantStopped && s.historyObserved != press) {
				t.Fatalf("caption setting changed observer incorrectly: stopped=%t owner=%p", stopped, s.historyObserved)
			}
		})
	}
}

func TestVoiceOverlayRenderErrorHidesWithoutEndingCapture(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	v := &fakeVoiceOverlay{updateErr: errors.New("native update rejected")}
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) { return v, nil }
	press := beginHostVoice(t, s)
	s.syncVoiceOverlay()
	if v.hides != 1 || v.closes != 1 || s.voiceOverlay.view != nil {
		t.Fatal("failed renderer remained visible or owned")
	}
	if !s.coordinator.core.Snapshot().HasSession || s.report.AudioError != "" {
		t.Fatal("render failure cancelled real capture")
	}
	runHostTask(t, tasks)
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
}

func TestVoiceOverlayRejectsKeysAndMissingAudioOwner(t *testing.T) {
	s := &shell{coordinator: newDeviceCoordinator()}
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	device, _ := bridge.NewDevice("ordinary", 1)
	s.coordinator.sink = &routedEffectsKeySink{}
	for _, event := range []bridge.Event{bridge.DeviceConnected(device), bridge.ScopeAvailable(true), bridge.Configure(bridge.NewAudioBinding())} {
		testutil.NoError(t, s.coordinator.step(event))
	}
	press, _ := bridge.NewPressToken(device, "up", 1)
	testutil.NoError(t, s.coordinator.step(bridge.OrdinaryBegan(press, "Space")))
	if len(s.coordinator.core.Snapshot().HeldKeys) == 0 {
		t.Fatal("test did not create ordinary output")
	}
	if s.voiceOverlayFrameAt(time.Now()).Visible {
		t.Fatal("ordinary output pretended to be voice capture")
	}
	testutil.NoError(t, s.coordinator.step(bridge.OrdinaryEnded(press)))
}

func TestVoiceOverlayProjectsCaptureOwnershipWithoutGuessingThinking(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.applyVoicePresentationSelection()
	check := func(visible, recording, owned bool) {
		t.Helper()
		f := s.voiceOverlayFrameAt(time.Now())
		want := siriglass.InputState{IsRecording: recording, HasVoiceInputOwnership: owned}
		if f.Visible != visible || f.Input != want {
			t.Fatalf("frame = %+v, want visible=%v input=%+v", f, visible, want)
		}
	}
	check(false, false, false)
	press := beginHostVoice(t, s)
	check(true, false, true)
	runHostTask(t, tasks)
	check(true, true, true)
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	// Draining closes capture; it does not establish target thinking.
	check(true, false, true)
	runHostTask(t, tasks)
	check(false, false, false)
}

func TestDotViewFinishesOnlyTheSessionThatReported(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	token := s.coordinator.core.Snapshot().Session.Token
	now := time.Now()
	drain := voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseDraining}
	view := testDotView(t)
	view.project(drain, now, true)
	view.advance(now, drain, true)
	view.finish(bridge.SessionToken{}, true, now)
	if view.ended {
		t.Fatal("an unrelated completion reached the displayed session")
	}
	view.finish(token, false, now)
	view.step(now.Add(voiceDotPeriod), true)
	if view.model.Snapshot().Pose.Done != 1 {
		t.Fatal("confirmed delivery did not render completion on the next step")
	}
	// An error before the first paint must survive the deferred motion setup.
	view = testDotView(t)
	view.selectToken(token, now)
	view.finish(token, true, now)
	view.advance(now.Add(50*time.Millisecond), voiceOverlayFrame{}, true)
	if view.model.Snapshot().Pose.Fail <= 0 {
		t.Fatal("failure before first paint was lost")
	}
	view = testDotView(t)
	view.project(drain, now.Add(time.Second), true)
	view.advance(now.Add(time.Second), drain, true)
	view.retire(now.Add(time.Second))
	for tick := 0; tick < 120; tick++ {
		if !view.step(now.Add(time.Second+time.Duration(tick)*voiceDotPeriod), true) {
			if view.model.Snapshot().Pose.Done != 0 || view.model.Snapshot().Pose.Fail > 0 {
				t.Fatal("an ordinary drain reported a transcription result")
			}
			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			runHostTask(t, tasks)
			return
		}
	}
	t.Fatal("closing the session never stopped requesting frames")
}

func TestReleasedIMERelaySettlesWithoutPresentingFinalAfterCoreDrain(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.VoicePresentation = voicePresentationDotBar
	s.preferencesState.value.ShowLiveText = true
	s.applyVoicePresentationSelection()
	view := testDotView(t)
	view.caption = &fakeVoiceCaption{}
	s.voiceOverlay.view = view
	defer func() { s.voiceOverlay.view = nil }()

	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	token := s.coordinator.core.Snapshot().Session.Token
	view.visible, view.token = true, token
	s.currentVoiceTool, s.liveAudio.toolID = "voice-wetype", "voice-wetype"
	s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	p := &historyPress{token: token, toolID: s.currentVoiceTool}
	p.released.Store(true)
	p.awaitingCommit.Store(true)
	editor := &readyDictationRelay{native: "已核实的输入法提交"}
	p.relay = editor
	s.relayPress, s.desktopPress = p, p
	view.retire(time.Now())
	testutil.NoError(t, s.coordinator.step(bridge.SourceDrained(token)))
	if s.coordinator.core.Snapshot().HasSession {
		t.Fatal("Core retained an audio session while awaiting an IME receipt")
	}
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.Visible || !p.awaitingCommit.Load() {
		t.Fatalf("released relay frame = %+v", frame)
	}
	if outcome := s.completeAudioRelay(p, dictationFinal{}, true, false); outcome != relayDelivered ||
		editor.calls != 1 || s.relayPress != nil || p.awaitingCommit.Load() {
		t.Fatalf("relay did not settle exactly once: %v, calls=%d, pending=%t", outcome, editor.calls, p.awaitingCommit.Load())
	}
	if view.captionFinalToken != (bridge.SessionToken{}) || view.captionDraft != (voiceInterimDraft{}) || view.finishedSuccessfully {
		t.Fatalf("relay rewrote the retired HUD: caption=%+v, finished=%t", view.captionDraft, view.finishedSuccessfully)
	}
}

func TestVoiceOverlayDoesNotKeepDotAliveForExternalRelay(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.VoicePresentation = voicePresentationDotBar
	s.applyVoicePresentationSelection()
	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	core := s.coordinator.core
	token := core.Snapshot().Session.Token
	tool := &voiceTool{id: "voice-doubao", liveText: voiceToolLiveTextMarkedRange}
	s.tools = []*voiceTool{tool}
	s.currentVoiceTool, s.liveAudio.toolID = tool.id, tool.id
	s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
	relay := &historyPress{token: token, toolID: tool.id}
	s.relayPress = relay
	relay.awaitingCommit.Store(true)
	if _, err := core.Step(bridge.VoiceEnded(press)); err != nil {
		t.Fatal(err)
	}
	if frame := s.voiceOverlayFrameAt(time.Now()); !frame.Visible || !frame.DismissDot || !frame.InterimClear {
		t.Fatalf("release did not retire local presentation while Core drains: %+v", frame)
	}
	if _, err := core.Step(bridge.SourceDrained(token)); err != nil {
		t.Fatal(err)
	}
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.Visible || !relay.awaitingCommit.Load() {
		t.Fatalf("settling external editor still holds HUD: %+v", frame)
	}
}

func TestDoubaoRelayKeepsCaptionClearAfterRelease(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		s, tasks, _, _ := newSessionHostTest(t)
		s.preferencesState.value = defaultHostPreferences()
		s.preferencesState.value.VoicePresentation = voicePresentationDotBar
		s.preferencesState.value.ShowLiveText = true
		s.applyVoicePresentationSelection()
		view := testDotView(t)
		view.caption = &fakeVoiceCaption{}
		s.voiceOverlay.view = view

		press := beginHostVoice(t, s)
		runHostTask(t, tasks)
		token := s.coordinator.core.Snapshot().Session.Token
		view.visible, view.token = true, token
		s.currentVoiceTool, s.liveAudio.toolID = "voice-doubao", "voice-doubao"
		s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
		testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
		p := &historyPress{token: token, toolID: s.currentVoiceTool}
		p.released.Store(true)
		p.awaitingCommit.Store(true)
		p.relay = &readyDictationRelay{target: delivered}
		s.relayPress, s.desktopPress = p, p
		s.completeAudioRelay(p, dictationFinal{text: "本轮最终文字"}, true, true)
		s.voiceOverlay.view = nil
		if view.captionFinalToken == token || view.captionDraft != (voiceInterimDraft{}) {
			t.Fatalf("release allowed late caption, delivered=%t draft=%+v", delivered, view.captionDraft)
		}
		if !delivered && s.uninsertedDictation != "本轮最终文字" {
			t.Fatal("uninserted text no longer available to copy")
		}
	}
}

func TestVoiceOverlayNoCaptionsForOfflineOrDisabledTool(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		enabled  bool
	}{
		{"offline", localASRToolID, true},
		{"offline disabled", localASRToolID, false},
		{"cloud without streaming", openAISpeechToolID, true},
		{"streaming disabled", appleSpeechToolID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, tasks, _, _ := newSessionHostTest(t)
			s.tools, s.currentVoiceTool = builtInVoiceTools(), tc.id
			p := defaultHostPreferences()
			p.VoicePresentation, p.DirectVoicePresentation = voicePresentationFollowTool, voicePresentationDotBar
			p.ShowLiveText, p.DotAtBottom = tc.enabled, true
			p.DotRecordingWidth, p.DotProcessingWidth, p.DotHeight = 129, 87, 30
			s.preferencesState.value = p
			s.applyVoicePresentationSelection()
			press := beginHostVoice(t, s)
			runHostTask(t, tasks)
			token := s.coordinator.core.Snapshot().Session.Token
			view := &voiceDotView{visible: true, token: token, newCaption: func() (voiceCaptionView, error) {
				t.Error("opened a caption panel")
				return &fakeVoiceCaption{}, nil
			}}
			s.voiceOverlay.view = view
			defer func() { s.voiceOverlay.view = nil }()
			check := func(phase bridge.Phase) {
				t.Helper()
				frame := s.voiceOverlayFrameAt(time.Now())
				if !frame.Visible || frame.Phase != phase || frame.DismissDot || !frame.DotAtBottom ||
					frame.DotRecordingWidth != 129 || frame.DotProcessingWidth != 87 || frame.DotHeight != 30 {
					t.Fatalf("unexpected dot frame: %+v", frame)
				}
				if frame.ShowLiveText || s.voiceOverlay.interim.PartialsEnabled() {
					t.Errorf("captions enabled in %v", phase)
				}
				view.syncCaption(frame, time.Now())
			}
			check(bridge.PhaseCapturing)
			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			s.presentDictationFinal(token, "整句定稿")
			check(bridge.PhaseDraining)
			if view.captionFinalToken == token || s.voiceOverlay.captionDraft != (voiceInterimDraft{}) || s.preferencesState.value.ShowLiveText != tc.enabled {
				t.Fatal("final acquired a caption or changed the saved preference")
			}
		})
	}
}

func TestLiveTextFollowsCloudProviderWithinOneTool(t *testing.T) {
	s, _, _, _ := newSessionHostTest(t)
	s.tools, s.currentVoiceTool = builtInVoiceTools(), openAISpeechToolID
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.ShowLiveText = true
	tool := s.selectedVoiceTool()
	for _, provider := range []speechProvider{seedProvider, openAIProvider, seedProvider} {
		tool.setCloudSpeechProvider(provider)
		s.syncVoiceOverlay()
		if s.voiceOverlay.interim.PartialsEnabled() != (provider == seedProvider) || !s.preferencesState.value.ShowLiveText {
			t.Fatalf("provider %q did not restore the correct caption subscription", provider.key)
		}
	}
}

func TestModelDependentFinalRequiresLivePreview(t *testing.T) {
	for _, preview := range []string{"none", "cached", "shown"} {
		s, tasks, _, _ := newSessionHostTest(t)
		tool := &voiceTool{id: "conditional", liveText: voiceToolLiveTextNeedsModel, directText: true}
		s.tools, s.currentVoiceTool = []*voiceTool{tool}, tool.id
		s.preferencesState.value = defaultHostPreferences()
		s.preferencesState.value.ShowLiveText = true
		s.applyVoicePresentationSelection()
		press := beginHostVoice(t, s)
		runHostTask(t, tasks)
		token := s.voiceOverlayFrameAt(time.Now()).Token
		view := &voiceDotView{visible: true, token: token, caption: &fakeVoiceCaption{}}
		s.voiceOverlay.view = view
		if preview != "none" {
			s.voiceOverlay.interim.Publish(token, "", "草稿")
			f := s.voiceOverlayFrameAt(time.Now())
			if preview == "shown" {
				view.syncCaption(f, time.Now())
			}
		}
		testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
		drain := s.voiceOverlayFrameAt(time.Now())
		if !drain.Input.HasVoiceInputOwnership || preview != "shown" && (!drain.InterimClear || drain.InterimTentative != "") {
			t.Fatalf("drain preview %s lost ownership or opened caption", preview)
		}
		s.presentDictationFinal(token, "定稿")
		s.voiceOverlay.view = nil
		if (view.captionFinalToken == token) != (preview == "shown") {
			t.Fatalf("preview=%v: unexpected final caption owner %v", preview, view.captionFinalToken)
		}
	}
}

func TestLiveTextProviderFrozenAtPress(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		s, tasks, _, _ := newSessionHostTest(t)
		s.tools, s.currentVoiceTool = builtInVoiceTools(), openAISpeechToolID
		s.preferencesState.value = defaultHostPreferences()
		s.preferencesState.value.ShowLiveText = true
		tool := s.selectedVoiceTool()
		if streaming {
			tool.setCloudSpeechProvider(seedProvider)
		}
		s.applyVoicePresentationSelection()
		beginHostVoice(t, s)
		runHostTask(t, tasks)
		if streaming {
			tool.setCloudSpeechProvider(openAIProvider)
		} else {
			tool.setCloudSpeechProvider(seedProvider)
		}
		s.syncVoiceOverlay()
		if s.voiceOverlayFrameAt(time.Now()).ShowLiveText != streaming || s.voiceOverlay.interim.PartialsEnabled() != streaming {
			t.Fatalf("provider switch changed active token streaming=%v", streaming)
		}
		s.preferencesState.value.ShowLiveText = false
		s.syncVoiceOverlay()
		if s.voiceOverlayFrameAt(time.Now()).ShowLiveText || s.voiceOverlay.interim.PartialsEnabled() {
			t.Fatal("ignored live preference")
		}
	}
}
