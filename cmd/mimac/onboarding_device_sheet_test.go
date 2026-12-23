// [INPUT] Sheet owners, device connection states and text sizes.
// [OUTPUT] Sheet ownership, action isolation and visible connection instructions.
// [POS] Onboarding device and keyboard sheet regressions.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestOnboardingSettingsSheetOwnerIsolation(t *testing.T) {
	for _, id := range []string{deviceConnectionModalID, keyboardSettingsModalID, "cloud/openai", "apple-speech"} {
		workspace, onboarding := new(mygo.Window), new(mygo.Window)
		s := &shell{window: workspace, settingsModalID: id}
		s.onboarding.window = onboarding
		if s.settingsModalParent(id) != workspace {
			t.Fatalf("%s left workspace without explicit onboarding entry", id)
		}
		s.settingsModalFromOnboarding = true
		if s.settingsModalParent(id) != onboarding || s.settingsModalParent(licensesModalID) != workspace {
			t.Fatalf("wrong sheet owner for %s", id)
		}
		s.onboarding.window = nil
		if s.settingsModalParent(id) != nil {
			t.Fatalf("%s fell back to workspace after owner loss", id)
		}
	}
}

func TestOnboardingDeviceSheetClosesWithItsParent(t *testing.T) {
	workspace := new(mygo.Window)
	onboarding := new(mygo.Window)
	sh := &settingsSheet{parent: onboarding}
	w := new(testSheetWindow)
	s := &shell{
		window: workspace, settingsModalID: deviceConnectionModalID,
		deviceConnectionModalProfileID: "remote", settingsModalFromOnboarding: true,
		sheet: sh,
	}
	s.onboarding.window = onboarding
	sh.window = w
	w.OnClosed(func() { s.finishSettingsSheet(sh) })

	s.closeSheetFor(workspace)
	if w.closes != 0 || s.sheet != sh {
		t.Fatal("workspace close dismissed an onboarding-owned guide")
	}
	s.closeSheetFor(onboarding)
	if w.closes != 1 || s.sheet != nil || s.settingsModalID != "" || s.settingsModalFromOnboarding {
		t.Fatal("onboarding close retained its device guide")
	}
}

func TestOnboardingSharedConnectionSheetKeepsPermissionActionsInWorkspace(t *testing.T) {
	for _, tc := range []struct {
		onboarding bool
		status     string
	}{{true, "已连接"}, {true, "未连接"}, {false, "未连接"}} {
		s := onboardingDeviceFixture(t)
		s.deviceProfiles[0].BrandArtwork = "xiaomi-color.svg"
		s.deviceNeedsPermission = true
		s.deviceStatus, s.deviceNeedsConnection = tc.status, tc.status == "未连接"
		s.settingsModalID, s.settingsModalFromOnboarding = deviceConnectionModalID, tc.onboarding
		s.sheet = &settingsSheet{}
		profile := s.activeProfile()
		s.deviceConnectionModalProfileID = profile.ID
		labels := []string{"首次连接", profile.ConnectionGuide.FirstPairing, "已经配对", profile.ConnectionGuide.Reconnect}
		for _, size := range []int{-1, 0, 1} {
			height := s.settingsSheetHeight(deviceConnectionModalID, size, windowMinHeight, false, false)
			if tc.onboarding && height >= 400 || !tc.onboarding && height != 588 {
				t.Fatalf("wrong connection guide height %d", height)
			}
			a := appAppearance(false, size)
			s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
			// Measure the complete sheet, including real header, scroll viewport and fixed footer.
			var textHeights [4]float32
			v := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(&a.theme)
				s.renderSettingsModal(c, a)
				width := modalWidth - 2*(settingsPaneInset+settingsRowInset)
				for i, label := range labels {
					_, textHeights[i] = c.MeasureText(width, ui.Span{Text: label, Font: a.theme.Font, Size: a.fonts.body})
				}
			}, int(modalWidth), height)
			for _, label := range []string{"设备连接指引", profile.Name, "蓝牙设置", tc.status} {
				if !v.HasText(label) {
					t.Fatalf("missing %s in shared sheet", label)
				}
			}
			if v.HasText("打开权限设置") == tc.onboarding || tc.onboarding && v.HasText("重新连接音频") {
				t.Fatal("wrong recovery actions for sheet owner")
			}
			group, found := v.AccessByRole(ui.RoleGroup, "连接说明")
			closeButton, ok := v.AccessByRole(ui.RoleButton, "关闭弹窗")
			box := group.Bounds
			if !found || !ok || box.Y < modalHeaderHeight || box.Y+box.H > closeButton.Bounds.Y-modalFooterInset {
				t.Fatalf("size %d guide outside visible body: card=%v close=%v", size, box, closeButton.Bounds)
			}
			top, bottom := box.Y+settingsRowPadding, box.Y+box.H-settingsRowPadding
			for i, label := range labels {
				r, ok := v.Find(label)
				if !ok || r.H < textHeights[i] || r.Y < top || r.Y+r.H > bottom ||
					r.X < box.X+settingsRowInset || r.X+r.W > box.X+box.W-settingsRowInset {
					t.Fatalf("size %d %q clipped: text=%v need height=%v card=%v", size, label, r, textHeights[i], box)
				}
				top = r.Y + r.H
			}
			if tc.onboarding && !s.deviceNeedsConnection && size == 0 {
				onboardingEvidence(t, v, "connection-groups")
			}
		}
	}
}
