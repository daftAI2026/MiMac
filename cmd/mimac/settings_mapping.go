// [INPUT] Active profiles, ready voice tools, configured cloud providers and verified offline models.
// [OUTPUT] Device selection empty state, voice targets, device controls and recorder handoff.
// [POS] Workspace mapping page. Update CLAUDE.md with this contract.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"cmp"
	"errors"
	"math"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/platform/statuscolor"
	"mimac.local/mimac/internal/voicetools"
)

var errMappingVoiceChoiceUnavailable = errors.New("mapping voice choice is no longer available")

type mappingVoiceChoice struct {
	label     string
	compact   string
	tool      *voiceTool
	provider  speechProvider
	offlineID string
	artwork   string
}

func (s *shell) mappingSettings(c *ui.Context, a appearance) {
	profiles := s.mappingDevices()
	if len(profiles) == 0 && s.bindings.Devices != nil && !s.mappingLoadFailed && s.mappingView.profileID == "" {
		ui.Column(c).Fill().Gap(spaceMD).Center().Children(func() {
			ui.Column(c).Gap(spaceXS).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "尚未启用输入设备").FontSize(a.fonts.title).FontWeight(600).Role(ui.RoleHeading).Level(2)
				ui.Text(c, "选择键盘或小米遥控器，开始配置按键与语音输入").FontSize(a.fonts.body).TextColor(a.theme.TextMuted)
			})
			const keyboardLabel, remoteLabel = "使用键盘", "连接小米遥控器"
			width, _ := c.MeasureText(0, ui.Span{Text: remoteLabel, Font: a.theme.Font, Size: a.fonts.body})
			width = float32(math.Ceil(float64((width+2*(spaceLG+lineWidth))/spaceXS))) * spaceXS
			ui.Row(c).Gap(spaceSM).Children(func() {
				if appButton(c, a, keyboardLabel, false).Width(width).Label(keyboardLabel).Clicked() {
					s.viewMappingDevice(keyboard.ProfileID)
					if err := s.toggleWorkspaceKeyboard(true); err != nil {
						s.mappingError = "无法启用键盘"
					}
				}
				if appButton(c, a, remoteLabel, false).Width(width).Label(remoteLabel).Clicked() {
					s.viewMappingDevice(s.activeProfile().ID)
					s.beginSettingsModal(deviceConnectionModalID, false, s.activeProfile().ID)
				}
			})
		})
		return
	}
	profile := s.mappingProfileFrom(profiles)
	isKeyboard := profile.ID == keyboard.ProfileID
	s.loadCloudProviderStatuses()
	activeVoiceTools := make([]*voiceTool, 0, len(s.tools))
	for _, tool := range s.tools {
		if tool != nil && tool.active {
			activeVoiceTools = append(activeVoiceTools, tool)
		}
	}
	voiceChoices := s.mappingVoiceChoices(activeVoiceTools)
	if isKeyboard {
		voiceChoices = systemMicChoices(voiceChoices)
	}
	// Size the shared column for every button label, excluding menu-only detail.
	choiceWidth := max(mappingChoiceWidth, appMenuButtonWidth(c, a, s.voiceSelectionLabel()))
	for _, choice := range voiceChoices {
		choiceWidth = max(choiceWidth, appMenuButtonWidth(c, a, cmp.Or(choice.compact, choice.label)))
	}
	// Keep the usual split unless a source-qualified model would wrap a key
	// name and push the last row out of the fixed-height list.
	var keyWidth float32
	for _, button := range profile.Buttons {
		width, _ := c.MeasureText(0, ui.Span{Text: button.Label, Font: a.theme.Font, Size: a.fonts.body})
		keyWidth = max(keyWidth, width)
	}
	fixedWidth := 2*settingsRowInset + keyWidth + 2*spaceSM + mappingDefaultWidth
	// Leave room for the remote and the key names even with a long import.
	// The native menu retains the full name when the button runs out of space.
	const maxListWidth = windowMinWidth - sidebarWidth - 2*settingsPaneInset - windowInset - modelMaxWidth
	choiceWidth = min(choiceWidth, max(mappingChoiceWidth, maxListWidth-fixedWidth-mappingMenuWidth-spaceSM))
	actionWidth := choiceWidth + mappingMenuWidth + spaceSM
	listMinWidth := min(maxListWidth, fixedWidth+actionWidth)
	if !isKeyboard && s.selectedButton == "" {
		s.selectedButton = profile.Model.DefaultSelectedButtonID
	}

	rowHeight := mappingRowHeight(c, a)
	buttonHeight := rowHeight - 2*settingsRowPadding
	frameHeight := mappingReferenceFrameHeight(a.fonts.caption, rowHeight)
	preview := "遥控器预览"
	if isKeyboard {
		preview = "键盘预览"
	}
	ui.Row(c).Fill().MinWidth(0).AlignItems(ui.Start).Gap(windowInset).Children(func() {
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Height(frameHeight).MaxHeightPercent(100).MinHeight(0).Role(ui.RoleGroup).Label(preview).Gap(sectionGap).AlignItems(ui.Center).Children(func() {
			s.mappingDeviceHeader(c, a, profile, profiles)
			s.mappingDeviceStage(c, a, profile)
			s.mappingDeviceFooter(c, a, isKeyboard, buttonHeight)
		})
		s.mappingActionTable(c, a, profile, voiceChoices, mappingTableSize{choiceWidth, actionWidth, listMinWidth, frameHeight, rowHeight, buttonHeight})
	})
}

