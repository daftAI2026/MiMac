package main

import (
	"fmt"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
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
	for i := range historyPageSize + 1 {
		id := fmt.Sprintf("synthetic-%d", i)
		s.historyRows = append(s.historyRows, historyPanelEntry{ID: id, Text: id})
	}
	s.historyRows[1].Text = ""
	s.historyRows[1].RecordingAvailable = true
	view.Frame()
	for _, label := range []string{"保存最终文字", "保留录音", "synthetic-0", "仅录音", "播放录音", "显示更早的记录"} {
		if !slices.Contains(view.Texts(), label) {
			t.Errorf("history did not render %q", label)
		}
	}
	if slices.Contains(view.Texts(), s.historyRows[historyPageSize].Text) {
		t.Fatal("older entry rendered before paging")
	}
	view.Scroll(600, 400, 0, 10000)
	if err := view.Click("显示更早的记录"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(view.Texts(), s.historyRows[historyPageSize].Text) {
		t.Fatal("older entry missing after paging")
	}
	s.navigateHistory(-1)
	if s.page != pageVoice || len(s.historyRows) != 0 {
		t.Fatal("leaving history retained its visible records")
	}
	s.navigateHistory(1)
	if s.page != pageHistory {
		t.Fatal("forward did not return to main-window history")
	}
}
