package main

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
)

func TestSelectVoiceToolRetiresAppleSessionBeforeNewAudioRoute(t *testing.T) {
	s, mainTasks := liveHostFixture(t, nil)
	appleTool := s.tools[0]
	appleTool.id, appleTool.name, appleTool.kind = appleSpeechToolID, "Apple speech", voiceRecognition
	setVoiceToolHoldAction(t, &appleTool.snapshot, "Control+K")
	s.currentVoiceTool = appleSpeechToolID // Fixture setup; the switch below uses selectVoiceTool.

	newSnapshot := toolShortcutsTestSnapshot("Ctrl+L")
	newSnapshot.AppPath = "/Applications/TestDoubao.app"
	setVoiceToolHoldAction(t, &newSnapshot, "Control+L")
	newTool := &voiceTool{
		id: "voice-doubao", name: "Doubao", kind: voiceInputMethod,
		active: true, sequence: 9, snapshot: newSnapshot, audioRouteFactory: testAudioRouteFactory,
		requiredInputSource: func(actionID string) (string, bool) {
			if actionID == "dictationMode" {
				return testDoubaoSourceID, true
			}
			return "", false
		},
	}
	s.tools = append(s.tools, newTool)
	s.toolPreferencesPath = filepath.Join(t.TempDir(), "tools.json")
	s.toolPreferences = toolPreferences{
		Version: 1, Enabled: []string{appleSpeechToolID, newTool.id}, Current: appleSpeechToolID,
	}
	s.syncVoiceBinding()
	if err := s.coordinator.attachOutput(&toolShortcutsTestSink{}); err != nil {
		t.Fatal(err)
	}

	audioTasks := make(chan func(), 16)
	s.audioPost = func(fn func()) { audioTasks <- fn }
	generation := s.coordinator.core.Snapshot().Generation
	closeErr := errors.New("device close failed once")
	var oldCloseCalls atomic.Int32
	var failFirstClose atomic.Bool
	secondCloseEntered := make(chan struct{})
	releaseSecondClose := make(chan struct{})
	var releaseSecondOnce sync.Once
	releaseSecond := func() { releaseSecondOnce.Do(func() { close(releaseSecondClose) }) }
	t.Cleanup(releaseSecond)
	oldSource := newHostPCMSource()
	oldTarget := &transcriptTargetTestStub{}
	oldRecognizer := &appleRecognizerTestStub{
		hostPCMSink: newHostPCMSink(), text: "old session transcript",
	}
	oldRoute := newVoiceAudioSwitchAppleRoute(t, generation, oldSource, oldTarget, oldRecognizer, func() error {
		attempt := oldCloseCalls.Add(1)
		if attempt == 1 && failFirstClose.Load() {
			return closeErr
		}
		if attempt == 2 {
			close(secondCloseEntered)
			<-releaseSecondClose
		}
		return nil
	})

	newSource := newHostPCMSource()
	newSink := newHostPCMSink()
	newRoute := &voiceAudioSwitchPCMRoute{
		liveAudioConnectionTestRoute: newLiveAudioConnectionTestRoute(),
		source:                       newSource, sink: newSink,
	}
	var factoryCalls atomic.Int32
	s.liveAudio.factory = func(context.Context, uint64, string) (liveAudioRoute, error) {
		switch factoryCalls.Add(1) {
		case 1:
			return oldRoute, nil
		case 2:
			return newRoute, nil
		default:
			return nil, errors.New("unexpected extra route construction")
		}
	}

	s.refreshLiveAudio()
	oldConnection := s.liveAudio.connection
	if oldConnection == nil {
		t.Fatal("Apple route was not registered with the session host")
	}
	waitLiveAudioDone(t, oldConnection)
	// The host watcher owns Changes; readiness must be observed through its
	// main-thread notifications rather than stealing that channel's signal.
	pumpLiveHost(t, mainTasks, s.audioResourcesReady)
	if !s.audioResourcesReady() {
		t.Fatal("Apple route was not ready for the old session")
	}
	oldHost := s.audioSession
	if oldHost == nil {
		t.Fatal("Apple route has no owning audio session host")
	}

	device, err := bridge.NewDevice("live-host", generation)
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(press bridge.PressToken, kind devices.EdgeKind) {
		t.Helper()
		accepted, err := s.coordinator.accept(devices.InputEvent{
			State: devices.InputStateConnected, Device: device,
			Edges: []devices.Edge{{Kind: kind, Press: press}},
		})
		if err != nil || !accepted {
			t.Fatalf("voice edge rejected: accepted=%v err=%v", accepted, err)
		}
	}
	oldPress, err := bridge.NewPressToken(device, toolShortcutsTestButton, 1)
	if err != nil {
		t.Fatal(err)
	}
	deliver(oldPress, devices.EdgeDown)
	runHostTask(t, audioTasks) // SourcePrepared opens Core’s capture gate.
	waitHostSignal(t, oldSource.reading)
	oldSession := s.coordinator.core.Snapshot().Session
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseCapturing {
		t.Fatalf("old Apple session did not reach capture: %+v", snapshot)
	}

	deliver(oldPress, devices.EdgeUp)
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseDraining {
		t.Fatalf("old Apple session did not enter drain: %+v", snapshot)
	}
	lateTranscript := runAndReturnHostTask(t, audioTasks) // Transcript exists, but its main-thread callback is held.
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseDraining {
		t.Fatalf("queued transcript was not held against a draining session: %+v", snapshot)
	}
	failFirstClose.Store(true)
	if err := s.selectVoiceTool(newTool); err != nil {
		t.Fatal(err)
	}
	if s.currentVoiceTool != newTool.id {
		t.Fatalf("Current = %q, want %q", s.currentVoiceTool, newTool.id)
	}
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Token != oldSession.Token || snapshot.Session.Phase != bridge.PhaseDraining {
		t.Fatalf("selection interrupted the old press's drain: snapshot=%+v pending=%+v route=%q host=%p session=%p",
			snapshot, s.pendingInputSource, s.liveAudio.toolID, s.audioSession, s.liveAudio.connection)
	}
	if s.liveAudio.connection != oldConnection || s.liveAudio.retiring || factoryCalls.Load() != 1 {
		t.Fatal("old route retired before its draining completion")
	}
	lateTranscript() // The old token completes normally; route retirement follows Core's terminal event.
	if got := oldTarget.inserted(); !reflect.DeepEqual(got, []string{"old session transcript"}) {
		t.Fatalf("old queued transcript did not finish on its original target: %v", got)
	}

	pumpLiveHost(t, mainTasks, func() bool {
		return oldCloseCalls.Load() == 1 && !s.liveAudio.retiring
	})
	if s.audioSession != oldHost || s.liveAudio.connection != oldConnection || channelIsClosed(oldConnection.Closed()) {
		t.Fatal("failed old close lost the original session or connection owner")
	}
	if !s.report.AudioCleanupFailed || factoryCalls.Load() != 1 || oldRecognizer.closeCalls.Load() != 1 {
		t.Fatalf("failed retirement state: cleanupFailed=%t factories=%d recognizerClose=%d", s.report.AudioCleanupFailed, factoryCalls.Load(), oldRecognizer.closeCalls.Load())
	}

	s.refreshLiveAudio() // Explicitly retry retirement after the injected first close failure.
	waitHostSignal(t, secondCloseEntered)
	if s.audioSession != oldHost || s.liveAudio.connection != oldConnection || factoryCalls.Load() != 1 || channelIsClosed(oldConnection.Closed()) {
		t.Fatal("replacement route started before the old connection close completed")
	}
	releaseSecond()
	pumpLiveHost(t, mainTasks, func() bool {
		return oldCloseCalls.Load() == 2 && s.audioSession != nil && s.audioSession != oldHost &&
			s.liveAudio.connection != nil && s.liveAudio.connection != oldConnection
	})
	newConnection := s.liveAudio.connection
	waitLiveAudioClosed(t, oldConnection)
	waitLiveAudioDone(t, newConnection)
	if oldCloseCalls.Load() != 2 || factoryCalls.Load() != 2 || !s.audioResourcesReady() {
		t.Fatalf("new route did not follow confirmed old cleanup: closes=%d factories=%d ready=%t", oldCloseCalls.Load(), factoryCalls.Load(), s.audioResourcesReady())
	}
	if s.report.AudioCleanupFailed {
		t.Fatal("confirmed retirement left the cleanup failure flag set")
	}

	newPress, err := bridge.NewPressToken(device, toolShortcutsTestButton, 2)
	if err != nil {
		t.Fatal(err)
	}
	deliver(newPress, devices.EdgeDown)
	runHostTask(t, audioTasks)
	waitHostSignal(t, newSource.reading)
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseCapturing {
		t.Fatalf("new tool session did not capture after old cleanup: %+v", snapshot)
	}
	newToken := s.coordinator.core.Snapshot().Session.Token
	lateTranscript() // The retired host also stays fenced after a replacement starts.
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Token != newToken {
		t.Fatal("old completion affected the replacement session")
	}
	if got := oldTarget.inserted(); !reflect.DeepEqual(got, []string{"old session transcript"}) {
		t.Fatalf("stale old completion duplicated or reattributed transcript: %v", got)
	}
	deliver(newPress, devices.EdgeUp)
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseDraining {
		t.Fatalf("new tool session did not drain: %+v", snapshot)
	}
	completion := runAndReturnHostTask(t, audioTasks)
	completion()
	waitHostSignal(t, newSink.closed)
	if got := <-newSink.writes; !reflect.DeepEqual(got, []int16{7, -7, 9}) {
		t.Fatalf("new tool PCM tail = %v", got)
	}
	if newSink.drains.Load() != 1 || newSource.closed.Load() != 1 || s.coordinator.core.Snapshot().HasSession {
		t.Fatal("new tool did not drain and close its own audio session")
	}
	if got := oldTarget.inserted(); !reflect.DeepEqual(got, []string{"old session transcript"}) {
		t.Fatalf("new session changed the old target's transcript history: %v", got)
	}
}

