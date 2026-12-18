package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

func TestHistoryIsReachableFromMainSidebarAndKeepsOlderEntries(t *testing.T) {
	s := &shell{}
	s.page = pagePlugins
	s.cloudProviderStatusesLoaded = true
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	view := ui.NewTester(s.settings, 900, 660)
	testutil.NoError(t, view.Click(string(pageHistory)))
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
		testutil.NoError(t, v.Click("复制文字"))
		v.Frame()
		if calls != 1 || v.HasText("已复制") != success {
			t.Fatalf("clipboard success=%t, calls=%d, visible=%v", success, calls, v.Texts())
		}
	}
}
func TestHistoryShowsInterruptedRecordingAsAFragment(t *testing.T) {
	entry := historyRow(dictationhistory.Record{ID: "partial", AudioBytes: 48, AudioSampleRate: 16000, AudioIncomplete: true})
	v := ui.NewTester(func(c *ui.Context) {
		historyEntryCard(c, appAppearance(false, 0), nil, historyPanelActions{
			PlayRecording: func(string) {}, Providers: []recordedProvider{{name: "Apple 本机", recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}}}, Retranscribe: func(string, string, string) {},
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
	testutil.NoError(t, view.Click("打开通用设置"))
	if s.page != pageGeneral {
		t.Fatalf("empty-state settings action routed to %q", s.page)
	}
}

func TestHistoryInlineManualAtRow34(t *testing.T) {
	s := &shell{page: pageHistory}
	s.recordedProviders = []recordedProvider{{name: "A", recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}}, {name: "B", recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}}}
	for i := 1; i <= 55; i++ {
		id := fmt.Sprintf("row-%02d", i)
		s.historyRows = append(s.historyRows, historyPanelEntry{ID: id, Text: id, CreatedAt: time.Unix(int64(100-i), 0), RecordingAvailable: i == 34})
	}
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 900, 560)
	rect := func(label string) ui.Rect {
		t.Helper()
		r, ok := v.Find(label)
		if !ok {
			t.Fatalf("missing %q in %v", label, v.Texts())
		}
		return r
	}
	for range 60 {
		if r, ok := v.Find("row-34"); ok && r.Y > 80 && r.Y < 350 {
			break
		}
		v.Scroll(600, 380, 0, 145)
	}
	v.Frame()
	before, neighbor, left := rect("row-34"), rect("row-35"), rect("播放录音")
	action := rect("重新转写")
	idle, ok := v.AccessByRole(ui.RoleMenuButton, "重新转写")
	if !ok || idle.Disabled {
		t.Fatal("missing enabled action")
	}
	first, last := s.historyList.Visible()
	check := func() {
		t.Helper()
		i, j := s.historyList.Visible()
		if rect("row-34") != before || rect("row-35") != neighbor || rect("播放录音") != left || i != first || j != last {
			t.Fatalf("manual changed layout %v %v", before, rect("row-34"))
		}
	}
	for _, result := range []error{errors.New("mock failure"), context.Canceled, nil} {
		ctx, cancel := context.WithCancel(t.Context())
		s.manual = &manualHistoryJob{recordID: "row-34", ctx: ctx, cancel: cancel}

		v.Frame()
		check()
		if busy, ok := v.AccessByRole(ui.RoleButton, "正在转写…"); !ok || !busy.Disabled || busy.Bounds != idle.Bounds {
			t.Fatalf("busy %v, idle %v", busy, idle)
		}
		if r := rect("正在转写…"); r.Y != action.Y || r.H != action.H {
			t.Fatalf("progress moved %v %v", r, action)
		}
		if result == nil {
			s.historyJobs = newHistoryJobQueue()
			s.historyPanelActions().DeleteEntry("row-34")
		} else {
			s.finishManualHistory(s.manual, historyPanelEntry{}, result)
		}
		v.Frame()
		check()
		if v.HasText("正在转写…") || rect("重新转写") != action || ctx.Err() == nil {
			t.Fatal("manual status outlived job")
		}
	}
	s.closeHistoryPage()
	v.Frame()
	if v.HasText("正在转写…") || v.HasText("row-34") {
		t.Fatal("stale page")
	}
}

