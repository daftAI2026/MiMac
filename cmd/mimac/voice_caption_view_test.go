package main

import (
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/dotscope"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/testutil/dotfixture"
)

type fakeVoiceCaption struct {
	updates             []voiceCaptionUpdate
	hides               int
	closes              int
	updateErr, closeErr error
}

type voiceCaptionUpdate struct {
	stable, tentative string
	bounds            mygo.Rectangle
	opacity           float64
}

func (v *fakeVoiceCaption) Update(stable, tentative string, bounds mygo.Rectangle, opacity float64) error {
	v.updates = append(v.updates, voiceCaptionUpdate{stable, tentative, bounds, opacity})
	return v.updateErr
}
func (v *fakeVoiceCaption) Hide() error  { v.hides++; return nil }
func (v *fakeVoiceCaption) Close() error { v.closes++; return v.closeErr }

func TestVoiceCaptionTopAndBottomPlacementKeepsSafeInsetsAndGaps(t *testing.T) {
	screen := mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	workArea := mygo.Rectangle{X: 0, Y: 30, Width: 1440, Height: 840}
	topDot, _ := voiceDotHUDBounds(screen, workArea, false)
	bottomDot, _ := voiceDotHUDBounds(screen, workArea, true)
	if topDot.Y != workArea.Y || bottomDot.Y != workArea.Y+workArea.Height-voiceDotHeight {
		t.Fatalf("top/bottom HUD bounds = %+v / %+v", topDot, bottomDot)
	}
	plateBounds := func(dot mygo.Rectangle, bottom bool) mygo.Rectangle {
		return mygo.Rectangle{
			X: dot.X + (dot.Width-112)/2, Y: dot.Y + voiceDotPlateTopOffset(bottom),
			Width: 112, Height: int(dotscope.PlateHeight),
		}
	}
	topPlate, bottomPlate := plateBounds(topDot, false), plateBounds(bottomDot, true)
	if topPlate.Y != workArea.Y+voiceDotGap || topPlate.Y+topPlate.Height != workArea.Y+voiceDotGap+int(dotscope.PlateHeight) ||
		bottomPlate.Y+bottomPlate.Height != workArea.Y+workArea.Height-voiceDotBottomGap ||
		bottomDot.Y < workArea.Y || bottomDot.Y+bottomDot.Height > workArea.Y+workArea.Height {
		t.Fatalf("visible plates = %+v / %+v", topPlate, bottomPlate)
	}

	got := voiceCaptionBoundsForHUD(
		topDot, screen, false,
	)
	want := mygo.Rectangle{X: 440, Y: 62, Width: 560, Height: 44}
	if got != want {
		t.Fatalf("caption bounds = %+v, want %+v", got, want)
	}
	pill := mygo.Rectangle{X: got.X + 4, Y: got.Y + (voiceCaptionHeight-voiceCaptionPillHeight)/2,
		Width: got.Width - 8, Height: voiceCaptionPillHeight}
	if pill.Y < topPlate.Y+topPlate.Height || pill.Y-(topPlate.Y+topPlate.Height) != voiceCaptionGap {
		t.Fatalf("top caption overlaps or misses the upstream gap: plate=%+v pill=%+v", topPlate, pill)
	}

	bottomCaption := voiceCaptionBoundsForHUD(bottomDot, screen, true)
	bottomPill := mygo.Rectangle{X: bottomCaption.X + 4,
		Y:     bottomCaption.Y + (voiceCaptionHeight-voiceCaptionPillHeight)/2,
		Width: bottomCaption.Width - 8, Height: voiceCaptionPillHeight}
	if bottomPill.Y+bottomPill.Height > bottomPlate.Y || bottomPlate.Y-(bottomPill.Y+bottomPill.Height) != voiceCaptionGap {
		t.Fatalf("bottom caption overlaps or misses the upstream gap: plate=%+v pill=%+v", bottomPlate, bottomPill)
	}
	if got := voiceCaptionBoundsForHUD(topDot, mygo.Rectangle{X: 0, Y: 0, Width: 500, Height: 800}, false); got.Width != 476 || got.X != 12 {
		t.Fatalf("narrow-display caption bounds = %+v", got)
	}
}