func newVoiceAudioSwitchAppleRoute(
	t *testing.T,
	generation uint64,
	source *hostPCMSource,
	target *transcriptTargetTestStub,
	recognizer *appleRecognizerTestStub,
	closeDevice func() error,
) *appleAudioRoute {
	t.Helper()
	var streams atomic.Int32
	route, err := newAppleAudioRoute(generation,
		func(context.Context, atvv.StreamKey) (audiosession.Source, error) {
			if streams.Add(1) == 1 {
				return &appleRouteTestPCMSource{hostPCMSource: source}, nil
			}
			return &appleRouteTestPCMSource{hostPCMSource: newHostPCMSource()}, nil
		},
		closeDevice,
		func(context.Context) (localRecognizer, error) { return recognizer, nil },
		func() (transcriptTarget, error) { return target, nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

// The external-tool path receives PCM; MiMac does not insert its transcript.
type voiceAudioSwitchPCMRoute struct {
	*liveAudioConnectionTestRoute
	source *hostPCMSource
	sink   *hostPCMSink
}

func (r *voiceAudioSwitchPCMRoute) Prepare(context.Context, bridge.SessionToken) (audiosession.Resources, error) {
	return audiosession.Resources{Source: r.source, Sink: r.sink, SampleRate: 16000}, nil
}

func TestSwitchInputMethodFinishesSelectionWhenPreviousRouteCloses(t *testing.T) {
	s, tasks := liveHostFixture(t, nil)
	s.tools[0].id = "voice-wetype"
	s.currentVoiceTool = s.tools[0].id
	target := testInputSourceTool("voice-doubao")
	target.snapshot.AppPath = "/Applications/TestDoubao.app"
	target.audioRouteFactory = testAudioRouteFactory
	s.tools = append(s.tools, target)
	s.toolPreferencesPath = filepath.Join(t.TempDir(), "tools.json")
	s.toolPreferences = toolPreferences{Version: 1, Enabled: []string{s.currentVoiceTool, target.id}, Current: s.currentVoiceTool}
	controller := &fakeInputSourceController{current: "com.tencent.inputmethod.wetype.pinyin"}
	s.inputSource = controller
	s.liveAudio.factory = func(context.Context, uint64, string) (liveAudioRoute, error) {
		return newLiveAudioConnectionTestRoute(), nil
	}
	s.syncVoiceBinding()
	s.refreshLiveAudio()
	old := s.liveAudio.connection
	if old == nil {
		t.Fatal("expected an active input method audio route")
	}
	waitLiveAudioDone(t, old)
	if err := s.selectVoiceTool(target); err != nil {
		t.Fatal(err)
	}
	if controller.current == testDoubaoSourceID {
		t.Fatal("input method changed before old route retired")
	}
	if err := s.selectVoiceTool(target); err != nil {
		t.Fatalf("reselect during retirement: %v", err)
	}
	pumpLiveHost(t, tasks, func() bool { return s.liveAudio.toolID == target.id && s.liveAudio.connection != old })
	if controller.current != testDoubaoSourceID || len(controller.selectCalls) != 1 {
		t.Fatalf("replacement route installed with wrong input source: current=%q calls=%v", controller.current, controller.selectCalls)
	}
}

func TestInputMethodHandoffRejectsUnrelatedOwnerAndFailedCleanup(t *testing.T) {
	target := testInputSourceTool("voice-doubao")
	controller := &fakeInputSourceController{current: "previous"}
	retiring := &audioSessionHost{}
	s := &shell{voiceToolsState: voiceToolsState{currentVoiceTool: target.id, inputSource: controller}}
	s.pendingInputSource = &pendingVoiceToolSelection{tool: target, sequence: target.sequence, retiringHost: retiring}
	s.finishInputSourceHandoff(&audioSessionHost{}, nil)
	if s.pendingInputSource == nil || controller.currentCalls != 0 {
		t.Fatal("unrelated retirement claimed the selection")
	}
	s.finishInputSourceHandoff(retiring, errors.New("owner close failed"))
	s.finishInputSourceHandoff(retiring, nil)
	if s.pendingInputSource != nil || controller.currentCalls != 0 || s.toolError != inputSourceCleanupFailedToolError {
		t.Fatal("failed retirement revived an input source selection")
	}
}

func TestQueuedInputSourceSelectionWaitsForBothOwners(t *testing.T) {
	for _, routeFirst := range []bool{true, false} {
		target := testInputSourceTool("voice-doubao")
		target.busy = true
		controller := &fakeInputSourceController{current: "previous"}
		retiring := &audioSessionHost{}
		s := &shell{voiceToolsState: voiceToolsState{currentVoiceTool: target.id, inputSource: controller}}
		s.pendingInputSource = &pendingVoiceToolSelection{tool: target, sequence: target.sequence, retiringHost: retiring}
		discovered := func() {
			target.busy = false
			s.finishPendingInputSourceSelection(target, target.sequence)
		}
		retired := func() { s.finishInputSourceHandoff(retiring, nil) }
		first, second := discovered, retired
		if routeFirst {
			first, second = retired, discovered
		}
		first()
		if controller.currentCalls != 0 {
			t.Fatal("changed input source early")
		}
		second()
		if len(controller.selectCalls) != 1 || controller.current != testDoubaoSourceID || s.pendingInputSource != nil {
			t.Fatalf("routeFirst=%v calls=%v pending=%v", routeFirst, controller.selectCalls, s.pendingInputSource)
		}
	}
}

func TestPendingInputSourceSelectionSurvivesRemoteReservationQueue(t *testing.T) {
	selectionErr := errors.New("input source selection rejected")
	for _, tc := range []struct {
		name        string
		selectErr   error
		wantFailure bool
	}{
		{name: "retry after reservation completes"},
		{name: "selection failure consumes intent", selectErr: selectionErr, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, tasks := liveHostFixture(t, nil)
			target := testInputSourceTool("voice-doubao")
			target.busy = true
			s.tools = append(s.tools, target)
			s.currentVoiceTool = target.id
			controller := &fakeInputSourceController{current: "previous", selectErr: tc.selectErr}
			s.inputSource = controller

			// Model the real device reconnect path: the previous reservation has
			// been released, while a new reservation is queued on the host thread.
			s.remoteState.reservation = nil
			s.remoteState.reservationGeneration = 0
			s.remoteState.snapshotPath = filepath.Join(t.TempDir(), "voice-mapping-recovery.plist")
			s.remoteState.reserve = func(string) (remoteVoiceReservation, error) {
				return &remoteTestReservation{}, nil
			}
			if err := s.selectVoiceTool(target); err != nil {
				t.Fatalf("select busy input method: %v", err)
			}
			s.queueRemoteReserve(1)
			if s.remoteState.reserveQueued != 1 || s.pendingInputSource == nil {
				t.Fatalf("fixture did not reach queued reservation: queued=%d pending=%v", s.remoteState.reserveQueued, s.pendingInputSource)
			}

			// Discovery completes before the queued reservation callback runs.
			target.busy = false
			s.finishVoiceToolDiscovery(target, target.sequence)
			if s.pendingInputSource == nil || len(controller.selectCalls) != 0 || controller.current != "previous" {
				t.Fatalf("legal reservation wait lost or applied selection early: pending=%v calls=%v current=%q",
					s.pendingInputSource, controller.selectCalls, controller.current)
			}

			awaitToolCallback(t, tasks)()
			if tc.wantFailure {
				if s.pendingInputSource != nil || s.toolError != inputSourceFailedToolError || len(controller.selectCalls) != 1 {
					t.Fatalf("failed TIS selection was not terminal: pending=%v error=%q calls=%v",
						s.pendingInputSource, s.toolError, controller.selectCalls)
				}
				s.invalidateDeviceView()
				if len(controller.selectCalls) != 1 {
					t.Fatalf("terminal TIS failure retried without a new selection: calls=%v", controller.selectCalls)
				}
				return
			}
			if s.pendingInputSource != nil || controller.current != testDoubaoSourceID || len(controller.selectCalls) != 1 || s.toolError != "" {
				t.Fatalf("reservation completion did not finish input-source selection: pending=%v current=%q calls=%v error=%q",
					s.pendingInputSource, controller.current, controller.selectCalls, s.toolError)
			}
		})
	}
}

func TestPendingInputSourceSelectionRetriesAfterRemoteDisconnectCleanup(t *testing.T) {
	s, _ := liveHostFixture(t, nil)
	tool := s.tools[0]
	doubao := testInputSourceTool("voice-doubao")
	tool.kind = voiceInputMethod
	tool.requiredInputSource = doubao.requiredInputSource
	tool.snapshot = doubao.snapshot
	tool.busy = true
	controller := &fakeInputSourceController{current: "previous"}
	s.inputSource = controller
	s.remoteState.cleanupInFlight = true
	s.remoteState.cleanupSequence++
	sequence := s.remoteState.cleanupSequence

	if err := s.selectVoiceTool(tool); err != nil {
		t.Fatalf("select busy input method: %v", err)
	}
	if s.pendingInputSource == nil {
		t.Fatalf("selection did not create pending intent: current=%q tool=%q busy=%t required=%t", s.currentVoiceTool, tool.id, tool.busy, tool.requiredInputSource != nil)
	}
	tool.busy = false
	s.finishVoiceToolDiscovery(tool, tool.sequence)
	if s.pendingInputSource == nil || len(controller.selectCalls) != 0 {
		t.Fatalf("normal cleanup wait was not retained: pending=%v calls=%v", s.pendingInputSource, controller.selectCalls)
	}

	s.finishRemoteDisconnect(sequence, 1, nil, nil)
	if s.pendingInputSource != nil || controller.current != testDoubaoSourceID ||
		len(controller.selectCalls) != 1 || s.toolError != "" || s.remoteState.cleanupInFlight {
		t.Fatalf("disconnect completion did not finish source selection: pending=%v current=%q calls=%v error=%q cleanup=%t",
			s.pendingInputSource, controller.current, controller.selectCalls, s.toolError, s.remoteState.cleanupInFlight)
	}
}
