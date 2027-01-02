// [INPUT] Core effects and frozen source, prepared action and destination identities.
// [OUTPUT] Token-scoped preparation receipts, release fencing, final delivery and ordered diagnostics.
// [POS] Shared audio host and token-bound cancellation tracing.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/adapters/audiooutput"
	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/platform/runningapp"
	"mimac.local/mimac/internal/pluginrt"
)

const audioSessionPlugin = "audio-session"
const audioShutdownErrorPrefix = "audio shutdown: "
const wetypeVoiceToolID = "voice-wetype"

var (
	errAudioSessionResourcesNotReady = errors.New("audio session resources are not ready")
	errAudioSessionUnavailable       = errors.New("audio session is unavailable")
)

// A verified device plugin supplies the source and its negotiated PCM format
// and selected route. No production factory is installed until that device's
// real start/stop/tail contract is verified.
type audioSourceFactory func(context.Context, bridge.SessionToken) (audiosession.Source, audiooutput.Config, error)

// Published by the main thread before Runtime can dispatch the source.
// The worker can start capture immediately. Only observer attachment waits
// for the admitted press's editor and history policy.
type sessionPlan struct {
	pipeline       *pressPipeline
	action         bridge.ActionPlan
	system         *systemMicRoute
	owner          bridge.Device
	identity       recognitionIdentity
	micSource      string
	micDevice      *atomic.Pointer[sysmic.Device]
	releaseSource  func()
	press          bridge.PressToken
	binding        bridge.Binding
	toolID         string
	connection     *liveAudioConnection
	generation     uint64
	prepare        audiosession.Prepare
	deliver        func(bridge.SessionToken, string) (bool, error)
	observersReady chan struct{}
}

type audioSessionHost struct {
	freezePipeline      func() *pressPipeline
	tracePath           string
	identity            recognitionIdentity
	system              *systemMicRoute
	selected            func() *voiceTool
	core                *bridge.Core
	owner               bridge.Device
	prepare             audiosession.Prepare
	plans               sync.Map // bridge.SessionToken -> sessionPlan
	toolID              string
	observeWeTypeEditor func() recoverySelectionObserver
	localCaption        atomic.Pointer[localCaptionPress]
	captionSlot         applecaptions.RecognizerSlot
	captionPolicy       func(bridge.SessionToken) *localCaptionPress
	historyPolicy       func(bridge.SessionToken) *historyPress
	historyPresses      sync.Map // bridge.SessionToken -> *historyPress, removed on terminal/cancel.
	interruptedFocus    interruptedFocusWatch
	runtime             *audiosession.Runtime
	deliver             func(bridge.SessionToken, string) (bool, error)
	connection          *liveAudioConnection
	cancel              context.CancelFunc
	closeResources      func(context.Context) error
	resourcesClosed     atomic.Bool
	resourcesCloseMu    sync.Mutex
}

func (h *audioSessionHost) endPiecePlanning(token bridge.SessionToken) {
	if plan, ok := h.planFor(token); ok && plan.pipeline != nil && plan.pipeline.endPieces != nil {
		plan.pipeline.endPieces()
	}
}

// Core can cancel a press without requesting a final transcript. Release
// that press's host observer as soon as its audio gate closes.
func (h *audioSessionHost) Submit(effect bridge.Effect) error {
	switch e := effect.(type) {
	case bridge.PrepareSourceEffect:
		return h.prepareSource(e, nil)
	case bridge.StopSourceEffect:
		h.endPiecePlanning(e.Token)
		if plan, ok := h.planFor(e.Token); ok && plan.pipeline != nil && plan.pipeline.revision != nil {
			plan.pipeline.revision.stop()
		}
		h.releaseMic(e.Token)
		if val, ok := h.historyPresses.Load(e.Token); ok {
			val.(*historyPress).released.Store(true)
		}
		if c := h.localCaptionFor(e.Token); c != nil {
			c.Stop(applecaptions.KeyReleased)
		}
	case bridge.CloseGateEffect:
		h.endPiecePlanning(e.Token)
		h.releaseMic(e.Token)
		if c := h.localCaptionFor(e.Token); c != nil {
			c.Stop(applecaptions.Canceled)
		}
		h.plans.Delete(e.Token)
		if val, ok := h.historyPresses.LoadAndDelete(e.Token); ok {
			p := val.(*historyPress)
			// Terminal completions have already taken their history press. A gate
			// closed earlier by Core may never produce a failed drain to trace.
			if p.toolID == localASRToolID {
				traceAudioSession(e.Token.Device().Generation(), 0, e.Token.ID(), "close_gate", errOfflineParent)
			}
			p.revoked.Store(true)
			if p.stopPolish != nil {
				p.stopPolish()
			}
			p.retireRelay()
			if !p.awaitingCommit.Load() {
				p.middleSession().ObserveCapture(dictation.CaptureSnapshot{Token: e.Token, Kind: dictation.CaptureCanceled})
			}
			if p.cancel != nil && !p.awaitingCommit.Load() {
				// A successful completion opens the bounded settlement window in
				// storeHistoryCompletion. Keep that exact-field observer alive only
				// for this confirmed drain; cancellation paths retire it immediately.
				p.cancel()
			}
		}
		if h.interruptedFocus.token == e.Token {
			h.interruptedFocus.close()
		}
	}
	return h.runtime.Submit(effect)
}

