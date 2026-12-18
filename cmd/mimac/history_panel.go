package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
)

type historyPanelEntry struct {
	storeRevision       dictationhistory.Revision
	revision            uint64
	wavBytes            int64
	sampleRate          int
	transcribing        bool // Set only on the rendered copy.
	ID                  string
	CreatedAt           time.Time
	ToolName            string
	TranscriptSource    string
	Text                string
	DeliveryStatus      string
	RecordingAvailable  bool
	RecordingIncomplete bool
}

func (entry historyPanelEntry) permitsRetranscription() bool {
	return entry.RecordingAvailable
}

func (entry historyPanelEntry) checkProvider(p recordedProvider) error {
	if p.modes&manualMode == 0 || p.protocol == 0 {
		return errRecordingUnsupported
	}
	// Without an estimate, defer length validation to ReadWAV.
	if entry.wavBytes == 0 && entry.sampleRate == 0 {
		return nil
	}
	n, err := recordedWAVSamples(entry.wavBytes, entry.sampleRate)
	if err != nil {
		return err
	}
	return p.checkSamples(manualMode, n)
}

// Filtering never consults the store, credentials or the network.
func (entry historyPanelEntry) providersForRecording(all []recordedProvider) ([]recordedProvider, error) {
	var eligible []recordedProvider
	var reason error
	for i, p := range all {
		if err := entry.checkProvider(p); err != nil {
			if eligible == nil {
				eligible = make([]recordedProvider, 0, len(all))
				eligible = append(eligible, all[:i]...)
			}
			if reason == nil || reason == errRecordingUnsupported {
				reason = err
			}
		} else if eligible != nil {
			eligible = append(eligible, p)
		}
	}
	if eligible == nil {
		return all, nil
	}
	if len(eligible) > 0 {
		return eligible, nil
	}
	return nil, reason
}

type historyPanelSnapshot struct {
	TextEnabled    bool
	AudioEnabled   bool
	Loading        bool
	Busy           bool
	ActiveRecordID string
	Error          string
	Status         string
	PlayingID      string
	RetryRetained  bool
	Entries        []historyPanelEntry
}

