// [INPUT] Saved device intent, shared permission readback and live tool and input status.
// [OUTPUT] Current device and speech readiness using the same checks as the plugin cards.
// [POS] Completion summary and user-requested changes through the keyboard binding store.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/voicetools"
)

const (
	onboardingCompletionGroupWidth  float32 = 448
	onboardingCompletionIconSlot    float32 = 128
	onboardingCompletionBadge       float32 = onboardingCompletionIconSlot * .3125
	onboardingCompletionBadgeOffset float32 = onboardingCompletionIconSlot*.9859375 - onboardingCompletionBadge
)

type onboardingSummary struct {
	keyboard, remote                         bool
	keyboardReady, remoteReady               bool
	keyboardConflict                         bool
	permissionsMissing, toolMissing, offline bool
	keyboardIssue, remoteIssue               string
}

func (s *shell) onboardingSummary() onboardingSummary {
	result := onboardingSummary{keyboard: s.onboardingSelected(onboardingDeviceKeyboard), remote: s.onboardingSelected(onboardingDeviceRemote)}
	t := s.selectedVoiceTool()
	result.toolMissing = s.toolLoadFailed || !s.onboardingToolSelected(t)
	if result.keyboard {
		if !s.onboardingDeviceAuthorized(onboardingDeviceKeyboard) {
			result.permissionsMissing = true
		} else if !result.toolMissing {
			status, ready, _ := s.keyboardDeviceStatus()
			// A background shortcut match for another input method is advisory.
			// Only a confirmed conflict with this target prevents its use.
			result.keyboardConflict = s.onboardingKeyboardConflict(t)
			switch {
			case result.keyboardConflict:
				result.keyboardIssue = "触发键冲突，请换一个键"
			case ready:
				result.keyboardReady = true
			case voiceToolUsesNativeMarkedText(t) && s.liveAudio.componentStatus != audioComponentAvailable:
				result.keyboardIssue = "请安装或重新检查声音组件"
			default:
				result.keyboardIssue = status
			}
		}
	}
	if result.remote {
		granted := s.onboardingDeviceAuthorized(onboardingDeviceRemote)
		result.permissionsMissing = result.permissionsMissing || !granted
		connection := s.deviceConnectionLabel()
		result.offline = connection == "未连接"
		// A connected HID and an enabled plugin do not prove that the current
		// connection owns the voice key or that its audio route is ready.
		switch {
		case s.deviceStatus == "按键格式暂不支持":
			result.remoteIssue = s.deviceStatus
		case !result.offline && connection != "已连接":
			result.remoteIssue = connection
		case granted && !result.offline && !result.toolMissing:
			label, tone := s.remoteStatus()
			result.remoteReady = s.remoteEnabled() && tone == toneActive
			if !result.remoteReady {
				result.remoteIssue = label
			}
		}
	}
	return result
}

func (s *shell) onboardingVoiceLabel() string {
	if s.toolLoadFailed || s.mappingLoadFailed {
		return "无法读取设置"
	}
	tool := s.selectedVoiceTool()
	if tool == nil || !tool.active {
		return "未选择语音工具"
	}
	name := s.voiceToolSummary(tool)
	if name == "" {
		return "语音工具未就绪"
	}
	if tool.busy || tool.snapshot.State != voicetools.Ready {
		return name + "（未就绪）"
	}
	return name
}

func onboardingKeyboardInstruction(k keyboardSettings) string {
	key := keyboard.Label(k.Trigger, runtime.GOOS)
	if !strings.Contains(k.Trigger, "+") {
		key = strings.Replace(strings.Replace(key, "右", "右侧 ", 1), "左", "左侧 ", 1)
	}
	switch k.Gesture {
	case keyboard.DoubleTapLock:
		return "双击 " + key + " 开始说话"
	case keyboard.HoldOrTapLock:
		return "按住 " + key + " 说话，或短按锁定"
	}
	return "按住 " + key + " 键说话"
}

