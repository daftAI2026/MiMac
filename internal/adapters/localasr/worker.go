// [INPUT] A pinned catalog model, route lifecycle, host activity, bounded PCM, optional prompt, acoustic window or same-press draft.
// [OUTPUT] A final or preview transcript or error and content-free request and short-tail diagnostics.
// [POS] Host-leased local inference. Update CLAUDE.md when its lifecycle changes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package localasr

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	workerProtocol     = 3
	workerMessageLimit = 1 << 20
	workerIdleTimeout  = 10 * time.Minute
	maxPromptBytes     = 128
	maxPromptTerms     = 8
	maxDraftBytes      = 4096 // optional, one completed pause before the first 20 seconds
)

var (
	// ErrWorkerExited marks a worker that became unavailable after it had sent
	// its ready response.
	ErrWorkerExited = errors.New("local ASR: ready worker exited unexpectedly")
	// ErrWorkerGenerationInvalid marks work that belongs to a retired worker
	// generation and can no longer be submitted.
	ErrWorkerGenerationInvalid = errors.New("local ASR: worker generation is no longer current")
	// ErrWorkerProtocolCancelled marks a cancellation response from the worker
	// protocol. It is distinct from cancellation of the parent request context.
	ErrWorkerProtocolCancelled = errors.New("local ASR: worker cancelled the request")
	ErrWorkerContextCanceled   = errors.New("local ASR: recognition context ended")
	ErrWorkerRequestFailed     = errors.New("local ASR: managed recognition failed")

	errRuntimeClosed       = errors.Join(context.Canceled, errors.New("local ASR: runtime closed"))
	errWorkerReclaimed     = errors.New("local ASR: worker reclaimed")
	errWorkerRetired       = errors.New("local ASR: worker retired")
	errWorkerIdleTimeout   = errors.New("local ASR: worker idle timeout")
	errWorkerPressReleased = errors.New("local ASR: press released before worker startup completed")
)

// WorkerExitReason is a stable, low-cardinality reason for the current worker
// generation's termination. Its string values are suitable for host traces.
type WorkerExitReason string

const (
	WorkerExitReasonNone              WorkerExitReason = "none"
	WorkerExitReasonUnexpected        WorkerExitReason = "unexpected_exit"
	WorkerExitReasonReclaimed         WorkerExitReason = "reclaimed"
	WorkerExitReasonRetired           WorkerExitReason = "retired"
	WorkerExitReasonIdleTimeout       WorkerExitReason = "idle_timeout"
	WorkerExitReasonContextCancelled  WorkerExitReason = "context_cancelled"
	WorkerExitReasonDeadlineExceeded  WorkerExitReason = "deadline_exceeded"
	WorkerExitReasonProtocolCancelled WorkerExitReason = "protocol_cancelled"
	WorkerExitReasonRuntimeClosed     WorkerExitReason = "runtime_closed"
)

// AudioStats describes the complete s16le batch presented for managed decoding.
// Zero samples means no batch. A nonzero sample warrants decoding, but does
// not establish that the recording contains speech.
type AudioStats struct {
	ReceivedSamples  int
	DigitalZeroSkips int
	HasNonZeroPCM    bool
}

// WorkerMetadata snapshots the generation and request state for one
// recognizer. RequestIssued is scoped to that recognizer even when the warm
// worker is shared by later presses.
type WorkerMetadata struct {
	Generation    uint64
	RecoveryFrom  uint64 // previous generation of a local suffix recovery
	RequestIssued bool
	Audio         AudioStats
	ShortTail     ShortTailStats
	ExitReason    WorkerExitReason
}

// WorkerFailure carries a classified worker error and the metadata needed by
// the host trace without including transcript or audio contents.
type WorkerFailure struct {
	Kind     error
	Metadata WorkerMetadata
	Cause    error
}

func (e *WorkerFailure) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%v: %v", e.Kind, e.Cause)
	}
	return e.Kind.Error()
}

func (e *WorkerFailure) Unwrap() error { return e.Cause }

func (e *WorkerFailure) Is(target error) bool { return errors.Is(e.Kind, target) }

// FailureInfo extracts metadata from any wrapped local worker failure.
func FailureInfo(err error) (WorkerMetadata, bool) {
	var failure *WorkerFailure
	if !errors.As(err, &failure) {
		return WorkerMetadata{}, false
	}
	return failure.Metadata, true
}

// Runtime belongs to the live route or a standalone recorded task. The host
// exclusively leases it until the recognizer has closed.
type Runtime struct {
	resources   string
	idleTimeout time.Duration
	command     func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error)
	keepRunning func(string) func()

	launches       sync.WaitGroup
	requestMu      sync.Mutex // Only one request may use the worker protocol at a time.
	mu             sync.Mutex
	closed         bool
	finals         int         // waiting or running, guarded by mu
	failedPreview  *workerLoad // only a failed preview permits rebinding a final
	load           *workerLoad
	generation     uint64
	recoverable    uint64 // unexpected exit still owned by the sole open press
	presses        int
	decoding       bool
	timer          *time.Timer
	idleGeneration uint64
	sequence       uint64
}

