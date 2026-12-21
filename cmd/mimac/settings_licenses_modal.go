// [INPUT] Bundled notice index and OfflineASR manifest.
// [OUTPUT] Selectable, locally loaded notices scoped to one dialog opening.
// [POS] About page in the shared settings dialog.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/net/html"
)

const (
	licensesModalID    = "about/licenses"
	licensesTitle      = "第三方开源项目与许可"
	licenseUnavailable = "许可正文不可用"
)

type licenseEntry struct {
	ID, Name, Version, Group, File string
	expanded, loading              bool
	summary                        string
	text                           string
}

type licenseModal struct {
	resources string
	entries   []licenseEntry
	scroll    ui.ScrollState
	post      func(func())
}

func newLicenseModal(resources string) *licenseModal {
	m := &licenseModal{resources: resources, post: mygo.RunOnMain}
	root, err := os.OpenRoot(resources)
	if err != nil {
		return m
	}
	defer root.Close()
	data, err := root.ReadFile("third-party-notices.json")
	var entries []licenseEntry
	if err != nil || json.Unmarshal(data, &entries) != nil || len(entries) == 0 {
		return m
	}
	// The bundle verifier checks each Go copy and requires byte-identical notices.
	var icons []licenseEntry
	var goEntry licenseEntry
	var goVersions []string
	for _, e := range entries {
		if !fs.ValidPath(e.File) || path.Base(e.File) != e.File || e.ID == "" || e.Name == "" || e.Group == "" {
			m.entries = nil
			return m
		}
		switch {
		case e.Group == "图标与商标":
			icons = append(icons, e)
		case e.ID == "go-runtime", strings.HasPrefix(e.ID, "go-x-"), strings.HasPrefix(e.ID, "go-vendor-"):
			if e.ID == "go-runtime" {
				goEntry = e
			}
			goVersions = append(goVersions, e.Name+" "+e.Version)
		default:
			m.entries = append(m.entries, e)
		}
	}
	if goEntry.File != "" {
		goEntry.Name, goEntry.Version = "Go 与 golang.org/x", "BSD-3-Clause"
		goEntry.summary = strings.Join(goVersions, "\n") + "\n\n"
		m.entries = append(m.entries, goEntry)
	}
	m.entries = append(m.entries, offlineLicenseEntries(root)...)
	m.entries = append(m.entries, icons...)
	return m
}

func offlineLicenseEntries(root *os.Root) []licenseEntry {
	var manifest struct {
		Licenses  []struct{ File string }
		Revisions map[string]string `json:"source_revisions"`
		Runtime   string            `json:"onnxruntime_version"`
	}
	const group = "离线语音运行库"
	data, err := root.ReadFile("OfflineASR/manifest.json")
	if err != nil || json.Unmarshal(data, &manifest) != nil || len(manifest.Licenses) == 0 {
		return []licenseEntry{{Group: group, Name: "离线语音许可清单不可用"}}
	}
	var entries []licenseEntry
	for _, item := range manifest.Licenses {
		if !fs.ValidPath(item.File) || path.Dir(item.File) != "licenses" {
			continue
		}
		name := strings.TrimSuffix(path.Base(item.File), ".txt")
		name = strings.TrimSuffix(strings.TrimSuffix(name, "-MIT"), "-Apache-2.0")
		rev := manifest.Revisions[name]
		switch name {
		case "onnxruntime-license":
			name, rev = "ONNX Runtime", manifest.Runtime
		case "onnxruntime-thirdpartynotices":
			name, rev = "ONNX Runtime 第三方声明", manifest.Runtime
		case "speech.cpp-ggml":
			name, rev = "ggml", manifest.Revisions["speech.cpp/ggml"]
		case "speech.cpp":
			name = "speech.cpp（含进程监护补丁）"
		case "miniaudio", "cpp-httplib":
			rev = manifest.Revisions["speech.cpp"]
		}
		entries = append(entries, licenseEntry{
			ID: item.File, Group: group, Name: name, Version: rev[:min(8, len(rev))], File: "OfflineASR/" + item.File,
		})
	}
	return entries
}

