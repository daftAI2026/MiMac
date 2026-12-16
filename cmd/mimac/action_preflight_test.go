package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/adapters/doubao"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/voicetools"
)

func preflightTestPlan(t *testing.T, action string) bridge.ActionPlan {
	t.Helper()
	p, err := bridge.NewActionPlan(bridge.ActionSpec{ToolID: "voice-doubao", ActionID: action, CandidateRaw: "verified", Revision: 1, Scope: bridge.ActionGlobal, Trigger: bridge.ActionHold, Request: bridge.RequestStart, ReleaseRequest: bridge.RequestFinish}, "RightCommand")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestActionInputSourcePreflight(t *testing.T) {
	tools := []*voiceTool{{id: "voice-doubao", requiredInputSource: doubao.RequiredInputSourceID}}
	for _, tc := range []struct {
		name, action, current string
		readErr               error
		allowed               bool
	}{
		{name: "verified", action: "asrLongPressShortcut", current: "com.bytedance.inputmethod.doubaoime.pinyin", allowed: true},
		{name: "other source", action: "asrLongPressShortcut", current: "com.apple.keylayout.ABC", allowed: true},
		{name: "failed query", action: "asrLongPressShortcut", readErr: errors.New("unavailable")},
		{name: "unknown action", action: "future", current: "com.bytedance.inputmethod.doubaoime.pinyin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := &fakeInputSourceController{current: tc.current, currentErr: tc.readErr}
			s := &shell{voiceToolsState: voiceToolsState{tools: tools, inputSource: ctrl}}
			err := s.preflightToolAction(preflightTestPlan(t, tc.action))
			if (err == nil) != tc.allowed || (!tc.allowed && len(ctrl.selectCalls) != 0) || (tc.action == "future" && ctrl.currentCalls != 0) {
				t.Fatalf("error=%v allowed=%v reads=%d selects=%v", err, tc.allowed, ctrl.currentCalls, ctrl.selectCalls)
			}
		})
	}
}

