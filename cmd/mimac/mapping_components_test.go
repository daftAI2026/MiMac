// [INPUT] Isolated device bindings and synthetic shortcut events.
// [OUTPUT] View ownership, keyboard menus and geometry regression checks.
// [POS] Mapping workspace tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/xiaomi"
)

func mappingTestShell(t *testing.T) *shell {
	t.Helper()
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		t.Fatal(err)
	}
	s := &shell{}
	s.deviceProfiles = []devicePlugin{{Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID}}
	s.selectedProfile = profile.ID
	s.bindings = emptyInputBindings()
	s.bindings.Devices[profile.ID] = inputDeviceBinding{Intent: inputIntentOn}
	s.inputBindingsPath = filepath.Join(t.TempDir(), "input-bindings.json")
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "ellipsis", size: accessoryIconSize}: nil, {name: "chevron.up.chevron.down", size: accessoryIconSize}: nil}
	s.cloudProviderStatusesLoaded = true
	return s
}

func TestMappingDeviceViewIndependent(t *testing.T) {
	s := mappingTestShell(t)
	id := s.selectedProfile
	if len(s.mappingDevices()) != 1 {
		t.Fatal("unexpected switcher")
	}
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.editButton = "home"
	s.battery.available = true
	s.battery.percent = 63
	s.deviceReadSequence = 34
	s.viewMappingDevice(keyboard.ProfileID)
	if len(s.mappingDevices()) != 2 || s.mappingProfile().ID != keyboard.ProfileID || s.selectedProfile != id || !s.battery.available || s.battery.percent != 63 || s.deviceReadSequence != 34 || s.editButton != "" || s.bindings.Revision != 0 {
		t.Fatal("view changed runtime or intent")
	}
	s.viewMappingDevice(id)
	if s.mappingProfile().ID != id {
		t.Fatal("cannot return to remote")
	}
	s.bindings.Devices[id] = inputDeviceBinding{Intent: inputIntentOff}
	if s.mappingProfile().ID != keyboard.ProfileID {
		t.Fatal("keyboard-only launch")
	}
}

func TestMappingKeyboardRecording(t *testing.T) {
	for _, tt := range []struct {
		e    ui.InputEvent
		want string
	}{
		{ui.InputEvent{Kind: ui.InputKeyDown, PhysicalKey: ui.KeyC, Mods: ui.Super}, "meta+c"},
		{ui.InputEvent{Kind: ui.InputKeyDown, PhysicalKey: ui.KeySpace, Mods: ui.Alt}, "alt+space"},
	} {
		if got := recordedKeyboardTrigger(tt.e); got != tt.want {
			t.Fatalf("trigger %q", got)
		}
	}
}

func TestMappingKeyboardHeaderTableAndMenus(t *testing.T) {
	for _, size := range []int{-1, 0, 1} {
		s := mappingTestShell(t)
		a := appAppearance(false, size)
		view := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(&a.theme)
			settingsContentInsets(ui.Box(c).Fill()).Children(func() { s.mappingSettings(c, a) })
		}, 716, 660)
		view.Frame()
		switchLabel := "切换设备，当前" + s.activeProfile().Name
		if _, ok := view.Find(switchLabel); ok {
			t.Fatal("single device has switcher")
		}
		remote, ok := view.Find("选择语音工具")
		if !ok {
			t.Fatal("missing remote voice row")
		}
		s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
		view.Frame()
		if err := view.Click(switchLabel); err != nil {
			t.Fatal(err)
		}
		if err := view.ChooseMenuItem("键盘"); err != nil {
			t.Fatal(err)
		}
		view.Frame()
		got, ok := view.Find("选择语音工具")
		if !ok || got != remote {
			t.Fatalf("size %d changed voice picker %+v -> %+v", size, remote, got)
		}
		for _, label := range []string{"触发键 右⌥", "说话方式 按住说话", "语音触发选项", "键盘设置…", "停用键盘"} {
			if _, ok := view.Find(label); !ok {
				t.Fatalf("missing %q", label)
			}
		}
		if err := view.Click("触发键 右⌥"); err != nil {
			t.Fatal(err)
		}
		if err := view.ChooseMenuItem("左⌥ 空格"); err != nil {
			t.Fatal(err)
		}
		if err := view.Click("说话方式 按住说话"); err != nil {
			t.Fatal(err)
		}
		if err := view.ChooseMenuItem("双击锁定"); err != nil {
			t.Fatal(err)
		}
		saved, err := readInputBindings(s.inputBindingsPath)
		if err != nil {
			t.Fatal(err)
		}
		rules := saved.Devices[keyboard.ProfileID].Rules
		if len(rules) != 1 || rules[0].Gesture != keyboard.DoubleTapLock || rules[0].Trigger != "left_alt+space" {
			t.Fatalf("rules %+v", rules)
		}
	}
}

func TestMappingKeyboardFnHintFitsReferenceWidth(t *testing.T) {
	for _, size := range []int{-1, 0, 1} {
		s := mappingTestShell(t)
		a := appAppearance(false, size)
		s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn, Rules: []inputBindingRule{{Trigger: "fn", Gesture: keyboard.Hold}}}
		s.viewMappingDevice(keyboard.ProfileID)
		view := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(&a.theme)
			settingsContentInsets(ui.Box(c).Fill()).Children(func() { s.mappingSettings(c, a) })
		}, 716, 660)
		view.Frame()
		rect, ok := view.Find("打开系统键盘设置")
		if !ok || rect.X+rect.W > 697 {
			t.Fatalf("size %d settings clipped: %+v", size, rect)
		}
	}
}
