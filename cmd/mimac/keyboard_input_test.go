// [INPUT] Synthetic keyboard edges and an isolated host.
// [OUTPUT] Binding reload, conflict advice, cross-device admission and cancellation at the device boundary.
// [POS] No native listener or microphone.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func (f *micFixture) keyboardEdge(t *testing.T, kind keyboard.Kind, ms int) {
	t.Helper()
	testutil.NoError(t, f.handleKeyboard(keyboard.Event{Kind: kind, At: time.Unix(1, 0).Add(time.Duration(ms) * time.Millisecond)}))
}

func (f *micFixture) bindKeyboard(t *testing.T) {
	t.Helper()
	device, err := bridge.NewDevice(keyboard.ProfileID, 11)
	testutil.NoError(t, err)
	f.route.device = device
	f.press = voiceAudioTestPress(t, device, 1)
	f.keyboardInput = keyboardInput{device: device, source: f.route.source, uid: f.route.source, gesture: keyboard.Gesture{Mode: keyboard.HoldOrTapLock}}
}

func TestKeyboardNoImplicitActivation(t *testing.T) {
	s := &shell{}
	testutil.NoError(t, s.setupPluginsWith(nil))
	defer s.plugins.Close()
	if s.keyboardSettings().Intent != inputIntentOff || s.keyboardSettings().KeycapStyle != "lowprofile" || s.keyboardSettings().Source != "auto" || s.plugins.Active(keyboard.ProfileID) {
		t.Fatal("unexpected keyboard defaults")
	}
	s.bindings = emptyInputBindings()
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.mappingLoadFailed = true
	if s.keyboardSettings().Intent != inputIntentOff {
		t.Fatal("untrusted activation")
	}
}

func TestKeyboardPermissionActionsAreExplicit(t *testing.T) {
	requests := 0
	for _, access := range []permissionGuideAccess{permissionGuideGranted, permissionGuideRestricted, permissionGuideDenied, permissionGuideNotDetermined} {
		runPermissionGuideGrant(permissionGuideMicrophone, access, func(permissionGuideID) { requests++ }, func() permissionGuideAccess { return access }, func(permissionGuideID) {})
	}
	if requests != 1 {
		t.Fatalf("unexpected microphone requests %d", requests)
	}
	if permissionGuideAllowsAppDrag(permissionGuideMicrophone) {
		t.Fatal("microphone authorization must use its explicit action, not application drag")
	}
}
func TestKeyboardBindingRoundTripAndBadFile(t *testing.T) {
	s := &shell{}
	s.inputBindingsPath = t.TempDir() + "/input-bindings.json"
	s.bindings = emptyInputBindings()
	k := s.keyboardSettings()
	k.KeycapStyle = "pbt"
	k.Source = "hardware UID"
	k.Trigger = "left_alt+space"
	k.Gesture = keyboard.DoubleTapLock
	k.Intent = inputIntentOn
	testutil.NoError(t, s.saveKeyboardSettings(k))
	v, err := readInputBindings(s.inputBindingsPath)
	testutil.NoError(t, err)
	s.bindings = v
	if got := s.keyboardSettings(); got != k {
		t.Fatalf("got %+v", got)
	}
	for _, change := range []func(*keyboardSettings){
		func(k *keyboardSettings) { k.Trigger = "61" },
		func(k *keyboardSettings) { k.Gesture = "press" },
		func(k *keyboardSettings) { k.KeycapStyle = "unknown" },
		func(k *keyboardSettings) { k.Source = " " },
	} {
		broken := k
		change(&broken)
		if err := s.saveKeyboardSettings(broken); err == nil {
			t.Fatal("accepted bad binding")
		}
	}
	v, err = readInputBindings(s.inputBindingsPath)
	testutil.NoError(t, err)
	if v.Revision != 1 || s.keyboardSettings() != k {
		t.Fatal("invalid edit corrupted settings")
	}
}

