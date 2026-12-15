package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/platform/permissionguide"
)

const (
	permissionGuideRegistrationPreparationTTL         = 30 * time.Second
	permissionGuideRepairTop                  float32 = 12
	permissionGuideRepairInset                float32 = 12
	permissionGuideRepairTextGap              float32 = 4
)

type permissionGuideRepairAttempt struct {
	id     permissionGuideID
	failed bool
}

type permissionGuideRegistrationPreparation struct {
	id         permissionGuideID
	bundle     string
	generation uint64
	preparedAt time.Time
	done       bool
	proof      *permissionguide.RegistrationRepairProof
	cancel     context.CancelFunc
}

type permissionGuideRegistrationRepairPhase uint8

const (
	permissionGuideRegistrationRepairRunning permissionGuideRegistrationRepairPhase = iota + 1
	permissionGuideRegistrationRepairAwaitingPage
	permissionGuideRegistrationRepairReady
	permissionGuideRegistrationRepairFailed
)

type permissionGuideRegistrationRepair struct {
	id                permissionGuideID
	bundle            string
	generation        uint64
	phase             permissionGuideRegistrationRepairPhase
	resetAttempted    bool
	resetCompleted    bool
	mutationUncertain bool
	routeSerial       uint64
	routeFailed       bool
	access            permissionguide.RegistrationAccess
	result            permissionGuideTraceResult
}

type permissionGuideExplicitRouteReceipt struct {
	id         permissionGuideID
	generation uint64
	serial     uint64
	succeeded  bool
}

type permissionGuideRegistrationPageObservation struct {
	id           permissionGuideID
	windowID     uint32
	candidate    permissionguide.WindowSnapshot
	observations uint8
	routed       bool
	ready        bool
}

func permissionGuideMayRepair(snapshot permissionGuideSnapshot, id permissionGuideID) bool {
	access, exists := permissionGuideAccessForID(snapshot, id)
	return snapshot.actionsEnabled && permissionGuideAllowsAppDrag(id) && exists &&
		(access == permissionGuideDenied || access == permissionGuideNotGranted)
}

func permissionGuideRepairPending(snapshot permissionGuideSnapshot, id permissionGuideID) bool {
	access, exists := permissionGuideAccessForID(snapshot, id)
	return snapshot.actionsEnabled && exists && access != permissionGuideGranted && access != permissionGuideRestricted
}

func (s *shell) permissionGuideRepairCopy(snapshot permissionGuideSnapshot) (title, detail string) {
	repair := s.registrationRepair
	if repair != nil {
		if access, exists := permissionGuideAccessForID(snapshot, repair.id); exists && access != permissionGuideGranted && access != permissionGuideRestricted {
			name := permissionGuideRowFor(repair.id).title
			switch repair.phase {
			case permissionGuideRegistrationRepairRunning:
				return name + "旧授权登记修复中", "修复期间，应用图标拖放已暂停"
			case permissionGuideRegistrationRepairAwaitingPage:
				if repair.resetCompleted {
					if repair.routeFailed {
						return "旧授权登记已清除，权限仍未授权", "系统设置入口未能打开；请重试此项入口。对应页面确认前，拖放保持暂停"
					}
					return "旧授权登记已清除，权限仍未授权", "页面标题可能受系统隐私过滤；请点击此项的系统设置入口。需确认同一 PID、可见窗口、稳定 frame 和无 sheet；这不证明 TCC 列表已刷新"
				}
				if repair.routeFailed {
					return "系统设置入口未能打开", "请重试此项入口。页面和权限状态可确认前，应用图标拖放已暂停"
				}
				return "正在确认系统设置权限页", "页面和权限状态可确认前，应用图标拖放已暂停；请用此项入口返回对应权限页"
			case permissionGuideRegistrationRepairReady:
				if repair.resetCompleted {
					if s.registrationPageObservation.routed {
						return "旧授权登记已清除，权限仍未授权", "已按您刚点击的对应设置入口核对同一 PID、可见窗口、稳定 frame 和无 sheet；这只确认窗口就绪，不代表 TCC 列表已刷新"
					}
					return "旧授权登记已清除，权限仍未授权", "现在可以在此权限页开始一次独立的新拖放；取消拖放不会再次清除登记"
				}
				return "权限页已重新确认", "旧登记清理没有成功回执；可以从系统设置继续正常授权"
			case permissionGuideRegistrationRepairFailed:
				return "旧登记修复未执行", "当前状态无法确认；请使用系统设置中的正常授权流程"
			}
		}
	}
	attempt := s.repairAttempt
	if attempt == nil || !attempt.failed || !permissionGuideMayRepair(snapshot, attempt.id) {
		return "", ""
	}
	return permissionGuideRowFor(attempt.id).title + "授权更新未完成", "请在系统设置查看此项权限"
}

