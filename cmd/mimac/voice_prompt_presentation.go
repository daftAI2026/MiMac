// [INPUT] Frozen voice-session token, preparation snapshot, and adapter outcomes.
// [OUTPUT] Session-scoped suppression and fixed enum-only prompt diagnostics.
// [POS] Host-side orchestration for optional external prompt leases.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"mimac.local/mimac/internal/adapters/doubao"
	"mimac.local/mimac/internal/adapters/windowlease"
	"mimac.local/mimac/internal/bridge"
)

// A voice tool registers only its own native-prompt suppressor. The host
// supplies the process identity already captured by the selected audio route;
// it never searches unrelated input methods for a matching window.
type voicePromptLease interface {
	RestoreAfterDismissal(context.Context) error
	Restore(context.Context) error
}

type voicePromptSuppressor interface {
	PrepareObservation() error
	CloseObservation()
	Suppress(context.Context) (voicePromptLease, string, error)
}

const voicePromptPendingObservationLimit = 2 * time.Second

var errVoicePromptObservationUnavailable = errors.New("voice prompt observation unavailable")

type voicePromptSkipReason string

const (
	voicePromptSkipNone                voicePromptSkipReason = "none"
	voicePromptSkipDisabled            voicePromptSkipReason = "disabled"
	voicePromptSkipNotReady            voicePromptSkipReason = "not_ready"
	voicePromptSkipRetiring            voicePromptSkipReason = "retiring"
	voicePromptSkipStyleIneligible     voicePromptSkipReason = "style_ineligible"
	voicePromptSkipTargetUnavailable   voicePromptSkipReason = "target_unavailable"
	voicePromptSkipIdentityMismatch    voicePromptSkipReason = "identity_mismatch"
	voicePromptSkipOverlayUnavailable  voicePromptSkipReason = "overlay_unavailable"
	voicePromptSkipBaselineUnavailable voicePromptSkipReason = "baseline_unavailable"
	voicePromptSkipObserverUnavailable voicePromptSkipReason = "observer_unavailable"
)

type voicePromptTraceSnapshot struct {
	hideEnabled bool
	skipReason  voicePromptSkipReason
	path        string
	token       bridge.SessionToken
}

type voicePromptLeaseMaintainer interface {
	Maintain(context.Context, <-chan struct{}) error
}

type voicePromptTarget interface {
	voicePromptTarget() (bundleID string, pid int32, executableName string, ok bool)
}

type suppressRecordingWindow func(context.Context) (voicePromptLease, string, error)

func (suppress suppressRecordingWindow) Suppress(ctx context.Context) (voicePromptLease, string, error) {
	return suppress(ctx)
}

func (suppressRecordingWindow) PrepareObservation() error { return nil }
func (suppressRecordingWindow) CloseObservation()         {}

type preparedVoicePromptSuppressor struct {
	mu           sync.Mutex
	suppress     func(context.Context) (voicePromptLease, string, error)
	prepare      func() error
	close        func()
	pendingLimit time.Duration
	timer        *time.Timer
	prepared     bool
	consumed     bool
	closed       bool
}

func newPreparedVoicePromptSuppressor(
	suppress func(context.Context) (voicePromptLease, string, error),
	prepare func() error,
	close func(),
) voicePromptSuppressor {
	return &preparedVoicePromptSuppressor{
		suppress: suppress, prepare: prepare, close: close,
		pendingLimit: voicePromptPendingObservationLimit,
	}
}