func TestDotDimensionsSizePanelAndKeepCaptionGapWithoutClippingAtBothEdges(t *testing.T) {
	screen := mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	workArea := mygo.Rectangle{X: 0, Y: 30, Width: 1440, Height: 840}
	candidates := []voiceDotDimensions{
		{RecordingWidth: 40, ProcessingWidth: 26, Height: 14},
		{RecordingWidth: 95, ProcessingWidth: 65, Height: 22},
		{RecordingWidth: 112, ProcessingWidth: 76, Height: 26},
		{RecordingWidth: 129, ProcessingWidth: 87, Height: 30},
		{RecordingWidth: 280, ProcessingWidth: 76, Height: 26},
		{RecordingWidth: 76, ProcessingWidth: 280, Height: 32},
		{RecordingWidth: 280, ProcessingWidth: 280, Height: 40},
	}
	for _, dims := range candidates {
		maxPlateW := max(dims.RecordingWidth, max(dims.ProcessingWidth, dims.Height))
		panelW, panelH := voiceDotPanelSize(dims)
		if panelW < maxPlateW+2*voiceDotHorizontalMargin || panelH < dims.Height+voiceDotVerticalMargin {
			t.Fatalf("dims %+v panel %dx%d leaves insufficient non-clipping room", dims, panelW, panelH)
		}
		for _, atBottom := range []bool{false, true} {
			dot, _ := voiceDotHUDBoundsForDimensions(screen, workArea, atBottom, dims)
			if dot.Width != panelW || dot.Height != panelH {
				t.Fatalf("dims %+v hud bounds = %+v, want size %dx%d", dims, dot, panelW, panelH)
			}
			if dot.Y < workArea.Y || dot.Y+dot.Height > workArea.Y+workArea.Height {
				t.Fatalf("dims %+v bottom=%t hud escapes work area: %+v", dims, atBottom, dot)
			}
			topOffset := voiceDotPlateTopOffsetForHeight(atBottom, dot.Height, dims.Height)
			plateTop := dot.Y + topOffset
			if atBottom {
				if plateTop+dims.Height != workArea.Y+workArea.Height-voiceDotBottomGap {
					t.Fatalf("dims %+v bottom plate edge = %d, want %d", dims, plateTop+dims.Height, workArea.Y+workArea.Height-voiceDotBottomGap)
				}
				if topOffset < 18 {
					t.Fatalf("dims %+v bottom plate top headroom = %d, want >= 18", dims, topOffset)
				}
			} else {
				if topOffset != voiceDotGap || plateTop != workArea.Y+voiceDotGap {
					t.Fatalf("dims %+v top plate = %d (offset %d)", dims, plateTop, topOffset)
				}
			}
			caption := voiceCaptionBoundsForHUDHeight(dot, screen, atBottom, dims.Height)
			pillTop := caption.Y + (voiceCaptionHeight-voiceCaptionPillHeight)/2
			if atBottom {
				if plateTop-(pillTop+voiceCaptionPillHeight) != voiceCaptionGap {
					t.Fatalf("dims %+v bottom caption gap = %d", dims, plateTop-(pillTop+voiceCaptionPillHeight))
				}
			} else if pillTop-(plateTop+dims.Height) != voiceCaptionGap {
				t.Fatalf("dims %+v top caption gap = %d", dims, pillTop-(plateTop+dims.Height))
			}
		}
	}
}

