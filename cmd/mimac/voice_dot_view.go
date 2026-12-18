package main

import (
	"errors"
	"log"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/dotscope"
)

// The free-floating plate sits 6 pt below the menu bar. The rest of this
// click-through panel leaves room for its shadow, including during the exit.
const (
	voiceDotWidth            = 176
	voiceDotHeight           = 68
	voiceDotHorizontalMargin = 32
	voiceDotVerticalMargin   = 42
	voiceDotGap              = 6
	// Keep the visible plate this far above the work area's lower edge.
	voiceDotBottomGap = 24
	voiceDotPeriod    = time.Second / 60
)

type voiceDotDimensions struct {
	RecordingWidth  int
	ProcessingWidth int
	Height          int
}

type voiceDotWindow interface {
	IsDestroyed() bool
	SetBounds(mygo.Rectangle)
	SetOpacity(float64)
	ShowInactive()
	Update(func())
	Invalidate()
	Hide()
	Close()
}

type voiceDotView struct {
	window                      voiceDotWindow
	read                        func() voiceOverlayFrame
	model                       *dotscope.Model
	renderer                    *dotscope.Renderer
	caption                     voiceCaptionView
	newCaption                  func() (voiceCaptionView, error)
	captionErr                  error // Optional subtitle failure never disables the dot HUD.
	captionDraft                voiceInterimDraft
	captionToken                bridge.SessionToken
	captionFinalToken           bridge.SessionToken
	captionFadeStarted          time.Time
	captionPresented            voiceCaptionPresentation
	phase                       bridge.Phase
	saturation                  float32
	sessionVisible              bool
	hudBounds, screenBounds     mygo.Rectangle
	dotDims, appliedDims        voiceDotDimensions
	token                       bridge.SessionToken
	epoch, previousStep         time.Time
	exitTimer                   *time.Timer
	framePeriod                 time.Duration
	exitGeneration              uint64
	panelGeneration             uint64
	awaitingPaint, revealQueued bool
	runOnMain                   func(func())
	started, submitted, ended   bool
	finishedSuccessfully        bool
	visible, closed, reduce     bool
	bottom                      bool
}

func newVoiceDotView(read func() voiceOverlayFrame) (voiceOverlayView, error) {
	dir, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return nil, err
	}
	return openVoiceDotView(read, filepath.Join(dir, dotscope.LibraryName))
}

func openVoiceDotView(read func() voiceOverlayFrame, library string) (voiceOverlayView, error) {
	renderer, err := dotscope.NewRenderer()
	if err != nil {
		return nil, err
	}
	model, err := dotscope.Open(library)
	if err != nil {
		return nil, err
	}
	v := &voiceDotView{read: read, model: model, renderer: renderer, newCaption: newVoiceCaptionView, runOnMain: mygo.RunOnMain}
	window := mygo.NewWindow(voiceHUDPanel("点阵语音条", voiceDotWidth, voiceDotHeight, ui.View(v.draw)))
	dotscope.UseModelWindowAnimation(window.NativeHandle())
	v.window = window
	window.SetOpacity(0)
	return v, nil
}

func (v *voiceDotView) Update(frame voiceOverlayFrame) error {
	if v.closed || v.window.IsDestroyed() {
		return errors.New("voice dots: view is closed")
	}
	if !frame.Visible || frame.DismissDot {
		return v.Hide()
	}
	now := time.Now()
	dims := frame.dotDimensions()
	reposition := !v.visible || v.token != frame.Token || v.bottom != frame.DotAtBottom || v.dotDims != dims
	reduce := mygo.Theme.Preferences().ReduceMotion
	wake := reposition || !v.sessionVisible || v.phase != frame.Phase || v.saturation != frame.dotSaturation() || v.reduce != reduce
	v.project(frame, now, reduce)
	if reposition {
		display := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
		if display.WorkArea.Width > 0 {
			v.hudBounds, v.screenBounds = voiceDotHUDBoundsForDimensions(display.Bounds, display.WorkArea, frame.DotAtBottom, dims)
			v.window.SetBounds(v.hudBounds)
		}
		v.bottom = frame.DotAtBottom
		v.dotDims = dims
	}
	if !v.visible {
		v.showPanel()
	}
	v.syncCaption(frame, now)
	if wake {
		v.window.Invalidate()
	}
	return nil
}

