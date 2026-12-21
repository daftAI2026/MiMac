// [INPUT] Replay microphone, simulated target PID, preference and editor receipts.
// [OUTPUT] Keyboard IME edge policies, recovery and shared ownership regressions.
// [POS] Host integration without desktop access.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func imeTestTool(id string) *voiceTool {
	s := shell{tools: builtInVoiceTools()}
	tool := s.voiceToolByID(id)
	hold := &voicetools.Control{Trigger: bridge.ActionHold, Request: bridge.RequestStart, ReleaseRequest: bridge.RequestFinish, AllowFnKey: true}
	action := func(id, key string, control *voicetools.Control) voicetools.Action {
		return voicetools.Action{ID: id, Scope: "global", Control: control, Candidates: []voicetools.Candidate{{Raw: key, Shortcut: key, Supported: true}}}
	}
	tool.snapshot.Actions = []voicetools.Action{action("voicePTTShortcut", "Fn", hold)}
	if id == "voice-doubao" {
		tool.snapshot.Actions = []voicetools.Action{action("asrLongPressShortcut", "RightCommand", hold), action("asrShortcut", "RightOption", &voicetools.Control{Trigger: bridge.ActionTap, Request: bridge.RequestToggle, ReleaseRequest: bridge.RequestNone})}
	}
	return tool
}

func TestKeyboardIMEAdmission(t *testing.T) {
	for _, key := range []string{"right_alt", "right_meta", "meta+c", "fn", "left_alt+space"} {
		t.Run(key, func(t *testing.T) {
			tool := imeTestTool("voice-doubao")
			tool.snapshot.Actions = append(tool.snapshot.Actions, voicetools.Action{Saved: &voicetools.SavedShortcut{Codes: []uint16{63}}})
			f := newMicFixture(t, tool)
			f.bindKeyboard(t)
			tool.directText = false
			f.bindings = emptyInputBindings()
			f.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn, Rules: []inputBindingRule{{Trigger: key, Gesture: keyboard.Hold}}}
			ctrl := &fakeInputSourceController{current: "ABC"}
			f.inputSource = ctrl
			if key != "left_alt+space" {
				f.liveAudio.componentStatus = audioComponentAvailable
			}
			if !f.keyboardPaused() || f.systemMicReady() || f.keyboardIMEBlocked(tool) == "" {
				t.Fatal("blocked trigger swallowed")
			}
			testutil.NoError(t, f.ensureVoiceInputSource(tool))
			if f.handleKeyboard(keyboard.Event{Kind: keyboard.Down, At: time.Now()}) == nil || f.capture != nil || f.coordinator.sink != nil || ctrl.currentCalls != 0 || f.keyboardSettings().Trigger != key {
				t.Fatal("unsafe action")
			}
		})
	}
}