func readLicense(resources, file string) string {
	root, err := os.OpenRoot(resources)
	if err != nil {
		return licenseUnavailable
	}
	defer root.Close()
	data, err := root.ReadFile(file)
	if err != nil || !utf8.Valid(data) || len(bytes.TrimSpace(data)) == 0 {
		return licenseUnavailable
	}
	if file == "rust-COPYRIGHT-library.html" {
		// Render the toolchain's original document as inert text, including closed details.
		z := html.NewTokenizer(bytes.NewReader(data))
		var b strings.Builder
		for {
			switch z.Next() {
			case html.ErrorToken:
				return strings.TrimSpace(b.String())
			case html.TextToken:
				b.Write(z.Text())
			}
		}
	}
	return strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
}

func (s *shell) loadLicense(m *licenseModal, e *licenseEntry) {
	if !e.expanded || e.loading || e.text != "" {
		return
	}
	e.loading = true
	go func() {
		text := e.summary + readLicense(m.resources, e.File)
		m.post(func() {
			// Each opening owns a fresh snapshot, even when reopening the same ID.
			if s.closing || s.settingsModalID != licensesModalID || s.licenses != m {
				return
			}
			e.text, e.loading = text, false
			if s.window != nil {
				s.window.Invalidate()
			}
		})
	}()
}

func (s *shell) licenseDetails(c *ui.Context, a appearance) {
	m := s.licenses
	if len(m.entries) == 0 {
		ui.Text(c, "许可清单不可用").FontSize(a.fonts.body).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		return
	}
	for start := 0; start < len(m.entries); {
		group := m.entries[start].Group
		end := start + 1
		for end < len(m.entries) && m.entries[end].Group == group {
			end++
		}
		ui.Column(c).FillWidth().Gap(spaceSM).Children(func() {
			settingsGroupHeading(c, a, group, nil)
			ui.Column(c).FillWidth().Background(a.theme.Surface).Radius(settingsGroupRadius).Children(func() {
				for i := start; i < end; i++ {
					if i > start {
						ui.Box(c).FillWidth().Padding(0, settingsRowInset).Children(func() { sectionLine(c, a) })
					}
					e := &m.entries[i]
					if e.File == "" {
						ui.Text(c, e.Name).Padding(settingsRowPadding, settingsRowInset).TextColor(a.theme.TextMuted)
						continue
					}
					s.licenseRow(c, a, m, e)
				}
			})
		})
		start = end
	}
}

func (s *shell) licenseRow(c *ui.Context, a appearance, m *licenseModal, e *licenseEntry) {
	ui.Column(c).Key(e.ID).FillWidth().Children(func() {
		parts := ui.CollapsibleBase(c, &e.expanded)
		row := parts.Trigger.FillWidth().MinHeight(settingsRowHeight).Padding(settingsRowPadding, settingsRowInset).
			AlignItems(ui.Center).Gap(spaceSM).Label(e.Name).Cursor(ui.CursorPointer).FocusRing(false).Radius(settingsGroupRadius)
		aboutRowFeedback(row, a)
		row.Children(func() {
			s.licenseChevron(c, a, e.expanded)
			ui.Text(c, e.Name).Grow(1).FontSize(a.fonts.body)
			ui.Text(c, e.Version).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(e.Version)
		})
		s.loadLicense(m, e)
		parts.Panel(func() {
			text := e.text
			if text == "" {
				text = "正在读取…"
			}
			ui.Text(c, text).FillWidth().MinWidth(0).Padding(0, settingsRowInset, spaceMD).FontSize(a.fonts.caption).TextColor(a.theme.Text).Selectable()
		})
	})
}

func (s *shell) licenseChevron(c *ui.Context, a appearance, expanded bool) {
	name := "chevron.right"
	if expanded {
		name = "chevron.down"
	}
	if icon := s.systemSymbol(name, a.theme.Dark, accessoryIconSize); icon != nil {
		ui.Image(c, icon).Size(accessoryIconSize, accessoryIconSize).Fit(ui.Contain).Shrink(0)
	}
}
