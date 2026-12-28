// [INPUT] History snapshots, original outcomes, recording actions and optional manual polish.
// [OUTPUT] Two-row cards with a selectable saved or page-only transcript or accessible status above the action footer.
// [POS] Virtual history list and native action menus.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	temporary       bool
	storedText      string
	storeRevision   dictationhistory.Revision
	directFinal     bool
	revision        uint64
	wavBytes        int64
	sampleRate      int
	retranscribedBy string
	// Only set on the rendered copy, never persisted with the snapshot.
	transcribing        bool
	sameDayAbove        bool
	sameDayBelow        bool
	ID                  string
	CreatedAt           time.Time
	ToolName            string
	TranscriptSource    string
	Text                string
	outcome             dictationhistory.Outcome
	manual              bool
	RecordingAvailable  bool
	RecordingIncomplete bool
}

func (entry historyPanelEntry) savedTranscript() string {
	if entry.temporary {
		return entry.storedText
	}
	return entry.Text
}

// preserveTemporaryHistoryRow overlays a page-only transcript on a fresh
// Store snapshot only while the original row and transcript are unchanged.
func preserveTemporaryHistoryRow(current, incoming historyPanelEntry) historyPanelEntry {
	if !current.temporary || incoming.temporary || current.ID == "" || current.ID != incoming.ID ||
		!current.storeRevision.Matches(incoming.storeRevision) || current.storedText != incoming.Text {
		return incoming
	}
	incoming.temporary = true
	incoming.storedText = current.storedText
	incoming.Text = current.Text
	incoming.manual = current.manual
	incoming.retranscribedBy = current.retranscribedBy
	incoming.TranscriptSource = current.TranscriptSource
	return incoming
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
	Polish         *ManualPolishController
	Snapshot       func() historyPanelSnapshot
	OpenSettings   func()
	CopyText       func(string) bool
	PlayRecording  func(string)
	DeleteEntry    func(string)
	Providers      []recordedProvider
	ProviderStatus string
	Retranscribe   func(string, string, string)
	Configure      func()
	Symbol         func(string, bool, float32, ui.Color) *ui.Bitmap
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
	s.clearDevPolish()
	s.manualPolish().Cancel()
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
	var preview ManualPolishPreview
	actions.Polish = s.manualPolish()
	if actions.Polish != nil {
		preview = actions.Polish.reconcile(snapshot)
	}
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
	hasNotice := len(snapshot.Entries) == 0 || snapshot.Status != "" || snapshot.RetryRetained
	if hasNotice || s.devPolish != nil {
		header = 1
	}
	today := c.Now().Local()
	y, m, d := today.Date()
	c.After(time.Date(y, m, d+1, 0, 0, 0, 0, today.Location()).Sub(today))
	settingsScrollingContent(ui.List(c, &s.historyList, header+len(snapshot.Entries)).TrackScroll(scroll)).Gap(0).ItemKey(func(i int) any {
		if i < header {
			return i
		}
		return snapshot.Entries[i-header].ID
	}).Rows(func(row ui.ListRow) {
		if row.Index < header {
			if s.devPolish != nil {
				s.devPolishHeader(row.Context, a, preview)
				if hasNotice {
					ui.Box(row.Context).Height(spaceMD)
				}
			}
			if hasNotice {
				historyListHeader(row.Context, a, snapshot, actions)
			}
			return
		}
		i := row.Index - header
		entry := snapshot.Entries[i]
		// Keep a virtual row per record so prepends and page extensions retain
		// the scroll anchor and the selection, even across day boundaries.
		entry.sameDayAbove = i > 0 && sameHistoryDay(snapshot.Entries[i-1].CreatedAt, entry.CreatedAt)
		entry.sameDayBelow = i+1 < len(snapshot.Entries) && sameHistoryDay(entry.CreatedAt, snapshot.Entries[i+1].CreatedAt)
		entry.transcribing = snapshot.ActiveRecordID != "" && snapshot.ActiveRecordID == entry.ID
		if !entry.sameDayAbove {
			var gap float32
			if row.Index > 0 {
				gap = spaceLG
			}
			ui.Text(row.Context, historyDateLabel(entry.CreatedAt, today)).Margin(gap, settingsRowInset, spaceSM).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
		}
		historyEntryCard(row.Context.Key("record"), a, s.window, actions, entry, snapshot.Busy, snapshot.PlayingID == entry.ID)
		if preview.State != ManualPolishIdle && preview.EntryID == entry.ID {
			actions.Polish.card(row.Context, a, preview, s.writeDictationClipboard)
		}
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

func sameHistoryDay(a, b time.Time) bool {
	ay, am, ad := a.Local().Date()
	by, bm, bd := b.Local().Date()
	return ay == by && am == bm && ad == bd
}

func historyDateLabel(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	switch {
	case sameHistoryDay(at, now):
		return "今天"
	case sameHistoryDay(at, now.AddDate(0, 0, -1)):
		return "昨天"
	case at.Year() == now.Year():
		return at.Format("01月02日")
	default:
		return at.Format("2006年01月02日")
	}
}

func (entry historyPanelEntry) durationLabel() string {
	n, err := recordedWAVSamples(entry.wavBytes, entry.sampleRate)
	if !entry.RecordingAvailable || err != nil {
		return ""
	}
	return strconv.FormatFloat(float64(n)/16000, 'f', 1, 64) + "s"
}

func (entry historyPanelEntry) transcriptionTip() string {
	if entry.retranscribedBy == "" || historyModelName(entry.retranscribedBy) == historyModelName(entry.ToolName) || strings.TrimSpace(entry.Text) == "" {
		return ""
	}
	return "原录音工具：" + historyDisplayLabel(entry.ToolName) + "\n当前转写模型：" + historyDisplayLabel(entry.retranscribedBy)
}

func historyDisplayLabel(name string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(name, "·", " ")), " ")
}

type historyStatus struct {
	label, tip    string
	highlightCopy bool
}

const historyProgressTip = "正在重新转写本条记录。"

func (status historyStatus) text(c *ui.Context) ui.Element {
	return ui.Text(c, status.label).Role(ui.RoleStatus).Label(status.label).Description(status.tip).Tooltip(status.tip)
}

func (entry historyPanelEntry) status(canRetry bool) historyStatus {
	var status historyStatus
	hasText := strings.TrimSpace(entry.Text) != ""
	o := entry.outcome
	switch o.Delivery {
	case dictationhistory.DeliveryBlocked:
		status.label = "未自动粘贴"
		status.tip = "未自动粘贴。"
		if hasText {
			status.highlightCopy = true
			status.tip = "未自动粘贴，已保存文字。可复制后手动粘贴。"
		}
		if o.Detail == dictationhistory.DetailSelectionChanged {
			status.tip = "原窗口的选区已改变。" + status.tip
		}
	case dictationhistory.DeliveryUnverified:
		// Cmd+V / text events on Chromium, Electron and terminals have no
		// system-level readback ACK; keep sent_unverified in logs/outcomes
		// without surfacing a persistent uncertainty badge on normal rows.
	case dictationhistory.DeliveryRestoreFailed:
		status.label, status.tip = "剪贴板未恢复", "听写后未能恢复剪贴板。请核对原窗口和剪贴板。"
	case dictationhistory.DeliveryAvailable:
		if hasText {
			status.label, status.tip = "仅供复制", "本句已保存，未再次发送。"
		}
	case dictationhistory.DeliveryIMEUnobserved:
		status.label = "输入法可能已写入，请核对原窗口"
		status.tip = status.label + "。"
		if hasText {
			status.label = "请核对原窗口"
		}
		if entry.RecordingAvailable && !entry.manual {
			status.tip += "重新转写只更新本条记录。"
		}
	}
	if entry.manual && hasText && status.label != "" {
		if o.Delivery == dictationhistory.DeliveryBlocked || o.Delivery == dictationhistory.DeliveryAvailable {
			status.label = "原句未粘贴"
		} else {
			status.label = "原句待核对"
		}
		status.tip += "重新转写只更新记录，未写入编辑器。"
	}
	if !hasText {
		reason := ""
		switch o.Reason {
		case dictationhistory.ReasonTextNotRetained:
			reason = "未保留文字"
		case dictationhistory.ReasonInterrupted:
			reason = "识别中断"
		case dictationhistory.ReasonCancelled:
			reason = "已取消识别"
		case dictationhistory.ReasonTimeout:
			reason = "识别超时"
		case dictationhistory.ReasonFailed:
			reason = "识别失败"
		case dictationhistory.ReasonEmptyFinal:
			reason = "未识别出文字"
		}
		if reason != "" {
			if status.label == "" {
				status.label = reason
			}
			status.tip += reason + "。"
		} else if status.label == "" {
			if entry.RecordingAvailable {
				status.label, status.tip = "仅录音", "已保留录音，未记录原因。"
			} else {
				status.label, status.tip = "无可用内容", "此记录没有可显示的正文或录音。"
			}
		}
		if canRetry && entry.RecordingAvailable {
			if entry.RecordingIncomplete {
				status.tip += "可转写片段。"
			} else {
				status.tip += "可重新转写。"
			}
		}
	}
	return status
}

func historyEntryCard(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy, playing bool) {
	var top, bottom float32
	if !entry.sameDayAbove {
		top = settingsGroupRadius
	}
	if !entry.sameDayBelow {
		bottom = settingsGroupRadius
	}
	row := ui.Column(c).FillWidth().MinWidth(0).Background(a.theme.Surface).Radius(top, top, bottom, bottom).Padding(0, spaceMD)
	if actions.Polish != nil && row.FocusWithin() {
		actions.Polish.focusEntry(entry.ID)
	}
	active := row.Hovered() || row.FocusWithin() || playing
	row.Children(func() {
		if entry.sameDayAbove {
			sectionLine(c, a)
		}
		hasText := strings.TrimSpace(entry.Text) != ""
		var providers []recordedProvider
		var issue error
		if entry.RecordingAvailable && actions.Retranscribe != nil {
			providers, issue = entry.providersForRecording(actions.Providers)
		}
		status := entry.status(!busy && len(providers) > 0)
		ui.Column(c).Key("content").FillWidth().MinWidth(0).Gap(spaceXS).Padding(spaceMD, 0, spaceSM).Children(func() {
			if hasText {
				ui.Text(c.Key("history-body-"+strconv.FormatUint(entry.revision, 10)), entry.Text).Selectable().FillWidth().MinWidth(0).FontSize(a.fonts.body).TextColor(a.theme.Text)
			} else {
				status.text(c).FillWidth().MinWidth(0).FontSize(a.fonts.body).TextColor(a.theme.TextMuted)
			}
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceMD).Children(func() {
				historyMetadata(c, a, actions, entry)
				if hasText && status.label != "" {
					status.text(c).SingleLine().Shrink(0).FontSize(a.fonts.caption).TextColor(a.theme.Text)
				}
				if entry.transcribing {
					progress := historyStatus{label: "转写中", tip: historyProgressTip}
					progress.text(c).SingleLine().Shrink(0).FontSize(a.fonts.caption).TextColor(a.theme.Text)
				}
				ui.Box(c).Grow(1)
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(10).Children(func() {
					historyEntryActions(c, a, window, actions, entry, busy, playing, active, status, providers, issue)
				})
			})
		})
	})
}