func (v *voiceDotView) showPanel() {
	v.panelGeneration++
	v.visible, v.awaitingPaint, v.revealQueued = true, true, false
	// The window must be ordered in to resume the surface's frame clock.
	// Keep its backing surface invisible until this appearance has drawn.
	v.window.SetOpacity(0)
	v.window.ShowInactive()
}

func (v *voiceDotView) revealAfterPaint() {
	if !v.awaitingPaint || v.revealQueued || !v.sessionVisible {
		return
	}
	v.revealQueued = true
	log.Printf("voice overlay token=%d paint", v.token.ID())
	generation, token, bounds := v.panelGeneration, v.token, v.hudBounds
	// MyGo queues Update on the main loop, after this frame's render.
	v.window.Update(func() {
		if v.closed || !v.visible || v.panelGeneration != generation {
			return
		}
		v.revealQueued = false
		if !v.sessionVisible || v.token != token || v.hudBounds != bounds {
			return
		}
		v.awaitingPaint = false
		v.window.SetOpacity(1)
		log.Printf("voice overlay token=%d reveal", v.token.ID())
	})
}

// Apply the host's lifecycle edge before requesting any compositor work.
func (v *voiceDotView) project(frame voiceOverlayFrame, now time.Time, reduce bool) {
	v.cancelExit()
	v.reduce = reduce
	v.selectToken(frame.Token, now)
	v.sessionVisible, v.phase, v.saturation = true, frame.Phase, frame.dotSaturation()
	v.syncDimensions(frame.dotDimensions())
	if !v.ended {
		v.start(now)
		if frame.Phase == bridge.PhaseDraining {
			v.submit(now)
		}
	}
}

// The complete Core token scopes this projection, including connection generation.
// The native model owns animation timing and outstanding presentation jobs.
func (v *voiceDotView) selectToken(token bridge.SessionToken, now time.Time) {
	if token == v.token {
		return
	}
	if v.started && !v.ended {
		v.retire(now)
	}
	v.clearCaption()
	v.token = token
	v.previousStep = time.Time{}
	v.started, v.submitted, v.ended = false, false, false
	v.finishedSuccessfully = false
}

func (v *voiceDotView) seconds(now time.Time) float64 {
	if v.epoch.IsZero() {
		v.epoch = now
	}
	return now.Sub(v.epoch).Seconds()
}

func (v *voiceDotView) start(now time.Time) {
	if !v.started {
		v.model.Start(v.seconds(now), v.reduce)
		v.started = true
	}
}

func (v *voiceDotView) submit(now time.Time) {
	if !v.submitted && !v.ended {
		v.start(now)
		v.model.Submit(v.token.ID(), v.seconds(now))
		v.submitted = true
	}
}

func (v *voiceDotView) job() uint64 {
	if v.submitted {
		return v.token.ID()
	}
	return 0 // No transcription job was submitted for this capture.
}

func (v *voiceDotView) retire(now time.Time) {
	v.model.Cancel(v.job(), v.seconds(now))
	// A neutral retirement drops interim text. An authoritative final can still
	// use the caption's existing short fade even when delivery had no writable
	// target and therefore cannot report the success pose.
	if v.captionFinalToken == (bridge.SessionToken{}) || v.captionFinalToken != v.token {
		v.clearCaption()
	}
	v.ended = true
	v.finishedSuccessfully = false
}

// Receipt can arrive before the next paint. Submit then finish within the same
// callback so the next step can show the confirmed result.
func (v *voiceDotView) finish(token bridge.SessionToken, failed bool, now time.Time) {
	if v.closed || !v.visible || v.token != token || v.ended {
		return
	}
	v.start(now)
	if failed {
		v.model.Fail(v.job(), v.seconds(now))
		v.clearCaption()
		v.finishedSuccessfully = false
	} else {
		v.submit(now)
		v.model.Done(v.job(), v.seconds(now))
		v.finishedSuccessfully = true
	}
	v.ended = true
	v.invalidate()
}