type startupReason uint8

const (
	startupForPress startupReason = iota + 1
	startupForWarmup
)

const (
	activityForPressStartup = "Starting local speech model for recognition"
	activityForDecode       = "Recognizing with local speech model"
	activityForWarmup       = "Preparing local speech model"
)

// workerLoad owns the sole startup and its process. Closing done publishes
// worker and err, including when retirement interrupted the launch.
type workerLoad struct {
	// Protected by Runtime.mu. A final seals all earlier snapshots.
	epoch          uint64
	cancelPreview  context.CancelFunc
	successor      *workerLoad
	model          Recommendation
	plugin         *Plugin
	reason         startupReason
	generation     uint64
	startContext   context.Context
	cancel         func(error)
	done           chan struct{}
	worker         *modelWorker
	err            error
	exitReason     WorkerExitReason
	reclaimPending bool
	invalidated    bool
	releaseStartup func()
}

type workerRequest struct {
	priority     RequestPriority
	rebound      *workerLoad // guarded by Runtime.mu
	epoch        uint64
	grace        time.Duration
	options      RequestOptions
	windowID     string         // wire ID only for the current press’s preview producer
	retiredTail  uint64         // same press only, written by the single tail producer after a fenced cancellation
	tail         tailWindow     // one window or draft, protected by Runtime.mu
	shortTail    ShortTailStats // press-local totals, protected by Runtime.mu
	preview      pauseDraft     // completed prefix of this request only, guarded by Runtime.mu
	audio        AudioStats     // guarded by Runtime.mu
	issued       atomic.Bool
	recoveryFrom uint64         // nonzero only for a fresh suffix decoder
	resume       *suffixAttempt // guarded by Runtime.mu, never lent to a later press
}

func NewRuntime(resources string, keepRunning func(string) func()) *Runtime {
	return &Runtime{resources: resources, idleTimeout: workerIdleTimeout, keepRunning: keepRunning}
}

func (r *Runtime) Close() error {
	r.mu.Lock()
	r.closed = true
	r.releaseWorker(errRuntimeClosed)
	r.mu.Unlock()
	// Startup activity releases marshal to the UI. Only the background owner
	// joins them, after publication is fenced and with no runtime lock held.
	r.launches.Wait()
	return nil
}

// Reclaim interrupts startup or inference and waits for the child to exit.
func (r *Runtime) Reclaim() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseWorker(errWorkerReclaimed)
}

// BindReclaim fences the current generation immediately and returns a
// generation-scoped reclaim callback. The fence prevents a subsequent press
// from reusing the same worker before the callback runs.
func (r *Runtime) BindReclaim() func() {
	r.mu.Lock()
	r.failedPreview = nil
	r.recoverable = 0
	load := r.load
	if load != nil {
		load.reclaimPending = true
		r.markExitReasonLocked(load, WorkerExitReasonReclaimed)
	}
	r.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if load != nil && r.load == load {
				r.releaseWorker(errWorkerReclaimed)
			}
		})
	}
}

// ReclaimIdle sheds the model before sleep while preserving a press in progress.
func (r *Runtime) ReclaimIdle() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.presses == 0 && !r.decoding {
		r.releaseWorker(errWorkerIdleTimeout)
	}
}

// Warm prepares a managed manifest on its owning route. Loopback imports
// continue to be served by their existing endpoint.
func (r *Runtime) Warm(ctx context.Context, path string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	plugin, err := readManifest(ctx, path)
	if err != nil {
		return err
	}
	if model, managed := plugin.managedModel(); managed {
		load := r.warm(ctx, plugin, model)
		if load == nil {
			if err := contextError(ctx); err != nil {
				return err
			}
			return context.Canceled
		}
		select {
		case <-ctx.Done():
			return contextError(ctx)
		case <-load.done:
			return load.err
		}
	}
	return contextError(ctx)
}

func (r *Runtime) warm(ctx context.Context, plugin *Plugin, model Recommendation) *workerLoad {
	if ctx == nil || ctx.Err() != nil {
		return nil
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return nil
	}
	release := r.acquireActivity(activityForWarmup)
	r.mu.Lock()
	if ctx.Err() != nil || r.closed {
		r.mu.Unlock()
		release()
		return nil
	}
	load, created := r.ensureWorker(plugin, model, startupForWarmup, release)
	r.mu.Unlock()
	if !created {
		release()
	}
	return load
}