func TestKeyboardCandidateCannotDisplaceRemoteOrReuseItsBinding(t *testing.T) {
	s := &shell{}
	testutil.NoError(t, s.setupPluginsWith(nil))
	defer s.plugins.Close()
	d := s.coordinator
	order := []string{}
	d.audio = &routedEffectsAudioSink{order: &order}
	remote, err := bridge.NewDevice("remote", 1)
	testutil.NoError(t, err)
	kb, err := bridge.NewDevice(keyboard.ProfileID, 1)
	testutil.NoError(t, err)
	s.keyboardInput = keyboardInput{device: kb, uid: "pinned", gesture: keyboard.Gesture{Mode: keyboard.HoldOrTapLock}}
	for _, e := range []bridge.Event{bridge.DeviceConnected(remote), bridge.DeviceConnected(kb), bridge.RouteAvailable(true), bridge.VoiceBeganWithBinding(voiceAudioTestPress(t, remote, 1), bridge.NewAudioBinding())} {
		testutil.NoError(t, d.step(e))
	}
	token := d.core.Snapshot().Session.Token
	testutil.NoError(t, d.step(bridge.SourcePrepared(token, "remote-source")))
	now := time.Now()
	for i, kind := range []keyboard.Kind{keyboard.Down, keyboard.Up, keyboard.Escape, keyboard.Reset} {
		err := s.handleKeyboard(keyboard.Event{Kind: kind, At: now.Add(time.Duration(i) * time.Millisecond)})
		if (err != nil) != (kind == keyboard.Up) {
			t.Fatalf("edge %d error %v", kind, err)
		}
	}
	testutil.NoError(t, d.step(bridge.DeviceDisconnected(kb)))
	if st := d.core.Snapshot(); st.Session.Token != token || st.Session.Phase != bridge.PhaseCapturing || st.HasDeferredVoice || len(order) != 2 {
		t.Fatalf("keyboard displaced remote: %+v", st)
	}
}

func TestKeyboardPermissionReadbackTracksRequestedCapability(t *testing.T) {
	s := &shell{}
	s.permissionGuideNativeRequest = permissionGuideMicrophone
	s.finishPermissionGuideNativeRequest(permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideBluetooth, access: permissionGuideNotDetermined},
		{id: permissionGuideMicrophone, access: permissionGuideGranted},
	}})
	if s.permissionGuideNativeRequest != 0 {
		t.Fatal("unrelated capability retained microphone request")
	}
}

func TestKeyboardHotReload(t *testing.T) {
	s := &shell{}
	s.inputBindingsPath = t.TempDir() + "/input-bindings.json"
	s.bindings = emptyInputBindings()
	s.coordinator = newDeviceCoordinator()
	s.currentVoiceTool = "direct"
	s.tools = []*voiceTool{{id: "direct", directText: true, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}}
	s.remoteState.readPermissions = func() permissionGuideSnapshot {
		return permissionGuideSnapshot{rows: []permissionGuideRow{
			{id: permissionGuideInput, access: permissionGuideGranted},
			{id: permissionGuidePostEvent, access: permissionGuideGranted},
			{id: permissionGuideMicrophone, access: permissionGuideGranted},
		}}
	}
	devices := []sysmic.Device{{UID: "desk", Transport: "usb", Channels: 1}, {UID: "headset", Transport: "bluetooth", Channels: 1}}
	var triggers []string
	var pending []func()
	r, err := pluginrt.New(pluginrt.Manifest{ID: keyboard.ProfileID, Start: func() (pluginrt.StopFunc, error) {
		return s.connectKeyboard(s.keyboardSettings(), func(trigger string, _ func(keyboard.Event), _ func(), paused bool) (*keyboard.Listener, error) {
			triggers = append(triggers, trigger)
			if paused != (s.editButton != "" || s.currentVoiceTool == "direct" || s.audioQuitPending) {
				t.Error("trigger suppression does not match capability")
			}
			return &keyboard.Listener{}, nil
		}, func(apply func([]sysmic.Device, error)) { pending = append(pending, func() { apply(devices, nil) }) })
	}})
	testutil.NoError(t, err)
	s.plugins = r
	defer r.Close()
	k := s.keyboardSettings()
	k.Intent = inputIntentOn
	testutil.NoError(t, s.saveKeyboardSettings(k))
	pending[0]()
	if _, ready, _ := s.keyboardDeviceStatus(); ready {
		t.Error("unsupported direct tool reported ready")
	}
	s.tools[0].id = localASRToolID
	s.currentVoiceTool = localASRToolID
	for i, change := range []func(){
		func() { k.Gesture = keyboard.HoldOrTapLock },
		func() { k.Gesture = keyboard.DoubleTapLock },
		func() { s.editButton = keyboardTriggerRecorder; k.Trigger = "right_meta" },
		func() { s.endShortcutRecording(); k.Source = "headset" },
		func() { k.Source = "auto" },
	} {
		change()
		testutil.NoError(t, s.saveKeyboardSettings(k))
		want := "desk"
		if k.Source != "auto" {
			want = k.Source
		}
		if len(triggers) != i+2 || triggers[i+1] != k.Trigger || s.keyboardInput.gesture.Mode != k.Gesture || s.keyboardInput.uid != want {
			t.Fatalf("step %d: %q %q %q", i, triggers, s.keyboardInput.gesture.Mode, s.keyboardInput.uid)
		}
		pending[i]()
		if s.keyboardInput.uid != want {
			t.Fatal("stale inventory")
		}
		if label, ready, _ := s.keyboardDeviceStatus(); !ready {
			t.Fatal(label)
		}
	}
	pending[len(pending)-1]()
	k.KeycapStyle = "pbt"
	testutil.NoError(t, s.saveKeyboardSettings(k))
	if len(triggers) != 6 {
		t.Fatal("style restarted listener")
	}
}