func TestPreflightBlocksStartButNeverFrozenRelease(t *testing.T) {
	for _, voice := range []bool{false, true} {
		t.Run(map[bool]string{false: "mapped action", true: "reserved voice"}[voice], func(t *testing.T) {
			d := newDeviceCoordinator()
			sink := &toolShortcutsTestSink{}
			if err := d.attachOutput(sink); err != nil {
				t.Fatal(err)
			}
			plan := preflightTestPlan(t, "asrLongPressShortcut")
			d.voiceButton = "voice"
			button := "voice"
			if voice {
				d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return plan, nil }
			} else {
				button = "up"
				d.actions = map[string]voicetools.ActionRef{"up": {ToolID: "voice-doubao"}}
				d.resolveAction = func(voicetools.ActionRef) (bridge.ActionPlan, error) { return plan, nil }
			}
			allowed := false
			calls := 0
			d.preflightAction = func(bridge.ActionPlan) error {
				calls++
				if !allowed {
					return errActionInputSource
				}
				return nil
			}
			device, _ := bridge.NewDevice("test", 1)
			edge := func(id uint64, kind devices.EdgeKind) {
				press, _ := bridge.NewPressToken(device, button, id)
				_, err := d.accept(devices.InputEvent{State: devices.InputStateConnected, Device: device, Edges: []devices.Edge{{Kind: kind, Press: press}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			edge(1, devices.EdgeDown)
			edge(1, devices.EdgeUp)
			if len(sink.effects) != 0 || calls != 1 || d.report().Pressed != 0 {
				t.Fatal("blocked start emitted output or retained press")
			}
			allowed = true
			edge(2, devices.EdgeDown)
			if len(sink.effects) != 1 {
				t.Fatal("positive start did not emit key-down")
			}
			allowed = false
			edge(2, devices.EdgeUp)
			if len(sink.effects) != 2 || calls != 2 || d.report().Pressed != 0 {
				t.Fatal("source change blocked frozen release or rechecked preflight")
			}
			if _, ok := sink.effects[1].(bridge.KeyUpEffect); !ok {
				t.Fatalf("release=%T", sink.effects[1])
			}
		})
	}
}

// WeType's global PTT path still selects its IME internally. If that source
// is unavailable, the observed vendor version traps before audio delivery.
func TestWeTypeRegistrationRequiresSelectedInputSource(t *testing.T) {
	plan, err := bridge.NewActionPlan(bridge.ActionSpec{ToolID: "voice-wetype", ActionID: "voicePTTShortcut", CandidateRaw: "verified", Revision: 1, Scope: bridge.ActionGlobal, Trigger: bridge.ActionHold, Request: bridge.RequestStart, ReleaseRequest: bridge.RequestFinish}, "Fn")
	if err != nil {
		t.Fatal(err)
	}
	tools := builtInVoiceTools()
	for _, tc := range []struct {
		id      string
		allowed bool
	}{
		{"com.apple.keylayout.ABC", false},
		{"com.tencent.inputmethod.wetype.pinyin", true},
	} {
		ctrl := &fakeInputSourceController{current: tc.id, selectedAs: tc.id}
		s := &shell{voiceToolsState: voiceToolsState{tools: tools, inputSource: ctrl}}
		err := s.preflightToolAction(plan)
		if (err == nil) != tc.allowed {
			t.Fatalf("source=%q error=%v allowed=%t", tc.id, err, tc.allowed)
		}
	}
}

func TestAdmittedIMEActionSwitchesOnce(t *testing.T) {
	for _, tc := range []struct {
		tool, action, key, source string
		toggle                    bool
	}{
		{"voice-doubao", "asrLongPressShortcut", "RightCommand", testDoubaoSourceID, false},
		{"voice-doubao", "asrShortcut", "RightOption", testDoubaoSourceID, true},
		{"voice-wetype", "voicePTTShortcut", "Fn", "com.tencent.inputmethod.wetype.pinyin", false},
	} {
		t.Run(tc.action, func(t *testing.T) {
			spec := preflightTestPlan(t, tc.action).Spec()
			spec.ToolID = tc.tool
			if tc.toggle {
				spec.Trigger, spec.Request, spec.ReleaseRequest = bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone
			}
			plan, err := bridge.NewActionPlan(spec, bridge.Key(tc.key))
			if err != nil {
				t.Fatal(err)
			}
			d, device, order := newVoiceAudioTestCoordinator(t, plan)
			ctrl := &fakeInputSourceController{current: "other", events: order}
			s := &shell{coordinator: d}
			s.tools, s.inputSource, s.currentVoiceTool = builtInVoiceTools(), ctrl, tc.tool
			d.preflightAction = s.preflightToolAction
			d.beforeAudioStart = func() error {
				*order = append(*order, "before")
				if ctrl.current != tc.source {
					t.Fatal("wrong source before audio")
				}
				return nil
			}
			for id := uint64(1); id <= 2; id++ {
				press := voiceAudioTestPress(t, device, id)
				acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
				state := d.core.Snapshot()
				t.Logf("press=%d session=%d cumulative reads=%d selects=%v order=%v", id, state.Session.Token.ID(), ctrl.currentCalls, ctrl.selectCalls, *order)
				if !state.HasSession || state.Session.Press != press || len(ctrl.selectCalls) != 1 || ctrl.currentCalls != int(id)+1 ||
					len(*order) < 3 || (*order)[0] != "select:"+tc.source || (*order)[1] != "before" {
					t.Fatal("admitted press did not verify the expected source before starting")
				}
				if err := d.step(bridge.SourcePrepared(state.Session.Token, "fake")); err != nil {
					t.Fatal(err)
				}
				ctrl.current = "user"
				acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
				acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
				if err := d.step(bridge.SourceDrained(state.Session.Token)); err != nil {
					t.Fatal(err)
				}
				if ctrl.current != "user" || len(ctrl.selectCalls) != 1 || ctrl.currentCalls != int(id)+1 || d.core.Snapshot().HasSession {
					t.Fatal("duplicate or end touched input source or failed to drain")
				}
				ctrl.current = tc.source
			}
		})
	}
}

func TestDirectSelectionRevokesQueuedIMERecovery(t *testing.T) {
	old := testInputSourceTool("voice-doubao")
	next := &voiceTool{id: localASRToolID, active: true, directText: true}
	ctrl := &fakeInputSourceController{current: "user"}
	s := &shell{voiceToolsState: voiceToolsState{
		tools: []*voiceTool{old, next}, currentVoiceTool: old.id, inputSource: ctrl,
		toolPreferencesPath: filepath.Join(t.TempDir(), "tools.json"),
		toolPreferences:     toolPreferences{Version: 1, Enabled: []string{old.id, next.id}, Current: old.id},
	}}
	retiring := &audioSessionHost{}
	s.pendingInputSource = &pendingVoiceToolSelection{tool: old, sequence: old.sequence, retiringHost: retiring}
	editor := &interruptedEditorProbe{}
	recovery := newDoubaoEditorRecovery()
	old.clearEditorRecovery = recovery.clear
	recovery.interrupted = editor
	recovery.interruptedReceipt = &editorRetirementReceipt{}
	recovery.interruptedReceipt.confirmed.Store(true)
	recovery.refresh = func() error { return ctrl.SelectEnabledID(testDoubaoSourceID) }
	route, _, _, _, _, _, _ := compatRouteTestFixtureForTarget(t, doubaoAudioRouteTarget(), nil, nil, nil, nil, func(deps *compatAudioRouteDependencies, _ *compatRouteTestInspector) {
		deps.editorRecovery = recovery
	})
	defer closeCompatRouteForTest(t, route)
	recovery.dispatch = func(callback func()) {
		if err := s.selectVoiceTool(next); err != nil {
			t.Fatal(err)
		}
		s.finishInputSourceHandoff(retiring, nil)
		s.finishPendingInputSourceSelection(old, old.sequence)
		callback()
	}
	if err := recovery.prepareReplacement(context.Background(), route); err != nil {
		t.Fatal(err)
	}
	if !editor.closed || editor.focusChecks != 0 || s.pendingInputSource != nil || ctrl.currentCalls != 0 || len(ctrl.selectCalls) != 0 {
		t.Fatalf("late recovery: closed=%t focus=%d pending=%v reads=%d selects=%v", editor.closed, editor.focusChecks, s.pendingInputSource, ctrl.currentCalls, ctrl.selectCalls)
	}
}

func TestIMEActionRejectionAndFreshRetry(t *testing.T) {
	for _, tc := range []struct {
		name           string
		controller     fakeInputSourceController
		reads, selects int
	}{
		{"isolated", fakeInputSourceController{}, 0, 0},
		{"read", fakeInputSourceController{currentErr: errors.New("read")}, 1, 0},
		{"disabled", fakeInputSourceController{selectErr: errors.New("disabled")}, 1, 1},
		{"unconfirmed", fakeInputSourceController{selectedAs: "different"}, 2, 1},
		{"retiring", fakeInputSourceController{}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, device, order := newVoiceAudioTestCoordinator(t, preflightTestPlan(t, "asrLongPressShortcut"))
			ctrl := tc.controller
			s := &shell{coordinator: d, isolatedDevelopment: tc.name == "isolated"}
			s.tools, s.inputSource = builtInVoiceTools(), &ctrl
			s.liveAudio.retiring = tc.name == "retiring"
			d.preflightAction = s.preflightToolAction
			d.beforeAudioStart = func() error { *order = append(*order, "before"); return nil }
			press := voiceAudioTestPress(t, device, 1)
			acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
			acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
			if s.voiceStartBlocked == "" || ctrl.currentCalls != tc.reads || len(ctrl.selectCalls) != tc.selects || len(*order) != 0 || d.report().Pressed != 0 || d.core.Snapshot().HasSession {
				t.Fatalf("blocked=%q reads=%d selects=%v effects=%v", s.voiceStartBlocked, ctrl.currentCalls, ctrl.selectCalls, *order)
			}
			ctrl.currentErr, ctrl.selectErr, ctrl.selectedAs = nil, nil, ""
			s.isolatedDevelopment, s.liveAudio.retiring = false, false
			acceptVoiceAudioEdge(t, d, device, voiceAudioTestPress(t, device, 2), devices.EdgeDown)
			if !d.core.Snapshot().HasSession || len(ctrl.selectCalls) != tc.selects+1 || s.voiceStartBlocked != "" {
				t.Fatal("fresh retry failed")
			}
		})
	}
}

func TestMappedIMEActionRequiresAvailablePressAndOutput(t *testing.T) {
	plan := preflightTestPlan(t, "asrLongPressShortcut")
	d, device, order := newVoiceAudioTestCoordinator(t, plan)
	ctrl := &fakeInputSourceController{current: "other", events: order}
	s := &shell{coordinator: d}
	s.tools, s.inputSource = builtInVoiceTools(), ctrl
	d.preflightAction = s.preflightToolAction
	d.actions = map[string]voicetools.ActionRef{"up": {ToolID: plan.Spec().ToolID}}
	d.resolveAction = func(voicetools.ActionRef) (bridge.ActionPlan, error) { return plan, nil }
	edge := func(id uint64, kind devices.EdgeKind) {
		p, _ := bridge.NewPressToken(device, "up", id)
		acceptVoiceAudioEdge(t, d, device, p, kind)
	}
	if err := d.step(bridge.ScopeAvailable(false)); err != nil {
		t.Fatal(err)
	}
	edge(1, devices.EdgeDown)
	if err := d.step(bridge.ScopeAvailable(true)); err != nil {
		t.Fatal(err)
	}
	edge(2, devices.EdgeDown) // still occupied
	edge(1, devices.EdgeUp)
	edge(2, devices.EdgeDown) // replay
	if ctrl.currentCalls != 0 || len(ctrl.selectCalls) != 0 {
		t.Fatal("rejected mapping accessed TIS")
	}
	edge(3, devices.EdgeDown)
	ctrl.current = "user"
	edge(3, devices.EdgeUp)
	if ctrl.currentCalls != 2 || len(ctrl.selectCalls) != 1 || ctrl.current != "user" || len(*order) != 3 || (*order)[0] != "select:"+testDoubaoSourceID || (*order)[2] != "keys:[KeyUpEffect]" {
		t.Fatalf("reads=%d selects=%v order=%v", ctrl.currentCalls, ctrl.selectCalls, *order)
	}
}

func TestIMEActionWaitsForDeferredAdmission(t *testing.T) {
	for _, outcome := range []string{"promote", "release", "changed plan", "selection failed", "retry after route loss"} {
		t.Run(outcome, func(t *testing.T) {
			plan := preflightTestPlan(t, "asrLongPressShortcut")
			d, device, _ := newVoiceAudioTestCoordinator(t, plan)
			ctrl := &fakeInputSourceController{current: testDoubaoSourceID}
			s := &shell{coordinator: d}
			s.tools, s.inputSource = builtInVoiceTools(), ctrl
			d.preflightAction = s.preflightToolAction
			d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
				return deferredAudioRouteIdentity{generation: 1, toolID: plan.Spec().ToolID}, true
			}
			first := voiceAudioTestPress(t, device, 1)
			acceptVoiceAudioEdge(t, d, device, first, devices.EdgeDown)
			token := d.core.Snapshot().Session.Token
			if err := d.step(bridge.SourcePrepared(token, "fake")); err != nil {
				t.Fatal(err)
			}
			acceptVoiceAudioEdge(t, d, device, first, devices.EdgeUp)
			ctrl.current = "user"
			second := voiceAudioTestPress(t, device, 2)
			acceptVoiceAudioEdge(t, d, device, second, devices.EdgeDown)
			if d.deferredVoice == nil || d.resumeDeferredVoice() || ctrl.currentCalls != 1 || len(ctrl.selectCalls) != 0 {
				t.Fatal("TIS touched during drain")
			}
			if outcome == "release" {
				acceptVoiceAudioEdge(t, d, device, second, devices.EdgeUp)
			}
			if outcome == "changed plan" {
				d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return preflightTestPlan(t, "future"), nil }
			}
			if err := d.step(bridge.SourceDrained(token)); err != nil {
				t.Fatal(err)
			}
			var selects int
			switch outcome {
			case "selection failed":
				ctrl.selectErr = errors.New("disabled")
				selects = 1
			case "promote":
				selects = 1
			case "retry after route loss":
				d.beforeAudioStart = func() error { return errAudioSessionResourcesNotReady }
				if d.resumeDeferredVoice() || len(ctrl.selectCalls) != 1 {
					t.Fatal("missing first attempt")
				}
				ctrl.current = "new user choice"
				d.beforeAudioStart = nil
				selects = 1
			}
			started := d.resumeDeferredVoice()
			if started != (outcome == "promote") || d.resumeDeferredVoice() || d.deferredVoice != nil || len(ctrl.selectCalls) != selects || (selects == 0 && ctrl.currentCalls != 1) {
				t.Fatalf("started=%t reads=%d selects=%v", started, ctrl.currentCalls, ctrl.selectCalls)
			}
		})
	}
}

