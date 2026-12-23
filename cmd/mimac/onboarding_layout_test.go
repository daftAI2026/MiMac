package main

import (
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestOnboardingTitleBarDragRegionUsesTheFullNativeHeight(t *testing.T) {
	tests := []struct {
		name       string
		titleBar   ui.TitleBar
		wantHeight float32
	}{
		{name: "hidden native title bar", titleBar: ui.TitleBar{Height: 56}, wantHeight: 56},
		{name: "fallback when native title bar is absent", wantHeight: onboardingDragFallbackHeight},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := ui.NewTester(func(c *ui.Context) {
				onboardingTitleBarDragRegion(c).Label("onboarding title bar drag region")
			}, windowWidth, windowHeight)
			v.SetTitleBar(tt.titleBar)
			r, ok := v.Find("onboarding title bar drag region")
			if !ok || r != (ui.Rect{X: 0, Y: 0, W: windowWidth, H: tt.wantHeight}) {
				t.Fatalf("drag region = %+v, found=%t; want full-width top region with height %g", r, ok, tt.wantHeight)
			}
		})
	}
}

func TestOnboardingPagesFitTheMinimumWindow(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for step := onboardingStepDevice; step <= onboardingStepPermissions; step++ {
			t.Run(fmt.Sprintf("step%d-dark%t", step, dark), func(t *testing.T) {
				s := &shell{development: true, settingsState: settingsState{navigationSymbols: map[symbolKey]*ui.Bitmap{}, voiceToolIcons: map[string]*voiceToolIcon{}}}
				profile, err := xiaomi.DeviceProfile()
				testutil.NoError(t, err)
				s.deviceProfiles = []devicePlugin{{ModuleID: xiaomiPlugin, Profile: profile}}
				s.onboarding.step = step
				s.prepareOnboardingDeviceDraft()
				s.onboarding.toolLocations = map[string]voicetools.State{}
				s.tools = builtInVoiceTools()
				for _, tool := range s.tools {
					s.voiceToolIcons[tool.id] = &voiceToolIcon{}
					s.onboarding.toolLocations[tool.id] = voicetools.Ready
				}
				for _, id := range []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideBluetooth} {
					row := permissionGuideRowFor(id)
					row.access = permissionGuideNotDetermined
					s.onboarding.permissionSnapshot.rows = append(s.onboarding.permissionSnapshot.rows, row)
				}
				primeOnboardingTestSymbols(s, s.onboarding.permissionSnapshot.rows)
				v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
				v.SetTitleBar(ui.TitleBar{Height: 56})
				v.SetDark(dark)
				heading, ok := v.Find(onboardingStepHeading(step))
				if !ok || math.Abs(float64(heading.X+heading.W/2-450)) > 1 {
					t.Fatalf("heading is not centered: %v %t", heading, ok)
				}
				description, found := v.Find(onboardingStepSubheading(step))
				if !found || description.Y < heading.Y+heading.H || description.X < 20 || description.X+description.W > windowMinWidth-20 {
					t.Fatalf("description overlaps the heading or leaves the content: %v %t", description, found)
				}
				next := "继续"
				rect, ok := v.Find(next)
				if !ok || rect.Y < 48 || rect.Y+rect.H > windowMinHeight-40 {
					t.Fatalf("next action outside content: %v %t", rect, ok)
				}
				if back, found := v.Find("上一步"); !found || back.W != navigationHeight || back.H != navigationHeight {
					t.Fatalf("previous action is not the compact round button: %v %t", back, found)
				}
				progress, ok := v.Find(onboardingStepPosition(step))
				if !ok || progress.Y+progress.H > windowMinHeight {
					t.Fatalf("progress outside window: %v %t", progress, ok)
				}
				if step == onboardingStepVoice {
					if _, found := v.Find("Typeless"); found {
						t.Fatal("unfinished adapters appeared in the first-use guide")
					}
					for _, name := range []string{"已安装的输入法", "Qwen3-ASR 0.6B", "云端语音服务"} {
						if r, found := v.Find(name); !found || r.X < 150 || r.Y < 48 || r.Y+r.H > rect.Y {
							t.Fatalf("tool clipped: %s %v %t", name, r, found)
						}
					}
				}
				if step == onboardingStepDevice {
					for _, title := range []string{"键盘", profile.Name, "键盘设置…", "连接指引…"} {
						if r, found := v.Find(title); !found || r.X < 150 || r.Y < 48 || r.Y+r.H > rect.Y {
							t.Fatalf("device choice clipped: %s %v %t", title, r, found)
						}
					}
				}
				if step == onboardingStepPermissions {
					if _, found := v.Find("待授权 3 项"); !found {
						t.Fatal("permission summary does not report the current incomplete rows")
					}
					if _, found := v.Find("授权…"); !found {
						t.Fatal("incomplete permissions lost their existing guide action")
					}
				}
				if out := os.Getenv("MIMAC_ONBOARDING_UI_EVIDENCE"); out != "" {
					testutil.NoError(t, os.MkdirAll(out, 0700))
					f, err := os.Create(filepath.Join(out, fmt.Sprintf("step%d-dark%t.png", step, dark)))
					testutil.NoError(t, err)
					if err := png.Encode(f, v.Image()); err != nil {
						f.Close()
						t.Fatal(err)
					}
					testutil.NoError(t, f.Close())
				}
			})
		}
	}
}

