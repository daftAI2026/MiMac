// [INPUT] One logical trigger, one gesture and side-specific recorder events.
// [OUTPUT] Keyboard fields and commands for the shared action table.
// [POS] Mapping editor. All writes go through the binding store.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"runtime"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
)

const keyboardTriggerRecorder = "keyboard/trigger"

var keyboardGestures = []struct{ id, label string }{
	{keyboard.Hold, "按住说话"}, {keyboard.HoldOrTapLock, "按住兼短按"}, {keyboard.DoubleTapLock, "双击锁定"},
}

func (s *shell) keyboardMappingFields(c *ui.Context, a appearance, height float32) {
	k := s.keyboardSettings()
	if s.editButton == keyboardTriggerRecorder {
		s.shortcutRecorder(c, a, 0, height)
	} else {
		label := keyboard.Label(k.Trigger, runtime.GOOS)
		b := ui.ButtonBase(c).Label("触发键 " + label).Justify(ui.Start).Grow(1).MinWidth(0).MinHeight(height).Padding(0).Disabled(s.mappingLoadFailed)
		b.Children(func() { ui.Text(c, label).SingleLine().MinWidth(0).Shrink(1).FontSize(a.fonts.body).Tooltip(label) })
		b.Menu(s.keyboardTriggerMenu)
	}
	for _, mode := range keyboardGestures {
		if mode.id == k.Gesture {
			b := ui.ButtonBase(c).Label("说话方式 " + mode.label).Justify(ui.Start).Width(mappingDefaultWidth).Padding(0).MinHeight(height).Disabled(s.mappingLoadFailed)
			b.Children(func() { ui.Text(c, mode.label).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted) })
			b.Menu(s.keyboardGestureMenu)
		}
	}
}

func (s *shell) keyboardActionMenu(m *ui.Menu) {
	m.Submenu("说话方式", s.keyboardGestureMenu)
	m.Submenu("更换触发键", s.keyboardTriggerMenu)
	m.Separator()
	if m.Item("键盘设置…").Chosen() {
		s.endShortcutRecording()
		s.openKeyboardSettings()
	}
}

func (s *shell) keyboardGestureMenu(m *ui.Menu) {
	k := s.keyboardSettings()
	for _, mode := range keyboardGestures {
		if m.Item(mode.label).Checked(k.Gesture == mode.id).Chosen() {
			k.Gesture = mode.id
			s.commitKeyboardRule(k)
		}
	}
}

var keyboardTriggerPresets = [...]string{keyboard.DefaultTrigger, "fn", "right_meta", "left_alt+space"}

func (s *shell) keyboardTriggerMenu(m *ui.Menu) {
	k := s.keyboardSettings()
	for _, trigger := range keyboardTriggerPresets {
		if m.Item(keyboard.Label(trigger, runtime.GOOS)).Checked(k.Trigger == trigger).Chosen() {
			k.Trigger = trigger
			s.commitKeyboardRule(k)
		}
	}
	m.Separator()
	if m.Item("录入其他按键…").Chosen() {
		s.beginShortcutRecording(keyboardTriggerRecorder)
	}
}
func (s *shell) commitKeyboardRule(k keyboardSettings) {
	if s.closing || s.mappingProfile().ID != keyboard.ProfileID {
		return
	}
	if k != s.keyboardSettings() {
		if err := s.saveKeyboardSettings(k); err != nil {
			s.mappingError = "无法保存，请结束当前操作后重试"
			return
		}
	}
	s.mappingError = ""
	s.endShortcutRecording()
}

func keyboardModifierName(code ui.KeyCode) string {
	switch code {
	case ui.CodeAltLeft:
		return "left_alt"
	case ui.CodeAltRight:
		return "right_alt"
	case ui.CodeSuperLeft:
		return "left_meta"
	case ui.CodeSuperRight:
		return "right_meta"
	}
	return ""
}

// Wait until release before accepting a single modifier. A main key can
// consume its physical side first, and an unmatched release never commits.
func (s *shell) recordKeyboardModifier(event ui.InputEvent) bool {
	name := keyboardModifierName(event.Code)
	if name == "" {
		return false
	}
	switch event.Kind {
	case ui.InputKeyDown:
		if !event.Repeat {
			s.recorderModifier = 0
			if (strings.HasSuffix(name, "alt") && event.Mods == ui.Alt) || (strings.HasSuffix(name, "meta") && event.Mods == ui.Super) {
				s.recorderModifier = event.Code
			}
		}
	case ui.InputKeyUp:
		if s.recorderModifier == event.Code && event.Mods == 0 {
			k := s.keyboardSettings()
			k.Trigger = name
			s.commitKeyboardRule(k)
		}
		s.recorderModifier = 0
	}
	return true
}

// Without physical modifier edges, preserve the families supplied by MyGo.
func recordedKeyboardTrigger(event ui.InputEvent) string {
	value, ok := recordedShortcut(event)
	if !ok {
		return ""
	}
	parts := strings.Split(strings.ToLower(value), "+")
	for i, key := range parts {
		switch key {
		case "option":
			parts[i] = "alt"
		case "command":
			parts[i] = "meta"
		case "control":
			parts[i] = "ctrl"
		case "return":
			parts[i] = "enter"
		case "pageup":
			parts[i] = "page_up"
		case "pagedown":
			parts[i] = "page_down"
		case "escape":
			return ""
		}
	}
	trigger := strings.Join(parts, "+")
	if !keyboard.ValidTrigger(trigger) {
		return ""
	}
	return trigger
}

func (s *shell) keyboardFnHint(c *ui.Context, a appearance) {
	const hint = "按 fn 可能触发系统功能，请在系统设置键盘中将按下 🌐 设为无操作"
	ui.Row(c).Margin(0, 0, 0, -windowInset).Gap(spaceXS).Justify(ui.End).AlignItems(ui.Center).Children(func() {
		ui.Text(c, hint).FontSize(textCaption).SingleLine().TextColor(a.theme.TextMuted).Shrink(0)
		button := styleAppButton(ui.ButtonBase(c), a, false).Padding(controlInset, spaceXS).Shrink(0).Label("打开系统键盘设置")
		button.Children(func() { ui.Text(c, "打开设置").FontSize(textCaption).SingleLine() })
		if button.Clicked() {
			_ = mygo.Shell.OpenExternal("x-apple.systempreferences:com.apple.Keyboard-Settings.extension")
		}
	})
}
