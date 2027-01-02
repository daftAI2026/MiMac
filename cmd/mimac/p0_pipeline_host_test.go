// [INPUT] Synthetic device edges, PCM and a controlled final-focus transaction.
// [OUTPUT] Same-token caption, persisted history and delivery assertions.
// [POS] Full host dispatch regression, without taking the user's desktop.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/vocabulary"
)

func p0Vocabulary(t *testing.T, enabled bool) *vocabularyHost {
	t.Helper()
	h := &vocabularyHost{dir: filepath.Join(t.TempDir(), "app"), anchor: speechTestSecrets{}}
	doc, err := h.snapshot()
	testutil.NoError(t, err)
	if h.current.Load() != nil {
		t.Fatal("fresh vocabulary is active")
	}
	if enabled {
		doc.Enabled = true
		doc.Entries = []vocabulary.Entry{
			{ID: "runtime", Scope: vocabulary.Global, Term: "Node.js", Aliases: []string{"node js"}, Replace: vocabulary.Exact, Enabled: true, Hint: true, Cloud: []string{"openai", "doubao"}},
			{ID: "advice", Scope: vocabulary.Global, Term: "CloudCode", Aliases: []string{"Cloud Code"}, Replace: vocabulary.Suggest, Enabled: true},
			{ID: "protected", Scope: vocabulary.Global, Term: "Google Cloud Code", Replace: vocabulary.None, Protect: true, Enabled: true},
		}
		testutil.NoError(t, h.save(doc))
	}
	return h
}

type p0Caption struct {
	fakeVoiceOverlay
	finals []transcriptDelivery
}

func (v *p0Caption) presentFinal(t bridge.SessionToken, text string) bool {
	v.finals = append(v.finals, transcriptDelivery{token: t, text: text})
	return true
}

type p0Fixture struct {
	*shell
	device      bridge.Device
	tasks       chan func()
	editor      *transcriptTargetTestStub
	caption     *p0Caption
	history     *dictationhistory.Store
	preparation transcriptTarget
	captureErr  error
	unknown     bool
	raw         string
	source      *hostPCMSource
	recognizer  *appleRecognizerTestStub
	opened      chan *compiledVocabulary
}

func newP0Fixture(t *testing.T, raw string) *p0Fixture {
	t.Helper()
	s, tasks, _, _, _ := newTranscriptAudioHost(t, nil)
	device, err := bridge.NewDevice("pipeline", 7)
	testutil.NoError(t, err)
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	f := &p0Fixture{shell: s, tasks: tasks, device: device, editor: &transcriptTargetTestStub{}, raw: raw, history: store, caption: &p0Caption{}, opened: make(chan *compiledVocabulary, 4)}
	s.vocabulary = p0Vocabulary(t, true)
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.CleanupEnabled = true
	s.preferencesState.value.ShowLiveText = true
	s.tools, s.currentVoiceTool = builtInVoiceTools(), appleSpeechToolID
	s.clipboardWrite = func(string) error { t.Error("unexpected automatic copy"); return nil }
	s.historyJobs = newHistoryJobQueue()
	s.applyVoicePresentationSelection()
	s.voiceOverlay.view = f.caption
	t.Cleanup(func() { s.clearDictationDeliveryNotice(); s.voiceOverlay.view = nil })
	open := func(_ context.Context, v *compiledVocabulary) (localRecognizer, error) {
		f.opened <- v
		return f.recognizer, nil
	}
	r, err := newDirectRecognitionRoute("fixture", func(ctx context.Context) (localRecognizer, error) { return open(ctx, nil) }, func() (transcriptTarget, error) {
		return &directTranscript{preparation: f.preparation, checksProtection: !f.unknown, capture: func() (transcriptTarget, error) {
			if f.captureErr != nil {
				return nil, f.captureErr
			}
			return f.editor, nil
		}}, nil
	})
	testutil.NoError(t, err)
	r.openWithVocabulary = open
	h, d := s.audioSession, s.coordinator
	h.owner, h.toolID = device, s.currentVoiceTool
	s.liveAudio.owner, s.liveAudio.generation = device, device.Generation()
	h.prepare = func(_ context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
		sink := r.newSink()
		return r.attach(audiosession.Resources{Source: f.source, Sink: sink, SampleRate: 16000}, sink, token)
	}
	h.deliver = func(token bridge.SessionToken, text string) (bool, error) {
		return r.deliverFinalTranscript(token, text, directFinalOptions{})
	}
	d.beforeAudioStart = func() error { return r.BeforeStart(t.Context()) }
	d.voiceButton = "voice"
	d.resolveLocalVoice = func() (bridge.Binding, bool, error) { return bridge.NewAudioBinding(), true, nil }
	d.voiceAdmitted = s.revokeVoiceDesktop
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
		return deferredAudioRouteIdentity{generation: device.Generation(), toolID: h.toolID}, true
	}
	testutil.NoError(t, d.step(bridge.DeviceConnected(device)))
	testutil.NoError(t, d.step(bridge.Configure(bridge.NewAudioBinding())))
	return f
}

