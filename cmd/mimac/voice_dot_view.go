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

type voiceDotView struct {
	window                    *mygo.Window
	read                      func() voiceOverlayFrame
	model                     *dotscope.Model
	renderer                  *dotscope.Renderer
	caption                   voiceCaptionView
	newCaption                func() (voiceCaptionView, error)
	captionErr                error // Optional subtitle failure never disables the dot HUD.
	captionDraft              voiceInterimDraft
	captionToken              bridge.SessionToken
	captionFinalToken         bridge.SessionToken
	captionFadeStarted        time.Time
	captionBounds             mygo.Rectangle
	hudBounds, screenBounds   mygo.Rectangle
	dotDims, appliedDims      voiceDotDimensions
	token                     bridge.SessionToken
	epoch, previousPaint      time.Time
	started, submitted, ended bool
	finishedSuccessfully      bool
	visible, closed, reduce   bool
	bottom                    bool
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
	v := &voiceDotView{read: read, model: model, renderer: renderer, newCaption: newVoiceCaptionView}
	v.window = mygo.NewWindow(mygo.WindowOptions{
		Title: "点阵语音条", Width: voiceDotWidth, Height: voiceDotHeight,
		UseContentSize: true, Panel: true, PanelPointerOnly: true, IgnoreMouseEvents: true,
		Frameless: true, Transparent: true, Hidden: true, DisableResize: true, DisableShadow: true,
		Content: ui.View(v.draw),
	})
	return v, nil
}

func (v *voiceDotView) Update(frame voiceOverlayFrame) error {
	if v.closed || v.window.IsDestroyed() {
		return errors.New("voice dots: view is closed")
	}
	if !frame.Visible {
		return v.Hide()
	}
	now := time.Now()
	dims := frame.dotDimensions()
	v.syncDimensions(dims)
	if !v.visible || v.token != frame.Token || v.bottom != frame.DotAtBottom || v.dotDims != dims {
		v.selectToken(frame.Token, now)
		display := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
		if display.WorkArea.Width > 0 {
			v.hudBounds, v.screenBounds = voiceDotHUDBoundsForDimensions(display.Bounds, display.WorkArea, frame.DotAtBottom, dims)
			v.window.SetBounds(v.hudBounds)
		}
		v.bottom = frame.DotAtBottom
		v.dotDims = dims
	}
	if frame.Phase == bridge.PhaseDraining {
		v.submit(now)
	}
	if !v.visible {
		v.visible = true
		v.window.ShowInactive()
	}
	if frame.ShowLiveText {
		v.ensureCaption()
	}
	v.syncCaption(frame, time.Now())
	v.window.Invalidate()
	return nil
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
// callback so a fast text delivery still uses the model's processing dwell.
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
	changed := v.captionFinalToken != token || v.captionDraft.Stable != text || v.captionDraft.Tentative != "" ||
		!v.captionFadeStarted.IsZero()
	v.captionDraft = voiceInterimDraft{Stable: text}
	v.captionToken = token
	v.captionFinalToken = token
	v.captionFadeStarted = time.Time{}
	bounds := voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, v.bottom, normalizeVoiceDotDimensions(v.dotDims).Height)
	changed = changed || v.captionBounds != bounds
	v.ensureCaption()
	if changed && v.caption != nil {
		if err := v.caption.Update(v.captionDraft.Stable, "", bounds, 1); err != nil {
			v.disableCaption(err)
		} else {
			v.captionBounds = bounds
		}
	}
	if changed && v.window != nil && !v.window.IsDestroyed() {
		v.window.Invalidate()
	}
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
	v.reduce = reduce
	dt := voiceDotPeriod
	if !v.previousPaint.IsZero() {
		dt = now.Sub(v.previousPaint)
	}
	v.previousPaint = now
	if frame.Visible {
		v.syncDimensions(frame.dotDimensions())
		v.selectToken(frame.Token, now)
		if !v.ended {
			v.start(now)
			switch frame.Phase {
			case bridge.PhaseCapturing:
				v.model.Meter(frame.CenteredRMS)
			case bridge.PhaseDraining:
				v.submit(now)
			}
		}
	} else if !v.ended && v.started {
		// External input methods do not acknowledge a transcript. Fade away
		// when their audio owner retires, using the model's neutral exit.
		v.retire(now)
	}
	return v.model.Step(v.seconds(now), float32(dt.Seconds()), reduce)
}

