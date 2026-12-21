// [INPUT] Synthetic press identities and observation outcomes.
// [OUTPUT] Per-press trace and cleanup assertions.
// [POS] Host prompt tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
)

func TestVoicePromptTraceRecordsDisabledSettingForEachKey(t *testing.T) {
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{})}
	s, _, _, _ := newSessionHostTest(t)
	setupVoicePromptSessionTarget(t, s, voicePresentationDotBar, suppressor)
	s.selectedVoiceTool().voicePromptOnPrepare = true
	tracePath := filepath.Join(t.TempDir(), "prompt.log")
	s.voiceOverlay.voicePrompt.resolveTracePath = func() string { return tracePath }
	s.preferencesState.value.OnlyShowMiMacVoicePrompt = false
	s.prepareVoicePromptPresentation()

	token := voicePromptTestToken(t, "disabled-trace", 1)
	s.startVoicePromptAfterShortcut(token)
	contents, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatalf("read prompt trace: %v", err)
	}
	if !strings.Contains(string(contents), "prompt_hide_enabled=false") ||
		!strings.Contains(string(contents), "prompt_skip_reason=disabled") {
		t.Fatalf("disabled prompt trace lacks fixed setting fields: %q", contents)
	}
	if strings.Contains(string(contents), "window_title") || strings.Contains(string(contents), "transcript") || strings.Contains(string(contents), "audio=") {
		t.Fatalf("prompt trace contains a forbidden payload field: %q", contents)
	}
}

type voicePromptTestRoute struct {
	bundleID, executable string
	pid                  int32
}

func (r *voicePromptTestRoute) Start() error             { return nil }
func (r *voicePromptTestRoute) Ready() bool              { return true }
func (r *voicePromptTestRoute) Error() error             { return nil }
func (r *voicePromptTestRoute) Changes() <-chan struct{} { return nil }
func (r *voicePromptTestRoute) Prepare(context.Context, bridge.SessionToken) (audiosession.Resources, error) {
	return audiosession.Resources{}, nil
}
func (r *voicePromptTestRoute) Close(context.Context) error { return nil }
func (r *voicePromptTestRoute) voicePromptTarget() (string, int32, string, bool) {
	return r.bundleID, r.pid, r.executable, r.pid > 0
}

type voicePromptTestLease struct {
	dismissStarted chan struct{}
	restoreStarted chan struct{}
	allowDismiss   chan struct{}
	restoreGate    <-chan struct{}
	restored       chan struct{}
	dismissCalls   atomic.Int32
	restoreCalls   atomic.Int32
	dismissOnce    sync.Once
	restoreOnce    sync.Once
	restoredOnce   sync.Once
}

func newVoicePromptTestLease() *voicePromptTestLease {
	return &voicePromptTestLease{
		dismissStarted: make(chan struct{}),
		restoreStarted: make(chan struct{}),
		allowDismiss:   make(chan struct{}),
		restored:       make(chan struct{}),
	}
}

func (l *voicePromptTestLease) RestoreAfterDismissal(ctx context.Context) error {
	l.dismissCalls.Add(1)
	l.dismissOnce.Do(func() { close(l.dismissStarted) })
	select {
	case <-ctx.Done():
		return l.Restore(context.Background())
	case <-l.allowDismiss:
		l.restoredOnce.Do(func() { close(l.restored) })
		return nil
	}
}

func (l *voicePromptTestLease) Restore(context.Context) error {
	l.restoreCalls.Add(1)
	l.restoreOnce.Do(func() { close(l.restoreStarted) })
	if l.restoreGate != nil {
		<-l.restoreGate
	}
	l.restoredOnce.Do(func() { close(l.restored) })
	return nil
}

type voicePromptMaintainingTestLease struct {
	*voicePromptTestLease
	maintainStarted chan struct{}
	maintainCalls   atomic.Int32
}

func (l *voicePromptMaintainingTestLease) Maintain(ctx context.Context, sessionEnd <-chan struct{}) error {
	l.maintainCalls.Add(1)
	close(l.maintainStarted)
	select {
	case <-ctx.Done():
		return l.Restore(context.Background())
	case <-sessionEnd:
		return l.RestoreAfterDismissal(ctx)
	}
}

type voicePromptTestSuppressor struct {
	called       chan struct{}
	lease        voicePromptLease
	blockFor     time.Duration
	prepareErr   error
	calls        atomic.Int32
	prepareCalls atomic.Int32
	closeCalls   atomic.Int32
}