func TestVoiceDotDrawRendersCustomDimensionsWithoutBorderClipping(t *testing.T) {
	renderer, err := dotscope.NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer() error = %v", err)
	}
	model, err := dotscope.Open(dotfixture.Library(t, "../.."))
	testutil.NoError(t, err)
	t.Cleanup(model.Close)

	cases := []struct {
		name   string
		dims   voiceDotDimensions
		bottom bool
		phase  bridge.Phase
		wantW  int
	}{
		{name: "min-top-recording", dims: voiceDotDimensions{RecordingWidth: 40, ProcessingWidth: 26, Height: 14}, bottom: false, phase: bridge.PhaseCapturing, wantW: 40},
		{name: "wide-top-recording", dims: voiceDotDimensions{RecordingWidth: 280, ProcessingWidth: 80, Height: 26}, bottom: false, phase: bridge.PhaseCapturing, wantW: 280},
		{name: "wide-top-processing", dims: voiceDotDimensions{RecordingWidth: 280, ProcessingWidth: 80, Height: 26}, bottom: false, phase: bridge.PhaseDraining, wantW: 80},
		{name: "bottom-recording", dims: voiceDotDimensions{RecordingWidth: 129, ProcessingWidth: 87, Height: 30}, bottom: true, phase: bridge.PhaseCapturing, wantW: 129},
		{name: "bottom-processing", dims: voiceDotDimensions{RecordingWidth: 129, ProcessingWidth: 87, Height: 30}, bottom: true, phase: bridge.PhaseDraining, wantW: 87},
		{name: "max-bottom-recording", dims: voiceDotDimensions{RecordingWidth: 280, ProcessingWidth: 280, Height: 40}, bottom: true, phase: bridge.PhaseCapturing, wantW: 280},
	}
	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token := voiceInterimTestToken(t, uint64(idx+10))
			frame := voiceOverlayFrame{
				Visible:            true,
				Token:              token,
				Phase:              bridge.PhaseCapturing,
				CenteredRMS:        0.15,
				DotAtBottom:        tc.bottom,
				DotRecordingWidth:  tc.dims.RecordingWidth,
				DotProcessingWidth: tc.dims.ProcessingWidth,
				DotHeight:          tc.dims.Height,
			}
			v := &voiceDotView{
				model:    model,
				renderer: renderer,
				visible:  true,
				bottom:   tc.bottom,
				dotDims:  tc.dims,
				read:     func() voiceOverlayFrame { return frame },
			}
			now := time.Now()
			v.project(frame, now, false)
			for step := range 90 {
				v.advance(now.Add(time.Duration(step)*voiceDotPeriod), frame, false)
			}
			if tc.phase == bridge.PhaseDraining {
				frame.Phase = bridge.PhaseDraining
				v.project(frame, now.Add(90*voiceDotPeriod), false)
				for step := 90; step < 180; step++ {
					v.advance(now.Add(time.Duration(step)*voiceDotPeriod), frame, false)
				}
			}
			panelW, panelH := voiceDotPanelSize(tc.dims)
			view := ui.NewTester(v.draw, panelW, panelH)
			img := view.Image()

			// Left, right, and bottom borders must stay transparent; in bottom mode the top border must also stay transparent.
			for y := 0; y < panelH; y++ {
				if a := img.RGBAAt(0, y).A; a != 0 {
					t.Fatalf("left border clipped at y=%d (alpha=%d)", y, a)
				}
				if a := img.RGBAAt(panelW-1, y).A; a != 0 {
					t.Fatalf("right border clipped at y=%d (alpha=%d)", y, a)
				}
			}
			for x := 0; x < panelW; x++ {
				if a := img.RGBAAt(x, panelH-1).A; a != 0 {
					t.Fatalf("bottom border clipped at x=%d (alpha=%d)", x, a)
				}
				if tc.bottom {
					if a := img.RGBAAt(x, 0).A; a != 0 {
						t.Fatalf("top border clipped in bottom mode at x=%d (alpha=%d)", x, a)
					}
				}
			}
			// Measure opaque plate span along its vertical center line.
			plateCenterY := voiceDotPlateTopOffsetForHeight(tc.bottom, panelH, tc.dims.Height) + tc.dims.Height/2
			minX, maxX := panelW, -1
			for x := 0; x < panelW; x++ {
				if img.RGBAAt(x, plateCenterY).A >= 200 {
					if x < minX {
						minX = x
					}
					if x > maxX {
						maxX = x
					}
				}
			}
			renderedW := maxX - minX + 1
			if renderedW < tc.wantW-3 || renderedW > tc.wantW+3 {
				t.Fatalf("rendered plate width = %d (span %d..%d at y=%d), want ~%d", renderedW, minX, maxX, plateCenterY, tc.wantW)
			}
		})
	}
}

