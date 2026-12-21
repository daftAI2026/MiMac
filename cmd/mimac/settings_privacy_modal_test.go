// [INPUT] Bundled privacy text and isolated settings views.
// [OUTPUT] Dialog lifecycle, scroll geometry and empty mapping checks.
// [POS] Workspace presentation regression tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestAboutPrivacyModal(t *testing.T) {
	dir := licenseFixture(t)
	s := &shell{page: pageAbout, releaseVersion: "1.0", toolError: "工具错误"}
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	s.navigationSymbols[symbolKey{name: "hand.raised", size: settingsIconSize}] = nil
	v := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	v.SetScale(2)
	p, ok := v.AccessByRole(ui.RoleButton, privacyTitle)
	l, found := v.AccessByRole(ui.RoleButton, licensesTitle)
	if !ok || !found || p.Bounds.X != l.Bounds.X || p.Bounds.W != l.Bounds.W || l.Bounds.Y-p.Bounds.Y-p.Bounds.H != lineWidth {
		t.Fatalf("document group %v %v", p.Bounds, l.Bounds)
	}
	v.ClickAt(p.Bounds.X+3, p.Bounds.Y+p.Bounds.H/2)
	v.Frame()
	if s.settingsModalID != privacyModalID || len(s.privacy) != 6 || v.HasText(s.toolError) {
		t.Fatal(v.Texts())
	}
	for _, section := range s.privacy {
		if !v.HasText(section.heading) || !v.HasText(section.body) || strings.ContainsAny(section.heading+section.body, "#*") {
			t.Fatal(section.heading)
		}
	}
	heading, _ := v.AccessByRole(ui.RoleHeading, privacyTitle)
	closeButton, _ := v.AccessByRole(ui.RoleButton, "关闭弹窗")
	v.Scroll(380, 310, 0, 120)
	v.Frame()
	after, ok := v.AccessByRole(ui.RoleHeading, privacyTitle)
	button, shown := v.AccessByRole(ui.RoleButton, "关闭弹窗")
	if !ok || !shown || after.Bounds != heading.Bounds || button.Bounds != closeButton.Bounds || s.modalScroll.Y <= 0 {
		t.Fatalf("privacy scroll %v, header %v, footer %v", s.modalScroll, after.Bounds, button.Bounds)
	}
	s.openSettingsModal(privacyModalID)
	v.Frame()
	if s.modalScroll.Y != 0 {
		t.Fatal("scroll survived reopening")
	}
	v.Key(0, ui.KeyEscape)
	v.Frame()
	if s.privacy != nil || s.modalScroll != nil || s.settingsModalID != "" {
		t.Fatal("retained modal content")
	}
	if err := os.WriteFile(filepath.Join(dir, "PRIVACY.md"), []byte("# MiMac 隐私说明\n\n## 未完成"), 0600); err != nil {
		t.Fatal(err)
	}
	s.openSettingsModal(privacyModalID)
	v.Frame()
	if !v.HasText("隐私说明不可用") {
		t.Fatal(v.Texts())
	}
	s.openSettingsModal(licensesModalID)
	v.Frame()
	if s.modalScroll != nil || s.licenses.scroll.Y != 0 {
		t.Fatal("license did not use its own state")
	}
}

func TestSettingsModalNaturalHeight(t *testing.T) {
	for _, size := range []int{-1, 0, 1} {
		a := appAppearance(false, size)
		s := &shell{}
		s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
		s.openKeyboardSettings()
		v := ui.NewTester(func(c *ui.Context) { c.SetTheme(&a.theme); s.renderSettingsModal(c, a) }, windowMinWidth, windowMinHeight)
		v.SetScale(2)
		v.Scroll(380, 320, 0, 120)
		v.Frame()
		dialog, ok := v.AccessByRole(ui.RoleDialog, "键盘设置")
		if !ok || dialog.Bounds.H >= windowHeight-contentHeaderHeight-settingsPaneInset || s.modalScroll.MaxY != 0 || s.modalScroll.Y != 0 {
			t.Fatalf("size %d, dialog %v, scroll %+v", size, dialog.Bounds, s.modalScroll)
		}
	}
}

func TestMappingEmptyActions(t *testing.T) {
	for _, size := range []int{-1, 0, 1} {
		s := &shell{}
		s.bindings.Devices = map[string]inputDeviceBinding{}
		a := appAppearance(false, size)
		v := ui.NewTester(func(c *ui.Context) { c.SetTheme(&a.theme); s.mappingSettings(c, a) }, 660, 560)
		_, heading := v.AccessByRole(ui.RoleHeading, "尚未启用输入设备")
		k, ok := v.AccessByRole(ui.RoleButton, "使用键盘")
		r, shown := v.AccessByRole(ui.RoleButton, "连接小米遥控器")
		if !heading || !ok || !shown || k.Bounds.W != r.Bounds.W || k.Bounds.Y != r.Bounds.Y || r.Bounds.X-k.Bounds.X-k.Bounds.W != spaceSM {
			t.Fatalf("size %d, buttons %v %v", size, k.Bounds, r.Bounds)
		}
	}
}

