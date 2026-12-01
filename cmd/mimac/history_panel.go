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
	PlayingID    string
	Entries      []historyPanelEntry
}

type historyPanelActions struct {
	Snapshot            func() historyPanelSnapshot
	SetTextEnabled      func(bool)
	SetAudioEnabled     func(bool)
	CopyText            func(string)
	PlayRecording       func(string)
	DeleteEntry         func(string)
	TranscribeWithApple func(string)
}

const historyPageSize = 30

// The tray shortcut and the sidebar open the same page in the main window.
func (s *shell) showHistoryPanel() {
	if s == nil || s.closing {
		return
	}
	s.navigate(pageHistory)
	s.showSettings()
}

func (s *shell) closeHistoryPage() {
	s.stopHistoryPlayback()
	s.historyList = ui.ListState{}
	s.historyNext = nil
	s.historyReadSequence++
	s.historyRows = nil
	s.historyLoading = false
}

func (s *shell) historySettings(c *ui.Context, a appearance) {
	actions := s.historyPanelActions()
	snapshot := actions.Snapshot()
	s.historyList.NearEnd = 6
	s.historyList.EndReached = nil
	if s.historyNext != nil {
		s.historyList.EndReached = func(int) { s.readHistoryPage(s.historyNext) }
	}
	ui.List(c, &s.historyList, 2+len(snapshot.Entries)).Fill().Gap(spaceSM).ItemKey(func(i int) any {
		if i < 2 {
			return i
		}
		return snapshot.Entries[i-2].ID
	}).Rows(func(row ui.ListRow) {
		switch row.Index {
		case 0:
			historyRetentionSection(row.Context, a, actions, snapshot)
		case 1:
			historyListHeader(row.Context, a, snapshot)
		default:
			entry := snapshot.Entries[row.Index-2]
			historyEntryCard(row.Context, a, s.window, actions, entry, snapshot.Busy, snapshot.PlayingID == entry.ID)
		}
	})
}

func historyRetentionSection(c *ui.Context, a appearance, actions historyPanelActions, snapshot historyPanelSnapshot) {
	ui.Column(c).FillWidth().Gap(spaceSM).Children(func() {
		ui.Text(c, "保存选项").FontSize(a.fonts.body).FontWeight(600).Padding(0, settingsRowInset).Role(ui.RoleHeading).Level(2)
		settingsGroup(c, a, func() {
			ui.Column(c).FillWidth().MinWidth(0).Children(func() {
				historyRetentionRow(c, a, "保存最终文字", "history-save-text", snapshot.TextEnabled, actions.SetTextEnabled)
				sectionLine(c, a)
				historyRetentionRow(c, a, "保留录音", "history-save-audio", snapshot.AudioEnabled, actions.SetAudioEnabled)
			})
		})
	})
}

func historyRetentionRow(c *ui.Context, a appearance, label, key string, value bool, set func(bool)) {
	ui.Row(c).FillWidth().MinHeight(settingsRowHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
		ui.Text(c, label).Grow(1).FontSize(a.fonts.body)
		if ui.Switch(c.Key(key), &value).Label(label).Disabled(set == nil).Shrink(0).Changed() && set != nil {
			set(value)
		}
	})
}

func historyListHeader(c *ui.Context, a appearance, snapshot historyPanelSnapshot) {
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(func() {
		ui.Row(c).FillWidth().Padding(sectionGap-spaceSM, settingsRowInset, 0, settingsRowInset).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "记录").FontSize(a.fonts.body).FontWeight(600).Role(ui.RoleHeading).Level(2).Grow(1)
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
			} else if snapshot.Error == "" && !snapshot.TextEnabled && !snapshot.AudioEnabled {
				message = "开启文字或录音保存后，新记录会显示在这里。"
			}
			settingsGroup(c, a, func() {
				ui.Text(c, message).FillWidth().MinWidth(0).Padding(spaceMD, 0).FontSize(a.fonts.body).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			})
		}
	})
}

func historyEntryCard(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy, playing bool) {
	settingsGroup(c, a, func() {
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Padding(settingsRowPadding, 0).Children(func() {
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, entry.CreatedAt.Local().Format("2006-01-02 15:04")).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				if entry.ToolName != "" {
					ui.Text(c, entry.ToolName).SingleLine().Shrink(1).MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				}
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
			if entry.TranscriptSource != "" && entry.TranscriptSource != entry.ToolName {
				ui.Text(c, "文字来源："+entry.TranscriptSource).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			}
			ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
				historyEntryActions(c, a, window, actions, entry, busy, playing)
			})
		})
	})
}

func historyEntryActions(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy, playing bool) {
	if strings.TrimSpace(entry.Text) != "" && actions.CopyText != nil {
		if appButton(c, a, "复制文字", busy).Clicked() && !busy {
			actions.CopyText(entry.ID)
			c.Invalidate()
		}
	}
	if entry.RecordingAvailable {
		if actions.PlayRecording != nil {
			label := "播放录音"
			if playing {
				label = "停止播放"
			}
			if appButton(c, a, label, false).Clicked() {
				actions.PlayRecording(entry.ID)
				c.Invalidate()
			}
		}
		if (entry.Text == "" || entry.EditorConfirmed) && actions.TranscribeWithApple != nil {
			if appButton(c, a, "用 Apple 转写", busy).Clicked() && !busy {
				actions.TranscribeWithApple(entry.ID)
				c.Invalidate()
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