func (h *audioSessionHost) releaseMic(t bridge.SessionToken) {
	if p, ok := h.planFor(t); ok && p.releaseSource != nil {
		p.releaseSource()
	}
}

func (h *audioSessionHost) planFor(token bridge.SessionToken) (sessionPlan, bool) {
	v, ok := h.plans.Load(token)
	if ok {
		return v.(sessionPlan), true
	}
	return sessionPlan{}, false
}

func (h *audioSessionHost) freezePlan(token bridge.SessionToken) error {
	return h.freezePressPlan(token, nil)
}

func (h *audioSessionHost) freezePressPlan(token bridge.SessionToken, pending *deferredVoicePress) error {
	if _, ok := h.planFor(token); ok {
		return nil
	}
	system := h.system != nil && h.system.device == token.Device()
	if !system && (h.system != nil && h.prepare == nil || h.owner.Generation() != 0 && token.Device() != h.owner) {
		return errAudioSessionResourcesNotReady
	}
	state := h.core.Snapshot().Session
	if state.Token != token {
		return errAudioSessionResourcesNotReady
	}
	ready := make(chan struct{})

	plan := sessionPlan{owner: h.owner, identity: h.identity, press: state.Press, binding: state.Binding, toolID: h.toolID,
		connection: h.connection, generation: token.Device().Generation(), prepare: h.prepare, deliver: h.deliver, observersReady: ready}
	if system {
		h.system.bind(&plan)
	}
	if h.selected != nil {
		tool := h.selected()
		if plan.identity.changed(tool) {
			return errAudioSessionResourcesNotReady
		}
		if tool != nil && tool.snapshot.DiskIdentity != "" {
			log.Printf("audio route: generation=%d session=%d revision=%d disk=%q", plan.generation, token.ID(), plan.identity.revision, tool.snapshot.DiskIdentity)
		}
	}
	if plan.binding.Policy() == bridge.PolicyAudio {
		if pending != nil && pending.press == plan.press {
			plan.pipeline = pending.pipeline // An empty snapshot is also frozen.
		} else if h.freezePipeline != nil {
			plan.pipeline = h.freezePipeline()
		}
		// Even with all optional text features off, release must close
		// ordinary local planning before the last source buffers arrive.
		if plan.toolID == localASRToolID {
			if plan.pipeline == nil {
				plan.pipeline = &pressPipeline{}
			}
			if plan.pipeline.pieceLife == nil {
				plan.pipeline.pieceLife, plan.pipeline.endPieces = context.WithCancel(context.Background())
			}
		}
	}
	h.plans.Store(token, plan)
	return nil
}

func (h *audioSessionHost) prepareSource(effect bridge.PrepareSourceEffect, pending *deferredVoicePress) error {
	token := effect.Token
	if err := h.freezePressPlan(token, pending); err != nil {
		return err
	}
	plan, _ := h.planFor(token)
	admitted, err := h.runtime.Prepare(token)
	if !admitted {
		if !h.runtime.Owns(token) {
			h.plans.Delete(token)
		}
		return err
	}
	defer close(plan.observersReady)
	if h.captionPolicy != nil {
		if old := h.localCaption.Load(); old != nil {
			old.reader.Stop(applecaptions.Canceled)
		}
		h.localCaption.Store(h.captionPolicy(token))
	}
	if h.historyPolicy != nil {
		if press := h.historyPolicy(token); press != nil {
			h.historyPresses.Store(token, press)
		}
	}
	if plan.toolID == wetypeVoiceToolID {
		if value, ok := h.historyPresses.Load(token); ok && value.(*historyPress).capture != nil {
			return nil
		}
		observe := h.observeWeTypeEditor
		if observe == nil {
			observe = func() recoverySelectionObserver {
				return textoutputRecoveryObserver{observer: textoutput.ObserveDictationSelectionWithEmptyFieldEvidence()}
			}
		}
		h.interruptedFocus.start(token, observe(), nil)
	}
	return nil
}