func TestKeyboardConcreteChoicesAndGate(t *testing.T) {
	cloud := &voiceTool{id: openAISpeechToolID, active: true, directText: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	apple := &voiceTool{id: appleSpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	local := &voiceTool{id: localASRToolID, active: true, directText: true, snapshot: voicetools.Snapshot{State: voicetools.Ready, Models: []voicetools.ModelChoice{{ID: "ready", Ready: true}}}}
	hex := &voiceTool{id: hexStreamToolID, active: true, directText: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{tools: []*voiceTool{cloud, apple, local, hex}, currentVoiceTool: apple.id}
	if s.keyboardPaused() {
		t.Error("ready Apple recognition paused")
	}
	for _, p := range speechProviders {
		cloud.cloud.provider = p
		s.currentVoiceTool = cloud.id
		if s.keyboardPaused() {
			t.Errorf("ready %s paused", p.key)
		}
		cloud.busy = true
		if !s.keyboardPaused() {
			t.Errorf("busy %s swallowed trigger", p.key)
		}
		cloud.busy = false
	}
	s.currentVoiceTool = hex.id
	if s.keyboardPaused() {
		t.Error("ready Hex paused")
	}
	hex.snapshot.State = voicetools.ConfigMissing
	for _, id := range []string{"", hex.id, cloud.id, apple.id} {
		cloud.cloud.provider = speechProvider{}
		apple.snapshot.State = voicetools.ConfigMissing
		s.currentVoiceTool = id
		if !s.keyboardPaused() {
			t.Errorf("unavailable %q swallowed trigger", id)
		}
	}
	apple.snapshot.State = voicetools.Ready
	s.currentVoiceTool = local.id
	if s.keyboardPaused() {
		t.Error("ready local model paused")
	}
	s.audioQuitPending = true
	if !s.keyboardPaused() {
		t.Fatal("quit swallowed trigger")
	}
}

func TestKeyboardMappingAllDirectChoices(t *testing.T) {
	s := mappingTestShell(t)
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.viewMappingDevice(keyboard.ProfileID)
	s.tools = builtInVoiceTools()
	for _, tool := range s.tools {
		tool.active = true
		tool.snapshot.State = voicetools.Ready
	}
	local := s.voiceToolByID(localASRToolID)
	local.snapshot.Models = []voicetools.ModelChoice{{ID: "ready", Name: "已安装模型", Ready: true, Imported: true}, {ID: "pending", Name: "未安装模型"}}
	s.currentVoiceTool = appleSpeechToolID
	s.cloudDisplay = &cloudSpeechDisplay{}
	s.cloudProviderLabels = make(map[string]speechModelLabels)
	var want []string
	for _, p := range speechProviders {
		selection := cloudSpeechSelection{provider: p}
		selection.seed.ResourceID = "volc.seedasr.sauc.concurrent"
		selection.batch.Model = p.model
		if p == customProvider {
			selection.batch.Model = "configured"
		}
		labels := selection.modelLabels()
		s.cloudProviderLabels[p.key] = labels
		s.cloudSpeechConfiguredChoices = append(s.cloudSpeechConfiguredChoices, p)
		want = append(want, labels.sourced)
	}
	want = append(want, localASRChoiceLabel(local, local.snapshot.Models[0]), s.selectedVoiceTool().name, s.voiceToolByID(hexStreamToolID).name, s.voiceToolByID("voice-doubao").name, s.voiceToolByID(wetypeVoiceToolID).name)
	a := appAppearance(false, 0)
	view := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(&a.theme)
		settingsContentInsets(ui.Box(c).Fill()).Children(func() { s.mappingSettings(c, a) })
	}, 716, 660)
	view.Frame()
	testutil.NoError(t, view.Click("选择语音工具"))
	if got := view.Menu(); !slices.Equal(got, want) {
		t.Fatalf("menu=%q want=%q", got, want)
	}
	t.Logf("keyboard menu %q", view.Menu())
}

func TestKeyboardConflictReadsAllActions(t *testing.T) {
	snap := voicetools.Snapshot{State: voicetools.Ready, AppPath: "installed", Actions: []voicetools.Action{{Saved: &voicetools.SavedShortcut{Codes: []uint16{54}}}, {Saved: &voicetools.SavedShortcut{Codes: []uint16{61}}}}}
	readers := []shortcutReader{{shortcutOverlap{"ime", "输入法"}, func(context.Context, voicetools.Locator) voicetools.Snapshot { return snap }}}
	discover := func() shortcutOverlap {
		return keyboardConflict(t.Context(), voicetools.Locator{}, "right_alt", readers)
	}
	s := &shell{bindings: emptyInputBindings(), currentVoiceTool: "local"}
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.conflicts = keyboardConflictState{trigger: "right_alt", overlap: discover(), checked: time.Now()}
	hint := s.keyboardConflictMessage
	base := "输入法的语音快捷键与" + keyboard.Label("right_alt", runtime.GOOS) + "重叠，建议更换触发键"
	if got := hint(); got != base+"或在输入法中关闭该快捷键" {
		t.Errorf("non-target conflict %q", got)
	}
	s.currentVoiceTool = "ime"
	if got := hint(); got != base {
		t.Errorf("selected conflict %q", got)
	}
	s.currentVoiceTool = "other-ime"
	if got := hint(); got != base+"或在输入法中关闭该快捷键" {
		t.Errorf("switched conflict %q", got)
	}
	s.currentVoiceTool = "ime"
	tool := &voiceTool{id: "ime", name: "输入法", snapshot: snap}
	if got := s.keyboardIMEBlocked(tool); got != base {
		t.Errorf("selected admission conflict %q", got)
	}
	snap.State = voicetools.Ambiguous
	if discover() != (shortcutOverlap{}) {
		t.Fatal("ambiguous install")
	}
	snap.State = voicetools.Ready
	snap.Actions[1].Disabled = true
	if discover() != (shortcutOverlap{}) {
		t.Fatal("disabled action")
	}
}

func TestKeyboardWorkspacePermissionRouting(t *testing.T) {
	for _, tc := range []struct {
		name       string
		input, mic permissionGuideAccess
		isolated   bool
		guide      permissionGuideID
		prompt     bool
	}{
		{"microphone", permissionGuideGranted, permissionGuideNotDetermined, false, 0, true},
		{"granted on return", permissionGuideGranted, permissionGuideNotDetermined, false, 0, true},
		{"first missing", permissionGuideDenied, permissionGuideNotDetermined, false, permissionGuideInput, false},
		{"denied", permissionGuideGranted, permissionGuideDenied, false, permissionGuideMicrophone, false},
		{"isolated", permissionGuideGranted, permissionGuideNotDetermined, true, 0, false},
		{"restricted", permissionGuideGranted, permissionGuideRestricted, false, permissionGuideMicrophone, false},
		{"unknown", permissionGuideGranted, permissionGuideUnknown, false, permissionGuideMicrophone, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{isolatedDevelopment: tc.isolated}
			s.bindings = emptyInputBindings()
			s.inputBindingsPath = t.TempDir() + "/input-bindings.json"
			s.keyboardAccess = permissionGuideSnapshot{rows: []permissionGuideRow{{id: permissionGuideBluetooth, access: permissionGuideDenied}, {id: permissionGuideInput, access: tc.input}, {id: permissionGuidePostEvent, access: permissionGuideGranted}, {id: permissionGuideMicrophone, access: tc.mic}}}
			reads := 0
			s.remoteState.readPermissions = func() permissionGuideSnapshot { reads++; return s.keyboardAccess }
			var done func()
			var shown permissionGuideID
			set := func(on bool) {
				testutil.NoError(t, s.setWorkspaceKeyboard(on, func(cb func()) {
					if done != nil {
						t.Fatal("duplicate request")
					}
					done = cb
				}, func(id permissionGuideID, entry permissionGuideEntry) {
					if entry != permissionGuideOverview || shown != 0 {
						t.Fatal("unexpected guide")
					}
					shown = id
				}))
			}
			testutil.NoError(t, s.setKeyboardEnabled(true))
			set(true)
			k := s.keyboardSettings()
			k.KeycapStyle = "pbt"
			testutil.NoError(t, s.saveKeyboardSettings(k))
			set(false)
			if done != nil || shown != 0 {
				t.Fatal("implicit prompt")
			}
			set(true)
			set(true)
			if (done != nil) != tc.prompt || shown != tc.guide {
				t.Fatalf("request=%t guide=%d", done != nil, shown)
			}
			if tc.name == "granted on return" {
				s.keyboardAccess.rows[3].access = permissionGuideGranted
				before := reads
				done()
				if before == reads || s.keyboardSettings().Intent != inputIntentOn {
					t.Fatal("missing permission readback")
				}
			} else if done != nil {
				set(false)
				before := reads
				done()
				if s.keyboardSettings().Intent != inputIntentOff || before != reads {
					t.Fatal("late callback resumed disabled keyboard")
				}
			}
		})
	}
}