func (f *p0Fixture) down(t *testing.T, id uint64) bridge.PressToken {
	t.Helper()
	p, err := bridge.NewPressToken(f.device, "voice", id)
	testutil.NoError(t, err)
	acceptVoiceAudioEdge(t, f.coordinator, f.device, p, devices.EdgeDown)
	return p
}

func (f *p0Fixture) start(t *testing.T, id uint64) bridge.PressToken {
	t.Helper()
	f.source = newHostPCMSource()
	f.recognizer = &appleRecognizerTestStub{hostPCMSink: newHostPCMSink(), text: f.raw}
	p := f.down(t, id)
	runHostTask(t, f.tasks)
	waitHostSignal(t, f.source.reading)
	f.source.samples <- []int16{11, -19, 17}
	waitHostSignal(t, f.source.reading)
	if f.desktopPress == nil || !f.desktopPress.direct || f.desktopPress.token != f.coordinator.core.Snapshot().Session.Token {
		t.Fatal("press was not admitted")
	}
	return p
}

func (f *p0Fixture) release(t *testing.T, p bridge.PressToken) func() {
	t.Helper()
	acceptVoiceAudioEdge(t, f.coordinator, f.device, p, devices.EdgeUp)
	fn := runAndReturnHostTask(t, f.tasks)
	if f.recognizer.drains.Load() != 1 || len(f.recognizer.writes) == 0 {
		t.Fatal("missing PCM drain")
	}
	return fn
}

func (f *p0Fixture) finish(t *testing.T, p bridge.PressToken, want string, blocked bool) {
	t.Helper()
	press := f.desktopPress
	fn := f.release(t, p)
	fn()
	waitHostSignal(t, f.recognizer.closed)
	if f.coordinator.core.Snapshot().HasSession {
		t.Fatal("active after completion")
	}
	if !slices.Equal(f.caption.finals, []transcriptDelivery{{token: press.token, text: want}}) {
		t.Fatalf("caption text, count or owner mismatch: got=%+v want=%+v", f.caption.finals, []transcriptDelivery{{token: press.token, text: want}})
	}
	f.caption.finals = nil
	var writes []string
	if !blocked {
		writes = []string{want}
	}
	if !slices.Equal(f.editor.inserted(), writes) {
		t.Fatal("editor text or count mismatch")
	}
	for historyJobCountForTest(f.historyJobs) > 0 {
		runHistoryJobForTest(t, f.historyJobs, f.history)
	}
	row, err := f.history.Get(press.id)
	testutil.NoError(t, err)
	if row.Transcript != want || row.TranscriptSource != dictationhistory.TranscriptSourceProvider {
		t.Fatal("history text or source mismatch")
	}
	for len(f.tasks) > 0 {
		runHostTask(t, f.tasks)
	}
	f.editor = &transcriptTargetTestStub{}
}