// Bind snapshots to the admitted source and receiver before optional host
// checkers wrap the resources.
func bindAudioReceiptMetrics(resources *audiosession.Resources) *directRecognitionSink {
	source := resources.Source
	if prepared, ok := source.(preparedAudioSource); ok {
		source = prepared.inner
	}
	if xiaomi, ok := source.(*xiaomiRateCheckedSource); ok {
		source = xiaomi.inner
	}
	if source, ok := source.(interface{ Snapshot() atvv.SourceSnapshot }); ok {
		resources.SourceMetrics = func() audiosession.SourceMetrics {
			s := source.Snapshot()
			return audiosession.SourceMetrics{
				ConnectionID: s.ConnectionID, StreamID: uint64(s.StreamID), Packets: s.Packets,
				Known: true, DecodedSamples: s.DecodedSamples, FirstPacketAt: s.FirstPacketAt,
				StreamStartedAt: s.StartAt, MaxPacketInterval: s.MaxPacketInterval,
				LastPacketAt: s.LastPacketAt, StreamStoppedAt: s.StopAt,
				SyncCount: s.SyncCount, FirstSyncSequence: s.FirstSyncSequence, LastSyncSequence: s.LastSyncSequence,
			}
		}
	}
	sink := resources.Sink
	if prepared, ok := sink.(preparedAudioSink); ok {
		sink = prepared.inner
	}
	if receiver, ok := sink.(*compatAudioReceiverSink); ok {
		resources.ReceiverTimeline = receiver.receiverTimeline
	}
	direct, _ := sink.(*directRecognitionSink)
	return direct
}

func (h *audioSessionHost) InputLevel(token bridge.SessionToken) (audiosession.InputLevel, bool) {
	return h.runtime.InputLevel(token)
}

// Session resources close before their connection-level owner. A cancelled
// main-thread unload only checks completed cleanup; native work stays off-main.
func (h *audioSessionHost) close(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if h.runtime != nil {
		if err := h.runtime.Close(ctx); err != nil {
			return err
		}
	}
	if local := h.localCaption.Load(); local != nil {
		local.reader.Stop(applecaptions.Canceled)
		select {
		case <-local.reader.Done():
			h.localCaption.CompareAndSwap(local, nil)
		default:
			select {
			case <-local.reader.Done():
				h.localCaption.CompareAndSwap(local, nil)
			case <-ctx.Done():
				return errors.Join(audiosession.ErrCleanupPending, ctx.Err())
			}
		}
	}
	if err := h.captionSlot.WaitIdle(ctx); err != nil {
		return errors.Join(audiosession.ErrCleanupPending, err)
	}
	if h.system != nil && h.system.compat != nil {
		select {
		case <-h.system.compat.Closed():
		default:
			if err := h.system.compat.Close(ctx); err != nil {
				return err
			}
		}
	} else if h.system != nil && h.system.destination != nil {
		if err := h.system.destination.handoff().ClosePending(); err != nil {
			return err
		}
	}
	if h.closeResources == nil || h.resourcesClosed.Load() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(audiosession.ErrCleanupPending, err)
	}
	if !h.resourcesCloseMu.TryLock() {
		return audiosession.ErrCleanupPending
	}
	defer h.resourcesCloseMu.Unlock()
	if h.resourcesClosed.Load() {
		return nil
	}
	if err := h.closeResources(ctx); err != nil {
		return err
	}
	h.resourcesClosed.Store(true)
	return nil
}

// Only the session runtime owns this facade, and it closes the previous
// resource group before allowing another Prepare. The owner preserves partial
// native Open resources and failed closes through that same lifecycle.
type sessionOutput struct{ owner *audioOutputOwner }

func (s sessionOutput) TryWrite(pcm []int16) error      { return s.owner.tryWrite(pcm) }
func (s sessionOutput) Drain(ctx context.Context) error { return s.owner.drain(ctx) }
func (s sessionOutput) Close() error                    { return s.owner.close() }

