package main

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/dotscope"
)

func TestVoiceDotShortPressHidesWithoutAnotherPaint(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			phase bridge.Phase
			hold  time.Duration
			paint bool
		}{
			{"before first paint", bridge.PhasePreparing, 10 * time.Millisecond, false},
			{"preparing", bridge.PhasePreparing, 50 * time.Millisecond, true},
			{"capturing", bridge.PhaseCapturing, 150 * time.Millisecond, true},
			{"draining", bridge.PhaseDraining, 300 * time.Millisecond, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				v := testDotView(t)
				token := voiceInterimTestToken(t, 1)
				synctest.Test(t, func(t *testing.T) {
					onMain := make(chan func(), 1)
					v.runOnMain = func(fn func()) { onMain <- fn }
					now := time.Now()
					v.selectToken(token, now)
					v.sessionVisible = true
					if tc.paint {
						frame := voiceOverlayFrame{Token: token, Visible: true, Phase: tc.phase}
						for elapsed := time.Duration(0); elapsed < tc.hold; elapsed += voiceDotPeriod {
							v.advance(now.Add(elapsed), frame, reduce)
						}
					}
					time.Sleep(tc.hold)
					if err := v.Hide(); err != nil {
						t.Fatal(err)
					}
					if !tc.paint && v.visible {
						t.Error("unpainted panel stayed visible after Hide")
					}
					// An occluded or suspended overlay might not receive the requested frame.
					time.Sleep(time.Second)
					synctest.Wait()
					select {
					case hide := <-onMain:
						hide()
					default:
					}
					if v.visible {
						t.Fatal("panel kept ownership despite session end and no subsequent paints")
					}
				})
			})
		}
	}
}

func TestVoiceOverlayRootHasNoOpaqueBackdrop(t *testing.T) {
	for _, dark := range []bool{false, true} {
		ordinary := ui.NewTester(func(c *ui.Context) {}, voiceOverlaySlot, voiceOverlaySlot)
		ordinary.SetDark(dark)
		if ordinary.Image().RGBAAt(80, 40).A == 0 {
			t.Fatal("control must paint the ordinary theme background")
		}
		overlay := &mygoVoiceOverlay{}
		view := ui.NewTester(overlay.draw, voiceOverlaySlot, voiceOverlaySlot)
		view.SetDark(dark)
		pixels := view.Image()
		for y := 0; y < voiceOverlaySlot; y++ {
			for x := 0; x < voiceOverlaySlot; x++ {
				if pixels.RGBAAt(x, y).A != 0 {
					t.Fatalf("dark=%v backdrop (%d,%d) is opaque", dark, x, y)
				}
			}
		}
		if len(view.Texts()) != 0 {
			t.Fatal("overlay must not add an explanatory caption")
		}
	}
}

func TestVoiceOverlayUsesPassivePanelOptions(t *testing.T) {
	options := voiceHUDPanel("test", voiceOverlaySlot, voiceOverlayHeight, ui.View(func(*ui.Context) {}))
	if !options.Panel || !options.PanelPointerOnly || !options.IgnoreMouseEvents || !options.Hidden {
		t.Fatalf("HUD must start hidden, nonactivating, and click-through: %+v", options)
	}
}

func TestVoiceOverlayMeterClockFollowsVisibilityAndMotion(t *testing.T) {
	for _, phase := range []bridge.Phase{bridge.PhasePreparing, bridge.PhaseCapturing, bridge.PhaseDraining} {
		frame := voiceOverlayFrame{Visible: true, Phase: phase}
		frame.Input.IsRecording = phase == bridge.PhaseCapturing
		normal, reduced := voiceSphereFrameInterval(frame, false), voiceSphereFrameInterval(frame, true)
		if frame.Input.IsRecording {
			if normal <= 0 || reduced <= normal {
				t.Fatalf("capturing frame intervals = %v / %v", normal, reduced)
			}
		} else if normal != 0 || reduced != 0 {
			t.Fatalf("static frame intervals = %v / %v", normal, reduced)
		}
		frame.Visible = false
		if got := voiceSphereFrameInterval(frame, false); got != 0 {
			t.Fatalf("hidden frame interval = %v", got)
		}
	}
}

func TestVoiceDotStopsSchedulingInWaitAndAfterExit(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		for _, phase := range []bridge.Phase{bridge.PhasePreparing, bridge.PhaseDraining} {
			v := testDotView(t)
			renderer, err := dotscope.NewRenderer()
			if err != nil {
				t.Fatal(err)
			}
			v.renderer = renderer
			frame := voiceOverlayFrame{Visible: true, Phase: phase, Token: voiceInterimTestToken(t, 1)}
			reads := 0
			v.read = func() voiceOverlayFrame { reads++; return frame }
			window := ui.NewTesterWith(v.draw, 12, 12, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduce}})
			window.Advance(2 * time.Second)
			pose := v.model.Snapshot().Pose
			if !v.visible || pose.Opacity < 0.998 || pose.Clock != 0 {
				t.Fatalf("phase=%v reduce=%t did not settle at a visible static pose: %+v", phase, reduce, pose)
			}
			settled := reads
			window.Advance(time.Second)
			if reads != settled {
				t.Fatalf("phase=%v reduce=%t scheduled %d extra frames at rest", phase, reduce, reads-settled)
			}
			frame.Phase = bridge.PhaseCapturing
			if phase == bridge.PhaseDraining {
				frame.Token = voiceInterimTestToken(t, 2)
			}
			window.Frame()
			window.Advance(150 * time.Millisecond)
			if got := v.model.Snapshot().Pose.Clock; (got == 0) != reduce || reads <= settled+1 {
				t.Fatalf("capture did not restart with reduce=%t, clock=%v, reads=%d", reduce, got, reads-settled)
			}
			frame.Visible = false
			window.Frame() // The explicit session-end wake in the native view.
			window.Advance(2 * time.Second)
			if v.visible {
				t.Fatal("session end did not retire the panel")
			}
			retired := reads
			window.Advance(time.Second)
			if reads != retired {
				t.Fatalf("hidden HUD scheduled %d extra frames", reads-retired)
			}
		}
	}
}
