// [INPUT] Active Core token, frozen source and live text subscription.
// [OUTPUT] Source-scoped captions, metering and final presentation.
// [POS] Main-thread voice presentation.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"log"
	"math"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/dotscope"
	"mimac.local/mimac/internal/platform/siriglass"
	"mimac.local/mimac/internal/pluginrt"
)

// This is a render snapshot. Core and the existing PCM owner remain the only
// sources of session identity, phase and input level.
type voiceOverlayFrame struct {
	Visible            bool
	Token              bridge.SessionToken
	Phase              bridge.Phase
	Label              string
	DB                 float32
	CenteredRMS        float32
	Spectrum           siriglass.Spectrum
	Input              siriglass.InputState
	DismissDot         bool // Native IME released; its editor can still be settling.
	DotAtBottom        bool
	DotSaturationSet   bool
	DotSaturation      float32 // 0..2.5 multiplier when DotSaturationSet; default 1.0.
	DotRecordingWidth  int     // 40..280 pt; 0 uses default 112 pt.
	DotProcessingWidth int     // 26..280 pt; 0 uses default 76 pt.
	DotHeight          int     // 14..40 pt; 0 uses default 26 pt.
	ShowLiveText       bool
	InterimStable      string
	InterimTentative   string
	InterimClear       bool
}

func (f voiceOverlayFrame) dotSaturation() float32 {
	if f.DotSaturationSet {
		return f.DotSaturation
	}
	return dotscope.DefaultSaturation
}

func (f voiceOverlayFrame) dotDimensions() voiceDotDimensions {
	return normalizeVoiceDotDimensions(voiceDotDimensions{
		RecordingWidth:  f.DotRecordingWidth,
		ProcessingWidth: f.DotProcessingWidth,
		Height:          f.DotHeight,
	})
}

type voiceOverlayView interface {
	Update(voiceOverlayFrame) error
	Hide() error
	Close() error
}

type voiceOverlayState struct {
	pendingSelection   bool
	updated            bridge.SessionToken
	open               func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error)
	view               voiceOverlayView
	err                error // Optional display failure, never an audio/core failure.
	meter              voiceSpectrumState
	mode               voicePresentationMode
	selectedTool       *voiceTool
	providerToken      bridge.SessionToken
	providerCapability voiceToolLiveTextCapability
	interim            voiceInterimFeed
	interimToken       bridge.SessionToken // Main-thread owner for Begin/End; provider calls use the feed mutex.
	interimToolID      string              // Selected tool identity bound to this session's caption draft.
	captionToken       bridge.SessionToken // One Core session owns the cached drain projection.
	captionDraft       voiceInterimDraft
	captionClear       bool
	captionSealed      bool // The release snapshot was captured and draft sources stopped.
	markedText         *voiceMarkedTextWatch
	watchMarked        func(context.Context, func(string), func(textoutput.MarkedTextWatchStatus)) // Test seam.
	voicePrompt        voicePromptPresentation
}

type voiceMarkedTextWatch struct {
	token          bridge.SessionToken
	toolID         string
	cancel         context.CancelFunc
	localCaptions  *applecaptions.Consumer
	status         atomic.Uint32
	reportedStatus atomic.Uint32
}

const voicePresentationPlugin = "voice-presentation"

func (s *shell) voicePresentationManifest() pluginrt.Manifest {
	return pluginrt.Manifest{ID: voicePresentationPlugin, Start: func() (pluginrt.StopFunc, error) {
		s.voiceOverlay.meter.setEnabled(s.voiceOverlay.err == nil && s.voiceOverlay.mode == voicePresentationMiMacSphere)
		return func() error {
			s.voiceOverlay.meter.setEnabled(false)
			return s.releaseVoiceOverlay()
		}, nil
	}}
}

func (s *shell) voicePresentationActive() bool {
	return s.plugins != nil && s.plugins.Active(voicePresentationPlugin)
}

func (s *shell) applyVoicePresentationSelection() {
	if s.closing || s.installQuitPending || s.recordedQuitPending || s.audioQuitPending || s.audioQuitReady || s.voiceOverlay.pendingSelection {
		return
	}
	if s.plugins.AfterLifecycle(func() {
		s.voiceOverlay.pendingSelection = false
		s.applyVoicePresentationSelection()
	}) {
		s.voiceOverlay.pendingSelection = true
		return
	}
	if err := s.plugins.Failure(voicePresentationPlugin); err != nil {
		s.recordVoiceOverlayError(err)
		return
	}
	s.updateVoicePresentationSelection(s.selectedVoiceTool())
	s.renderVoiceOverlay()
}

