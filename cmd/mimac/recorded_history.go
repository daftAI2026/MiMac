package main

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
)

// Only the main thread owns this state. The store queue and recognizer receive
// immutable snapshots and a cancelable context, never a list index or widget.
type recordedHistoryState struct {
	recordedProviders   []recordedProvider
	discoverRecorded    func(context.Context) []recordedProvider
	discoveryCancel     context.CancelFunc
	discoveryID         uint64
	manualID            uint64
	manual              *manualHistoryJob
	recordedWorkers     int
	recordedQuitPending bool
}

type manualHistoryJob struct {
	id       uint64
	recordID string
	local    bool
	ctx      context.Context
	cancel   context.CancelFunc
}

func (s *shell) recordedDiscovery() func(context.Context) []recordedProvider {
	if s.discoverRecorded != nil {
		return s.discoverRecorded
	}
	return discoverRecordedProviders
}

func (s *shell) refreshRecordedProviders() {
	if s.closing || s.recordedQuitPending || s.page != pageHistory || s.window == nil {
		return
	}
	if s.discoveryCancel != nil {
		s.discoveryCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.discoveryCancel = cancel
	s.discoveryID++
	id, discover := s.discoveryID, s.recordedDiscovery()
	s.recordedWorkers++
	go func() {
		providers := discover(ctx)
		for i := range providers {
			providers[i].recognize = nil
		}
		mygo.RunOnMain(func() {
			defer s.recordedWorkerDone()
			defer cancel()
			if ctx.Err() != nil || id != s.discoveryID {
				return
			}
			s.discoveryCancel = nil
			s.recordedProviders = providers
			if s.window != nil {
				s.window.Invalidate()
			}
		})
	}()
}

func (s *shell) recordedWorkerDone() {
	s.recordedWorkers--
	if s.recordedQuitPending && s.recordedWorkers == 0 {
		s.recordedQuitPending = false
		mygo.App.Quit()
	}
}

func (s *shell) stopRecordedHistory() {
	if s.discoveryCancel != nil {
		s.discoveryCancel()
		s.discoveryCancel = nil
	}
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
		s.historyTranscribing = false
	}
}

func (s *shell) startManualHistory(id, key, generation string) {
	if s.closing || s.recordedQuitPending || s.page != pageHistory || s.historyTranscribing || s.powerPaused() {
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
	s.manualID++
	job := &manualHistoryJob{id: s.manualID, recordID: id, local: selected.kind == "local", ctx: ctx, cancel: cancel}
	s.manual = job
	s.historyTranscribing = true
	s.setHistoryError("")
	gate, discover, post := s.dictationRecoveryGate(), s.recordedDiscovery(), s.audioPost
	if post == nil {
		post = mygo.RunOnMain
	}
	s.recordedWorkers++
	if !s.queueHistory(func(store *dictationhistory.Store, err error) {
		var original dictationhistory.Record
		var data []byte
		var rate int
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			original, err = store.Get(id)
		}
		if err == nil && (!original.HasAudio || original.Transcript != row.Text || original.AudioIncomplete != row.RecordingIncomplete) {
			err = dictationhistory.ErrTranscriptConflict
		}
		if err == nil {
			data, rate, err = store.ReadWAV(id)
		}
		// Revalidate after waiting for the recorded-PCM gate. A menu or
		// queued recovery may have outlived the provider's configuration.
		selected.recognize = func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
			p, err := matchRecordedProvider(discover(ctx), key, generation)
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
			if err == nil {
				final, err = transcribeHistoryWAV(ctx, gate, rate, data, selected)
			}
			clear(data)
			if err == nil && strings.TrimSpace(final.text) == "" {
				err = errInterruptedTranscriptionNoText
			}
			post(func() {
				if s.manual != job || err != nil || ctx.Err() != nil {
					defer s.recordedWorkerDone()
					s.finishManualHistory(job, historyPanelEntry{}, errors.Join(err, ctx.Err()))
					return
				}
				s.commitManualHistory(job, original, selected, final.text, post)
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
		if err == nil {
			err = store.UpdateTranscriptIfCurrent(job.ctx, original, text, dictationhistory.TranscriptSourceManual, p.name, p.key)
		}
		if err == nil {
			updated, err = store.Get(job.recordID)
		}
		row := s.historyJobs.panelRow(updated)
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
	if s.manual != job || s.manualID != job.id {
		return
	}
	s.cancelManualHistory()
	if s.closing {
		return
	}
	switch {
	case err == nil:
		s.mergeHistoryRowWithRevision(row, true)
		s.setHistoryError("")
	case errors.Is(err, errProviderChanged):
		s.setHistoryError("引擎配置已更新，请重新选择。")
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
