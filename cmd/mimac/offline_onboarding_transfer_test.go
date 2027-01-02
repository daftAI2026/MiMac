// [INPUT] MyGo first-use model choices and an isolated transfer queue.
// [OUTPUT] Visible sizes, exact requests, and retry after a partial install.
// [POS] No devices, network, or native windows.
package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestOnboardingMLXConfirmedTransfers(t *testing.T) {
	for _, tc := range []string{"leave", "reuse", "vad-only", "cancel-after-vad", "fail-after-vad", "fail-vad"} {
		t.Run(tc, func(t *testing.T) {
			s, tool, _ := onboardingTransferFixture(t)
			s.currentVoiceTool = "prior"
			s.modelTransfers = nil
			s.onboarding.voice = onboardingVoiceState{}
			tool.active = false
			v, m := variantFixture()
			if tc == "vad-only" {
				v.model.MLX.VAD.Verified = true
			}
			if tc == "reuse" {
				v.model.MLX.Main.Verified = true
				v.model.MLX.BackendReady = true
				m.Ready = true
			}
			other := v
			other.model.ID = setupLargeModel
			tool.offline = offlineVariants{m.ID: v, setupLargeModel: other}
			tool.snapshot.Models = []voicetools.ModelChoice{m}
			primeOnboardingTestSymbols(s, nil)
			s.voiceToolIcons = map[string]*voiceToolIcon{localASRToolID: {}}
			queue := make(chan func(), 16)
			seen := make(chan localasr.MLXAssetKind, 8)
			s.offlineTransfers = mlxTransferIO{
				dispatch: func(f func()) { queue <- f },
				fetch: func(ctx context.Context, root, id string, k localasr.MLXAssetKind, report func(localasr.DownloadProgress)) error {
					if id != m.ID || root != tool.snapshot.SettingsPath {
						t.Error("unexpected target")
					}
					seen <- k
					if k == localasr.MLXAssetVAD && tc != "fail-vad" {
						return nil
					}
					if tc == "cancel-after-vad" {
						return context.Canceled
					}
					return errors.New("interrupted")
				},
			}
			view := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
			view.SetPreferences(ui.Preferences{ReduceMotion: true})
			view.Frame()
			if s.modelTransfers != nil || len(seen) != 0 {
				t.Fatal("downloaded before confirmation")
			}
			if tc == "reuse" {
				if _, ok := view.Find("使用" + m.Name); !ok || !view.HasText("已就绪 · MLX") {
					t.Fatal("installed model not offered")
				}
				if _, ok := view.Find("下载" + m.Name); ok {
					t.Fatal("offered duplicate download")
				}
			} else {
				text := "MLX + VAD · 714.0 MB"
				if tc == "vad-only" {
					text = "MLX · 712.8 MB"
				}
				if !view.HasText(text) {
					t.Fatalf("missing %q", text)
				}
			}
			if tc == "leave" || tc == "reuse" {
				s.leaveOnboardingVoiceStep()
				if len(seen) != 0 || len(s.modelTransfers) != 0 || s.currentVoiceTool != "prior" {
					t.Fatal("implicit transfer or activation")
				}
				return
			}
			click := func(action string) []localasr.MLXAssetKind {
				t.Helper()
				testutil.NoError(t, view.Click(action+m.Name))
				timeout := time.After(2 * time.Second)
				for s.onboarding.voice.intent != nil {
					select {
					case f := <-queue:
						f()
					case <-timeout:
						t.Fatal("transfer never settled")
					}
				}
				view.Frame()
				var got []localasr.MLXAssetKind
				for len(seen) > 0 {
					got = append(got, <-seen)
				}
				if s.currentVoiceTool != "prior" || tool.active {
					t.Fatal("incomplete transfer selected a model")
				}
				return got
			}
			main, vad := localasr.MLXAssetMain, localasr.MLXAssetVAD
			want := []localasr.MLXAssetKind{vad, main}
			if tc == "vad-only" {
				want = []localasr.MLXAssetKind{main}
			}
			if tc == "fail-vad" {
				want = []localasr.MLXAssetKind{vad}
			}
			if got := click("下载"); !slices.Equal(got, want) {
				t.Fatalf("requested %v, want %v", got, want)
			}
			if tc == "fail-vad" {
				if tool.variant(m.ID).model.MLX.VAD.Verified {
					t.Fatal("failed VAD marked ready")
				}
				return
			}
			if tc == "vad-only" {
				return
			}
			if !tool.variant(setupLargeModel).model.MLX.VAD.Verified || !view.HasText("MLX · 712.8 MB") {
				t.Error("shared VAD was verified before interruption but still included in the download")
			}
			action := "重试"
			if tc == "cancel-after-vad" {
				action = "下载"
			}
			if got := click(action); !slices.Equal(got, []localasr.MLXAssetKind{main}) {
				t.Fatalf("retried %v, want main only", got)
			}
		})
	}
}

func TestOfflineSharedVADRejectsRetiredJobs(t *testing.T) {
	s, tool, job := onboardingTransferFixture(t)
	v, m := variantFixture()
	tool.offline = offlineVariants{m.ID: v}
	s.acceptSharedVAD(tool, m.ID, &modelTransfer{})
	if tool.variant(m.ID).model.MLX.VAD.Verified {
		t.Fatal("stale job changed inventory")
	}
	s.closing = true
	s.acceptSharedVAD(tool, m.ID, job)
	if tool.variant(m.ID).model.MLX.VAD.Verified {
		t.Fatal("late update on closing host")
	}
}

func TestOfflineInitialInspectionDoesNotClaimMissingGGUF(t *testing.T) {
	_, m := variantFixture()
	tool := &voiceTool{id: localASRToolID, busy: true}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	v := ui.NewTester(func(c *ui.Context) { s.localASRModelCard(c, a, tool, m) }, 385, 140)
	v.Frame()
	if v.HasText("未安装") || !v.HasText("正在检查本机模型") {
		t.Fatal("catalog announced a missing format before discovery completed")
	}
	if b, ok := v.AccessByRole(ui.RoleButton, "下载"+m.Name); ok && !b.Disabled {
		t.Fatal("download enabled during inspection")
	}
}