func TestKeyboardDictationSourceOwnership(t *testing.T) {
	token := voicePromptTestToken(t, keyboard.ProfileID, 5)
	m := &systemMicRoute{device: token.Device(), identity: recognitionIdentity{tool: localASRToolID, routeEpoch: 2}}
	h := &audioSessionHost{system: m, toolID: localASRToolID}
	s := &shell{audioSession: h, currentVoiceTool: localASRToolID}
	s.liveAudio.system, s.liveAudio.toolID = m, localASRToolID
	s.keyboardInput.device, s.keyboardInput.token = m.device, token
	p := &historyPress{host: h, token: token, toolID: localASRToolID, source: pressSource{system: m, owner: m.device, identity: m.identity}}
	remote := voicePromptTestToken(t, "remote", 17).Device()
	h.owner, h.connection = remote, &liveAudioConnection{}
	s.liveAudio.epoch++
	if !s.desktopAllowed(p) {
		t.Fatal("unrelated reconnect revoked keyboard")
	}
	other := *m
	h.system = &other
	if s.pressSourceCurrent(p) {
		t.Fatal("same generation replacement")
	}
	h.system = m
	s.keyboardInput.device = voicePromptTestToken(t, keyboard.ProfileID, 6).Device()
	if s.pressSourceCurrent(p) {
		t.Fatal("new keyboard generation")
	}
	s.keyboardInput.device, s.keyboardInput.token = m.device, bridge.SessionToken{}
	if s.desktopAllowed(p) || !p.revoked.Load() {
		t.Fatal("disconnected keyboard")
	}
	s.keyboardInput.token = token
	if s.desktopAllowed(p) {
		t.Fatal("revocation reversed")
	}
}

