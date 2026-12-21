// [INPUT] Keyboard style preference plus live microphone and keyboard inventories.
// [OUTPUT] Grouped keycap previews, microphone menu, active route and keyboard inventory with captions.
// [POS] Keyboard settings detail modal.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/sysmic"
)

const keyboardMicrophoneHelp = "自动模式优先使用内置或有线麦克风，没有时使用已连接的蓝牙麦克风"
const keyboardRulesHelp = "规则作用于所有已连接键盘的已设触发键"

type keyboardSettingsModalSnapshot struct {
	sequence      uint64
	onboarding    bool
	loading       bool
	microphones   []sysmic.Device
	microphoneErr bool
	inventory     keyboard.Inventory
	inventoryErr  bool
}

func (s *shell) readKeyboardSettingsModal(sequence uint64) {
	go func() {
		microphones, microphoneErr := sysmic.Devices()
		inventory, inventoryErr := keyboard.ReadInventory(context.Background())
		mygo.RunOnMain(func() {
			if s.closing || s.settingsModalID != keyboardSettingsModalID || s.keyboardModal.sequence != sequence {
				return
			}
			s.keyboardModal = keyboardSettingsModalSnapshot{
				sequence: sequence, onboarding: s.keyboardModal.onboarding, microphones: microphones, microphoneErr: microphoneErr != nil,
				inventory: inventory, inventoryErr: inventoryErr != nil,
			}
			s.invalidateOnboardingWindow()
			s.invalidateSettingsModal()
		})
	}()
}

func (s *shell) keyboardSettingsDetails(c *ui.Context, a appearance) {
	settings := s.keyboardSettings()
	snapshot := s.keyboardModal

	ui.Column(c).FillWidth().MinWidth(0).Gap(sectionGap).Children(func() {
		settingsModalSection(c, a, "键帽样式", nil, func() {
			settingsGroup(c, a, func() {
				ui.Row(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(func() {
					for _, choice := range keyboardKeycapStyleChoices() {
						keyboardKeycapChoice(c, a, choice, choice.ID == settings.KeycapStyle, func() {
							next := s.keyboardSettings()
							next.KeycapStyle = choice.ID
							if err := s.saveKeyboardSettings(next); err != nil {
								s.toolError = "无法保存键帽样式"
							} else {
								s.toolError = ""
							}
							c.Invalidate()
						})
					}
				})
			}).Padding(spaceMD).Role(ui.RoleGroup).Label("键帽样式")
		})
		settingsModalSection(c, a, "语音麦克风", nil, func() {
			current, help := s.microphoneDisplay(snapshot, settings.Source)
			settingsListGroup(c, a,
				func() {
					settingsFormRow(c, a, "输入设备", func() {
						label := "正在读取设备"
						if !snapshot.loading {
							label = selectedMicrophoneMenuLabel(snapshot.microphones, snapshot.microphoneErr, settings.Source)
						}
						settingsMenuAccessory(c, a, label, "选择语音麦克风", snapshot.loading, keyboardSettingsIndicator(s, a), func(menu *ui.Menu) {
							keyboardMicrophoneMenu(s, settings, snapshot.microphones, menu)
						})
					})
				},
				func() {
					settingsValueRow(c, &a.theme, a.fonts.body, "当前使用", current)
				},
			).Role(ui.RoleGroup).Label("语音麦克风")
			keyboardGroupCaption(c, a, help)
		})

		settingsModalSection(c, a, "已识别键盘", nil, func() {
			rows := make([]func(), 0, max(1, len(snapshot.inventory.Devices)))
			switch {
			case snapshot.loading:
				rows = append(rows, func() { settingsValueRow(c, &a.theme, a.fonts.body, "设备", "正在读取") })
			case snapshot.inventoryErr:
				rows = append(rows, func() { settingsValueRow(c, &a.theme, a.fonts.body, "设备", "暂时无法读取") })
			case len(snapshot.inventory.Devices) == 0:
				rows = append(rows, func() { settingsValueRow(c, &a.theme, a.fonts.body, "设备", "未检测到已连接键盘") })
			default:
				for _, device := range snapshot.inventory.Devices {
					rows = append(rows, func() { keyboardInventoryRow(c, a, device) })
				}
			}
			settingsListGroup(c, a, rows...).Role(ui.RoleGroup).Label("已识别键盘")
			keyboardGroupCaption(c, a, keyboardRulesHelp)
		})
	})
}

func keyboardGroupCaption(c *ui.Context, a appearance, text string) {
	ui.Text(c, text).MinWidth(0).Margin(0, settingsRowInset).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleText)
}

