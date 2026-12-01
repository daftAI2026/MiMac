package main

import (
	"io"
	"testing"
	"time"

	"mimac.local/mimac/internal/dictationhistory"
)

type testHistoryPlaybackPlayer struct {
	playCalls, closeCalls, removeCalls int
	ended                              func()
	reader                             io.Closer
}

func (p *testHistoryPlaybackPlayer) Play() { p.playCalls++ }
func (p *testHistoryPlaybackPlayer) OnEnd(fn func()) func() {
	p.ended = fn
	return func() { p.removeCalls++ }
}
func (p *testHistoryPlaybackPlayer) Close() {
	p.closeCalls++
	if p.reader != nil {
		_ = p.reader.Close()
	}
}

func TestHistoryPlaybackTogglesAndReleasesCurrentPlayer(t *testing.T) {
	h := newHistoryPlaybackHarness(t)
	id := h.ids[0]
	h.shell.playHistoryRecording(id)
	if h.shell.historyPlayback.playingID != id || len(h.jobs) != 1 {
		t.Fatal("play action did not bind a pending recording load")
	}
	h.runJob(0)
	h.runMain()
	if len(h.players) != 1 || h.players[0].playCalls != 1 || h.shell.historyPlayback.playingID != id {
		t.Fatalf("loaded playback = players=%d state=%+v", len(h.players), h.shell.historyPlayback)
	}

	h.shell.playHistoryRecording(id)
	if h.shell.historyPlayback.playingID != "" || h.players[0].closeCalls != 1 || h.players[0].removeCalls != 1 {
		t.Fatalf("toggle stop did not release the active player: state=%+v player=%+v", h.shell.historyPlayback, h.players[0])
	}
}

func TestHistoryPlaybackIgnoresStaleLoadAndEndCallbacks(t *testing.T) {
	h := newHistoryPlaybackHarness(t)
	first, second := h.ids[0], h.ids[1]
	h.shell.playHistoryRecording(first)
	h.runJob(0) // Its result is waiting on the main thread.
	h.shell.playHistoryRecording(second)
	h.runMain() // The old result must not open a stream or clear the new ID.
	if len(h.players) != 0 || h.shell.historyPlayback.playingID != second {
		t.Fatalf("stale load changed playback state: players=%d state=%+v", len(h.players), h.shell.historyPlayback)
	}
	h.runJob(1)
	h.runMain()
	if len(h.players) != 1 || h.players[0].playCalls != 1 || h.shell.historyPlayback.playingID != second {
		t.Fatalf("current load did not start: players=%d state=%+v", len(h.players), h.shell.historyPlayback)
	}

	oldEnd := h.players[0].ended
	h.shell.playHistoryRecording(first)
	oldEnd()
	h.runMain()
	if h.shell.historyPlayback.playingID != first {
		t.Fatalf("late end callback cleared a newer selection: state=%+v", h.shell.historyPlayback)
	}
	h.runJob(2)
	h.runMain()
	if len(h.players) != 2 || h.players[1].playCalls != 1 || h.shell.historyPlayback.playingID != first {
		t.Fatalf("new selection did not remain active: players=%d state=%+v", len(h.players), h.shell.historyPlayback)
	}
	h.players[1].ended()
	h.runMain()
	if h.shell.historyPlayback.playingID != "" || h.players[1].closeCalls != 1 {
		t.Fatalf("natural end did not retire the stream: state=%+v player=%+v", h.shell.historyPlayback, h.players[1])
	}
}

func TestStopHistoryPlaybackWithoutActivityIsInert(t *testing.T) {
	s := &shell{}
	s.stopHistoryPlayback()
	if s.historyPlayback.sequence != 0 || s.historyPlayback.openStream != nil || s.historyPlayback.postMain != nil {
		t.Fatalf("inert stop initialized or changed state: %+v", s.historyPlayback)
	}
}

type historyPlaybackHarness struct {
	shell   *shell
	store   *dictationhistory.Store
	ids     []string
	jobs    []func(*dictationhistory.Store, error)
	main    []func()
	players []*testHistoryPlaybackPlayer
}

func newHistoryPlaybackHarness(t *testing.T) *historyPlaybackHarness {
	t.Helper()
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h := &historyPlaybackHarness{store: store}
	for i := 0; i < 2; i++ {
		id, err := dictationhistory.NewID()
		if err != nil {
			t.Fatal(err)
		}
		h.ids = append(h.ids, id)
		started := time.Now().Add(time.Duration(i) * time.Second)
		if err := store.Save(dictationhistory.Record{ID: id, StartedAt: started, EndedAt: started.Add(time.Second)},
			&dictationhistory.WAV{SampleRate: 16000, Samples: []int16{0, 0, 0, 0}}); err != nil {
			t.Fatal(err)
		}
	}
	state := historyPlaybackState{
		queue: func(job func(*dictationhistory.Store, error)) bool {
			h.jobs = append(h.jobs, job)
			return true
		},
		postMain: func(job func()) { h.main = append(h.main, job) },
		openStream: func(reader io.ReadSeeker) (historyPlaybackPlayer, error) {
			position, err := reader.Seek(0, io.SeekCurrent)
			if err != nil || position != 0 {
				t.Fatalf("WAV stream position = %d, %v; want start", position, err)
			}
			closer, ok := reader.(io.Closer)
			if !ok {
				t.Fatal("WAV reader does not implement io.Closer")
			}
			player := &testHistoryPlaybackPlayer{reader: closer}
			h.players = append(h.players, player)
			return player, nil
		},
	}
	h.shell = &shell{dictationHistoryState: dictationHistoryState{historyPlayback: state}}
	h.shell.page = pageHistory
	return h
}

func (h *historyPlaybackHarness) runJob(index int) {
	h.jobs[index](h.store, nil)
}

func (h *historyPlaybackHarness) runMain() {
	for len(h.main) > 0 {
		job := h.main[0]
		h.main = h.main[1:]
		job()
	}
}
