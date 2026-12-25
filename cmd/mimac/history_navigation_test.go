package main

import (
	"context"
	"errors"
	"fmt"
	"image"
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
	if !v.HasText("播放片段") || v.HasText("收音中断，已保留录音片段") || !v.HasText("仅录音") || !v.HasText("转写片段") || !v.HasText("录音不完整") {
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
	idle, ok := v.AccessByRole(ui.RoleButton, "重新转写")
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
		if busy, ok := v.AccessByRole(ui.RoleButton, "转写中…"); !ok || !busy.Disabled || busy.Bounds != idle.Bounds {
			t.Fatalf("busy %v, idle %v", busy, idle)
		}
		if r := rect("转写中…"); r.Y != action.Y || r.H != action.H {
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
		if v.HasText("转写中…") || rect("重新转写") != action || ctx.Err() == nil {
			t.Fatal("manual status outlived job")
		}
	}
	s.closeHistoryPage()
	v.Frame()
	if v.HasText("转写中…") || v.HasText("row-34") {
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
	anchor, _ := v.Find(row.Text)
	for _, body := range []string{strings.Repeat("软换行与中文🙂", 25), "换回短稿"} {
		before, _ := v.Find("播放片段")
		testutil.NoError(t, v.Click(row.Text))
		v.Key(ui.Cmd, ui.KeyA)
		v.Key(ui.Cmd, ui.KeyC)
		if v.Clipboard() != row.Text {
			t.Fatal("failed to select old body")
		}
		ctx, cancel := context.WithCancel(t.Context())
		s.manual = &manualHistoryJob{recordID: row.ID, ctx: ctx, cancel: cancel}

		v.Frame()
		if r, _ := v.Find("播放片段"); r != before || !v.HasText("转写中…") {
			t.Fatal(v.Texts())
		}
		row.Text = body
		s.finishManualHistory(s.manual, row, nil)
		v.Frame()
		v.SetClipboard("untouched")
		v.Key(ui.Cmd, ui.KeyC)
		r, _ := v.Find("播放片段")
		if text, ok := v.Find(body); !ok || text.X != anchor.X || text.Y != anchor.Y || r.X != before.X || r.Y < text.Y+text.H || v.Clipboard() != "untouched" || !v.HasText(body) || !v.HasText("邻行") {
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
			action = "转写中…"
		}
		for _, size := range []int{-1, 0, 1} {
			v := ui.NewTester(func(c *ui.Context) {
				historyEntryCard(c, appAppearance(false, size), nil, actions, entry, busy, false)
			}, int(width), 240)
			var prev ui.Rect
			for _, label := range []string{entry.CreatedAt.Local().Format("15:04"), "豆包流式 2.0", "复制文字", "播放录音", action, "更多操作"} {
				r, ok := v.Find(label)
				if !ok || r.W <= 0 || r.X < prev.X+prev.W || r.X+r.W > width-settingsRowInset || (prev.W > 0 && (r.Y >= prev.Y+prev.H || prev.Y >= r.Y+r.H)) {
					t.Fatalf("size %d %q missing or out of line: %+v after %+v", size, label, r, prev)
				}
				prev = r
			}
		}
	}
}

func TestHistoryLocalDateGroups(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 10, 0, 0, time.Local)
	for at, want := range map[time.Time]string{
		now.UTC(): "今天", now.Add(-time.Hour).UTC(): "昨天", now.AddDate(0, 0, -2): "2025年12月30日",
	} {
		if got := historyDateLabel(at, now); got != want {
			t.Errorf("%v: %q", at, got)
		}
	}
	if got := historyDateLabel(now, now.AddDate(0, 1, 0)); got != "01月01日" {
		t.Fatal(got)
	}
	s := &shell{page: pageHistory}
	s.historyRows = []historyPanelEntry{{ID: "a", CreatedAt: now, Text: "first"}, {ID: "b", CreatedAt: now.UTC(), Text: "second"}, {ID: "c", CreatedAt: now.Add(-time.Hour), Text: "third"}}
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 716, 550)
	for _, at := range []time.Time{now, now.Add(-time.Hour)} {
		count := 0
		for _, label := range v.Texts() {
			if label == historyDateLabel(at, v.Now()) {
				count++
			}
		}
		if count != 1 {
			t.Fatal(v.Texts())
		}
	}
}

