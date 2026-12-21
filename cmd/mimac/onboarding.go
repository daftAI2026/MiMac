// [INPUT] MyGo window events, setup progress, permission entry intent and readback.
// [OUTPUT] First-use steps, tray progress updates and workspace handoff.
// [POS] Host onboarding lifecycle. Update CLAUDE.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/platform/permissionguide"
	"mimac.local/mimac/internal/voicetools"
)

const (
	onboardingRecordVersion = 1
	onboardingRecordFile    = "onboarding.json"
)

type onboardingRecord struct {
	Version   int  `json:"version"`
	Started   bool `json:"started"`
	Completed bool `json:"completed"`
	Step      int  `json:"step,omitempty"`
}

func validOnboardingRecord(record onboardingRecord) bool {
	return record.Version == onboardingRecordVersion && record.Step >= int(onboardingStepWelcome) && record.Step < int(onboardingStepCount) && (!record.Completed || record.Started)
}

func readOnboardingRecord(path string) (onboardingRecord, bool, error) {
	if path == "" {
		return onboardingRecord{}, false, errors.New("onboarding: empty record path")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return onboardingRecord{}, false, nil
	}
	if err != nil {
		return onboardingRecord{}, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > 4096 {
		return onboardingRecord{}, true, errors.New("onboarding: unsupported record file")
	}
	file, err := os.Open(path)
	if err != nil {
		return onboardingRecord{}, true, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	var record onboardingRecord
	if err := decoder.Decode(&record); err != nil {
		return onboardingRecord{}, true, err
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF || !validOnboardingRecord(record) {
		return onboardingRecord{}, true, errors.New("onboarding: invalid record")
	}
	return record, true, nil
}

func writeOnboardingRecord(path string, record onboardingRecord) error {
	if path == "" || !validOnboardingRecord(record) {
		return errors.New("onboarding: invalid record")
	}
	return writeAtomicFile(path, ".onboarding-*", func(file *os.File) error {
		encoder := json.NewEncoder(file)
		encoder.SetIndent("", "  ")
		return encoder.Encode(record)
	})
}

type onboardingStep int8

type onboardingDeviceChoice uint8

const (
	onboardingDeviceRemote onboardingDeviceChoice = iota
	onboardingDeviceKeyboard
)

// Saved setup steps retain their original values for existing progress records.
const onboardingStepWelcome onboardingStep = -1

const (
	onboardingStepDevice onboardingStep = iota
	onboardingStepVoice
	onboardingStepPermissions
	onboardingStepCompletion
	onboardingStepCount
)

func onboardingStepAt(step int) onboardingStep {
	return onboardingStep(max(int(onboardingStepWelcome), min(step, int(onboardingStepCount)-1)))
}

func onboardingAdjacentStep(step onboardingStep, delta int) onboardingStep {
	return onboardingStepAt(int(step) + delta)
}

func shouldPresentOnboarding(record onboardingRecord, exists, legacyConfigurationExists bool, readErr error) bool {
	if exists && readErr == nil {
		return record.Started && !record.Completed
	}
	return !legacyConfigurationExists
}

func onboardingRecordForOpen(record onboardingRecord, exists, automaticFirstRun bool) (onboardingRecord, bool) {
	if exists || !automaticFirstRun {
		return record, false
	}
	return onboardingRecord{Version: onboardingRecordVersion, Started: true, Step: int(onboardingStepWelcome)}, true
}

func onboardingInitialStep(record onboardingRecord, automaticFirstRun bool, continuation permissionGuideContinuation) onboardingStep {
	if !automaticFirstRun && continuation.onboarding {
		return onboardingStepPermissions
	}
	if automaticFirstRun && validOnboardingRecord(record) && record.Started && !record.Completed {
		return onboardingStepAt(record.Step)
	}
	return onboardingStepWelcome
}

func onboardingRecordForStep(record onboardingRecord, step onboardingStep, automaticFirstRun bool) (onboardingRecord, bool) {
	if !automaticFirstRun || !validOnboardingRecord(record) || !record.Started || record.Completed || step < onboardingStepWelcome || step >= onboardingStepCount || record.Step == int(step) {
		return record, false
	}
	record.Step = int(step)
	return record, true
}

type onboardingState struct {
	window                 *mygo.Window
	completionIcon         *ui.Bitmap
	permissionIcon         *ui.Bitmap
	step                   onboardingStep
	deviceChoice           onboardingDeviceChoice
	record                 onboardingRecord
	recordPath             string
	persistProgress        bool
	errorText              string
	permissionSnapshot     permissionGuideSnapshot
	permissionGuideOpened  bool
	permissionActionTaken  bool
	toolLocations          map[string]voicetools.State
	toolLocationErrors     map[string]bool
	toolLocationGeneration uint64
	toolLocationCancel     context.CancelFunc
	showOnboardingOnLaunch bool
}

func (s *shell) shouldPresentInitialOnboarding() bool {
	path, err := hostDataPath(onboardingRecordFile)
	if err != nil {
		return s.shouldPresentFirstRunSettings()
	}
	record, exists, readErr := readOnboardingRecord(path)
	return shouldPresentOnboarding(record, exists, !s.shouldPresentFirstRunSettings(), readErr)
}

// showOnboarding is an explicit menu action. It can restart a completed guide
// without changing any device, plugin, mapping, or voice-tool owner.
func (s *shell) showOnboarding() { s.openOnboarding(false, permissionGuideContinuation{}) }

func (s *shell) openOnboarding(automaticFirstRun bool, continuation permissionGuideContinuation) {
	if s.closing {
		return
	}
	if s.onboarding.window != nil && !s.onboarding.window.IsDestroyed() {
		s.onboarding.window.Show()
		s.onboarding.window.Focus()
		return
	}
	s.onboarding.step = onboardingStepWelcome
	s.onboarding.deviceChoice = onboardingDeviceRemote
	if s.keyboardSettings().Intent != inputIntentOff {
		s.onboarding.deviceChoice = onboardingDeviceKeyboard
	}
	s.onboarding.persistProgress = automaticFirstRun
	s.onboarding.errorText = ""
	s.onboarding.permissionGuideOpened = false
	s.onboarding.permissionActionTaken = false
	s.onboarding.toolLocations = nil
	s.onboarding.toolLocationErrors = nil
	s.onboarding.recordPath, _ = hostDataPath(onboardingRecordFile)
	if s.onboarding.recordPath == "" {
		s.onboarding.errorText = "无法读取首次设置进度；本次仍可继续"
		s.onboarding.record = onboardingRecord{Version: onboardingRecordVersion, Started: true, Step: int(onboardingStepWelcome)}
	} else {
		record, exists, err := readOnboardingRecord(s.onboarding.recordPath)
		if err != nil {
			s.onboarding.errorText = "无法读取首次设置进度；本次仍可继续，完成时会尝试重新保存"
			s.onboarding.record = onboardingRecord{Version: onboardingRecordVersion, Started: true, Step: int(onboardingStepWelcome)}
		} else {
			s.onboarding.record, _ = onboardingRecordForOpen(record, exists, automaticFirstRun)
			if _, needsWrite := onboardingRecordForOpen(record, exists, automaticFirstRun); needsWrite {
				if writeErr := writeOnboardingRecord(s.onboarding.recordPath, s.onboarding.record); writeErr != nil {
					s.onboarding.errorText = "无法保存首次设置进度；本次仍可继续"
				}
			}
		}
	}
	s.onboarding.step = onboardingInitialStep(s.onboarding.record, automaticFirstRun, continuation)
	if s.onboarding.step == onboardingStepPermissions {
		s.publishPermissionGuideSnapshot(s.readPermissionGuideSnapshot())
	}
	inactive := permissionGuideResumesWithSettings(continuation, s.onboarding.step,
		s.onboarding.permissionSnapshot, permissionguide.SystemSettingsRunning)
	s.prepareOnboardingPresentation()
	window := mygo.NewWindow(mygo.WindowOptions{
		Title: mygo.App.Name() + " 首次设置", Width: windowWidth, Height: windowHeight,
		MinWidth: windowMinWidth, MinHeight: windowMinHeight, Hidden: inactive,
		TitleBarStyle: mygo.TitleBarHidden, TrafficLightPosition: &mygo.Point{X: trafficLightInset, Y: trafficLightInset},
		Content: ui.View(s.onboardingView),
	})
	s.onboarding.window = window
	s.updateTrayMenu()
	window.OnHide(func() { s.closeSheetFor(window) })
	window.OnClose(func(e *mygo.CloseEvent) { s.closeSheetFor(window) })
	window.OnFocus(func() {
		if !s.closing && s.onboarding.window == window {
			s.prepareOnboardingPresentation()
			s.refreshOnboardingChecks()
			if s.onboarding.step != onboardingStepPermissions {
				s.refreshRemotePermissions()
			}
			s.refreshOnboardingProjection()
		}
	})
	window.OnClosed(func() {
		if s.onboarding.window != window {
			return
		}
		s.stopOnboardingVoiceLocations()
		s.onboarding.completionIcon = nil
		s.onboarding.permissionIcon = nil
		s.onboarding.window = nil
		s.updateTrayMenu()
		if s.settingsModalID == keyboardSettingsModalID && s.keyboardModal.onboarding {
			s.closeSettingsModal()
		}
		if s.onboarding.permissionGuideOpened {
			s.onboarding.permissionGuideOpened = false
			s.closePermissionGuide()
		}
		if s.window == nil && (s.guideWindow == nil || s.guideWindow.IsDestroyed()) {
			s.releaseSettingsAssets()
		}
	})
	if inactive {
		window.ShowInactive()
		// Showing without activation still orders the window in front.
		// Keep the Settings list unobstructed when the companion card opens.
		window.Blur()
	}
	s.refreshOnboardingChecks()
}

func (s *shell) prepareOnboardingPresentation() {
	if s.onboarding.step == onboardingStepCompletion {
		s.prepareOnboardingCompletionArtwork()
	}
	if s.onboarding.step == onboardingStepPermissions {
		s.prepareOnboardingPermissionsArtwork()
	}
	s.preparePermissionGuideGrantedStyles()
	for _, dark := range []bool{false, true} {
		a := appAppearance(dark, s.preferencesState.value.TextSize)
		if s.onboarding.step == onboardingStepPermissions {
			s.symbolBitmap(symbolKey{name: "hand.raised.fill", dark: dark, size: onboardingPermissionIconSize, tint: a.theme.Background})
			s.symbolBitmap(symbolKey{name: "checkmark", dark: dark, size: 10, tint: ui.RGB(255, 255, 255)})
		}
		s.symbolBitmap(symbolKey{name: "arrow.left", dark: dark, size: settingsIconSize, tint: a.theme.Text})
		s.symbolBitmap(symbolKey{name: "arrow.right", dark: dark, size: settingsIconSize, tint: a.theme.Background})
		s.symbolBitmap(symbolKey{name: "checkmark", dark: dark, size: 28, tint: ui.RGB(255, 255, 255)})
	}
}

func (s *shell) closeOnboarding() {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	s.onboarding.window.Close()
}

func (s *shell) moveOnboarding(delta int) {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	s.closeSheetFor(s.onboarding.window)
	if s.onboarding.step == onboardingStepDevice && delta > 0 && !s.saveOnboardingDeviceChoice() {
		s.invalidateOnboardingWindow()
		return
	}
	step := onboardingAdjacentStep(s.onboarding.step, delta)
	if step == s.onboarding.step {
		return
	}
	if s.onboarding.step == onboardingStepVoice {
		s.stopOnboardingVoiceLocations()
	}
	if step == onboardingStepCompletion && s.onboarding.permissionGuideOpened {
		s.onboarding.permissionGuideOpened = false
		s.closePermissionGuide()
	}
	s.onboarding.step = step
	if step == onboardingStepCompletion || step == onboardingStepPermissions {
		s.prepareOnboardingPresentation()
	}
	s.onboarding.errorText = ""
	if next, needsWrite := onboardingRecordForStep(s.onboarding.record, step, s.onboarding.persistProgress); needsWrite {
		if err := writeOnboardingRecord(s.onboarding.recordPath, next); err != nil {
			s.onboarding.errorText = "无法保存设置进度；本次仍可继续"
		} else {
			s.onboarding.record = next
		}
	}
	s.updateTrayMenu()
	s.refreshOnboardingProjection()
	s.refreshOnboardingChecks()
	s.onboarding.window.Invalidate()
}

func samePermissionGuideSnapshot(a, b permissionGuideSnapshot) bool {
	if a.actionsEnabled != b.actionsEnabled || a.appBundlePath != b.appBundlePath || len(a.rows) != len(b.rows) {
		return false
	}
	for i := range a.rows {
		if a.rows[i] != b.rows[i] {
			return false
		}
	}
	return true
}

func (s *shell) updateOnboardingPermissions(next permissionGuideSnapshot) bool {
	if samePermissionGuideSnapshot(s.onboarding.permissionSnapshot, next) {
		return false
	}
	s.onboarding.permissionSnapshot = next
	if s.onboarding.window != nil && !s.onboarding.window.IsDestroyed() && s.onboarding.step == onboardingStepPermissions {
		s.onboarding.window.Invalidate()
	}
	return true
}

func (s *shell) refreshOnboardingProjection() {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	if s.onboarding.step == onboardingStepPermissions {
		s.refreshPermissionGuide()
		return
	}
	s.onboarding.window.Invalidate()
}

func (s *shell) refreshOnboardingAfterActivation() {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() || s.closing {
		return
	}
	s.refreshSetupAfterActivation()
	if s.onboarding.step == onboardingStepDevice && s.monitor == nil && !s.deviceReadBusy {
		s.detectDevice()
	}
	s.refreshOnboardingProjection()
	s.onboarding.window.Show()
	s.onboarding.window.Focus()
}

func (s *shell) chooseOnboardingDevice(choice onboardingDeviceChoice) {
	if s.closing || (choice != onboardingDeviceRemote && choice != onboardingDeviceKeyboard) {
		return
	}
	previous := s.onboarding.deviceChoice
	s.onboarding.deviceChoice = choice
	if !s.saveOnboardingDeviceChoice() {
		s.onboarding.deviceChoice = previous
		s.invalidateOnboardingWindow()
		return
	}
	s.onboarding.errorText = ""
	s.invalidateOnboardingWindow()
}

func (s *shell) saveOnboardingDeviceChoice() bool {
	s.onboarding.errorText = ""
	switch s.onboarding.deviceChoice {
	case onboardingDeviceKeyboard:
		if err := s.setKeyboardEnabled(true); err != nil {
			s.onboarding.errorText = "无法启用键盘，请重试"
			return false
		}
	case onboardingDeviceRemote:
		if !s.setRemoteManuallyDisabled(false) {
			s.onboarding.errorText = "无法启用遥控器，请重试"
			return false
		}
	default:
		return false
	}
	if s.onboarding.deviceChoice == onboardingDeviceKeyboard {
		s.viewMappingDevice(s.keyboardProfile.Profile.ID)
	} else {
		s.viewMappingDevice(s.activeProfile().ID)
	}
	return true
}

func (s *shell) showOnboardingPermissionGuide() {
	s.onboarding.permissionActionTaken = true
	s.showOnboardingPermissionGuideFor(0, permissionGuideAuthorization)
}

func (s *shell) showOnboardingPermissionGuideFor(preferred permissionGuideID, entry permissionGuideEntry) {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	s.onboarding.permissionGuideOpened = true
	s.showPermissionGuideFor(preferred, entry)
}

func (s *onboardingState) completePermissionVisit(previous, next permissionGuideSnapshot) (closeGuide, finishSettingsVisit bool) {
	if !s.permissionGuideOpened || summarizeOnboardingPermissions(previous.rows).allGranted() ||
		!summarizeOnboardingPermissions(next.rows).allGranted() {
		return false, false
	}
	if s.permissionActionTaken {
		for _, row := range next.rows {
			if previousAccess, exists := permissionGuideAccessForID(previous, row.id); exists && previousAccess != permissionGuideGranted {
				finishSettingsVisit = true
				break
			}
		}
	}
	s.permissionActionTaken = false
	return true, finishSettingsVisit
}

func (s *shell) finishOnboarding() {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	record := onboardingRecord{Version: onboardingRecordVersion, Started: true, Completed: true}
	if err := writeOnboardingRecord(s.onboarding.recordPath, record); err != nil {
		s.report.OnboardingError = err.Error()
	} else {
		s.onboarding.record = record
		s.updateTrayMenu()
	}
	s.stopOnboardingVoiceLocations()
	s.page = pageMappings
	s.closeOnboarding()
	s.showWorkspace()
	if s.window != nil {
		s.window.Focus()
	}
}

func (s *shell) openOnboardingSettingsPage(page settingsPage) {
	if s.closing {
		return
	}
	s.page = page
	s.showWorkspace()
	if s.window != nil {
		s.window.Focus()
	}
}

func (s *shell) stopOnboardingVoiceLocations() {
	if s.onboarding.toolLocationCancel != nil {
		s.onboarding.toolLocationCancel()
		s.onboarding.toolLocationCancel = nil
	}
	// An unfinished onboarding lookup must not leave a fallback that prevents
	// the settings view from starting its own artwork lookup after handoff.
	for _, tool := range s.tools {
		if _, finished := s.onboarding.toolLocations[tool.id]; finished || tool.active {
			continue
		}
		if icon := s.voiceToolIcons[tool.id]; icon != nil && icon.cancel == nil {
			delete(s.voiceToolIcons, tool.id)
		}
	}
	s.onboarding.toolLocationGeneration++
}

func (s *shell) refreshOnboardingVoiceLocations() {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() || s.onboarding.step != onboardingStepVoice {
		return
	}
	s.stopOnboardingVoiceLocations()
	ctx, cancel := context.WithCancel(context.Background())
	s.onboarding.toolLocationCancel = cancel
	generation := s.onboarding.toolLocationGeneration
	window := s.onboarding.window
	s.onboarding.toolLocations = make(map[string]voicetools.State)
	s.onboarding.toolLocationErrors = make(map[string]bool)
	window.Invalidate()
	if s.toolLoadFailed {
		return
	}
	for _, candidate := range s.tools {
		tool := candidate
		if !onboardingVoiceToolVisible(tool) || !tool.releaseReady || tool.active || tool.id == appleSpeechToolID || tool.locateApplication == nil {
			continue
		}
		locate, locator := tool.locateApplication, s.toolLocator
		go func() {
			bundle, state, err := locate(ctx, locator)
			mygo.RunOnMain(func() {
				current := !s.closing && s.onboarding.window == window && s.onboarding.step == onboardingStepVoice
				if !onboardingLocationResultCurrent(ctx, generation, s.onboarding.toolLocationGeneration, current) {
					return
				}
				s.applyOnboardingVoiceLocation(tool, bundle, state, err, loadVoiceToolIcon)
				window.Invalidate()
			})
		}()
	}
}

// Refresh read-only discovery on entry or focus return. The existing plugin
// owners still control enablement, model downloads and capture.
func (s *shell) refreshOnboardingChecks() {
	if s.closing || s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	switch s.onboarding.step {
	case onboardingStepDevice:
		if s.monitor == nil && !s.deviceReadBusy {
			s.detectDevice()
		}
	case onboardingStepVoice:
		s.refreshOnboardingVoiceChecks()
	}
}

func (s *shell) refreshOnboardingVoiceChecks() {
	if s.onboarding.window == nil || s.onboarding.window.IsDestroyed() || s.onboarding.step != onboardingStepVoice {
		return
	}
	for _, tool := range s.tools {
		if !onboardingVoiceToolVisible(tool) || !tool.releaseReady || !tool.active || tool.busy {
			continue
		}
		s.refreshVoiceTool(tool)
	}
	s.refreshOnboardingVoiceLocations()
}

func (s *shell) onboardingVoiceToolNeedsRetry(tool *voiceTool) bool {
	if tool.busy || s.toolLoadFailed {
		return false
	}
	if tool.active {
		return tool.snapshot.State == voicetools.ReadError || tool.lastAttemptCancelled || tool.snapshot.Source == appleSpeechCleanupPendingSource
	}
	return s.onboarding.toolLocationErrors[tool.id]
}