func (s *preparedVoicePromptSuppressor) PrepareObservation() error {
	if s == nil || s.suppress == nil || s.prepare == nil {
		return errVoicePromptObservationUnavailable
	}
	s.mu.Lock()
	if s.closed || s.consumed {
		s.mu.Unlock()
		return errVoicePromptObservationUnavailable
	}
	if s.prepared {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if err := s.prepare(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed || s.consumed {
		s.mu.Unlock()
		if s.close != nil {
			go s.close()
		}
		return errVoicePromptObservationUnavailable
	}
	s.prepared = true
	limit := s.pendingLimit
	if limit <= 0 {
		limit = voicePromptPendingObservationLimit
	}
	s.timer = time.AfterFunc(limit, s.expire)
	s.mu.Unlock()
	return nil
}

func (s *preparedVoicePromptSuppressor) CloseObservation() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.consumed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	closePrepared := s.prepared
	s.prepared = false
	close := s.close
	s.mu.Unlock()
	if closePrepared && close != nil {
		go close()
	}
}

func (s *preparedVoicePromptSuppressor) Suppress(ctx context.Context) (voicePromptLease, string, error) {
	if s == nil {
		return nil, "unavailable", errVoicePromptObservationUnavailable
	}
	s.mu.Lock()
	if !s.prepared || s.closed || s.consumed {
		s.mu.Unlock()
		return nil, "unavailable", errVoicePromptObservationUnavailable
	}
	s.prepared = false
	s.consumed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	return s.suppress(ctx)
}

func (s *preparedVoicePromptSuppressor) expire() {
	s.CloseObservation()
}

func newDoubaoVoicePromptSuppressor(pid int32, executable string) voicePromptSuppressor {
	baseline := doubao.CaptureRecordingBarBaseline(pid, executable)
	if baseline == nil {
		return nil
	}
	return newPreparedVoicePromptSuppressor(func(ctx context.Context) (voicePromptLease, string, error) {
		lease, outcome, err := baseline.Suppress(ctx)
		if lease == nil {
			return nil, string(outcome), err
		}
		return lease, string(outcome), err
	}, baseline.PrepareObservation, baseline.CloseObservation)
}

// voicePromptPresentation owns one pending baseline and any still-restoring
// session leases. It is main-thread state; each worker owns immutable copies.
type voicePromptPresentation struct {
	baseline          voicePromptSuppressor
	resolveTracePath  func() string
	baselineTracePath string
	pendingTrace      *voicePromptTraceSnapshot
	lastTracedToken   bridge.SessionToken
	// A failed baseline has no worker to report its outcome. Keep the
	// fixed stage code until Core assigns the session for this press.
	preparationFailure string
	jobs               map[bridge.SessionToken]*voicePromptPresentationJob
}

func (a *voicePromptPresentation) tracePath() string {
	if a.resolveTracePath != nil {
		return a.resolveTracePath()
	}
	return audioSessionTracePath()
}

func (a *voicePromptPresentation) discardBaseline() {
	if a == nil {
		return
	}
	a.preparationFailure = ""
	a.baselineTracePath = ""
	if a.baseline == nil {
		return
	}
	baseline := a.baseline
	a.baseline = nil
	baseline.CloseObservation()
}

type voicePromptPresentationJob struct {
	token                bridge.SessionToken
	cancel               context.CancelFunc
	cancelSearch         context.CancelFunc
	sessionEnd           chan struct{}
	done                 chan struct{}
	explicitStop         bool
	cancelDiscoveryOnEnd bool
}

func (s *shell) canSuppressVoiceToolPrompt(tool *voiceTool) bool {
	return s.voicePromptSkipReason(tool) == voicePromptSkipNone
}

func voicePromptToolSupported(tool *voiceTool) bool {
	return tool != nil && tool.voicePromptBundleID != ""
}

func (s *shell) voicePromptSkipReason(tool *voiceTool) voicePromptSkipReason {
	if s == nil {
		return voicePromptSkipNotReady
	}
	if !voicePromptToolSupported(tool) {
		return voicePromptSkipTargetUnavailable
	}
	if !s.preferencesState.value.OnlyShowMiMacVoicePrompt {
		return voicePromptSkipDisabled
	}
	if s.closing || s.liveAudio.retiring {
		return voicePromptSkipRetiring
	}
	mode := s.preferencesState.value.VoicePresentation
	if mode != voicePresentationMiMacSphere && mode != voicePresentationDotBar {
		return voicePromptSkipStyleIneligible
	}
	if s.currentVoiceTool != tool.id || s.liveAudio.toolID != tool.id || s.preferencesState.loadFailed {
		return voicePromptSkipNotReady
	}
	if tool.voicePromptSuppressor == nil {
		return voicePromptSkipBaselineUnavailable
	}
	if s.voiceOverlay.err != nil || !s.voicePresentationActive() {
		return voicePromptSkipOverlayUnavailable
	}
	return voicePromptSkipNone
}

// prepareVoicePromptPresentation captures the selected adapter's baseline
// after route preflight and immediately before Core posts its existing key.
func (s *shell) prepareVoicePromptPresentation() {
	s.prepareVoicePromptFor(s.liveAudio.connection, s.liveAudio.appPath)
}

func (s *shell) prepareVoicePromptFor(connection *liveAudioConnection, appPath string) {
	a := &s.voiceOverlay.voicePrompt
	a.discardBaseline()
	a.pendingTrace = nil
	tool := s.selectedVoiceTool()
	if !voicePromptToolSupported(tool) {
		return
	}
	snapshot := &voicePromptTraceSnapshot{
		hideEnabled: s.preferencesState.value.OnlyShowMiMacVoicePrompt,
		skipReason:  s.voicePromptSkipReason(tool),
		path:        a.tracePath(),
	}
	a.pendingTrace = snapshot
	if snapshot.skipReason != voicePromptSkipNone {
		return
	}
	a.finishCompletedWorkers()
	for _, job := range a.jobs {
		if job.explicitStop {
			snapshot.skipReason = voicePromptSkipRetiring
			return // Wait for explicitly requested cleanup.
		}
		// Core has admitted a new press only after the previous session ended.
		// Stop its remaining discovery window before this press posts its key.
		s.finishVoicePromptPresentation(job.token)
		if job.cancelSearch != nil {
			job.cancelSearch()
		}
	}

	if connection == nil {
		snapshot.skipReason = voicePromptSkipNotReady
		return
	}
	select {
	case <-connection.Done():
	default:
		snapshot.skipReason = voicePromptSkipNotReady
		return
	}
	route, ok := connection.route.(voicePromptTarget)
	if !ok {
		snapshot.skipReason = voicePromptSkipTargetUnavailable
		return
	}
	bundleID, pid, executableName, ok := route.voicePromptTarget()
	if !ok {
		snapshot.skipReason = voicePromptSkipTargetUnavailable
		return
	}
	if pid <= 0 || bundleID != tool.voicePromptBundleID || executableName == "" || appPath == "" {
		snapshot.skipReason = voicePromptSkipIdentityMismatch
		return
	}
	executable := filepath.Join(appPath, "Contents", "MacOS", executableName)
	if filepath.Base(executable) != executableName || !filepath.IsAbs(executable) {
		snapshot.skipReason = voicePromptSkipIdentityMismatch
		return
	}
	if tool.voicePromptOnPrepare && !s.ensureVoiceOverlayView() {
		snapshot.skipReason = voicePromptSkipOverlayUnavailable
		return
	}
	baseline := tool.voicePromptSuppressor(pid, executable)
	if baseline == nil {
		a.preparationFailure = "prompt_baseline_unavailable"
		snapshot.skipReason = voicePromptSkipBaselineUnavailable
		return
	}
	if err := baseline.PrepareObservation(); err != nil {
		a.preparationFailure = "prompt_observer_unavailable"
		snapshot.skipReason = voicePromptSkipObserverUnavailable
		baseline.CloseObservation()
		return
	}
	a.baseline = baseline
	a.baselineTracePath = snapshot.path
}

func (a *voicePromptPresentation) finishCompletedWorkers() {
	if a == nil {
		return
	}
	for token, job := range a.jobs {
		select {
		case <-job.done:
			delete(a.jobs, token)
		default:
		}
	}
}

func (s *shell) startVoicePromptAfterShortcut(token bridge.SessionToken) {
	if s == nil || token == (bridge.SessionToken{}) {
		return
	}
	tool := s.selectedVoiceTool()
	if !voicePromptToolSupported(tool) {
		return
	}
	a := &s.voiceOverlay.voicePrompt
	if a.lastTracedToken == token {
		return
	}
	snapshot := a.pendingTrace
	if snapshot == nil {
		snapshot = &voicePromptTraceSnapshot{
			hideEnabled: s.preferencesState.value.OnlyShowMiMacVoicePrompt,
			skipReason:  s.voicePromptSkipReason(tool),
			path:        a.baselineTracePath,
		}
	}
	snapshot.token = token
	if snapshot.skipReason != voicePromptSkipNone {
		a.pendingTrace = nil
		a.lastTracedToken = token
		writeVoicePromptTrace(*snapshot, token, "prompt_skipped", nil, nil, time.Time{}, time.Time{})
		return
	}
	if !tool.voicePromptOnPrepare {
		// This tool starts observation from the session frame. Keep the press
		// snapshot until that frame arrives, or until a short press ends.
		a.pendingTrace = snapshot
		return
	}
	s.startVoicePromptDiscovery(token, true)
}

func (s *shell) syncVoicePromptPresentation(frame voiceOverlayFrame) {
	a := &s.voiceOverlay.voicePrompt
	a.finishCompletedWorkers()
	tool := s.selectedVoiceTool()
	if !s.canSuppressVoiceToolPrompt(tool) {
		s.recordShortVoicePromptSkip(s.voicePromptSkipReason(tool))
		s.stopVoicePromptPresentation()
		return
	}
	if !frame.Visible {
		s.recordShortVoicePromptSkip(voicePromptSkipNotReady)
		a.discardBaseline()
		a.pendingTrace = nil
		for token := range a.jobs {
			s.finishVoicePromptPresentation(token)
		}
		return
	}
	if frame.Token == (bridge.SessionToken{}) {
		s.recordShortVoicePromptSkip(voicePromptSkipNotReady)
		a.discardBaseline()
		a.pendingTrace = nil
		return
	}
	for token := range a.jobs {
		if token != frame.Token {
			// A stale lease can outlive a session ending. Let its owner wait for
			// orderOut; never restore it merely because a new session appeared.
			s.finishVoicePromptPresentation(token)
			if job := a.jobs[token]; job != nil && job.cancelSearch != nil {
				job.cancelSearch()
			}
		}
	}
	if job := a.jobs[frame.Token]; job != nil {
		if frame.Phase == bridge.PhaseDraining && job.cancelDiscoveryOnEnd {
			// Key-up closes discovery. An already parked recorder stays
			// parked until the vendor dismisses it after finishing the text.
			job.cancelSearch()
		}
		return
	}
	// An input method can show its recorder before its audio route is ready.
	preparing := tool.voicePromptOnPrepare && frame.Phase == bridge.PhasePreparing
	if !preparing && frame.Phase != bridge.PhaseCapturing {
		if frame.Phase != bridge.PhasePreparing {
			s.recordShortVoicePromptSkip(voicePromptSkipNotReady)
			a.discardBaseline()
		}
		return
	}
	s.startVoicePromptDiscovery(frame.Token, tool.voicePromptOnPrepare)
}

func (s *shell) startVoicePromptDiscovery(token bridge.SessionToken, cancelOnEnd bool) {
	if s == nil || token == (bridge.SessionToken{}) {
		return
	}
	a := &s.voiceOverlay.voicePrompt
	if a.lastTracedToken == token {
		return
	}
	if a.jobs[token] != nil {
		return
	}
	snapshot := a.pendingTrace
	a.pendingTrace = nil
	if snapshot == nil {
		tool := s.selectedVoiceTool()
		snapshot = &voicePromptTraceSnapshot{
			hideEnabled: s.preferencesState.value.OnlyShowMiMacVoicePrompt,
			skipReason:  s.voicePromptSkipReason(tool),
			path:        a.baselineTracePath,
		}
	}
	snapshot.token = token
	if snapshot.skipReason != voicePromptSkipNone {
		a.lastTracedToken = token
		writeVoicePromptTrace(*snapshot, token, "prompt_skipped", nil, nil, time.Time{}, time.Time{})
		a.preparationFailure = ""
		return
	}
	if currentReason := s.voicePromptSkipReason(s.selectedVoiceTool()); currentReason != voicePromptSkipNone {
		snapshot.skipReason = currentReason
		a.lastTracedToken = token
		writeVoicePromptTrace(*snapshot, token, "prompt_skipped", nil, nil, time.Time{}, time.Time{})
		a.preparationFailure = ""
		return
	}
	if a.baseline == nil {
		snapshot.skipReason = voicePromptSkipBaselineUnavailable
		a.lastTracedToken = token
		writeVoicePromptTrace(*snapshot, token, "prompt_skipped", errVoicePromptObservationUnavailable, nil, time.Time{}, time.Time{})
		a.preparationFailure = ""
		return
	}
	baseline, tracePath := a.baseline, snapshot.path
	a.lastTracedToken = token
	a.baseline = nil
	a.baselineTracePath = ""
	ctx, cancel := context.WithCancel(context.Background())
	ended, done := make(chan struct{}), make(chan struct{})
	// Discovery belongs to this press. Each adapter bounds its own polling;
	// an event-driven adapter can sleep until a late recorder or session end.
	searchCtx, cancelSearch := context.WithCancel(ctx)
	job := &voicePromptPresentationJob{
		token: token, cancel: cancel, cancelSearch: cancelSearch,
		sessionEnd: ended, done: done, cancelDiscoveryOnEnd: cancelOnEnd,
	}
	if a.jobs == nil {
		a.jobs = make(map[bridge.SessionToken]*voicePromptPresentationJob)
	}
	a.jobs[token] = job
	go func(job *voicePromptPresentationJob) {
		defer close(done)
		startedAt := time.Now()
		var timing *windowlease.Timing
		if tracePath != "" {
			searchCtx, timing = windowlease.WithTiming(searchCtx, startedAt)
		}
		lease, outcome, err := baseline.Suppress(searchCtx)
		finishedAt := time.Now()
		job.cancelSearch()
		defer func() {
			if timing != nil {
				timing.Finish()
			}
			writeVoicePromptTrace(*snapshot, job.token, voicePromptOutcome(outcome), err, timing, startedAt, finishedAt)
		}()
		if lease == nil {
			return
		}
		if maintainer, ok := lease.(voicePromptLeaseMaintainer); ok {
			_ = maintainer.Maintain(ctx, job.sessionEnd)
			return
		}
		select {
		case <-ctx.Done():
			_ = lease.Restore(context.Background())
		case <-job.sessionEnd:
			_ = lease.RestoreAfterDismissal(ctx)
		}
	}(job)
}

func (s *shell) recordShortVoicePromptSkip(reason voicePromptSkipReason) {
	if s == nil {
		return
	}
	a := &s.voiceOverlay.voicePrompt
	snapshot := a.pendingTrace
	if snapshot == nil || snapshot.token == (bridge.SessionToken{}) || a.lastTracedToken == snapshot.token {
		return
	}
	if snapshot.skipReason == voicePromptSkipNone {
		snapshot.skipReason = reason
		if snapshot.skipReason == voicePromptSkipNone {
			snapshot.skipReason = voicePromptSkipNotReady
		}
	}
	a.lastTracedToken = snapshot.token
	writeVoicePromptTrace(*snapshot, snapshot.token, "prompt_skipped", nil, nil, time.Time{}, time.Time{})
	a.pendingTrace = nil
}

func voicePromptOutcome(outcome string) string {
	switch outcome {
	case string(windowlease.OutcomeUnchanged), string(windowlease.OutcomeSuppressed),
		string(windowlease.OutcomeSuppressedPrepaint), string(windowlease.OutcomeSuppressedOnShow),
		string(windowlease.OutcomeAmbiguous), string(windowlease.OutcomeCancelled), string(windowlease.OutcomeUnavailable):
		return "prompt_" + outcome
	default:
		return "prompt_unknown"
	}
}

func writeVoicePromptTrace(snapshot voicePromptTraceSnapshot, token bridge.SessionToken, event string, err error, timing *windowlease.Timing, startedAt, finishedAt time.Time) {
	if snapshot.path == "" || token == (bridge.SessionToken{}) {
		return
	}
	at := finishedAt
	if at.IsZero() {
		at = time.Now()
	}
	record := audioTraceRecord(at, os.Getpid(), token.Device().Generation(), 0, token.ID(), event, err)
	appendPrivateTrace(snapshot.path, record+voicePromptTraceFields(snapshot, timing, startedAt, finishedAt))
}

func voicePromptTraceFields(snapshot voicePromptTraceSnapshot, timing *windowlease.Timing, startedAt, finishedAt time.Time) string {
	reason := snapshot.skipReason
	switch reason {
	case voicePromptSkipNone, voicePromptSkipDisabled, voicePromptSkipNotReady, voicePromptSkipRetiring,
		voicePromptSkipStyleIneligible, voicePromptSkipTargetUnavailable, voicePromptSkipIdentityMismatch,
		voicePromptSkipOverlayUnavailable, voicePromptSkipBaselineUnavailable, voicePromptSkipObserverUnavailable:
	default:
		reason = voicePromptSkipNotReady
	}
	candidateCount := 0
	var (
		detectUS, guardUS, setBeginUS, setDoneUS, readbackUS, cleanupUS      int64 = -1, -1, -1, -1, -1, -1
		noticeUS, classifyBeginUS, classifyDoneUS, focusBeginUS, focusDoneUS int64 = -1, -1, -1, -1, -1
		noticeToSetUS                                                        int64 = -1
		verifiedAfterShow                                                    bool
		action                                                               = "none"
	)
	discoverUS := int64(-1)
	if !startedAt.IsZero() && !finishedAt.IsZero() {
		discoverUS = finishedAt.Sub(startedAt).Microseconds()
	}
	if timing != nil {
		candidateCount = timing.CandidateCount
		detectUS, guardUS = timing.DetectUS, timing.GuardUS
		setBeginUS, setDoneUS, readbackUS, cleanupUS = timing.SetBeginUS, timing.SetDoneUS, timing.ReadbackUS, timing.CleanupUS
		noticeUS, classifyBeginUS, classifyDoneUS = timing.NoticeUS, timing.ClassifyBeginUS, timing.ClassifyDoneUS
		focusBeginUS, focusDoneUS, noticeToSetUS = timing.FocusBeginUS, timing.FocusDoneUS, timing.NoticeToSetUS
		verifiedAfterShow, action = timing.VerifiedAfterShow, timing.Action
	}
	fields := fmt.Sprintf(" prompt_hide_enabled=%t prompt_skip_reason=%s prompt_candidate_count=%d"+
		" prompt_reject_geometry=%t prompt_reject_layer=%t prompt_reject_children=%t prompt_reject_identity=%t"+
		" prompt_reject_capability=%t prompt_reject_visibility=%t prompt_reject_ambiguous=%t prompt_reject_other=%t",
		snapshot.hideEnabled, reason, candidateCount,
		timing != nil && timing.Rejected(windowlease.CandidateRejectGeometry),
		timing != nil && timing.Rejected(windowlease.CandidateRejectLayer),
		timing != nil && timing.Rejected(windowlease.CandidateRejectChildren),
		timing != nil && timing.Rejected(windowlease.CandidateRejectIdentity),
		timing != nil && timing.Rejected(windowlease.CandidateRejectCapability),
		timing != nil && timing.Rejected(windowlease.CandidateRejectVisibility),
		timing != nil && timing.Rejected(windowlease.CandidateRejectAmbiguous),
		timing != nil && timing.Rejected(windowlease.CandidateRejectOther))
	if timing == nil || startedAt.IsZero() || finishedAt.IsZero() {
		return fields
	}
	if action != "position" && action != "hidden" {
		action = "none"
	}
	return fields + fmt.Sprintf(" discover_us=%d detect_us=%d guard_us=%d set_begin_us=%d set_done_us=%d readback_us=%d cleanup_us=%d verified_after_show=%t"+
		" action=%s notice_us=%d classify_begin_us=%d classify_done_us=%d focus_begin_us=%d focus_done_us=%d notice_to_set_us=%d",
		discoverUS, detectUS, guardUS, setBeginUS, setDoneUS, readbackUS, cleanupUS, verifiedAfterShow,
		action, noticeUS, classifyBeginUS, classifyDoneUS, focusBeginUS, focusDoneUS, noticeToSetUS)
}

// finishVoicePromptPresentation requests normal end-of-session cleanup. The
// adapter keeps ownership through dismissal and applies its cleanup policy.
func (s *shell) finishVoicePromptPresentation(token bridge.SessionToken) {
	if s == nil || token == (bridge.SessionToken{}) {
		return
	}
	a := &s.voiceOverlay.voicePrompt
	job := a.jobs[token]
	if job == nil {
		return
	}
	select {
	case <-job.sessionEnd:
	default:
		if job.cancelDiscoveryOnEnd {
			job.cancelSearch()
		}
		close(job.sessionEnd)
	}
}

// stopVoicePromptPresentation is reserved for an explicit preference, target,
// style, or app-lifecycle change. Cancelling the worker asks the adapter to
// release its presentation resources immediately.
func (s *shell) stopVoicePromptPresentation() {
	if s == nil {
		return
	}
	a := &s.voiceOverlay.voicePrompt
	s.recordShortVoicePromptSkip(voicePromptSkipRetiring)
	a.discardBaseline()
	a.pendingTrace = nil
	for _, job := range a.jobs {
		if job.explicitStop {
			continue
		}
		job.explicitStop = true
		job.cancel()
	}
}

// waitVoicePromptPresentationRestore is reserved for app shutdown. Preference
// changes cancel workers and let adapter cleanup finish off-thread.
// Shutdown joins so the host does not exit while a native window lease remains.
func (s *shell) waitVoicePromptPresentationRestore() {
	if s == nil {
		return
	}
	a := &s.voiceOverlay.voicePrompt
	s.recordShortVoicePromptSkip(voicePromptSkipRetiring)
	a.discardBaseline()
	a.pendingTrace = nil
	for _, job := range a.jobs {
		<-job.done
	}
	a.finishCompletedWorkers()
}