func (s *shell) audioSessionManifest() pluginrt.Manifest {
	return pluginrt.Manifest{ID: audioSessionPlugin, Requires: []string{corePlugin, audioOutputPlugin}, Start: func() (pluginrt.StopFunc, error) {
		prepareSource := s.audioSource
		prepare := s.audioResources
		if prepareSource == nil && prepare == nil && s.liveAudio.system == nil {
			return func() error { return nil }, errors.New("audio source has not been verified")
		}
		owner := s.audioOutput
		// A device may transfer already-prepared resources. Runtime remains
		// their sole session owner, including partial preparation failures.
		// The source-only path retains lazy output for other device adapters.
		if prepare == nil && prepareSource != nil {
			prepare = func(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
				source, config, err := prepareSource(ctx, token)
				resources := audiosession.Resources{Source: source, SampleRate: config.SampleRate}
				if err != nil || ctx.Err() != nil {
					return resources, errors.Join(err, ctx.Err())
				}
				err = owner.open(config)
				resources.Sink = sessionOutput{owner}
				return resources, err
			}
		}
		// Presentation observes this same source stream. It does not own a
		// capture device, alter PCM, or introduce another session state machine.
		host := &audioSessionHost{
			freezePipeline: s.freezePipeline,
			tracePath:      audioSessionTracePath(),
			system:         s.liveAudio.system, selected: s.selectedVoiceTool, identity: s.liveAudio.identity, core: s.coordinator.core, owner: s.liveAudio.owner, prepare: prepare,
			captionSlot:    applecaptions.NewRecognizerSlot(),
			toolID:         s.liveAudio.toolID,
			closeResources: s.audioResourcesClose, deliver: s.audioResourcesDeliver,
			connection: s.liveAudio.connection, historyPolicy: s.beginHistoryPress,
		}
		prepare = func(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
			plan, ok := host.planFor(token)
			if !ok || plan.press.Device() != token.Device() {
				return audiosession.Resources{}, context.Canceled
			}
			resources, err := plan.prepare(ctx, token)
			direct := bindAudioReceiptMetrics(&resources)
			if err == nil && ctx.Err() == nil {
				// The factory may start as soon as Runtime admits the token. Read
				// its retention policy after the host publishes that same admission.
				<-plan.observersReady
				if record, ok := host.historyPresses.Load(token); ok {
					press := record.(*historyPress)
					if direct != nil {
						direct.onTranscript = press.recordRecognitionTrace
						if press.direct && press.relay == nil && direct.token == token {
							direct.pipeline = plan.pipeline
							if press.polishLife != nil && press.capture == nil {
								direct.polishOwner = press
							}
						}
					}
					resources.RetainRecording = press.audio || (press.relay != nil && resources.SampleRate == 16000)
					// A temporary relay alone must not increase the recording budget.
					resources.LongHistoryAudio = press.audio
				}
				if s.sourceCheck != nil {
					resources = s.sourceCheck.Wrap(token, resources)
				}
				if resources.Observer == nil {
					resources.Observer = s.voiceOverlay.meter.observer(ctx, token, resources.SampleRate)
				}
				if c := host.localCaptionFor(token); c != nil && resources.SampleRate == 16000 {
					resources.Observer = captionedPCMObserver{primary: resources.Observer, captions: c}
				}
				resources = s.voiceOverlay.meter.trace.traceResources(token, resources)
			}
			return resources, err
		}
		runner, err := audiosession.New(prepare)
		if err != nil {
			return func() error { return nil }, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		host.captionPolicy = func(token bridge.SessionToken) *localCaptionPress {
			return s.newLocalCaptionPress(ctx, token, host.captionSlot)
		}
		host.runtime = runner
		host.cancel = func() {
			host.plans.Clear()
			if s.desktopPress != nil && s.desktopPress.host == host {
				s.revokeVoiceDesktop()
				s.desktopPress = nil
			}
			if p := s.relayPress; p != nil && p.host == host && p.capture != nil {
				p.relay.Stop()
			}
			if old := host.localCaption.Load(); old != nil {
				old.reader.Stop(applecaptions.Canceled)
			}
			if p := s.historyObserved; p != nil && p.host == host {
				s.stopHistoryObservation()
			}
			if p := s.clipboardPress; p != nil && p.host == host {
				s.clipboardPress = nil
			}
			host.interruptedFocus.close()
			cancel()
		}
		s.audioSession = host
		s.coordinator.audio = host
		// Activating a verified audio factory must also select Core's audio
		// path for physical voice edges. Otherwise they remain shortcut-only.
		checkReady := func() error {
			if s.closing {
				return errAudioSessionUnavailable
			}
			if s.audioSession != host || host.system != nil && host.connection == nil {
				return errAudioSessionResourcesNotReady
			}
			if ready := s.audioResourcesReady; ready != nil && !ready() {
				// A press can reach the main thread before the source's change
				// notification. Start eligible recovery before Core records it as
				// held, so the existing deferred press can follow the replacement.
				s.recoverFailedLiveAudio(host.connection)
				return errAudioSessionResourcesNotReady
			}
			return nil
		}
		s.coordinator.voiceAudioBinding = func(plan bridge.ActionPlan) (bridge.Binding, error) {
			if err := checkReady(); err != nil {
				s.retryBusyLiveAudioOnPress(host)
				return bridge.Binding{}, err
			}
			if err := s.checkPreparedControl(host.connection, host.identity, plan); err != nil {
				return bridge.Binding{}, err
			}
			b, err := voiceAudioBindingForAction(plan)
			if voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) {
				b = b.Isolated()
			}
			return b, err
		}
		s.coordinator.afterVoiceShortcut = func(token bridge.SessionToken) {
			if r := s.stagedIMECapture; r != nil && r.token == token && r.shortcutAt.IsZero() {
				r.shortcutAt = time.Now()
			}
			s.startVoicePromptAfterShortcut(token)
		}
		s.coordinator.stageIMECapture = func(token bridge.SessionToken) (func(), error) {
			if err := host.freezePlan(token); err != nil {
				return nil, err
			}
			plan, _ := host.planFor(token)
			if plan.system != nil && plan.connection != nil {
				if err := s.validateKeyboardAction(plan.action); err != nil {
					return nil, err
				}
			}
			return s.stageIMECapture(token)
		}
		s.coordinator.beginIMECaptureFinish = s.beginIMECaptureFinish
		s.coordinator.beforeSystemMic = func(m *systemMicRoute) error {
			if s.closing || s.powerInputBlocked() || s.report.AudioCleanupFailed || s.audioSession != host || host.system != m || m.identity.changed(s.selectedVoiceTool()) || !s.systemMicReady() {
				return errAudioSessionResourcesNotReady
			}
			hostOffline.cancelBackground()
			s.clearDictationDeliveryNotice()
			if m.compat != nil {
				admission, stop := context.WithTimeout(ctx, 500*time.Millisecond)
				defer stop()
				if err := s.checkPreparedControl(m.compat, m.identity, m.action); err != nil {
					return err
				}
				if err := m.compat.BeforeStart(admission); err != nil {
					return err
				}
				s.prepareVoicePromptFor(m.compat, m.identity.manifest)
				return admission.Err()
			}
			return m.destination.handoff().BeforeStart(ctx)
		}
		s.coordinator.beforeAudioStart = func() error {
			hostOffline.cancelBackground()
			if s.manual != nil && s.manual.kind == "local" {
				s.cancelManualHistory()
			}
			s.clearDictationDeliveryNotice()
			if err := checkReady(); err != nil {
				return err
			}
			beforeStart := s.audioResourcesBeforeStart
			if beforeStart == nil {
				return nil
			}
			if s.directTextVoiceSelected() {
				// The output lookup is optional and runs off-thread. A voice
				// press is also valid on a desktop, a button, or a slow editor.
				s.voiceStartBlocked = ""
				s.outputNeedsPermission = false
				err := beforeStart(ctx)
				if err == nil {
					s.prepareVoicePromptPresentation()
				}
				return err
			}
			// A compatibility route checks the external tool before signalling it.
			admission, stop := context.WithTimeout(ctx, 500*time.Millisecond)
			defer stop()
			started := time.Now()
			err := errors.Join(beforeStart(admission), admission.Err())
			log.Printf("audio route: before_start elapsed=%s error=%v", time.Since(started), err)
			if err != nil {
				s.report.AudioError = err.Error()
				s.voiceStartBlocked = "语音输入未就绪，请重试"
			} else {
				s.report.AudioError = ""
				s.prepareVoicePromptPresentation()
			}
			return err
		}
		post := s.audioPost
		if post == nil {
			post = mygo.RunOnMain
		}
		go s.receiveAudioCompletions(ctx, host, post)
		err = s.coordinator.step(bridge.RouteAvailable(true))
		return func() error {
			host.cancel()
			routeErr := s.coordinator.step(bridge.RouteAvailable(false))
			// Normal quit awaits cleanup off-main before stopping modules. An
			// unprepared direct unload must fail promptly and pin dependencies,
			// never wait on a worker's native Open/Close while holding the UI.
			stoppedCtx, stop := context.WithCancel(context.Background())
			stop()
			closeErr := host.close(stoppedCtx)
			if closeErr == nil {
				s.detachAudioSession(host)
			}
			return errors.Join(routeErr, closeErr)
		}, err
	}}
}