func (s *shell) onboardingCompletionHeading(r onboardingSummary) (string, string) {
	if !r.keyboardReady && !r.remoteReady {
		return "已保存设置", "完成下方项目，就可以开始听写"
	}
	title := "设置完成"
	if r.keyboard != r.keyboardReady || r.remote != r.remoteReady {
		title = "可以开始使用了"
	}
	key := "按住遥控器的语音键说话"
	if r.keyboardReady {
		key = onboardingKeyboardInstruction(s.keyboardSettings())
	}
	if r.keyboardReady && s.keyboardSettings().Gesture == keyboard.Hold {
		key += "，松开后查看文字"
	}
	return title, "在备忘录里点一下输入位置，" + key
}

func (s *shell) onboardingCompletionView(c *ui.Context, a appearance) {
	windowWidth, _ := c.Size()
	width := min(windowWidth-2*onboardingInsetX, onboardingContentWidth)
	summary := s.onboardingSummary()
	title, hint := s.onboardingCompletionHeading(summary)
	ui.Column(c).Fill().Background(a.theme.Background).Padding(20, onboardingInsetX, 24, onboardingInsetX).Children(func() {
		ui.Box(c).FillWidth().Height(onboardingDragFallbackHeight).Shrink(0)
		ui.Column(c).FillWidth().Grow(1).Basis(0).MinHeight(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Column(c).Width(width).AlignItems(ui.Center).Children(func() {
				s.onboardingCompletionArtwork(c, a, summary.keyboardReady || summary.remoteReady)
				ui.Box(c).Height(onboardingHeadingGap).Shrink(0)
				onboardingTextHeader(c, a, width, onboardingTitleSize, title, hint)
				ui.Box(c).Height(onboardingContentGap).Shrink(0)
				ui.Column(c).Width(min(width, onboardingCompletionGroupWidth)).MinWidth(0).Children(func() {
					s.onboardingCompletionRows(c, a, summary)
				})
				ui.Box(c).Height(onboardingActionsTop).FillWidth().Center().Children(func() {
					if s.onboarding.errorText != "" {
						ui.Text(c, s.onboarding.errorText).SingleLine().FontSize(onboardingCaptionSize).TextColor(a.theme.Danger).Role(ui.RoleStatus)
					} else if warning := s.keyboardConflictMessage(); summary.keyboardReady && warning != "" {
						ui.Text(c, warning).SingleLine().FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
					}
				})
				if summary.keyboardReady && s.keyboardSettings().Trigger == "fn" && s.onboarding.errorText == "" && s.keyboardConflictMessage() == "" {
					ui.Box(c).Absolute().Left(0).Right(0).Bottom(-onboardingWelcomeActionsGap - onboardingLineHeight).Center().Children(func() {
						ui.Text(c, "若 fn 触发系统功能，可在系统键盘设置中将按下 🌐 设为无操作").FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
					})
				}
				if s.onboardingPrimaryButton(c, a, "开始使用 "+mygo.App.Name(), false).Clicked() {
					s.refreshRemotePermissions()
					s.finishOnboarding()
				}
				ui.Box(c).Height(onboardingWelcomeActionsGap).Shrink(0)
				if ui.ButtonBase(c).Key("onboarding-completion-back").Label("返回系统权限").Padding(0, spaceSM).Cursor(ui.CursorPointer).Children(func() {
					ui.Text(c, "返回系统权限").FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
				}).Clicked() {
					s.moveOnboarding(-1)
				}
			})
		})
	})
}

