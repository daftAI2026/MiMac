// [INPUT] A selected recording revision, recognizer and text retention generation.
// [OUTPUT] A validated manual transcript, stored or shown on this history page only.
// [POS] Host manual transcription lifecycle. See CLAUDE.md.
package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/voicetools"
)

// Only the main thread owns this state. The store queue and recognizer receive
// immutable snapshots and a cancelable context, never a list index or widget.
type recordedHistoryState struct {
	recordedProviders        []recordedProvider
	resolveRecorded          func(context.Context, recordedProvider) (recordedProvider, error)
	recordedCloudChoices     []recordedProvider
	recordedLocalChoices     []recordedProvider
	recordedLocalSequence    uint64
	recordedLocalLoaded      bool
	recordedLocalBusy        bool
	recordedAppleBusy        bool
	recordedStatus           string
	recordedCloudUnavailable bool
	recordedDeferred         bool
	discoveryID              uint64
	manual                   *manualHistoryJob
	recordedWorkers          int
	recordedQuitPending      bool
}

type manualHistoryJob struct {
	keepText      bool
	textEpoch     uint64
	recordID      string
	storeRevision dictationhistory.Revision
	kind, key     string
	ctx           context.Context
	cancel        context.CancelFunc
}

// A canceled retry owns the slot until its worker acknowledges cancellation.
// Manual work is identified by its job pointer, including when a row is retried.
func (s *shell) historyTranscribing() bool {
	return s.manual != nil || s.historyCancel != nil
}

// Start missing metadata only when a recording is available. The settings
// worker owns cloud readiness. Local manifests and Apple inventory complete
// independently, and neither worker opens a recognizer.
func (s *shell) refreshRecordedProviders() {
	if s.closing || s.recordedQuitPending || s.page != pageHistory || s.window == nil {
		return
	}
	if !slices.ContainsFunc(s.historyRows, historyPanelEntry.permitsRetranscription) {
		return
	}
	s.loadCloudProviderStatuses()
	s.prepareRecordedChoices(refreshAppleSpeechLocaleInventory, mygo.RunOnMain)
}

func (s *shell) prepareRecordedChoices(refreshApple func(context.Context) error, post func(func())) {
	var models []voicetools.ModelChoice
	var seq uint64
	local := s.voiceToolByID(localASRToolID)
	if local != nil {
		seq = local.sequence
		models = local.snapshot.Models
	}
	if s.recordedLocalSequence != seq {
		s.recordedLocalLoaded = false
		s.recordedLocalChoices = nil
		s.recordedLocalSequence = seq
	}
	if !s.recordedLocalLoaded && !s.recordedLocalBusy {
		if models != nil && !slices.ContainsFunc(models, func(m voicetools.ModelChoice) bool { return m.Ready && !m.NeedsManifest }) {
			s.recordedLocalLoaded = true
		} else {
			s.recordedLocalBusy = true
			s.recordedWorkers++
			models = slices.Clone(models)
			root, _ := localASRSettingsRoot(local)
			resources := s.offlineResources
			go func() {
				list := recordedLocalInventory(context.Background(), root, resources, models)
				post(func() {
					defer s.recordedWorkerDone()
					s.recordedLocalBusy = false
					if seq != s.recordedLocalSequence {
						s.refreshRecordedProviders()
						return
					}
					s.recordedLocalLoaded = true
					s.recordedLocalChoices = list
					s.publishRecordedProviders()
				})
			}()
		}
	}
	if _, err := appleSpeechSupportedLocales(); errors.Is(err, errAppleSpeechLocalesPending) && !s.recordedAppleBusy {
		s.recordedAppleBusy = true
		s.recordedWorkers++
		go func() {
			_ = refreshApple(context.Background())
			post(func() {
				defer s.recordedWorkerDone()
				s.recordedAppleBusy = false
				s.publishRecordedProviders()
			})
		}()
	}
	s.publishRecordedProviders()
}

func (s *shell) publishRecordedProviders() {
	if s.page != pageHistory || s.closing || s.recordedQuitPending {
		return
	}
	// Keep the active row's button slot stable while slow sources finish.
	if s.manual != nil {
		s.recordedDeferred = true
		return
	}
	list := slices.Clone(s.recordedLocalChoices)
	locales, err := appleSpeechSupportedLocales()
	if err == nil {
		var locale string
		if locale, err = selectedAppleSpeechRouteLocale(); err == nil {
			if p, ok := recordedAppleChoice(locale, locales); ok {
				list = append(list, p)
			}
		}
	}
	if s.cloudProviderStatusesLoaded {
		list = append(list, s.recordedCloudChoices...)
	}
	s.recordedProviders = list
	switch {
	case s.recordedLocalBusy || s.recordedAppleBusy || !s.cloudProviderStatusesLoaded || s.cloudProviderStatusesBusy || errors.Is(err, errAppleSpeechLocalesPending):
		s.recordedStatus = "正在检查其他引擎…"
	case s.recordedCloudUnavailable || err != nil && !errors.Is(err, applespeech.ErrUnsupported):
		s.recordedStatus = "部分引擎状态暂时不可用"
	default:
		s.recordedStatus = ""
	}
	if s.window != nil {
		s.window.Invalidate()
	}
}