func TestVoiceCaptionRepositionsRetainedPreviewWhenDotMovesToBottom(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	workArea := mygo.Rectangle{X: 0, Y: 30, Width: 1440, Height: 840}
	dot, screen := voiceDotHUDBounds(
		mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}, workArea, true,
	)
	v := &voiceDotView{
		caption: caption, captionDraft: voiceInterimDraft{Stable: "kept words"},
		captionToken: token, hudBounds: dot, screenBounds: screen,
	}
	frame := voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: token, DotAtBottom: true}
	if v.syncCaption(frame, time.Now()) || len(caption.updates) != 1 {
		t.Fatal("blank interim did not reposition the retained preview")
	}
	want := voiceCaptionBoundsForHUD(dot, screen, true)
	if caption.updates[0].stable != "kept words" || caption.updates[0].bounds != want {
		t.Fatalf("retained caption update = %+v, want bounds %+v", caption.updates[0], want)
	}
}

func TestVoiceCaptionTracksPartialAndFadesFor150ms(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	v := &voiceDotView{
		newCaption:   func() (voiceCaptionView, error) { return caption, nil },
		hudBounds:    mygo.Rectangle{X: 872, Y: 30, Width: voiceDotWidth, Height: voiceDotHeight},
		screenBounds: mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900},
	}
	frame := voiceOverlayFrame{
		Visible: true, ShowLiveText: true, Token: token,
		InterimStable: "先说的话", InterimTentative: " 正在说",
	}
	start := time.Now()
	if v.syncCaption(frame, start) || len(caption.updates) != 1 {
		t.Fatal("active partial did not create a caption update")
	}
	first := caption.updates[0]
	if first.stable != frame.InterimStable || first.tentative != frame.InterimTentative || first.opacity != 1 || first.bounds.Height != 44 {
		t.Fatalf("caption did not preserve the two partial styles and envelope: %+v", first)
	}

	frame.InterimStable, frame.InterimTentative = "", ""
	v.syncCaption(frame, start.Add(30*time.Millisecond))
	if v.captionDraft.Stable != "先说的话" || v.captionDraft.Tentative != " 正在说" {
		t.Fatal("blank initial/intermediate partial erased the last visible words")
	}

	frame.Visible = false
	if !v.syncCaption(frame, start.Add(time.Second)) {
		t.Fatal("ended successful transcript did not start its fade")
	}
	last := caption.updates[len(caption.updates)-1]
	if last.opacity != 1 {
		t.Fatalf("fade opacity at start = %v, want 1", last.opacity)
	}
	if !v.syncCaption(frame, start.Add(time.Second+75*time.Millisecond)) {
		t.Fatal("caption ended before the 150 ms fade")
	}
	last = caption.updates[len(caption.updates)-1]
	if last.opacity < 0.49 || last.opacity > 0.51 {
		t.Fatalf("caption opacity halfway through fade = %v, want 0.5", last.opacity)
	}
	if v.syncCaption(frame, start.Add(time.Second+voiceCaptionFade)) || caption.hides != 1 || v.captionDraft != (voiceInterimDraft{}) {
		t.Fatal("caption did not hide and clear after the fade")
	}
}

