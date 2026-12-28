// [INPUT] Workspace page requests, navigation history and current permission capability.
// [OUTPUT] One workspace route with synchronized native content and scoped Mapping refresh.
// [POS] Main-thread settings navigation. Update CLAUDE.md.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"fmt"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/platform/navigation"
)

// Opening a new destination clears the forward branch; repeated selections do
// not create entries. The cap prevents unbounded history in a menu-bar app.
const (
	navigationHistoryLimit = 32
	initialWorkspacePage   = pageMappings
)

type pageHistoryStack struct {
	page         settingsPage
	backPages    []settingsPage
	forwardPages []settingsPage
}

func (s *shell) navigate(page settingsPage) {
	if s.modalSaving() {
		return
	}
	if s.page == "" {
		s.page = initialWorkspacePage
	}
	if s.pageHistoryStack.selectPage(page) {
		s.navigationChanged()
	}
}

func (h *pageHistoryStack) selectPage(page settingsPage) bool {
	if page == h.page {
		return false
	}
	if h.page != "" {
		h.backPages = appendPage(h.backPages, h.page)
	}
	h.forwardPages = nil
	h.page = page
	return true
}

func appendPage(pages []settingsPage, page settingsPage) []settingsPage {
	pages = append(pages, page)
	if len(pages) > navigationHistoryLimit {
		pages = pages[len(pages)-navigationHistoryLimit:]
	}
	return pages
}

func (s *shell) navigateHistory(delta int) {
	if s.modalSaving() {
		return
	}
	if s.pageHistoryStack.move(delta) {
		s.navigationChanged()
	}
}

func (h *pageHistoryStack) move(delta int) bool {
	from, to := &h.backPages, &h.forwardPages
	if delta == 1 {
		from, to = to, from
	} else if delta != -1 {
		return false
	}
	if len(*from) == 0 {
		return false
	}
	*to = appendPage(*to, h.page)
	h.page = (*from)[len(*from)-1]
	*from = (*from)[:len(*from)-1]
	return true
}

func (s *shell) navigationChanged() {
	s.closeSettingsModal()
	if s.page != pagePlugins {
		s.clearOpenAISpeechDraft()
	}
	s.refreshBatteryForVisiblePage()
	if s.page == pageHistory {
		s.bindLanguagePolish()
		s.refreshHistoryPanel()
	} else {
		s.closeHistoryPage()
	}
	if s.page == pageMappings {
		s.checkMappingConflicts()
		s.refreshRemotePermissions()
		if s.monitor == nil && !s.deviceReadBusy && !s.deviceNeedsPermission {
			s.detectDevice()
		}
	}
	s.scheduleRemotePermissionPoll()
	s.mappingError = ""
	s.endShortcutRecording()
	s.syncNavigation()
	s.syncPreferencesForm()
	s.invalidateDeviceView()
}

func (s *shell) syncNavigation() {
	titleSize := float64(textStyles(s.preferencesState.value.TextSize).title)
	s.pageHistoryStack.sync(s.navigation, titleSize)
}

func (h *pageHistoryStack) sync(control *navigation.Control, titleSize float64) {
	if control == nil {
		return
	}
	control.SetEnabled(len(h.backPages) > 0, len(h.forwardPages) > 0)
	control.SetTitle(string(h.page))
	control.SetTitleSize(titleSize)
}

func (s *shell) attachNavigation(window *mygo.Window, onNavigate func(int)) *navigation.Control {
	control, err := navigation.New(window.NativeHandle(), float64(sidebarWidth), float64(toolbarInset), onNavigate)
	if err != nil {
		s.report.Error = fmt.Sprintf("navigation: %v", err)
		return nil
	}
	window.OnReadyToShow(control.Align)
	window.OnResize(control.Align)
	return control
}