// A busy target can leave preparation latched even after the input method
// releases its microphone. A fresh physical press may rebuild that route once.
// Deferred admission already has a held button, so a readiness callback cannot
// retry a replacement that is still busy.
func (s *shell) retryBusyLiveAudioOnPress(host *audioSessionHost) {
	connection := host.connection
	if connection == nil || connection != s.liveAudio.connection || host != s.audioSession ||
		s.remoteBusy() || s.report.AudioCleanupFailed {
		return
	}
	err := connection.Err()
	if !errors.Is(err, errCompatRouteTargetBusy) {
		return
	}
	tool := s.desiredLiveAudioTool()
	if tool == nil || tool.id != s.liveAudio.toolID || tool.snapshot.AppPath != s.liveAudio.appPath ||
		s.plugins.Failure(audioSessionPlugin) != nil {
		return
	}
	snapshot := s.remoteSnapshot()
	if snapshot.Generation != s.liveAudio.generation || snapshot.HasSession || len(snapshot.PressedButtons) != 0 ||
		len(snapshot.HeldKeys) != 0 || len(snapshot.RecoveryKeys) != 0 {
		return
	}
	traceAudioSession(snapshot.Generation, 0, 0, "target_busy_retry", err)
	s.retireLiveAudioForRecovery()
}