func TestVoiceCaptionCancellationAndPreferenceOffClearImmediately(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	v := testDotView(t)
	v.caption = caption
	v.captionDraft = voiceInterimDraft{Stable: "draft"}
	v.captionToken = token
	v.token = token
	v.retire(time.Now())
	if caption.hides != 1 || v.captionDraft != (voiceInterimDraft{}) || v.captionFinalToken != (bridge.SessionToken{}) {
		t.Fatal("cancellation retained the interim caption")
	}
	v.captionDraft = voiceInterimDraft{Tentative: "next"}
	v.captionToken = token
	v.captionFinalToken = token
	v.finishedSuccessfully = true
	v.syncCaption(voiceOverlayFrame{ShowLiveText: false}, time.Now())
	if caption.hides != 2 || v.captionDraft != (voiceInterimDraft{}) || v.captionFinalToken != (bridge.SessionToken{}) {
		t.Fatal("turning the independent caption preference off retained text")
	}
}

func TestVoiceCaptionFinalOnlyReplacesDraftAndUsesSuccessFade(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	view := testDotView(t)
	view.visible = true
	start := time.Now()
	view.selectToken(token, start)
	view.caption = caption
	frame := voiceOverlayFrame{
		Visible: true, ShowLiveText: true, Token: token, Phase: bridge.PhaseDraining,
		InterimStable: "同一句草稿",
	}
	view.syncCaption(frame, start)
	if view.captionDraft.Stable != "同一句草稿" {
		t.Fatal("draining frame dropped the interim before final receipt")
	}
	if !view.presentFinal(token, "final-only tool result") {
		t.Fatal("visible draining token rejected its authoritative final")
	}
	if view.captionDraft.Stable != "final-only tool result" || view.captionFinalToken != token {
		t.Fatalf("final-only result did not replace the draft: draft=%+v owner=%+v", view.captionDraft, view.captionFinalToken)
	}
	if got := caption.updates[len(caption.updates)-1].stable; got != "final-only tool result" {
		t.Fatalf("caption update = %q", got)
	}

	view.finish(token, false, start.Add(30*time.Millisecond))
	idle := voiceOverlayFrame{ShowLiveText: true, InterimClear: true}
	if !view.syncCaption(idle, start.Add(time.Second)) || view.captionDraft.Stable != "final-only tool result" {
		t.Fatal("successful final did not survive into the original exit fade")
	}
	if fading := view.syncCaption(idle, start.Add(time.Second+voiceCaptionFade)); fading || caption.hides != 1 || view.captionDraft != (voiceInterimDraft{}) {
		t.Fatalf("final caption did not release after its 150 ms fade: fading=%t hides=%d draft=%+v started=%v", fading, caption.hides, view.captionDraft, view.captionFadeStarted)
	}
	view.selectToken(voiceInterimTestToken(t, 2), start.Add(2*time.Second))
	if view.presentFinal(token, "late prior-session text") || view.captionDraft != (voiceInterimDraft{}) {
		t.Fatal("new token accepted a prior session's final")
	}

	finalOnly := testDotView(t)
	finalOnly.visible = true
	finalToken := voiceInterimTestToken(t, 3)
	finalOnly.selectToken(finalToken, start.Add(3*time.Second))
	finalCaption := &fakeVoiceCaption{}
	finalOnly.caption = finalCaption
	if !finalOnly.presentFinal(finalToken, "only-final tool result") || finalOnly.captionDraft.Stable != "only-final tool result" ||
		len(finalCaption.updates) != 1 {
		t.Fatal("a final-only tool result did not appear without an interim draft")
	}
}

func TestConfirmedFinalFadesOnNeutralExitWithoutSuccessPose(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	view := testDotView(t)
	start := time.Now()
	view.visible = true
	view.selectToken(token, start)
	view.caption = caption
	drain := voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: token, Phase: bridge.PhaseDraining}
	view.project(drain, start, true)
	view.advance(start, drain, true)
	if !view.presentFinal(token, "confirmed but not inserted") {
		t.Fatal("visible draining token rejected final text")
	}
	idle := voiceOverlayFrame{ShowLiveText: true, InterimClear: true}
	view.retire(start.Add(time.Second))
	view.step(start.Add(time.Second), true)
	if view.model.Snapshot().Pose.Done != 0 || view.model.Snapshot().Pose.Fail > 0 {
		t.Fatal("neutral exit reported text delivery as a successful or failed dot result")
	}
	if !view.syncCaption(idle, start.Add(time.Second)) || view.captionDraft.Stable != "confirmed but not inserted" {
		t.Fatal("confirmed text did not use the short caption fade on neutral exit")
	}
	if view.syncCaption(idle, start.Add(time.Second+voiceCaptionFade)) || view.captionDraft != (voiceInterimDraft{}) {
		t.Fatal("neutral-exit caption did not release after its fade")
	}
}