func (s *shell) recordedWorkerDone() {
	s.recordedWorkers--
	if s.recordedQuitPending && s.recordedWorkers == 0 {
		s.recordedQuitPending = false
		mygo.App.Quit()
	}
}

func (s *shell) stopRecordedHistory() {
	s.discoveryID++
	s.recordedDeferred = false
	s.recordedStatus = ""
	s.recordedProviders = nil
	if s.historyCancel != nil {
		s.historyCancel()
	}
	s.cancelManualHistory()
}

func (s *shell) cancelManualHistory() {
	if job := s.manual; job != nil {
		job.cancel()
		s.manual = nil

		if s.recordedDeferred {
			s.recordedDeferred = false
			s.publishRecordedProviders()
		}
	}
}

func (s *shell) startManualHistory(id, key, generation string) {
	if s.closing || s.recordedQuitPending || s.page != pageHistory || s.historyTranscribing() || s.powerPaused() {
		return
	}
	selected, err := matchRecordedProvider(s.recordedProviders, key, generation)
	if err != nil {
		return
	}
	var row historyPanelEntry
	for _, r := range s.historyRows {
		if r.ID == id {
			row = r
			break
		}
	}
	if !row.permitsRetranscription() {
		return
	}
	if err := row.checkProvider(selected); err != nil {
		s.setHistoryError(recordingIssue(err))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), manualRecordedTimeout)
	job := &manualHistoryJob{keepText: s.preferencesState.value.KeepDictationText, textEpoch: s.historyTextEpoch, recordID: id, storeRevision: row.storeRevision, kind: selected.kind, key: selected.key, ctx: ctx, cancel: cancel}
	s.manual = job

	s.setHistoryError("")
	gate, resolve, post := s.dictationRecoveryGate(), s.resolveRecorded, s.audioPost
	if resolve == nil {
		resolve = resolveRecordedProvider
	}
	if post == nil {
		post = mygo.RunOnMain
	}
	s.recordedWorkers++
	if !s.queueHistory(func(store *dictationhistory.Store, err error) {
		var recording *dictationhistory.Recording
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			recording, err = store.OpenRecording(id)
		}
		if errors.Is(err, dictationhistory.ErrAudioNotFound) || err == nil &&
			(recording.Record.ID != id || recording.Record.ID != row.ID || !recording.Revision.Matches(row.storeRevision) ||
				recording.Transcript != row.savedTranscript() || recording.AudioIncomplete != row.RecordingIncomplete) {
			err = dictationhistory.ErrTranscriptConflict
		}
		// Revalidate after waiting for the recorded-PCM gate. A menu or
		// queued recovery may have outlived the provider's configuration.
		choice := selected
		var replacement []recordedProvider
		selected.recognize = func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
			p, err := resolve(ctx, choice)
			if err == nil && (p.key != key || p.generation != generation || p.recognize == nil) {
				if choice.kind == "local" && p.key == key && p.kind == choice.kind && p.recognize != nil {
					// The selected manifest already supplied fresh metadata.
					p.recognize = nil
					replacement = []recordedProvider{p}
				}
				err = errProviderChanged
			}
			if err != nil {
				return dictationFinal{}, err
			}
			if err := ctx.Err(); err != nil {
				return dictationFinal{}, err
			}
			if err := p.checkPCM(manualMode, samples); err != nil {
				return dictationFinal{}, err
			}
			return p.recognize(ctx, rate, samples)
		}
		go func() {
			var final dictationFinal
			if recording != nil {
				if err == nil {
					err = ctx.Err()
				}
				var data []byte
				if err == nil {
					data, err = recording.ReadWAV()
				}
				_ = recording.File.Close()
				if err == nil {
					final, err = transcribeHistoryWAV(ctx, gate, recording.AudioSampleRate, data, selected)
				}
				clear(data)
			}
			if err == nil && strings.TrimSpace(final.text) == "" {
				err = errInterruptedTranscriptionNoText
			}
			post(func() {
				if s.manual != job || err != nil || ctx.Err() != nil {
					defer s.recordedWorkerDone()
					if s.manual == job && job.kind == "local" && ctx.Err() == nil && errors.Is(err, errProviderChanged) {
						s.recordedLocalChoices = replaceRecordedChoice(s.recordedLocalChoices, key, replacement)
					}
					s.finishManualHistory(job, historyPanelEntry{}, errors.Join(err, ctx.Err()))
					return
				}
				if job.textEpoch != s.historyTextEpoch {
					defer s.recordedWorkerDone()
					s.finishManualHistory(job, historyPanelEntry{}, context.Canceled)
					return
				}
				s.commitManualHistory(job, recording.Record, selected, final.text, post)
			})
		}()
	}) {
		s.recordedWorkerDone()
		s.cancelManualHistory()
	}
}

