// [INPUT] 中断时保留的音频和目标
// [OUTPUT] 原句恢复或手动取回
// [POS] 宿主的中断录音恢复流程。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

// The menu owns the result separately from live dictation. A later successful
// press can finish while this older, interrupted recording is being transcribed.
type interruptedDictation struct {
	history        *historyPress
	cancel         context.CancelFunc
	text           string
	toolID         string
	token          bridge.SessionToken
	origin         recoverySelectionObserver
	originClose    sync.Once
	inserted       bool
	superseded     bool
	retryAvailable bool
	historyID      string
}

func (j *interruptedDictation) closeOrigin() {
	if j != nil {
		j.originClose.Do(func() {
			if j.origin != nil {
				_ = j.origin.Close()
			}
		})
	}
}

const recoveredDictationAvailable = "中断的听写已恢复，可从菜单栏复制"

func (s *shell) offerLateDictationResult(token bridge.SessionToken, text string) {
	s.lateDictationResults = append(s.lateDictationResults, text)
	if s.interruptedRecording != nil && s.interruptedRecording.Token == token && s.voiceStartBlocked == interruptedRecordingAvailable {
		s.voiceStartBlocked = recoveredDictationAvailable
	}
	s.updateTrayMenu()
}

func (s *shell) copyLateDictationResult() {
	if len(s.lateDictationResults) == 0 || s.writeDictationClipboard(s.lateDictationResults[0]) != nil {
		return
	}
	s.lateDictationResults[0] = ""
	s.lateDictationResults = s.lateDictationResults[1:]
	if len(s.lateDictationResults) == 0 && s.voiceStartBlocked == recoveredDictationAvailable {
		s.voiceStartBlocked = ""
	}
	s.updateTrayMenu()
}

func interruptedRecoveryEligible(toolID string, left bool, identity editorIdentityClassification) bool {
	if toolID == wetypeVoiceToolID {
		// The confirmed WeType early receiver stop is enough to preserve and
		// transcribe complete source PCM. Automatic insertion has stricter checks.
		return true
	}
	return left || identity == editorIdentitySwitched
}

// The recovery action works on the one already retained recording. When a
// complete history row is available, the row offers its own choice of engines.
func (s *shell) offerInterruptedDictationRetry(p *historyPress, err error) {
	if s.interruptedDictation != nil {
		return
	}
	job := &interruptedDictation{token: p.token, history: p}
	if s.prepareInterruptedDictationRetry(job, err) {
		s.interruptedDictation = job
	}
}

func (s *shell) prepareInterruptedDictationRetry(job *interruptedDictation, err error) bool {
	recording := s.interruptedRecording
	if !hasRetainedInterruptedRecording(recording) ||
		recording.Token != job.token || recording.SampleRate != applespeech.RequiredSampleRate ||
		errors.Is(err, context.Canceled) {
		return false
	}
	s.setHistoryError(historyRetranscriptionError(err))
	if errors.Is(err, errInterruptedTranscriptionSilent) {
		return false
	}
	job.retryAvailable = true
	if p := job.history; p != nil && p.saved && p.audio {
		job.historyID = p.id
	}
	return true
}

func (s *shell) canRetryRetainedDictation() bool {
	job, recording := s.interruptedDictation, s.interruptedRecording
	return job != nil && job.retryAvailable && hasRetainedInterruptedRecording(recording) && job.token == recording.Token &&
		!slices.ContainsFunc(s.historyRows, func(row historyPanelEntry) bool {
			return row.ID == job.historyID && row.RecordingAvailable && !row.RecordingIncomplete
		})
}

func (s *shell) retryRetainedDictation(transcribe dictationFallbackRecognizer, post func(func())) {
	if s.closing || s.recordedQuitPending || s.historyTranscribing() || !s.canRetryRetainedDictation() {
		return
	}
	job := s.interruptedDictation
	audio, ok := snapshotInterruptedRecording(s.interruptedRecording)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	job.cancel = cancel
	s.historyCancel = cancel
	s.setHistoryError("")
	gate := s.dictationRecoveryGate()
	s.recordedWorkers++
	go func() {
		defer clear(audio.samples)
		final, err := transcribeRecordedDictation(ctx, gate, audio, dictationhistory.TranscriptSourceManual, transcribe)
		post(func() {
			defer s.recordedWorkerDone()
			defer cancel()
			if s.closing {
				return
			}
			s.historyCancel = nil
			if s.interruptedDictation != job {
				s.invalidateDeviceView()
				return
			}
			job.cancel = nil
			if errors.Is(ctx.Err(), context.Canceled) {
				s.invalidateDeviceView()
				return
			}
			if err != nil || strings.TrimSpace(final.text) == "" {
				s.setHistoryError(historyRetranscriptionError(err))
				return
			}
			job.retryAvailable, job.text = false, final.text
			if s.voiceStartBlocked == interruptedRecordingAvailable {
				s.voiceStartBlocked = recoveredDictationAvailable
			}
			s.invalidateDeviceView()
		})
	}()
}

