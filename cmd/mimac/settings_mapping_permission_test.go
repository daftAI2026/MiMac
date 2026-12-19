// [INPUT] Mapping footer and read-only permission snapshot fixtures.
// [OUTPUT] Coverage for the single primary action, in-app destination and grant readback.
// [POS] Key Mapping permission regressions. Update CLAUDE.md with this contract.
package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestMappingFooterPermissionActionAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, status  string
		input, output permissionGuideAccess
	}{
		{"input", "需要输入监控权限", permissionGuideDenied, permissionGuideGranted},
		{"output", "需要辅助功能权限", permissionGuideGranted, permissionGuideNotGranted},
		{"both", "需要输入监控权限", permissionGuideDenied, permissionGuideNotGranted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{settingsState: settingsState{pageHistoryStack: pageHistoryStack{page: pageMappings}}}
			s.bindings, _ = projectInputBindings(emptyProfile(), false, true, nil)
			snapshot := permissionGuideSnapshot{rows: []permissionGuideRow{
				{id: permissionGuideInput, access: tc.input},
				{id: permissionGuidePostEvent, access: tc.output},
			}}
			s.applyRemotePermissionSnapshot(snapshot)
			a := appAppearance(false, 0)
			view := ui.NewTester(func(c *ui.Context) {
				s.mappingFooter(c, a, 28)
			}, 240, 160)
			if _, ok := view.AccessByRole(ui.RoleStatus, tc.status); !ok {
				t.Fatalf("missing status %q", tc.status)
			}
			for _, unwanted := range []string{"启用遥控器", "打开系统设置"} {
				if _, ok := view.AccessByRole(ui.RoleButton, unwanted); ok {
					t.Fatalf("unexpected second action %q", unwanted)
				}
			}
			if err := view.Click("打开设置"); err != nil {
				t.Fatal(err)
			}
			if s.page != pageGeneral || s.permissionScrollRequest != 1 || s.remoteEnabled() {
				t.Fatalf("permission action went to %q, scroll request %d, remote enabled %t", s.page, s.permissionScrollRequest, s.remoteEnabled())
			}
			unknown := permissionGuideSnapshot{rows: []permissionGuideRow{
				{id: permissionGuideInput, access: permissionGuideUnknown},
				{id: permissionGuidePostEvent, access: permissionGuideUnknown},
			}}
			if s.applyRemotePermissionSnapshot(unknown) {
				t.Fatal("an unreadable result changed the last confirmed permissions")
			}
			for i := range snapshot.rows {
				snapshot.rows[i].access = permissionGuideGranted
			}
			if !s.applyRemotePermissionSnapshot(snapshot) {
				t.Fatal("grant readback did not clear the permission warning")
			}
			s.page = pageMappings
			view = ui.NewTester(func(c *ui.Context) {
				s.mappingFooter(c, a, 28)
			}, 240, 160)
			if _, ok := view.AccessByRole(ui.RoleButton, "启用遥控器"); !ok {
				t.Fatal("grant readback did not restore the remote enable action")
			}
		})
	}
}