func TestOnboardingDeviceChoiceEnablesKeyboardOnlyPermissionPath(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	s := &shell{
		settingsState: settingsState{
			bindings:          emptyInputBindings(),
			inputBindingsPath: filepath.Join(t.TempDir(), "input-bindings.json"),
		},
		deviceProfiles:  []devicePlugin{{ModuleID: xiaomiPlugin, VoiceButtonID: xiaomi.VoiceButtonID, Profile: profile}},
		selectedProfile: profile.ID,
	}
	s.onboarding.step = onboardingStepDevice
	s.prepareOnboardingDeviceDraft()
	view := ui.NewTester(func(c *ui.Context) { s.onboardingDeviceStep(c, appAppearance(false, 0)) }, 600, 420)
	choice, ok := view.AccessByRole(ui.RoleCheckBox, "选择键盘")
	if !ok || choice.Bounds.W == 0 || choice.Bounds.H == 0 {
		t.Fatal("first-use device step has no keyboard choice")
	}
	testutil.NoError(t, view.Click("选择键盘"))
	if s.onboarding.deviceDraft != 0 || s.bindings.Revision != 0 || s.keyboardSettings().Intent != inputIntentOff {
		t.Fatal("unchecking the default draft committed intent")
	}
	testutil.NoError(t, view.Click("选择键盘"))
	if s.onboarding.deviceDraft != onboardingDeviceKeyboard || s.bindings.Revision != 0 || !s.saveOnboardingDeviceChoice() {
		t.Fatalf("keyboard-only Continue failed: %s", s.onboarding.errorText)
	}
	if s.keyboardSettings().Intent != inputIntentOn {
		t.Fatalf("keyboard choice did not enable the keyboard intent: %q", s.keyboardSettings().Intent)
	}
	ids := s.requiredPermissionGuideIDs()
	want := []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideMicrophone}
	if len(ids) != len(want) {
		t.Fatalf("keyboard-only setup requests permissions %v, want %v", ids, want)
	}
	for index := range want {
		if ids[index] != want[index] {
			t.Fatalf("keyboard-only setup requests permissions %v, want %v", ids, want)
		}
	}
}

func TestSummarizeOnboardingPermissionsOnlyCountsGrantedRows(t *testing.T) {
	tests := []struct {
		name      string
		accesses  []permissionGuideAccess
		wantCount int
		wantTotal int
		wantAll   bool
		wantLabel string
	}{
		{name: "empty"},
		{name: "all granted", accesses: []permissionGuideAccess{permissionGuideGranted, permissionGuideGranted}, wantCount: 2, wantTotal: 2, wantAll: true, wantLabel: "全部已授权"},
		{name: "partial with unknown and denied", accesses: []permissionGuideAccess{permissionGuideGranted, permissionGuideUnknown, permissionGuideDenied}, wantCount: 1, wantTotal: 3, wantLabel: "已授权 1/3"},
		{name: "restricted is not granted", accesses: []permissionGuideAccess{permissionGuideRestricted}, wantTotal: 1, wantLabel: "待授权 1 项"},
		{name: "not determined", accesses: []permissionGuideAccess{permissionGuideNotDetermined}, wantTotal: 1, wantLabel: "待授权 1 项"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows := make([]permissionGuideRow, 0, len(tt.accesses))
			for _, access := range tt.accesses {
				rows = append(rows, permissionGuideRow{access: access})
			}
			got := summarizeOnboardingPermissions(rows)
			if got.granted != tt.wantCount || got.total != tt.wantTotal || got.allGranted() != tt.wantAll || got.label() != tt.wantLabel {
				t.Fatalf("summary = %+v, all=%v, label=%q; want %d/%d, all=%v, label=%q", got, got.allGranted(), got.label(), tt.wantCount, tt.wantTotal, tt.wantAll, tt.wantLabel)
			}
		})
	}
}

func TestOnboardingPermissionSummaryControlsTheExistingGuideAction(t *testing.T) {
	tests := []struct {
		name           string
		accesses       []permissionGuideAccess
		wantSummary    string
		wantGrant      bool
		wantEmptyState bool
	}{
		{name: "all granted", accesses: []permissionGuideAccess{permissionGuideGranted, permissionGuideGranted}, wantSummary: "全部已授权", wantGrant: false},
		{name: "partial unknown", accesses: []permissionGuideAccess{permissionGuideGranted, permissionGuideUnknown}, wantSummary: "已授权 1/2", wantGrant: true},
		{name: "empty", wantEmptyState: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &shell{settingsState: settingsState{navigationSymbols: make(map[symbolKey]*ui.Bitmap)}}
			s.onboarding.step = onboardingStepPermissions
			for i, access := range tt.accesses {
				id := []permissionGuideID{permissionGuideInput, permissionGuidePostEvent}[i]
				row := permissionGuideRowFor(id)
				row.access = access
				s.onboarding.permissionSnapshot.rows = append(s.onboarding.permissionSnapshot.rows, row)
			}
			primeOnboardingTestSymbols(s, s.onboarding.permissionSnapshot.rows)
			v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
			v.SetDark(false)
			if tt.wantEmptyState {
				if _, found := v.Find("当前无需额外权限"); !found {
					t.Fatal("empty permissions lost their existing empty-state message")
				}
			} else if tt.wantSummary != "" {
				if _, found := v.Find(tt.wantSummary); !found {
					t.Fatalf("missing non-success summary %q", tt.wantSummary)
				}
			}
			_, grantFound := v.Find("授权…")
			if grantFound != tt.wantGrant {
				t.Fatalf("global guide action present=%v, want %v", grantFound, tt.wantGrant)
			}
			_, nextFound := v.Find("继续")
			if !nextFound {
				t.Fatal("permission presentation lost the explicit next action")
			}
		})
	}
}