func (r *Runtime) beginPress(ctx context.Context, plugin *Plugin, model Recommendation) (*workerLoad, func(), error) {
	r.mu.Lock()
	if err := contextError(ctx); err != nil {
		r.mu.Unlock()
		return nil, nil, err
	}
	if r.closed {
		r.mu.Unlock()
		return nil, nil, errRuntimeClosed
	}
	if load := r.matchingWorker(plugin); load != nil {
		r.presses++
		r.stopIdleTimer()
		r.mu.Unlock()
		return load, r.pressRelease(ctx), nil
	}
	r.mu.Unlock()

	// KeepRunning marshals synchronously to MyGo's main thread. Acquire before
	// taking Runtime.mu so a suspend callback can always reclaim the route.
	releaseStartup := r.acquireActivity(activityForPressStartup)
	r.mu.Lock()
	if err := contextError(ctx); err != nil {
		r.mu.Unlock()
		releaseStartup()
		return nil, nil, err
	}
	if r.closed {
		r.mu.Unlock()
		releaseStartup()
		return nil, nil, errRuntimeClosed
	}
	r.presses++
	r.stopIdleTimer()
	load, created := r.ensureWorker(plugin, model, startupForPress, releaseStartup)
	r.mu.Unlock()
	if !created {
		releaseStartup()
	}
	return load, r.pressRelease(ctx), nil
}

func (r *Runtime) pressRelease(ctx context.Context) func() {
	var once sync.Once
	releasePress := func(cause error) {
		r.mu.Lock()
		r.presses--
		if r.presses == 0 {
			r.recoverable = 0
		}
		if r.presses == 0 && !r.decoding && r.load != nil {
			select {
			case <-r.load.done:
				r.scheduleIdle()
			default:
				if cause == nil {
					cause = errWorkerPressReleased
				}
				r.releaseWorker(cause)
			}
		}
		r.mu.Unlock()
	}
	release := func(cause error) { once.Do(func() { releasePress(cause) }) }
	stop := context.AfterFunc(ctx, func() { release(contextError(ctx)) })
	return func() {
		stop()
		release(nil)
	}
}

func (r *Runtime) acquireActivity(reason string) func() {
	if r.keepRunning == nil {
		return func() {}
	}
	release := r.keepRunning(reason)
	if release == nil {
		return func() {}
	}
	var once sync.Once
	return func() { once.Do(release) }
}

// ensureWorker is called with mu held. A matching press and Drain share the
// same load, including its initialization result, with route warmup.
func (r *Runtime) matchingWorker(plugin *Plugin) *workerLoad {
	load := r.load
	if load == nil || load.reclaimPending || !load.matches(plugin) {
		return nil
	}
	select {
	case <-load.done:
		if load.err != nil || load.worker == nil || load.worker.exited() {
			r.markWorkerExitLocked(load)
			return nil
		}
	default:
	}
	r.stopIdleTimer()
	return load
}

// ensureWorker is called with mu held and may return an existing matching load.
func (r *Runtime) ensureWorker(plugin *Plugin, model Recommendation, reason startupReason, releaseStartup func()) (*workerLoad, bool) {
	if load := r.matchingWorker(plugin); load != nil {
		return load, false
	}
	cause := errWorkerRetired
	if r.load != nil && r.load.reclaimPending {
		cause = errWorkerReclaimed
	}
	previous := r.failedPreview
	r.releaseWorker(cause)
	base, cancelCause := context.WithCancelCause(context.Background())
	ctx, timeoutCancel := context.WithTimeout(base, DrainTimeout)
	cancel := func(cause error) {
		cancelCause(cause)
		timeoutCancel()
	}
	r.generation++
	load := &workerLoad{
		plugin: plugin, model: model, reason: reason, generation: r.generation, startContext: ctx,
		cancel: cancel, done: make(chan struct{}), releaseStartup: releaseStartup,
		exitReason: WorkerExitReasonNone,
	}
	if previous != nil && previous.matches(plugin) {
		previous.successor = load
	}
	r.load = load
	r.launches.Go(func() { r.launch(ctx, load, model) })
	return load, true
}

func (r *Runtime) launch(ctx context.Context, load *workerLoad, model Recommendation) {
	load.worker, load.err = r.start(ctx, load.plugin, model, load.reason)
	releaseStartup := load.releaseStartup
	load.releaseStartup = nil
	close(load.done)
	// Publish completion before releasing through MyGo's synchronous main-thread
	// bridge. A sleep/lock callback may be waiting for done on that thread.
	if releaseStartup != nil {
		releaseStartup()
	}
	r.mu.Lock()
	if r.load == load {
		if load.err != nil {
			cause := contextError(ctx)
			if cause == nil {
				cause = load.err
			}
			r.releaseWorker(cause)
		} else {
			r.scheduleIdle()
		}
	}
	r.mu.Unlock()
	if load.err == nil {
		<-load.worker.done
		r.mu.Lock()
		r.markWorkerExitLocked(load)
		if r.load == load {
			r.releaseWorker(ErrWorkerExited)
		}
		r.mu.Unlock()
	}
}

