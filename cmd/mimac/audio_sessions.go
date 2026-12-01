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
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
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

type audioSessionHost struct {
	toolID              string
	observeWeTypeEditor func() recoverySelectionObserver
	localCaption        atomic.Pointer[localCaptionPress]
	captionSlot         applecaptions.RecognizerSlot
	captionPolicy       func(bridge.SessionToken) *localCaptionPress
	historyPolicy       func(bridge.SessionToken) *historyPress
	historyPresses      sync.Map // bridge.SessionToken -> *historyPress, removed on terminal/cancel.
	prepareMu           sync.Mutex
	interruptedFocus    interruptedFocusWatch
	runtime             *audiosession.Runtime
	deliver             func(bridge.SessionToken, string) error
	connection          *liveAudioConnection
	cancel              context.CancelFunc
	closeResources      func(context.Context) error
	resourcesClosed     atomic.Bool
	resourcesCloseMu    sync.Mutex
}

// Core can cancel a press without requesting a final transcript. Release
// that press's host observer as soon as its audio gate closes.
func (h *audioSessionHost) Submit(effect bridge.Effect) error {
	switch e := effect.(type) {
	case bridge.PrepareSourceEffect:
		return h.prepareSource(e)
	case bridge.StopSourceEffect:
		if c := h.localCaptionFor(e.Token); c != nil {
			c.Stop(applecaptions.KeyReleased)
		}
		if val, ok := h.historyPresses.Load(e.Token); ok {
			val.(*historyPress).released.Store(true)
		}
	case bridge.CloseGateEffect:
		if c := h.localCaptionFor(e.Token); c != nil {
			c.Stop(applecaptions.Canceled)
		}
		h.prepareMu.Lock()
		if val, ok := h.historyPresses.LoadAndDelete(e.Token); ok {
			if p := val.(*historyPress); p.cancel != nil {
				p.cancel()
			}
		}
		if h.interruptedFocus.token == e.Token {
			h.interruptedFocus.close()
		}
		h.prepareMu.Unlock()
	}
	return h.runtime.Submit(effect)
}