func TestHistorySpeechModelAndAudioSnapshot(t *testing.T) {
	for name, want := range map[string]string{
		"豆包流式语音识别模型 2.0 · 火山引擎":             "豆包流式 2.0",
		"阿里云百炼 · Qwen3-ASR-Flash":           "Qwen3-ASR-Flash",
		"Fun-ASR-Flash（2026-06-15） · 阿里云百炼": "Fun-ASR-Flash",
		"Whisper Large V3 Turbo · Groq":     "Whisper V3 Turbo Groq",
		"Whisper Large V3 Turbo":            "Whisper Large V3 Turbo",
		"Qwen3-ASR 0.6B":                    "Qwen3-ASR 0.6B", "豆包输入法": "豆包输入法", "旧模型 · 自定义": "旧模型 自定义",
	} {
		if got := historyModelName(name); got != want {
			t.Errorf("%q: %q", name, got)
		}
	}
	for _, rate := range []int{8000, 16000} {
		r := historyRow(dictationhistory.Record{AudioBytes: int64(44 + rate*82/10), AudioSampleRate: rate})
		if got := r.durationLabel(); got != "4.1s" {
			t.Error(got)
		}
		r.wavBytes--
		if got := r.durationLabel(); got != "" {
			t.Error(got)
		}
	}
}

func TestHistoryBadgesAndFullWidth(t *testing.T) {
	const tool = "豆包流式语音识别模型 2.0 · 火山引擎"
	rec := dictationhistory.Record{ID: "id", ToolName: tool, Transcript: "一条听写正文", TranscriptSource: dictationhistory.TranscriptSourceProvider, AudioBytes: 131244, AudioSampleRate: 16000}
	if historyRow(rec).transcriptionTip() != "" {
		t.Fatal("direct result has a badge")
	}
	rec.TranscriptSource = dictationhistory.TranscriptSourceManual
	rec.TranscriptRecognizer = "豆包流式 2.0"
	if historyRow(rec).transcriptionTip() != "" {
		t.Fatal("same model has a badge")
	}
	rec.TranscriptRecognizer = "Qwen3-ASR 0.6B"
	rec.AudioIncomplete = true
	entry := historyRow(rec)
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			a := appAppearance(dark, size)
			icons := map[string]ui.Color{}
			actions := historyPanelActions{CopyText: func(string) bool { return true }, PlayRecording: func(string) {}, Retranscribe: func(string, string, string) {}, DeleteEntry: func(string) {}, ProviderStatus: "正在检查", Symbol: func(name string, _ bool, _ float32, tint ui.Color) *ui.Bitmap { icons[name] = tint; return nil }}
			v := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(&a.theme)
				historyEntryCard(c, a, nil, actions, entry, false, false)
			}, 675, 300)
			if strings.Contains(strings.Join(v.Texts(), ""), "·") || v.HasText("文字来源："+entry.TranscriptSource) {
				t.Fatal(v.Texts())
			}
			body, _ := v.Find(entry.Text)
			more, _ := v.Find("更多操作")
			if body.W < 650 || more.X+more.W != body.X+body.W || more.Y < body.Y+body.H {
				t.Fatal(body, more)
			}
			for _, label := range []string{"豆包流式 2.0", "4.1s", "已转写", "录音不完整", "播放片段", "转写片段"} {
				r, ok := v.Find(label)
				if !ok || r.Y < more.Y || r.Y+r.H > more.Y+more.H {
					t.Fatal(size, label, r, more)
				}
			}
			red := icons["exclamationmark.circle.fill"]
			if red.R <= red.G || red.R <= red.B || icons["info.circle"] != a.theme.TextMuted {
				t.Fatal(icons)
			}
			for label, tip := range map[string]string{"已转写": "原录音工具：" + historyDisplayLabel(tool) + "\n当前转写模型：Qwen3-ASR 0.6B", "录音不完整": "收音中断或录音时长短于按键时长，可能存在片段缺失。", "豆包流式 2.0": historyDisplayLabel(tool)} {
				r, _ := v.Find(label)
				v.Move(r.X+1, r.Y+r.H/2)
				v.Advance(time.Second)
				if !v.HasText(tip) {
					t.Fatalf("missing %q in %v", tip, v.Texts())
				}
			}
		}
	}
}