func (s *shell) forgetInterruptedDictation() {
	if previous := s.interruptedDictation; previous != nil {
		if previous.cancel != nil {
			previous.cancel()
		}
		previous.closeOrigin()
		s.interruptedDictation = nil
		if s.voiceStartBlocked == recoveredDictationAvailable {
			s.voiceStartBlocked = ""
		}
	}
}

func (s *shell) supersedeInterruptedDictation() {
	if s != nil && s.interruptedDictation != nil && !s.interruptedDictation.inserted {
		s.interruptedDictation.superseded = true
		if p := s.interruptedDictation.history; p != nil {
			p.revoked.Store(true)
		}
	}
}

func (c *liveAudioConnection) takeInterruptedOrigin(token bridge.SessionToken) recoverySelectionObserver {
	if c == nil {
		return nil
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.closing || c.isClosed {
		return nil
	}
	if route, ok := c.route.(interface {
		takeInterruptedOrigin(bridge.SessionToken) recoverySelectionObserver
	}); ok {
		return route.takeInterruptedOrigin(token)
	}
	return nil
}

// Audio host owns the original observer only after the receiver has stopped.
// Normal presses keep using the route's existing editor-reconnect lifecycle.
type interruptedFocusWatch struct {
	token  bridge.SessionToken
	origin recoverySelectionObserver
	stop   func() bool
}

func (w *interruptedFocusWatch) start(token bridge.SessionToken, origin recoverySelectionObserver, observe func(int32) func() bool) {
	if origin == nil {
		return
	}
	w.close()
	w.token, w.origin = token, origin
	if pid := origin.CapturedProcessID(); pid > 0 && observe != nil {
		w.stop = observe(pid)
	}
}

func (w *interruptedFocusWatch) close() {
	if w.stop != nil {
		w.stop()
	}
	if w.origin != nil {
		_ = w.origin.Close()
	}
	*w = interruptedFocusWatch{}
}

func (w *interruptedFocusWatch) take(token bridge.SessionToken) (recoverySelectionObserver, bool) {
	if w.origin == nil || w.token != token {
		return nil, false
	}
	left := w.stop != nil && w.stop()
	origin := w.origin
	*w = interruptedFocusWatch{}
	return origin, left
}

func transcribeWithInstalledModel(ctx context.Context, rate int, samples []int16) (string, error) {
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return "", err
	}
	locale, err := selectedAppleSpeechRouteLocale()
	if err != nil {
		return "", err
	}
	return transcribeInterruptedLocally(ctx, filepath.Join(resources, "libMiMacSpeech.dylib"), locale, rate, samples)
}

func (s *shell) finishInterruptedPress(host *audioSessionHost, state bridge.Snapshot, token bridge.SessionToken,
	history *historyPress, completion audiosession.Completion, post func(func())) {
	origin, left := host.interruptedFocus.take(token)
	if !s.desktopAllowed(history) {
		if origin != nil {
			_ = origin.Close()
		}
		if pcm := completion.ReceiverPCM; pcm != nil && pcm != s.interruptedRecording {
			clear(pcm.Samples)
			pcm.Samples = nil
		}
		return
	}
	if !s.acceptInterruptedRecording(completion, state) || (history != nil && history.relay != nil) ||
		completion.CleanupFailed || !errors.Is(completion.Err, errCompatReceiverStopped) {
		if origin != nil {
			_ = origin.Close()
		}
		return
	}
	parent, transcribe := s.automaticDictationFallback()
	if parent == nil {
		if origin != nil {
			_ = origin.Close()
		}
		return
	}
	toolID := host.toolID
	if plan, ok := host.planFor(token); ok {
		toolID = plan.toolID
	}
	canDeliver := origin != nil && interruptedRecoveryEligible(toolID, left, origin.ClassifyCurrentField())
	s.recoverInterruptedDictationForTool(parent, toolID, history, completion.ReceiverPCM, origin, func() bool { return canDeliver }, transcribe, post)
}

func (s *shell) recoverInterruptedDictation(recording *audiosession.ReceiverPCM, origin recoverySelectionObserver, switched func() bool,
	transcribe func(context.Context, int, []int16) (string, error), post func(func())) {
	s.recoverInterruptedDictationForTool(context.Background(), "", nil, recording, origin, switched,
		func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
			text, err := transcribe(ctx, rate, samples)
			return dictationFinal{text: text, recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, err
		}, post)
}

