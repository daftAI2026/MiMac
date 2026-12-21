// [INPUT] Enabled device profiles, view selection and live capability snapshots.
// [OUTPUT] Shared device menu header, stage, footer and four-column action table.
// [POS] Mapping page presentation. Device ownership stays with the input host.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/devices"
)

type mappingViewState struct {
	profileID string
	hardware  string
	reading   bool
	refreshed time.Time
}

func (s *shell) mappingDevices() []devices.Profile {
	var profiles []devices.Profile
	for _, plugin := range s.deviceProfiles {
		id := plugin.Profile.ID
		intent := s.bindings.Devices[id].Intent
		if intent == inputIntentOn || intent == inputIntentAuto {
			profiles = append(profiles, plugin.Profile)
		}
	}
	if s.keyboardSettings().Intent != inputIntentOff {
		profile := s.keyboardProfile.Profile
		if profile.ID == "" {
			profile = keyboard.DeviceProfile()
		}
		profiles = append(profiles, profile)
	}
	return profiles
}

func (s *shell) mappingProfile() devices.Profile { return s.mappingProfileFrom(s.mappingDevices()) }

func (s *shell) mappingProfileFrom(profiles []devices.Profile) devices.Profile {
	for _, p := range profiles {
		if p.ID == s.mappingView.profileID {
			return p
		}
	}
	if len(profiles) > 0 {
		return profiles[0]
	}
	if s.mappingView.profileID == keyboard.ProfileID {
		return keyboard.DeviceProfile()
	}
	return s.activeProfile()
}

func (s *shell) viewMappingDevice(id string) {
	s.endShortcutRecording()
	s.mappingView.profileID = id
	if id == keyboard.ProfileID {
		s.refreshKeyboardConflicts()
	}
	s.mappingError = ""
}

func (s *shell) mappingDeviceHeader(c *ui.Context, a appearance, profile devices.Profile, profiles []devices.Profile) {
	ui.Column(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
		if len(profiles) > 1 {
			b := ui.ButtonBase(c).Label("切换设备，当前"+profile.Name).Role(ui.RoleMenuButton).MinHeight(controlHeight).Padding(controlInset, spaceSM).Radius(controlRadius).Gap(spaceXS).AlignItems(ui.Center).FocusRing(false)
			if b.Pressed() {
				b.Background(a.theme.SurfaceHover)
			} else if b.Hovered() {
				b.Background(a.theme.Surface)
			}
			border := ui.Transparent
			if b.FocusVisible() {
				border = a.theme.Focus
			}
			b.Border(lineWidth, border)
			b.Children(func() {
				ui.Text(c, profile.Name).SingleLine().FontSize(a.fonts.body).FontWeight(600)
				if icon := s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize); icon != nil {
					ui.Image(c, icon).Size(accessoryIconSize, accessoryIconSize).Fit(ui.Contain).Opacity(0.58)
				}
			})
			b.Menu(func(m *ui.Menu) {
				for _, p := range profiles {
					if m.Item(p.Name).Checked(p.ID == profile.ID).Chosen() {
						s.viewMappingDevice(p.ID)
						c.Invalidate()
					}
				}
			})
		} else {
			ui.Text(c, profile.Name).FillWidth().TextAlign(ui.Center).FontSize(a.fonts.body).FontWeight(600)
		}
		if profile.ID == keyboard.ProfileID {
			s.refreshMappingHardware(c)
			ui.Row(c).Height(settingsIconSize).FillWidth().AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Text(c, s.mappingView.hardware).SingleLine().MinWidth(0).Shrink(1).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Tooltip(s.mappingView.hardware)
			})
		} else if s.activeDevicePlugin().ReadBattery != nil {
			s.remoteBatteryIndicator(c, a, ui.Start)
		} else {
			ui.Box(c).Height(settingsIconSize)
		}
	})
}

func (s *shell) refreshMappingHardware(c *ui.Context) {
	if s.window == nil || s.closing || s.mappingView.reading {
		return
	}
	const interval = 5 * time.Second
	if age := time.Since(s.mappingView.refreshed); age < interval {
		c.After(interval - age)
		return
	}
	s.mappingView.reading = true
	go func() {
		info := keyboardHardwareInfo(context.Background())
		mygo.RunOnMain(func() {
			s.mappingView.hardware = info
			s.mappingView.reading = false
			s.mappingView.refreshed = time.Now()
			if !s.closing && s.window != nil && !s.window.IsDestroyed() {
				s.window.Invalidate()
			}
		})
	}()
}

func (s *shell) mappingDeviceStage(c *ui.Context, a appearance, profile devices.Profile) {
	label := "遥控器展示区"
	if profile.ID == keyboard.ProfileID {
		label = "键盘展示区"
	}
	ui.Column(c).Grow(1).Basis(0).FillWidth().MinHeight(0).AlignItems(ui.Center).Justify(ui.Center).Role(ui.RoleGroup).Label(label).Children(func() {
		if profile.ID == keyboard.ProfileID {
			s.keycapModel(c, a)
		} else {
			s.remoteModel(c, a, profile)
		}
	})
}

type mappingTableSize struct{ choice, action, list, frame, row, button float32 }