func TestHistoryActionIconStates(t *testing.T) {
	a := appAppearance(false, 0)
	entry := historyPanelEntry{ID: "test", Text: "短句", RecordingAvailable: true}
	playing := false
	icons := map[string]ui.Color{}
	actions := historyPanelActions{Symbol: func(name string, _ bool, _ float32, tint ui.Color) *ui.Bitmap { icons[name] = tint; return nil }, CopyText: func(string) bool { return true }, PlayRecording: func(string) { playing = !playing }, DeleteEntry: func(string) { t.Fatal("menu opened without confirmation") }}
	v := ui.NewTester(func(c *ui.Context) {
		clear(icons)
		historyEntryCard(c, a, nil, actions, entry, false, playing)
	}, 675, 240)
	v.Move(50, 200)
	if icons["doc.on.doc"] != a.theme.TextMuted {
		t.Fatal(icons)
	}
	v.Move(50, 16)
	if icons["ellipsis"] != a.theme.Text {
		t.Fatal("body hover", icons)
	}
	testutil.NoError(t, v.Click("复制文字"))
	v.Advance(time.Second)
	if check := icons["checkmark"]; check.G <= check.R {
		t.Fatal(icons)
	}
	v.Advance(600 * time.Millisecond)
	if _, ok := icons["doc.on.doc"]; !ok {
		t.Fatal("feedback did not expire", icons)
	}
	testutil.NoError(t, v.Click("播放录音"))
	v.Move(50, 200)
	if icons["stop.fill"] != a.theme.Text {
		t.Fatal(icons)
	}
	testutil.NoError(t, v.Click("停止播放"))
	testutil.NoError(t, v.Click("更多操作"))
	if !slices.Equal(v.Menu(), []string{"删除此记录…"}) {
		t.Fatal(v.Menu())
	}
	v.CloseMenu()
	entry.Text = ""
	v.Frame()
	if b, ok := v.AccessByRole(ui.RoleButton, "复制文字"); !ok || !b.Disabled {
		t.Fatal(b)
	}
	entry.RecordingAvailable = false
	v.Frame()
	if v.HasText("播放录音") || v.HasText("重新转写") {
		t.Fatal(v.Texts())
	}
}

func TestHistoryOutcomeLabelsAndOriginalDelivery(t *testing.T) {
	for reason, want := range map[string]string{
		"": "仅录音", "text_not_retained": "未保留文字", "interrupted": "识别中断", "cancelled": "已取消识别", "timeout": "识别超时", "failed": "识别失败", "empty_final": "未识别出文字",
	} {
		entry := historyRow(dictationhistory.Record{AudioBytes: 88, Outcome: dictationhistory.Outcome{Reason: reason}})
		if got := entry.status(true); got.label != want || !strings.Contains(got.tip, "可重新转写") {
			t.Error(got)
		}
		entry.Text = "新稿"
		if got := entry.status(true); got.label != "" {
			t.Error(got)
		}
	}
	for delivery, want := range map[string]string{"": "", "blocked_before_send": "未自动粘贴", "sent_unverified": "", "clipboard_restore_failed": "剪贴板未恢复", "available_to_copy": "仅供复制", "ime_unobserved": "请核对原窗口"} {
		r := dictationhistory.Record{Transcript: "正文", Outcome: dictationhistory.Outcome{Delivery: delivery}}
		if got := historyRow(r).status(false); got.label != want || (got.highlightCopy != (delivery == "blocked_before_send")) {
			t.Error(got)
		}
		r.TranscriptSource = dictationhistory.TranscriptSourceManual
		if want != "" {
			got := historyRow(r).status(false)
			label := "原句待核对"
			if delivery == "blocked_before_send" || delivery == "available_to_copy" {
				label = "原句未粘贴"
			}
			if got.label != label || !strings.Contains(got.tip, "未写入编辑器") {
				t.Error(got)
			}
		} else if got := historyRow(r).status(false); got.label != "" {
			t.Error(got)
		}
	}
	if got := historyRow(dictationhistory.Record{}).status(false); got.label != "无可用内容" {
		t.Error(got)
	}
	legacy := dictationhistory.Record{TranscriptState: dictationhistory.TranscriptUnobservedInputMethod}
	if got := historyRow(legacy).status(false); got.label != "输入法可能已写入，请核对原窗口" || strings.Contains(got.tip, "转写") {
		t.Fatal(got)
	}
}