func (s *shell) updateVoicePresentationSelection(tool *voiceTool) {
	s.voiceOverlay.selectedTool = tool
	s.configureVoiceInterim()
	if s.plugins == nil {
		return
	}
	mode := s.preferencesState.value.voicePresentationForTool(tool)
	if mode != s.voiceOverlay.mode {
		// A healthy local-to-local swap keeps the already leased target prompt
		// hidden for this same Core session. Other transitions retire that lease.
		localToLocal := isLocalVoicePresentation(s.voiceOverlay.mode) && isLocalVoicePresentation(mode) &&
			s.voicePresentationActive() && s.voiceOverlay.err == nil && !s.closing && !s.preferencesState.loadFailed
		var err error
		if localToLocal {
			err = s.releaseVoiceOverlayView()
		} else {
			err = s.releaseVoiceOverlay()
		}
		if err != nil {
			// A failed replacement cannot claim that the local surface still
			// covers the target prompt.
			s.stopVoicePromptPresentation()
			s.recordVoiceOverlayError(err)
			return
		}
		s.voiceOverlay.mode = mode
		s.voiceOverlay.err = nil
		s.report.VoiceOverlayError = ""
	}
	local := isLocalVoicePresentation(mode)
	if !local || s.preferencesState.loadFailed || s.closing {
		s.stopVoicePresentation()
		return
	}
	if !s.voicePresentationActive() {
		err := s.plugins.Enable(voicePresentationPlugin)
		code := "ok"
		if err != nil {
			code = "failed"
		}
		log.Printf("voice overlay mode=%s active=%t enable=%s", mode, s.voicePresentationActive(), code)
		s.recordVoiceOverlayError(err)
	} else {
		s.voiceOverlay.meter.setEnabled(s.voiceOverlay.err == nil && mode == voicePresentationMiMacSphere)
	}
}

func isLocalVoicePresentation(mode voicePresentationMode) bool {
	return mode == voicePresentationMiMacSphere || mode == voicePresentationDotBar
}

func (s *shell) stopVoicePresentation() {
	if s.plugins.AfterLifecycle(s.stopVoicePresentation) {
		return
	}
	s.stopVoicePromptPresentation()
	s.endVoiceInterim()
	s.voiceOverlay.interim.SetEnabled(false)
	s.clearVoiceCaptionState()
	if s.voicePresentationActive() {
		s.recordVoiceOverlayError(s.plugins.Disable(voicePresentationPlugin))
	}
}

// Subscriptions, frame updates and final receipts must agree even when the
// global preference stays on across a change of recognizer.
func (s *shell) voiceLiveTextEnabled(tool *voiceTool) bool {
	p := &s.preferencesState
	if s.closing || p.loadFailed || !p.value.ShowLiveText || p.value.voicePresentationForTool(tool) != voicePresentationDotBar {
		return false
	}
	// A provider can change in place while the previous stream drains.
	if tool != nil && tool.id == openAISpeechToolID && s.coordinator != nil && s.coordinator.core != nil {
		snap := s.coordinator.core.Snapshot()
		if snap.HasSession && snap.Session.Token == s.voiceOverlay.providerToken {
			return s.voiceOverlay.providerCapability == voiceToolLiveTextSupported
		}
	}
	supported, _ := voiceToolLiveTextSetting(tool)
	return supported
}

func (s *shell) configureVoiceInterim() {
	state := &s.voiceOverlay
	enabled := s.voiceLiveTextEnabled(s.selectedVoiceTool())
	state.interim.SetEnabled(enabled)
	if !enabled {
		s.endVoiceInterim()
		if p := s.historyObserved; p != nil && p.relay == nil && !p.text && s.clipboardPress != p {
			s.stopHistoryObservation()
		}
		s.clearVoiceCaptionState()
	}
}

func (s *shell) resetVoiceCaptionState() {
	state := &s.voiceOverlay
	state.captionToken = bridge.SessionToken{}
	state.captionDraft = voiceInterimDraft{}
	state.captionClear = false
	state.captionSealed = false
}