func (s *shell) onboardingCompletionRows(c *ui.Context, a appearance, r onboardingSummary) {
	a.theme.Surface = onboardingSurfaceColor(a)
	var rows []func()
	add := func(draw func()) {
		rows = append(rows, func() {
			ui.Row(c).FillWidth().MinWidth(0).MinHeight(44).Padding(settingsRowPadding, spaceXS).Gap(spaceSM).AlignItems(ui.Center).Children(draw)
		})
	}
	todo := func(label, action string, open func()) {
		add(func() {
			ui.Text(c, label).FontSize(onboardingBodySize).Grow(1).MinWidth(0)
			if onboardingPill(c, a, action, action, false).Clicked() {
				open()
			}
		})
	}
	if r.keyboardReady || r.keyboardConflict {
		add(func() { s.onboardingKeyboardRow(c, a, r.keyboardIssue) })
	}
	if r.remoteReady {
		add(func() { s.onboardingRemoteRow(c, a) })
	}
	if r.toolMissing {
		todo(s.onboardingVoiceLabel(), "选择语音工具…", func() { s.goToOnboardingStep(onboardingStepVoice) })
	} else if r.keyboardReady || r.remoteReady {
		add(func() {
			ui.Text(c, "语音工具").FontSize(onboardingBodySize)
			ui.Text(c, s.onboardingVoiceLabel()).Grow(1).MinWidth(0).TextAlign(ui.End).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
		})
	}
	if r.permissionsMissing {
		label := summarizeOnboardingPermissions(s.onboarding.permissionSnapshot.rows).label()
		if label == "" {
			label = "检查系统权限"
		}
		todo(label, "授权…", func() { s.goToOnboardingStep(onboardingStepPermissions); s.showOnboardingPermissionGuide() })
	}
	if r.remote && !r.remoteReady {
		if r.offline {
			todo(s.activeProfile().Name+" 未连接", "连接指引…", s.showOnboardingRemoteSettings)
		} else if r.remoteIssue != "" {
			todo(s.activeProfile().Name+"，"+r.remoteIssue, "查看连接…", s.showOnboardingRemoteSettings)
		}
	}
	if r.keyboardIssue != "" && !r.keyboardConflict {
		if voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) && s.liveAudio.componentStatus != audioComponentAvailable {
			todo(r.keyboardIssue, "重新检查声音组件", func() { s.refreshAudioComponent(); s.invalidateDeviceView() })
		} else {
			todo(r.keyboardIssue, "键盘设置…", func() { s.openKeyboardSettingsFor(true) })
		}
	}
	if !r.remote && !r.keyboard {
		todo("未选择输入设备", "选择设备…", func() { s.goToOnboardingStep(onboardingStepDevice) })
	}
	settingsListGroup(c, a, rows...)
}

func (s *shell) onboardingRemoteRow(c *ui.Context, a appearance) {
	profile := s.activeProfile()
	ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
		ui.Text(c, profile.Name).FontSize(onboardingBodySize)
		for _, button := range profile.Buttons {
			if button.Symbol != "confirm" && button.Symbol != "volume-up" {
				continue
			}
			value := s.mappingLabel(profile.ID, button.ID)
			if value == "使用默认" || value == button.Label {
				continue
			}
			ui.Row(c).Gap(spaceSM).AlignItems(ui.Center).Children(func() {
				ui.Text(c, button.Label).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
				ui.Text(c, value).FontSize(onboardingCaptionSize).MinWidth(0)
			})
		}
	})
	label := "按住语音键说话"
	if b, ok := profile.Button(s.voiceButtonID()); ok {
		if b.Bounds.Min.X > profile.Model.Width/2 && b.Bounds.Min.Y < profile.Model.Height/4 {
			label = "按住右上角的" + b.Label + "键"
		}
	}
	ui.Text(c, label).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
	if icon := controlSymbol("voice"); icon != nil {
		ui.Box(c).Size(24, 24).Radius(12).Background(a.theme.Text).Center().Children(func() { ui.Icon(c, icon).FontSize(13).TextColor(a.theme.Background).Label("语音键") })
	}
}

func onboardingCompletionTriggerChoices() []string {
	return []string{"fn", "left_alt", "left_meta", "right_meta", "right_alt"}
}