func (v *voiceDotView) previewShown(token bridge.SessionToken) bool {
	return v.visible && v.token == token && v.captionToken == token && v.captionErr == nil && v.captionPresented.opacity > 0 && v.captionPresented.draft != (voiceInterimDraft{})
}

// presentFinal replaces an interim only for the token currently shown by this
// dot view. A final arriving after a neutral retirement or cancellation cannot
// resurrect that caption.
func (v *voiceDotView) presentFinal(token bridge.SessionToken, text string) bool {
	if v.closed || !v.visible || v.token != token || (v.ended && !v.finishedSuccessfully) {
		return false
	}
	draft, valid := boundVoiceInterim(text, "")
	if !valid || draft.Clear || draft.Stable == "" {
		return false
	}
	v.setFinalCaption(token, draft.Stable)
	return true
}

func (v *voiceDotView) setFinalCaption(token bridge.SessionToken, text string) {
	if v.captionToken != (bridge.SessionToken{}) && v.captionToken != token {
		v.clearCaption()
	}
	v.captionDraft = voiceInterimDraft{Stable: text}
	v.captionToken = token
	v.captionFinalToken = token
	v.captionFadeStarted = time.Time{}
	bounds := voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, v.bottom, normalizeVoiceDotDimensions(v.dotDims).Height)
	v.updateCaption(bounds, 1)
}

func (v *voiceDotView) syncDimensions(dims voiceDotDimensions) {
	if v.model == nil {
		return
	}
	dims = normalizeVoiceDotDimensions(dims)
	if v.appliedDims == dims {
		return
	}
	v.model.SetDimensions(float32(dims.RecordingWidth), float32(dims.ProcessingWidth), float32(dims.Height))
	v.appliedDims = dims
}

func (v *voiceDotView) advance(now time.Time, frame voiceOverlayFrame, reduce bool) bool {
	if frame.Visible && frame.Token == v.token && frame.Phase == bridge.PhaseCapturing && !v.ended {
		v.model.Meter(frame.CenteredRMS)
	}
	return v.step(now, reduce || v.staticWait(frame, reduce))
}

func (v *voiceDotView) step(now time.Time, reduce bool) bool {
	dt := voiceDotPeriod
	if !v.previousStep.IsZero() {
		dt = now.Sub(v.previousStep)
	}
	v.previousStep = now
	return v.model.Step(v.seconds(now), float32(dt.Seconds()), reduce)
}

func (v *voiceDotView) staticWait(frame voiceOverlayFrame, reduce bool) bool {
	return frame.Visible && !v.ended &&
		(frame.Phase == bridge.PhasePreparing || (reduce && frame.Phase == bridge.PhaseDraining))
}

// The static waiting pose uses the model's reduced-motion path. Keep only
// the finite opacity and color transition, then wait for a real state change.
func (v *voiceDotView) needsFrame(frame voiceOverlayFrame, pose dotscope.Pose) bool {
	if !v.staticWait(frame, v.reduce) {
		return true
	}
	cool := pose.Cool
	if frame.Phase == bridge.PhaseDraining {
		cool = 1 - cool
	}
	return pose.Opacity < 0.998 || cool > 0.002
}

