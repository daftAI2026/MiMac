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
	s.page = pagePlugins
	s.cloudProviderStatusesLoaded = true
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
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
		t.Fatal("history retention controls leaked into the history page")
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
	// The lower-right corner belongs to the scroll viewport, outside the cards.
	for range 4 {
		view.Scroll(898, 658, 0, 160)
	}
	if first, _ := s.historyList.Visible(); first < 1 {
		t.Fatal("bottom or right window margin swallowed scrolling")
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
	if s.page != pagePlugins || len(s.historyRows) != 0 {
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

func TestHistoryCopyFeedbackRequiresAClipboardReceipt(t *testing.T) {
	for _, success := range []bool{false, true} {
		calls := 0
		v := ui.NewTester(func(c *ui.Context) {
			a := appAppearance(false, 0)
			actions := historyPanelActions{CopyText: func(id string) bool {
				calls++
				return id == "entry" && success
			}}
			historyEntryCard(c, a, nil, actions, historyPanelEntry{ID: "entry", Text: "sample"}, false, false)
		}, 900, 400)
		if err := v.Click("复制文字"); err != nil {
			t.Fatal(err)
		}
		v.Frame()
		if calls != 1 || v.HasText("已复制") != success {
			t.Fatalf("clipboard success=%t, calls=%d, visible=%v", success, calls, v.Texts())
		}
	}
}
func TestHistoryShowsInterruptedRecordingAsAFragment(t *testing.T) {
	entry := historyRow(dictationhistory.Record{ID: "partial", HasAudio: true, AudioIncomplete: true})
	v := ui.NewTester(func(c *ui.Context) {
		historyEntryCard(c, appAppearance(false, 0), nil, historyPanelActions{
			PlayRecording: func(string) {}, Providers: []recordedProvider{{name: "Apple 本机"}}, Retranscribe: func(string, ui.Rect) {},
		}, entry, false, false)
	}, 900, 400)
	if !v.HasText("播放片段") || !v.HasText("收音中断，已保留录音片段") || !v.HasText("用 Apple 本机转写片段") {
		t.Fatalf("incomplete recording actions or status: %v", v.Texts())
	}
}

func TestHistoryEmptyStateOpensGeneralInTheWorkspace(t *testing.T) {
	s := &shell{page: pageHistory}
	view := ui.NewTester(func(c *ui.Context) {
		historyListHeader(c, appAppearance(false, 0), historyPanelSnapshot{}, historyPanelActions{
			OpenSettings: func() { s.navigate(pageGeneral) },
		})
	}, 560, 180)
	if err := view.Click("打开通用设置"); err != nil {
		t.Fatal(err)
	}
	if s.page != pageGeneral {
		t.Fatalf("empty-state settings action routed to %q", s.page)
	}
}