func (v *voiceDotView) draw(c *ui.Context) {
	reduce := c.Preferences().ReduceMotion
	c.Root().Background(ui.Transparent).Draw(func(p *ui.Painter, bounds ui.Rect) {
		if v.closed || !v.visible {
			return
		}
		now := time.Now()
		frame := v.read()
		continues := v.advance(now, frame, reduce)
		captionFading := v.syncCaption(frame, now)
		if !continues {
			if captionFading {
				p.AnimationFrameRate(60)
				return
			}
			v.clearCaption()
			v.visible = false
			v.previousPaint = time.Time{}
			v.token = bridge.SessionToken{}
			v.finishedSuccessfully = false
			v.window.Hide()
			return
		}
		// The live dots use a dark plate in either system appearance.
		snapshot := v.model.Snapshot()
		plateHeight := snapshot.Pose.Height
		if plateHeight <= 0 {
			plateHeight = float32(frame.dotDimensions().Height)
		}
		panelHeight := int(math.Round(float64(bounds.H)))
		topOffset := voiceDotPlateTopOffsetForHeight(v.bottom, panelHeight, int(math.Round(float64(plateHeight))))
		plateCenterY := float32(topOffset) + plateHeight/2
		halfDrawH := max(plateCenterY, bounds.H-plateCenterY)
		drawBounds := ui.Rect{X: bounds.X, Y: plateCenterY - halfDrawH, W: bounds.W, H: 2 * halfDrawH}
		v.renderer.DrawWithSaturation(p, drawBounds, snapshot, true, frame.dotSaturation())
		// Ask the display clock only while the plate is moving or listening.
		// The software fallback and reduced motion use fewer redraws.
		if reduce || !p.Accelerated() {
			p.AnimationFrameRate(20)
		} else {
			p.AnimationFrameRate(60)
		}
	})
}

func (v *voiceDotView) Hide() error {
	// The dot may finish its neutral exit on the next paint, but text is never
	// retained after the active voice owner disappears. A confirmed final
	// remains for its existing short caption fade on either neutral or success exit.
	if v.captionFinalToken == (bridge.SessionToken{}) || v.captionFinalToken != v.token {
		v.clearCaption()
	}
	return nil
}

func (v *voiceDotView) Close() error {
	if v == nil {
		return nil
	}
	var err error
	if !v.closed {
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
	if frame.Visible {
		plateHeight := frame.dotDimensions().Height
		if v.captionToken != (bridge.SessionToken{}) && v.captionToken != frame.Token {
			v.clearCaption()
		}
		if v.captionFinalToken == frame.Token {
			bounds := voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, frame.DotAtBottom, plateHeight)
			if v.captionDraft.Stable != "" && v.caption != nil && bounds != v.captionBounds {
				if err := v.caption.Update(v.captionDraft.Stable, "",
					bounds, 1); err != nil {
					v.disableCaption(err)
				} else {
					v.captionBounds = bounds
				}
			}
			return false
		}
		if strings.TrimSpace(frame.InterimStable) == "" && strings.TrimSpace(frame.InterimTentative) == "" {
			// A preference change can move the HUD between partial updates.
			// Keep the last nonblank preview anchored to its new side.
			if v.captionDraft.Stable != "" || v.captionDraft.Tentative != "" {
				v.ensureCaption()
				if v.caption != nil {
					if err := v.caption.Update(v.captionDraft.Stable, v.captionDraft.Tentative,
						voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, frame.DotAtBottom, plateHeight), 1); err != nil {
						v.disableCaption(err)
					}
				}
			}
			return false // Blank first updates do not erase words already shown.
		}
		v.captionDraft = voiceInterimDraft{Stable: frame.InterimStable, Tentative: frame.InterimTentative}
		v.captionToken = frame.Token
		v.captionFadeStarted = time.Time{}
		v.ensureCaption()
		if v.caption == nil {
			return false
		}
		if err := v.caption.Update(v.captionDraft.Stable, v.captionDraft.Tentative,
			voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, frame.DotAtBottom, plateHeight), 1); err != nil {
			v.disableCaption(err)
		}
		return false
	}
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
	if v.caption == nil {
		return false
	}
	if err := v.caption.Update(v.captionDraft.Stable, v.captionDraft.Tentative,
		voiceCaptionBoundsForHUDHeight(v.hudBounds, v.screenBounds, frame.DotAtBottom, frame.dotDimensions().Height), opacity); err != nil {
		v.disableCaption(err)
		return false
	}
	return true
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
	v.captionDraft = voiceInterimDraft{}
	v.captionToken = bridge.SessionToken{}
	v.captionFinalToken = bridge.SessionToken{}
	v.captionFadeStarted = time.Time{}
	v.captionBounds = mygo.Rectangle{}
	if v.caption != nil {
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