func (r *Runtime) start(ctx context.Context, plugin *Plugin, model Recommendation, reason startupReason) (*modelWorker, error) {
	if err := plugin.checkAssets(ctx); err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	var speechWire bool
	var err error
	if r.command != nil {
		cmd, speechWire, err = r.command(ctx, plugin, model)
	} else {
		cmd, speechWire, err = workerCommand(r.resources, plugin, model, reason)
	}
	if err != nil {
		return nil, err
	}
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	worker, err := startWorker(cmd, speechWire)
	if err != nil {
		return nil, fmt.Errorf("local ASR: launch worker: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { worker.killFor(exitReasonFor(contextError(ctx))) })
	err = worker.ready(model.ID)
	stop()
	if cause := contextError(ctx); cause != nil {
		err = cause
	}
	if err != nil {
		worker.close()
		return nil, err
	}
	return worker, nil
}

func (r *Runtime) transcribe(ctx context.Context, pcm []byte, load *workerLoad) (string, error) {
	return r.transcribeRequest(ctx, pcm, load, nil)
}

// Either byte of an s16le sample can carry the only nonzero bit. Never
// trim pauses or use the capture meter's quiet threshold here.
func hasNonZeroPCM(pcm []byte) bool {
	for _, b := range pcm {
		if b != 0 {
			return true
		}
	}
	return false
}

func (r *Runtime) transcribeRequest(ctx context.Context, pcm []byte, load *workerLoad, request *workerRequest) (string, error) {
	if cause := contextError(ctx); cause != nil {
		return "", cause
	}
	preview := request != nil && request.priority == PriorityPreview
	if preview {
		// Activity can marshal to the main thread. Never hold the wire
		// while waiting for it on behalf of a preview.
		release := r.acquireActivity(activityForDecode)
		defer release()
		var ok bool
		ctx, ok = r.tryPreview(ctx, load, request)
		if !ok {
			return "", context.Canceled
		}
	} else {
		r.lockFinal(load)
		load = r.recoverFinal(ctx, load, request)
	}
	defer r.unlockRequest(load, preview)
	if cause := contextError(ctx); cause != nil {
		return "", cause
	}
	audio := AudioStats{ReceivedSamples: len(pcm) / 2, HasNonZeroPCM: hasNonZeroPCM(pcm)}
	r.mu.Lock()
	if cause := contextError(ctx); cause != nil {
		r.mu.Unlock()
		return "", cause
	}
	if r.closed {
		r.mu.Unlock()
		return "", errRuntimeClosed
	}
	if load == nil || r.load != load {
		r.mu.Unlock()
		if load == nil {
			return "", &WorkerFailure{Kind: ErrWorkerGenerationInvalid, Metadata: WorkerMetadata{ExitReason: WorkerExitReasonNone}}
		}
		<-load.done
		r.mu.Lock()
		r.markWorkerExitLocked(load)
		if !load.invalidated && load.err != nil {
			err := load.err
			r.mu.Unlock()
			return "", err
		}
		failure := r.workerFailureLocked(ErrWorkerGenerationInvalid, load, request, nil)
		if load.worker != nil && load.exitReason == WorkerExitReasonUnexpected {
			failure.Kind = ErrWorkerExited
			failure.Cause = load.worker.waitError()
		}
		r.mu.Unlock()
		return "", failure
	}
	if load.reclaimPending {
		failure := r.workerFailureLocked(ErrWorkerGenerationInvalid, load, request, nil)
		r.mu.Unlock()
		return "", failure
	}
	if len(pcm)%2 != 0 {
		r.mu.Unlock()
		return "", errors.New("local ASR: incomplete s16le sample")
	}
	var options RequestOptions
	if request != nil {
		options = request.options
		if !preview {
			previewID := request.preview.windowID
			options.draft = request.takeDraft(load.generation, audio.ReceivedSamples)
			short := request.tail.shortSamples != 0
			options.windowParent = request.takeTailWindow(load.generation, audio.ReceivedSamples)
			if options.draft != "" {
				options.windowParent = previewID
			} else if short && options.windowParent != "" {
				// Collect on the stack until generation and cancellation checks pass.
				options.tailReceipt = new(ShortTailStats)
			}
		}
		request.audio.ReceivedSamples += audio.ReceivedSamples
		request.audio.HasNonZeroPCM = request.audio.HasNonZeroPCM || audio.HasNonZeroPCM
	}
	if !audio.HasNonZeroPCM {
		defer r.mu.Unlock()
		// Preserve known startup failures, but do not wait for a cold load
		// just to skip a batch. The press still owns its normal release.
		select {
		case <-load.done:
			if load.err != nil {
				return "", load.err
			}
			if load.worker == nil || load.worker.exited() {
				return "", r.workerFailureLocked(ErrWorkerExited, load, request, nil)
			}
		default:
		}
		if request != nil && audio.ReceivedSamples > 0 {
			request.audio.DigitalZeroSkips++
		}
		return "", nil
	}
	r.stopIdleTimer()
	r.decoding = true
	r.sequence++
	id := strconv.FormatUint(r.sequence, 10)
	if preview && (options.retainWindows || options.prefetch || options.prefetchDraft) {
		request.windowID = id
	}
	r.mu.Unlock()

	var text string
	var issued bool
	var err error
	if preview {
		text, issued, err = r.runPreview(ctx, load, id, pcm, request)
	} else {
		releaseActivity := r.acquireActivity(activityForDecode)
		text, issued, err = load.transcribe(ctx, id, pcm, options)
		releaseActivity()
	}
	if !preview && request != nil && issued {
		request.issued.Store(true)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.decoding = false
	if cause := contextError(ctx); cause != nil {
		if r.load == load {
			if !preview {
				r.releaseWorker(cause)
			} else if err != nil && !errors.Is(err, ErrWorkerProtocolCancelled) {
				r.discardPreview(load, cause)
			}
		}
		r.scheduleIdle()
		return "", cause
	}
	if r.closed {
		return "", errRuntimeClosed
	}
	if r.load != load || load.reclaimPending {
		r.markWorkerExitLocked(load)
		if load.worker != nil && load.exitReason == WorkerExitReasonUnexpected {
			err = r.workerFailureLocked(ErrWorkerExited, load, request, load.worker.waitError())
		} else {
			err = r.workerFailureLocked(ErrWorkerGenerationInvalid, load, request, err)
		}
	} else if err != nil {
		if errors.Is(err, ErrWorkerProtocolCancelled) {
			r.markExitReasonLocked(load, WorkerExitReasonProtocolCancelled)
			err = r.workerFailureLocked(ErrWorkerProtocolCancelled, load, request, nil)
			r.releaseWorker(ErrWorkerProtocolCancelled)
		} else if load.worker != nil && (load.worker.exited() || errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed)) {
			r.markWorkerExitLocked(load)
			if workerExitReasonUnset(load.exitReason) {
				r.markExitReasonLocked(load, WorkerExitReasonUnexpected)
			}
			err = r.workerFailureLocked(ErrWorkerExited, load, request, err)
			r.releaseWorker(err)
		} else {
			r.releaseWorker(err)
		}
	}
	r.scheduleIdle()
	if err != nil {
		return "", err
	}
	if s := options.tailReceipt; s != nil && issued {
		request.shortTail.Parents += s.Parents
		request.shortTail.Reported += s.Reported
		request.shortTail.Checked += s.Checked
		request.shortTail.Kept += s.Kept
	}
	return strings.TrimSpace(text), nil
}

func (l *workerLoad) transcribe(ctx context.Context, id string, pcm []byte, options RequestOptions) (string, bool, error) {
	select {
	case <-ctx.Done():
		return "", false, contextError(ctx)
	case <-l.done:
	}
	if cause := contextError(ctx); cause != nil {
		return "", false, cause
	}
	if l.err != nil {
		return "", false, l.err
	}
	if l.worker == nil || l.worker.exited() {
		return "", false, ErrWorkerExited
	}
	stop := context.AfterFunc(ctx, func() { l.worker.killFor(exitReasonFor(contextError(ctx))) })
	text, issued, err := l.worker.transcribe(id, pcm, options)
	stop()
	if cause := contextError(ctx); cause != nil {
		return "", issued, cause
	}
	return text, issued, err
}

func (r *Runtime) scheduleIdle() {
	if r.load == nil || r.presses != 0 || r.decoding {
		return
	}
	select {
	case <-r.load.done:
	default:
		return
	}
	r.stopIdleTimer()
	generation := r.idleGeneration
	r.timer = time.AfterFunc(r.idleTimeout, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.idleGeneration == generation {
			r.releaseWorker(errWorkerIdleTimeout)
		}
	})
}

func (r *Runtime) stopIdleTimer() {
	r.idleGeneration++
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

func (r *Runtime) releaseWorker(cause error) {
	r.stopIdleTimer()
	r.failedPreview = nil
	r.recoverable = 0
	if r.load == nil {
		return
	}
	load := r.load
	if cause == nil {
		cause = errWorkerReclaimed
	}
	if errors.Is(cause, errWorkerReclaimed) || errors.Is(cause, errWorkerRetired) || errors.Is(cause, errRuntimeClosed) || errors.Is(cause, errWorkerPressReleased) {
		load.invalidated = true
	}
	// A request context can kill the child before its cause reaches this lock.
	// Record that explicit cancellation or deadline before inspecting the kill
	// flag, which alone cannot distinguish a timeout from a crash.
	if workerExitReasonUnset(load.exitReason) && (errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded)) {
		r.markExitReasonLocked(load, exitReasonFor(cause))
	}
	r.markWorkerExitLocked(load)
	if workerExitReasonUnset(load.exitReason) {
		r.markExitReasonLocked(load, exitReasonFor(cause))
	}
	load.cancel(cause)
	<-load.done
	if load.worker != nil {
		load.worker.close()
		// Both the reader and the process monitor can discover this exit.
		// Publish eligibility only after the child has been joined.
		if errors.Is(cause, ErrWorkerExited) && load.exitReason == WorkerExitReasonUnexpected && !load.invalidated && !load.reclaimPending && r.presses == 1 {
			r.recoverable = load.generation
		}
	}
	r.load = nil
}

func (r *Runtime) workerMetadataLocked(load *workerLoad, request *workerRequest) WorkerMetadata {
	if load == nil {
		return WorkerMetadata{ExitReason: WorkerExitReasonNone}
	}
	if request != nil && request.rebound != nil {
		load = request.rebound
	}
	if request != nil && request.resume != nil {
		load, request = request.resume.load, &request.resume.request
	}
	r.markWorkerExitLocked(load)
	metadata := WorkerMetadata{
		Generation: load.generation,
		ExitReason: load.exitReason,
	}
	if workerExitReasonUnset(metadata.ExitReason) {
		metadata.ExitReason = WorkerExitReasonNone
	}
	if request != nil {
		metadata.RecoveryFrom = request.recoveryFrom
		metadata.RequestIssued = request.recoveryFrom != 0 || request.issued.Load()
		metadata.Audio = request.audio
		metadata.ShortTail = request.shortTail
	}
	return metadata
}

func (r *Runtime) workerFailureLocked(kind error, load *workerLoad, request *workerRequest, cause error) *WorkerFailure {
	return &WorkerFailure{Kind: kind, Metadata: r.workerMetadataLocked(load, request), Cause: cause}
}

func (r *Runtime) markExitReasonLocked(load *workerLoad, reason WorkerExitReason) {
	if load != nil && workerExitReasonUnset(load.exitReason) {
		load.exitReason = reason
	}
}

func (r *Runtime) markWorkerExitLocked(load *workerLoad) {
	if load == nil || !workerExitReasonUnset(load.exitReason) {
		return
	}
	select {
	case <-load.done:
	default:
		return
	}
	if load.worker == nil || !load.worker.exited() {
		return
	}
	if cause := context.Cause(load.startContext); load.err != nil && cause != nil {
		r.markExitReasonLocked(load, exitReasonFor(cause))
		return
	}
	if load.worker.killRequested() {
		r.markExitReasonLocked(load, load.worker.killReason())
		return
	}
	r.markExitReasonLocked(load, WorkerExitReasonUnexpected)
}

func workerExitReasonUnset(reason WorkerExitReason) bool {
	return reason == "" || reason == WorkerExitReasonNone
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	cause := context.Cause(ctx)
	if cause == nil {
		return nil
	}
	ctxErr := ctx.Err()
	if ctxErr == nil || errors.Is(cause, ctxErr) {
		return cause
	}
	return errors.Join(cause, ctxErr)
}

func exitReasonFor(cause error) WorkerExitReason {
	switch {
	case cause == nil:
		return WorkerExitReasonNone
	case errors.Is(cause, errRuntimeClosed):
		return WorkerExitReasonRuntimeClosed
	case errors.Is(cause, errWorkerReclaimed):
		return WorkerExitReasonReclaimed
	case errors.Is(cause, errWorkerRetired), errors.Is(cause, errWorkerPressReleased):
		return WorkerExitReasonRetired
	case errors.Is(cause, errWorkerIdleTimeout):
		return WorkerExitReasonIdleTimeout
	case errors.Is(cause, ErrWorkerProtocolCancelled):
		return WorkerExitReasonProtocolCancelled
	case errors.Is(cause, context.DeadlineExceeded):
		return WorkerExitReasonDeadlineExceeded
	case errors.Is(cause, context.Canceled):
		return WorkerExitReasonContextCancelled
	default:
		return WorkerExitReasonUnexpected
	}
}

func workerCommand(resources string, plugin *Plugin, model Recommendation, reason startupReason) (*exec.Cmd, bool, error) {
	if !filepath.IsAbs(resources) {
		return nil, false, errors.New("local ASR: bundled runtime directory unavailable")
	}
	dir := filepath.Join(resources, "OfflineASR")
	if model.Runtime == "speech.cpp" {
		args := []string{"worker", plugin.resolve(model.Files[0].Path)}
		if reason == startupForPress {
			args = append(args, "--no-warmup")
		}
		return exec.Command(filepath.Join(dir, "speech"), args...), true, nil
	}

	var kind string
	var args []string
	switch model.Runtime {
	case "whisper.cpp":
		kind = "whisper"
		args = []string{"--model", plugin.resolve(model.Files[0].Path)}
	case "sherpa-onnx":
		switch model.ID {
		case "sherpa-paraformer-zh":
			kind = "paraformer"
		case "sherpa-sensevoice-small":
			kind = "sensevoice"
		case "sherpa-firered-asr2-ctc":
			kind = "firered"
		case "sherpa-parakeet-tdt-v3":
			kind = "parakeet"
		}
		args = []string{"--tokens", plugin.resolve("tokens.txt")}
		if kind == "parakeet" {
			args = append(args,
				"--encoder", plugin.resolve("encoder.int8.onnx"),
				"--decoder", plugin.resolve("decoder.int8.onnx"),
				"--joiner", plugin.resolve("joiner.int8.onnx"))
		} else {
			args = append(args, "--model", plugin.resolve("model.int8.onnx"))
		}
	}
	if kind == "" {
		return nil, false, fmt.Errorf("local ASR: no bundled runtime for %s", model.ID)
	}
	options := []string{"--protocol-version", strconv.Itoa(workerProtocol), "--model-type", kind, "--model-id", model.ID}
	return exec.Command(filepath.Join(dir, "mimac-offline-asr-worker"), append(options, args...)...), false, nil
}

type modelWorker struct {
	cmd    *exec.Cmd
	input  *os.File
	output *os.File
	lines  *bufio.Scanner
	done   chan struct{}
	mu     sync.Mutex
	err    error
	reason WorkerExitReason
	closed bool

	supportsPrompt  bool // immutable after ready
	supportsDraft   bool
	supportsWindows bool
	supportsTail    bool
	supportsShort   bool
}

func startWorker(cmd *exec.Cmd, speechWire bool) (*modelWorker, error) {
	childInput, parentInput, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childInput.Close()
	parentOutput, childOutput, err := os.Pipe()
	if err != nil {
		_ = parentInput.Close()
		return nil, err
	}
	defer childOutput.Close()
	cmd.Stdin, cmd.Stdout = childInput, childOutput
	if err := cmd.Start(); err != nil {
		_ = parentInput.Close()
		_ = parentOutput.Close()
		return nil, err
	}
	worker := &modelWorker{
		cmd: cmd, input: parentInput, output: parentOutput, done: make(chan struct{}), reason: WorkerExitReasonNone,
	}
	if speechWire {
		worker.lines = bufio.NewScanner(parentOutput)
		worker.lines.Buffer(make([]byte, 4096), workerMessageLimit)
	}
	go func() {
		err := cmd.Wait()
		worker.mu.Lock()
		worker.err = err
		worker.mu.Unlock()
		close(worker.done)
	}()
	return worker, nil
}

func (w *modelWorker) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func (w *modelWorker) kill() {
	w.killFor(WorkerExitReasonContextCancelled)
}

func (w *modelWorker) killFor(reason WorkerExitReason) {
	w.mu.Lock()
	select {
	case <-w.done:
		w.mu.Unlock()
		return
	default:
	}
	if workerExitReasonUnset(w.reason) {
		w.reason = reason
	}
	process := w.cmd.Process
	w.mu.Unlock()
	if process != nil {
		_ = process.Kill()
	}
}

func (w *modelWorker) close() {
	w.kill()
	<-w.done
	w.closeFiles()
}

func (w *modelWorker) closeFiles() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	w.mu.Unlock()
	_ = w.input.Close()
	_ = w.output.Close()
}