func TestKeyboardOnboardingDoesNotChangeRemoteSelection(t *testing.T) {
	s := &shell{currentVoiceTool: "remote-only", isolatedDevelopment: true}
	s.onboarding.step = onboardingStepVoice
	s.bindings = emptyInputBindings()
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	local := &voiceTool{id: localASRToolID}
	local.snapshot.Models = []voicetools.ModelChoice{{ID: "local", Name: "已安装模型", Imported: true, Ready: true}, {ID: "missing", Name: "未安装模型", Imported: true}}
	s.tools = builtInVoiceTools()
	s.voiceToolByID(localASRToolID).snapshot = local.snapshot
	s.cloudDisplay = &cloudSpeechDisplay{provider: openAIProvider}
	s.cloudSpeechConfiguredChoices = []speechProvider{seedProvider}
	labels := seedSpeechResources[0].modelLabels()
	s.cloudProviderLabels = map[string]speechModelLabels{seedProvider.key: labels}
	primeOnboardingTestSymbols(s, nil)
	v := ui.NewTester(s.onboardingView, 900, 660)
	v.Frame()
	if !v.HasText(onboardingStepSubheading(onboardingStepVoice)) || v.HasText("已安装模型") || v.HasText(labels.compact) || s.currentVoiceTool != "remote-only" {
		t.Error("keyboard setup changed the shared selection or exposed plugin-only models")
	}
	for _, label := range []string{"Qwen3-ASR 0.6B", "Qwen3-ASR 1.7B", "更多语音工具…", "继续"} {
		if r, ok := v.Find(label); !ok || r.Y+r.H > 660 {
			t.Errorf("missing or clipped %q", label)
		}
	}
}