const interruptedRecordingAvailable = "听写中断，可从菜单栏存储本次录音"

// The menu owns at most one interrupted press on the main thread.
func (s *shell) replaceInterruptedRecording(next *audiosession.ReceiverPCM) {
	if old := s.interruptedRecording; old != nil && old != next {
		clear(old.Samples)
		old.Samples = nil
	}
	s.interruptedRecording = next
	if next == nil && s.voiceStartBlocked == interruptedRecordingAvailable {
		s.voiceStartBlocked = ""
	}
}

func (s *shell) acceptInterruptedRecording(c audiosession.Completion, state bridge.Snapshot) bool {
	pcm := c.ReceiverPCM
	if pcm == nil || pcm == s.interruptedRecording {
		return false
	}
	if state.HasSession && state.Session.Token == pcm.Token && c.Event == bridge.SourceFailed(pcm.Token) {
		switch pcm.Status {
		case audiosession.PCMHistoryComplete:
			if state.Session.Phase == bridge.PhaseDraining && len(pcm.Samples) > 0 {
				s.forgetInterruptedDictation()
				s.replaceInterruptedRecording(pcm)
				s.voiceStartBlocked = interruptedRecordingAvailable
				return true
			}
		case audiosession.PCMHistoryOverflow:
			s.voiceStartBlocked = "听写中断，录音超过临时保留上限"
		case audiosession.PCMHistorySourceIncomplete:
			s.voiceStartBlocked = "听写中断，未收到完整录音"
		}
	}
	clear(pcm.Samples)
	pcm.Samples = nil
	return false
}

