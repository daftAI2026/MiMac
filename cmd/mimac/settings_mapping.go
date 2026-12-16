// [INPUT] Active profiles, ready voice tools, configured cloud providers and verified offline models.
// [OUTPUT] Concrete voice targets, remote controls and permission recovery actions.
// [POS] Workspace mapping page. Update CLAUDE.md with this contract.
package main

import (
	"cmp"
	"errors"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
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
	profile := s.activeProfile()
	s.loadCloudProviderStatuses()
	activeVoiceTools := make([]*voiceTool, 0, len(s.tools))
	for _, tool := range s.tools {
		if tool != nil && tool.active {
			activeVoiceTools = append(activeVoiceTools, tool)
		}
	}
	voiceChoices := s.mappingVoiceChoices(activeVoiceTools)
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
	if s.selectedButton == "" {
		s.selectedButton = profile.Model.DefaultSelectedButtonID
	}
	headerHeight := mappingHeaderHeight(a.fonts.caption)
	rowHeight := mappingRowHeight(c, a)
	buttonHeight := rowHeight - 2*settingsRowPadding
	frameHeight := mappingReferenceFrameHeight(a.fonts.caption, rowHeight)
	ui.Row(c).Fill().MinWidth(0).AlignItems(ui.Start).Gap(windowInset).Children(func() {
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Height(frameHeight).MaxHeightPercent(100).MinHeight(0).Role(ui.RoleGroup).Label("遥控器预览").Gap(sectionGap).AlignItems(ui.Center).Children(func() {
			ui.Column(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
				if len(s.deviceProfiles) > 1 {
					appMenuButton(c, a, profile.Name, false, s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize), func(menu *ui.Menu) {
						for _, plugin := range s.deviceProfiles {
							if menu.Item(plugin.Profile.Name).Checked(plugin.Profile.ID == profile.ID).Chosen() {
								if err := s.selectDeviceProfile(plugin.Profile.ID); err != nil {
									s.mappingError = "请先松开按键并停用当前设备"
								}
							}
						}
					}).FillWidth().MinWidth(0)
				} else {
					ui.Text(c, profile.Name).FillWidth().TextAlign(ui.Center).FontSize(a.fonts.body).FontWeight(600)
				}
				s.remoteBatteryIndicator(c, a, ui.Start)
			})
			ui.Column(c).Grow(1).Basis(0).FillWidth().MinHeight(0).AlignItems(ui.Center).Justify(ui.Center).Role(ui.RoleGroup).Label("遥控器展示区").Children(func() {
				s.remoteModel(c, a, profile)
			})
			s.mappingFooter(c, a, buttonHeight)
		})
		ui.Column(c).Grow(mappingListRatio).Basis(0).MinWidth(listMinWidth).Height(frameHeight).MaxHeightPercent(100).MinHeight(0).Role(ui.RoleGroup).Label("按键设置").Gap(spaceSM).Children(func() {
			ui.Row(c).FillWidth().Height(headerHeight).Padding(0, settingsRowInset).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, "按键").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Grow(1).MinWidth(0)
				ui.Text(c, "设备键值").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(mappingDefaultWidth)
				ui.Text(c, "自定义").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(actionWidth)
			})
			ui.Scroll(c).Grow(1).Basis(0).FillWidth().MinHeight(0).Children(func() {
				rows := ui.Column(c).Key("mapping-list/" + profile.ID).Gap(mappingRowGap).FillWidth().MinWidth(0)
				var selectedBounds ui.Rect
				rows.Children(func() {
					for _, button := range profile.Buttons {
						id := button.ID
						row := ui.Column(c).Key(profile.ID+"/row/"+id).Gap(spaceXS).MinHeight(rowHeight).Padding(settingsRowPadding, settingsRowInset).FillWidth().MinWidth(0).Radius(settingsGroupRadius)
						if s.selectedButton == id {
							selectedBounds = row.LayoutBounds()
						}
						if s.revealButton == id {
							row.ScrollIntoView()
							s.revealButton = ""
						}
						row.Children(func() {
							ui.Row(c).FillWidth().MinWidth(0).MinHeight(buttonHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
								voiceButton := id == s.voiceButtonID()
								selectLabel := "选择" + button.Label
								selectButton := ui.ButtonBase(c).Label(selectLabel).Justify(ui.Start).Grow(1).MinWidth(0).MinHeight(buttonHeight).Padding(0).FocusRing(false)
								if selectButton.FocusVisible() {
									selectButton.Border(lineWidth, a.theme.Focus)
								}
								selectButton.Children(func() { ui.Text(c, button.Label).FontSize(a.fonts.body) })
								if selectButton.Clicked() {
									s.selectedButton = id
									s.endShortcutRecording()
									c.Invalidate()
								}
								ui.Text(c, button.DefaultLabel).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(mappingDefaultWidth)
								if voiceButton {
									s.mappingVoiceSelection(c, a, voiceChoices, choiceWidth, buttonHeight)
								} else if s.editButton == id {
									s.shortcutRecorder(c, a, choiceWidth, buttonHeight)
								} else {
									label := s.mappingLabel(profile.ID, id)
									field := appButton(c, a, label, s.mappingLoadFailed).Label(button.Label+"的快捷键").Width(choiceWidth).MinHeight(buttonHeight).Padding(controlInset, spaceSM)
									if field.Clicked() {
										s.beginShortcutRecording(id)
										c.Invalidate()
									}
								}
								if voiceButton {
									ui.Box(c).Width(mappingMenuWidth).MinHeight(buttonHeight).Shrink(0).PassThrough()
								} else {
									menuButton := styleAppButton(ui.ButtonBase(c), a, s.mappingLoadFailed).
										Label(button.Label + "的预设").Role(ui.RoleMenuButton).
										Width(mappingMenuWidth).MinHeight(buttonHeight).Padding(0).Center()
									icon := s.systemSymbol("ellipsis", a.theme.Dark, accessoryIconSize)
									menuButton.Children(func() {
										ui.Box(c).Width(accessoryIconSize).Height(accessoryIconSize).
											AlignItems(ui.Center).Justify(ui.Center).PassThrough().Children(func() {
											if icon != nil {
												image := ui.Image(c, icon).Width(accessoryIconSize).Height(accessoryIconSize).Fit(ui.Contain).Shrink(0)
												if s.mappingLoadFailed {
													image.Opacity(0.55)
												}
											} else {
												dotColor := a.theme.Text
												if s.mappingLoadFailed {
													dotColor = a.disabled
												}
												ui.Row(c).Center().Gap(2).PassThrough().Children(func() {
													for range 3 {
														ui.Box(c).Size(2, 2).Radius(1).Background(dotColor).PassThrough()
													}
												})
											}
										})
									})
									if menuButton.Clicked() {
										s.selectedButton = id
										s.popupMenu(s.mappingMenu(id), menuButton.Bounds())
									}
								}
							})
							if s.editButton == id && s.mappingError != "" {
								ui.Text(c, s.mappingError).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
							}
						})
					}
				})
				movingSelectionBackground(c, rows, selectedBounds, a.theme.Surface, settingsGroupRadius, "mapping-selection")
			})
		})
	})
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
		if !local.active && local.sequence == 0 && s.window != nil && !s.window.IsDestroyed() {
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
	if len(choices) == 0 {
		button := appButton(c, a, s.voiceSelectionLabel(), false).Label("选择语音工具").Width(width).MinHeight(height).Padding(controlInset, spaceSM)
		if button.Clicked() {
			s.endShortcutRecording()
			s.showPage(pagePlugins)
		}
		return
	}
	selectionDisabled := s.toolLoadFailed || s.closing
	configurationBusy := s.speechConfigurationBusy()
	appMenuButton(c, a, s.voiceSelectionLabel(), selectionDisabled, s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize), func(menu *ui.Menu) {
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
	openSettings := permission && label == remoteEnableLabel && !s.preferencesState.value.RemoteManuallyDisabled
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
	s.selectedButton, s.editButton, s.mappingError = id, id, ""
	s.recorderFocus.Focus()
	s.syncRecorderAccelerators()
	s.revealButton = id
}

func (s *shell) endShortcutRecording() {
	s.editButton = ""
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
				if !s.closing && s.activeProfile().ID == profileID {
					s.saveMapping(id, option.value)
				}
			}})
	}
	items = append(items, mygo.Separator(), &mygo.MenuItem{Label: "录入快捷键…", Click: func(*mygo.MenuItem, *mygo.Window) {
		if !s.closing && s.activeProfile().ID == profileID {
			s.beginShortcutRecording(id)
			s.invalidateDeviceView()
		}
	}})
	items = append(items, mygo.Separator())
	items = append(items, s.toolShortcutMenuItems(profileID, id)...)
	return mygo.NewMenu(items)
}
