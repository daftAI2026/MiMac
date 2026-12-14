// [INPUT] Read-only Input Monitoring and Accessibility capability checks.
// [OUTPUT] Mapping permission warnings and refreshes scoped to the visible workspace.
// [POS] Main-thread projection of system permissions; device lifetime stays with the remote. Update CLAUDE.md.
package main

import (
	"errors"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/platform/permissionguide"
)

func (s *shell) applyRemotePermissionSnapshot(snapshot permissionGuideSnapshot) bool {
	oldInput, oldOutput := s.deviceNeedsPermission, s.outputNeedsPermission
	for _, row := range snapshot.rows {
		if row.access == permissionGuideUnknown {
			continue
		}
		switch row.id {
		case permissionGuideInput:
			s.deviceNeedsPermission = row.access != permissionGuideGranted
			if !s.deviceNeedsPermission && errors.Is(s.remoteState.err, xiaomi.ErrInputMonitoringRequired) {
				s.remoteState.err = nil
			}
		case permissionGuidePostEvent:
			s.outputNeedsPermission = row.access != permissionGuideGranted
		}
	}
	if oldOutput && !s.outputNeedsPermission && s.remoteEnabled() && s.requireDeviceAccess() == nil {
		s.refreshRemoteOutput(false)
	}
	return oldInput != s.deviceNeedsPermission || oldOutput != s.outputNeedsPermission
}

func (s *shell) refreshMappingPermissions() {
	if s.closing || s.window == nil || s.window.IsDestroyed() {
		return
	}
	rows := make([]permissionGuideRow, 0, 2)
	for _, id := range s.requiredPermissionGuideIDs() {
		switch id {
		case permissionGuideInput:
			rows = append(rows, permissionGuideRow{id: id, access: permissionGuideInputAccess(xiaomi.ListenAccess())})
		case permissionGuidePostEvent:
			access := permissionGuideAccessibilityAccess(permissionguide.ReadAccessibilityAccess())
			if access == permissionGuideGranted && s.coordinator != nil && s.coordinator.hasExecutableMapping() {
				switch keyoutput.ReadPermissionState() {
				case keyoutput.PermissionStateNotGranted:
					access = permissionGuideNotGranted
				case keyoutput.PermissionStateUnknown:
					access = permissionGuideUnknown
				}
			}
			rows = append(rows, permissionGuideRow{id: id, access: access})
		}
	}
	if s.applyRemotePermissionSnapshot(permissionGuideSnapshot{rows: rows}) {
		s.invalidateDeviceView()
	}
}

func (s *shell) stopMappingPermissionPoll() {
	if s.mappingPermissionPoll != nil {
		s.mappingPermissionPoll.Stop()
		s.mappingPermissionPoll = nil
	}
}

func (s *shell) scheduleMappingPermissionPoll() {
	s.stopMappingPermissionPoll()
	window := s.window
	if s.closing || s.page != pageMappings || window == nil || !window.IsVisible() {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(permissionGuidePollInterval, func() {
		mygo.RunOnMain(func() {
			if s.mappingPermissionPoll != timer || s.window != window {
				return
			}
			if !s.permissionGuideRefreshSurfaceVisible() {
				s.refreshMappingPermissions()
			}
			s.scheduleMappingPermissionPoll()
		})
	})
	s.mappingPermissionPoll = timer
}