func (w *modelWorker) waitError() error {
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *modelWorker) killRequested() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !workerExitReasonUnset(w.reason)
}

func (w *modelWorker) killReason() WorkerExitReason {
	w.mu.Lock()
	defer w.mu.Unlock()
	if workerExitReasonUnset(w.reason) {
		return WorkerExitReasonContextCancelled
	}
	return w.reason
}

type workerResponse struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	ModelID       string          `json:"model_id"`
	Protocol      int             `json:"protocol"`
	Version       json.RawMessage `json:"version"`
	Model         json.RawMessage `json:"model"`
	Defaults      json.RawMessage `json:"defaults"`
	DraftChecked  json.RawMessage `json:"draft_checked"`
	DraftKept     json.RawMessage `json:"draft_kept"`
	TailDraft     json.RawMessage `json:"tail_draft"`
	TailPrefetch  json.RawMessage `json:"tail_prefetch"`
	PrefixWindows json.RawMessage `json:"prefix_windows"`
	Text          string          `json:"text"`
}

func (w *modelWorker) ready(modelID string) error {
	response, err := w.read()
	if err != nil {
		return fmt.Errorf("local ASR: worker initialization: %w", err)
	}
	if response.Type != "ready" ||
		(w.lines != nil && response.Protocol != workerProtocol) ||
		(w.lines == nil && (string(response.Version) != strconv.Itoa(workerProtocol) || response.ModelID != modelID)) {
		return errors.New("local ASR: worker could not load the model or has an incompatible protocol")
	}
	w.supportsPrompt = w.lines != nil && response.supportsTextOption(modelID, "prompt", true)
	w.supportsDraft = w.lines != nil && response.supportsTextOption(modelID, "draft", false)
	w.supportsWindows = w.supportsDraft && string(response.PrefixWindows) == "1"
	w.supportsTail = w.supportsWindows && string(response.TailPrefetch) == "1"
	w.supportsShort = w.supportsTail && string(response.TailDraft) == "1"
	return nil
}

