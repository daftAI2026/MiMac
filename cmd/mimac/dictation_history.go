package main

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

// Each physical press captures its tool and retention choices before audio starts.
// Switching tools or toggling retention cannot reattribute an older result.
type historyPress struct {
	token                 bridge.SessionToken
	released              atomic.Bool
	awaitingCommit        atomic.Bool
	observed              context.Context
	cancel                context.CancelFunc
	finalText             string
	finalSource           dictationhistory.TranscriptSource
	saved                 bool
	id, toolID, toolName  string
	start                 time.Time
	text, audio, direct   bool
	textEpoch, audioEpoch uint64
}

type dictationCommitWatcher func(context.Context, func() bool, func(string), func(string), func(bool))

type dictationHistoryState struct {
	historyObserved                     *historyPress
	historyList                         ui.ListState
	historyNext                         *dictationhistory.Cursor
	historyReadSequence                 uint64
	historyRows                         []historyPanelEntry
	historyPlayback                     historyPlaybackState
	historyError                        string
	historyLoading, historyTranscribing bool
	historyTextEpoch, historyAudioEpoch uint64
	historyJobs                         chan func(*dictationhistory.Store, error)
	historyDone                         chan struct{}
	historyCancel                       context.CancelFunc
}

func (s *shell) beginHistoryPress(token bridge.SessionToken) *historyPress {
	return s.beginHistoryPressWithObserver(token, textoutput.WatchDictationCommitWithEligibility)
}

func (s *shell) beginHistoryPressWithObserver(token bridge.SessionToken, watch dictationCommitWatcher) *historyPress {
	s.stopHistoryObservation()
	prefs := s.preferencesState.value
	tool := s.selectedVoiceTool()
	native := voiceToolUsesNativeMarkedText(tool) && tool.id == s.liveAudio.toolID && token.Device().Generation() == s.liveAudio.generation
	captions := s.voiceOverlay.interim.PartialsEnabled()
	if !prefs.KeepDictationText && !prefs.KeepDictationAudio && !(native && captions) {
		return nil
	}
	press := &historyPress{token: token, start: time.Now(), text: prefs.KeepDictationText, audio: prefs.KeepDictationAudio,
		textEpoch: s.historyTextEpoch, audioEpoch: s.historyAudioEpoch}
	if press.audio || press.text {
		id, err := dictationhistory.NewID()
		if err != nil {
			press.audio, press.text = false, false
			s.setHistoryError("无法创建本次听写记录")
		} else {
			press.id = id
		}
	}
	if tool != nil {
		press.toolID, press.toolName, press.direct = tool.id, tool.name, tool.directText
	}
	if native && (press.text || captions) {
		press.observed, press.cancel = context.WithCancel(context.Background())
		s.historyObserved = press
		post := s.audioPost
		if post == nil {
			post = mygo.RunOnMain
		}
		var onEligibility func(bool)
		if c := s.audioSession.localCaptionFor(token); c != nil {
			onEligibility = c.SetEligible
		}
		watch(press.observed, press.released.Load, func(draft string) {
			s.voiceOverlay.interim.publish(press.observed, token, "", draft)
		}, func(text string) {
			post(func() {
				if !s.closing && press.observed.Err() == nil && s.historyObserved == press {
					s.acceptDictationFinal(token, press, text, dictationhistory.TranscriptSourceEditorCommit)
				}
			})
		}, onEligibility)
	}
	return press
}

func (s *shell) setHistoryError(message string) {
	s.historyError = message
	if s.page == pageHistory && s.window != nil {
		s.window.Invalidate()
	}
}