func TestHistoryTwoRowStatusAndProgressAcrossSizes(t *testing.T) {
	const warning = "输入法可能已写入，请核对原窗口"
	icon := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			a := appAppearance(dark, size)
			entry := historyRow(dictationhistory.Record{ID: "entry", ToolName: strings.Repeat("长名称", 12), AudioBytes: 32044, AudioSampleRate: 16000, Outcome: dictationhistory.Outcome{Delivery: dictationhistory.DeliveryIMEUnobserved}})
			icons := map[string]ui.Color{}
			actions := historyPanelActions{
				CopyText: func(string) bool { return true }, PlayRecording: func(string) {}, DeleteEntry: func(string) {},
				Retranscribe: func(string, string, string) {},
				Providers:    []recordedProvider{{name: "A", recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}}},
				Symbol: func(name string, _ bool, _ float32, tint ui.Color) *ui.Bitmap {
					icons[name] = tint
					return icon
				},
			}
			v := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(&a.theme)
				historyEntryCard(c, a, nil, actions, entry, entry.transcribing, false)
			}, 675, 150)
			if icons["doc.on.doc"] != a.theme.TextMuted || icons["arrow.clockwise"] != a.theme.Text {
				t.Fatal(icons)
			}
			get := func(name string) ui.Rect {
				r, ok := v.Find(name)
				if !ok {
					t.Fatal(name, v.Texts())
				}
				return r
			}
			copyBtn, ok := v.AccessByRole(ui.RoleButton, "复制文字")
			if !ok || !copyBtn.Disabled || !strings.Contains(copyBtn.Description, "没有可复制") {
				t.Fatal(copyBtn)
			}
			status, ok := v.AccessByRole(ui.RoleStatus, warning)
			if !ok || !strings.Contains(status.Description, "重新转写只更新本条记录") {
				t.Fatal(status)
			}
			body := get(warning)
			play, slot, more := get("播放录音"), get("重新转写"), get("更多操作")
			if body.X != spaceMD || body.Y != spaceMD || body.W != 675-2*spaceMD || slot.Y != body.Y+body.H+spaceXS || slot.W != 26 || slot.H != 26 {
				t.Fatalf("size %d status %v action %v", size, body, slot)
			}
			checkFooter := func(labels ...string) {
				t.Helper()
				edge := body.X
				for _, name := range labels {
					r := get(name)
					if r.W <= 0 || r.X < edge || r.Y < slot.Y || r.Y+r.H > slot.Y+slot.H || r.X+r.W > body.X+body.W {
						t.Fatalf("size %d %s: %+v after %f, slot %v", size, name, r, edge, slot)
					}
					edge = r.X + r.W
				}
			}
			clock := entry.CreatedAt.Local().Format("15:04")
			checkFooter(clock, entry.ToolName, "1.0s", "复制文字", "播放录音", "重新转写", "更多操作")
			if strings.Count(strings.Join(v.Texts(), "\n"), "请核对原窗口") != 1 {
				t.Fatal(v.Texts())
			}
			v.Move(body.X+1, body.Y+1)
			v.Advance(time.Second)
			if !v.HasText(status.Description) {
				t.Fatal("missing full tooltip", v.Texts())
			}
			testutil.NoError(t, v.Click(warning))
			v.SetClipboard("unchanged")
			v.Key(ui.Cmd, ui.KeyA)
			v.Key(ui.Cmd, ui.KeyC)
			if v.Clipboard() != "unchanged" {
				t.Fatal("status copied as transcript")
			}
			entry.transcribing = true
			v.Frame()
			checkFooter(clock, entry.ToolName, "1.0s", "转写中", "复制文字", "播放录音", "转写中…", "更多操作")
			if get(warning) != body || get("播放录音") != play || get("更多操作") != more || get("转写中…") != slot || icons["hourglass"] != a.theme.TextMuted {
				t.Fatal(v.Texts())
			}
			entry.Text = "正文"
			entry.outcome.Delivery = dictationhistory.DeliveryBlocked
			entry.RecordingIncomplete = true
			entry.retranscribedBy = "A"
			v.Frame()
			checkFooter(clock, entry.ToolName, "1.0s", "已转写", "录音不完整", "未自动粘贴", "转写中", "复制文字", "播放片段", "转写中…", "更多操作")
			if get(entry.Text) != body || get("转写中…") != slot || v.HasText(warning) {
				t.Fatal(v.Texts())
			}
		}
	}
}

func TestHistoryPatchKeepsBodySelectionAndHighlightsCopy(t *testing.T) {
	a := appAppearance(false, 0)
	r := dictationhistory.Record{ID: "entry", Transcript: "正文 · 原样保留"}
	s := &shell{}
	s.mergeHistoryRow(historyRow(r))
	var tint ui.Color
	actions := historyPanelActions{CopyText: func(string) bool { return true }, Symbol: func(_ string, _ bool, _ float32, color ui.Color) *ui.Bitmap { tint = color; return nil }}
	v := ui.NewTester(func(c *ui.Context) { historyEntryCard(c, a, nil, actions, s.historyRows[0], false, false) }, 675, 150)
	testutil.NoError(t, v.Click(r.Transcript))
	v.Key(ui.Cmd, ui.KeyA)
	r.Outcome = dictationhistory.Outcome{Delivery: dictationhistory.DeliveryBlocked, Detail: dictationhistory.DetailSelectionChanged}
	s.mergeHistoryRow(historyRow(r))
	v.Frame()
	v.Key(ui.Cmd, ui.KeyC)
	if v.Clipboard() != r.Transcript || !v.HasText("未自动粘贴") || s.historyRows[0].revision != 0 {
		t.Fatal(v.Texts(), v.Clipboard())
	}
	v = ui.NewTester(func(c *ui.Context) { historyEntryCard(c, a, nil, actions, s.historyRows[0], false, false) }, 675, 150)
	b, ok := v.AccessByRole(ui.RoleButton, "复制文字")
	if !ok || tint != a.theme.Text || !strings.Contains(b.Description, "选区已改变") || !strings.Contains(b.Description, "手动粘贴") {
		t.Fatal(tint, b)
	}
}
