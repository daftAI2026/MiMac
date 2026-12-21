// [INPUT] Synthetic device lists and isolated keyboard settings.
// [OUTPUT] Route labels, hardware summaries and modal layout checks.
// [POS] Keyboard settings tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/sysmic"
)

func TestKeyboardHardwareInfoFromInventory(t *testing.T) {
	battery, empty := 84, 0
	receiver := keyboard.Device{Product: "USB Receiver", Transport: "USB", BatteryPercent: &battery}
	primary := keyboard.Device{Product: "Keyboard K380", Transport: "Bluetooth"}
	secondary := keyboard.Device{Product: "Desk Keyboard", Transport: "USB"}
	charged := keyboard.Device{Product: "Portable Keyboard", BatteryPercent: &battery}
	low := keyboard.Device{Product: "Work Keyboard", BatteryPercent: &empty}
	for _, tc := range []struct {
		devices []keyboard.Device
		want    string
	}{
		{nil, ""},
		{[]keyboard.Device{receiver, {Product: "Wireless Receiver"}}, ""},
		{[]keyboard.Device{receiver, primary}, "Keyboard K380"},
		{[]keyboard.Device{receiver, primary, secondary}, "已连接 2 台键盘"},
		{[]keyboard.Device{receiver, charged, primary}, "Portable Keyboard 84%"},
		{[]keyboard.Device{low}, "Work Keyboard 0%"},
		{[]keyboard.Device{low, charged}, "已连接 2 台键盘"},
	} {
		if got := keyboardHardwareInfoFromInventory(keyboard.Inventory{Devices: tc.devices}); got != tc.want {
			t.Errorf("summary %q, want %q", got, tc.want)
		}
	}
}

func TestCleanMicrophoneNameRemovesParentheticalAnnotations(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"Built-in Microphone (设备名)", "Built-in Microphone"},
		{"麦克风（内置设备）", "麦克风"},
		{"USB (外接) 麦克风 [声道 1]", "USB 麦克风"},
	} {
		if got := cleanMicrophoneName(tc.input); got != tc.want {
			t.Errorf("cleanMicrophoneName(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestOpenKeyboardSettingsUsesSharedModal(t *testing.T) {
	s := &shell{}
	s.openKeyboardSettings()
	if s.settingsModalID != keyboardSettingsModalID {
		t.Fatalf("keyboard settings modal = %q, want %q", s.settingsModalID, keyboardSettingsModalID)
	}

	view := s.settingsModalContent(nil, appearance{}, keyboardSettingsModalID)
	if view.title == "" || view.body == nil {
		t.Fatalf("keyboard settings modal view is incomplete: %+v", view)
	}
}

func TestKeyboardSettingsModalRendersGroupsAndHardwareSnapshot(t *testing.T) {
	a := appAppearance(false, 0)
	battery := 67
	s := &shell{settingsState: settingsState{
		settingsModalID: keyboardSettingsModalID,
		keyboardModal: keyboardSettingsModalSnapshot{
			microphones: []sysmic.Device{{UID: "mic-1", Name: "Built-in Microphone (设备说明)", Transport: "built-in", Channels: 1}},
			inventory:   keyboard.Inventory{Devices: []keyboard.Device{{Product: "Desk Keyboard", Transport: "Bluetooth", BatteryPercent: &battery}}},
		},
	}}
	view := ui.NewTesterWith(func(c *ui.Context) { s.keyboardSettingsDetails(c, a) }, windowMinWidth, windowMinHeight,
		ui.TesterOptions{Dark: false})

	for _, text := range []string{
		"键帽样式", "极简", "轻薄", "矮轴", "机械", "语音麦克风", "自动模式优先使用内置或有线麦克风，没有时使用已连接的蓝牙麦克风",
		"当前使用", "Built-in Microphone", "已识别键盘", "Desk Keyboard", "蓝牙 67%", "规则作用于所有已连接键盘的已设触发键",
	} {
		if !view.HasText(text) {
			t.Errorf("keyboard settings modal does not show %q: %v", text, view.Texts())
		}
	}
	if view.HasText("设备说明") || view.HasText("--%") {
		t.Fatalf("microphone annotation or invented keyboard battery leaked into the modal: %v", view.Texts())
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "极简键帽样式"); !ok {
		t.Fatal("keyboard style choice is not an accessible button")
	}
}

func TestKeyboardStyleSaveAndFailureReadback(t *testing.T) {
	s := mappingTestShell(t)
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	a := appAppearance(false, 0)
	view := ui.NewTester(func(c *ui.Context) { s.keyboardSettingsDetails(c, a) }, 480, 600)
	for _, choice := range keyboardKeycapStyleChoices() {
		if err := view.Click(choice.Label + "键帽样式"); err != nil {
			t.Fatal(err)
		}
		saved, err := readInputBindings(s.inputBindingsPath)
		if err != nil || saved.Devices[keyboard.ProfileID].KeycapStyle != choice.ID || s.keyboardSettings().KeycapStyle != choice.ID {
			t.Fatalf("style %s readback %v", choice.ID, err)
		}
	}
	s.inputBindingsPath = ""
	if err := view.Click("极简键帽样式"); err != nil {
		t.Fatal(err)
	}
	if s.keyboardSettings().KeycapStyle != "pbt" || s.toolError == "" {
		t.Fatal("failed write replaced persisted style")
	}
}

func TestKeyboardAutoMicrophoneName(t *testing.T) {
	devices := []sysmic.Device{{UID: "bt", Name: "耳机 (音频)", Transport: "bluetooth", Channels: 1}}
	if got := currentMicrophoneName(devices, false, "auto"); got != "耳机（蓝牙）" {
		t.Fatal(got)
	}
	if got := currentMicrophoneName(devices, false, "missing"); got != "所选麦克风不可用" {
		t.Fatal(got)
	}
}

func TestKeyboardBluetoothWarning(t *testing.T) {
	s := &shell{}
	s.keyboardModal.microphones = []sysmic.Device{{UID: "bt", Name: "耳机", Transport: "bluetooth", Channels: 1}}
	view := ui.NewTester(func(c *ui.Context) { s.keyboardSettingsDetails(c, appAppearance(false, 0)) }, 520, 600)
	if !view.HasText("使用蓝牙耳机麦克风时，音乐音质可能下降。可改用 USB 麦克风或遥控器语音键。") {
		t.Fatal("missing bluetooth warning")
	}
}

func currentMicrophoneName(devices []sysmic.Device, inventoryErr bool, source string) string {
	name, _ := (&shell{}).microphoneDisplay(keyboardSettingsModalSnapshot{microphones: devices, microphoneErr: inventoryErr}, source)
	return name
}
