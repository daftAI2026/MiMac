package main

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/voicetools"
)

func TestOnboardingDiscoveryStateControlsArtworkAndSelection(t *testing.T) {
	for _, state := range []voicetools.State{
		voicetools.Ready, voicetools.NotFound, voicetools.NotRunning,
		voicetools.ConfigMissing, voicetools.Unsupported, voicetools.ReadError, voicetools.Ambiguous,
	} {
		for _, failed := range []bool{false, true} {
			t.Run(string(state)+"/error="+map[bool]string{false: "no", true: "yes"}[failed], func(t *testing.T) {
				const id = "fixture"
				tool := &voiceTool{id: id}
				previous := &voiceToolIcon{path: "/verified/old.app", version: "old"}
				s := &shell{settingsState: settingsState{voiceToolIcons: map[string]*voiceToolIcon{id: previous}}}
				s.onboarding.toolLocations = make(map[string]voicetools.State)
				s.onboarding.toolLocationErrors = make(map[string]bool)
				calls := 0
				load := func(string, []byte) *ui.Bitmap { calls++; return nil }
				bundle := voicetools.Bundle{Path: "/verified/new.app", Version: "2"}
				var err error
				if failed {
					err = errors.New("discovery failed")
				}
				s.applyOnboardingVoiceLocation(tool, bundle, state, err, load)

				wantPath, wantVersion, wantLoads := previous.path, previous.version, 0
				if !failed {
					switch state {
					case voicetools.Ready:
						wantPath, wantVersion, wantLoads = bundle.Path, bundle.Version, 1
					case voicetools.NotFound:
						wantPath, wantVersion, wantLoads = "", "", 1
					}
				}
				icon := s.voiceToolIcons[id]
				if icon.path != wantPath || icon.version != wantVersion || calls != wantLoads {
					t.Fatalf("state=%s failed=%t icon=(%q,%q) loads=%d, want (%q,%q) loads=%d", state, failed, icon.path, icon.version, calls, wantPath, wantVersion, wantLoads)
				}
				status, canSelect, gotState := s.onboardingVoiceToolStatus(tool)
				if gotState != state || canSelect != (state == voicetools.Ready && !failed) || status == "" || s.onboarding.toolLocationErrors[id] != failed {
					t.Fatalf("state=%s failed=%t status=%q selectable=%t returned=%s error=%t", state, failed, status, canSelect, gotState, s.onboarding.toolLocationErrors[id])
				}
			})
		}
	}
}

func TestSettingsActionValueRowExpandsLongLabels(t *testing.T) {
	short, long := "动作", "切换识别模式并将最终文本插入当前编辑框"
	for textSize := 0; textSize < 3; textSize++ {
		a := appAppearance(false, textSize)
		labelBounds := func(label string) (ui.Rect, ui.Rect) {
			view := ui.NewTester(func(c *ui.Context) {
				settingsValueRow(c, &a.theme, a.fonts.body, label, "快捷键尚未设置")
			}, 560, int(settingsRowHeight+8))
			labelRect, ok := view.Find(label)
			if !ok {
				t.Fatalf("label %q not rendered", label)
			}
			valueRect, ok := view.Find("快捷键尚未设置")
			if !ok {
				t.Fatal("value not rendered")
			}
			return labelRect, valueRect
		}
		shortRect, shortValue := labelBounds(short)
		longRect, longValue := labelBounds(long)
		if shortRect.W < labelColumnWidth || longRect.W <= shortRect.W || longRect.X+longRect.W > longValue.X || longValue.X+longValue.W > 560 || shortValue.X+shortValue.W > 560 {
			t.Fatalf("text size %d: short=%+v/%+v long=%+v/%+v", textSize, shortRect, shortValue, longRect, longValue)
		}
	}
}