func systemMicChoices(choices []mappingVoiceChoice) []mappingVoiceChoice {
	return slices.DeleteFunc(choices, func(c mappingVoiceChoice) bool { return c.tool == nil || !supportsSystemMic(c.tool.id, c.provider) })
}

func (s *shell) mappingVoiceChoices(active []*voiceTool) []mappingVoiceChoice {
	choices := make([]mappingVoiceChoice, 0, len(s.cloudSpeechConfiguredChoices))
	cloud := s.cloudSpeechTool()
	if cloud != nil && !s.toolLoadFailed {
		providers := slices.Clone(s.cloudSpeechConfiguredChoices)
		if cloud.active && cloud.snapshot.State == voicetools.Ready && s.currentVoiceTool == cloud.id {
			current := s.currentCloudProvider()
			if current != (speechProvider{}) && !slices.Contains(providers, current) {
				providers = append(providers, current)
			}
		}
		for _, provider := range providers {
			labels := s.cloudModelLabels(provider)
			if labels.sourced == "" {
				continue
			}
			choices = append(choices, mappingVoiceChoice{
				label: labels.sourced, compact: labels.compact, tool: cloud, provider: provider,
				artwork: cloudProviderArtworkAsset(provider),
			})
		}
	}
	local := s.voiceToolByID(localASRToolID)
	if local != nil {
		if !local.active && local.sequence == 0 && (s.window != nil && !s.window.IsDestroyed() || s.onboarding.window != nil && !s.onboarding.window.IsDestroyed()) {
			s.inspectOfflineModels()
		}
		// Keep only ready choices before sorting. An empty installation
		// must not copy or fold names for the entire recommendation list.
		var ready []voicetools.ModelChoice
		for i := range local.snapshot.Models {
			if local.snapshot.Models[i].Ready {
				ready = append(ready, local.snapshot.Models[i])
			}
		}
		sortLocalASRModels(ready)
		choices = slices.Grow(choices, len(ready))
		for _, model := range ready {
			choices = append(choices, mappingVoiceChoice{
				label: localASRChoiceLabel(local, model), tool: local, offlineID: model.ID,
				artwork: localASRModelArtworkAsset(model),
			})
		}
	}
	for _, tool := range active {
		if tool == nil || !tool.active || tool.busy || tool.snapshot.State != voicetools.Ready ||
			tool.id == openAISpeechToolID || tool.id == localASRToolID || isCloudSpeechTool(tool.id) {
			continue
		}
		choices = append(choices, mappingVoiceChoice{label: s.voiceToolSelectionName(tool), tool: tool})
	}
	return choices
}