func (s *voicePromptTestSuppressor) PrepareObservation() error {
	s.prepareCalls.Add(1)
	return s.prepareErr
}

func (s *voicePromptTestSuppressor) CloseObservation() {
	s.closeCalls.Add(1)
}

func (s *voicePromptTestSuppressor) Suppress(ctx context.Context) (voicePromptLease, string, error) {
	s.calls.Add(1)
	select {
	case <-ctx.Done():
		return nil, "cancelled", ctx.Err()
	default:
	}
	close(s.called)
	if s.blockFor > 0 {
		timer := time.NewTimer(s.blockFor)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, "cancelled", ctx.Err()
		case <-timer.C:
			return nil, "unchanged", nil
		}
	}
	return s.lease, "suppressed", nil
}

func TestEarlyVoicePromptDiscoveryEndsWithItsOwnSession(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor {
		return suppressRecordingWindow(func(ctx context.Context) (voicePromptLease, string, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil, "unchanged", nil
		})
	})
	token := voicePromptTestToken(t, "early-prompt", 1)
	preparing := voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhasePreparing}
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(preparing)
	if len(s.voiceOverlay.voicePrompt.jobs) != 0 {
		t.Fatal("ordinary adapter started discovery while preparing")
	}
	s.selectedVoiceTool().voicePromptOnPrepare = true
	opens := 0
	view := &fakeVoiceOverlay{}
	s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
		opens++
		return view, nil
	}
	s.prepareVoicePromptPresentation()
	if opens != 1 || len(view.frames) != 0 || len(s.voiceOverlay.voicePrompt.jobs) != 0 {
		t.Fatal("pre-key handoff must prepare one hidden view without suppressing or showing anything")
	}
	s.syncVoicePromptPresentation(preparing)
	waitForVoicePromptSignal(t, started)
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseDraining})
	waitForVoicePromptSignal(t, stopped)
	s.finishVoicePromptPresentation(token)
	s.waitVoicePromptPresentationRestore()
}

func TestVoicePromptDiscoveryStartsFromShortcutBeforeLocalUpdateOrPrepared(t *testing.T) {
	s, tasks, _, _ := newSessionHostTest(t)
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{})}
	setupVoicePromptSessionTarget(t, s, voicePresentationDotBar, suppressor)
	s.selectedVoiceTool().voicePromptOnPrepare = true
	s.voiceOverlay.view = &fakeVoiceOverlay{}
	press := beginHostVoice(t, s)
	token := s.coordinator.core.Snapshot().Session.Token
	waitForVoicePromptSignal(t, suppressor.called)
	if s.coordinator.core.Snapshot().Session.Phase != bridge.PhasePreparing ||
		s.voiceOverlay.voicePrompt.jobs[token] == nil || len(s.voiceOverlay.view.(*fakeVoiceOverlay).frames) != 0 {
		t.Fatal("discovery must own the posted shortcut's token before local update or prepared")
	}
	runHostTask(t, tasks)
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	runHostTask(t, tasks)
	if suppressor.calls.Load() != 1 {
		t.Fatal("audio completion started a duplicate suppressor")
	}
}

func TestVoicePromptResolvesDiagnosticPathBeforeShortcut(t *testing.T) {
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{})}
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
	s.selectedVoiceTool().voicePromptOnPrepare = true
	s.voiceOverlay.view = &fakeVoiceOverlay{}
	pathLookups := 0
	s.voiceOverlay.voicePrompt.resolveTracePath = func() string {
		pathLookups++
		return ""
	}
	s.prepareVoicePromptPresentation()
	if pathLookups != 1 {
		t.Fatalf("pre-key trace path lookups = %d, want 1", pathLookups)
	}
	token := voicePromptTestToken(t, "trace-path", 1)
	s.startVoicePromptAfterShortcut(token)
	waitForVoicePromptSignal(t, suppressor.called)
	if pathLookups != 1 {
		t.Fatal("window discovery depended on a second trace path lookup after key submission")
	}
	s.finishVoicePromptPresentation(token)
	s.waitVoicePromptPresentationRestore()
}