func (s *shell) clearVoiceCaptionState() {
	s.resetVoiceCaptionState()
	if view, ok := s.voiceOverlay.view.(interface{ clearCaption() }); ok {
		view.clearCaption()
	}
}

func (s *shell) beginVoiceInterim(token bridge.SessionToken, toolID string) {
	state := &s.voiceOverlay
	if state.interimToken != token || state.interimToolID != toolID {
		s.stopVoiceMarkedTextWatch()
		state.interim.End(state.interimToken)
		state.interim.Begin(token)
		state.interimToken = token
		state.interimToolID = toolID
		if state.captionToken == token {
			state.captionDraft = voiceInterimDraft{}
			state.captionClear = true
		}
	}
}

func (s *shell) endVoiceInterim() {
	state := &s.voiceOverlay
	if c := s.audioSession.localCaptionFor(state.interimToken); c != nil {
		c.Stop(applecaptions.Disabled)
	}
	s.stopVoiceMarkedTextWatch()
	state.interim.End(state.interimToken)
	state.interimToken = bridge.SessionToken{}
	state.interimToolID = ""
}

// The global snapshot can describe another connected device. Use the same
// frozen press as desktop delivery, including while the remote is retiring.
func (s *shell) voiceRouteMatches(token bridge.SessionToken) bool {
	if p := s.desktopPress; p != nil {
		if p.token != token || !s.desktopAllowed(p) {
			return false
		}
		if p.source.system != nil {
			return true
		}
	}
	if h := s.audioSession; h != nil {
		if p, ok := h.planFor(token); ok && p.system != nil {
			return s.pressTargetMatches(token, s.selectedVoiceTool())
		}
	}
	if s.liveAudio.toolID == "" {
		return true
	}
	return s.currentVoiceTool == s.liveAudio.toolID && s.remoteVoiceDeviceMatches(token.Device())
}

func (s *shell) syncVoiceMarkedTextWatch(token bridge.SessionToken, tool *voiceTool) {
	state := &s.voiceOverlay
	if !voiceToolUsesNativeMarkedText(tool) || !s.pressTargetMatches(token, tool) {
		if state.markedText != nil {
			s.stopVoiceMarkedTextWatch()
			state.interim.Publish(token, "", "")
		}
		return
	}
	if p := s.relayPress; p != nil && p.token == token && p.capture != nil {
		s.stopVoiceMarkedTextWatch()
		return
	}
	if p := s.historyObserved; p != nil && p.token == token && p.observed.Err() == nil {
		s.stopVoiceMarkedTextWatch()
		return
	}
	local := s.audioSession.localCaptionFor(token)
	if current := state.markedText; current != nil && current.token == token && current.toolID == tool.id && current.localCaptions == local {
		return
	}
	s.stopVoiceMarkedTextWatch()
	ctx, cancel := context.WithCancel(context.Background())
	watch := &voiceMarkedTextWatch{token: token, toolID: tool.id, cancel: cancel, localCaptions: local}
	state.markedText = watch
	observe := state.watchMarked
	if observe == nil {
		observe = textoutput.WatchMarkedTextWithStatus
		if local != nil {
			observe = func(ctx context.Context, draft func(string), status func(textoutput.MarkedTextWatchStatus)) {
				textoutput.WatchMarkedTextWithEligibility(ctx, draft, status, local.SetEligible)
			}
		}
	}
	observe(ctx, func(draft string) {
		// This observer owns display only. The IME can revise every word and
		// retains sole ownership of the final edit.
		state.interim.publish(ctx, token, "", draft)
	}, func(status textoutput.MarkedTextWatchStatus) {
		if ctx.Err() == nil {
			watch.status.Store(uint32(status))
		}
	})
}

func (s *shell) traceVoiceMarkedTextStatus(snapshot bridge.Snapshot) {
	watch := s.voiceOverlay.markedText
	if watch == nil || watch.token != snapshot.Session.Token || watch.toolID != s.liveAudio.toolID {
		return
	}
	status := textoutput.MarkedTextWatchStatus(watch.status.Load())
	if status == textoutput.MarkedTextWatchNone || watch.reportedStatus.Swap(uint32(status)) == uint32(status) {
		return
	}
	press := snapshot.Session.Press
	traceVoiceCaptionMarkedStatus(snapshot.Session.Token.Device().Generation(), press.PressID(), snapshot.Session.Token.ID(), status)
}