type historyPanelActions struct {
	Snapshot       func() historyPanelSnapshot
	OpenSettings   func()
	CopyText       func(string) bool
	PlayRecording  func(string)
	DeleteEntry    func(string)
	Providers      []recordedProvider
	ProviderStatus string
	Retranscribe   func(string, string, string)
	Configure      func()
	MenuIndicator  func(bool) *ui.Bitmap
	RetryRetained  func()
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
	s.stopRecordedHistory()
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
	if len(snapshot.Entries) != 0 && snapshot.Error != "" {
		c.Toast(snapshot.Error)
		s.historyError, snapshot.Error = "", ""
	}
	header := 0
	if len(snapshot.Entries) == 0 || snapshot.Status != "" || snapshot.RetryRetained {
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
		entry.transcribing = snapshot.ActiveRecordID != "" && snapshot.ActiveRecordID == entry.ID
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
			// Reserve the action group first. Only the model name may truncate.
			ui.Row(c).FillWidth().MinWidth(0).Wrap().Justify(ui.End).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, entry.CreatedAt.Local().Format("2006-01-02 15:04")).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				if entry.ToolName != "" {
					ui.Text(c, entry.ToolName).SingleLine().Grow(1).Basis(0).MinWidth(4 * a.fonts.caption).Tooltip(entry.ToolName).
						FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				} else {
					ui.Box(c).Grow(1)
				}
				ui.Row(c).Shrink(1).MinWidth(0).Wrap().Justify(ui.End).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
					historyEntryActions(c, a, window, actions, entry, busy, playing)
				})
			})
			if strings.TrimSpace(entry.Text) != "" {
				ui.Text(c.Key("history-body-"+strconv.FormatUint(entry.revision, 10)), entry.Text).Selectable().FillWidth().MinWidth(0).FontSize(a.fonts.body)
			} else if entry.DeliveryStatus != "" {
				ui.Text(c, entry.DeliveryStatus).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			} else if entry.RecordingAvailable {
				ui.Text(c, "仅录音").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			} else {
				ui.Text(c, "此记录没有可显示的正文或录音。").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			}
			if entry.RecordingIncomplete && entry.DeliveryStatus != "收音中断，已保留录音片段" {
				ui.Text(c, "录音片段 · 收音可能不完整").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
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
		if appButton(c, a, "复制文字", !canCopy).Clicked() && canCopy {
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
			historyRetranscribeButton(c, a, actions, entry, busy)
		}
	}
	if actions.DeleteEntry != nil {
		if appButton(c, a, "删除", false).Clicked() {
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

func historyActionLabel(fragment bool, providers []recordedProvider, pending bool) string {
	action := "重新转写"
	if fragment {
		action = "转写片段"
	}
	if pending || len(providers) > 1 {
		return action
	}
	if len(providers) == 0 {
		return "配置转写引擎"
	}
	p := providers[0]
	if p.kind == recordedCloudKind {
		if !fragment {
			action = "转写"
		}
		return "发送至" + p.name + action
	}
	return "用 " + p.name + action
}

func historyRetranscribeButton(c *ui.Context, a appearance, actions historyPanelActions, entry historyPanelEntry, busy bool) {
	providers, err := entry.providersForRecording(actions.Providers)
	incomplete := actions.ProviderStatus != ""
	label := historyActionLabel(entry.RecordingIncomplete, providers, incomplete)
	if err != nil && !incomplete {
		label, busy = recordingIssue(err), true
	}
	const progress = "正在转写…"
	width := func(text string) float32 {
		w, _ := c.MeasureText(0, ui.Span{Text: text, Font: a.theme.Font, Size: a.fonts.body})
		return w + 2*(spaceMD+lineWidth)
	}
	menu := len(providers) > 1 || incomplete
	slot := max(width(label), width(progress))
	if menu {
		slot = max(slot, appMenuButtonWidth(c, a, label))
	}
	if entry.transcribing {
		appButton(c, a, progress, true).Width(slot).Justify(ui.Center)
		return
	}
	// A menu can stay open while inventory or row contents change. Match
	// the original destination and generation, never the item's position.
	actionID := "history-action-" + entry.ID + "/" + strconv.FormatUint(entry.revision, 10)
	if menu {
		var indicator *ui.Bitmap
		if actions.MenuIndicator != nil {
			indicator = actions.MenuIndicator(a.theme.Dark)
		}
		appMenuButton(c.Key(actionID), a, label, busy, indicator, func(m *ui.Menu) {
			for _, p := range providers {
				title := p.name
				if p.kind == recordedCloudKind {
					title = historyActionLabel(entry.RecordingIncomplete, []recordedProvider{p}, false)
				}
				if m.Item(title).ID(p.key+"/"+p.generation).Chosen() && !busy {
					actions.Retranscribe(entry.ID, p.key, p.generation)
				}
			}
			if incomplete {
				m.Item(actions.ProviderStatus).Disabled(true)
				if len(providers) == 0 && m.Item("管理转写引擎").Chosen() && !busy && actions.Configure != nil {
					actions.Configure()
				}
			}
		}).Width(slot)
		return
	}
	// Do not reinterpret a press on a menu or a different single action.
	actionID += "/" + label
	if len(providers) == 1 {
		actionID += "/" + providers[0].key + "/" + providers[0].generation
	}
	if appButton(c.Key(actionID), a, label, busy).Width(slot).Justify(ui.Center).Clicked() && !busy {
		if len(providers) == 1 {
			p := providers[0]
			actions.Retranscribe(entry.ID, p.key, p.generation)
		} else if actions.Configure != nil {
			actions.Configure()
		}
		c.Invalidate()
	}
}

func (s *shell) confirmHistoryProvider(id, key, generation string) {
	for _, row := range s.historyRows {
		if row.ID != id {
			continue
		}
		if !row.RecordingIncomplete || row.Text == "" {
			s.startManualHistory(id, key, generation)
			return
		}
		opts := mygo.MessageOptions{Parent: s.window, Type: mygo.MessageWarning, Title: "转写片段", Message: "用录音片段替换当前显示的文字？", Detail: "录音不完整。转写成功后，当前文字将被片段的转写结果替换。", Buttons: []string{"取消", "转写片段"}, CancelButton: 0, DefaultButton: 0}
		revision, epoch := row.revision, s.discoveryID
		go func() {
			result, err := mygo.Dialog.Message(opts)
			if err == nil && result.Button == 1 {
				mygo.RunOnMain(func() {
					if s.discoveryID != epoch {
						return
					}
					for _, current := range s.historyRows {
						if current.ID == id && current.revision == revision {
							s.startManualHistory(id, key, generation)
							return
						}
					}
				})
			}
		}()
		return
	}
}