func permissionGuideRepairMeasuredHeight(c *ui.Context, title, detail string) float32 {
	if title == "" {
		return 0
	}
	width := permissionGuideWidth - 2*permissionGuideContentInset - 2*permissionGuideRepairInset
	_, titleHeight := c.MeasureText(width, ui.Span{Text: title, Size: permissionGuideCaption, Weight: 600})
	_, detailHeight := c.MeasureText(width, ui.Span{Text: detail, Size: permissionGuideCaption})
	return permissionGuideRepairTop + titleHeight + permissionGuideRepairTextGap + detailHeight
}

func permissionGuideRegistrationService(id permissionGuideID) (permissionguide.RegistrationService, bool) {
	switch id {
	case permissionGuideInput:
		return permissionguide.ListenRegistration, true
	case permissionGuidePostEvent:
		return permissionguide.AccessibilityRegistration, true
	default:
		return "", false
	}
}

func (p *permissionGuideRegistrationPreparation) reusable(now time.Time, id permissionGuideID, generation uint64, bundle string) bool {
	if p == nil || p.id != id || p.generation != generation || p.bundle != bundle || p.preparedAt.IsZero() || now.Before(p.preparedAt) {
		return false
	}
	if p.done && p.proof == nil {
		// A completed negative result is cached for this whole card generation.
		return true
	}
	if now.Sub(p.preparedAt) >= permissionGuideRegistrationPreparationTTL {
		return false
	}
	return !p.done || p.proof.Valid(now)
}

func permissionGuideRepairWasAttempted(attempted map[permissionGuideID]uint64, id permissionGuideID, generation uint64) bool {
	return attempted != nil && attempted[id] == generation
}

func permissionGuideRegistrationDragStateReady(id, currentID permissionGuideID, generation uint64, repair *permissionGuideRegistrationRepair, page permissionGuideRegistrationPageObservation) bool {
	if repair == nil {
		return true
	}
	switch repair.phase {
	case permissionGuideRegistrationRepairRunning, permissionGuideRegistrationRepairAwaitingPage:
		return false
	case permissionGuideRegistrationRepairReady:
		return repair.generation == generation && id == repair.id && currentID == repair.id &&
			page.ready && page.id == repair.id && page.windowID != 0
	case permissionGuideRegistrationRepairFailed:
		return true
	default:
		return true
	}
}

func permissionGuideSettingsPageStateReady(id, currentID permissionGuideID, generation uint64, page permissionGuideRegistrationPageObservation, receipt permissionGuideExplicitRouteReceipt, settingsOpenedFor permissionGuideID) bool {
	if !permissionGuideAllowsAppDrag(id) || currentID != id || !page.ready || page.id != id ||
		page.windowID == 0 || page.candidate.ID != page.windowID || page.candidate.PID == 0 {
		return false
	}
	if !page.routed {
		return true
	}
	return receipt.succeeded && receipt.id == id && receipt.generation == generation && receipt.serial != 0 && settingsOpenedFor == id
}