// Only the worker touches the store. Opening, encoding and syncing files never
// take the audio or UI thread. Accepted writes finish, in order, during quit.
func (s *shell) queueHistory(work func(*dictationhistory.Store, error)) bool {
	if s.closing {
		return false
	}
	if s.historyJobs == nil {
		path, err := hostDataPath("DictationHistory")
		if err != nil {
			s.setHistoryError("听写记录目录不可用")
			return false
		}
		s.historyJobs = make(chan func(*dictationhistory.Store, error), 4)
		s.historyDone = make(chan struct{})
		go func(jobs <-chan func(*dictationhistory.Store, error), done chan<- struct{}) {
			defer close(done)
			var store *dictationhistory.Store
			for job := range jobs {
				var err error
				if store == nil {
					store, err = dictationhistory.Open(path, dictationhistory.Options{})
				}
				job(store, err)
			}
		}(s.historyJobs, s.historyDone)
	}
	select {
	case s.historyJobs <- work:
		return true
	default:
		s.setHistoryError("听写记录正忙，本次操作未保存")
		return false
	}
}

func (s *shell) storeHistoryCompletion(press *historyPress, c audiosession.Completion) {
	if press == nil {
		if c.Recording != nil {
			clear(c.Recording.Samples)
		}
		return
	}
	awaitingCommit := c.Err == nil && !c.CleanupFailed
	press.awaitingCommit.Store(awaitingCommit)
	if press.cancel != nil {
		if !awaitingCommit {
			press.cancel()
		} else {
			time.AfterFunc(2*time.Second, func() {
				press.awaitingCommit.Store(false)
				press.cancel()
			})
		}
	}

	prefs := s.preferencesState.value
	text := press.text && prefs.KeepDictationText && press.textEpoch == s.historyTextEpoch
	audio := press.audio && prefs.KeepDictationAudio && press.audioEpoch == s.historyAudioEpoch
	if (!audio || press.id == "") && c.Recording != nil {
		clear(c.Recording.Samples)
	}
	if press.id == "" || (!text && !audio) {
		press.finalText = ""
		return
	}
	if c.Err != nil && !c.SourcePCMRead && press.finalText == "" && !hasRetainedInterruptedRecording(c.Recording) && !hasRetainedInterruptedRecording(c.ReceiverPCM) {
		return
	}
	r := dictationhistory.Record{ID: press.id, StartedAt: press.start, EndedAt: time.Now(), CreatedAt: press.start,
		ToolID: press.toolID, ToolName: press.toolName, TranscriptState: dictationhistory.TranscriptUnavailable}
	switch {
	case text && press.finalText != "":
		r.Transcript, r.TranscriptState, r.TranscriptSource = press.finalText, dictationhistory.TranscriptAvailable, press.finalSource
	case text && !press.direct && c.Err == nil:
		r.TranscriptState = dictationhistory.TranscriptUnobservedInputMethod
	}
	press.finalText = ""
	var wav *dictationhistory.WAV
	if audio {
		if pcm := c.Recording; hasRetainedInterruptedRecording(pcm) {
			wav = &dictationhistory.WAV{SampleRate: pcm.SampleRate, Samples: pcm.Samples}
		} else if recovered, ok := snapshotInterruptedRecording(c.ReceiverPCM); ok {
			wav = &dictationhistory.WAV{SampleRate: recovered.sampleRate, Samples: recovered.samples}
		}
	}
	press.saved = s.queueHistory(func(store *dictationhistory.Store, err error) {
		if wav != nil {
			defer clear(wav.Samples)
		}
		if err == nil {
			err = store.Save(r, wav)
		}
		s.historyMutationFinished(store, r.ID, false, err)
	})
	if !press.saved && wav != nil {
		clear(wav.Samples)
	}
}

// Apply a single committed change. A long scroll position survives a new
// dictation, retranscription, or deletion without rereading older pages.
func (s *shell) historyMutationFinished(store *dictationhistory.Store, id string, removed bool, err error) {
	var row historyPanelEntry
	if err == nil && !removed {
		var record dictationhistory.Record
		record, err = store.Get(id)
		row = historyRow(record)
	}
	post := s.audioPost
	if post == nil {
		post = mygo.RunOnMain
	}
	post(func() {
		if s.closing || errors.Is(err, dictationhistory.ErrRecordNotFound) {
			return
		}
		if err != nil {
			s.setHistoryError("听写记录未能保存更改")
			return
		}
		if s.page != pageHistory || s.window == nil {
			return
		}
		if removed {
			for i, entry := range s.historyRows {
				if entry.ID == id {
					s.historyRows = slices.Delete(s.historyRows, i, i+1)
					break
				}
			}
		} else {
			s.mergeHistoryRow(row)
		}
		s.window.Invalidate()
	})
}

