package main

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/testutil"
)

func TestPluginDeviceCardsKeepRemoteAndKeyboardIndependent(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	s := &shell{
		settingsState: settingsState{
			pluginFilter:      pluginCategoryDevice,
			bindings:          emptyInputBindings(),
			inputBindingsPath: filepath.Join(t.TempDir(), "input-bindings.json"),
		},
		deviceProfiles:  []devicePlugin{{ModuleID: xiaomiPlugin, VoiceButtonID: xiaomi.VoiceButtonID, Profile: profile}},
		selectedProfile: profile.ID,
	}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.pluginSettings(c, a)
		s.renderSettingsModal(c, a)
	}, 900, 660)

	remote, remoteOK := view.AccessByRole(ui.RoleGroup, profile.Name)
	keyboardCard, keyboardOK := view.AccessByRole(ui.RoleGroup, keyboard.Name)
	if !remoteOK || !keyboardOK || remote.Bounds.Y != keyboardCard.Bounds.Y ||
		remote.Bounds.X+remote.Bounds.W+spaceLG != keyboardCard.Bounds.X ||
		remote.Bounds.H != pluginCardHeight || keyboardCard.Bounds.H != pluginCardHeight {
		t.Fatalf("device cards are not equal 76pt columns: remote=%+v keyboard=%+v", remote, keyboardCard)
	}
	remoteSwitch, remoteSwitchOK := view.AccessByRole(ui.RoleSwitch, "启用"+profile.Name)
	keyboardSwitch, keyboardSwitchOK := view.AccessByRole(ui.RoleSwitch, "启用键盘")
	if !remoteSwitchOK || !keyboardSwitchOK || remoteSwitch.Checked || keyboardSwitch.Checked {
		t.Fatalf("device switches did not start independently off: remote=%+v keyboard=%+v", remoteSwitch, keyboardSwitch)
	}
	if providerArtwork("keyboard-i2.svg") == nil {
		t.Fatal("keyboard card is missing its I2 vector mark")
	}

	testutil.NoError(t, view.Click("启用键盘"))
	view.Frame()
	if got := s.keyboardSettings().Intent; got != inputIntentOn {
		t.Fatalf("keyboard switch intent = %q, want on", got)
	}
	if s.remoteIntentAllowsStart() || s.remoteEnabled() {
		t.Fatal("enabling the keyboard also enabled the remote")
	}

	testutil.NoError(t, view.Click("查看键盘设置"))
	view.Frame()
	if s.settingsModalID != keyboardSettingsModalID || !view.HasText("键帽样式") || !view.HasText("已识别键盘") {
		t.Fatalf("keyboard info action did not open details: modal=%q text=%v", s.settingsModalID, view.Texts())
	}
}
