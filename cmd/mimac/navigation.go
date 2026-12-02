package main

// Navigation history belongs to the workspace.
// Opening a new destination clears the forward branch; repeated selections do
// not create entries. The cap prevents unbounded history in a menu-bar app.
const (
	navigationHistoryLimit = 32
	initialWorkspacePage   = pageHistory
)

func (s *shell) navigate(page settingsPage) {
	switch page {
	case pageGeneral, pageDictation, pagePermissions, pageAbout:
		s.showPreferences(page)
		return
	}
	if s.page == "" {
		s.page = initialWorkspacePage
	}
	if page == s.page {
		return
	}
	s.backPages = appendPage(s.backPages, s.page)
	s.forwardPages = nil
	s.page = page
	s.navigationChanged()
}

func appendPage(pages []settingsPage, page settingsPage) []settingsPage {
	pages = append(pages, page)
	if len(pages) > navigationHistoryLimit {
		pages = pages[len(pages)-navigationHistoryLimit:]
	}
	return pages
}

func (s *shell) navigateHistory(delta int) {
	from, to := &s.backPages, &s.forwardPages
	if delta == 1 {
		from, to = to, from
	} else if delta != -1 {
		return
	}
	if len(*from) == 0 {
		return
	}
	*to = appendPage(*to, s.page)
	s.page = (*from)[len(*from)-1]
	*from = (*from)[:len(*from)-1]
	s.navigationChanged()
}

func (s *shell) navigationChanged() {
	if s.page != pageVoice {
		s.clearOpenAISpeechDraft()
	}
	s.refreshBatteryForVisiblePage()
	if s.page == pageHistory {
		s.refreshHistoryPanel()
	} else {
		s.closeHistoryPage()
	}
	if s.page == pageDevice && s.monitor == nil && !s.deviceReadBusy {
		s.detectDevice()
	}
	s.mappingError = ""
	s.endShortcutRecording()
	s.syncNavigation()
	s.invalidateDeviceView()
}

func (s *shell) syncNavigation() {
	if s.navigation != nil {
		s.navigation.SetEnabled(len(s.backPages) > 0, len(s.forwardPages) > 0)
		page := s.page
		if page == "" {
			page = initialWorkspacePage
		}
		s.navigation.SetTitle(string(page))
		s.navigation.SetTitleSize(float64(textStyles(s.preferencesState.value.TextSize).title))
	}
}