func (s *shell) stopVoiceMarkedTextWatch() {
	state := &s.voiceOverlay
	watch := state.markedText
	state.markedText = nil
	if watch == nil {
		return
	}
	if watch.cancel != nil {
		watch.cancel()
	}
}

func (s *shell) voiceOverlayFrameAt(now time.Time) voiceOverlayFrame {
	dims := s.preferencesState.value.effectiveDotDimensions()
	frame := voiceOverlayFrame{
		DB: -60, DotAtBottom: s.preferencesState.value.DotAtBottom,
		DotSaturationSet:   s.preferencesState.value.DotSaturationSet,
		DotSaturation:      float32(s.preferencesState.value.DotSaturation),
		DotRecordingWidth:  dims.RecordingWidth,
		DotProcessingWidth: dims.ProcessingWidth,
		DotHeight:          dims.Height,
	}
	if !s.voicePresentationActive() || s.voiceOverlay.err != nil || s.closing ||
		s.powerInputBlocked() || s.coordinator == nil ||
		s.audioSession == nil || s.audioSession.runtime == nil {
		s.endVoiceInterim()
		s.clearVoiceCaptionState()
		frame.InterimClear = true
		return frame
	}
	tool := s.selectedVoiceTool()
	frame.ShowLiveText = s.voiceLiveTextEnabled(tool)
	snapshot := s.coordinator.core.Snapshot()
	if (s.remoteState.stopPending || s.liveAudio.retiring) && (!snapshot.HasSession || s.audioSession.system == nil || s.audioSession.system.device != snapshot.Session.Token.Device()) {
		s.endVoiceInterim()
		s.clearVoiceCaptionState()
		frame.InterimClear = true
		return frame
	}
	if !snapshot.HasSession {
		if p := s.relayPress; p != nil && s.desktopAllowed(p) && p.capture != nil && p.awaitingCommit.Load() &&
			s.voiceRouteMatches(p.token) && s.voiceOverlay.mode == voicePresentationDotBar {
			frame.Visible, frame.Token, frame.Phase = true, p.token, bridge.PhaseDraining
			frame.InterimClear = true
			return frame
		}
		s.endVoiceInterim()
		// The dot view owns any accepted final through its existing exit
		// animation. No session means the host releases its cached draft now.
		s.resetVoiceCaptionState()
		frame.InterimClear = true
		return frame
	}
	if p := s.desktopPress; p != nil && (p.token != snapshot.Session.Token || !s.desktopAllowed(p)) {
		return frame
	}
	phase := presentVoiceSession(snapshot)
	if phase.phase == "" {
		s.endVoiceInterim()
		s.clearVoiceCaptionState()
		frame.InterimClear = true
		return frame
	}
	state := &s.voiceOverlay
	token := snapshot.Session.Token
	frame.Visible, frame.Token, frame.Label = true, token, phase.label
	frame.Phase = snapshot.Session.Phase
	routeMatches := s.voiceRouteMatches(token)
	if state.mode == voicePresentationDotBar && frame.Phase == bridge.PhaseDraining &&
		routeMatches && s.liveAudio.toolID != "" && voiceToolUsesNativeMarkedText(tool) &&
		(s.relayPress == nil || s.relayPress.token != token || s.relayPress.capture == nil) {
		s.endVoiceInterim()
		s.resetVoiceCaptionState()
		frame.DismissDot, frame.InterimClear = true, true
		return frame
	}
	if state.captionToken != token {
		s.resetVoiceCaptionState()
		state.captionToken = token
	}
	if frame.ShowLiveText && frame.Phase == bridge.PhaseDraining && tool.liveText == voiceToolLiveTextNeedsModel {
		view, ok := state.view.(*voiceDotView)
		frame.ShowLiveText = ok && view.previewShown(token)
	}
	if frame.ShowLiveText && routeMatches {
		if snapshot.Session.Phase == bridge.PhaseDraining {
			if !state.captionSealed {
				draft := state.interim.Snapshot(token)
				cacheVoiceCaptionDraft(state, draft)
				state.captionSealed = true
				s.endVoiceInterim()
			}
			frame.InterimStable, frame.InterimTentative = state.captionDraft.Stable, state.captionDraft.Tentative
			frame.InterimClear = state.captionClear
		} else {
			state.captionSealed = false
			toolID := ""
			if tool != nil {
				toolID = tool.id
			}
			s.beginVoiceInterim(token, toolID)
			if press := s.historyObserved; press != nil && press.token == token && press.relay != nil && press.capture == nil {
				state.interim.requireRelayFocus(token)
			}
			s.syncVoiceMarkedTextWatch(token, tool)
			s.traceVoiceMarkedTextStatus(snapshot)
			draft := state.interim.Snapshot(token)
			cacheVoiceCaptionDraft(state, draft)
			frame.InterimStable, frame.InterimTentative = state.captionDraft.Stable, state.captionDraft.Tentative
			frame.InterimClear = state.captionClear
		}
	} else {
		s.endVoiceInterim()
		s.clearVoiceCaptionState()
		frame.InterimClear = true
	}
	frame.Input = siriglass.InputState{
		IsRecording:            snapshot.Session.Phase == bridge.PhaseCapturing,
		HasVoiceInputOwnership: snapshot.HasSession,
	}
	if s.voiceOverlay.mode == voicePresentationMiMacSphere && (frame.Phase == bridge.PhaseCapturing || frame.Phase == bridge.PhaseDraining) {
		frame.Spectrum = s.voiceOverlay.meter.snapshot(frame.Token, now)
	}
	level := presentVoiceInput(snapshot, s.coordinator.audio)
	if level == nil || level.RMS < 0 || math.IsNaN(float64(level.RMS)) || math.IsInf(float64(level.RMS), 0) ||
		now.Before(level.ObservedAt) || now.Sub(level.ObservedAt) > 100*time.Millisecond {
		return frame
	}
	if s.voiceOverlay.mode == voicePresentationDotBar {
		frame.CenteredRMS = level.CenteredRMS
	} else if level.RMS > 0 {
		frame.DB = float32(max(-60, min(0, 20*math.Log10(float64(level.RMS)))))
	}
	return frame
}