func (v *voiceDotView) draw(c *ui.Context) {
	reduce := c.Preferences().ReduceMotion
	c.Root().Background(ui.Transparent).Draw(func(p *ui.Painter, bounds ui.Rect) {
		if v.closed || !v.visible {
			return
		}
		v.reduce = reduce
		v.framePeriod = voiceDotPeriod
		if reduce || !p.Accelerated() {
			v.framePeriod = time.Second / 20
		}
		var frame voiceOverlayFrame
		var captionFading bool
		// Once Hide takes ownership, drawing only reads the last model step.
		// A delayed compositor cannot slow the exit or advance it twice.
		if v.sessionVisible {
			now := p.Now()
			frame = v.read()
			continues := v.advance(now, frame, reduce)
			captionFading = v.syncCaption(frame, now)
			if !continues {
				if captionFading {
					p.After(min(v.framePeriod, v.captionFadeStarted.Add(voiceCaptionFade).Sub(now)))
				} else {
					v.hidePanel()
				}
				return
			}
		}
		// The live dots use a dark plate in either system appearance.
		snapshot := v.model.Snapshot()
		plateHeight := snapshot.Pose.Height
		if plateHeight <= 0 {
			plateHeight = float32(normalizeVoiceDotDimensions(v.dotDims).Height)
		}
		panelHeight := int(math.Round(float64(bounds.H)))
		topOffset := voiceDotPlateTopOffsetForHeight(v.bottom, panelHeight, int(math.Round(float64(plateHeight))))
		plateCenterY := float32(topOffset) + plateHeight/2
		halfDrawH := max(plateCenterY, bounds.H-plateCenterY)
		drawBounds := ui.Rect{X: bounds.X, Y: plateCenterY - halfDrawH, W: bounds.W, H: 2 * halfDrawH}
		v.renderer.DrawWithSaturation(p, drawBounds, snapshot, true, v.saturation)
		if snapshot.Pose.Opacity > 0.002 && snapshot.Columns > 0 && snapshot.Rows > 0 {
			v.revealAfterPaint()
		}
		// Ask the display clock only while the plate is moving or listening.
		// The software fallback and reduced motion use fewer redraws.
		if v.sessionVisible && (v.needsFrame(frame, snapshot.Pose) || captionFading) {
			p.AnimationFrameRate(float32(time.Second) / float32(v.framePeriod))
		}
	})
}

func (v *voiceDotView) invalidate() {
	if v.window != nil && !v.window.IsDestroyed() {
		v.window.Invalidate()
	}
}

func (v *voiceDotView) Hide() error {
	if v.captionFinalToken == (bridge.SessionToken{}) || v.captionFinalToken != v.token {
		v.clearCaption()
	}
	if !v.sessionVisible {
		return nil
	}
	v.sessionVisible = false
	if !v.visible {
		return nil
	}
	now := time.Now()
	if v.started && !v.ended {
		v.retire(now)
	}
	if v.awaitingPaint {
		v.hidePanel()
		return nil
	}
	v.advanceExit(now)
	return nil
}

// MyGo may suspend window paints. Drive only the exit independently on its
// main thread, and let the native model decide when the panel can order out.
func (v *voiceDotView) advanceExit(now time.Time) {
	active := v.step(now, v.reduce)
	captionFading := v.fadeCaption(v.captionPresented.bounds, now)
	if !active && !captionFading {
		v.hidePanel()
		return
	}
	v.invalidate()
	period := v.framePeriod
	if period == 0 {
		period = voiceDotPeriod
		if v.reduce {
			period = time.Second / 20
		}
	}
	generation := v.exitGeneration
	post := v.runOnMain
	v.exitTimer = time.AfterFunc(period, func() {
		post(func() {
			if v.exitGeneration == generation {
				v.advanceExit(time.Now())
			}
		})
	})
}

func (v *voiceDotView) cancelExit() {
	if v.exitTimer != nil {
		v.exitTimer.Stop()
		v.exitTimer = nil
		v.exitGeneration++
	}
}

func (v *voiceDotView) hidePanel() {
	if v.visible {
		log.Printf("voice overlay token=%d exit", v.token.ID())
	}
	v.cancelExit()
	v.clearCaption()
	v.visible, v.sessionVisible = false, false
	v.previousStep = time.Time{}
	v.token = bridge.SessionToken{}
	v.finishedSuccessfully = false
	if v.window != nil {
		v.window.SetOpacity(0)
		v.window.Hide()
	}
}