// Optional capabilities must never turn a compatible ready into a hard failure.
func (response workerResponse) supportsTextOption(modelID, name string, steers bool) bool {
	if response.ModelID != "" && response.ModelID != modelID {
		return false
	}
	var size string
	switch modelID {
	case "qwen3-asr-0-6b":
		size = "0.6B"
	case "qwen3-asr-1-7b":
		size = "1.7B"
	default:
		return false
	}
	var model struct {
		Architecture string
		Size         string `json:"size_label"`
		Rate         int    `json:"sample_rate"`
		Options      []struct {
			Name, Type string
			Required   *bool
			Steers     *bool
			Default    json.RawMessage
		}
	}
	if json.Unmarshal(response.Model, &model) != nil || model.Architecture != "qwen3-asr" || model.Size != size || model.Rate != SampleRate {
		return false
	}
	if len(response.Defaults) > 0 {
		var defaults *struct{ Prompt, Language, Draft json.RawMessage }
		if json.Unmarshal(response.Defaults, &defaults) != nil || defaults == nil ||
			(name == "draft" && defaults.Draft != nil && string(defaults.Draft) != `""`) ||
			(defaults.Prompt != nil && string(defaults.Prompt) != `""`) ||
			(defaults.Language != nil && string(defaults.Language) != `"auto"`) {
			return false
		}
	}
	found := false
	for _, option := range model.Options {
		switch option.Name {
		case name:
			if found || option.Type != "string" || option.Required == nil || *option.Required || option.Steers == nil || *option.Steers != steers || string(option.Default) != `""` {
				return false
			}
			found = true
		case "language":
			if string(option.Default) != `"auto"` {
				return false
			}
		}
	}
	return found
}

