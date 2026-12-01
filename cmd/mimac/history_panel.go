package main

import (
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type historyPanelEntry struct {
	ID                 string
	CreatedAt          time.Time
	ToolName           string
	TranscriptSource   string
	Text               string
	DeliveryStatus     string
	RecordingAvailable bool
	EditorConfirmed    bool
}

type historyPanelSnapshot struct {
	TextEnabled  bool
	AudioEnabled bool
	Loading      bool
	Busy         bool
	Error        string
	Status       string
	Entries      []historyPanelEntry
}

type historyPanelActions struct {
	Snapshot            func() historyPanelSnapshot
	SetTextEnabled      func(bool)
	SetAudioEnabled     func(bool)
	CopyText            func(string)
	PlayRecording       func(string)
	OpenRecording       func(string)
	DeleteEntry         func(string)
	TranscribeWithApple func(string)
}

const historyPanelTitle = "听写记录"

// showHistoryPanel owns only the history window. The native tray remains the
// host entry point, while the panel reads its snapshot from the shell cache.
func (s *shell) showHistoryPanel() {
	if s == nil || s.closing {
		return
	}
	if window := s.historyWindow; window != nil && !window.IsDestroyed() {
		window.Invalidate()
		window.Show()
		s.refreshHistoryPanel()
		return
	}

	actions := s.historyPanelActions()
	var window *mygo.Window
	window = mygo.NewWindow(mygo.WindowOptions{
		Title: historyPanelTitle, Width: windowWidth, Height: windowHeight,
		MinWidth: windowMinWidth, MinHeight: windowMinHeight,
		Content: ui.View(func(c *ui.Context) { s.historyPanelView(c, window, actions) }),
	})
	s.historyWindow = window
	window.OnClosed(func() {
		if s.historyWindow == window {
			s.historyWindow = nil
			s.historyRows = nil
		}
	})
	s.refreshHistoryPanel()
}

func (s *shell) historyPanelView(c *ui.Context, window *mygo.Window, actions historyPanelActions) {
	snapshot := historyPanelSnapshot{}
	if actions.Snapshot != nil {
		snapshot = actions.Snapshot()
	}

	a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
	c.SetTheme(&a.theme)
	ui.Column(c).Fill().Padding(settingsPaneTop, settingsPaneInset).Gap(spaceMD).Children(func() {
		ui.Column(c).FillWidth().Gap(spaceXS).Shrink(0).Children(func() {
			ui.Text(c, historyPanelTitle).FontSize(a.fonts.title).FontWeight(600).Role(ui.RoleHeading).Level(1)
		})
		ui.Scroll(c).Grow(1).Basis(0).FillWidth().MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().MinWidth(0).Gap(sectionGap).Children(func() {
				historyRetentionSection(c, a, window, actions, snapshot)
				historyEntriesSection(c, a, window, actions, snapshot)
			})
		})
	})
}

func historyRetentionSection(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, snapshot historyPanelSnapshot) {
	ui.Column(c).FillWidth().Gap(spaceSM).Children(func() {
		ui.Text(c, "保存选项").FontSize(a.fonts.body).FontWeight(600)
		settingsGroup(c, a, func() {
			ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Padding(spaceMD, 0).Children(func() {
				historyRetentionRow(c, a, "保存最终文字", "history-save-text", snapshot.TextEnabled, actions.SetTextEnabled)
				sectionLine(c, a)
				historyRetentionRow(c, a, "保留录音", "history-save-audio", snapshot.AudioEnabled, actions.SetAudioEnabled)
				ui.Text(c, "已保存的文字和录音可逐条删除。").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			})
		})
	})
}

func historyRetentionRow(c *ui.Context, a appearance, label, key string, value bool, set func(bool)) {
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(spaceSM).Children(func() {
		ui.Text(c, label).Grow(1).FontSize(a.fonts.body)
		if ui.Switch(c.Key(key), &value).Label(label).Disabled(set == nil).Shrink(0).Changed() && set != nil {
			set(value)
		}
	})
}