func (s *shell) mappingActionTable(c *ui.Context, a appearance, profile devices.Profile, voiceChoices []mappingVoiceChoice, size mappingTableSize) {
	choiceWidth, actionWidth, listMinWidth, frameHeight, rowHeight, buttonHeight := size.choice, size.action, size.list, size.frame, size.row, size.button
	isKeyboard := profile.ID == keyboard.ProfileID
	secondColumn := "设备键值"
	if isKeyboard {
		secondColumn = "说话方式"
	}
	ui.Column(c).Grow(mappingListRatio).Basis(0).MinWidth(listMinWidth).Height(frameHeight).MaxHeightPercent(100).MinHeight(0).Role(ui.RoleGroup).Label("按键设置").Gap(spaceSM).Children(func() {
		ui.Row(c).FillWidth().Height(mappingHeaderHeight(a.fonts.caption)).Padding(0, settingsRowInset).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			ui.Text(c, "按键").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Grow(1).MinWidth(0)
			ui.Text(c, secondColumn).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(mappingDefaultWidth)
			ui.Text(c, "自定义").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(actionWidth)
		})
		ui.Scroll(c).Grow(1).Basis(0).FillWidth().MinHeight(0).Children(func() {
			rows := ui.Column(c).Key("mapping-list/" + profile.ID).Gap(mappingRowGap).FillWidth().MinWidth(0)
			var selectedBounds ui.Rect
			rows.Children(func() {
				for _, button := range profile.Buttons {
					id := button.ID
					row := ui.Column(c).Key(profile.ID+"/row/"+id).Gap(spaceXS).MinHeight(rowHeight).Padding(settingsRowPadding, settingsRowInset).FillWidth().MinWidth(0).Radius(settingsGroupRadius)
					if isKeyboard || s.selectedButton == id {
						selectedBounds = row.LayoutBounds()
					}
					if !isKeyboard && s.revealButton == id {
						row.ScrollIntoView()
						s.revealButton = ""
					}
					row.Children(func() {
						ui.Row(c).FillWidth().MinWidth(0).MinHeight(buttonHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
							voiceButton := isKeyboard || id == s.voiceButtonID()
							if isKeyboard {
								s.keyboardMappingFields(c, a, buttonHeight)
							} else {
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
							}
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
							if voiceButton && !isKeyboard {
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
								if isKeyboard {
									menuButton.Label("语音触发选项").Menu(s.keyboardActionMenu)
								} else if menuButton.Clicked() {
									s.selectedButton = id
									s.popupMenu(s.mappingMenu(id), menuButton.Bounds())
								}
							}
						})
						if (s.editButton == id || isKeyboard && s.editButton == keyboardTriggerRecorder) && s.mappingError != "" {
							ui.Text(c, s.mappingError).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
						}
					})
				}
			})
			movingSelectionBackground(c, rows, selectedBounds, a.theme.Surface, settingsGroupRadius, "mapping-selection")
		})
		if isKeyboard {
			s.keyboardConflictHint(c, a)
		}
		if isKeyboard && s.keyboardSettings().Trigger == "fn" {
			s.keyboardFnHint(c, a)
		}
	})
}

func (s *shell) mappingDeviceFooter(c *ui.Context, a appearance, isKeyboard bool, height float32) {
	if !isKeyboard {
		s.mappingFooter(c, a, height)
		return
	}
	label, ready, permission := s.keyboardDeviceStatus()
	enabled := s.keyboardSettings().Intent != inputIntentOff
	action := "启用键盘"
	if enabled {
		action = "停用键盘"
	}
	tone := toneNeutral
	if ready {
		tone = toneActive
	} else if permission {
		tone = toneWarning
	}
	footer := ui.Column(c).Key("keyboard-status-footer").FillWidth().Gap(spaceSM).Padding(0, 0, settingsRowPadding, 0).AlignItems(ui.Center)
	footer.Children(func() {
		if s.editButton == "" && s.mappingError != "" {
			ui.Text(c, s.mappingError).FontSize(a.fonts.caption).Role(ui.RoleStatus)
		}
		s.mappingStatusRow(c, a, label, tone, ready, s.window, footer, readyIndicatorFooterState{permission: permission, action: action})
		if s.toggleRecoveryNeeded() && appButton(c, a, toggleRecoveryLabel, !s.toggleRecoveryReady()).Clicked() {
			s.requestToggleRecovery()
		}
		if m := s.liveAudio.system; m != nil && m.compat != nil && m.compat.Err() != nil && !s.liveAudio.micRetiring && !s.report.AudioCleanupFailed && !s.coordinator.core.Snapshot().HasSession && appButton(c, a, "重新连接输入法", false).Clicked() {
			s.retireKeyboardIME(m)
		}
		if voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) && s.liveAudio.componentStatus != audioComponentAvailable && appButton(c, a, "重新检查声音组件", false).Clicked() {
			s.refreshAudioComponent()
			s.invalidateDeviceView()
		}
		if permission && appButton(c, a, "打开设置", false).Label("打开权限设置").Clicked() {
			s.openWorkspacePermissions()
		}
		ui.Row(c).Gap(spaceSM).Justify(ui.Center).Children(func() {
			if appButton(c, a, "键盘设置…", false).MinHeight(height).Padding(controlInset, spaceSM).Clicked() {
				s.endShortcutRecording()
				s.openKeyboardSettings()
			}
			if appButton(c, a, action, s.mappingLoadFailed).MinHeight(height).Padding(controlInset, spaceSM).Clicked() {
				s.endShortcutRecording()
				if err := s.toggleWorkspaceKeyboard(!enabled); err != nil {
					s.mappingError = "无法更改键盘状态"
				} else {
					s.mappingError = ""
				}
			}
		})
	})
}