// A change older than the loaded range will appear as soon as the user
// scrolls to its page. Rows are ordered by the same key as the store cursor.
func (s *shell) mergeHistoryRow(row historyPanelEntry) {
	at := sort.Search(len(s.historyRows), func(i int) bool {
		e := s.historyRows[i]
		return e.CreatedAt.Before(row.CreatedAt) || e.CreatedAt.Equal(row.CreatedAt) && e.ID <= row.ID
	})
	if at < len(s.historyRows) && s.historyRows[at].ID == row.ID {
		s.historyRows[at] = row
	} else if cursor := s.historyNext; cursor == nil || row.CreatedAt.After(cursor.StartedAt) ||
		row.CreatedAt.Equal(cursor.StartedAt) && row.ID >= cursor.ID {
		s.historyRows = slices.Insert(s.historyRows, at, row)
	}
}

func (s *shell) updateHistoryTranscript(p *historyPress, text string, source dictationhistory.TranscriptSource) {
	if p == nil || !p.text || !s.preferencesState.value.KeepDictationText || s.historyTextEpoch != p.textEpoch {
		return
	}
	s.queueHistory(func(store *dictationhistory.Store, err error) {
		if err == nil {
			err = store.UpdateTranscript(p.id, text, source)
		}
		s.historyMutationFinished(store, p.id, false, err)
	})
}

func historyRow(r dictationhistory.Record) historyPanelEntry {
	row := historyPanelEntry{ID: r.ID, CreatedAt: r.StartedAt, ToolName: r.ToolName, Text: r.Transcript, RecordingAvailable: r.HasAudio}
	switch r.TranscriptSource {
	case dictationhistory.TranscriptSourceEditorCommit:
		row.EditorConfirmed = true
		row.TranscriptSource = r.ToolName + "（编辑器确认）"
	case dictationhistory.TranscriptSourceProvider:
		row.TranscriptSource = r.ToolName
	case dictationhistory.TranscriptSourceUserLocal:
		row.TranscriptSource = "Apple 本机转写"
	}
	if r.TranscriptState == dictationhistory.TranscriptUnobservedInputMethod {
		row.DeliveryStatus = "本次听写尚未取得文字"
		if r.HasAudio {
			row.DeliveryStatus = "已保留录音，尚未取得文字"
		}
	}
	return row
}

func (s *shell) refreshHistoryPanel() {
	s.readHistoryPage(nil)
}

func (s *shell) readHistoryPage(before *dictationhistory.Cursor) {
	win := s.window
	if s.closing || s.page != pageHistory || win == nil || s.historyLoading {
		return
	}
	s.historyReadSequence++
	sequence := s.historyReadSequence
	s.historyLoading = true
	if !s.queueHistory(func(store *dictationhistory.Store, err error) {
		var rows []historyPanelEntry
		var next *dictationhistory.Cursor
		if err == nil {
			var records []dictationhistory.Record
			records, next, err = store.ListPage(before, historyPageSize)
			for _, record := range records {
				rows = append(rows, historyRow(record))
			}
		}
		mygo.RunOnMain(func() {
			if s.closing || s.window != win || s.page != pageHistory || s.historyReadSequence != sequence {
				return
			}
			s.historyLoading = false
			if err != nil {
				s.setHistoryError("暂时无法读取听写记录")
				return
			}
			if before == nil {
				s.historyRows = rows
			} else {
				s.historyRows = append(s.historyRows, rows...)
			}
			s.historyNext = next
			if s.historyError == "暂时无法读取听写记录" {
				s.historyError = ""
			}
			win.Invalidate()
		})
	}) {
		s.historyLoading = false
	}
}