func TestHistorySiblingActionsWhileBusy(t *testing.T) {
	var copied, played, started string
	v := ui.NewTester(func(c *ui.Context) {
		historyEntryCard(c, appAppearance(false, 0), nil, historyPanelActions{
			CopyText: func(id string) bool { copied = id; return true }, PlayRecording: func(id string) { played = id },
			Retranscribe: func(id string, _, _ string) { started = id },
		}, historyPanelEntry{ID: "other", RecordingAvailable: true, Text: "draft"}, true, false)
	}, 900, 300)
	for _, label := range []string{"复制文字", "播放录音", "配置转写引擎"} {
		testutil.NoError(t, v.Click(label))
	}
	if copied != "other" || played != "other" || started != "" {
		t.Fatalf("copied=%q played=%q started=%q", copied, played, started)
	}
}

func TestHistoryManualLongShortKeepsAnchorAndDropsSelection(t *testing.T) {
	s := &shell{page: pageHistory}
	row := historyPanelEntry{ID: "b", Text: "短稿", RecordingAvailable: true, RecordingIncomplete: true}
	s.historyRows = []historyPanelEntry{row, {ID: "a", Text: "邻行"}}
	s.recordedProviders = []recordedProvider{{name: "A", recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}}}
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 900, 540)
	before, _ := v.Find("播放片段")
	for _, body := range []string{strings.Repeat("软换行与中文🙂", 25), "换回短稿"} {
		testutil.NoError(t, v.Click(row.Text))
		v.Key(ui.Cmd, ui.KeyA)
		v.Key(ui.Cmd, ui.KeyC)
		if v.Clipboard() != row.Text {
			t.Fatal("failed to select old body")
		}
		ctx, cancel := context.WithCancel(t.Context())
		s.manual = &manualHistoryJob{recordID: row.ID, ctx: ctx, cancel: cancel}

		v.Frame()
		if r, _ := v.Find("播放片段"); r != before || !v.HasText("正在转写…") {
			t.Fatal(v.Texts())
		}
		row.Text = body
		s.finishManualHistory(s.manual, row, nil)
		v.Frame()
		v.SetClipboard("untouched")
		v.Key(ui.Cmd, ui.KeyC)
		if r, _ := v.Find("播放片段"); r != before || v.Clipboard() != "untouched" || !v.HasText(body) || !v.HasText("邻行") {
			t.Fatal("manual result moved anchor or leaked selection")
		}
	}
}

func TestHistoryLongModelKeepsActionsTogether(t *testing.T) {
	const model = "豆包流式语音识别模型 2.0 · 火山引擎"
	width := windowMinWidth - sidebarWidth - lineWidth - 2*settingsPaneInset
	entry := historyPanelEntry{ID: "entry", ToolName: model, Text: "正文", RecordingAvailable: true}
	actions := historyPanelActions{
		CopyText: func(string) bool { return true }, PlayRecording: func(string) {}, DeleteEntry: func(string) {},
		Retranscribe: func(string, string, string) {}, ProviderStatus: "正在检查",
	}
	for _, busy := range []bool{false, true} {
		entry.transcribing = busy
		action := "重新转写"
		if busy {
			action = "正在转写…"
		}
		for _, size := range []int{-1, 0, 1} {
			v := ui.NewTester(func(c *ui.Context) {
				historyEntryCard(c, appAppearance(false, size), nil, actions, entry, busy, false)
			}, int(width), 240)
			var prev ui.Rect
			for _, label := range []string{entry.CreatedAt.Local().Format("2006-01-02 15:04"), model, "复制文字", "播放录音", action, "删除"} {
				r, ok := v.Find(label)
				if !ok || r.W <= 0 || r.X < prev.X+prev.W || r.X+r.W > width-settingsRowInset || (prev.W > 0 && (r.Y >= prev.Y+prev.H || prev.Y >= r.Y+r.H)) {
					t.Fatalf("size %d %q missing or out of line: %+v after %+v", size, label, r, prev)
				}
				prev = r
			}
		}
	}
}