func keyboardKeycapChoice(c *ui.Context, a appearance, choice keyboardKeycapStyleChoice, selected bool, choose func()) ui.Element {
	button := ui.ButtonBase(c).Key("keyboard-keycap-" + choice.ID).Role(ui.RoleButton).
		Label(choice.Label + "键帽样式").Tooltip(choice.Label).FocusRing(false).
		Grow(1).Basis(0).MinWidth(0).MinHeight(84).Padding(spaceXS).
		Radius(controlRadius)
	border, fill := ui.Transparent, ui.Transparent
	switch {
	case selected:
		border, fill = a.theme.Text, a.theme.Background
	case button.Pressed():
		fill = a.theme.SurfacePressed
	case button.Hovered():
		fill = a.theme.SurfaceHover
	}
	if button.FocusVisible() {
		border = a.theme.Focus
	}
	button.Background(fill).Border(lineWidth, border)
	button.Children(func() {
		ui.Column(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.Center).Gap(spaceXS).Children(func() {
			style := keyboardKeycapStyle(choice.ID)
			// The flat key has no rim to distinguish its face from the group.
			preview := a
			if style == keyboardKeycapMinimal && !selected {
				preview.theme.Surface = a.theme.Background
			}
			drawKeyboardKeycapPreview(c, preview, style, "右⌥", keyboardKeycapPreviewWidth, keyboardKeycapPreviewHeight, button.Pressed())
			weight, color := 400, a.theme.TextMuted
			if selected {
				weight, color = 600, a.theme.Text
			}
			ui.Text(c, choice.Label).SingleLine().FontSize(a.fonts.caption).FontWeight(weight).TextColor(color)
		})
	})
	button.AccessSelected(selected)
	if button.Clicked() && !selected && choose != nil {
		choose()
	}
	return button
}

func keyboardSettingsIndicator(s *shell, a appearance) *ui.Bitmap {
	if s.window != nil || s.onboarding.window != nil {
		return s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
	}
	if s.navigationSymbols != nil {
		return s.navigationSymbols[symbolKey{name: "chevron.up.chevron.down", dark: a.theme.Dark, size: accessoryIconSize}]
	}
	return nil
}

func keyboardMicrophoneMenu(s *shell, current keyboardSettings, devices []sysmic.Device, menu *ui.Menu) {
	if menu.Item("自动").Checked(current.Source == "auto").Chosen() && current.Source != "auto" {
		keyboardChooseMicrophone(s, current, "auto")
	}
	for _, device := range devices {
		if strings.TrimSpace(device.UID) == "" {
			continue
		}
		name := cleanMicrophoneName(device.Name)
		if name == "" {
			name = "未命名设备"
		}
		if menu.Item(name).Checked(current.Source == device.UID).Chosen() && current.Source != device.UID {
			keyboardChooseMicrophone(s, current, device.UID)
		}
	}
}

func keyboardChooseMicrophone(s *shell, current keyboardSettings, uid string) {
	current.Source = uid
	if err := s.saveKeyboardSettings(current); err != nil {
		s.toolError = "无法保存麦克风设置"
	} else {
		s.toolError = ""
	}
	s.invalidateOnboardingWindow()
	s.invalidateSettingsModal()
}

func selectedMicrophoneMenuLabel(devices []sysmic.Device, inventoryErr bool, source string) string {
	if source == "auto" {
		return "自动"
	}
	if inventoryErr {
		return "无法读取设备"
	}
	for _, device := range devices {
		if device.UID == source {
			if name := cleanMicrophoneName(device.Name); name != "" {
				return name
			}
			return "未命名设备"
		}
	}
	return "所选设备不可用"
}

func (s *shell) microphoneDisplay(snapshot keyboardSettingsModalSnapshot, source string) (string, string) {
	var device sysmic.Device
	k := &s.keyboardInput
	if k.actual.UID != "" && s.coordinator != nil && s.coordinator.core.Snapshot().Session.Token == k.token && s.liveAudio.system != nil && s.liveAudio.system.device == k.device {
		device = k.actual
	}
	if device.UID == "" {
		if snapshot.loading {
			return "正在读取设备", keyboardMicrophoneHelp
		}
		if snapshot.microphoneErr {
			return "暂时无法读取", keyboardMicrophoneHelp
		}
		var err error
		device, err = sysmic.Select(snapshot.microphones, microphoneUID(source))
		if err != nil {
			if source == "auto" {
				return "未检测到可用麦克风", keyboardMicrophoneHelp
			}
			return "所选麦克风不可用", keyboardMicrophoneHelp
		}
	}
	name := cleanMicrophoneName(device.Name)
	if name == "" {
		name = "未命名设备"
	}
	if device.Transport == "bluetooth" {
		return name + "（蓝牙）", "使用蓝牙耳机麦克风时，音乐音质可能下降。可改用 USB 麦克风或遥控器语音键。"
	}
	return name, keyboardMicrophoneHelp
}