func (v *voiceDotView) Close() error {
	if v == nil {
		return nil
	}
	var err error
	if !v.closed {
		v.cancelExit()
		v.closed, v.visible = true, false
		if v.window != nil && !v.window.IsDestroyed() {
			v.window.Hide()
			v.window.Close()
		}
		v.model.Close()
	}
	if v.caption != nil {
		if closeErr := v.caption.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		} else {
			v.caption = nil
		}
	}
	return err
}

func defaultVoiceDotDimensions() voiceDotDimensions {
	return voiceDotDimensions{
		RecordingWidth:  int(dotscope.DefaultRecordingWidth),
		ProcessingWidth: int(dotscope.DefaultProcessingWidth),
		Height:          int(dotscope.PlateHeight),
	}
}

func normalizeVoiceDotDimensions(dims voiceDotDimensions) voiceDotDimensions {
	defaults := defaultVoiceDotDimensions()
	if dims.RecordingWidth <= 0 {
		dims.RecordingWidth = defaults.RecordingWidth
	}
	if dims.ProcessingWidth <= 0 {
		dims.ProcessingWidth = defaults.ProcessingWidth
	}
	if dims.Height <= 0 {
		dims.Height = defaults.Height
	}
	dims.RecordingWidth = min(max(dims.RecordingWidth, int(dotscope.MinRecordingWidth)), int(dotscope.MaxRecordingWidth))
	dims.ProcessingWidth = min(max(dims.ProcessingWidth, int(dotscope.MinProcessingWidth)), int(dotscope.MaxProcessingWidth))
	dims.Height = min(max(dims.Height, int(dotscope.MinPlateHeight)), int(dotscope.MaxPlateHeight))
	return dims
}

func dotSizePresetDimensions(size int) (voiceDotDimensions, bool) {
	switch size {
	case -1:
		return voiceDotDimensions{RecordingWidth: 95, ProcessingWidth: 65, Height: 22}, true
	case 0:
		return defaultVoiceDotDimensions(), true
	case 1:
		return voiceDotDimensions{RecordingWidth: 129, ProcessingWidth: 87, Height: 30}, true
	default:
		return defaultVoiceDotDimensions(), false
	}
}

func voiceDotPanelSize(dims voiceDotDimensions) (int, int) {
	dims = normalizeVoiceDotDimensions(dims)
	maxPlateWidth := max(dims.RecordingWidth, max(dims.ProcessingWidth, dims.Height))
	return maxPlateWidth + 2*voiceDotHorizontalMargin, dims.Height + voiceDotVerticalMargin
}

func voiceDotPlateTopOffset(bottom bool) int {
	return voiceDotPlateTopOffsetForHeight(bottom, voiceDotHeight, int(dotscope.PlateHeight))
}

func voiceDotPlateTopOffsetForHeight(bottom bool, panelHeight, plateHeight int) int {
	if bottom {
		return max(0, panelHeight-voiceDotBottomGap-plateHeight)
	}
	return voiceDotGap
}

func dotColorSaturation(color int) float32 {
	switch color {
	case 1:
		return 0.5
	case 2:
		return 0
	default:
		return 1
	}
}

func voiceDotHUDBounds(screen, workArea mygo.Rectangle, bottom bool) (mygo.Rectangle, mygo.Rectangle) {
	return voiceDotHUDBoundsForDimensions(screen, workArea, bottom, defaultVoiceDotDimensions())
}

func voiceDotHUDBoundsForDimensions(screen, workArea mygo.Rectangle, bottom bool, dims voiceDotDimensions) (mygo.Rectangle, mygo.Rectangle) {
	w, h := voiceDotPanelSize(dims)
	if screen.Width > 0 && w > screen.Width {
		w = screen.Width
	}
	if workArea.Height > 0 && h > workArea.Height {
		h = workArea.Height
	}
	y := workArea.Y
	if bottom {
		// Keep the transparent panel on the work area. draw() moves the plate
		// inside it so its lower edge keeps the Dock clearance.
		y += max(0, workArea.Height-h)
	}
	hud := mygo.Rectangle{
		X: screen.X + (screen.Width-w)/2, Y: y,
		Width: w, Height: h,
	}
	return hud, screen
}