func (s *shell) receiveAudioCompletions(ctx context.Context, host *audioSessionHost, post func(func())) {
	for {
		select {
		case <-ctx.Done():
			return
		case completion := <-host.runtime.Completions():
			post(func() {
				if s.closing || !s.ownsAudioHost(host) || ctx.Err() != nil {
					discardHistoryRecording(completion.Recording)
					if pcm := completion.ReceiverPCM; pcm != nil && pcm != s.interruptedRecording {
						clear(pcm.Samples)
						pcm.Samples = nil
					}
					return
				}
				event, completionToken := bridge.AudioEventIdentity(completion.Event)
				terminal := event == "drained" || event == "failed"
				plan, planned := host.planFor(completionToken)
				before := s.coordinator.core.SnapshotForDevice(completionToken.Device().ID())
				if planned && plan.system != nil && plan.binding.Policy() == bridge.PolicyToggle && event == "drained" && before.Session.Token == completionToken {
					if err := plan.connection.verifyKeyboardReceiver(); err != nil || completion.CleanupFailed || completion.Err != nil {
						event, completion.Event = "failed", bridge.SourceFailed(completionToken)
						completion.Err = errors.Join(completion.Err, err)
					}
				}
				// A direct final may already own a time-limited editor target.
				// Retain the event timestamp and flush on this same thread.
				deferDrain := event == "drained" && planned && plan.deliver != nil && plan.binding.Policy() == bridge.PolicyAudio &&
					completion.Err == nil && !completion.CleanupFailed &&
					completion.Transcript != nil && completion.Transcript.Token == completionToken
				if !deferDrain {
					s.logAudioCompletion(completion.Event, completion.CleanupFailed, completion.Err)
				}
				if terminal {
					defer host.plans.Delete(completionToken)
				}
				if completion.CleanupFailed && !host.runtime.Owns(completionToken) {
					discardHistoryRecording(completion.Recording)
					return
				}
				if completion.CleanupFailed {
					event = "cleanup_failed"
				}
				var writeDrain func()
				if event == "drained" || event == "failed" {
					var recognition *recognitionFinalReceipt
					if event == "drained" {
						if p, ok := host.historyPresses.Load(completionToken); ok {
							recognition = p.(*historyPress).recognitionTrace
						}
					}
					at := time.Now()
					sourceEvent, pcm, cause := completion.Event, completion.PCMReceipt, completion.Err
					write := func() {
						if deferDrain {
							s.logAudioCompletion(sourceEvent, false, nil)
						}
						traceAudioCompletionAt(at, completionToken.Device().Generation(), completionToken.ID(), event, cause, pcm, recognition)
					}
					if deferDrain {
						writeDrain = write
					} else {
						write()
					}
				} else if event == "prepared" {
					host.tracePrepared(completionToken, plan, completion.Err)
				} else {
					traceAudioSession(completionToken.Device().Generation(), 0, completionToken.ID(), event, completion.Err)
				}
				if planned && before.HasSession && before.Session.Token == completionToken && plan.system != nil && host.system == plan.system && s.liveAudio.system == plan.system {
					s.keyboardInput.acceptCapture(completionToken, plan, completion.Err)
				}
				var history *historyPress
				var delivery dictationDelivery
				var deliveryErr error
				if terminal {
					history, delivery, deliveryErr = s.finishAudioPressWithDrain(host, before, completionToken, completion, writeDrain)
					s.finishInterruptedPress(host, before, completionToken, history, completion, post)
				} else {
					discardHistoryRecording(completion.Recording)
				}
				if completion.Event == bridge.ReceiverStopped(completionToken) && before.HasSession && before.Session.Token == completionToken {
					origin := plan.connection.takeInterruptedOrigin(completionToken)
					record, _ := host.historyPresses.Load(completionToken)
					if press, _ := record.(*historyPress); press == nil || press.capture == nil {
						host.interruptedFocus.start(completionToken, origin, runningapp.WatchDeparture)
					} else if origin != nil {
						_ = origin.Close()
					}
				}
				successfulAudioDrain := completion.Err == nil && !completion.CleanupFailed && before.HasSession &&
					before.Session.Phase == bridge.PhaseDraining &&
					completion.Event == bridge.SourceDrained(before.Session.Token)
				stepErr := s.coordinator.step(completion.Event)
				if completion.Event == bridge.ReceiverStopped(completionToken) {
					if p := s.relayPress; p != nil && p.token == completionToken && p.capture != nil {
						p.capture.interrupt()
					}
				}
				err := errors.Join(deliveryErr, stepErr)
				if completion.CleanupFailed {
					err = errors.Join(err, s.coordinator.step(bridge.RouteAvailable(false)))
					s.report.AudioCleanupFailed = true
				}
				desktop := planned && s.desktopAllowed(history)
				if desktop && errors.Is(completion.Err, hexapi.ErrModelUnavailable) && s.currentVoiceTool == hexStreamToolID {
					s.voiceStartBlocked = hexModelUnavailableText
				}
				if desktop && before.HasSession && before.Session.Token == completionToken && s.currentVoiceTool == plan.toolID {
					var message string
					switch plan.toolID {
					case openAISpeechToolID:
						message = openAISpeechFailureText(completion.Err)
					case volcASRToolID:
						message = volcASRFailureText(completion.Err)
					}
					if message != "" {
						s.voiceStartBlocked = message
					}
				}
				cancelled := isCloudSpeechTool(plan.toolID) && errors.Is(completion.Err, context.Canceled) && !completion.CleanupFailed
				if !cancelled {
					err = errors.Join(completion.Err, err)
				}
				after := s.coordinator.core.SnapshotForDevice(completionToken.Device().ID())
				if desktop && before.HasSession && !after.HasSession {
					token := before.Session.Token
					switch {
					case !cancelled && completion.Event == bridge.SourceFailed(token) && (history == nil || history.relay == nil || !history.awaitingCommit.Load()):
						s.finishVoiceOverlay(token, true)
					case successfulAudioDrain && (delivery == dictationInserted || delivery == dictationDeliveryFailed ||
						delivery == dictationSentUnverified || delivery == dictationClipboardRestoreFailed):
						s.finishVoiceOverlay(token, err != nil)
					}
				}

				if err != nil {
					s.report.AudioError = err.Error()
				}
				if connection := s.liveAudio.connection; connection != nil && connection == plan.connection && plan.generation == s.liveAudio.generation {
					// A ready route does not rearm recovery. Only a matching,
					// source PCM block proves that the rebuilt source has worked.
					// This is not a sink or target acceptance acknowledgement. A
					// route that fails before producing PCM keeps its allowance spent.
					if s.liveAudio.recoveryAttempted && sourcePCMReceiptMatchesCurrentLiveSession(
						completion, before, after, plan.connection, connection, s.liveAudio.generation,
					) {
						s.liveAudio.recoveryAttempted = false
						traceAudioSession(before.Generation, 0, before.Session.Token.ID(), "source_recovery_rearmed", completion.Err)
					}
					s.recoverFailedLiveAudio(connection)
				}
				if terminal && planned && plan.system != nil && plan.connection != nil && before.Session.Token == completionToken {
					s.retryPendingInputSourceSelection()
					if s.liveAudio.connection == nil && s.remoteHasReservation() {
						s.refreshLiveAudio()
					}
				}
				if pending := s.coordinator.deferredVoice; pending != nil && pending.press.Device() == completionToken.Device() {
					s.coordinator.resumeDeferredVoice()
				}
				s.report.Core = s.coordinator.report()
				s.invalidateDeviceView()
			})
		}
	}
}

func sourcePCMReceiptMatchesCurrentLiveSession(
	completion audiosession.Completion,
	before, after bridge.Snapshot,
	hostConnection, currentConnection *liveAudioConnection,
	liveGeneration uint64,
) bool {
	name, token := bridge.AudioEventIdentity(completion.Event)
	terminal := name == "failed" || name == "drained"
	return completion.SourcePCMRead && !completion.CleanupFailed && terminal &&
		before.HasSession && before.Session.Token == token && !after.HasSession &&
		before.Generation == after.Generation && liveGeneration == before.Generation &&
		hostConnection != nil && hostConnection == currentConnection
}