func TestVoicePromptObservationIsPreparedBeforeSuppressionWorker(t *testing.T) {
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{})}
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
	token := voicePromptTestToken(t, "pre-key-observation", 1)

	s.prepareVoicePromptPresentation()
	if suppressor.prepareCalls.Load() != 1 || suppressor.calls.Load() != 0 {
		t.Fatalf("pre-key state = prepared %d, suppress %d; want 1/0", suppressor.prepareCalls.Load(), suppressor.calls.Load())
	}
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseCapturing})
	waitForVoicePromptSignal(t, suppressor.called)
	if suppressor.prepareCalls.Load() != 1 || suppressor.calls.Load() != 1 {
		t.Fatalf("worker state = prepared %d, suppress %d; want 1/1", suppressor.prepareCalls.Load(), suppressor.calls.Load())
	}
	s.stopVoicePromptPresentation()
	s.waitVoicePromptPresentationRestore()
}

func TestVoicePromptPrepareFailureDoesNotStartSuppression(t *testing.T) {
	prepareErr := errors.New("observer registration failed")
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), prepareErr: prepareErr}
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
	token := voicePromptTestToken(t, "observer-failure", 1)

	s.prepareVoicePromptPresentation()
	if s.voiceOverlay.voicePrompt.baseline != nil || suppressor.prepareCalls.Load() != 1 || suppressor.closeCalls.Load() != 1 {
		t.Fatalf("failed preparation state = baseline %v, prepare %d, close %d", s.voiceOverlay.voicePrompt.baseline != nil, suppressor.prepareCalls.Load(), suppressor.closeCalls.Load())
	}
	if s.voiceOverlay.voicePrompt.preparationFailure != "prompt_observer_unavailable" {
		t.Fatal("missing reason for a press with no observer")
	}
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseCapturing})
	if s.voiceOverlay.voicePrompt.preparationFailure != "" {
		t.Fatal("preparation failure survived its own session")
	}
	if suppressor.calls.Load() != 0 || len(s.voiceOverlay.voicePrompt.jobs) != 0 {
		t.Fatalf("suppression started after failed preparation: calls=%d jobs=%d", suppressor.calls.Load(), len(s.voiceOverlay.voicePrompt.jobs))
	}
}

func TestVoicePromptPendingObservationClosesOnShortPressOrCancellation(t *testing.T) {
	tests := []struct {
		name  string
		close func(*shell)
	}{
		{name: "short press", close: func(s *shell) { s.syncVoicePromptPresentation(voiceOverlayFrame{}) }},
		{name: "cancel before session", close: func(s *shell) { s.stopVoicePromptPresentation() }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			suppressor := &voicePromptTestSuppressor{called: make(chan struct{})}
			s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
			s.prepareVoicePromptPresentation()
			if s.voiceOverlay.voicePrompt.baseline == nil || suppressor.prepareCalls.Load() != 1 {
				t.Fatal("pre-key observation was not retained for the next session update")
			}

			test.close(s)
			if s.voiceOverlay.voicePrompt.baseline != nil || suppressor.closeCalls.Load() != 1 || suppressor.calls.Load() != 0 {
				t.Fatalf("pending observation after %s: baseline=%v close=%d suppress=%d", test.name, s.voiceOverlay.voicePrompt.baseline != nil, suppressor.closeCalls.Load(), suppressor.calls.Load())
			}
		})
	}
}

func TestVoicePromptPendingObservationExpiresWithoutSuccessorSession(t *testing.T) {
	closed := make(chan struct{})
	var closeOnce sync.Once
	var closeCalls, suppressCalls atomic.Int32
	suppressor := newPreparedVoicePromptSuppressor(
		func(context.Context) (voicePromptLease, string, error) {
			suppressCalls.Add(1)
			return nil, "suppressed", nil
		},
		func() error { return nil },
		func() {
			closeCalls.Add(1)
			closeOnce.Do(func() { close(closed) })
		},
	).(*preparedVoicePromptSuppressor)
	suppressor.pendingLimit = 15 * time.Millisecond
	testutil.NoError(t, suppressor.PrepareObservation())
	waitForVoicePromptSignal(t, closed)
	lease, outcome, err := suppressor.Suppress(context.Background())
	if lease != nil || outcome != "unavailable" || !errors.Is(err, errVoicePromptObservationUnavailable) {
		t.Fatalf("expired Suppress() = (lease %v, outcome %q, err %v)", lease != nil, outcome, err)
	}
	if closeCalls.Load() != 1 || suppressCalls.Load() != 0 {
		t.Fatalf("expired observer state = close %d suppress %d, want 1/0", closeCalls.Load(), suppressCalls.Load())
	}
}