func (v *voiceDotView) syncCaption(frame voiceOverlayFrame, now time.Time) bool {
	if v.captionErr != nil {
		return false
	}
	if !frame.ShowLiveText {
		v.clearCaption()
		return false
	}
	if frame.InterimClear {
		if (frame.Visible && v.captionFinalToken != frame.Token) ||
			(!frame.Visible && (v.captionFinalToken == (bridge.SessionToken{}) || v.captionFinalToken != v.token)) {
			v.clearCaption()
			return false
		}
	}
	bounds := voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, frame.DotAtBottom, frame.dotDimensions().Height)
	if frame.Visible {
		if v.captionToken != (bridge.SessionToken{}) && v.captionToken != frame.Token {
			v.clearCaption()
		}
		// Blank intermediate updates retain the last nonblank preview. An
		// authoritative final is never replaced by a late interim update.
		if v.captionFinalToken != frame.Token &&
			(strings.TrimSpace(frame.InterimStable) != "" || strings.TrimSpace(frame.InterimTentative) != "") {
			v.captionDraft = voiceInterimDraft{Stable: frame.InterimStable, Tentative: frame.InterimTentative}
			v.captionToken = frame.Token
		}
		v.captionFadeStarted = time.Time{}
		v.updateCaption(bounds, 1)
		return false
	}
	return v.fadeCaption(bounds, now)
}

func (v *voiceDotView) fadeCaption(bounds mygo.Rectangle, now time.Time) bool {
	if v.captionDraft.Stable == "" && v.captionDraft.Tentative == "" {
		v.clearCaption()
		return false
	}
	if v.captionFadeStarted.IsZero() {
		v.captionFadeStarted = now
	}
	elapsed := now.Sub(v.captionFadeStarted)
	if elapsed >= voiceCaptionFade {
		v.clearCaption()
		return false
	}
	opacity := 1 - float64(elapsed)/float64(voiceCaptionFade)
	v.updateCaption(bounds, opacity)
	return v.caption != nil && v.captionErr == nil
}

type voiceCaptionPresentation struct {
	draft   voiceInterimDraft
	bounds  mygo.Rectangle
	opacity float64
}

func (v *voiceDotView) updateCaption(bounds mygo.Rectangle, opacity float64) {
	if v.captionDraft.Stable == "" && v.captionDraft.Tentative == "" {
		return
	}
	next := voiceCaptionPresentation{draft: v.captionDraft, bounds: bounds, opacity: opacity}
	if next == v.captionPresented {
		return
	}
	v.ensureCaption()
	if v.caption == nil || v.captionErr != nil {
		return
	}
	if err := v.caption.Update(next.draft.Stable, next.draft.Tentative, bounds, opacity); err != nil {
		v.disableCaption(err)
		return
	}
	v.captionPresented = next
}

func (v *voiceDotView) ensureCaption() {
	if v.caption != nil || v.captionErr != nil {
		return
	}
	factory := v.newCaption
	if factory == nil {
		factory = newVoiceCaptionView
	}
	caption, err := factory()
	if err == nil && caption == nil {
		err = errors.New("voice caption: no renderer returned")
	}
	if err != nil {
		v.disableCaption(err)
		return
	}
	v.caption = caption
}

func (v *voiceDotView) clearCaption() {
	hadCaption := v.captionPresented != (voiceCaptionPresentation{}) || v.captionDraft != (voiceInterimDraft{})
	v.captionDraft = voiceInterimDraft{}
	v.captionToken = bridge.SessionToken{}
	v.captionFinalToken = bridge.SessionToken{}
	v.captionFadeStarted = time.Time{}
	v.captionPresented = voiceCaptionPresentation{}
	if hadCaption && v.caption != nil {
		if err := v.caption.Hide(); err != nil {
			v.disableCaption(err)
		}
	}
}

func (v *voiceDotView) disableCaption(err error) {
	if err == nil {
		return
	}
	if v.captionErr == nil {
		log.Printf("voice caption unavailable: %v", err)
	}
	v.captionErr = err
	if v.caption != nil {
		_ = v.caption.Hide()
	}
}
