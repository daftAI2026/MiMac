package main

import (
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type historyPanelEntry struct {
	ID                  string
	CreatedAt           time.Time
	ToolName            string
	TranscriptSource    string
	Text                string
	DeliveryStatus      string
	RecordingAvailable  bool
	RecordingIncomplete bool
	EditorConfirmed     bool
	CanRetranscribe     bool
}

func (entry historyPanelEntry) permitsRetranscription() bool {
	return entry.RecordingAvailable && !entry.RecordingIncomplete &&
		(entry.Text == "" || entry.EditorConfirmed || entry.CanRetranscribe)
}

type historyPanelSnapshot struct {
	TextEnabled   bool
	AudioEnabled  bool
	Loading       bool
	Busy          bool
	Error         string
	Status        string
	PlayingID     string
	RetryRetained bool
	Entries       []historyPanelEntry
}

type historyPanelActions struct {
	Snapshot      func() historyPanelSnapshot
	OpenSettings  func()
	CopyText      func(string) bool
	PlayRecording func(string)
	DeleteEntry   func(string)
	Retranscribe  func(string)
	RetryRetained func()
}

const historyPageSize = 30

// The tray shortcut and the sidebar open the same page in the main window.
func (s *shell) showHistoryPanel() {
	if s == nil || s.closing {
		return
	}
	s.navigate(pageHistory)
	s.showWorkspace()
}

func (s *shell) closeHistoryPage() {
	s.stopHistoryPlayback()
	s.historyList = ui.ListState{}
	s.historyNext = nil
	s.historyReadSequence++
	s.historyRows = nil
	s.historyLoading = false
}

func (s *shell) historySettings(c *ui.Context, a appearance, scroll *ui.ScrollState) {
	actions := s.historyPanelActions()
	snapshot := actions.Snapshot()
	s.historyList.NearEnd = 6
	s.historyList.EndReached = nil
	if s.historyNext != nil {
		s.historyList.EndReached = func(int) { s.readHistoryPage(s.historyNext) }
	}
	header := 0
	if len(snapshot.Entries) == 0 || snapshot.Error != "" || snapshot.Status != "" || snapshot.RetryRetained {
		header = 1
	}
	settingsScrollingContent(ui.List(c, &s.historyList, header+len(snapshot.Entries)).TrackScroll(scroll)).Gap(spaceSM).ItemKey(func(i int) any {
		if i < header {
			return i
		}
		return snapshot.Entries[i-header].ID
	}).Rows(func(row ui.ListRow) {
		if row.Index < header {
			historyListHeader(row.Context, a, snapshot, actions)
			return
		}
		entry := snapshot.Entries[row.Index-header]
		historyEntryCard(row.Context, a, s.window, actions, entry, snapshot.Busy, snapshot.PlayingID == entry.ID)
	})
}

func historyListHeader(c *ui.Context, a appearance, snapshot historyPanelSnapshot, actions historyPanelActions) {
	settingsGroup(c, a, func() {
		ui.Column(c).FillWidth().MinWidth(0).Padding(spaceMD, 0).Gap(spaceSM).Children(func() {
			if snapshot.Error != "" {
				ui.Text(c, snapshot.Error).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
			}
			if snapshot.Status != "" {
				ui.Text(c, snapshot.Status).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			}
			if snapshot.RetryRetained && actions.RetryRetained != nil {
				ui.Text(c, "上次中断的录音").FillWidth().MinWidth(0).FontSize(a.fonts.caption)
				if appButton(c, a, "用 Apple 重新转写", snapshot.Busy).Clicked() && !snapshot.Busy {
					actions.RetryRetained()
					c.Invalidate()
				}
			}
			if len(snapshot.Entries) == 0 {
				message := "还没有保存的听写记录。"
				if snapshot.Loading {
					message = "正在读取听写记录…"
				} else if snapshot.Error == "" && !snapshot.TextEnabled && !snapshot.AudioEnabled {
					message = "在「通用」中开启文字或录音保存后，新记录会显示在这里。"
				}
				ui.Text(c, message).FillWidth().MinWidth(0).FontSize(a.fonts.body).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
				if !snapshot.Loading && actions.OpenSettings != nil && appButton(c, a, "打开通用设置", false).Clicked() {
					actions.OpenSettings()
					c.Invalidate()
				}
			}
		})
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
				ui.Box(c).Grow(1)
				historyEntryActions(c, a, window, actions, entry, busy, playing)
			})
			if strings.TrimSpace(entry.Text) != "" {
				ui.Text(c, entry.Text).FillWidth().MinWidth(0).FontSize(a.fonts.body)
			} else if entry.DeliveryStatus != "" {
				ui.Text(c, entry.DeliveryStatus).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			} else if entry.RecordingAvailable {
				ui.Text(c, "仅录音").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			} else {
				ui.Text(c, "此记录没有可显示的正文或录音。").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			}
			if entry.TranscriptSource != "" && entry.TranscriptSource != entry.ToolName {
				ui.Text(c, "文字来源："+entry.TranscriptSource).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			}
		})
	})
}

func historyEntryActions(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy, playing bool) {
	if actions.CopyText != nil {
		canCopy := strings.TrimSpace(entry.Text) != ""
		if appButton(c, a, "复制文字", !canCopy || busy).Clicked() && canCopy && !busy {
			if actions.CopyText(entry.ID) {
				c.Toast("已复制")
			}
		}
	}
	if entry.RecordingAvailable {
		if actions.PlayRecording != nil {
			label := "播放录音"
			if entry.RecordingIncomplete {
				label = "播放片段"
			}
			if playing {
				label = "停止播放"
			}
			if appButton(c, a, label, false).Clicked() {
				actions.PlayRecording(entry.ID)
				c.Invalidate()
			}
		}
		if entry.permitsRetranscription() && actions.Retranscribe != nil {
			if appButton(c, a, "用 Apple 重新转写", busy).Clicked() && !busy {
				actions.Retranscribe(entry.ID)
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