func TestFailedFinishClearsConfirmedCaptionImmediately(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	view := testDotView(t)
	view.visible = true
	view.selectToken(token, time.Now())
	view.caption = caption
	if !view.presentFinal(token, "must clear on failure") {
		t.Fatal("visible session rejected its final")
	}
	view.finish(token, true, time.Now())
	if view.captionDraft != (voiceInterimDraft{}) || view.captionFinalToken != (bridge.SessionToken{}) || caption.hides != 1 {
		t.Fatal("failed finish retained confirmed text")
	}
}

func TestVoiceCaptionExplicitMarkedRangeClearHidesImmediately(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	v := &voiceDotView{
		caption: caption, captionDraft: voiceInterimDraft{Stable: "当前预编辑"}, captionToken: token,
	}
	frame := voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: token, InterimClear: true}
	if v.syncCaption(frame, time.Now()) || caption.hides != 1 || v.captionDraft != (voiceInterimDraft{}) {
		t.Fatal("explicit marked-range clear retained or faded the previous draft")
	}
}

func TestVoiceDotHideDropsCaptionWhenCoreSessionEnds(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	v := &voiceDotView{
		caption: caption, captionDraft: voiceInterimDraft{Tentative: "当前临时文字"}, captionToken: token,
	}
	if err := v.Hide(); err != nil || caption.hides != 1 || v.captionDraft != (voiceInterimDraft{}) ||
		v.captionToken != (bridge.SessionToken{}) {
		t.Fatalf("hiding the voice panel retained caption state: err=%v hides=%d draft=%+v token=%+v",
			err, caption.hides, v.captionDraft, v.captionToken)
	}
}

func TestVoiceCaptionFailureDoesNotFailDotAndCloseRetries(t *testing.T) {
	caption := &fakeVoiceCaption{updateErr: errors.New("caption draw rejected"), closeErr: errors.New("caption close rejected")}
	model, err := dotscope.Open(dotfixture.Library(t, "../.."))
	testutil.NoError(t, err)
	model.Start(0, false)
	before := model.Snapshot().Pose
	v := &voiceDotView{model: model, caption: caption, captionDraft: voiceInterimDraft{Stable: "draft"}}
	frame := voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: voiceInterimTestToken(t, 1), InterimStable: "draft"}
	v.syncCaption(frame, time.Now())
	if v.captionErr == nil || model.Snapshot().Pose != before {
		t.Fatal("caption rendering failure escaped its optional presentation path")
	}
	if err := v.Close(); err == nil || v.caption != caption || caption.closes != 1 {
		t.Fatal("caption close failure discarded the retry owner")
	}
	caption.closeErr = nil
	if err := v.Close(); err != nil || v.caption != nil || caption.closes != 2 {
		t.Fatal("caption close retry did not complete")
	}
}

func TestVoiceCaptionDetectsRTLReadingDirection(t *testing.T) {
	if !voiceCaptionIsRTL("", " مرحبا") || voiceCaptionIsRTL("Hello שלום", "") {
		t.Fatal("caption did not follow the first strong letter's reading direction")
	}
}