func primeOnboardingTestSymbols(s *shell, rows []permissionGuideRow) {
	if s.navigationSymbols == nil {
		s.navigationSymbols = make(map[symbolKey]*ui.Bitmap)
	}
	for _, dark := range []bool{false, true} {
		theme := appAppearance(dark, s.preferencesState.value.TextSize).theme
		s.navigationSymbols[symbolKey{name: "waveform", dark: dark, size: settingsIconSize}] = nil
		s.navigationSymbols[symbolKey{name: "apple.logo", dark: dark, size: settingsIconSize}] = nil
		s.navigationSymbols[symbolKey{name: "app", dark: dark, size: settingsIconSize}] = nil
		s.navigationSymbols[symbolKey{name: "arrow.left", dark: dark, size: settingsIconSize, tint: theme.Text}] = nil
		s.navigationSymbols[symbolKey{name: "arrow.right", dark: dark, size: settingsIconSize, tint: theme.Background}] = nil
		for _, row := range rows {
			s.navigationSymbols[symbolKey{name: row.icon, dark: dark, size: 20}] = nil
		}
	}
}

func TestOnboardingPermissionProgressKeepsTheCardAndNavigationStable(t *testing.T) {
	for _, dark := range []bool{false, true} {
		s := &shell{settingsState: settingsState{navigationSymbols: make(map[symbolKey]*ui.Bitmap)}}
		s.onboarding.step = onboardingStepPermissions
		for _, id := range []permissionGuideID{permissionGuideInput, permissionGuidePostEvent} {
			row := permissionGuideRowFor(id)
			row.access = permissionGuideNotDetermined
			s.onboarding.permissionSnapshot.rows = append(s.onboarding.permissionSnapshot.rows, row)
		}
		primeOnboardingTestSymbols(s, s.onboarding.permissionSnapshot.rows)
		// Optional evidence uses a bitmap supplied by the caller. Native API
		// calls stay outside this renderer and its missing event loop.
		if path := os.Getenv("MIMAC_ONBOARDING_PERMISSION_ICON"); path != "" {
			data, err := os.ReadFile(path)
			testutil.NoError(t, err)
			icon, err := ui.DecodeBitmap(data)
			testutil.NoError(t, err)
			s.onboarding.permissionIcon = icon
		}
		foreground := ui.Hex("#008a22")
		s.grantedStyles = [2]permissionGuideGrantedStyle{{color: foreground, fill: foreground.Alpha(.08)}, {color: foreground, fill: foreground.Alpha(.08)}}
		v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
		v.SetDark(dark)
		card, ok := v.Find("系统权限摘要")
		if !ok {
			t.Fatal("permission card missing")
		}
		next, ok := v.Find("继续")
		if !ok {
			t.Fatal("continue action missing")
		}
		for granted := 0; granted <= 2; granted++ {
			if granted > 0 {
				s.onboarding.permissionSnapshot.rows[granted-1].access = permissionGuideGranted
			}
			v.Frame()
			if r, ok := v.Find("系统权限摘要"); !ok || r != card {
				t.Fatalf("permission progress moved the card: %v -> %v", card, r)
			}
			if r, ok := v.Find("继续"); !ok || r != next {
				t.Fatalf("permission progress moved navigation: %v -> %v", next, r)
			}
			_, grant := v.Find("授权…")
			_, done := v.Find("已授权")
			if grant != (granted < 2) || done != (granted == 2) {
				t.Fatalf("grant action / completion feedback mismatch at %d: %v %v", granted, grant, done)
			}
			if granted == 2 {
				if _, found := v.Find("全部已授权"); !found {
					t.Fatal("all-granted summary missing")
				}
			}
			if out := os.Getenv("MIMAC_ONBOARDING_UI_EVIDENCE"); out != "" {
				testutil.NoError(t, os.MkdirAll(out, 0700))
				path := filepath.Join(out, fmt.Sprintf("permission-progress-dark%t-granted%d.png", dark, granted))
				f, err := os.Create(path)
				testutil.NoError(t, err)
				if err := png.Encode(f, v.Image()); err != nil {
					f.Close()
					t.Fatal(err)
				}
				testutil.NoError(t, f.Close())
			}
		}
	}
}