func (s *shell) mappingVoiceSelection(c *ui.Context, a appearance, choices []mappingVoiceChoice, width, height float32) {
	label := s.voiceSelectionLabel()
	if s.mappingProfile().ID == keyboard.ProfileID && !s.systemMicReady() && !voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) {
		label = "选择语音工具"
	}
	if len(choices) == 0 {
		button := appButton(c, a, label, false).Label("选择语音工具").Width(width).MinHeight(height).Padding(controlInset, spaceSM)
		if button.Clicked() {
			s.endShortcutRecording()
			s.showPage(pagePlugins)
		}
		return
	}
	selectionDisabled := s.toolLoadFailed || s.closing
	configurationBusy := s.speechConfigurationBusy()
	appMenuButton(c, a, label, selectionDisabled, s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize), func(menu *ui.Menu) {
		currentProvider := speechProvider{}
		if s.currentVoiceTool == openAISpeechToolID {
			currentProvider = s.currentCloudProvider()
		}
		for _, choice := range choices {
			cloud := choice.provider != (speechProvider{})
			checked := choice.tool != nil && choice.tool.id == s.currentVoiceTool
			if cloud {
				checked = choice.tool != nil && choice.tool.id == s.currentVoiceTool && choice.provider == currentProvider
			}
			if choice.offlineID != "" && choice.tool != nil && choice.tool.id == s.currentVoiceTool {
				checked = choice.offlineID == choice.tool.snapshot.ModelID
			}
			disabled := (cloud && (configurationBusy || s.cloudSpeechSaving)) ||
				(choice.offlineID != "" && configurationBusy)
			item := menu.Item(choice.label).Icon(s.mappingVoiceMenuIcon(choice)).Checked(checked).Disabled(disabled)
			reselectCurrent := choice.tool != nil && choice.tool.id == s.currentVoiceTool &&
				!cloud && choice.offlineID == "" && choice.tool.requiredInputSource != nil
			if item.Chosen() && (!checked || reselectCurrent) && !selectionDisabled && !disabled {
				s.chooseMappingVoiceChoice(c, choice)
			}
		}
	}).Label("选择语音工具").Width(width).MinWidth(width).MinHeight(height).Padding(controlInset, spaceSM)
}

func (s *shell) chooseMappingVoiceChoice(c *ui.Context, choice mappingVoiceChoice) {
	s.endShortcutRecording()
	var err error
	switch {
	case choice.provider != (speechProvider{}):
		err = s.selectCloudSpeechProvider(choice.provider)
	case choice.offlineID != "":
		var model voicetools.ModelChoice
		if choice.tool != nil {
			for _, candidate := range choice.tool.snapshot.Models {
				if candidate.ID == choice.offlineID && candidate.Ready {
					model = candidate
					break
				}
			}
		}
		if model.ID == "" {
			err = errMappingVoiceChoiceUnavailable
		} else {
			err = s.selectLocalASRModelFromCatalog(choice.tool, model)
		}
	default:
		err = s.selectVoiceTool(choice.tool)
	}
	if err != nil && s.toolError == "" {
		s.toolError = "无法切换语音工具"
	}
	c.Invalidate()
}

func (s *shell) mappingFooter(c *ui.Context, a appearance, buttonHeight float32) {
	message := ""
	if s.editButton == "" {
		message = s.mappingFooterError()
	}
	permission := s.deviceNeedsPermission || s.outputNeedsPermission
	label, disabled := s.remoteButtonLabel(), s.remoteButtonDisabled()
	openSettings := permission && label == remoteEnableLabel && s.remoteIntentAllowsStart()
	if openSettings {
		label, disabled = "打开设置", false
	}
	state := readyIndicatorFooterState{permission: permission, message: message, action: label, busy: disabled}
	footer := ui.Column(c).Key("mapping-status-footer").FillWidth().Gap(spaceSM).Padding(0, 0, settingsRowPadding, 0).AlignItems(ui.Center)
	footer.Children(func() {
		if message != "" {
			ui.Text(c, message).FillWidth().TextAlign(ui.Center).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
		}
		s.mappingStatusRow(c, a, s.remoteLabel(), s.remoteTone(), s.remoteEnabled(), s.window, footer, state)
		if s.waitingForRemoteBluetooth() {
			if appButton(c, a, "管理权限…", false).Clicked() {
				s.openWorkspacePermissions()
			}
		}
		if appButton(c, a, label, disabled).MinHeight(buttonHeight).Clicked() && !disabled {
			if openSettings {
				s.openWorkspacePermissions()
			} else {
				s.toggleRemote()
			}
		}
	})
}