func TestP0PipelineHost(t *testing.T) {
	const raw = "用node js写，支持API和3个，https://localhost/a支持API /tmp/test v1.02 0017"
	const cleaned = "用Node.js写，支持 API 和 3 个，https://localhost/a支持API /tmp/test v1.02 0017"
	for _, tc := range []struct {
		name, raw, want string
		err             error
	}{
		{"exact_spacing_protected", raw, cleaned, nil},
		{"ambiguous", "Cloud Code 与 Google Cloud Code", "Cloud Code 与 Google Cloud Code", nil},
		{"password", raw, raw, textoutput.ErrSecureInput},
		{"secure_input", raw, raw, textoutput.ErrSecureInput},
		{"unknown_protection", raw, raw, textoutput.ErrProtectionUnknown},
		{"opaque_target", raw, raw, nil},
		{"empty", raw, raw, nil},
		{"disabled", raw, raw, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newP0Fixture(t, tc.raw)
			f.preferencesState.value.CleanupSpacing = tc.name != "empty"
			f.captureErr = tc.err
			switch tc.name {
			case "opaque_target":
				f.unknown = true
			case "empty":
				f.vocabulary = p0Vocabulary(t, false)
			case "disabled":
				f.preferencesState.value.CleanupEnabled = false
			}
			p := f.start(t, 1)
			if tc.name == "empty" {
				if plan, _ := f.audioSession.planFor(f.desktopPress.token); plan.pipeline != nil {
					t.Fatal("empty pipeline allocated")
				}
			}
			f.finish(t, p, tc.want, tc.err != nil)
		})
	}
}

func TestP0PipelineFreeze(t *testing.T) {
	f := newP0Fixture(t, "用node js写，支持API")
	first := f.start(t, 1)
	frozen := <-f.opened
	f.preferencesState.value.CleanupSpacing = true
	doc, err := f.vocabulary.snapshot()
	testutil.NoError(t, err)
	doc.Entries[0].Term = "Node-JS"
	testutil.NoError(t, f.vocabulary.save(doc))
	if frozen.localContext != frozen.prompt || frozen.prompt != "Node.js" || frozen.view.Revision() != 1 {
		t.Fatal("first press changed")
	}
	f.finish(t, first, "用Node.js写，支持API", false)
	second := f.start(t, 2)
	if next := <-f.opened; next.localContext != next.prompt || next.prompt != "Node-JS" || next.view.Revision() != 2 {
		t.Fatal("next press did not pick up edit")
	}
	f.finish(t, second, "用Node-JS写，支持 API", false)
}

func TestFreezePipelineCleanupPreferencesAtPressBoundary(t *testing.T) {
	s := &shell{
		vocabulary: p0Vocabulary(t, false),
		preferencesState: preferencesState{
			path:  filepath.Join(t.TempDir(), "preferences.json"),
			value: defaultHostPreferences(),
		},
	}
	testutil.NoError(t, s.applyCleanupEnabledPreference(true))
	testutil.NoError(t, s.applyCleanupSpacingPreference(true))
	testutil.NoError(t, s.applyCleanupFilenamesPreference(true))

	first := s.freezePipeline()
	if first == nil || !first.cleanup.Policy.Enabled || !first.cleanup.Policy.MixedSpacing || !first.cleanup.Policy.Filenames {
		t.Fatalf("press did not freeze enabled cleanup rules: %+v", first)
	}

	// Keep child choices on while disabling the master switch. The active
	// snapshot stays fixed, and the next press does not create a cleanup path.
	testutil.NoError(t, s.applyCleanupEnabledPreference(false))
	if !first.cleanup.Policy.Enabled || !first.cleanup.Policy.MixedSpacing || !first.cleanup.Policy.Filenames {
		t.Fatalf("active press changed with settings: %+v", first.cleanup.Policy)
	}
	if next := s.freezePipeline(); next != nil {
		t.Fatalf("master-off press received a cleanup pipeline: %+v", next.cleanup.Policy)
	}
}

func TestP0PipelineLate(t *testing.T) {
	for _, mode := range []string{"cancel", "preempt"} {
		t.Run(mode, func(t *testing.T) {
			f := newP0Fixture(t, "node js")
			p := f.start(t, 1)
			fn := f.release(t, p)
			if mode == "cancel" {
				testutil.NoError(t, f.coordinator.step(bridge.RouteAvailable(false)))
			} else {
				f.coordinator.cancelDrainingVoice = func(bridge.SessionToken) {}
				next := f.down(t, 2)
				if !f.desktopPress.revoked.Load() {
					t.Fatal("new press did not revoke desktop")
				}
				acceptVoiceAudioEdge(t, f.coordinator, f.device, next, devices.EdgeUp)
			}
			fn()
			waitHostSignal(t, f.recognizer.closed)
			if len(f.editor.inserted()) != 0 || len(f.caption.finals) != 0 {
				t.Fatal("late result escaped")
			}
		})
	}
}