func (s *shell) commitManualHistory(job *manualHistoryJob, original dictationhistory.Record, p recordedProvider, text string, post func(func())) {
	if !s.queueHistory(func(store *dictationhistory.Store, err error) {
		var updated dictationhistory.Record
		if err == nil && job.keepText {
			err = store.UpdateTranscriptIfCurrent(job.ctx, original, text, dictationhistory.TranscriptSourceManual, p.name, p.key)
		}
		if err == nil && !job.keepText && job.ctx != nil {
			err = job.ctx.Err()
		}
		if err == nil {
			updated, err = store.Get(job.recordID)
		}
		if err == nil && updated.ID != job.recordID {
			err = dictationhistory.ErrTranscriptConflict
		}
		row := historyRow(updated)
		if !job.keepText && err == nil {
			if job.ctx != nil && job.ctx.Err() != nil {
				err = job.ctx.Err()
			} else if !updated.Revision.Matches(original.Revision) || updated.Transcript != original.Transcript || !updated.HasAudio() {
				err = dictationhistory.ErrTranscriptConflict
			} else {
				row.temporary = true
				row.storedText = updated.Transcript
				row.Text = text
				row.manual = true
				row.retranscribedBy = p.name + "（仅本页）"
				row.TranscriptSource = "手动重转写（仅本页）"
			}
		}
		post(func() {
			defer s.recordedWorkerDone()
			s.finishManualHistory(job, row, err)
		})
	}) {
		s.recordedWorkerDone()
		s.cancelManualHistory()
	}
}

func (s *shell) finishManualHistory(job *manualHistoryJob, row historyPanelEntry, err error) {
	if s.manual != job {
		return
	}
	s.cancelManualHistory()
	if s.closing {
		return
	}
	switch {
	case err == nil:
		found := false
		baseStillCurrent := false
		for _, current := range s.historyRows {
			if current.ID == job.recordID {
				found = true
				baseStillCurrent = current.storeRevision.Matches(job.storeRevision)
				break
			}
		}
		if !found {
			return
		}
		if !baseStillCurrent {
			s.setHistoryError("记录已更改，未替换文字。")
			return
		}
		if !job.keepText && job.textEpoch != s.historyTextEpoch {
			return
		}
		s.mergeHistoryRowWithRevision(row, true)
		s.setHistoryError("")
	case errors.Is(err, errProviderChanged):
		s.setHistoryError("引擎配置已更新，请重新选择。")
		switch job.kind {
		case "local":
			s.publishRecordedProviders()
			return
		case recordedCloudKind:
			if s.window != nil {
				s.refreshCloudProviderStatuses(job.key)
			}
			return
		}
		s.refreshRecordedProviders()
	case errors.Is(err, dictationhistory.ErrTranscriptConflict):
		s.setHistoryError("记录已更改，未替换文字。")
	case recordingIssue(err) != "":
		s.setHistoryError(recordingIssue(err))
	case errors.Is(err, openaispeech.ErrRateLimited):
		s.setHistoryError("服务请求过于频繁，已保留原稿。")
	case errors.Is(err, errOfflineBusy):
		s.setHistoryError("离线识别正在使用中，请稍后重试。")
	case errors.Is(err, context.Canceled):
		s.setHistoryError("")
	default:
		s.setHistoryError("重新转写未完成，已保留原稿。")
	}
}

func recordingIssue(err error) string {
	switch {
	case errors.Is(err, errRecordingTooShort):
		return "录音过短"
	case errors.Is(err, errRecordingTooLong):
		return "录音超出时长上限"
	case errors.Is(err, errRecordingTooLarge):
		return "录音超出文件大小上限"
	case errors.Is(err, errInterruptedTranscriptionEmpty):
		return "录音为空"
	case errors.Is(err, errInterruptedTranscriptionSilent):
		return "录音为静音，未发送"
	case errors.Is(err, errRecordingUnsupported):
		return "不支持录后转写"
	case errors.Is(err, dictationhistory.ErrInvalidWAV):
		return "录音为空或格式不支持"
	}
	return ""
}
