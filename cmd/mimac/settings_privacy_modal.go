// [INPUT] The bundled PRIVACY.md document.
// [OUTPUT] Six local sections or a single unavailable status.
// [POS] About page in the shared settings dialog.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"os"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

const (
	privacyModalID = "about/privacy"
	privacyTitle   = "隐私说明"
)

type privacySection struct{ heading, body string }

// The document uses one level-one title followed by six plain-text sections.
func readPrivacy(resources string) []privacySection {
	root, err := os.OpenRoot(resources)
	if err != nil {
		return nil
	}
	defer root.Close()
	data, err := root.ReadFile("PRIVACY.md")
	if err != nil || !utf8.Valid(data) {
		return nil
	}
	blocks := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n## ")
	if len(blocks) != 7 || strings.TrimSpace(blocks[0]) != "# MiMac "+privacyTitle {
		return nil
	}
	sections := make([]privacySection, 0, len(blocks)-1)
	for _, block := range blocks[1:] {
		heading, body, _ := strings.Cut(block, "\n")
		heading, body = strings.TrimSpace(heading), strings.TrimSpace(body)
		if heading == "" || body == "" || strings.ContainsAny(block, "#*") {
			return nil
		}
		sections = append(sections, privacySection{heading, body})
	}
	return sections
}

func (s *shell) privacyDetails(c *ui.Context, a appearance) {
	if len(s.privacy) == 0 {
		ui.Text(c, "隐私说明不可用").FontSize(a.fonts.body).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		return
	}
	for _, section := range s.privacy {
		settingsModalSection(c, a, section.heading, nil, func() {
			settingsGroup(c, a, func() {
				ui.Text(c, section.body).FillWidth().Padding(spaceMD, 0).FontSize(a.fonts.body).TextColor(a.theme.Text).Selectable()
			}).Role(ui.RoleGroup).Label(section.heading)
		})
	}
}
