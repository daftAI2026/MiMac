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
	if s == nil {
		return false
	}
	mode := s.preferencesState.value.VoicePresentation
	return tool != nil && tool.voicePromptSuppressor != nil && tool.voicePromptBundleID != "" &&
		s.preferencesState.value.OnlyShowMiMacVoicePrompt && !s.preferencesState.loadFailed && !s.closing &&
		(mode == voicePresentationMiMacSphere || mode == voicePresentationDotBar) &&
		s.currentVoiceTool == tool.id && s.liveAudio.toolID == tool.id && !s.liveAudio.retiring &&
		s.voicePresentationActive() && s.voiceOverlay.err == nil
}

// prepareVoicePromptPresentation captures the selected adapter's baseline
// after route preflight and immediately before Core posts its existing key.
func (s *shell) prepareVoicePromptPresentation() {
	s.prepareVoicePromptFor(s.liveAudio.connection, s.liveAudio.appPath)
}

func (s *shell) prepareVoicePromptFor(connection *liveAudioConnection, appPath string) {
	a := &s.voiceOverlay.voicePrompt
	a.discardBaseline()
	tool := s.selectedVoiceTool()
	if !s.canSuppressVoiceToolPrompt(tool) {
		return
	}
	a.finishCompletedWorkers()
	for _, job := range a.jobs {
		if job.explicitStop {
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
		return
	}
	select {
	case <-connection.Done():
	default:
		return
	}
	route, ok := connection.route.(voicePromptTarget)
	if !ok {
		return
	}
	bundleID, pid, executableName, ok := route.voicePromptTarget()
	if !ok || pid <= 0 || bundleID != tool.voicePromptBundleID || executableName == "" || appPath == "" {
		return
	}
	executable := filepath.Join(appPath, "Contents", "MacOS", executableName)
	if filepath.Base(executable) != executableName || !filepath.IsAbs(executable) {
		return
	}
	if tool.voicePromptOnPrepare && !s.ensureVoiceOverlayView() {
		return
	}
	// Resolving the packaged user data path can touch the filesystem. Do it
	// before capturing the baseline so it cannot delay discovery after posting.
	tracePath := a.tracePath()
	baseline := tool.voicePromptSuppressor(pid, executable)
	if baseline == nil {
		a.preparationFailure = "prompt_baseline_unavailable"
		return
	}
	if err := baseline.PrepareObservation(); err != nil {
		a.preparationFailure = "prompt_observer_unavailable"
		baseline.CloseObservation()
		return
	}
	a.baseline = baseline
	a.baselineTracePath = tracePath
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
	tool := s.selectedVoiceTool()
	if !s.canSuppressVoiceToolPrompt(tool) || !tool.voicePromptOnPrepare {
		return
	}
	s.startVoicePromptDiscovery(token, true)
}

func (s *shell) syncVoicePromptPresentation(frame voiceOverlayFrame) {
	a := &s.voiceOverlay.voicePrompt
	a.finishCompletedWorkers()
	tool := s.selectedVoiceTool()
	if !s.canSuppressVoiceToolPrompt(tool) {
		s.stopVoicePromptPresentation()
		return
	}
	if !frame.Visible {
		a.discardBaseline()
		for token := range a.jobs {
			s.finishVoicePromptPresentation(token)
		}
		return
	}
	if frame.Token == (bridge.SessionToken{}) {
		a.discardBaseline()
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
			a.discardBaseline()
		}
		return
	}
	s.startVoicePromptDiscovery(frame.Token, tool.voicePromptOnPrepare)
}

func (s *shell) startVoicePromptDiscovery(token bridge.SessionToken, cancelOnEnd bool) {
	a := &s.voiceOverlay.voicePrompt
	if a.jobs[token] != nil {
		return
	}
	if a.baseline == nil {
		if a.preparationFailure != "" {
			traceAudioSession(token.Device().Generation(), 0, token.ID(), a.preparationFailure, errVoicePromptObservationUnavailable)
			a.preparationFailure = ""
		}
		return
	}
	baseline, tracePath := a.baseline, a.baselineTracePath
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
		if timing != nil {
			defer func() {
				timing.Finish()
				record := audioTraceRecord(finishedAt, os.Getpid(), job.token.Device().Generation(), 0, job.token.ID(), "prompt_"+outcome, err)
				appendPrivateTrace(tracePath, fmt.Sprintf("%s discover_us=%d detect_us=%d guard_us=%d set_begin_us=%d set_done_us=%d readback_us=%d cleanup_us=%d verified_after_show=%t"+
					" action=%s notice_us=%d classify_begin_us=%d classify_done_us=%d focus_begin_us=%d focus_done_us=%d notice_to_set_us=%d",
					record, finishedAt.Sub(startedAt).Microseconds(), timing.DetectUS, timing.GuardUS, timing.SetBeginUS, timing.SetDoneUS, timing.ReadbackUS, timing.CleanupUS, timing.VerifiedAfterShow,
					timing.Action, timing.NoticeUS, timing.ClassifyBeginUS, timing.ClassifyDoneUS, timing.FocusBeginUS, timing.FocusDoneUS, timing.NoticeToSetUS))
			}()
		}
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
	a.discardBaseline()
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
	a.discardBaseline()
	for _, job := range a.jobs {
		<-job.done
	}
	a.finishCompletedWorkers()
}