func TestVoicePromptPresentationKeepsNaturalRestoresSeparateAcrossQuickSessions(t *testing.T) {
	firstLease, secondLease := newVoicePromptTestLease(), newVoicePromptTestLease()
	first := &voicePromptTestSuppressor{called: make(chan struct{}), lease: firstLease}
	second := &voicePromptTestSuppressor{called: make(chan struct{}), lease: secondLease}
	var factoryCalls atomic.Int32
	s := newVoicePromptTestShell(t, func(pid int32, executable string) voicePromptSuppressor {
		if pid != 42 || executable != filepath.Join("/Applications/DoubaoIme.app", "Contents", "MacOS", "DoubaoIme") {
			t.Errorf("captured prompt target = %d %q", pid, executable)
		}
		switch factoryCalls.Add(1) {
		case 1:
			return first
		case 2:
			return second
		default:
			t.Error("suppression factory called more than once per session")
			return nil
		}
	})

	token1 := voicePromptTestToken(t, "test-source-a", 1)
	token2 := voicePromptTestToken(t, "test-source-b", 1)
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token1, Phase: bridge.PhaseCapturing})
	waitForVoicePromptSignal(t, first.called)
	s.finishVoicePromptPresentation(token1)
	waitForVoicePromptSignal(t, firstLease.dismissStarted)

	// The old bar is still naturally fading. A new press gets an independent
	// pre-key baseline, and neither its arrival nor its lease restores window 1.
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token2, Phase: bridge.PhaseCapturing})
	waitForVoicePromptSignal(t, second.called)
	if firstLease.restoreCalls.Load() != 0 {
		t.Fatal("new session immediately restored the still-visible previous window")
	}

	s.finishVoicePromptPresentation(token2)
	waitForVoicePromptSignal(t, secondLease.dismissStarted)
	close(firstLease.allowDismiss)
	close(secondLease.allowDismiss)
	s.waitVoicePromptPresentationRestore()
	if firstLease.dismissCalls.Load() != 1 || secondLease.dismissCalls.Load() != 1 ||
		firstLease.restoreCalls.Load() != 0 || secondLease.restoreCalls.Load() != 0 {
		t.Fatalf("natural session cleanup used the wrong path: first=%d/%d second=%d/%d",
			firstLease.dismissCalls.Load(), firstLease.restoreCalls.Load(),
			secondLease.dismissCalls.Load(), secondLease.restoreCalls.Load())
	}
}

func TestVoicePromptPresentationExplicitCloseWaitsForImmediateRestore(t *testing.T) {
	lease := newVoicePromptTestLease()
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), lease: lease}
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
	token := voicePromptTestToken(t, "test-source", 1)
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseCapturing})
	waitForVoicePromptSignal(t, suppressor.called)
	s.closeVoiceOverlay()
	waitForVoicePromptSignal(t, lease.restored)
	if lease.restoreCalls.Load() != 1 || lease.dismissCalls.Load() != 0 {
		t.Fatalf("explicit close did not perform one immediate restore: immediate=%d dismissal=%d", lease.restoreCalls.Load(), lease.dismissCalls.Load())
	}
}

func TestVoicePromptSessionWorkerMaintainsAdapterLeaseUntilSessionEnd(t *testing.T) {
	base := newVoicePromptTestLease()
	lease := &voicePromptMaintainingTestLease{
		voicePromptTestLease: base,
		maintainStarted:      make(chan struct{}),
	}
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), lease: lease}
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
	token := voicePromptTestToken(t, "test-source-maintained", 1)
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseCapturing})
	waitForVoicePromptSignal(t, suppressor.called)
	waitForVoicePromptSignal(t, lease.maintainStarted)
	if lease.dismissCalls.Load() != 0 || lease.restoreCalls.Load() != 0 {
		t.Fatal("maintainer lease was cleaned before the session ended")
	}
	s.finishVoicePromptPresentation(token)
	waitForVoicePromptSignal(t, lease.dismissStarted)
	close(lease.allowDismiss)
	s.waitVoicePromptPresentationRestore()
	if lease.maintainCalls.Load() != 1 || lease.dismissCalls.Load() != 1 || lease.restoreCalls.Load() != 0 {
		t.Fatalf("maintained cleanup = maintain %d, normal end %d, immediate restore %d; want 1/1/0",
			lease.maintainCalls.Load(), lease.dismissCalls.Load(), lease.restoreCalls.Load())
	}
}