func TestKeyboardPermissionOverviewDoesNotRouteUnknownOrRestricted(t *testing.T) {
	for _, access := range []permissionGuideAccess{permissionGuideUnknown, permissionGuideRestricted} {
		s := permissionGuideState{snapshot: permissionGuideSnapshot{actionsEnabled: true, rows: []permissionGuideRow{
			{id: permissionGuideInput, access: access}, {id: permissionGuidePostEvent, access: permissionGuideDenied},
		}}}
		fail := func(id permissionGuideID) { t.Errorf("overview with access %v routed to %v", access, id) }
		s.runPermissionGuidePresentation(permissionGuideInput, permissionGuideOverview, true, fail, fail)
	}
}

func TestKeyboardOtherSourceCannotAuthorizeRemote(t *testing.T) {
	token := voicePromptTestToken(t, "remote", 4)
	route := &systemMicRoute{device: voicePromptTestToken(t, keyboard.ProfileID, 7).Device()}
	h := &audioSessionHost{system: route, owner: token.Device(), toolID: localASRToolID, connection: &liveAudioConnection{}}
	s := &shell{audioSession: h, currentVoiceTool: localASRToolID}
	s.liveAudio.toolID, s.liveAudio.owner, s.liveAudio.generation = h.toolID, h.owner, h.owner.Generation()
	s.liveAudio.connection, s.liveAudio.system = h.connection, route
	p := &historyPress{host: h, toolID: h.toolID, token: token, source: pressSource{owner: h.owner, connection: h.connection}}
	if !s.pressSourceCurrent(p) {
		t.Fatal("current remote rejected")
	}
	s.liveAudio.generation++
	if s.pressSourceCurrent(p) {
		t.Fatal("stale generation")
	}
	s.liveAudio.generation--
	h.connection = &liveAudioConnection{}
	if s.pressSourceCurrent(p) {
		t.Fatal("replacement connection")
	}
	h.connection = p.source.connection
	h.identity.routeEpoch++
	if s.pressSourceCurrent(p) {
		t.Fatal("replacement engine")
	}
}

func TestKeyboardStaleFinalCannotWriteNewTarget(t *testing.T) {
	token := voicePromptTestToken(t, keyboard.ProfileID, 5)
	m := &systemMicRoute{device: token.Device(), identity: recognitionIdentity{tool: appleSpeechToolID}}
	h := &audioSessionHost{system: m, toolID: appleSpeechToolID}
	s := &shell{audioSession: h, currentVoiceTool: appleSpeechToolID}
	s.liveAudio.system, s.liveAudio.toolID = m, h.toolID
	s.keyboardInput.device, s.keyboardInput.token = m.device, token
	s.desktopPress = &historyPress{host: h, token: token, toolID: h.toolID, source: pressSource{system: m, owner: m.device, identity: m.identity}}
	var calls int
	deliver := s.finalTranscriptDelivery(func(bridge.SessionToken, string, directFinalOptions) (bool, error) { calls++; return true, nil })
	for _, old := range []bridge.SessionToken{voicePromptTestToken(t, keyboard.ProfileID, 4), voicePromptTestToken(t, "remote", 5)} {
		if ok, err := deliver(old, "stale"); ok || err != context.Canceled || calls != 0 || s.voiceRouteMatches(old) {
			t.Fatal("stale callback reached current target")
		}
	}
	if ok, err := deliver(token, "current"); !ok || err != nil || calls != 1 || !s.voiceRouteMatches(token) {
		t.Fatal("current callback rejected")
	}
}

