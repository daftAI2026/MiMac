package main

import "testing"

func TestWorkspaceHistoryIncludesGeneralAndAbout(t *testing.T) {
	s := &shell{}
	s.navigate(pageMappings)
	s.navigate(pageGeneral)
	s.navigate(pageAbout)
	s.navigate(pageAbout)
	if s.page != pageAbout || len(s.backPages) != 2 {
		t.Fatalf("unified navigation = %q, back=%v", s.page, s.backPages)
	}
	s.navigateHistory(-1)
	if s.page != pageGeneral || len(s.forwardPages) != 1 {
		t.Fatalf("Back did not return from About to General: page=%q forward=%v", s.page, s.forwardPages)
	}
	s.navigateHistory(-1)
	if s.page != pageMappings || len(s.forwardPages) != 2 {
		t.Fatalf("second Back did not return to mappings: page=%q forward=%v", s.page, s.forwardPages)
	}
	s.navigateHistory(1)
	if s.page != pageGeneral || len(s.backPages) != 1 {
		t.Fatalf("Forward did not return to General: page=%q back=%v", s.page, s.backPages)
	}
	s.navigate(pagePlugins)
	if len(s.forwardPages) != 0 {
		t.Fatal("new destination retained stale forward branch")
	}
	for i := 0; i < 40; i++ {
		s.navigate(pageMappings)
		s.navigate(pagePlugins)
	}
	if len(s.backPages) != navigationHistoryLimit {
		t.Fatal("history is not bounded")
	}
}

func TestSettingsRoutesTargetUnifiedWorkspacePages(t *testing.T) {
	s := &shell{}
	s.navigate(settingsMenuDestination("settings"))
	if s.page != pageGeneral {
		t.Fatalf("Settings command routed to %q", s.page)
	}
	s.navigate(settingsMenuDestination("about"))
	if s.page != pageAbout {
		t.Fatalf("About command routed to %q", s.page)
	}
}

func TestPermissionResumeReturnsToGeneralInTheWorkspace(t *testing.T) {
	if got := permissionGuideWorkspacePage(permissionGuideContinuation{id: permissionGuideInput}); got != pageGeneral {
		t.Fatalf("permission resume page = %q, want %q", got, pageGeneral)
	}
}