func TestVoicePromptWithExclusiveSettingOffDoesNotTouchThirdPartyWindows(t *testing.T) {
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor {
		t.Fatal("exclusive setting was off but the adapter captured its windows")
		return nil
	})
	s.preferencesState.value.OnlyShowMiMacVoicePrompt = false
	token := voicePromptTestToken(t, "test-source", 1)
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseCapturing})
	if s.voiceOverlay.voicePrompt.baseline != nil || len(s.voiceOverlay.voicePrompt.jobs) != 0 {
		t.Fatal("exclusive setting was off but window lease work was created")
	}
}

func TestVoicePromptSettingOffCancelsWithoutBlockingAndQuitJoinsRestore(t *testing.T) {
	lease := newVoicePromptTestLease()
	gate := make(chan struct{})
	lease.restoreGate = gate
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	suppressor := &voicePromptTestSuppressor{called: make(chan struct{}), lease: lease}
	s := newVoicePromptTestShell(t, func(int32, string) voicePromptSuppressor { return suppressor })
	token := voicePromptTestToken(t, "test-source", 1)
	s.prepareVoicePromptPresentation()
	s.syncVoicePromptPresentation(voiceOverlayFrame{Visible: true, Token: token, Phase: bridge.PhaseCapturing})
	waitForVoicePromptSignal(t, suppressor.called)

	testutil.NoError(t, s.applyOnlyShowMiMacVoicePrompt(false))
	waitForVoicePromptSignal(t, lease.restoreStarted)
	select {
	case <-s.voiceOverlay.voicePrompt.jobs[token].done:
		t.Fatal("setting-off callback waited through the external restore")
	default:
	}

	quitDone := make(chan struct{})
	go func() {
		s.closeVoiceOverlay()
		close(quitDone)
	}()
	select {
	case <-quitDone:
		t.Fatal("host close returned while the native lease was still restoring")
	default:
	}
	close(gate)
	waitForVoicePromptSignal(t, quitDone)
	waitForVoicePromptSignal(t, lease.restored)
}

func TestVoicePromptSuppressionIsRegisteredPerTool(t *testing.T) {
	tools := builtInVoiceTools()
	for _, tool := range tools {
		if tool.voicePromptSuppressor != nil {
			tool.active = true
		}
	}
	s := &shell{voiceToolsState: voiceToolsState{tools: tools}}
	if got := s.voicePromptToolNames(); got != "豆包输入法、微信输入法" {
		t.Fatalf("settings recorder support list = %q", got)
	}
	var doubaoTool, wetypeTool *voiceTool
	for _, tool := range tools {
		switch tool.id {
		case "voice-doubao":
			doubaoTool = tool
		case "voice-wetype":
			wetypeTool = tool
		}
	}
	if doubaoTool == nil || doubaoTool.voicePromptSuppressor == nil || doubaoTool.voicePromptBundleID != compatDoubaoBundleID || !doubaoTool.voicePromptOnPrepare {
		t.Fatal("Doubao must observe its own recorder when the local indicator appears")
	}
	if wetypeTool == nil || wetypeTool.audioRouteFactory == nil || !wetypeTool.releaseReady {
		t.Fatal("WeType dictation route must remain available")
	}
	if wetypeTool.voicePromptSuppressor == nil || wetypeTool.voicePromptBundleID != compatWeTypeBundleID || !wetypeTool.voicePromptOnPrepare {
		t.Fatal("WeType must observe its own recorder when the local indicator appears")
	}
}

func TestVoicePromptToolNamesExcludeDisabledTools(t *testing.T) {
	tools := builtInVoiceTools()
	for _, tool := range tools {
		tool.active = tool.id == "voice-doubao"
	}
	s := &shell{voiceToolsState: voiceToolsState{tools: tools}}
	if got := s.voicePromptToolNames(); got != "豆包输入法" {
		t.Fatalf("enabled recorder support list = %q, want only the active input method", got)
	}
}