func (s *shell) setHistoryRetention(voice, enabled bool) {
	prefs := s.preferencesState.value
	if voice {
		if prefs.KeepDictationAudio == enabled {
			return
		}
		prefs.KeepDictationAudio = enabled
	} else {
		if prefs.KeepDictationText == enabled {
			return
		}
		prefs.KeepDictationText = enabled
	}
	if err := s.savePreferences(prefs); err != nil {
		s.setHistoryError("保存选项失败")
		return
	}
	if voice {
		s.historyAudioEpoch++
	} else {
		s.historyTextEpoch++
		if p := s.historyObserved; p != nil {
			p.text, p.finalText = false, ""
			if !s.voiceOverlay.interim.PartialsEnabled() {
				s.stopHistoryObservation()
			}
		}
	}
	s.setHistoryError("")
}

func (s *shell) historyPanelActions() historyPanelActions {
	return historyPanelActions{
		Snapshot: func() historyPanelSnapshot {
			p := s.preferencesState.value
			return historyPanelSnapshot{TextEnabled: p.KeepDictationText, AudioEnabled: p.KeepDictationAudio, Loading: s.historyLoading,
				Busy: s.historyTranscribing, Error: s.historyError, PlayingID: s.historyPlayback.playingID, Entries: s.historyRows}
		},
		CopyText: func(id string) {
			for _, r := range s.historyRows {
				if r.ID == id && r.Text != "" {
					if err := mygo.Clipboard.Write(transfer.TextData(r.Text)); err != nil {
						s.setHistoryError("复制文字失败")
					}
					return
				}
			}
		},
		PlayRecording: s.playHistoryRecording,
		DeleteEntry: func(id string) {
			if s.historyPlayback.playingID == id {
				s.stopHistoryPlayback()
			}
			s.queueHistory(func(store *dictationhistory.Store, err error) {
				if err == nil {
					err = store.Delete(id)
				}
				s.historyMutationFinished(store, id, true, err)
			})
		},
		TranscribeWithApple: s.transcribeHistoryRecording,
	}
}

func (s *shell) transcribeHistoryRecording(id string) {
	if s.historyTranscribing {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.historyTranscribing, s.historyCancel = true, cancel
	s.setHistoryError("")
	if !s.queueHistory(func(store *dictationhistory.Store, err error) {
		var data []byte
		var rate int
		if err == nil {
			data, rate, err = store.ReadWAV(id)
		}
		go func() {
			defer cancel()
			var text string
			if err == nil {
				text, err = transcribeHistoryWAV(ctx, rate, data)
			}
			clear(data)
			mygo.RunOnMain(func() {
				if s.closing {
					return
				}
				s.historyTranscribing, s.historyCancel = false, nil
				if err != nil || text == "" {
					s.setHistoryError("无法用已安装的 Apple 语音模型转写此录音")
					return
				}
				s.queueHistory(func(store *dictationhistory.Store, err error) {
					if err == nil {
						err = store.UpdateTranscript(id, text, dictationhistory.TranscriptSourceUserLocal)
					}
					s.historyMutationFinished(store, id, false, err)
				})
			})
		}()
	}) {
		cancel()
		s.historyCancel = nil
		s.historyTranscribing = false
	}
}

// ReadWAV returns the store's validated, canonical PCM16 mono file.
func transcribeHistoryWAV(ctx context.Context, rate int, b []byte) (string, error) {
	if len(b) <= pcmWAVHeaderSize || (len(b)-pcmWAVHeaderSize)%2 != 0 {
		return "", errors.New("invalid recording")
	}
	pcm := make([]int16, (len(b)-pcmWAVHeaderSize)/2)
	defer clear(pcm)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(b[pcmWAVHeaderSize+i*2:]))
	}
	return transcribeWithInstalledModel(ctx, rate, pcm)
}

func (s *shell) stopHistoryObservation() {
	if old := s.historyObserved; old != nil {
		old.cancel()
		s.historyObserved = nil
	}
}
