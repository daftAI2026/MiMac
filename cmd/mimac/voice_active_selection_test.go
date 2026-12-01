package main

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/voicetools"
)

func TestSelectVoiceToolDuringCaptureFinishesOldPressBeforeReplacement(t *testing.T) {
	testSelectVoiceToolDuringCapture(t, false)
}

func TestSelectVoiceToolDuringCaptureWithdrawsPendingSwitch(t *testing.T) {
	testSelectVoiceToolDuringCapture(t, true)
}

func testSelectVoiceToolDuringCapture(t *testing.T, stayWithOriginal bool) {
	s, mainTasks := liveHostFixture(t, nil)
	oldTool := s.tools[0]
	oldTool.id, oldTool.name, oldTool.kind = "voice-wetype", "WeType", voiceInputMethod
	oldTool.requiredInputSource = func(actionID string) (string, bool) {
		return "com.tencent.inputmethod.wetype.pinyin", actionID == "dictationMode"
	}
	oldTool.snapshot.AppPath = "/Applications/WeType.app"
	oldTool.audioRouteFactory = testAudioRouteFactory
	setVoiceToolHoldAction(t, &oldTool.snapshot, "Control+K")
	s.currentVoiceTool = oldTool.id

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
	s.toolPreferences = toolPreferences{Version: 1, Enabled: []string{oldTool.id, newTool.id}, Current: oldTool.id}
	s.preferencesState.value.KeepDictationAudio = true
	controller := &fakeInputSourceController{current: "com.tencent.inputmethod.wetype.pinyin"}
	s.inputSource = controller
	s.syncVoiceBinding()
	if err := s.coordinator.attachOutput(&toolShortcutsTestSink{}); err != nil {
		t.Fatal(err)
	}

	audioTasks := make(chan func(), 16)
	s.audioPost = func(fn func()) { audioTasks <- fn }
	generation := s.coordinator.core.Snapshot().Generation
	oldSource, oldSink := newHostPCMSource(), newHostPCMSink()
	oldRoute := &voiceAudioSwitchPCMRoute{
		liveAudioConnectionTestRoute: newLiveAudioConnectionTestRoute(),
		source:                       oldSource,
		sink:                         oldSink,
	}
	newSource, newSink := newHostPCMSource(), newHostPCMSink()
	newRoute := &voiceAudioSwitchPCMRoute{
		liveAudioConnectionTestRoute: newLiveAudioConnectionTestRoute(),
		source:                       newSource,
		sink:                         newSink,
	}
	closeEntered, releaseClose := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseOldClose := func() { releaseOnce.Do(func() { close(releaseClose) }) }
	t.Cleanup(releaseOldClose)
	oldRoute.closeEnter, oldRoute.closeBlock = closeEntered, releaseClose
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
		_, actionErr := s.selectedVoiceAction()
		t.Fatalf("WeType route was not registered: desired=%+v action_err=%v", s.desiredLiveAudioTool(), actionErr)
	}
	waitLiveAudioDone(t, oldConnection)
	pumpLiveHost(t, mainTasks, s.audioResourcesReady)
	oldHost := s.audioSession
	if oldHost == nil || !s.audioResourcesReady() {
		t.Fatal("WeType route was not ready for the old session")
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
	runHostTask(t, audioTasks)
	waitHostSignal(t, oldSource.reading)
	oldSession := s.coordinator.core.Snapshot().Session
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseCapturing ||
		snapshot.Session.Binding.Policy() != bridge.PolicyAfterDrain {
		t.Fatalf("old WeType session did not reach held capture: %+v", snapshot)
	}
	if oldHost.toolID != oldTool.id {
		t.Fatalf("audio recovery owner = %q, want the tool that opened the route %q", oldHost.toolID, oldTool.id)
	}
	pressValue, ok := oldHost.historyPresses.Load(oldSession.Token)
	if !ok || pressValue.(*historyPress).toolID != oldTool.id {
		t.Fatalf("history owner = %v, want the tool that admitted the press %q", pressValue, oldTool.id)
	}
	oldSource.samples <- []int16{1, 2, 3}
	assertHostPCMWrite(t, oldSink, []int16{1, 2, 3})

	// The settings-page selector changes the next target. The active press keeps
	// its original PCM route and its physical release still owns completion.
	if err := s.selectVoiceTool(newTool); err != nil {
		t.Fatal(err)
	}
	stored, err := readToolPreferences(s.toolPreferencesPath)
	if err != nil || stored.Current != newTool.id || s.currentVoiceTool != newTool.id {
		t.Fatalf("selected target was not committed: stored=%+v current=%q err=%v", stored, s.currentVoiceTool, err)
	}
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Token != oldSession.Token ||
		snapshot.Session.Phase != bridge.PhaseCapturing || s.liveAudio.connection != oldConnection || s.liveAudio.retiring ||
		factoryCalls.Load() != 1 || s.audioResourcesReady() {
		t.Fatalf("selection interrupted the captured old press or exposed its route to the new tool: snapshot=%+v retiring=%t calls=%d ready=%t",
			snapshot, s.liveAudio.retiring, factoryCalls.Load(), s.audioResourcesReady())
	}
	if controller.current != "com.tencent.inputmethod.wetype.pinyin" || len(controller.selectCalls) != 0 || !oldTool.active || !newTool.active {
		t.Fatalf("switch changed TIS or plugin enablement before old release: TIS=%q calls=%v old=%t new=%t",
			controller.current, controller.selectCalls, oldTool.active, newTool.active)
	}
	if got := s.voiceToolForCurrentPress(s.coordinator.core.Snapshot()); got != oldTool {
		t.Fatalf("active press was reattributed to %v after selecting %q", got, newTool.id)
	}
	if pressValue, ok := oldHost.historyPresses.Load(oldSession.Token); !ok || pressValue.(*historyPress).toolID != oldTool.id {
		t.Fatalf("selection reattributed the active press history: value=%v ok=%t", pressValue, ok)
	}
	preferencesPath, pending := s.toolPreferencesPath, s.pendingInputSource
	s.toolPreferencesPath = t.TempDir() // Saving a file over this directory must fail.
	if err := s.selectVoiceTool(oldTool); err == nil || s.pendingInputSource != pending || s.liveAudio.connection != oldConnection {
		t.Fatal("failed save destroyed the previous pending choice")
	}
	s.toolPreferencesPath = preferencesPath

	// Choosing the original tool again withdraws the queued switch. Neither
	// choice may release the held gesture or require a second settings action.
	if err := s.selectVoiceTool(oldTool); err != nil {
		t.Fatalf("withdraw pending selection during capture: %v", err)
	}
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Token != oldSession.Token ||
		s.voiceToolForCurrentPress(snapshot) != oldTool || s.liveAudio.connection != oldConnection ||
		factoryCalls.Load() != 1 || len(controller.selectCalls) != 0 {
		t.Fatal("withdrawing the pending selection disturbed the held press or switched the input source")
	}
	if !stayWithOriginal {
		if err := s.selectVoiceTool(newTool); err != nil {
			t.Fatalf("queue final selection: %v", err)
		}
	}
	oldSource.samples <- []int16{4, 5, 6}
	assertHostPCMWrite(t, oldSink, []int16{4, 5, 6})

	deliver(oldPress, devices.EdgeUp)
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Token != oldSession.Token || snapshot.Session.Phase != bridge.PhaseDraining {
		t.Fatalf("old physical release did not enter normal drain: %+v", snapshot)
	}
	completion := runAndReturnHostTask(t, audioTasks)
	// Avoid writing any user history from this synthetic route test.
	s.preferencesState.value.KeepDictationAudio = false
	completion()
	assertHostPCMWrite(t, oldSink, []int16{7, -7, 9})
	waitHostSignal(t, oldSink.closed)
	if snapshot := s.coordinator.core.Snapshot(); snapshot.HasSession || oldSource.closed.Load() != 1 || oldSink.drains.Load() != 1 {
		t.Fatalf("old press did not finish and drain once: snapshot=%+v source_close=%d drains=%d",
			snapshot, oldSource.closed.Load(), oldSink.drains.Load())
	}

	if stayWithOriginal {
		if s.liveAudio.connection != oldConnection || s.audioSession != oldHost || s.pendingInputSource != nil ||
			factoryCalls.Load() != 1 || len(controller.selectCalls) != 0 || !s.audioResourcesReady() {
			t.Fatal("withdrawn switch changed route or TIS at release, or left a pending selection")
		}
		return
	}

	// The old connection close is deliberately held. TIS and the replacement
	// route must wait until that owner has finished disposing its resources.
	waitHostSignal(t, closeEntered)
	if s.audioSession != oldHost || s.liveAudio.connection != oldConnection || channelIsClosed(oldConnection.Closed()) ||
		controller.current != "com.tencent.inputmethod.wetype.pinyin" || len(controller.selectCalls) != 0 || factoryCalls.Load() != 1 {
		t.Fatal("new input source or route became available before old owner cleanup")
	}
	releaseOldClose()
	pumpLiveHost(t, mainTasks, func() bool {
		return !s.liveAudio.retiring && s.liveAudio.connection != nil && s.liveAudio.connection != oldConnection
	})
	newConnection := s.liveAudio.connection
	waitLiveAudioClosed(t, oldConnection)
	waitLiveAudioDone(t, newConnection)
	pumpLiveHost(t, mainTasks, s.audioResourcesReady)
	if factoryCalls.Load() != 2 || !s.audioResourcesReady() || s.currentVoiceTool != newTool.id ||
		controller.current != testDoubaoSourceID || !reflect.DeepEqual(controller.selectCalls, []string{testDoubaoSourceID}) ||
		s.pendingInputSource != nil || s.report.AudioCleanupFailed {
		t.Fatalf("replacement route did not follow the single verified selection: calls=%d ready=%t current=%q TIS=%q selections=%v pending=%v cleanupFailed=%t",
			factoryCalls.Load(), s.audioResourcesReady(), s.currentVoiceTool, controller.current, controller.selectCalls,
			s.pendingInputSource, s.report.AudioCleanupFailed)
	}

	// The next physical press automatically binds to the selected tool; no
	// voice-tool disable/enable cycle was needed.
	newPress, err := bridge.NewPressToken(device, toolShortcutsTestButton, 2)
	if err != nil {
		t.Fatal(err)
	}
	deliver(newPress, devices.EdgeDown)
	runHostTask(t, audioTasks)
	waitHostSignal(t, newSource.reading)
	if snapshot := s.coordinator.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseCapturing {
		t.Fatalf("next press did not start on the selected tool: %+v", snapshot)
	}
	newSource.samples <- []int16{20, 21}
	assertHostPCMWrite(t, newSink, []int16{20, 21})
	deliver(newPress, devices.EdgeUp)
	completion = runAndReturnHostTask(t, audioTasks)
	completion()
	assertHostPCMWrite(t, newSink, []int16{7, -7, 9})
	waitHostSignal(t, newSink.closed)
}

func setVoiceToolHoldAction(t *testing.T, snapshot *voicetools.Snapshot, raw string) {
	t.Helper()
	if snapshot == nil {
		t.Fatal("missing voice tool snapshot")
	}
	for i := range snapshot.Actions {
		if snapshot.Actions[i].ID != "dictationMode" {
			continue
		}
		snapshot.Actions[i].Control = &voicetools.Control{
			Trigger: bridge.ActionHold, Request: bridge.RequestStart, ReleaseRequest: bridge.RequestFinish,
		}
		if len(snapshot.Actions[i].Candidates) != 0 {
			snapshot.Actions[i].Candidates[0].Raw = raw
			snapshot.Actions[i].Candidates[0].Shortcut = raw
		}
		return
	}
	t.Fatal("dictation mode action missing from voice tool snapshot")
}

func assertHostPCMWrite(t *testing.T, sink *hostPCMSink, want []int16) {
	t.Helper()
	select {
	case got := <-sink.writes:
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PCM write = %v, want %v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for PCM write %v", want)
	}
}