func cleanMicrophoneName(value string) string {
	var output []rune
	var closing []rune
	for _, char := range value {
		if end, ok := parentheticalClosing(char); ok {
			closing = append(closing, end)
			continue
		}
		if len(closing) > 0 {
			if parentheticalCloser(char) {
				for i := len(closing) - 1; i >= 0; i-- {
					if closing[i] == char {
						closing = closing[:i]
						break
					}
				}
			}
			continue
		}
		if parentheticalCloser(char) {
			continue
		}
		output = append(output, char)
	}
	return strings.Join(strings.Fields(string(output)), " ")
}

func parentheticalClosing(char rune) (rune, bool) {
	switch char {
	case '(':
		return ')', true
	case '（':
		return '）', true
	case '[':
		return ']', true
	case '［':
		return '］', true
	case '【':
		return '】', true
	case '{':
		return '}', true
	case '｛':
		return '｝', true
	default:
		return 0, false
	}
}

func parentheticalCloser(char rune) bool {
	switch char {
	case ')', '）', ']', '］', '】', '}', '｝':
		return true
	default:
		return false
	}
}

func keyboardInventoryRow(c *ui.Context, a appearance, device keyboard.Device) {
	name := strings.TrimSpace(device.Product)
	if name == "" {
		name = "未知键盘"
	}
	details := keyboardDeviceHardwareDetails(device)
	ui.Row(c).Gap(spaceLG).AlignItems(ui.Center).FillWidth().MinWidth(0).
		MinHeight(settingsRowHeight).Padding(settingsRowPadding, 0).Children(func() {
		ui.Text(c, name).MinWidth(labelColumnWidth).Grow(1).Shrink(1).FontSize(a.fonts.body).Tooltip(name)
		ui.Text(c, details).Shrink(0).MinWidth(0).FontSize(a.fonts.body).TextColor(a.theme.TextMuted).TextAlign(ui.End)
	})
}

func keyboardDeviceHardwareDetails(device keyboard.Device) string {
	var details []string
	if device.BuiltIn {
		details = append(details, "内置")
	} else {
		switch strings.ToLower(strings.TrimSpace(device.Transport)) {
		case "built-in", "builtin":
			details = append(details, "内置")
		case "usb":
			if !strings.Contains(strings.ToLower(device.Product), "usb") {
				details = append(details, "USB")
			}
		case "wired":
			details = append(details, "有线")
		case "bluetooth":
			details = append(details, "蓝牙")
		default:
			if transport := strings.TrimSpace(device.Transport); transport != "" && !strings.EqualFold(transport, "unknown") {
				details = append(details, transport)
			}
		}
	}
	if device.BatteryPercent != nil && *device.BatteryPercent >= 0 && *device.BatteryPercent <= 100 {
		details = append(details, strconv.Itoa(*device.BatteryPercent)+"%")
	}
	return strings.Join(details, " ")
}

// Receivers can advertise a keyboard usage without identifying a keyboard.
// Keep those interfaces in the detail list only.
func keyboardHardwareInfoFromInventory(inventory keyboard.Inventory) string {
	var count, withBattery int
	var name, charged string
	for _, device := range inventory.Devices {
		product := strings.TrimSpace(device.Product)
		lower := strings.ToLower(product)
		if product == "" || lower == "receiver" || strings.HasSuffix(lower, " receiver") || strings.HasSuffix(lower, "接收器") {
			continue
		}
		count++
		name = product
		if percent := device.BatteryPercent; percent != nil && *percent >= 0 && *percent <= 100 {
			withBattery++
			charged = product + " " + strconv.Itoa(*percent) + "%"
		}
	}
	if withBattery == 1 {
		return charged
	}
	if count > 1 {
		return "已连接 " + strconv.Itoa(count) + " 台键盘"
	}
	return name
}

func keyboardHardwareInfo(ctx context.Context) string {
	inventory, err := keyboard.ReadInventory(ctx)
	if err != nil {
		return ""
	}
	return keyboardHardwareInfoFromInventory(inventory)
}