func TestKeyboardModalGroups(t *testing.T) {
	for _, dark := range []bool{false, true} {
		a := appAppearance(dark, 0)
		s := &shell{}
		v := ui.NewTester(func(c *ui.Context) { c.SetTheme(&a.theme); s.keyboardSettingsDetails(c, a) }, 480, 600)
		v.SetScale(2)
		for _, item := range []struct{ title, caption string }{{"键帽样式", ""}, {"语音麦克风", keyboardMicrophoneHelp}, {"已识别键盘", keyboardRulesHelp}} {
			heading, ok := v.AccessByRole(ui.RoleHeading, item.title)
			card, found := v.AccessByRole(ui.RoleGroup, item.title)
			h, b := heading.Bounds, card.Bounds
			if !ok || !found || h.X-b.X != settingsRowInset || math.Abs(float64(b.Y-h.Y-h.H-spaceXS)) > .01 {
				t.Fatalf("%s heading %v group %v", item.title, h, b)
			}
			if item.caption != "" {
				caption, ok := v.AccessByRole(ui.RoleText, item.caption)
				if !ok || caption.Bounds.X != h.X || math.Abs(float64(caption.Bounds.Y-b.Y-b.H-spaceXS)) > .01 {
					t.Fatalf("caption %v group %v", caption.Bounds, b)
				}
			}
		}
		group, _ := v.AccessByRole(ui.RoleGroup, "键帽样式")
		first, _ := v.AccessByRole(ui.RoleButton, "极简键帽样式")
		if first.Bounds.X-group.Bounds.X != spaceMD || first.Bounds.Y-group.Bounds.Y != spaceMD || keyboardKeycapPreviewWidth != 54 || keyboardKeycapPreviewHeight != 48 {
			t.Fatalf("keycap inset %v in %v", first.Bounds, group.Bounds)
		}
		face := v.Image().RGBAAt(int(2*first.Bounds.X+first.Bounds.W-32), int(2*first.Bounds.Y+40))
		if face.R != a.theme.Background.R {
			t.Fatalf("flat key face blends into the card: %v", face)
		}
		for _, choice := range keyboardKeycapStyleChoices() {
			button, ok := v.AccessByRole(ui.RoleButton, choice.Label+"键帽样式")
			b := button.Bounds
			if !ok || b.Y != first.Bounds.Y || b.W != first.Bounds.W {
				t.Fatal(choice.Label, b)
			}
			expected := a.theme.Surface
			if choice.ID == s.keyboardSettings().KeycapStyle {
				expected = a.theme.Background
			}
			pixel := v.Image().RGBAAt(int(2*b.X+6), int(2*b.Y+b.H))
			if pixel.R != expected.R {
				t.Fatalf("%s fill %v want %v", choice.Label, pixel, expected)
			}
		}
		selector, ok := v.AccessByRole(ui.RoleMenuButton, "选择语音麦克风")
		value, found := v.Find("自动")
		b := selector.Bounds
		if !ok || !found || value.X+value.W > b.X+b.W-controlHeight+1 || b.X+b.W != 480-settingsRowInset {
			t.Fatalf("accessory %v value %v", b, value)
		}
		if err := v.Click("选择语音麦克风"); err != nil || len(v.Menu()) != 1 || v.Menu()[0] != "自动" {
			t.Fatal(err, v.Menu())
		}
	}
}

func TestLicenseModalRowCorners(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	s.licenses = &licenseModal{}
	for _, name := range []string{"一", "二", "三"} {
		s.licenses.entries = append(s.licenses.entries, licenseEntry{ID: name, Group: "许可", Name: name, File: "notice", text: "正文"})
	}
	v := ui.NewTester(func(c *ui.Context) { c.SetTheme(&a.theme); s.licenseDetails(c, a) }, 480, 350)
	v.SetScale(2)
	for i, name := range []string{"一", "二", "三", "三"} {
		row, ok := v.AccessByRole(ui.RoleDisclosure, name)
		if !ok {
			t.Fatal(name)
		}
		b := row.Bounds
		if i == 3 {
			v.ClickAt(b.X+20, b.Y+b.H/2)
			v.Advance(time.Second)
			if !s.licenses.entries[2].expanded {
				t.Fatal("last row did not expand")
			}
		}
		v.Move(b.X+24, b.Y+b.H/2)
		img := v.Image()
		top := img.RGBAAt(3, int(2*b.Y+3)).R == a.theme.SurfaceHover.R
		bottom := img.RGBAAt(3, int(2*(b.Y+b.H)-4)).R == a.theme.SurfaceHover.R
		if top != (i != 0) || bottom != (i != 2) {
			t.Fatalf("row %d square edges top=%t bottom=%t", i, top, bottom)
		}
	}
}