func TestKeyboardIMECompat(t *testing.T) {
	for _, tc := range []struct {
		name, tool, mode    string
		lock, early, cancel bool
	}{
		{"doubao-hold", "voice-doubao", keyboard.Hold, false, false, false},
		{"wetype-fn", wetypeVoiceToolID, keyboard.Hold, false, false, false},
		{"wetype-hold-only", wetypeVoiceToolID, keyboard.DoubleTapLock, false, false, false},
		{"toggle-lock", "voice-doubao", keyboard.HoldOrTapLock, true, false, false},
		{"double", "voice-doubao", keyboard.DoubleTapLock, true, false, false},
		{"locked-stop", "voice-doubao", keyboard.HoldOrTapLock, true, true, false},
		{"native-committed", "voice-doubao", keyboard.HoldOrTapLock, true, true, false},
		{"unknown-editor", "voice-doubao", keyboard.HoldOrTapLock, true, true, false},
		{"short-release-after-stop", "voice-doubao", keyboard.HoldOrTapLock, false, true, false},
		{"lost-after-drain", "voice-doubao", keyboard.HoldOrTapLock, true, false, false},
		{"cancel", "voice-doubao", keyboard.HoldOrTapLock, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := imeTestTool(tc.tool)
			f := newMicFixture(t, tool)
			f.bindKeyboard(t)
			tool.directText = false
			f.liveAudio.componentStatus = audioComponentAvailable
			f.bindings = emptyInputBindings()
			f.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn, Rules: []inputBindingRule{{Trigger: "left_alt+space", Gesture: tc.mode}}}
			f.preferencesState.value.KeepDictationAudio = true
			f.clipboardWrite = func(string) error { t.Fatal("unexpected clipboard"); return nil }
			ctrl := &fakeInputSourceController{current: "ABC"}
			f.inputSource = ctrl
			f.coordinator.preflightAction = f.preflightToolAction
			keys := &routedEffectsKeySink{}
			testutil.NoError(t, f.coordinator.attachOutput(keys))
			target := doubaoAudioRouteTarget()
			if tc.tool == wetypeVoiceToolID {
				target = wetypeAudioRouteTarget()
			}
			sink := newOutputRouteFaultSink(nil, nil)
			var preset, verified int
			var peer compatAudioRouteDependencies
			route, inspector, _, owner, requests, _, _ := compatRouteTestFixtureForTarget(t, target, nil, nil, nil, nil, func(d *compatAudioRouteDependencies, i *compatRouteTestInspector) {
				d.preference = &compatPreference{}
				peer = *d
				d.systemMic = true
				d.openSink = func(audiooutput.Config) (xiaomiPreparedSink, error) { return sink, nil }
				i.input.InputDeviceUIDs = []string{compatAudioDeviceUID}
				if tc.tool == wetypeVoiceToolID {
					d.prepareSelection = func(context.Context, voicetools.Locator, *string) error { preset++; return nil }
					d.verifySelection = func(context.Context, voicetools.Locator, *string) error { verified++; return nil }
				}
			})
			route.generation = f.route.device.Generation()
			c := newLiveAudioConnection(func(context.Context) (liveAudioRoute, error) { return route, nil })
			waitHostSignal(t, c.Done())
			waitXiaomiRoute(t, c.Ready)
			f.route.compat = c
			testutil.NoError(t, f.installSystemMic(f.route))
			testutil.NoError(t, f.coordinator.step(bridge.DeviceConnected(f.route.device)))
			f.audioSession.tracePath = filepath.Join(t.TempDir(), "audio-session.log")
			f.audioSession.observeWeTypeEditor = func() recoverySelectionObserver { return &recoverySelectionObserverProbe{} }
			relay := &readyDictationRelay{done: make(chan struct{}), native: "原文", target: true}
			if tc.early && tc.name != "native-committed" {
				relay.native = ""
				relay.noCommit = tc.name != "unknown-editor"
			}
			close(relay.done)
			f.audioSession.historyPolicy = func(token bridge.SessionToken) *historyPress {
				p := f.beginHistoryPressWithObserver(token, func(context.Context, func() bool, func(string), func(string), func(bool)) {})
				if p.observed == nil || p.source.connection != c || p.direct {
					t.Fatal("wrong target")
				}
				p.relay = relay
				f.relayPress = p
				return p
			}
			var backup []int16
			f.relayTranscriber = func(_ context.Context, rate int, pcm []int16) (dictationFinal, error) {
				backup = slices.Clone(pcm)
				return dictationFinal{text: "备用", recognizer: "test", pluginID: "test"}, nil
			}
			stage := f.coordinator.stageIMECapture
			f.coordinator.stageIMECapture = func(token bridge.SessionToken) (func(), error) {
				retire, err := stage(token)
				p, ok := f.audioSession.planFor(token)
				if !ok || p.action.Spec().ActionID == "" || !f.pressTargetMatches(token, tool) || len(keys.batches) != 0 {
					t.Fatal("missing pre-key plan")
				}
				return retire, err
			}
			var remote bridge.Device
			if tc.name == "toggle-lock" {
				remote = f.connectRemote(t, 7)
				exe := filepath.Join(route.locator.InputMethodDirs[0], target.bundleName, "Contents", "MacOS", target.executableName)
				peerRoute, err := openCompatRoute(t.Context(), 7, "/tmp/libMiMacATVV.dylib", target, exe, route.locator, peer)
				testutil.NoError(t, err)
				if err := peerRoute.(*compatLiveAudioRoute).BeforeStart(t.Context()); err != nil {
					t.Fatal(err)
				}
				conn := newLiveAudioConnection(func(context.Context) (liveAudioRoute, error) { return peerRoute, nil })
				waitHostSignal(t, conn.Done())
				waitXiaomiRoute(t, conn.Ready)
				f.audioSession.connection, f.liveAudio.connection = conn, conn
			}
			defer inspector.setRunning(false)
			if f.keyboardPaused() {
				t.Fatal("unavailable")
			}
			f.keyboardEdge(t, keyboard.Down, 0)
			if tc.mode == keyboard.DoubleTapLock && tc.lock {
				f.keyboardEdge(t, keyboard.Up, 25)
				f.keyboardEdge(t, keyboard.Down, 100)
				f.keyboardEdge(t, keyboard.Up, 120)
			} else {
				f.keyboardEdge(t, keyboard.Confirm, 100)
			}
			token := f.keyboardInput.token
			if token.ID() == 0 || len(keys.batches) != 1 || len(ctrl.selectCalls) != 1 {
				t.Fatal("missing start")
			}
			if tc.tool == wetypeVoiceToolID && (preset != 1 || verified != 1) {
				t.Fatal("missing preset or verification")
			}
			if a, b := owner.counts(); remote.Generation() == 0 && (a != 0 || b != 0) {
				t.Fatal("opened radio")
			}
			inspector.setRunning(true)
			waitHostSignal(t, f.prepared)
			waitMic(t, func() bool { return !f.capture.Stats().Started.IsZero() })
			samples := markedPCM(640)
			f.feed(samples)
			runHostTask(t, f.tasks)
			select {
			case <-sink.writes:
			case <-time.After(3 * time.Second):
				t.Fatal("no gated samples", f.report.AudioError)
			}
			if tc.lock && tc.mode != keyboard.DoubleTapLock {
				f.keyboardEdge(t, keyboard.Up, 150)
			}
			if f.coordinator.core.Snapshot().Session.Locked != tc.lock {
				t.Fatal("wrong lock state")
			}
			if remote.Generation() != 0 {
				before := len(requests.snapshot())
				f.coordinator.voiceButton = "voice"
				press := voiceAudioTestPress(t, remote, 1)
				for _, kind := range []devices.EdgeKind{devices.EdgeDown, devices.EdgeUp} {
					acceptVoiceAudioEdge(t, f.coordinator, remote, press, kind)
				}
				testutil.NoError(t, f.disconnectRemote())
				testutil.NoError(t, f.liveAudio.connection.Close(t.Context()))
				testutil.NoError(t, f.releaseRemoteAudio(f.audioSession))
				f.connectRemote(t, 8)
				if len(requests.snapshot()) != before || !f.desktopAllowed(f.desktopPress) || f.coordinator.core.Snapshot().Session.Token != token {
					t.Fatal("peer took target")
				}
			}
			checkEdges := func(releases int) {
				t.Helper()
				data, err := os.ReadFile(f.audioSession.tracePath)
				testutil.NoError(t, err)
				log := string(data)
				policy := "release_after_drain"
				if f.route.action.Spec().Trigger == bridge.ActionTap {
					policy = "toggle"
				}
				if strings.Count(log, " event=press ") != 1 || strings.Count(log, " event=release ") != releases || strings.Count(log, " input_device=keyboard end_policy="+policy+"\n") != 1+releases {
					t.Fatalf("wrong keyboard edge receipts %q", log)
				}
			}
			if tc.cancel {
				f.keyboardEdge(t, keyboard.Escape, 200)
				checkEdges(0)
				if len(keys.batches) != 1 || !f.toggleRecoveryNeeded() || f.keyboardInput.token.ID() != 0 {
					t.Fatal("unsafe cancellation")
				}
				return
			}
			if tc.early {
				inspector.setRunning(false)
				runHostTask(t, f.tasks)
				state := f.coordinator.core.Snapshot().Session
				if state.Token != token || (state.Phase == bridge.PhaseDraining) != tc.lock || !state.ReceiverStopped {
					t.Fatalf("early stop %+v", state)
				}
				if !tc.lock {
					tail := markedPCM(160)
					f.feed(tail)
					samples = append(samples, tail...)
					f.keyboardEdge(t, keyboard.Up, 200)
				}
			} else if tc.lock {
				f.keyboardEdge(t, keyboard.Down, 410)
			} else {
				f.keyboardEdge(t, keyboard.Up, 200)
			}
			if f.coordinator.core.Snapshot().Session.Phase != bridge.PhaseDraining {
				t.Fatal("missing drain")
			}
			checkEdges(1)
			if tc.name == "lost-after-drain" {
				waitMic(t, func() bool { return len(f.tasks) > 0 })
				inspector.setRunning(false)
				runHostTask(t, f.tasks)
				if len(keys.batches) != 1 || !f.toggleRecoveryNeeded() || f.keyboardInput.token.ID() != 0 {
					t.Fatal("blind toggle after receiver disappeared")
				}
				return
			}
			runHostTask(t, f.tasks)
			inspector.setRunning(false)
			if f.keyboardInput.token.ID() != 0 || f.keyboardInput.selection.tool != "" || len(f.coordinator.core.Snapshot().PressedButtons) != 0 {
				t.Fatal("retained physical slot")
			}
			runHostTask(t, f.tasks)
			want := "原文"
			if tc.name == "native-committed" {
				if len(backup) != 0 || len(relay.writes) != 0 || len(keys.batches) != 1 {
					t.Fatal("native commit replayed")
				}
			} else if tc.name == "unknown-editor" {
				want = "备用"
				if len(relay.writes) != 0 || f.uninsertedDictation != want {
					t.Fatal("unknown editor must leave manual recovery")
				}
			} else if tc.early {
				want = "备用"
				if !slices.Equal(backup, samples) || !slices.Equal(relay.writes, []string{want}) || len(keys.batches) != 1 || !f.toggleRecoveryNeeded() {
					t.Fatalf("backup %d/%d writes %v batches %d recovery %v", len(backup), len(samples), relay.writes, len(keys.batches), f.toggleRecoveryNeeded())
				}
			} else if len(keys.batches) != 2 || len(relay.writes) != 0 || len(backup) != 0 {
				t.Fatal("duplicate commit or missing end")
			}
			if relay.calls != 1 {
				t.Fatal("settlement count", relay.calls)
			}
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			for historyJobCountForTest(f.historyJobs) > 0 {
				runHistoryJobForTest(t, f.historyJobs, store)
			}
			records, err := store.List()
			if err != nil || len(records) != 1 || records[0].Transcript != want || !records[0].HasAudio() {
				t.Fatalf("history %+v %v", records, err)
			}
		})
	}
}

