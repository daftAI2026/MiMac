// [INPUT] Visible row, bundle identity, user action and fresh registration proof.
// [OUTPUT] Shared read-only preparation and scoped repair before navigation or file delivery.
// [POS] Main-thread permission registration ownership. Update CLAUDE.md.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	permissionGuidePreOpenWait                 = 1500 * time.Millisecond
	permissionGuideRegistrationTimeout         = 4 * time.Second
	permissionGuideRepairTop           float32 = 12
	permissionGuideRepairInset         float32 = 12
	permissionGuideRepairTextGap       float32 = 4
)

// Keep only the existing inline failure hint. A failed pre-delivery attempt is
// shown to the user but is never retried from a later permission refresh.
type permissionGuideRepairAttempt struct {
	id     permissionGuideID
	failed bool
}

// The main thread owns one registration state per row in the current guide.
type permissionGuideRegistration struct {
	preparation *permissionGuideDragRegistrationPreparation
	repairing   bool
	cleared     bool
}

type permissionGuideDragRegistrationPreparation struct {
	bundle     string
	generation uint64
	explicit   bool
	done       chan struct{}
	cancel     context.CancelFunc
	// The worker publishes these fields by closing done.
	proof *permissionguide.DragRegistrationProof
	err   error
}

type permissionGuidePreOpen struct {
	id     permissionGuideID
	cancel context.CancelFunc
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

func startDragRegistrationPreparation(bundle string, generation uint64, prepare func(context.Context) (*permissionguide.DragRegistrationProof, error)) *permissionGuideDragRegistrationPreparation {
	return startDragRegistrationPreparationWithMode(bundle, generation, false, prepare)
}

func startDragRegistrationPreparationWithMode(bundle string, generation uint64, explicit bool, prepare func(context.Context) (*permissionguide.DragRegistrationProof, error)) *permissionGuideDragRegistrationPreparation {
	ctx, cancel := context.WithTimeout(context.Background(), permissionGuideRegistrationTimeout)
	p := &permissionGuideDragRegistrationPreparation{
		bundle: bundle, generation: generation, explicit: explicit, done: make(chan struct{}), cancel: cancel,
	}
	go func() {
		defer cancel()
		p.proof, p.err = prepare(ctx)
		close(p.done)
	}()
	return p
}

// Explicit navigation actions wait off the main thread and may retry a
// completed no_proof. Passive checks and synchronous drag delivery reuse it
// so a clean install never blocks AppKit's drag start.
type registrationRequest struct {
	retryNoProof bool
}

func (p *permissionGuideDragRegistrationPreparation) reusable(now time.Time, generation uint64, bundle string, request registrationRequest) bool {
	if p == nil || p.generation != generation || p.bundle != bundle {
		return false
	}
	select {
	case <-p.done:
		return p.err == nil && (p.proof.Valid(now) || (p.proof == nil && !request.retryNoProof))
	default:
		return true
	}
}

func (p *permissionGuideDragRegistrationPreparation) wait(ctx context.Context) bool {
	select {
	case <-p.done:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func (p *permissionGuideDragRegistrationPreparation) discard() {
	p.cancel()
	select {
	case <-p.done:
		permissionguide.DiscardDragRegistrationProof(p.proof)
	default:
		go func() {
			<-p.done
			permissionguide.DiscardDragRegistrationProof(p.proof)
		}()
	}
}

func (s *shell) cancelPermissionGuidePreOpen() {
	if pending := s.preOpen; pending != nil {
		s.preOpen = nil
		pending.cancel()
	}
}

func (s *shell) releasePermissionGuideRegistrations() {
	s.cancelPermissionGuidePreOpen()
	for _, row := range s.registrations {
		if row.preparation != nil {
			row.preparation.discard()
		}
	}
	s.registrations = nil
}

func (s *shell) canPrepareDragRegistration(id permissionGuideID) bool {
	return !s.closing && s.guideWindow != nil && !s.guideWindow.IsDestroyed() && s.guideWindow.IsVisible() &&
		s.snapshot.appBundlePath != "" && permissionGuideMayRepair(s.snapshot, id)
}

// Preflight captures identity and live TCC evidence without writing permissions.
func (s *shell) prepareDragRegistration(id permissionGuideID) {
	s.prepareRegistration(id, registrationRequest{})
}

func (s *shell) prepareRegistration(id permissionGuideID, request registrationRequest) *permissionGuideDragRegistrationPreparation {
	service, supported := permissionGuideRegistrationService(id)
	if !supported || !s.canPrepareDragRegistration(id) {
		return nil
	}
	if s.registrations == nil {
		s.registrations = make(map[permissionGuideID]*permissionGuideRegistration)
	}
	row := s.registrations[id]
	if row == nil {
		row = &permissionGuideRegistration{}
		s.registrations[id] = row
	}
	bundle := s.snapshot.appBundlePath
	return row.prepare(bundle, s.generation, request, func(ctx context.Context) (*permissionguide.DragRegistrationProof, error) {
		proof, err := permissionguide.PrepareDragRegistration(ctx, bundle, service)
		result := permissionGuideTraceNoProof
		if err != nil {
			result = permissionGuideTraceErrorResult(err)
			log.Printf("permission registration preflight %s: %v", service, err)
		} else if proof != nil {
			result = permissionGuideTraceProofReady
		}
		permissionGuideTrace(permissionGuideTracePreflight, id, result, permissionGuideUnknown, permissionGuideUnknown)
		return proof, err
	})
}

func (row *permissionGuideRegistration) prepare(bundle string, generation uint64, request registrationRequest, probe func(context.Context) (*permissionguide.DragRegistrationProof, error)) *permissionGuideDragRegistrationPreparation {
	if row.cleared || row.repairing {
		return nil
	}
	if row.preparation.reusable(time.Now(), generation, bundle, request) {
		return row.preparation
	}
	if row.preparation != nil {
		row.preparation.discard()
	}
	row.preparation = startDragRegistrationPreparationWithMode(bundle, generation, request.retryNoProof, probe)
	return row.preparation
}

func (row *permissionGuideRegistration) takeProof(p *permissionGuideDragRegistrationPreparation) *permissionguide.DragRegistrationProof {
	if row.cleared || row.repairing || p == nil || p != row.preparation || p.err != nil || !p.proof.Valid(time.Now()) {
		return nil
	}
	row.preparation = nil
	return p.proof
}

// Explicit permission management and row actions may repair before navigation.
// An overview or automatic relaunch must use the ordinary route directly.
func (s *shell) openPermissionGuideSettingsExplicit(id permissionGuideID) {
	if s.preOpen != nil && s.preOpen.id == id {
		return
	}
	s.cancelPermissionGuidePreOpen()
	preparation := s.prepareRegistration(id, registrationRequest{retryNoProof: true})
	if preparation == nil {
		s.openPermissionGuideSettings(id, true)
		return
	}
	row := s.registrations[id]
	select {
	case <-preparation.done:
		if preparation.err != nil || !preparation.proof.Valid(time.Now()) {
			s.openPermissionGuideSettings(id, true)
			return
		}
	default:
	}

	window, generation := s.guideWindow, s.generation
	ctx, cancel := context.WithCancel(context.Background())
	pending := &permissionGuidePreOpen{id: id, cancel: cancel}
	s.preOpen = pending
	current := func() bool {
		return s.preOpen == pending && !s.closing && s.guideWindow == window &&
			s.generation == generation && !window.IsDestroyed() && window.IsVisible()
	}
	open := func() {
		if current() {
			s.openPermissionGuideSettings(id, true)
		}
	}
	waitCtx, stopWaiting := context.WithTimeout(ctx, permissionGuidePreOpenWait)
	var await func(p *permissionGuideDragRegistrationPreparation)
	await = func(p *permissionGuideDragRegistrationPreparation) {
		go func() {
			ready := p.wait(waitCtx)
			mygo.RunOnMain(func() {
				if !current() {
					stopWaiting()
					return
				}
				if !ready || waitCtx.Err() != nil || !s.canPrepareDragRegistration(id) || p.bundle != s.snapshot.appBundlePath {
					stopWaiting()
					open()
					return
				}
				proof := row.takeProof(p)
				if proof == nil {
					// If an explicit click joined an in-flight passive probe that finished
					// with no_proof while pre-open budget remains, run one fresh probe.
					if !p.explicit && p.err == nil && p == row.preparation {
						if retry := s.prepareRegistration(id, registrationRequest{retryNoProof: true}); retry != nil && retry != p {
							await(retry)
							return
						}
					}
					stopWaiting()
					open()
					return
				}
				stopWaiting()
				row.repairing = true
				go func() {
					reset, _ := repairPermissionRegistration(ctx, id, proof)
					mygo.RunOnMain(func() {
						row.repairing, row.cleared = false, reset
						open()
					})
				}()
			})
		}()
	}
	await(preparation)
}

// Gestures that start with Settings already open still check for a proven old
// registration before publishing the file. An in-flight pre-open repair owns
// its proof, so the native drag can proceed without a second reset.
func (s *shell) repairDragRegistrationBeforeDelivery(id permissionGuideID) error {
	preparation := s.prepareRegistration(id, registrationRequest{})
	status, _ := permissionGuideAccessForID(s.snapshot, id)
	if preparation == nil {
		permissionGuideTrace(permissionGuideTracePermissionCheck, id, permissionGuideTraceSkipped, status, permissionGuideUnknown)
		return nil
	}
	if pending := s.preOpen; pending != nil && pending.id == id {
		// Settings is already ready for this gesture, so it owns delivery.
		s.cancelPermissionGuidePreOpen()
	}
	<-preparation.done
	row := s.registrations[id]
	if proof := row.takeProof(preparation); proof != nil {
		reset, err := repairPermissionRegistration(context.Background(), id, proof)
		row.cleared = reset
		if err != nil {
			s.repairAttempt = &permissionGuideRepairAttempt{id: id, failed: true}
			s.guideWindow.Invalidate()
		}
		return err
	}
	permissionGuideTrace(permissionGuideTracePermissionCheck, id, permissionGuideTraceUnavailable, status, permissionGuideUnknown)
	return nil
}

func repairPermissionRegistration(parent context.Context, id permissionGuideID, proof *permissionguide.DragRegistrationProof) (bool, error) {
	ctx, cancel := context.WithTimeout(parent, permissionGuideRegistrationTimeout)
	defer cancel()
	defer permissionguide.DiscardDragRegistrationProof(proof)
	service, _ := permissionGuideRegistrationService(id)
	access := permissionguide.RegistrationAccessUnknown
	switch id {
	case permissionGuideInput:
		switch xiaomi.ListenAccess() {
		case xiaomi.ListenAccessGranted:
			access = permissionguide.RegistrationAccessGranted
		case xiaomi.ListenAccessDenied:
			access = permissionguide.RegistrationAccessDenied
		}
	case permissionGuidePostEvent:
		if granted, err := permissionguide.ReadAccessibilityAccess(); err == nil {
			if granted {
				access = permissionguide.RegistrationAccessGranted
			} else {
				access = permissionguide.RegistrationAccessDenied
			}
		}
	}
	permissionGuideTrace(permissionGuideTracePermissionCheck, id, permissionGuideTraceObserved, permissionGuideTraceRegistrationAccess(access), permissionGuideUnknown)

	reset, err := permissionguide.RepairDragRegistrationBeforeDelivery(ctx, proof, access)
	if err != nil {
		log.Printf("permission registration pre-delivery repair %s: %v", service, err)
		permissionGuideTrace(permissionGuideTraceRegistrationReset, id, permissionGuideTraceErrorResult(err), permissionGuideTraceRegistrationAccess(access), permissionGuideUnknown)
		return false, err
	}
	resetResult := permissionGuideTraceNoReset
	if reset {
		log.Printf("permission registration %s: stale identity cleared before delivery", service)
		resetResult = permissionGuideTraceReset
	}
	permissionGuideTrace(permissionGuideTraceRegistrationReset, id, resetResult, permissionGuideTraceRegistrationAccess(access), permissionGuideUnknown)
	return reset, nil
}

// runPermissionRegistrationProbe is a separate, fresh-process readback only.
// It must never request access, reset a service, or initialize the host UI.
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
