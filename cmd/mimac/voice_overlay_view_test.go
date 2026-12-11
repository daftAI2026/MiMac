package main

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/dotscope"
)

type dotWindowProbe struct {
	voiceDotWindow
	opacity, shownOpacity float64
	afterPaint            func()
}

func (w *dotWindowProbe) SetOpacity(opacity float64) { w.opacity = opacity }
func (w *dotWindowProbe) ShowInactive()              { w.shownOpacity = w.opacity }
func (w *dotWindowProbe) Update(fn func())           { w.afterPaint = fn }
func (w *dotWindowProbe) Hide()                      {}

func TestVoiceDotOrdersInTransparentUntilFirstPaint(t *testing.T) {
	window := &dotWindowProbe{opacity: 1}
	view := &voiceDotView{window: window, sessionVisible: true}
	view.showPanel()
	if window.shownOpacity != 0 {
		t.Fatalf("panel ordered in with opacity %.1f before a frame was drawn", window.shownOpacity)
	}
	view.revealAfterPaint()
	if window.afterPaint == nil || window.opacity != 0 {
		t.Fatal("panel did not wait for the draw callback to return")
	}
	window.afterPaint()
	if window.opacity != 1 {
		t.Fatal("panel stayed transparent after its current frame drew")
	}

	view.hidePanel()
	view.sessionVisible = true
	view.showPanel()
	view.revealAfterPaint()
	stale := window.afterPaint
	view.hidePanel()
	view.sessionVisible = true
	view.showPanel()
	stale()
	if window.opacity != 0 {
		t.Fatal("a queued reveal exposed a later appearance before its paint")
	}
}

func TestVoiceDotShortPressHidesWithoutAnotherPaint(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		for _, tc := range []struct {
			name           string
			phase          bridge.Phase
			hold           time.Duration
			paint          bool
			settled        bool
			drainOnRelease bool
		}{
			{"before first paint", bridge.PhasePreparing, 10 * time.Millisecond, false, false, false},
			{"preparing", bridge.PhasePreparing, 50 * time.Millisecond, true, false, false},
			{"capturing", bridge.PhaseCapturing, 150 * time.Millisecond, true, false, false},
			{"external IME ends in drain", bridge.PhaseCapturing, 200 * time.Millisecond, true, false, true},
			{"static wait has stopped", bridge.PhasePreparing, time.Second, true, true, false},
		} {
			t.Run(tc.name+"/reduce="+strconv.FormatBool(reduce), func(t *testing.T) {
				v := testDotView(t)
				token := voiceInterimTestToken(t, 1)
				synctest.Test(t, func(t *testing.T) {
					onMain := make(chan func(), 1)
					v.runOnMain = func(fn func()) { onMain <- fn }
					now := time.Now()
					frame := voiceOverlayFrame{Token: token, Visible: true, Phase: tc.phase}
					v.project(frame, now, reduce)
					if !v.started || (frame.Phase == bridge.PhaseDraining) != v.submitted {
						t.Fatal("presentation edge did not reach the model before paint")
					}
					if tc.paint {
						for elapsed := time.Duration(0); elapsed < tc.hold; elapsed += voiceDotPeriod {
							v.advance(now.Add(elapsed), frame, reduce)
						}
					}
					if tc.settled && v.needsFrame(frame, v.model.Snapshot().Pose) {
						t.Fatal("fixture did not reach the static waiting pose")
					}
					time.Sleep(tc.hold)
					if tc.drainOnRelease {
						frame.Phase = bridge.PhaseDraining
						v.project(frame, time.Now(), reduce)
						if !v.submitted {
							t.Fatal("drain did not submit before paint")
						}
					}
					if err := v.Hide(); err != nil {
						t.Fatal(err)
					}
					if !tc.paint && v.visible {
						t.Error("unpainted panel stayed visible after Hide")
					}
					if tc.paint && !v.visible {
						t.Error("painted neutral exit skipped the model's fade")
					}
					if tc.paint && !v.ended {
						t.Error("Hide did not deliver cancellation before paint")
					}
					for range 45 {
						time.Sleep(2 * voiceDotPeriod)
						synctest.Wait()
						select {
						case tick := <-onMain:
							tick()
						default:
						}
						if !v.visible {
							break
						}
					}
					pose := v.model.Snapshot().Pose
					if v.visible || v.exitTimer != nil || pose.Opacity >= 0.002 || pose.Done != 0 || pose.Fail != 0 {
						t.Fatalf("neutral exit did not settle without a paint: visible=%v pose=%+v", v.visible, pose)
					}
				})
			})
		}
	}
}

func TestVoiceDotNewPressSupersedesQueuedExit(t *testing.T) {
	v := testDotView(t)
	a, b := voiceInterimTestToken(t, 1), voiceInterimTestToken(t, 2)
	synctest.Test(t, func(t *testing.T) {
		onMain := make(chan func(), 1)
		v.runOnMain = func(fn func()) { onMain <- fn }
		first := voiceOverlayFrame{Visible: true, Token: a, Phase: bridge.PhaseCapturing}
		v.project(first, time.Now(), false)
		v.advance(time.Now(), first, false)
		time.Sleep(10 * time.Millisecond)
		if err := v.Hide(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		var stale func()
		select {
		case stale = <-onMain:
		default:
			t.Fatal("first exit did not wake independently of paint")
		}
		second := voiceOverlayFrame{Visible: true, Token: b, Phase: bridge.PhaseCapturing}
		v.project(second, time.Now(), false)
		v.advance(time.Now(), second, false)
		before := v.model.Snapshot().Pose
		stale()
		if !v.visible || v.ended || v.token != b || v.model.Snapshot().Pose != before {
			t.Fatal("a queued exit changed the next press")
		}
	})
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

func TestVoiceDotStopsSchedulingInWaitAndWakesForCapture(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		for _, phase := range []bridge.Phase{bridge.PhasePreparing, bridge.PhaseDraining} {
			if phase == bridge.PhaseDraining && !reduce {
				continue
			}
			v := testDotView(t)
			renderer, err := dotscope.NewRenderer()
			if err != nil {
				t.Fatal(err)
			}
			v.renderer = renderer
			frame := voiceOverlayFrame{Visible: true, Phase: phase, Token: voiceInterimTestToken(t, 1)}
			reads := 0
			v.read = func() voiceOverlayFrame { reads++; return frame }
			v.project(frame, time.Now(), reduce)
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
			v.project(frame, time.Now(), reduce)
			window.Frame()
			window.Advance(150 * time.Millisecond)
			if got := v.model.Snapshot().Pose.Clock; (got == 0) != reduce || reads <= settled+1 {
				t.Fatalf("capture did not restart with reduce=%t, clock=%v, reads=%d", reduce, got, reads-settled)
			}
		}
	}
}

func TestVoiceDotDirectDrainAnimatesAtNormalMotion(t *testing.T) {
	v := testDotView(t)
	now := time.Now()
	frame := voiceOverlayFrame{Visible: true, Token: voiceInterimTestToken(t, 1), Phase: bridge.PhaseDraining}
	v.project(frame, now, false)
	for i := range 36 {
		v.advance(now.Add(time.Duration(i)*voiceDotPeriod), frame, false)
	}
	pose := v.model.Snapshot().Pose
	if !v.submitted || pose.Clock < 0.4 || !v.needsFrame(frame, pose) {
		t.Fatalf("live direct processing stopped: submitted=%t pose=%+v", v.submitted, pose)
	}
}