func (s *shell) recoverInterruptedDictationForTool(parent context.Context, toolID string, history *historyPress, recording *audiosession.ReceiverPCM, origin recoverySelectionObserver, canDeliver func() bool,
	transcribe dictationFallbackRecognizer, post func(func())) {
	// The caller has admitted a complete recording. The worker owns its copy
	// while the menu may concurrently save or replace its original.
	saveText := history != nil && history.token == recording.Token && history.id != "" && history.text &&
		s.preferencesState.value.KeepDictationText && history.textEpoch == s.historyTextEpoch
	if origin == nil && !saveText {
		return
	}
	audio, _ := snapshotInterruptedRecording(recording)
	ctx, cancel := context.WithCancel(parent)
	job := &interruptedDictation{history: history, cancel: cancel, toolID: toolID, token: recording.Token, origin: origin}
	s.interruptedDictation = job
	gate := s.dictationRecoveryGate()
	token := recording.Token
	go func() {
		defer clear(audio.samples)
		defer cancel()
		deliver := canDeliver != nil && canDeliver()
		if (!saveText && !deliver) || ctx.Err() != nil {
			job.closeOrigin()
			return
		}
		final, err := transcribeRecordedDictation(ctx, gate, audio, dictationhistory.TranscriptSourceFallback, transcribe)
		if ctx.Err() != nil {
			job.closeOrigin()
			return
		}
		post(func() {
			if s.closing || parent.Err() != nil {
				job.closeOrigin()
				return
			}
			traceAudioSession(token.Device().Generation(), 0, token.ID(), "interrupted_fallback_transcription", err)
			if err != nil {
				job.closeOrigin()
				if !job.superseded && s.desktopAllowed(job.history) && s.interruptedDictation == job && (job.history == nil || job.history.middleSession().Projection().Confirmed == "") {
					s.prepareInterruptedDictationRetry(job, err)
					s.invalidateDeviceView()
				}
				return
			}
			if !s.publishDictationFinal(job.token, job.history, final) {
				job.closeOrigin()
				return
			}
			if job.superseded || !s.desktopAllowed(job.history) {
				job.closeOrigin()
				return
			}
			if job.history != nil && job.history.clipboardGuard != nil && !job.history.clipboardGuard.Unchanged() {
				if s.clipboardPress == job.history {
					s.clipboardPress = nil
				}
				if s.interruptedDictation == job {
					job.text = final.text
					s.invalidateDeviceView()
				}
				job.closeOrigin()
				return
			}
			defer s.keepFinalOnClipboard(job.history, final.text)
			if s.interruptedDictation != job || !deliver {
				job.closeOrigin()
				return
			}
			if s.insertInterruptedResult(job, final.text) {
				job.inserted = true
				job.text = ""
				if s.voiceStartBlocked == interruptedRecordingAvailable || s.voiceStartBlocked == recoveredDictationAvailable {
					s.voiceStartBlocked = ""
				}
			} else {
				job.text = final.text
				if s.voiceStartBlocked == interruptedRecordingAvailable {
					s.voiceStartBlocked = recoveredDictationAvailable
				}
			}
			job.closeOrigin()
			s.invalidateDeviceView()
		})
	}()
}

func (s *shell) insertInterruptedResult(job *interruptedDictation, text string) bool {
	if s == nil || job == nil || text == "" || s.coordinator == nil || s.coordinator.core == nil {
		return false
	}
	state := s.coordinator.core.Snapshot()
	if state.HasSession && state.Session.Token != job.token {
		return false
	}
	if job.origin == nil {
		return false
	}
	origin, ok := job.origin.(interface {
		CapturedTarget() *textoutput.DictationTarget
	})
	if !ok || origin.CapturedTarget() == nil {
		return false
	}
	var guard *textoutput.ClipboardGuard
	if job.history != nil {
		guard = job.history.clipboardGuard.Recovery()
	}
	if job.toolID == wetypeVoiceToolID {
		if !origin.CapturedTarget().HasVerifiedEmptyField() {
			return false
		}
		target, err := textoutput.CaptureFocusedDictationTargetWithEmptyFieldEvidence()
		if err != nil {
			if target != nil {
				_ = target.Close()
			}
			return false
		}
		defer target.Close()
		switch textoutput.CompareDictationTargets(origin.CapturedTarget(), target) {
		case textoutput.DictationFieldSame:
			return textoutput.InsertInSameVerifiedEmptyField(origin.CapturedTarget(), target, text, guard) == nil
		case textoutput.DictationFieldSwitched:
			return textoutput.InsertInDifferentVerifiedEmptyField(origin.CapturedTarget(), target, text, guard) == nil
		default:
			return false
		}
	}
	target, err := textoutput.CaptureFocusedDictationTarget()
	if err != nil || target == nil {
		if target != nil {
			_ = target.Close()
		}
		return false
	}
	defer target.Close()
	// Compare the original and destination snapshots directly. Do not sample a
	// third focus state between capture and write; the target checks itself again.
	return textoutput.InsertInDifferentCapturedField(origin.CapturedTarget(), target, text, guard) == nil
}