func cacheVoiceCaptionDraft(state *voiceOverlayState, draft voiceInterimDraft) {
	if draft.Clear {
		state.captionDraft = voiceInterimDraft{}
		state.captionClear = true
		return
	}
	if draft.Stable != "" || draft.Tentative != "" {
		state.captionDraft = voiceInterimDraft{Stable: draft.Stable, Tentative: draft.Tentative}
		state.captionClear = false
	}
}

// The native constructor creates a hidden panel. Only Update may present it.
func (s *shell) ensureVoiceOverlayView() bool {
	state := &s.voiceOverlay
	if state.view == nil {
		if state.open == nil {
			return false
		}
		log.Printf("voice overlay mode=%s open", state.mode)
		view, err := state.open(func() voiceOverlayFrame { return s.voiceOverlayFrameAt(time.Now()) }, s.failVoiceOverlay)
		state.view = view // A failing constructor can still own a native handle.
		if err == nil && view == nil {
			err = errors.New("voice overlay: no renderer returned")
		}
		if err != nil {
			s.failVoiceOverlay(err)
			return false
		}
	}
	return true
}

func (s *shell) syncVoiceOverlay() {
	if !s.closing {
		tool := s.selectedVoiceTool()
		// A cloud provider change can update capabilities on the same tool.
		if s.voiceOverlay.interim.PartialsEnabled() != s.voiceLiveTextEnabled(tool) {
			s.configureVoiceInterim()
			if s.preferencesForm != nil {
				s.syncPreferencesForm()
			}
		}
	}
	s.renderVoiceOverlay()
}

func (s *shell) renderVoiceOverlay() {
	state := &s.voiceOverlay
	if s.closing || !s.voicePresentationActive() || state.err != nil || state.open == nil {
		s.stopVoicePromptPresentation()
		return
	}
	frame := s.voiceOverlayFrameAt(time.Now())
	if !frame.Visible {
		// Normal session end still belongs to the target presentation adapter.
		s.syncVoicePromptPresentation(frame)
		if state.view != nil {
			if err := state.view.Hide(); err != nil {
				s.failVoiceOverlay(err)
			}
		}
		return
	}
	if !s.ensureVoiceOverlayView() {
		return
	}
	if err := state.view.Update(frame); err != nil {
		s.failVoiceOverlay(err)
		return
	}
	if state.updated != frame.Token {
		state.updated = frame.Token
		log.Printf("voice overlay mode=%s token=%d update", state.mode, frame.Token.ID())
	}
	// Keep the target's recognition-window discovery independent from input
	// delivery, and don't suppress its prompt unless the local surface for
	// this same frame actually rendered successfully.
	s.syncVoicePromptPresentation(frame)
}