func newVoicePromptTestShell(t *testing.T, factory func(int32, string) voicePromptSuppressor) *shell {
	t.Helper()
	tool := &voiceTool{
		id: "voice-doubao", voicePromptBundleID: "test.voice.inputmethod",
		voicePromptSuppressor: factory,
	}
	s := &shell{
		preferencesState: preferencesState{value: hostPreferences{
			Version: preferencesVersion, VoicePresentation: voicePresentationDotBar,
			OnlyShowMiMacVoicePrompt: true, Appearance: "system",
		}, path: filepath.Join(t.TempDir(), "preferences.json")},
		voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id},
		voiceOverlay:    voiceOverlayState{mode: voicePresentationDotBar},
		liveAudio:       liveAudioState{toolID: tool.id, appPath: "/Applications/DoubaoIme.app"},
	}
	runtime, err := pluginrt.New(s.voicePresentationManifest())
	testutil.NoError(t, err)
	s.plugins = runtime
	testutil.NoError(t, runtime.Enable(voicePresentationPlugin))
	connection := newLiveAudioConnection(func(context.Context) (liveAudioRoute, error) {
		return &voicePromptTestRoute{bundleID: tool.voicePromptBundleID, pid: 42, executable: "DoubaoIme"}, nil
	})
	select {
	case <-connection.Done():
	case <-time.After(time.Second):
		t.Fatal("test audio route did not publish its identity")
	}
	s.liveAudio.connection = connection
	t.Cleanup(func() {
		s.stopVoicePromptPresentation()
		s.waitVoicePromptPresentationRestore()
		_ = connection.Close(context.Background())
		if err := runtime.Close(); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	return s
}

func voicePromptTestToken(t *testing.T, deviceID string, generation uint64) bridge.SessionToken {
	t.Helper()
	device, err := bridge.NewDevice(deviceID, generation)
	testutil.NoError(t, err)
	core := bridge.NewUnconfiguredCore()
	for _, event := range []bridge.Event{
		bridge.DeviceConnected(device),
		bridge.Configure(bridge.NewAudioBinding()),
		bridge.RouteAvailable(true),
	} {
		if _, err := core.Step(event); err != nil {
			t.Fatal(err)
		}
	}
	press, err := bridge.NewPressToken(device, "voice", 1)
	testutil.NoError(t, err)
	effects, err := core.Step(bridge.VoiceBegan(press))
	testutil.NoError(t, err)
	for _, effect := range effects {
		if prepared, ok := effect.(bridge.PrepareSourceEffect); ok {
			return prepared.Token
		}
	}
	t.Fatalf("voice session produced no token: %#v", effects)
	return bridge.SessionToken{}
}

func waitForVoicePromptSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(time.Second):
		t.Fatal("voice prompt lifecycle did not reach the expected state")
	}
}

func TestVoicePromptTraceBindsSkipToOnePress(t *testing.T) {
	for _, reason := range []string{"not_ready", "retiring", "baseline_unavailable", "observer_unavailable"} {
		t.Run(reason, func(t *testing.T) {
			s, _, _, _ := newSessionHostTest(t)
			probe := &voicePromptTestSuppressor{called: make(chan struct{})}
			setupVoicePromptSessionTarget(t, s, voicePresentationDotBar, probe)
			trace := filepath.Join(t.TempDir(), "prompt.log")
			s.voiceOverlay.voicePrompt.resolveTracePath = func() string { return trace }
			connection := s.liveAudio.connection
			switch reason {
			case "not_ready":
				connection = nil
			case "retiring":
				s.liveAudio.retiring = true
			case "baseline_unavailable":
				s.selectedVoiceTool().voicePromptSuppressor = func(int32, string) voicePromptSuppressor { return nil }
			case "observer_unavailable":
				probe.prepareErr = errVoicePromptObservationUnavailable
			}
			s.prepareVoicePromptFor(connection, s.liveAudio.appPath)
			token := voicePromptTestToken(t, "prompt-skip", 7)
			s.startVoicePromptAfterShortcut(token)
			s.startVoicePromptAfterShortcut(token)
			data, err := os.ReadFile(trace)
			if err != nil || strings.Count(string(data), "event=prompt_skipped") != 1 ||
				!strings.Contains(string(data), "prompt_hide_enabled=true prompt_skip_reason="+reason+" prompt_candidate_count=0") ||
				probe.calls.Load() != 0 {
				t.Fatalf("skip receipt=%q err=%v suppressions=%d", data, err, probe.calls.Load())
			}
		})
	}
}