func TestP0PipelineProposalAndDigest(t *testing.T) {
	h := p0Vocabulary(t, true)
	path := filepath.Join(t.TempDir(), "add.vocab-proposal.json")
	testutil.NoError(t, os.WriteFile(path, []byte(`{"version":1,"proposalId":"p","source":"agent","baseRevision":1,"scope":"global","add":[{"term":"MiMac","aliases":["mi mac"]}]}`), 0600))
	proposal, diff, err := h.stageProposal(path)
	testutil.NoError(t, err)
	if len(diff.Added) != 1 || diff.Added[0].Replace != vocabulary.Suggest || len(diff.Added[0].Cloud) > 0 {
		t.Fatal("proposal acquired rights")
	}
	testutil.NoError(t, h.commitProposal(proposal))
	if h.commitProposal(proposal) == nil {
		t.Fatal("replay accepted")
	}
	testutil.NoError(t, h.undo(2))
	reload := &vocabularyHost{dir: h.dir, anchor: h.anchor}
	d, err := reload.snapshot()
	testutil.NoError(t, err)
	if d.Revision != 3 || len(d.Entries) != 3 || d.Entries[0].Replace != vocabulary.Exact {
		t.Fatal("verified undo not restored")
	}
	testutil.NoError(t, os.WriteFile(filepath.Join(h.dir, "vocabulary.json"), []byte("{}"), 0600))
	tampered := &vocabularyHost{dir: h.dir, anchor: h.anchor}
	if _, err = tampered.snapshot(); !errors.Is(err, vocabulary.ErrFallback) || tampered.current.Load() != nil {
		t.Fatal("tampered file trusted")
	}
}

func TestP0PipelineCloud(t *testing.T) {
	h := p0Vocabulary(t, true)
	v := h.current.Load()
	if !slices.Equal(v.words("doubao"), []string{"Node.js"}) || !slices.Equal(v.words("openai"), []string{"Node.js"}) || len(v.words("other")) != 0 {
		t.Fatal("destination isolation")
	}
	cfg, err := (openaispeech.Config{}).Normalize()
	testutil.NoError(t, err)
	key, _ := batchDestination(openAIProvider, cfg)
	if key != "openai" {
		t.Fatal("wrong preset")
	}
	cfg.Model = "changed"
	if key, _ := batchDestination(openAIProvider, cfg); key != "" {
		t.Fatal("grant reused for different model")
	}
	d, err := h.snapshot()
	testutil.NoError(t, err)
	sending, words := v.beginSend(t.Context(), "openai")
	if len(words) != 1 {
		t.Fatal("approved hint missing")
	}
	d.Entries[0].Cloud = []string{"doubao"}
	testutil.NoError(t, h.save(d))
	if sending.Err() == nil || len(v.words("openai")) != 0 || len(v.words("doubao")) != 1 {
		t.Fatal("wrong revocation boundary")
	}
	d.Revision++
	d.Entries[0].Cloud = []string{"openai", "doubao"}
	testutil.NoError(t, h.save(d))
	if len(v.words("openai")) != 0 {
		t.Fatal("reapproval revived old press")
	}
}

func TestP0PipelineNativeCommit(t *testing.T) {
	const raw = "用node js写"
	f := newP0Fixture(t, raw)
	h, d := f.audioSession, f.coordinator
	action := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	f.currentVoiceTool = action.Spec().ToolID
	h.toolID, f.liveAudio.toolID = f.currentVoiceTool, f.currentVoiceTool
	d.sink = &routedEffectsKeySink{}
	d.resolveLocalVoice = nil
	d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return action, nil }
	d.voiceAudioBinding = voiceAudioBindingForAction
	d.beforeAudioStart = nil
	d.stageIMECapture = nil
	d.preflightAction = nil
	testutil.NoError(t, d.step(bridge.ScopeAvailable(true)))
	src, sink := newHostPCMSource(), newHostPCMSink()
	h.prepare = func(context.Context, bridge.SessionToken) (audiosession.Resources, error) {
		return audiosession.Resources{Source: src, Sink: sink, SampleRate: 16000}, nil
	}
	relay := &readyDictationRelay{native: raw, done: make(chan struct{})}
	h.historyPolicy = func(token bridge.SessionToken) *historyPress {
		p := f.beginHistoryPressWithObserver(token, func(context.Context, func() bool, func(string), func(string), func(bool)) {})
		p.relay = relay
		f.relayPress = p
		return p
	}
	p := f.down(t, 1)
	runHostTask(t, f.tasks)
	waitHostSignal(t, src.reading)
	press := f.desktopPress
	if plan, ok := h.planFor(press.token); !ok || plan.pipeline != nil || press.direct {
		t.Fatal("native route acquired direct pipeline")
	}
	acceptVoiceAudioEdge(t, d, f.device, p, devices.EdgeUp)
	runHostTask(t, f.tasks)
	waitHostSignal(t, sink.closed)
	close(relay.done)
	runHostTask(t, f.tasks)
	for historyJobCountForTest(f.historyJobs) > 0 {
		runHistoryJobForTest(t, f.historyJobs, f.history)
	}
	row, err := f.history.Get(press.id)
	testutil.NoError(t, err)
	if row.Transcript != raw || row.TranscriptSource != dictationhistory.TranscriptSourceObservedEditor || relay.calls != 1 || len(relay.writes) != 0 || len(f.editor.inserted()) != 0 {
		t.Fatal("native text changed or resubmitted")
	}
}

