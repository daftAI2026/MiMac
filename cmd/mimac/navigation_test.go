package main

import "testing"

func TestSettingsHistoryBranchesAndIgnoresRepeatedSelection(t *testing.T) {
	s := &shell{}
	s.navigate(pageDevice)
	s.navigate(pageVoice)
	s.navigate(pageVoice)
	if len(s.backPages) != 2 {
		t.Fatalf("history duplicates: %v", s.backPages)
	}
	s.navigateHistory(-1)
	if s.page != pageDevice || len(s.forwardPages) != 1 {
		t.Fatal("back did not restore previous page")
	}
	s.navigateHistory(1)
	if s.page != pageVoice || len(s.forwardPages) != 0 {
		t.Fatal("forward did not restore next page")
	}
	s.navigateHistory(-1)
	s.navigate(pagePlugins)
	if len(s.forwardPages) != 0 {
		t.Fatal("new destination retained stale forward branch")
	}
	for i := 0; i < 40; i++ {
		s.navigate(pageDevice)
		s.navigate(pageMappings)
	}
	if len(s.backPages) != navigationHistoryLimit {
		t.Fatal("history is not bounded")
	}
}

func TestPreferencesHistoryIsIndependentOfWorkspace(t *testing.T) {
	s := &shell{}
	s.navigate(pageVoice)
	s.selectPreferencesPage(pageGeneral)
	s.selectPreferencesPage(pageDictation)
	s.selectPreferencesPage(pageDictation)
	s.selectPreferencesPage(pagePermissions)
	s.navigatePreferencesHistory(-1)
	if s.preferencesHistory.page != pageDictation || len(s.preferencesHistory.backPages) != 1 || len(s.preferencesHistory.forwardPages) != 1 {
		t.Fatalf("preferences back state = %+v", s.preferencesHistory)
	}
	s.navigatePreferencesHistory(1)
	if s.preferencesHistory.page != pagePermissions || len(s.preferencesHistory.forwardPages) != 0 {
		t.Fatalf("preferences forward state = %+v", s.preferencesHistory)
	}
	s.navigatePreferencesHistory(-1)
	s.selectPreferencesPage(pageAbout)
	if s.preferencesHistory.page != pageAbout || len(s.preferencesHistory.forwardPages) != 0 {
		t.Fatalf("preferences branch state = %+v", s.preferencesHistory)
	}
	s.navigateHistory(-1)
	if s.page != pageHistory || s.preferencesHistory.page != pageAbout {
		t.Fatalf("workspace page = %q, preferences page = %q", s.page, s.preferencesHistory.page)
	}
}