func permissionGuideRegistrationRepairActionEligible(snapshot permissionGuideSnapshot, id permissionGuideID, generation uint64, attempted map[permissionGuideID]uint64, repair *permissionGuideRegistrationRepair, preparation *permissionGuideRegistrationPreparation, trustedPage, surfaceVisible, interactionActive, proofValid bool) bool {
	if !permissionGuideMayRepair(snapshot, id) || !surfaceVisible || interactionActive ||
		permissionGuideRepairWasAttempted(attempted, id, generation) || !trustedPage || !proofValid ||
		preparation == nil || preparation.id != id || !preparation.done || preparation.generation != generation ||
		preparation.bundle != snapshot.appBundlePath || preparation.proof == nil {
		return false
	}
	if repair == nil {
		return true
	}
	return !repair.resetCompleted && !repair.mutationUncertain &&
		repair.phase != permissionGuideRegistrationRepairRunning &&
		repair.phase != permissionGuideRegistrationRepairAwaitingPage &&
		repair.phase != permissionGuideRegistrationRepairReady &&
		!(repair.id == id && repair.generation == generation)
}

func nextPermissionGuideRegistrationPageObservation(previous permissionGuideRegistrationPageObservation, id permissionGuideID, settings permissionguide.WindowSnapshot, found, pageReady, routed bool) permissionGuideRegistrationPageObservation {
	if !found || !pageReady || !permissionGuideAllowsAppDrag(id) || settings.ID == 0 || settings.PID == 0 {
		return permissionGuideRegistrationPageObservation{id: id, windowID: settings.ID}
	}
	if previous.id != id || previous.windowID != settings.ID || previous.candidate != settings || previous.routed != routed {
		return permissionGuideRegistrationPageObservation{id: id, windowID: settings.ID, candidate: settings, observations: 1, routed: routed}
	}
	if previous.observations < 2 {
		previous.observations++
	}
	previous.ready = previous.observations >= 2
	return previous
}