// deferAudioQuit leaves the MyGo loop alive while a worker releases native
// resources. Repeated quit requests reuse the same task. A failed attempt keeps
// the owner and voice gate, but permits a later quit request to retry cleanup.
func (s *shell) deferAudioQuit(prevent func(), post func(func()), quit func()) bool {
	if s.audioSession == nil || s.audioQuitReady {
		return false
	}
	s.cancelRemoteReservationRetry()
	prevent()
	if s.audioQuitPending {
		return true
	}
	s.audioQuitPending = true
	s.syncKeyboardGate()
	s.closing = true
	s.clearDictationDeliveryNotice()
	host := s.audioSession
	host.cancel()
	if err := s.coordinator.step(bridge.RouteAvailable(false)); err != nil {
		if s.report.Error == "" || strings.HasPrefix(s.report.Error, audioShutdownErrorPrefix) {
			s.report.Error = fmt.Sprintf("%s%v", audioShutdownErrorPrefix, err)
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := host.close(ctx)
		cancel()
		post(func() {
			s.audioQuitPending = false
			if err != nil {
				s.audioQuitReady = false
				// Invalidate any older remote cleanup completion and keep route
				// preparation disabled until a later quit confirms this owner closed.
				s.remoteState.cleanupSequence++
				s.remoteState.stopPending = true
				s.remoteState.cleanupInFlight = true
				if s.coordinator != nil {
					s.coordinator.voiceAudioBinding = func(bridge.ActionPlan) (bridge.Binding, error) {
						return bridge.Binding{}, errors.New("audio shutdown cleanup is pending")
					}
				}
				s.report.AudioCleanupFailed = true
				if s.report.Error == "" || strings.HasPrefix(s.report.Error, audioShutdownErrorPrefix) {
					s.report.Error = fmt.Sprintf("%s%v", audioShutdownErrorPrefix, err)
				}
				s.closing = false
				s.invalidateDeviceView()
				return
			}
			s.audioQuitReady = true
			// Clear only the error this shutdown path wrote. Preserve independent
			// diagnostics that may have been recorded earlier.
			if strings.HasPrefix(s.report.Error, audioShutdownErrorPrefix) {
				s.report.Error = ""
			}
			s.report.AudioCleanupFailed = false
			quit()
		})
	}()
	return true
}

func (s *shell) ownsAudioHost(host *audioSessionHost) bool {
	return host != nil && s.audioSession == host && s.liveAudio.connection == host.connection &&
		s.liveAudio.owner == host.owner && (host.owner.Generation() == 0 || host.owner.Generation() == s.liveAudio.generation)
}

// Only a confirmed cleanup may remove the audio routing hook. A failed close
// retains the hook, so another press cannot silently fall back to tool-only
// control while this session still owns audio resources.
func (s *shell) detachAudioSession(host *audioSessionHost) {
	if s.audioSession != host {
		return
	}
	s.liveAudio.retiring = false
	s.audioSession = nil
	s.liveAudio.system = nil
	s.liveAudio.identity = recognitionIdentity{}
	s.report.AudioCleanupFailed = false
	if s.liveAudio.connection != nil && s.liveAudio.connection == host.connection {
		s.liveAudio.owner = bridge.Device{}
		s.liveAudio.connection = nil
		s.audioResources, s.audioResourcesReady, s.audioResourcesClose = nil, nil, nil
		s.audioResourcesBeforeStart = nil
		s.audioResourcesDeliver = nil
		s.report.AudioError = ""
	}
	if s.coordinator != nil {
		s.coordinator.audio = nil
		s.coordinator.voiceAudioBinding = nil
		s.coordinator.beforeAudioStart = nil
		s.coordinator.beforeSystemMic = nil
		s.coordinator.afterVoiceShortcut = nil
		s.coordinator.stageIMECapture = nil
		s.coordinator.beginIMECaptureFinish = nil
	}
	s.blockUnpreparedLiveAudio()
}

func (s *shell) pressTargetMatches(token bridge.SessionToken, tool *voiceTool) bool {
	if tool == nil {
		return false
	}
	if h := s.audioSession; h != nil {
		if p, ok := h.planFor(token); ok {
			if p.identity.tool != "" && (p.toolID != tool.id || p.identity.changed(tool) || p.owner != token.Device()) {
				return false
			}
			if p.system != nil {
				return p.system == h.system && p.system == s.liveAudio.system && p.connection == p.system.compat
			}
		}
	}
	return tool.id == s.liveAudio.toolID && s.remoteVoiceDeviceMatches(token.Device())
}