func (h *audioSessionHost) prepareSource(effect bridge.PrepareSourceEffect) error {
	token := effect.Token
	h.prepareMu.Lock()
	defer h.prepareMu.Unlock()
	admitted, err := h.runtime.Prepare(token)
	if !admitted {
		return err
	}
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
	if h.toolID == wetypeVoiceToolID {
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
		if prepareSource == nil && prepare == nil {
			return func() error { return nil }, errors.New("audio source has not been verified")
		}
		owner := s.audioOutput
		// A device may transfer already-prepared resources. Runtime remains
		// their sole session owner, including partial preparation failures.
		// The source-only path retains lazy output for other device adapters.
		if prepare == nil {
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
			captionSlot:    applecaptions.NewRecognizerSlot(),
			toolID:         s.liveAudio.toolID,
			closeResources: s.audioResourcesClose, deliver: s.audioResourcesDeliver,
			connection: s.liveAudio.connection, historyPolicy: s.beginHistoryPress,
		}
		prepareAudio := prepare
		prepare = func(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
			resources, err := prepareAudio(ctx, token)
			if err == nil && ctx.Err() == nil {
				// The factory may start as soon as Runtime admits the token. Read
				// its retention policy after the host publishes that same admission.
				host.prepareMu.Lock()
				if record, ok := host.historyPresses.Load(token); ok {
					resources.RetainRecording = record.(*historyPress).audio
				}
				host.prepareMu.Unlock()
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
			if old := host.localCaption.Load(); old != nil {
				old.reader.Stop(applecaptions.Canceled)
			}
			s.stopHistoryObservation()
			host.interruptedFocus.close()
			cancel()
		}
		s.audioSession = host
		s.coordinator.audio = host
		// Activating a verified audio factory must also select Core's audio
		// path for physical voice edges. Otherwise they remain shortcut-only.
		ready := s.audioResourcesReady
		checkReady := func() error {
			if s.closing {
				return errAudioSessionUnavailable
			}
			if s.audioSession != host {
				return errAudioSessionResourcesNotReady
			}
			if ready != nil && !ready() {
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
				return bridge.Binding{}, err
			}
			return voiceAudioBindingForAction(plan)
		}
		beforeStart := s.audioResourcesBeforeStart
		s.coordinator.beforeAudioStart = func() error {
			if err := checkReady(); err != nil {
				return err
			}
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

// A native error can occur after accepting text. An uncertain write must
// never be retried automatically or reported as definitely absent.
func directTextDeliveryPrompt(err error) string {
	switch {
	case errors.Is(err, textoutput.ErrPermissionDenied):
		return "请允许辅助功能权限"
	case errors.Is(err, textoutput.ErrSecureInput):
		return "请退出密码输入后重试"
	case errors.Is(err, textoutput.ErrUnsupportedText):
		return "此输入框不支持多行或控制字符"
	case errors.Is(err, textoutput.ErrTargetChanged):
		return "输入位置已变化，请重试"
	case errors.Is(err, textoutput.ErrEventPayload):
		return "文字未写入，此输入方式暂不可用"
	default:
		return "请检查输入结果"
	}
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
				if s.closing || s.audioSession != host || ctx.Err() != nil {
					if pcm := completion.Recording; pcm != nil {
						clear(pcm.Samples)
					}
					if pcm := completion.ReceiverPCM; pcm != nil && pcm != s.interruptedRecording {
						clear(pcm.Samples)
						pcm.Samples = nil
					}
					return
				}
				s.logAudioCompletion(completion.Event, completion.CleanupFailed, completion.Err)
				event, completionToken := bridge.AudioEventIdentity(completion.Event)
				if completion.CleanupFailed {
					event = "cleanup_failed"
				}
				if event == "drained" || event == "failed" {
					traceAudioCompletion(completionToken.Device().Generation(), completionToken.ID(), event, completion.Err, completion.PCMReceipt)
				} else {
					traceAudioSession(completionToken.Device().Generation(), 0, completionToken.ID(), event, completion.Err)
				}
				before := s.coordinator.core.Snapshot()
				var history *historyPress
				if !completion.CleanupFailed && (event == "drained" || event == "failed") {
					if saved, ok := host.historyPresses.LoadAndDelete(completionToken); ok && before.HasSession && before.Session.Token == completionToken {
						history = saved.(*historyPress)
						s.storeHistoryCompletion(history, completion)
					}
				}
				if history == nil && completion.Recording != nil {
					clear(completion.Recording.Samples)
				}
				if completion.Event == bridge.ReceiverStopped(completionToken) && before.HasSession && before.Session.Token == completionToken {
					origin := host.connection.takeInterruptedOrigin(completionToken)
					host.interruptedFocus.start(completionToken, origin, runningapp.WatchDeparture)
				}
				accepted := s.acceptInterruptedRecording(completion, before)
				if completion.Event == bridge.SourceFailed(completionToken) || completion.Event == bridge.SourceDrained(completionToken) {
					origin, left := host.interruptedFocus.take(completionToken)
					if origin != nil {
						if accepted && !completion.CleanupFailed && errors.Is(completion.Err, errCompatReceiverStopped) {
							switched := func() bool {
								return interruptedRecoveryEligible(host.toolID, left, origin.ClassifyCurrentField())
							}
							s.recoverInterruptedDictationForTool(host.toolID, completion.ReceiverPCM, origin, switched,
								transcribeWithInstalledModel, post)
							s.interruptedDictation.history = history
						} else {
							_ = origin.Close()
						}
					}
				}
				successfulAudioDrain := completion.Err == nil && !completion.CleanupFailed && before.HasSession &&
					before.Session.Phase == bridge.PhaseDraining &&
					completion.Event == bridge.SourceDrained(before.Session.Token)
				var deliveryErr error
				var reportTextDelivery bool
				if result := completion.Transcript; result != nil {
					if before.HasSession && before.Session.Token == result.Token && before.Session.Phase == bridge.PhaseDraining && before.Session.Binding.Policy() == bridge.PolicyAudio && host.deliver != nil {
						deliveryErr = host.deliver(result.Token, result.Text)
						reportTextDelivery = result.Text != ""
						if reportTextDelivery && errors.Is(deliveryErr, textoutput.ErrNoInsertionTarget) {
							// The editor did not receive this result. Only an explicit
							// menu click copies it; retain one sentence in memory.
							s.uninsertedDictation = result.Text
							reportTextDelivery = false
							deliveryErr = nil
						} else if reportTextDelivery && deliveryErr == nil {
							s.uninsertedDictation = ""
						}
						if deliveryErr != nil {
							s.outputNeedsPermission = errors.Is(deliveryErr, textoutput.ErrPermissionDenied)
							s.voiceStartBlocked = directTextDeliveryPrompt(deliveryErr)
						}
					}
				}
				stepErr := s.coordinator.step(completion.Event)
				err := errors.Join(deliveryErr, stepErr)
				if completion.CleanupFailed {
					err = errors.Join(err, s.coordinator.step(bridge.RouteAvailable(false)))
					s.report.AudioCleanupFailed = true
				}
				if errors.Is(completion.Err, hexapi.ErrModelUnavailable) && s.currentVoiceTool == hexStreamToolID {
					s.voiceStartBlocked = hexModelUnavailableText
				}
				if err = errors.Join(completion.Err, err); err != nil {
					s.report.AudioError = err.Error()
				}
				after := s.coordinator.core.Snapshot()
				if before.HasSession && !after.HasSession {
					if pending := s.pendingInputSource; pending != nil && pending.tool != nil &&
						pending.sequence == pending.tool.sequence && pending.retiringHost == s.audioSession &&
						s.liveAudio.connection != nil && s.liveAudio.toolID != pending.tool.id {
						// A user selected another input method while this held press
						// owned the old route. Start that exact handoff only after Core
						// accepts the old session's terminal event.
						s.refreshLiveAudio()
					}
					token := before.Session.Token
					switch {
					case completion.Event == bridge.SourceFailed(token):
						s.finishVoiceOverlay(token, true)
					case successfulAudioDrain && reportTextDelivery:
						s.finishVoiceOverlay(token, err != nil)
					}
				}
				if connection := s.liveAudio.connection; connection != nil {
					// A ready route does not rearm recovery. Only a matching,
					// source PCM block proves that the rebuilt source has worked.
					// This is not a sink or target acceptance acknowledgement. A
					// route that fails before producing PCM keeps its allowance spent.
					if s.liveAudio.recoveryAttempted && sourcePCMReceiptMatchesCurrentLiveSession(
						completion, before, after, host.connection, connection, s.liveAudio.generation,
					) {
						s.liveAudio.recoveryAttempted = false
						traceAudioSession(before.Generation, 0, before.Session.Token.ID(), "source_recovery_rearmed", completion.Err)
					}
					s.recoverFailedLiveAudio(connection)
				}
				s.coordinator.resumeDeferredVoice()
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
	s.closing = true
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

// Only a confirmed cleanup may remove the audio routing hook. A failed close
// retains the hook, so another press cannot silently fall back to tool-only
// control while this session still owns audio resources.
func (s *shell) detachAudioSession(host *audioSessionHost) {
	if s.audioSession != host {
		return
	}
	s.liveAudio.retiring = false
	s.audioSession = nil
	s.report.AudioCleanupFailed = false
	if s.liveAudio.connection != nil {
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
	}
	s.blockUnpreparedLiveAudio()
}
