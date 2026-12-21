package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestAboutLicenseEntry(t *testing.T) {
	mygo.App.SetPath(mygo.PathResources, t.TempDir())
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathResources, "") })
	s := &shell{page: pageAbout, releaseVersion: "1.0"}
	s.toolError = "无关的工具错误"
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	v := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	v.Frame()
	for _, name := range []string{"GitHub", "X / Twitter", "小红书"} {
		if _, ok := v.AccessByRole(ui.RoleLink, name); !ok {
			t.Fatal(name)
		}
	}
	const title = "第三方开源项目与许可"
	b, ok := v.AccessByRole(ui.RoleButton, title)
	if !ok {
		t.Fatal("missing license entry")
	}
	v.ClickAt(b.Bounds.X+3, b.Bounds.Y+b.Bounds.H/2)
	v.Frame()
	if s.settingsModalID != "about/licenses" || v.HasText(s.toolError) || !v.HasText("许可清单不可用") {
		t.Fatal(v.Texts())
	}
	v.Key(ui.Cmd, ui.KeyW)
	v.Frame()
	if s.settingsModalID != "" || s.page != pageAbout || s.toolError != "无关的工具错误" {
		t.Fatal("modal changed page or tool state")
	}
}

func licenseFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathResources, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathResources, "") })
	var config struct{ Resources []string }
	data, err := os.ReadFile("../../mygo.json")
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatal("missing resources")
	}
	for _, file := range config.Resources {
		data, err := os.ReadFile(filepath.Join("../..", file))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, filepath.Base(file)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "OfflineASR/licenses"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "OfflineASR/manifest.json"), []byte(`{"licenses":[{"file":"licenses/sample.txt"},{"file":"licenses/onnxruntime-thirdpartynotices.txt"}],"onnxruntime_version":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func licenseResult(t *testing.T, results chan func()) func() {
	t.Helper()
	select {
	case fn := <-results:
		return fn
	case <-time.After(5 * time.Second):
		t.Fatal("license worker did not post to main")
	}
	return nil
}

func TestLicenseModalDisclosureAndReset(t *testing.T) {
	licenseFixture(t)
	s := &shell{page: pageAbout, releaseVersion: "1.0"}
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	s.openSettingsModal(licensesModalID)
	m := s.licenses
	results := make(chan func(), 1)
	m.post = func(f func()) { results <- f }
	v := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	v.Frame()
	if len(m.entries) != 18 {
		t.Fatal(len(m.entries))
	}
	for _, e := range m.entries {
		if e.expanded || e.loading || e.text != "" || !v.HasText(e.Name) {
			t.Errorf("missing or expanded %q", e.Name)
		}
	}
	first := &m.entries[0]
	toggle := func() {
		t.Helper()
		b, ok := v.AccessByRole(ui.RoleDisclosure, first.Name)
		if !ok {
			t.Fatal("no disclosure")
		}
		v.ClickAt(b.Bounds.X+8, b.Bounds.Y+b.Bounds.H/2)
		v.Advance(time.Second)
	}
	closeButton, ok := v.AccessByRole(ui.RoleButton, "关闭弹窗")
	if !ok {
		t.Fatal("missing close")
	}
	toggle()
	if !first.expanded || !first.loading {
		t.Fatal("did not start background read")
	}
	licenseResult(t, results)()
	v.Frame()
	if !strings.Contains(first.text, "Permission is hereby") || !v.HasText(first.text) {
		t.Fatal("missing selectable body")
	}
	toggle()
	if first.expanded {
		t.Fatal("did not collapse")
	}
	m.scroll.Y = 200
	v.Frame()
	b, _ := v.AccessByRole(ui.RoleButton, "关闭弹窗")
	if m.scroll.Y == 0 || b.Bounds != closeButton.Bounds {
		t.Fatal("scroll moved footer")
	}
	v.Key(0, ui.KeyEscape)
	v.Frame()
	if s.licenses != nil || s.settingsModalID != "" {
		t.Fatal("scope survived dismissal")
	}
	s.openSettingsModal(licensesModalID)
	v.Frame()
	if s.licenses.scroll.Y != 0 || s.licenses.entries[0].expanded {
		t.Fatal("reopened with previous state")
	}
}

func TestLicenseLateReadAndMissingBody(t *testing.T) {
	dir := licenseFixture(t)
	s := &shell{}
	s.openSettingsModal(licensesModalID)
	m := s.licenses
	results := make(chan func(), 1)
	m.post = func(f func()) { results <- f }
	bigIndex := slices.IndexFunc(m.entries, func(e licenseEntry) bool { return e.Name == "ONNX Runtime 第三方声明" })
	if bigIndex < 0 {
		t.Fatal("missing offline notices")
	}
	big := &m.entries[bigIndex]
	body := strings.Repeat("paragraph\n\n", 32000) + "last"
	if err := os.WriteFile(filepath.Join(dir, big.File), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if big.Name != "ONNX Runtime 第三方声明" || big.Version != "test" {
		t.Fatal(big.Name)
	}
	big.expanded = true
	s.loadLicense(m, big)
	late := licenseResult(t, results)
	if big.text != "" || !big.loading {
		t.Fatal("worker mutated UI")
	}
	s.closeSettingsModal()
	s.openSettingsModal(licensesModalID)
	late()
	if big.text != "" || s.licenses == m || s.licenses.entries[bigIndex].expanded {
		t.Fatal("stale result applied")
	}
	m = s.licenses
	m.post = func(f func()) { results <- f }
	for i := range m.entries {
		e := &m.entries[i]
		e.expanded = true
		s.loadLicense(m, e)
		licenseResult(t, results)()
		if strings.HasSuffix(e.File, "/sample.txt") {
			if e.text != licenseUnavailable {
				t.Fatal("missing notice not reported")
			}
		} else if e.text == licenseUnavailable || e.text == "" {
			t.Fatal(e.File)
		}
		if i == bigIndex && e.text != body {
			t.Fatal("truncated large file")
		}
	}
	s.navigate(pagePlugins)
	if s.licenses != nil {
		t.Fatal("retained entries on navigation")
	}
}

func TestLicenseGoAuthorsGroupedOnce(t *testing.T) {
	licenseFixture(t)
	s := &shell{}
	s.openSettingsModal(licensesModalID)
	m := s.licenses
	results := make(chan func(), 1)
	m.post = func(f func()) { results <- f }
	var groups []string
	var found int
	for i := range m.entries {
		e := &m.entries[i]
		if len(groups) == 0 || groups[len(groups)-1] != e.Group {
			groups = append(groups, e.Group)
		}
		if e.Name != "Go 与 golang.org/x" {
			if strings.Contains(e.Name, "golang.org/x") || e.ID == "go-runtime" {
				t.Errorf("duplicate Go entry %s", e.Name)
			}
			continue
		}
		found++
		e.expanded = true
		s.loadLicense(m, e)
		licenseResult(t, results)()
		for _, detail := range []string{"Go 标准库与运行时 1.27.3", "golang.org/x/image v0.46.0", "golang.org/x/net v0.59.0", "golang.org/x/text v0.43.0", "9beb694f9766", "c1d18010be90", "v0.37.0", "v0.45.0", "Copyright 2009 The Go Authors."} {
			if strings.Count(e.text, detail) != 1 {
				t.Errorf("expected one %q", detail)
			}
		}
	}
	if found != 1 || strings.Join(groups, ",") != "开源软件,离线语音运行库,图标与商标" {
		t.Fatalf("Go entries %d, groups %v", found, groups)
	}
}