func TestDirectAudioNeverTouchesInputSource(t *testing.T) {
	for _, tc := range []struct {
		id       string
		provider speechProvider
	}{
		{appleSpeechToolID, speechProvider{}}, {hexStreamToolID, speechProvider{}}, {localASRToolID, speechProvider{}},
		{openAISpeechToolID, seedProvider}, {openAISpeechToolID, qwenProvider},
	} {
		t.Run(tc.id+"/"+tc.provider.key, func(t *testing.T) {
			s, _ := liveHostFixture(t, nil)
			s.tools, s.currentVoiceTool = builtInVoiceTools(), tc.id
			tool := s.selectedVoiceTool()
			tool.active, tool.snapshot.State = true, voicetools.Ready
			if tc.provider != (speechProvider{}) {
				tool.setCloudSpeechProvider(tc.provider)
			}
			ctrl := &fakeInputSourceController{current: "user"}
			s.inputSource = ctrl
			s.audioSession = &audioSessionHost{toolID: tc.id}
			defer func() { s.audioSession = nil }()
			ready := false
			s.audioResourcesReady = func() bool { return ready }
			s.syncVoiceBinding()
			d := s.coordinator
			d.audio = &routedEffectsAudioSink{}
			d.preflightAction = func(bridge.ActionPlan) error { t.Fatal("direct path reached preflight"); return nil }
			if err := d.step(bridge.RouteAvailable(true)); err != nil {
				t.Fatal(err)
			}
			device, _ := bridge.NewDevice("live-host", 1)
			press := func(id uint64) bridge.PressToken { p, _ := bridge.NewPressToken(device, d.voiceButton, id); return p }
			if _, _, err := d.voiceInput(press(1)); err == nil {
				t.Fatal("unready direct route admitted")
			}
			ready = true
			acceptVoiceAudioEdge(t, d, device, press(2), devices.EdgeDown)
			first := d.core.Snapshot()
			if !first.HasSession || first.Session.Binding.Policy() != bridge.PolicyAudio {
				t.Fatal("direct session not started")
			}
			if err := d.step(bridge.SourceFailed(first.Session.Token)); err != nil {
				t.Fatal(err)
			}
			acceptVoiceAudioEdge(t, d, device, press(2), devices.EdgeUp)
			acceptVoiceAudioEdge(t, d, device, press(3), devices.EdgeDown)
			if err := d.step(bridge.SourceDrained(first.Session.Token)); err != nil {
				t.Fatal(err)
			}
			if !d.core.Snapshot().HasSession || d.core.Snapshot().Session.Press != press(3) || ctrl.currentCalls != 0 || len(ctrl.selectCalls) != 0 || ctrl.current != "user" {
				t.Fatal("direct failure/retry or late callback changed source or session")
			}
			t.Logf("PolicyAudio rejection, failure, retry and stale completion: reads=%d selects=%d", ctrl.currentCalls, len(ctrl.selectCalls))
		})
	}
}

func TestAdmittedIMESupersedesMatchingPendingSelection(t *testing.T) {
	for _, fail := range []bool{false, true} {
		tool := testInputSourceTool("voice-doubao")
		ctrl := &fakeInputSourceController{current: "user"}
		if fail {
			ctrl.selectErr = errors.New("disabled")
		}
		s := &shell{voiceToolsState: voiceToolsState{
			tools: []*voiceTool{tool}, currentVoiceTool: tool.id, inputSource: ctrl,
			pendingInputSource: &pendingVoiceToolSelection{tool: tool, sequence: tool.sequence},
		}}
		plan, err := s.resolveToolAction(voicetools.ActionRef{ToolID: tool.id, ActionID: "dictation", CandidateRaw: "Control+Space"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.preflightToolAction(plan); (err != nil) != fail {
			t.Fatalf("failure=%t error=%v", fail, err)
		}
		ctrl.current, ctrl.selectErr = "new user choice", nil
		s.retryPendingInputSourceSelection()
		if ctrl.current != "new user choice" || len(ctrl.selectCalls) != 1 || s.pendingInputSource != nil {
			t.Fatalf("failure=%t late selection: reads=%d selects=%v", fail, ctrl.currentCalls, ctrl.selectCalls)
		}
	}
}