func (w *modelWorker) read() (workerResponse, error) {
	var response workerResponse
	var data []byte
	if w.lines != nil {
		if !w.lines.Scan() {
			return response, errors.Join(io.EOF, w.lines.Err())
		}
		data = w.lines.Bytes()
	} else {
		var length uint32
		if err := binary.Read(w.output, binary.BigEndian, &length); err != nil {
			return response, err
		}
		if length == 0 || length > workerMessageLimit {
			return response, errors.New("invalid worker message length")
		}
		data = make([]byte, length)
		if _, err := io.ReadFull(w.output, data); err != nil {
			return response, err
		}
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return response, errors.New("invalid worker message")
	}
	return response, nil
}

func (w *modelWorker) transcribe(id string, pcm []byte, options RequestOptions) (string, bool, error) {
	issued, err := w.send(context.Background(), id, pcm, options)
	if err != nil {
		return "", issued, fmt.Errorf("local ASR: send PCM: %w", err)
	}
	return w.result(id, issued, options.tailReceipt)
}

func (w *modelWorker) result(id string, issued bool, tail *ShortTailStats) (string, bool, error) {
	for {
		response, err := w.read()
		if err != nil {
			return "", issued, fmt.Errorf("local ASR: read result: %w", err)
		}
		if response.ID != id || (w.lines == nil && string(response.Version) != strconv.Itoa(workerProtocol)) {
			return "", issued, errors.New("local ASR: unexpected worker response")
		}
		switch response.Type {
		case "progress":
			continue
		case "end", "result":
			if tail != nil && issued {
				tail.record(response)
			}
			return response.Text, issued, nil
		case "cancelled":
			return "", issued, ErrWorkerProtocolCancelled
		default:
			return "", issued, errors.New("local ASR: worker inference failed")
		}
	}
}