func TestKeyboardIMECompatSharedPreference(t *testing.T) {
	for _, remoteFirst := range []bool{true, false} {
		pref := &compatPreference{}
		var deps compatAudioRouteDependencies
		saved := "physical"
		target := doubaoAudioRouteTarget()
		remote, _, _, _, requests, _, _ := compatRouteTestFixtureForTarget(t, target, &saved, nil, nil, nil, func(d *compatAudioRouteDependencies, i *compatRouteTestInspector) { d.preference = pref; deps = *d })
		testutil.NoError(t, remote.BeforeStart(t.Context()))
		deps.systemMic = true
		deps.readSelection = func(context.Context, voicetools.Locator) (compatAudioSelection, error) {
			if pref.users != 1 || !remote.closed {
				t.Fatal("second snapshot")
			}
			return compatAudioSelection{preferredUID: &saved}, nil
		}
		exe := filepath.Join(remote.locator.InputMethodDirs[0], target.bundleName, "Contents", "MacOS", target.executableName)
		mic, err := openCompatRoute(t.Context(), 11, "", target, exe, remote.locator, deps)
		testutil.NoError(t, err)
		first, last := liveAudioRoute(remote), mic
		if !remoteFirst {
			first, last = last, first
		}
		testutil.NoError(t, first.Close(t.Context()))
		if len(requests.snapshot()) != 1 || pref.users != 1 {
			t.Fatal("premature restore")
		}
		testutil.NoError(t, last.Close(t.Context()))
		if got := requests.snapshot(); len(got) != 2 || *got[1] != saved || pref.users != 0 {
			t.Fatal("missing original preference")
		}
	}
}