func TestP0PipelineDeferredEmpty(t *testing.T) {
	f := newP0Fixture(t, "node js")
	f.vocabulary = p0Vocabulary(t, false)
	first := f.start(t, 1)
	fn := f.release(t, first)
	prior := f.recognizer
	if <-f.opened != nil {
		t.Fatal("unexpected initial vocabulary")
	}
	f.coordinator.cancelDrainingVoice = func(bridge.SessionToken) {}
	ready := false
	f.coordinator.resolveLocalVoice = func() (bridge.Binding, bool, error) {
		if !ready {
			return bridge.Binding{}, true, errAudioSessionResourcesNotReady
		}
		return bridge.NewAudioBinding(), true, nil
	}
	next := f.down(t, 2)
	if f.coordinator.deferredVoice == nil {
		t.Fatal("missing deferred admission")
	}
	f.vocabulary = p0Vocabulary(t, true)
	fn()
	waitHostSignal(t, prior.closed)
	f.source = newHostPCMSource()
	f.recognizer = &appleRecognizerTestStub{hostPCMSink: newHostPCMSink(), text: f.raw}
	ready = true
	if !f.coordinator.resumeDeferredVoice() {
		t.Fatal("deferred press did not promote")
	}
	runHostTask(t, f.tasks)
	waitHostSignal(t, f.source.reading)
	if <-f.opened != nil {
		t.Fatal("promoted press reread vocabulary")
	}
	f.finish(t, next, f.raw, false)
}

type p0BatchFactory struct {
	hints   []string
	uploads int
}

func (f *p0BatchFactory) NewSinkWithHotwords(opts openaispeech.HotwordOptions) *openaispeech.Sink {
	f.hints = opts.Words
	return f.NewSink()
}

func (f *p0BatchFactory) NewSink() *openaispeech.Sink {
	return openaispeech.NewBatchSink(func(_ context.Context, pcm []byte) (string, error) {
		f.uploads++
		if !slices.Equal(pcm, []byte{1, 0, 255, 255}) {
			return "", errors.New("PCM mismatch")
		}
		return "", openaispeech.ErrRequest
	})
}

func TestP0PipelineBatchHandoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke bool
		want   []string
	}{
		{"authorized", false, []string{"Node.js"}},
		{"revoked_before_drain", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := p0Vocabulary(t, true)
			factory := &p0BatchFactory{}
			sink := &vocabularyBatch{vocab: h.current.Load(), client: factory, key: openAIProvider.key, limit: 2}
			defer sink.Close()
			testutil.NoError(t, sink.TryWrite([]int16{1, -1}))
			if tc.revoke {
				d, err := h.snapshot()
				testutil.NoError(t, err)
				d.Entries[0].Cloud = nil
				testutil.NoError(t, h.save(d))
			}
			if factory.uploads != 0 || !errors.Is(sink.Drain(t.Context()), openaispeech.ErrRequest) || !errors.Is(sink.Drain(t.Context()), openaispeech.ErrSessionEnded) || factory.uploads != 1 || !slices.Equal(factory.hints, tc.want) {
				t.Fatal("batch authorization, audio or retry mismatch")
			}
		})
	}
}