func TestKeyboardIMEConflictCandidates(t *testing.T) {
	a := voicetools.Action{Candidates: []voicetools.Candidate{{Shortcut: "LeftCommand", Raw: "a", Supported: true}, {Shortcut: "Fn", Raw: "b", Supported: true}}}
	for _, k := range []string{"meta+c", "fn", "left_meta"} {
		if !shortcutOverlaps(k, a) {
			t.Error("missed", k)
		}
	}
	if shortcutOverlaps("right_meta", a) {
		t.Fatal("opposite side")
	}
}

func TestKeyboardToggleRecoveryIdleHost(t *testing.T) {
	s := uncertainToggleShell(t)
	s.audioSession = &audioSessionHost{system: &systemMicRoute{}}
	if _, ok := s.captureToggleRecovery(); !ok {
		t.Fatal("idle keyboard host blocks recovery")
	}
}

func TestKeyboardIMESwitchIdleHost(t *testing.T) {
	s := &shell{audioSession: &audioSessionHost{system: &systemMicRoute{}}}
	if s.inputSourceTransitionBusy(&voiceTool{id: "voice-doubao", requiredInputSource: func(string) (string, bool) { return "test", true }}) {
		t.Fatal("idle keyboard host blocks input source")
	}
}

func TestRemoteRetainsSessionAcrossKeyboardHold(t *testing.T) {
	for _, phase := range []string{"starting", "capturing", "draining"} {
		t.Run(phase, func(t *testing.T) {
			s := &shell{}
			testutil.NoError(t, s.setupPluginsWith(nil))
			defer s.plugins.Close()
			d := s.coordinator
			order := []string{}
			d.audio = &routedEffectsAudioSink{order: &order}
			remote, err := bridge.NewDevice("remote", 1)
			testutil.NoError(t, err)
			kb, err := bridge.NewDevice(keyboard.ProfileID, 1)
			testutil.NoError(t, err)
			s.keyboardInput = keyboardInput{device: kb, uid: "pinned", gesture: keyboard.Gesture{Mode: keyboard.Hold}}
			press := voiceAudioTestPress(t, remote, 1)
			for _, e := range []bridge.Event{bridge.DeviceConnected(remote), bridge.DeviceConnected(kb), bridge.RouteAvailable(true), bridge.VoiceBeganWithBinding(press, bridge.NewAudioBinding())} {
				testutil.NoError(t, d.step(e))
			}
			token := d.core.Snapshot().Session.Token
			if phase != "starting" {
				testutil.NoError(t, d.step(bridge.SourcePrepared(token, "remote-source")))
			}
			if phase == "draining" {
				testutil.NoError(t, d.step(bridge.VoiceEnded(press)))
			}
			before := d.core.Snapshot()
			if !before.HasSession || !s.keyboardPaused() {
				t.Fatal("remote must own prior session and pause keyboard")
			}
			n := len(order)
			now := time.Unix(1, 0)
			for i, kind := range []keyboard.Kind{keyboard.Down, keyboard.Confirm, keyboard.Up, keyboard.Escape, keyboard.Reset} {
				err = s.handleKeyboard(keyboard.Event{Kind: kind, At: now.Add(time.Duration(i) * keyboard.HoldDelay)})
				if (kind == keyboard.Confirm && !errors.Is(err, errAudioSessionResourcesNotReady)) || (kind != keyboard.Confirm && err != nil) {
					t.Fatalf("event=%v err=%v", kind, err)
				}
				after := d.core.Snapshot()
				if !after.HasSession || after.Session.Token != token || after.Session.Phase != before.Session.Phase || after.HasDeferredVoice || after.HasPending || len(order) != n {
					t.Fatalf("event=%v displaced remote phase=%v", kind, before.Session.Phase)
				}
			}
		})
	}
}
