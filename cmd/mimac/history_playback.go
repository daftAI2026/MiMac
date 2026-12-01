package main

import (
	"errors"
	"io"
	"os"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/audio"
	"mimac.local/mimac/internal/dictationhistory"
)

const historyPlaybackErrorText = "无法播放此录音"

type historyPlaybackPlayer interface {
	Play()
	OnEnd(func()) func()
	Close()
}

type historyPlaybackState struct {
	sequence  uint64
	playingID string
	player    historyPlaybackPlayer
	removeEnd func()

	openStream func(io.ReadSeeker) (historyPlaybackPlayer, error)
	postMain   func(func())
	queue      func(func(*dictationhistory.Store, error)) bool
}

func (s *shell) ensureHistoryPlayback() {
	if s == nil {
		return
	}
	if s.historyPlayback.openStream == nil {
		s.historyPlayback.openStream = func(reader io.ReadSeeker) (historyPlaybackPlayer, error) {
			player, err := audio.OpenStream(reader)
			if err != nil {
				return nil, err
			}
			return player, nil
		}
	}
	if s.historyPlayback.postMain == nil {
		if s.audioPost != nil {
			s.historyPlayback.postMain = s.audioPost
		} else {
			s.historyPlayback.postMain = func(work func()) { mygo.RunOnMain(work) }
		}
	}
}

// playHistoryRecording toggles the selected row and loads the private WAV on
// the history worker. A sequence binds every asynchronous result to one press
// of the row action.
func (s *shell) playHistoryRecording(id string) {
	if s == nil || s.closing || s.page != pageHistory || id == "" {
		return
	}
	s.ensureHistoryPlayback()
	if s.historyPlayback.playingID == id {
		s.stopHistoryPlayback()
		return
	}
	state := &s.historyPlayback
	if state.playingID != "" || state.player != nil {
		s.stopHistoryPlayback()
	}
	state.sequence++
	state.playingID = id
	sequence := state.sequence
	s.clearHistoryPlaybackError()
	s.invalidateHistoryPlayback()

	enqueue := state.queue
	if enqueue == nil {
		enqueue = s.queueHistory
	}
	if !enqueue(func(store *dictationhistory.Store, err error) {
		var file *os.File
		if err == nil {
			if store == nil {
				err = errors.New("dictationhistory: unavailable store")
			} else {
				file, err = store.OpenAudioWAV(id)
			}
		}
		state.postMain(func() {
			if !s.historyPlaybackMatches(sequence, id) || s.closing {
				if file != nil {
					_ = file.Close()
				}
				return
			}
			if err != nil || file == nil {
				if file != nil {
					_ = file.Close()
				}
				s.failHistoryPlayback(sequence, id)
				return
			}
			s.startHistoryPlayback(sequence, id, file)
		})
	}) {
		s.failHistoryPlayback(sequence, id)
	}
}

func (s *shell) startHistoryPlayback(sequence uint64, id string, file *os.File) {
	if file == nil {
		return
	}
	if s == nil || s.closing || !s.historyPlaybackMatches(sequence, id) {
		_ = file.Close()
		return
	}
	player, err := s.historyPlayback.openStream(file)
	if err != nil || player == nil {
		_ = file.Close()
		s.failHistoryPlayback(sequence, id)
		return
	}
	if s.closing || !s.historyPlaybackMatches(sequence, id) {
		player.Close()
		return
	}
	state := &s.historyPlayback
	state.player = player
	state.removeEnd = player.OnEnd(func() {
		state.postMain(func() {
			if s.historyPlaybackMatches(sequence, id) {
				s.stopHistoryPlayback()
			}
		})
	})
	player.Play()
	s.invalidateHistoryPlayback()
}

func (s *shell) historyPlaybackMatches(sequence uint64, id string) bool {
	return s != nil && s.historyPlayback.sequence == sequence && s.historyPlayback.playingID == id
}

func (s *shell) failHistoryPlayback(sequence uint64, id string) {
	if !s.historyPlaybackMatches(sequence, id) {
		return
	}
	s.stopHistoryPlayback()
	s.setHistoryError(historyPlaybackErrorText)
}

func (s *shell) clearHistoryPlaybackError() {
	if s.historyError == historyPlaybackErrorText {
		s.setHistoryError("")
	}
}

func (s *shell) invalidateHistoryPlayback() {
	if s != nil && !s.closing && s.page == pageHistory && s.window != nil && !s.window.IsDestroyed() {
		s.window.Invalidate()
	}
}

// stopHistoryPlayback invalidates a pending file load as well as closing the
// current player. OnEnd callbacks already in flight carry the old sequence.
func (s *shell) stopHistoryPlayback() {
	if s == nil {
		return
	}
	state := &s.historyPlayback
	if state.playingID == "" && state.player == nil && state.removeEnd == nil {
		return
	}
	s.ensureHistoryPlayback()
	state.sequence++
	state.playingID = ""
	player, removeEnd := state.player, state.removeEnd
	state.player, state.removeEnd = nil, nil
	if removeEnd != nil {
		removeEnd()
	}
	if player != nil {
		player.Close()
	}
	s.invalidateHistoryPlayback()
}
