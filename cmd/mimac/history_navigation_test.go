package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
)

func TestHistoryIsReachableFromMainSidebarAndKeepsOlderEntries(t *testing.T) {
	s := &shell{}
	s.page = pageVoice
	s.navigationSymbols = make(map[symbolKey]*ui.Bitmap)
	for _, entry := range sidebarEntries {
		s.navigationSymbols[symbolKey{name: entry.symbol, size: sidebarIconSize, sidebar: true}] = nil
	}
	view := ui.NewTester(s.settings, 900, 660)
	if err := view.Click(string(pageHistory)); err != nil {
		t.Fatal(err)
	}
	if s.page != pageHistory {
		t.Fatalf("sidebar selected %q", s.page)
	}
	for i := range 3 * historyPageSize {
		id := fmt.Sprintf("synthetic-%d", i)
		s.historyRows = append(s.historyRows, historyPanelEntry{ID: id, Text: id})
	}
	s.historyRows[1].Text = ""
	s.historyRows[1].RecordingAvailable = true
	view.Frame()
	for _, label := range []string{"复制文字", "synthetic-0", "仅录音", "播放录音"} {
		if !slices.Contains(view.Texts(), label) {
			t.Errorf("history did not render %q", label)
		}
	}
	if slices.Contains(view.Texts(), s.historyRows[historyPageSize].Text) {
		t.Fatal("older entry rendered before paging")
	}
	if view.HasText("保存最终文字") || view.HasText("保留录音") {
		t.Fatal("retention preferences belong in General")
	}
	if slices.Contains(view.Texts(), "显示更早的记录") {
		t.Fatal("history should continue on scroll")
	}
	scrollTo := func(label string, delta float32) {
		t.Helper()
		for range 60 {
			if slices.Contains(view.Texts(), label) {
				return
			}
			view.Scroll(600, 400, 0, delta)
		}
		t.Fatalf("scroll did not reach %s", label)
	}
	scrollTo(s.historyRows[historyPageSize].Text, 180)
	first, _ := s.historyList.Visible()
	if first < 1 {
		t.Fatal("history list did not scroll away from its header")
	}
	anchor := s.historyRows[first].ID
	s.historyRows = slices.Insert(s.historyRows, 0, historyPanelEntry{ID: "new-record", Text: "new dictation"})
	view.Frame()
	first, _ = s.historyList.Visible()
	if first < 1 || s.historyRows[first].ID != anchor {
		t.Fatalf("new dictation moved the reading position from %s", anchor)
	}
	scrollTo(s.historyRows[0].Text, -180)
	s.navigateHistory(-1)
	if s.page != pageVoice || len(s.historyRows) != 0 {
		t.Fatal("leaving history retained its visible records")
	}
	s.navigateHistory(1)
	if s.page != pageHistory {
		t.Fatal("forward did not return to main-window history")
	}
}

func TestHistoryChangesKeepPageCursorAndTieOrder(t *testing.T) {
	now := time.Now()
	s := &shell{}
	s.historyNext = &dictationhistory.Cursor{StartedAt: now, ID: "b"}
	s.historyRows = []historyPanelEntry{{ID: "d", CreatedAt: now}}
	for _, id := range []string{"a", "c", "b", "c"} {
		s.mergeHistoryRow(historyPanelEntry{ID: id, CreatedAt: now, Text: "updated"})
	}
	if len(s.historyRows) != 3 || s.historyRows[0].ID != "d" || s.historyRows[1].ID != "c" || s.historyRows[2].ID != "b" {
		t.Fatalf("live changes lost or duplicated a record at a page boundary: %#v", s.historyRows)
	}
	s.historyNext = nil
	s.mergeHistoryRow(historyPanelEntry{ID: "a", CreatedAt: now})
	if len(s.historyRows) != 4 || s.historyRows[3].ID != "a" {
		t.Fatal("complete list discarded its oldest item")
	}
}
