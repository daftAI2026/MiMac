package main

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

// Exercise the actual first-use view with isolated installation snapshots.
// No application discovery, installation or configuration writes are performed.
func TestOnboardingVoiceFrontRowsFollowInstalledInputMethods(t *testing.T) {
	original := mygo.App.Name()
	mygo.App.SetName("MiMac")
	t.Cleanup(func() { mygo.App.SetName(original) })
	for _, sample := range []struct {
		name                string
		doubao, hex, wetype voicetools.State
	}{
		{"all-optional-missing", voicetools.NotFound, voicetools.NotFound, voicetools.NotFound},
		{"hex-installed", voicetools.NotFound, voicetools.Ready, voicetools.NotFound},
		{"wetype", voicetools.NotFound, voicetools.NotFound, voicetools.Ready},
		{"doubao", voicetools.Ready, voicetools.NotFound, voicetools.NotFound},
		{"hex-missing", voicetools.Ready, voicetools.NotFound, voicetools.Ready},
	} {
		for _, dark := range []bool{false, true} {
			for _, size := range [][2]int{{900, 660}, {1304, 840}} {
				t.Run(fmt.Sprintf("%s/dark%t/%d", sample.name, dark, size[0]), func(t *testing.T) {
					s := &shell{settingsState: settingsState{navigationSymbols: make(map[symbolKey]*ui.Bitmap), voiceToolIcons: make(map[string]*voiceToolIcon)}}
					s.onboarding.step = onboardingStepVoice
					s.onboarding.toolLocations = map[string]voicetools.State{"voice-doubao": sample.doubao, hexStreamToolID: sample.hex, "voice-wetype": sample.wetype}
					s.tools = builtInVoiceTools()
					for _, tool := range s.tools {
						if tool.id == openAISpeechToolID || tool.id == localASRToolID {
							tool.active = true
						}
						cached := &voiceToolIcon{}
						if len(tool.fallbackIconPNG) > 0 {
							var err error
							cached.bitmap, err = ui.DecodeBitmap(tool.fallbackIconPNG)
							testutil.NoError(t, err)
						}
						s.voiceToolIcons[tool.id] = cached
						if state, found := s.onboarding.toolLocations[tool.id]; found && onboardingVoiceToolVisible(tool) {
							status, selectable, got := s.onboardingVoiceToolStatus(tool)
							if got != state || selectable != (state == voicetools.Ready) {
								t.Fatalf("%s installation projection = %s, selectable=%v", tool.id, got, selectable)
							}
							if state == voicetools.NotFound && status != "未安装" {
								t.Fatalf("missing tool lost its message: %s", status)
							}
						}
					}
					primeOnboardingTestSymbols(s, nil)
					if dir := os.Getenv("MIMAC_ONBOARDING_SYMBOLS"); dir != "" {
						for _, d := range []bool{false, true} {
							a := appAppearance(d, 0)
							suffix := "light"
							if d {
								suffix = "dark"
							}
							for _, name := range []string{"apple.logo", "app", "arrow.left", "arrow.right"} {
								raw, err := os.ReadFile(filepath.Join(dir, name+"-"+suffix+".png"))
								testutil.NoError(t, err)
								bitmap, err := ui.DecodeBitmap(raw)
								testutil.NoError(t, err)
								key := symbolKey{name: name, dark: d, size: settingsIconSize}
								if name == "arrow.left" {
									key.tint = a.theme.Text
								}
								if name == "arrow.right" {
									key.tint = a.theme.Background
								}
								s.navigationSymbols[key] = bitmap
							}
						}
					}
					v := ui.NewTester(s.onboardingView, size[0], size[1])
					v.SetScale(2)
					v.SetDark(dark)
					v.Frame()
					next, ok := v.Find("继续")
					if !ok {
						t.Fatal("continue action missing")
					}
					slot := "Qwen3-ASR 1.7B"
					switch {
					case sample.doubao == voicetools.Ready && sample.wetype == voicetools.Ready:
						slot = "已安装的输入法"
					case sample.doubao == voicetools.Ready:
						slot = "豆包输入法"
					case sample.wetype == voicetools.Ready:
						slot = "微信输入法"
					}
					for _, name := range []string{slot, "Qwen3-ASR 0.6B", "云端语音服务", "更多语音工具…"} {
						r, found := v.Find(name)
						if !found || r.Y+r.H > next.Y {
							t.Fatalf("tool missing or clipped above Continue: %s %v, continue=%v", name, r, next)
						}
					}
					for _, name := range []string{"Apple 语音识别", "下载安装…", "Paraformer 中文", "Qwen3-ASR 1.7B", "微信输入法", "豆包输入法", s.voiceToolByID(hexStreamToolID).name} {
						if _, present := v.Find(name); name != slot && present {
							t.Errorf("unexpected first-screen option %q", name)
						}
					}
					if _, ok := v.Find("已选用"); ok {
						t.Fatal("a missing or inactive tool was shown as selected")
					}
					if out := os.Getenv("MIMAC_ONBOARDING_UI_EVIDENCE"); out != "" {
						testutil.NoError(t, os.MkdirAll(out, 0700))
						theme := "light"
						if dark {
							theme = "dark"
						}
						file := filepath.Join(out, fmt.Sprintf("voice-tools-%s-%s-%d.png", sample.name, theme, size[0]))
						f, err := os.Create(file)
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
}