func (s *shell) onboardingKeyboardRow(c *ui.Context, a appearance, issue string) {
	k := s.keyboardSettings()
	style := keyboardKeycapStyleFromID(k.KeycapStyle)
	ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
		ui.Text(c, "键盘").FontSize(onboardingBodySize)
		if issue != "" {
			ui.Text(c, issue).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		}
	})
	parts := strings.Split(k.Trigger, "+")
	ui.Row(c).AlignItems(ui.Center).Gap(spaceXS).Shrink(0).Role(ui.RoleGroup).Label(onboardingKeyboardInstruction(k)).Children(func() {
		for _, key := range []string{"fn", "left_alt", "left_meta", "space", "right_meta", "right_alt"} {
			cap := keyboardKeycapCaps(key, 0)[0]
			active := slices.Contains(parts, key)
			cap.Pressed = active
			cap.Top, cap.Bottom = cap.Label, ""
			var face ui.Element
			if key == "space" {
				cap.Label, cap.Top = "空格", "空格"
				face = ui.Box(c).Key("onboarding-space").Size(64, 28).PassThrough().Label("空格位置示意")
			} else {
				face = ui.ButtonBase(c).Key("onboarding-key/"+key).Size(40, 28).Padding(0).Cursor(ui.CursorPointer).
					Label("切换触发键为" + keyboardKeycapAccessibleLabel(key)).Tooltip(keyboard.Label(key, runtime.GOOS)).Role(ui.RoleToggleButton).Checked(active).FocusRing(false)
				if face.Clicked() {
					s.setOnboardingCompletionTrigger(key)
				}
			}
			face.Draw(func(p *ui.Painter, bounds ui.Rect) {
				paintKeyboardKeycap(p, bounds, a, style, cap, c.Preferences().ReduceMotion, key != "space" && face.Hovered())
				if active || face.FocusVisible() {
					ink := a.theme.Text
					if face.FocusVisible() {
						ink = a.theme.Focus
					}
					p.Stroke(bounds, ink, controlRadius, lineWidth)
				}
			})
		}
	})
}

func (s *shell) setOnboardingCompletionTrigger(trigger string) {
	k := s.keyboardSettings()
	if s.closing || k.Intent == inputIntentOff || k.Trigger == trigger || !slices.Contains(onboardingCompletionTriggerChoices(), trigger) {
		return
	}
	k.Trigger = trigger
	s.onboarding.errorText = ""
	if err := s.saveKeyboardSettings(k); err != nil {
		s.onboarding.errorText = "无法切换触发键，请先结束当前操作后重试"
	}
	s.invalidateOnboardingWindow()
}

func (s *shell) onboardingCompletionArtwork(c *ui.Context, a appearance, ready bool) {
	artwork := ui.Box(c).Key("onboarding-completion-artwork").Size(onboardingCompletionIconSlot, onboardingCompletionIconSlot)
	entrance, badge := onboardingCompletionMotion(c, artwork)
	artwork.Scale(1+.4*(1-entrance), 1+.4*(1-entrance)).Rotate(-12 * (1 - entrance)).Opacity(max(0, min(1, entrance)))
	artwork.Children(func() {
		if s.onboarding.completionIcon != nil {
			ui.Image(c, s.onboarding.completionIcon).Size(onboardingCompletionIconSlot, onboardingCompletionIconSlot).Fit(ui.Contain).Label(mygo.App.Name() + " Logo")
		} else if s.brandMark != nil {
			ui.Box(c).Fill().Center().Children(func() {
				ui.Icon(c, s.brandMark).Size(104, 104).TextColor(a.theme.Text).Label(mygo.App.Name() + " Logo")
			})
		}
		if !ready {
			return
		}
		color := s.permissionGuideCompletionBadgeColor()
		ui.Box(c).Absolute().Left(onboardingCompletionBadgeOffset).Top(onboardingCompletionBadgeOffset).Size(onboardingCompletionBadge, onboardingCompletionBadge).Radius(onboardingCompletionBadge/2).Background(color).Center().Scale(badge, badge).Opacity(max(0, min(1, badge))).Children(func() {
			key := symbolKey{name: "checkmark", dark: a.theme.Dark, size: 28, tint: ui.RGB(255, 255, 255)}
			if icon := s.navigationSymbols[key]; icon != nil {
				ui.Image(c, icon).Size(28, 28).Fit(ui.Contain).Role(ui.RoleNone)
			} else {
				ui.Text(c, "✓").FontSize(28).TextColor(ui.RGB(255, 255, 255)).Role(ui.RoleNone)
			}
		})
	})
}

// Resolve the large artwork through the current verified bundle. The smaller
// about-page bitmap is intentionally not enlarged for this surface.
func (s *shell) prepareOnboardingCompletionArtwork() {
	if s.onboarding.completionIcon != nil {
		return
	}
	bundle := s.permissionGuideAppBundlePath()
	if bundle == "" {
		return
	}
	data, err := mygo.Shell.FileIcon(bundle, int(onboardingCompletionIconSlot*2))
	if err != nil {
		return
	}
	if bitmap, err := ui.DecodeBitmap(data); err == nil {
		s.onboarding.completionIcon = bitmap
	}
}