func (s *shell) mappingStatusRow(c *ui.Context, a appearance, label string, tone statusTone, enabled bool, window *mygo.Window, footer ui.Element, footerState readyIndicatorFooterState) {
	color := a.statusColor(tone)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).Gap(spaceSM).Children(func() {
		if tone == toneWarning || tone == toneError {
			s.clearReadyIndicator()
			ui.Text(c, "!").FontSize(a.fonts.caption).TextColor(color)
		} else if enabled && tone == toneActive {
			activeColor := a.theme.Success
			if systemGreen, err := statuscolor.SystemGreen(a.theme.Dark); err == nil {
				activeColor = systemGreen
			}
			element := readyIndicatorSlot(c)
			if !s.syncReadyIndicator(c, element, footer, activeColor, label, footerState, a.fonts.caption, a.fonts.body, window, c.Preferences().ReduceMotion) {
				drawReadyIndicatorFallback(element, activeColor)
			}
		} else {
			s.clearReadyIndicator()
		}
		ui.Text(c, label).FontSize(a.fonts.caption).TextColor(color).Role(ui.RoleStatus)
	})
}

func (s *shell) beginShortcutRecording(id string) {
	if id == s.voiceButtonID() {
		return
	}
	if s.coordinator != nil {
		snapshot := s.coordinator.core.Snapshot()
		sinkHasHeldKeys := s.coordinator.sink != nil && len(s.coordinator.sink.Held()) != 0
		if len(snapshot.PressedButtons) != 0 {
			s.mappingError = "请先松开遥控器按键"
			return
		}
		if len(snapshot.HeldKeys) != 0 || len(snapshot.RecoveryKeys) != 0 || sinkHasHeldKeys {
			s.mappingError = "请先停用按键输出，再录入快捷键"
			return
		}
	}
	s.keyboardInput.listener.SetPaused(true)
	s.recorderModifier = 0
	s.editButton, s.mappingError = id, ""
	if id != keyboardTriggerRecorder {
		s.selectedButton, s.revealButton = id, id
	}
	s.recorderFocus.Focus()
	s.syncRecorderAccelerators()
}

func (s *shell) endShortcutRecording() {
	s.editButton = ""
	s.recorderModifier = 0
	s.syncKeyboardGate()
	s.syncRecorderAccelerators()
}

func (s *shell) mappingMenu(id string) *mygo.Menu {
	if id == s.voiceButtonID() {
		return mygo.NewMenu([]*mygo.MenuItem{})
	}
	profileID := s.activeProfile().ID
	_, toolBound := s.profile.ToolActions[profileID][id]
	items := make([]*mygo.MenuItem, 0, 15)
	for _, option := range []struct{ label, value string }{
		{"使用设备默认", ""}, {"↑", "Up"}, {"↓", "Down"}, {"←", "Left"}, {"→", "Right"},
		{"确认 ↩", "Return"}, {"返回 ⎋", "Escape"}, {"空格", "Space"},
		{"复制 ⌘C", "Command+C"}, {"粘贴 ⌘V", "Command+V"},
	} {
		items = append(items, &mygo.MenuItem{Label: option.label, Checked: !toolBound && s.profile.Profiles[profileID][id] == option.value,
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if !s.closing && s.mappingProfile().ID == profileID {
					s.saveMapping(id, option.value)
				}
			}})
	}
	items = append(items, mygo.Separator(), &mygo.MenuItem{Label: "录入快捷键…", Click: func(*mygo.MenuItem, *mygo.Window) {
		if !s.closing && s.mappingProfile().ID == profileID {
			s.beginShortcutRecording(id)
			s.invalidateDeviceView()
		}
	}})
	items = append(items, mygo.Separator())
	items = append(items, s.toolShortcutMenuItems(profileID, id)...)
	return mygo.NewMenu(items)
}