func TestVoiceCaptionOnlyPaintsThePlateAroundShortText(t *testing.T) {
	view := &mygoVoiceCaptionView{visible: true, tentative: "测试字幕"}
	tester := ui.NewTester(view.draw, voiceCaptionWidth, voiceCaptionHeight)
	tester.Frame()
	line, ok := tester.Find(view.tentative)
	if !ok || line.Y*2+line.H < voiceCaptionHeight-2 || line.Y*2+line.H > voiceCaptionHeight+2 {
		t.Fatalf("caption line should be vertically centered in the plate: %+v", line)
	}
	pixels := tester.Image()
	for _, x := range []int{10, voiceCaptionWidth - 10} {
		if got := pixels.RGBAAt(x, voiceCaptionHeight/2).A; got != 0 {
			t.Fatalf("caption painted empty margin at x=%d, alpha=%d", x, got)
		}
	}
	if got := pixels.RGBAAt(voiceCaptionWidth/2, voiceCaptionHeight/2).A; got == 0 {
		t.Fatal("caption plate is missing")
	}
}

func TestVoiceCaptionFadeStopsSubmittingAtDeadline(t *testing.T) {
	caption := &fakeVoiceCaption{}
	token := voiceInterimTestToken(t, 1)
	v := &voiceDotView{caption: caption, captionToken: token, captionDraft: voiceInterimDraft{Stable: "final"}}
	now := time.Now()
	frame := voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: token, InterimStable: "final"}
	v.syncCaption(frame, now)
	v.syncCaption(frame, now.Add(time.Millisecond))
	if len(caption.updates) != 1 {
		t.Fatalf("stationary text produced %d submissions", len(caption.updates))
	}
	frame.Visible = false
	v.syncCaption(frame, now)
	for _, elapsed := range []time.Duration{voiceCaptionFade, time.Second, 2 * time.Second} {
		if v.syncCaption(frame, now.Add(elapsed)) {
			t.Fatal("fade kept its frame source beyond the deadline")
		}
	}
	if caption.hides != 1 || len(caption.updates) != 1 {
		t.Fatalf("post-fade submissions: %d updates, %d hides", len(caption.updates), caption.hides)
	}
}

func TestVoiceCaptionNewPressDuringFade(t *testing.T) {
	v := testDotView(t)
	v.visible = true
	v.caption = &fakeVoiceCaption{}
	old, next := voiceInterimTestToken(t, 1), voiceInterimTestToken(t, 2)
	now := time.Now()
	v.selectToken(old, now)
	v.presentFinal(old, "old")
	v.syncCaption(voiceOverlayFrame{ShowLiveText: true}, now)
	v.selectToken(next, now.Add(time.Millisecond))
	frame := voiceOverlayFrame{Visible: true, Token: next, ShowLiveText: true, InterimStable: "next"}
	v.syncCaption(frame, now.Add(time.Millisecond))
	v.finish(old, true, now.Add(voiceCaptionFade))
	if v.presentFinal(old, "late") || v.captionToken != next || v.captionPresented.draft.Stable != "next" || !v.captionFadeStarted.IsZero() {
		t.Fatal("old fade changed next caption")
	}
}

// One press, one window. No new event differs from an explicit empty draft.
// Shorter corrections, restarts and stale completions must remain independent.
func TestCaptionPauseRevisionAndResume(t *testing.T) {
	caption := &fakeVoiceCaption{}
	view := &voiceDotView{newCaption: func() (voiceCaptionView, error) { return caption, nil }}
	token := voiceInterimTestToken(t, 1)
	frame := voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: token}
	now := time.Now()
	for _, step := range []struct {
		draft          string
		clear          bool
		updates, hides int
	}{
		{"", false, 0, 0},
		{"临时句子很长，后面还要修订", false, 1, 0},
		{"临时句子很长，后面还要修订", false, 1, 0},
		{"改成短句", false, 2, 0},
		{"", false, 2, 0},
		{"", true, 2, 1},
		{"再开口", false, 3, 1},
	} {
		frame.InterimTentative = step.draft
		frame.InterimClear = step.clear
		view.syncCaption(frame, now)
		if len(caption.updates) != step.updates || caption.hides != step.hides || step.draft != "" && caption.updates[len(caption.updates)-1].tentative != step.draft {
			t.Fatalf("step=%+v caption=%+v", step, caption)
		}
		now = now.Add(time.Second)
	}
}