// prepareDragRegistration is a read-only, asynchronous hover preflight. A
// completed negative result is cached for this guide generation; native drag
// delivery never waits for this worker and never invokes the reset operation.
func (s *shell) prepareDragRegistration(id permissionGuideID) {
	service, supported := permissionGuideRegistrationService(id)
	if !supported || s.closing || s.guideWindow == nil || s.guideWindow.IsDestroyed() ||
		!s.guideWindow.IsVisible() || !permissionGuideMayRepair(s.snapshot, id) || s.snapshot.appBundlePath == "" ||
		permissionGuideRepairWasAttempted(s.registrationRepairAttempted, id, s.generation) {
		return
	}
	if s.registrationPreparations == nil {
		s.registrationPreparations = make(map[permissionGuideID]*permissionGuideRegistrationPreparation)
	}
	if current := s.registrationPreparations[id]; current.reusable(time.Now(), id, s.generation, s.snapshot.appBundlePath) {
		return
	}
	s.discardRegistrationPreparation(id)
	window := s.guideWindow
	bundle := s.snapshot.appBundlePath
	preparation := &permissionGuideRegistrationPreparation{
		id: id, bundle: bundle, generation: s.generation, preparedAt: time.Now(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	preparation.cancel = cancel
	s.registrationPreparations[id] = preparation
	go func() {
		proof, err := permissionguide.PrepareRegistrationRepair(ctx, bundle, service)
		cancel()
		result := permissionGuideTraceNoProof
		if err != nil {
			result = permissionGuideTraceErrorResult(err)
			log.Printf("permission registration preflight %s failed (%s)", service, result)
		} else if proof != nil {
			result = permissionGuideTraceProofReady
		}
		permissionGuideTrace(permissionGuideTracePreflight, id, result, permissionGuideUnknown, permissionGuideUnknown)
		mygo.RunOnMain(func() {
			if s.registrationPreparations[id] != preparation {
				permissionguide.DiscardRegistrationRepairProof(proof)
				return
			}
			preparation.done = true
			preparation.cancel = nil
			preparation.proof = proof
			if s.closing || s.generation != preparation.generation || s.snapshot.appBundlePath != bundle ||
				!permissionGuideMayRepair(s.snapshot, id) {
				s.discardRegistrationPreparation(id)
				return
			}
			if s.guideWindow == window && !window.IsDestroyed() && window.IsVisible() {
				window.Invalidate()
			}
		})
	}()
}

func (s *shell) discardRegistrationPreparation(id permissionGuideID) {
	if s.registrationPreparations == nil {
		return
	}
	preparation := s.registrationPreparations[id]
	delete(s.registrationPreparations, id)
	if preparation == nil {
		return
	}
	if preparation.cancel != nil {
		preparation.cancel()
	}
	permissionguide.DiscardRegistrationRepairProof(preparation.proof)
	preparation.proof = nil
}

func (s *shell) cancelRegistrationPreparations() {
	for id := range s.registrationPreparations {
		s.discardRegistrationPreparation(id)
	}
	s.registrationPreparations = nil
	s.registrationPageObservation = permissionGuideRegistrationPageObservation{}
	if repair := s.registrationRepair; repair != nil && repair.phase == permissionGuideRegistrationRepairReady {
		repair.phase = permissionGuideRegistrationRepairAwaitingPage
	}
}

func (s *shell) clearExplicitSettingsRouteReceipt() {
	s.explicitSettingsRoute = permissionGuideExplicitRouteReceipt{}
	if repair := s.registrationRepair; repair != nil && (repair.phase == permissionGuideRegistrationRepairAwaitingPage || repair.phase == permissionGuideRegistrationRepairReady) {
		repair.routeSerial = 0
		repair.routeFailed = false
	}
}

func (s *shell) permissionGuideRegistrationPageStillReady(id permissionGuideID, observation permissionGuideRegistrationPageObservation) bool {
	if observation.windowID == 0 || observation.id != id || !observation.ready {
		return false
	}
	visible, found := permissionguide.VisibleSystemSettingsWindow(observation.windowID)
	if !found || visible.PID == 0 || visible != observation.candidate {
		return false
	}
	input := id == permissionGuideInput
	if observation.routed {
		return s.permissionGuideExplicitSettingsRouteMatches(id) &&
			permissionguide.SettingsPageReadyForPermissionRepairRouted(observation.windowID, input)
	}
	return permissionguide.SettingsPageReadyForPermissionRepair(observation.windowID, input)
}

func (s *shell) permissionGuideExplicitSettingsRouteMatches(id permissionGuideID) bool {
	receipt := s.explicitSettingsRoute
	if !receipt.succeeded || receipt.id != id || receipt.generation != s.generation || receipt.serial == 0 || s.settingsOpenedFor != id {
		return false
	}
	if repair := s.registrationRepair; repair != nil && repair.id == id && (repair.resetCompleted || repair.mutationUncertain) &&
		(repair.phase == permissionGuideRegistrationRepairAwaitingPage || repair.phase == permissionGuideRegistrationRepairReady) {
		return repair.routeSerial != 0 && repair.routeSerial == receipt.serial
	}
	return true
}

// permissionGuideExplicitSettingsRouteReady is the title-unavailable fallback
// for native drag publication. It requires a successful explicit route in
// this card, then the same Settings PID/window/frame to pass the stable
// visible/no-sheet checks. It does not infer that the TCC row updated.
func (s *shell) permissionGuideExplicitSettingsRouteReady(id permissionGuideID) bool {
	return s.permissionGuideExplicitSettingsRouteMatches(id) && s.registrationPageObservation.routed &&
		s.registrationPageObservation.ready && s.registrationPageObservation.id == id && s.followActive &&
		s.followWindowID == s.registrationPageObservation.windowID &&
		permissionguide.SettingsPageReadyForPermissionRepairRouted(s.registrationPageObservation.windowID, id == permissionGuideInput)
}

func (s *shell) permissionGuideRegistrationRepairNeedsObservedPage() bool {
	if s.registrationRepair == nil {
		return false
	}
	switch s.registrationRepair.phase {
	case permissionGuideRegistrationRepairRunning,
		permissionGuideRegistrationRepairAwaitingPage,
		permissionGuideRegistrationRepairReady:
		return true
	default:
		return false
	}
}

func (s *shell) registrationRepairAvailable(id permissionGuideID) bool {
	preparation := s.registrationPreparations[id]
	proofValid := preparation != nil && preparation.proof != nil && preparation.proof.Valid(time.Now())
	if preparation != nil && preparation.proof != nil && !proofValid {
		permissionguide.DiscardRegistrationRepairProof(preparation.proof)
		preparation.proof = nil
	}
	trustedPage := s.currentID == id && s.registrationPageObservation.ready && s.registrationPageObservation.id == id &&
		s.registrationPageObservation.windowID != 0 && s.followActive &&
		s.followWindowID == s.registrationPageObservation.windowID
	if trustedPage {
		trustedPage = s.permissionGuideRegistrationPageStillReady(id, s.registrationPageObservation)
	}
	surfaceVisible := !s.closing && s.guideWindow != nil && !s.guideWindow.IsDestroyed() && s.guideWindow.IsVisible()
	return permissionGuideRegistrationRepairActionEligible(s.snapshot, id, s.generation, s.registrationRepairAttempted,
		s.registrationRepair, preparation, trustedPage, surfaceVisible,
		s.permissionGuideInteractionActive() || s.iconDragging, proofValid)
}

func (s *shell) beginPermissionGuideRegistrationRepair(id permissionGuideID) {
	if !s.registrationRepairAvailable(id) {
		return
	}
	preparation := s.registrationPreparations[id]
	proof := preparation.proof
	preparation.proof = nil
	if s.registrationRepairAttempted == nil {
		s.registrationRepairAttempted = make(map[permissionGuideID]uint64)
	}
	s.registrationRepairAttempted[id] = s.generation
	service, _ := permissionGuideRegistrationService(id)
	repair := &permissionGuideRegistrationRepair{
		id: id, bundle: s.snapshot.appBundlePath, generation: s.generation,
		phase: permissionGuideRegistrationRepairRunning, resetAttempted: true,
	}
	s.registrationRepair = repair
	if s.guideWindow != nil && !s.guideWindow.IsDestroyed() {
		s.guideWindow.Invalidate()
	}
	permissionGuideTrace(permissionGuideTraceRegistrationReset, id, permissionGuideTraceStarted, permissionGuideDenied, permissionGuideUnknown)
	go func() {
		access := currentPermissionGuideRegistrationAccess(id)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		reset, err := permissionguide.RepairRegistration(ctx, proof, access)
		result := permissionGuideTraceNoReset
		phase := permissionGuideRegistrationRepairFailed
		mutationUncertain := false
		if err != nil {
			result = permissionGuideTraceErrorResult(err)
			phase = permissionGuideRegistrationRepairAwaitingPage
			mutationUncertain = true
			log.Printf("permission registration repair %s failed (%s)", service, result)
		} else if reset {
			result = permissionGuideTraceReset
			phase = permissionGuideRegistrationRepairAwaitingPage
			log.Printf("permission registration %s reset receipt received; waiting for the existing page to be observed", service)
		}
		permissionGuideTrace(permissionGuideTraceRegistrationReset, id, result, permissionGuideTraceRegistrationAccess(access), permissionGuideUnknown)
		mygo.RunOnMain(func() {
			if s.registrationRepair != repair {
				return
			}
			repair.access = access
			repair.resetCompleted = reset
			repair.mutationUncertain = mutationUncertain
			repair.result = result
			repair.phase = phase
			repair.generation = s.generation
			if reset || mutationUncertain {
				s.invalidateRegistrationPageObservation()
			}
			if window := s.guideWindow; window != nil && !window.IsDestroyed() && window.IsVisible() {
				window.Invalidate()
				s.refreshPermissionGuide()
				if phase == permissionGuideRegistrationRepairAwaitingPage {
					s.schedulePermissionGuidePoll(window, s.generation)
					s.schedulePermissionGuideFollowing(window, s.generation)
				}
			}
		})
	}()
}

func currentPermissionGuideRegistrationAccess(id permissionGuideID) permissionguide.RegistrationAccess {
	switch id {
	case permissionGuideInput:
		switch xiaomi.ListenAccess() {
		case xiaomi.ListenAccessGranted:
			return permissionguide.RegistrationAccessGranted
		case xiaomi.ListenAccessDenied:
			return permissionguide.RegistrationAccessDenied
		default:
			return permissionguide.RegistrationAccessUnknown
		}
	case permissionGuidePostEvent:
		if granted, err := permissionguide.ReadAccessibilityAccess(); err == nil {
			if granted {
				return permissionguide.RegistrationAccessGranted
			}
			return permissionguide.RegistrationAccessDenied
		}
	}
	return permissionguide.RegistrationAccessUnknown
}

func (s *shell) observePermissionGuideRegistrationPage(settings permissionguide.WindowSnapshot, found bool) {
	id := s.currentID
	input := id == permissionGuideInput
	_, supported := permissionGuideRegistrationService(id)
	validWindow := found && s.followActive && s.followWindowID != 0 && settings.ID == s.followWindowID && settings.PID != 0 &&
		permissionGuideAllowsAppDrag(id) && supported
	pageReadable := validWindow && permissionguide.SettingsPageReadyForPermissionRepair(settings.ID, input)
	routeReady := validWindow && s.permissionGuideExplicitSettingsRouteMatches(id) &&
		permissionguide.SettingsPageReadyForPermissionRepairRouted(settings.ID, input)
	pageReady := pageReadable || routeReady
	routed := !pageReadable && routeReady
	previous := s.registrationPageObservation
	if !pageReady {
		s.registrationPageObservation = permissionGuideRegistrationPageObservation{id: id, windowID: s.followWindowID}
		if repair := s.registrationRepair; repair != nil && repair.phase == permissionGuideRegistrationRepairReady {
			repair.phase = permissionGuideRegistrationRepairAwaitingPage
		}
		if previous.ready {
			permissionGuideTraceSettingsPage(id, permissionGuideTracePageNotReady, permissionGuideUnknown, permissionGuideUnknown)
			if window := s.guideWindow; window != nil && !window.IsDestroyed() {
				window.Invalidate()
			}
		}
		return
	}
	observation := nextPermissionGuideRegistrationPageObservation(previous, id, settings, true, true, routed)
	s.registrationPageObservation = observation
	if observation.ready {
		if repair := s.registrationRepair; repair != nil && repair.id == id && repair.phase == permissionGuideRegistrationRepairAwaitingPage && repair.generation == s.generation {
			repair.phase = permissionGuideRegistrationRepairReady
		}
		if !previous.ready || previous.routed != observation.routed {
			result := permissionGuideTracePageReady
			if observation.routed {
				result = permissionGuideTraceRoutedPageReady
			}
			permissionGuideTraceSettingsPage(id, result, permissionGuideUnknown, permissionGuideUnknown)
			if window := s.guideWindow; window != nil && !window.IsDestroyed() {
				window.Invalidate()
			}
		}
	}
}

func (s *shell) invalidateRegistrationPageObservation() {
	previous := s.registrationPageObservation
	s.registrationPageObservation = permissionGuideRegistrationPageObservation{id: s.currentID, windowID: s.followWindowID}
	if repair := s.registrationRepair; repair != nil && repair.phase == permissionGuideRegistrationRepairReady {
		repair.phase = permissionGuideRegistrationRepairAwaitingPage
	}
	if previous.ready {
		permissionGuideTraceSettingsPage(previous.id, permissionGuideTracePageNotReady, permissionGuideUnknown, permissionGuideUnknown)
	}
}

// runPermissionRegistrationProbe is a fresh-process read-only status helper.
// It never requests access, resets a service, or initializes the host UI.
func runPermissionRegistrationProbe(args []string) error {
	if len(args) != 1 {
		return errors.New("expected a single permission registration service")
	}
	service := permissionguide.RegistrationService(args[0])
	if !permissionguide.CanProbeOwnRegistration(service) {
		return errors.New("unsupported permission registration identity")
	}
	status := "unknown"
	switch service {
	case permissionguide.ListenRegistration:
		switch xiaomi.ListenAccess() {
		case xiaomi.ListenAccessGranted:
			status = "granted"
		case xiaomi.ListenAccessDenied:
			status = "denied"
		}
	case permissionguide.AccessibilityRegistration:
		if granted, err := permissionguide.ReadAccessibilityAccess(); err == nil {
			if granted {
				status = "granted"
			} else {
				status = "denied"
			}
		}
	}
	fmt.Println(status)
	return nil
}