func validPrompt(prompt string) bool {
	return prompt != "" && len(prompt) <= maxPromptBytes && utf8.ValidString(prompt) &&
		strings.Count(prompt, "\n") < maxPromptTerms && strings.TrimSpace(prompt) != ""
}

func (w *modelWorker) send(ctx context.Context, id string, pcm []byte, options RequestOptions) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if w.lines != nil {
		encoder := json.NewEncoder(w.input)
		const chunkSize = 64 << 10
		for offset := 0; offset < len(pcm); offset += chunkSize {
			chunk := map[string]any{
				"type": "chunk", "id": id, "seq": offset / chunkSize, "pcm": pcm[offset:min(offset+chunkSize, len(pcm))],
			}
			if err := encoder.Encode(chunk); err != nil {
				return false, err
			}
			// Leave only complete lines on the pipe. The preview owner sends
			// cancel for the collected chunks and consumes their terminal reply.
			if ctx.Err() != nil {
				return false, nil
			}
		}
		message := map[string]any{"type": "transcribe", "id": id, "sample_rate": SampleRate}
		if w.supportsWindows && options.Prompt == "" {
			if options.prefetchDraft && w.supportsShort {
				message["prefetch_draft"] = true
			} else if options.prefetch && w.supportsTail {
				message["prefetch"] = true
			}
			if options.retainWindows {
				message["retain_windows"] = true
			}
			if options.windowParent != "" {
				message["window_parent"] = options.windowParent
			}
		}
		if w.supportsPrompt && validPrompt(options.Prompt) {
			message["prompt"] = options.Prompt
		} else if w.supportsDraft && options.draft != "" {
			message["draft"] = options.draft
		}
		if ctx.Err() != nil {
			return false, nil
		}
		if err := encoder.Encode(message); err != nil {
			return false, err
		}
		return true, nil
	}

	header, err := json.Marshal(map[string]any{
		"version": workerProtocol, "id": id, "op": "transcribe", "sample_rate": SampleRate,
		"channels": 1, "sample_format": "s16le", "frames": len(pcm) / 2, "language": "auto",
	})
	if err != nil {
		return false, err
	}
	if err := binary.Write(w.input, binary.BigEndian, uint32(len(header))); err != nil {
		return false, err
	}
	if _, err := w.input.Write(header); err != nil {
		return false, err
	}
	if _, err := w.input.Write(pcm); err != nil {
		return false, err
	}
	return true, nil
}