// Report an explicit outcome only to renderers that can present it.
func (s *shell) finishVoiceOverlay(token bridge.SessionToken, failed bool) {
	if p := s.desktopPress; p != nil && (p.token != token || !s.desktopAllowed(p)) {
		return
	}
	s.finishVoicePromptPresentation(token)
	if view, ok := s.voiceOverlay.view.(interface {
		finish(bridge.SessionToken, bool, time.Time)
	}); ok {
		view.finish(token, failed, time.Now())
	}
}

// presentDictationFinal accepts one authoritative final for the exact live
// Core token. It projects text only; insertion and history remain owned by the
// existing delivery and retention paths. Call this on the UI thread before
// finishing the corresponding overlay.
func (s *shell) presentDictationFinal(token bridge.SessionToken, text string) {
	if p := s.desktopPress; p != nil && (p.token != token || !s.desktopAllowed(p)) {
		return
	}
	state := &s.voiceOverlay
	tool := s.selectedVoiceTool()
	if token == (bridge.SessionToken{}) || token.ID() == 0 || text == "" || !s.voiceLiveTextEnabled(tool) ||
		state.err != nil || !s.voicePresentationActive() {
		return
	}
	// A model-dependent stream may provide only a final. In that case
	// there is no live preview for the final to replace.
	if tool.liveText == voiceToolLiveTextNeedsModel {
		view, ok := state.view.(*voiceDotView)
		if !ok || !view.previewShown(token) {
			return
		}
	}
	draft, valid := boundVoiceInterim(text, "")
	if !valid || draft.Clear || draft.Stable == "" {
		return
	}
	if s.coordinator == nil || s.coordinator.core == nil {
		return
	}
	snapshot := s.coordinator.core.Snapshot()
	p := s.relayPress
	captureFinal := p != nil && p.capture != nil && p.token == token && p.awaitingCommit.Load() &&
		(!snapshot.HasSession || (snapshot.Session.Token == token && snapshot.Session.Phase == bridge.PhaseDraining))
	if !captureFinal && (!snapshot.HasSession || snapshot.Session.Token != token || snapshot.Session.Phase != bridge.PhaseDraining ||
		voiceToolUsesNativeMarkedText(tool)) {
		return
	}
	routeMatches := s.voiceRouteMatches(token)
	if !routeMatches {
		return
	}
	view, ok := state.view.(interface {
		presentFinal(bridge.SessionToken, string) bool
	})
	if !ok || !view.presentFinal(token, draft.Stable) {
		return
	}
	if state.captionToken != token {
		s.resetVoiceCaptionState()
		state.captionToken = token
	}
	state.captionDraft = draft
	state.captionClear = false
	if !state.captionSealed {
		state.captionSealed = true
	}
	// Final text is terminal for this token; stop draft sources without
	// changing the Core phase or waiting for an editor commit.
	s.endVoiceInterim()
}

func (s *shell) failVoiceOverlay(err error) {
	if err == nil {
		return
	}
	s.recordVoiceOverlayError(errors.Join(err, s.releaseVoiceOverlay()))
}

func (s *shell) recordVoiceOverlayError(err error) {
	if err == nil {
		return
	}
	if s.voiceOverlay.err == nil {
		log.Printf("voice overlay mode=%s unavailable", s.voiceOverlay.mode)
	}
	s.voiceOverlay.err = err
	s.voiceOverlay.meter.setEnabled(false)
	s.report.VoiceOverlayError = err.Error()
}

func (s *shell) releaseVoiceOverlay() error {
	s.stopVoicePromptPresentation()
	return s.releaseVoiceOverlayView()
}

func (s *shell) releaseVoiceOverlayView() error {
	s.endVoiceInterim()
	s.voiceOverlay.interim.Clear()
	s.clearVoiceCaptionState()
	view := s.voiceOverlay.view
	if view == nil {
		return nil
	}
	hideErr := view.Hide() // Stop presentation before attempting native cleanup.
	closeErr := view.Close()
	if closeErr == nil {
		s.voiceOverlay.view = nil
	}
	return errors.Join(hideErr, closeErr)
}

func (s *shell) closeVoiceOverlay() {
	s.recordVoiceOverlayError(s.releaseVoiceOverlay())
	s.waitVoicePromptPresentationRestore()
}