func historyMetadata(c *ui.Context, a appearance, actions historyPanelActions, entry historyPanelEntry) {
	label := func(text string) ui.Element {
		return ui.Text(c, text).SingleLine().Shrink(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
	}
	label(entry.CreatedAt.Local().Format("15:04"))
	if entry.temporary {
		historyBadge(c, a, actions, "仅本页", "info.circle", "此转写结果只显示在当前历史页，不写入已保存记录；离开历史页后清除。", a.theme.TextMuted, a.theme.SurfaceHover)
	}
	if name := historyModelName(entry.ToolName); name != "" {
		label(name).Shrink(1).MinWidth(0).Tooltip(historyDisplayLabel(entry.ToolName)).Description(historyDisplayLabel(entry.ToolName))
	}
	if duration := entry.durationLabel(); duration != "" {
		label(duration)
	}
	if tip := entry.transcriptionTip(); tip != "" {
		historyBadge(c, a, actions, "已转写", "info.circle", tip, a.theme.TextMuted, a.theme.SurfaceHover)
	}
	if entry.RecordingIncomplete {
		// Theme.Danger is deliberately neutral. Keep the recording warning local.
		fg, bg := ui.Hex("#b42318"), ui.Hex("#fee4e2")
		if a.theme.Dark {
			fg, bg = ui.Hex("#ffa39b"), ui.Hex("#512326")
		}
		historyBadge(c, a, actions, "录音不完整", "exclamationmark.circle.fill", "收音中断或录音时长短于按键时长，可能存在片段缺失。", fg, bg)
	}
}

func historyBadge(c *ui.Context, a appearance, actions historyPanelActions, label, icon, tip string, fg, bg ui.Color) {
	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(spaceXS).Padding(2, 6).Radius(controlRadius).Background(bg).Tooltip(tip).Description(tip).Role(ui.RoleStatus).Label(label).Children(func() {
		if icon == "exclamationmark.circle.fill" {
			actions.symbol(c, a, icon, accessoryIconSize, fg)
		}
		ui.Text(c, label).SingleLine().FontSize(a.fonts.caption).TextColor(fg)
		if icon == "info.circle" {
			actions.symbol(c, a, icon, accessoryIconSize, fg)
		}
	})
}

func (actions historyPanelActions) symbol(c *ui.Context, a appearance, name string, size float32, tint ui.Color) {
	if actions.Symbol != nil {
		if bitmap := actions.Symbol(name, a.theme.Dark, size, tint); bitmap != nil {
			ui.Image(c, bitmap).Width(size).Height(size).Fit(ui.Contain).Shrink(0)
		}
	}
}

func (actions historyPanelActions) iconButton(c *ui.Context, a appearance, label, icon string, disabled, active bool) ui.Element {
	b := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Tooltip(label).Disabled(disabled).Width(26).Height(26).Radius(controlRadius)
	tint := a.theme.TextMuted
	if !disabled {
		if active || b.Hovered() || b.FocusVisible() {
			tint = a.theme.Text
		}
		if b.Pressed() {
			b.Background(a.theme.SurfacePressed)
		} else if b.Hovered() || b.FocusVisible() {
			b.Background(a.theme.SurfaceHover)
		}
	}
	if icon == "checkmark" {
		tint = ui.Hex("#14804a")
		if a.theme.Dark {
			tint = ui.Hex("#5ed58c")
		}
	}
	b.Children(func() { actions.symbol(c, a, icon, 16, tint) })
	return b
}

func historyEntryActions(c *ui.Context, a appearance, window *mygo.Window, actions historyPanelActions, entry historyPanelEntry, busy, playing, active bool, status historyStatus, providers []recordedProvider, issue error) {
	if actions.CopyText != nil {
		canCopy := strings.TrimSpace(entry.Text) != ""
		slot := ui.Box(c).Key("copy-" + strconv.FormatUint(entry.revision, 10))
		until := ui.Local(slot, "copied", func() time.Time { return time.Time{} })
		slot.Children(func() {
			icon, label := "doc.on.doc", "复制文字"
			if c.Now().Before(*until) {
				icon, label = "checkmark", "已复制"
				c.After(until.Sub(c.Now()))
			}
			copyButton := actions.iconButton(c, a, label, icon, !canCopy, active || status.highlightCopy)
			if !canCopy {
				copyButton.Description("没有可复制的文字").Tooltip("没有可复制的文字")
			} else if status.highlightCopy && icon != "checkmark" {
				copyButton.Description(status.tip).Tooltip(label + "。" + status.tip)
			}
			if copyButton.Clicked() && canCopy && actions.CopyText(entry.ID) {
				*until = c.Now().Add(1500 * time.Millisecond)
				c.Toast("已复制")
				c.Invalidate()
			}
		})
	}
	if entry.RecordingAvailable && actions.PlayRecording != nil {
		label, icon := "播放录音", "play.fill"
		if entry.RecordingIncomplete {
			label = "播放片段"
		}
		if playing {
			label, icon = "停止播放", "stop.fill"
		}
		if actions.iconButton(c, a, label, icon, false, active).Clicked() {
			actions.PlayRecording(entry.ID)
			c.Invalidate()
		}
	}
	if entry.permitsRetranscription() && actions.Retranscribe != nil {
		historyRetranscribeButton(c, a, actions, entry, busy, active, status, providers, issue)
	}
	canPolish := actions.Polish.permits(entry)
	if actions.DeleteEntry != nil || canPolish {
		actions.iconButton(c.Key("more"), a, "更多操作", "ellipsis", false, active).Menu(func(m *ui.Menu) {
			if canPolish && m.Item("润色…").ID("polish-"+entry.ID+"/"+strconv.FormatUint(entry.revision, 10)).Chosen() {
				actions.Polish.PrepareConfirm(entry)
				c.Invalidate()
			}
			if actions.DeleteEntry != nil && m.Item("删除此记录…").Danger().Chosen() {
				actions.Polish.Cancel()
				confirmDeleteHistoryEntry(window, entry, actions.DeleteEntry)
			}
		}).Role(ui.RoleButton)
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

func historyDestinationTitle(p recordedProvider, fragment bool) string {
	if p.kind != recordedCloudKind {
		return historyDisplayLabel(p.name)
	}
	action := "转写"
	if fragment {
		action = "转写片段"
	}
	return "发送至" + historyDisplayLabel(p.name) + action
}

func historyRetranscribeButton(c *ui.Context, a appearance, actions historyPanelActions, entry historyPanelEntry, busy, active bool, status historyStatus, providers []recordedProvider, err error) {
	if entry.transcribing {
		actions.iconButton(c, a, "转写中…", "hourglass", true, false).Description(historyProgressTip).Tooltip(historyProgressTip)
		return
	}
	pending := actions.ProviderStatus != ""
	menu := len(providers) > 0 || pending
	label := "重新转写"
	if entry.RecordingIncomplete {
		label = "转写片段"
	}
	if !menu {
		label = "配置转写引擎"
	}
	if err != nil && !pending {
		label, busy = recordingIssue(err), true
	}
	// Bind a native menu choice to both the record revision and the exact
	// provider generation. A late inventory change must never redirect it.
	id := "history-action-" + entry.ID + "/" + strconv.FormatUint(entry.revision, 10)
	if !menu {
		if actions.iconButton(c.Key(id+"/configure"), a, label, "arrow.clockwise", busy, active).Clicked() && !busy && actions.Configure != nil {
			actions.Configure()
			c.Invalidate()
		}
		return
	}
	retry := actions.iconButton(c.Key(id), a, label, "arrow.clockwise", busy, active || strings.TrimSpace(entry.Text) == "" && len(providers) > 0)
	if status.tip != "" {
		retry.Description(status.tip).Tooltip(label + "。" + status.tip)
	}
	retry.Menu(func(m *ui.Menu) {
		for _, p := range providers {
			title := historyDestinationTitle(p, entry.RecordingIncomplete)
			if m.Item(title).ID(p.key+"/"+p.generation).Chosen() && !busy {
				actions.Polish.Cancel()
				actions.Retranscribe(entry.ID, p.key, p.generation)
			}
		}
		if pending {
			m.Item(actions.ProviderStatus).Disabled(true)
			if len(providers) == 0 && m.Item("管理转写引擎").Chosen() && !busy && actions.Configure != nil {
				actions.Configure()
			}
		}
	}).Role(ui.RoleButton)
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