func historyEntriesSection(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, snapshot historyPanelSnapshot) {
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, "记录").FontSize(a.fonts.body).FontWeight(600).Grow(1)
			if snapshot.Loading {
				ui.Text(c, "正在读取").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			}
		})
		if snapshot.Error != "" {
			ui.Text(c, snapshot.Error).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
		}
		if snapshot.Status != "" {
			ui.Text(c, snapshot.Status).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		}
		if len(snapshot.Entries) == 0 {
			message := "还没有保存的听写记录。"
			if snapshot.Loading {
				message = "正在读取听写记录…"
			} else if snapshot.Error == "" {
				message = "开启文字或录音保存后，新记录会显示在这里。"
			}
			settingsGroup(c, a, func() {
				ui.Text(c, message).FillWidth().MinWidth(0).Padding(spaceMD, 0).FontSize(a.fonts.body).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			})
			return
		}
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(func() {
			for _, entry := range snapshot.Entries {
				historyEntryCard(c, a, window, actions, entry, snapshot.Busy)
			}
		})
	})
}

func historyEntryCard(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy bool) {
	settingsGroup(c, a, func() {
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Padding(settingsRowPadding, 0).Children(func() {
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, entry.CreatedAt.Local().Format("2006-01-02 15:04")).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				if entry.ToolName != "" {
					ui.Text(c, entry.ToolName).SingleLine().Shrink(1).MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				}
				ui.Box(c).Grow(1)
				historyEntryActions(c, a, window, actions, entry, busy)
			})
			if strings.TrimSpace(entry.Text) != "" {
				ui.Text(c, entry.Text).FillWidth().MinWidth(0).FontSize(a.fonts.body)
			} else if entry.RecordingAvailable {
				ui.Text(c, "仅录音").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			} else {
				ui.Text(c, "此记录没有可显示的正文或录音。").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			}
			if entry.DeliveryStatus != "" {
				ui.Text(c, entry.DeliveryStatus).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			}
			if entry.TranscriptSource != "" {
				ui.Text(c, "文字来源："+entry.TranscriptSource).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			}
		})
	})
}

func historyEntryActions(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy bool) {
	if strings.TrimSpace(entry.Text) != "" && actions.CopyText != nil {
		if appButton(c, a, "复制文字", busy).Clicked() && !busy {
			actions.CopyText(entry.ID)
			window.Invalidate()
		}
	}
	if entry.RecordingAvailable {
		switch {
		case actions.PlayRecording != nil:
			if appButton(c, a, "播放录音", busy).Clicked() && !busy {
				actions.PlayRecording(entry.ID)
				window.Invalidate()
			}
		case actions.OpenRecording != nil:
			if appButton(c, a, "打开录音", busy).Clicked() && !busy {
				actions.OpenRecording(entry.ID)
				window.Invalidate()
			}
		}
		if (entry.Text == "" || entry.EditorConfirmed) && actions.TranscribeWithApple != nil {
			if appButton(c, a, "用 Apple 转写", busy).Clicked() && !busy {
				actions.TranscribeWithApple(entry.ID)
				window.Invalidate()
			}
		}
	}
	if actions.DeleteEntry != nil {
		if appButton(c, a, "删除", busy).Clicked() && !busy {
			confirmDeleteHistoryEntry(window, entry, actions.DeleteEntry)
		}
	}
}

func confirmDeleteHistoryEntry(window *mygo.Window, entry historyPanelEntry, deleteEntry func(string)) {
	detail := "删除后无法恢复。"
	if entry.RecordingAvailable {
		detail = "此记录的文字与关联录音都会删除，且无法恢复。"
	}
	options := mygo.MessageOptions{
		Parent: window, Type: mygo.MessageWarning, Title: "删除听写记录",
		Message: "确定删除这条听写记录吗？", Detail: detail,
		Buttons: []string{"取消", "删除"}, DefaultButton: 0, CancelButton: 0,
	}
	go func() {
		result, err := mygo.Dialog.Message(options)
		mygo.RunOnMain(func() {
			if err == nil && result.Button == 1 && deleteEntry != nil {
				deleteEntry(entry.ID)
				if window != nil && !window.IsDestroyed() {
					window.Invalidate()
				}
			}
		})
	}()
}