func TestKeyboardIMEStandaloneLifecycle(t *testing.T) {
	tool := imeTestTool("voice-doubao")
	f := newMicFixture(t, tool)
	f.bindKeyboard(t)
	tool.directText = false
	f.bindings = emptyInputBindings()
	f.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn, Rules: []inputBindingRule{{Trigger: "left_alt+space", Gesture: keyboard.Hold}}}
	f.liveAudio.componentStatus = audioComponentAvailable
	pref := f.compatPreferenceFor(tool.id)
	route, _, _, _, requests, _, _ := compatRouteTestFixtureForTarget(t, doubaoAudioRouteTarget(), nil, nil, nil, nil, func(d *compatAudioRouteDependencies, i *compatRouteTestInspector) {
		d.systemMic = true
		d.preference = pref
	})
	route.generation = f.route.device.Generation()
	tool.audioRouteFactory = func(_ context.Context, cfg audioRouteConfig) (liveAudioRoute, error) {
		if !cfg.systemMic || cfg.preference != pref || cfg.Generation != route.generation {
			t.Error("invalid keyboard receiver configuration")
		}
		return route, nil
	}
	testutil.NoError(t, f.plugins.Close())
	f.coordinator = newDeviceCoordinator()
	f.coordinator.afterStep = f.settleKeyboard
	stub := func() (pluginrt.StopFunc, error) { return func() error { return nil }, nil }
	runtime, err := pluginrt.New(
		pluginrt.Manifest{ID: corePlugin, Start: stub}, pluginrt.Manifest{ID: audioOutputPlugin, Start: stub},
		pluginrt.Manifest{ID: outputPlugin, Start: func() (pluginrt.StopFunc, error) {
			return f.coordinator.detachOutput, f.coordinator.attachOutput(&routedEffectsKeySink{})
		}},
		pluginrt.Manifest{ID: keyboard.ProfileID, Start: func() (pluginrt.StopFunc, error) {
			f.keyboardInput.listener = &keyboard.Listener{}
			f.syncKeyboardGate()
			return func() error { f.keyboardInput.listener = nil; f.syncKeyboardIME(); return nil }, nil
		}}, f.audioSessionManifest())
	testutil.NoError(t, err)
	f.plugins = runtime
	testutil.NoError(t, f.plugins.Enable(keyboard.ProfileID))
	if f.liveAudio.system == nil || !f.plugins.Active(outputPlugin) || f.coordinator.sink == nil || f.audioSession == nil {
		t.Fatal("keyboard did not arm output independently")
	}
	conn := f.liveAudio.system.compat
	waitHostSignal(t, conn.Done())
	waitXiaomiRoute(t, conn.Ready)
	if f.keyboardPaused() || f.capture != nil || len(requests.snapshot()) != 0 {
		t.Fatal("receiver prewarm started an input")
	}
	action, err := f.keyboardIMEAction()
	testutil.NoError(t, err)
	tool.snapshot.Actions = append(tool.snapshot.Actions, voicetools.Action{ID: "other", Candidates: []voicetools.Candidate{{Shortcut: "LeftOption"}}})
	if f.validateKeyboardAction(action) == nil || !f.keyboardPaused() {
		t.Fatal("new non-control conflict bypassed recheck")
	}
	testutil.NoError(t, f.plugins.Disable(keyboard.ProfileID))
	waitHostSignal(t, conn.Closed())
	for f.liveAudio.system != nil {
		runHostTask(t, f.tasks)
	}
	if pref.users != 0 || f.liveAudio.micRetiring {
		t.Fatal("retained preference after keyboard disable")
	}
}
