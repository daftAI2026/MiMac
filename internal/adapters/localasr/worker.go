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
	// MaxContextTerms and MaxContextChars bound precompiled local dictionary
	// snapshots. Smaller models use a shorter prefix of the same snapshot.
	MaxContextTerms = 500
	MaxContextChars = 8000
	maxDraftBytes   = 4096 // bounded candidate for one covering decode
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
	ErrWorkerProtocolCancelled     = errors.New("local ASR: worker cancelled the request")
	ErrWorkerContextCanceled       = errors.New("local ASR: recognition context ended")
	ErrWorkerRequestFailed         = errors.New("local ASR: managed recognition failed")
	ErrWorkerConfigurationConflict = errors.New("local ASR: worker options changed while a press is active")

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
	WorkerExitReasonInferenceFailed   WorkerExitReason = "inference_failed"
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

// DecoderStats records only confirmed work. Prompt tokens include any
// acoustic positions in that prefix. They must not be added to window counts.
type DecoderStats struct {
	Reports        int `json:"-"`
	KVReused       int `json:"kv_reused"`
	Prefilled      int `json:"prefilled"`
	GuessChecked   int `json:"guess_checked"`
	GuessAccepted  int `json:"guess_accepted"`
	ShadowChecked  int `json:"shadow_checked"`
	DFlashProposed int `json:"dflash_proposed"`
	DFlashAccepted int `json:"dflash_accepted"`
	DFlashFailed   int `json:"dflash_failed"`
}

func (s *DecoderStats) add(v DecoderStats) {
	s.Reports += v.Reports
	s.KVReused += v.KVReused
	s.Prefilled += v.Prefilled
	s.GuessChecked += v.GuessChecked
	s.GuessAccepted += v.GuessAccepted
	s.ShadowChecked += v.ShadowChecked
	s.DFlashProposed += v.DFlashProposed
	s.DFlashAccepted += v.DFlashAccepted
	s.DFlashFailed += v.DFlashFailed
}

type decoderLink struct {
	key     string
	preview bool
	stats   DecoderStats
}

// Called under Runtime.mu with the wire reserved. Every committed piece
// consumes its segment key. A later press has a different workerRequest.
// Only the bundled MLX worker receives this optional wire extension.
func (r *workerRequest) decoderLink(id string, preview bool) (*workerRequest, *decoderLink) {
	if r == nil {
		return nil, nil
	}
	owner := r
	if preview {
		owner = r.refreshOwner
		if owner == nil {
			return nil, nil
		}
	}
	if owner.decodeKey == "" {
		owner.decodeKey = id
	}
	link := &decoderLink{key: owner.decodeKey, preview: preview}
	if !preview {
		owner.decodeKey = ""
	}
	return owner, link
}

func (d *decoderLink) record(raw json.RawMessage) {
	var v DecoderStats
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &v) != nil ||
		v.Prefilled < 0 || v.Prefilled > v.KVReused || v.KVReused > 65536 ||
		v.GuessAccepted < 0 || v.GuessAccepted > v.GuessChecked || v.GuessChecked > 8 ||
		v.ShadowChecked < 0 || v.ShadowChecked > v.GuessChecked ||
		v.DFlashAccepted < 0 || v.DFlashAccepted > v.DFlashProposed || v.DFlashProposed > 65536 ||
		v.DFlashFailed < 0 || v.DFlashFailed > 1 {
		return
	}
	v.Reports = 1
	d.stats = v
}

// WorkerTiming separates generation startup from per-press waits.
// ReadyWait overlaps Startup. Tail is the last issued foreground call,
// already included in Decode along with PCM transport and reply time.
type WorkerTiming struct {
	Startup, Queue, ReadyWait, Decode, Tail time.Duration
	Requests                                int
	Reviews, Trimmed                        int // optional plain decodes and shortened segments, included in Decode
}

// WorkerMetadata snapshots the generation and request state for one
// recognizer. RequestIssued is scoped to that recognizer even when the warm
// worker is shared by later presses.
type WorkerMetadata struct {
	Decoder         DecoderStats
	Backend         string // successful handshake only
	MLXFallback     bool   // failed MLX startup before a successful GGUF handshake
	DFlashRequested bool
	DFlashLoaded    bool
	Timing          WorkerTiming
	Generation      uint64
	RecoveryFrom    uint64 // previous generation of a local suffix recovery
	RequestIssued   bool
	Audio           AudioStats
	Windows         AcousticWindowStats
	ShortTail       ShortTailStats
	ExitReason      WorkerExitReason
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
	mlxFallback   bool          // published with done
	startup       time.Duration // published with done
	pin           backendChoice // immutable before launch, inherited only by this press
	dflashEnabled bool          // captured when this press or warm request selected the worker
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
	timing       WorkerTiming // foreground only, protected by Runtime.mu
	priority     RequestPriority
	rebound      *workerLoad // guarded by Runtime.mu
	epoch        uint64
	grace        time.Duration
	options      RequestOptions
	windowID     string         // wire ID only for the current press’s preview producer
	refreshOwner *workerRequest // parent of caption, pause and tail previews
	decodeKey    string
	decoder      DecoderStats
	retiredTail  uint64     // generation retired by a fenced same-press preview
	tail         tailWindow // one window or draft, protected by Runtime.mu
	windows      AcousticWindowStats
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
	defer r.mu.Unlock()
	r.failedPreview = nil
	r.recoverable = 0
	reclaim := r.bindReclaimLocked()
	return func() { reclaim() }
}

// BindIdleReclaim never invalidates an active press or its recovery rights.
// The caller runs the returned function outside the host admission lock.
// A false result means another owner already retired this generation.
func (r *Runtime) BindIdleReclaim() func() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.presses != 0 || r.decoding || r.load == nil || r.load.reclaimPending {
		return nil
	}
	return r.bindReclaimLocked()
}

func (r *Runtime) bindReclaimLocked() func() bool {
	load := r.load
	if load != nil {
		load.reclaimPending = true
		r.markExitReasonLocked(load, WorkerExitReasonReclaimed)
	}
	return func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		if load == nil || r.load != load {
			return false
		}
		r.releaseWorker(errWorkerReclaimed)
		return true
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
		load := r.warmWithOptions(ctx, plugin, model, false)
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

// WarmVerifiedWithOptions warms a frozen plugin snapshot with the same
// optional per-press DFlash choice that OpenVerifiedWithOptions will use.
func (r *Runtime) WarmVerifiedWithOptions(ctx context.Context, verified *Plugin, options RequestOptions) error {
	if r == nil {
		return errors.New("local ASR: managed runtime unavailable")
	}
	plugin, err := verifyOpenPlugin(ctx, verified, true, r.resources)
	if err != nil {
		return err
	}
	model, managed := plugin.managedModel()
	if !managed {
		return contextError(ctx)
	}
	load := r.warmWithOptions(ctx, plugin, model, options.DFlashEnabled)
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

func (r *Runtime) warm(ctx context.Context, plugin *Plugin, model Recommendation) *workerLoad {
	return r.warmWithOptions(ctx, plugin, model, false)
}

func (r *Runtime) warmWithOptions(ctx context.Context, plugin *Plugin, model Recommendation, dflashEnabled bool) *workerLoad {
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
	load, created := r.ensureWorker(plugin, model, startupForWarmup, release, autoBackend, dflashEnabled)
	r.mu.Unlock()
	if !created {
		release()
	}
	return load
}

func (r *Runtime) beginPress(ctx context.Context, plugin *Plugin, model Recommendation) (*workerLoad, func(), error) {
	return r.beginPressWithOptions(ctx, plugin, model, false)
}

func (r *Runtime) beginPressWithOptions(ctx context.Context, plugin *Plugin, model Recommendation, dflashEnabled bool) (*workerLoad, func(), error) {
	r.mu.Lock()
	if err := contextError(ctx); err != nil {
		r.mu.Unlock()
		return nil, nil, err
	}
	if r.closed {
		r.mu.Unlock()
		return nil, nil, errRuntimeClosed
	}
	if current := r.matchingWorker(plugin); current != nil {
		if current.dflashEnabled != dflashEnabled && r.presses > 0 {
			r.mu.Unlock()
			return nil, nil, ErrWorkerConfigurationConflict
		}
		if current.dflashEnabled == dflashEnabled {
			r.presses++
			r.stopIdleTimer()
			r.mu.Unlock()
			return current, r.pressRelease(ctx), nil
		}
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
	load, created := r.ensureWorker(plugin, model, startupForPress, releaseStartup, autoBackend, dflashEnabled)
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

func (r *Runtime) matchingWorkerFor(plugin *Plugin, dflashEnabled bool) *workerLoad {
	load := r.matchingWorker(plugin)
	if load == nil || load.dflashEnabled != dflashEnabled {
		return nil
	}
	return load
}

// ensureWorker is called with mu held and may return an existing matching load.
func (r *Runtime) ensureWorker(plugin *Plugin, model Recommendation, reason startupReason, releaseStartup func(), pin backendChoice, dflashEnabled bool) (*workerLoad, bool) {
	if load := r.matchingWorkerFor(plugin, dflashEnabled); load != nil {
		return load, false
	}
	cause := errWorkerRetired
	if r.load != nil && r.load.reclaimPending {
		cause = errWorkerReclaimed
	}
	previous := r.failedPreview
	if previous != nil && previous.matches(plugin) && r.presses > 0 {
		pin = previous.worker.backend
	}
	r.releaseWorker(cause)
	base, cancelCause := context.WithCancelCause(context.Background())
	ctx, timeoutCancel := context.WithTimeout(base, DrainTimeout)
	cancel := func(cause error) {
		cancelCause(cause)
		timeoutCancel()
	}
	r.generation++
	load := &workerLoad{
		pin:           pin,
		dflashEnabled: dflashEnabled,
		plugin:        plugin, model: model, reason: reason, generation: r.generation, startContext: ctx,
		cancel: cancel, done: make(chan struct{}), releaseStartup: releaseStartup,
		exitReason: WorkerExitReasonNone,
	}
	if previous != nil && previous.matches(plugin) {
		previous.successor = load
	}
	r.load = load
	r.launches.Go(func() { r.launch(ctx, load) })
	return load, true
}

func (r *Runtime) launch(ctx context.Context, load *workerLoad) {
	started := time.Now()
	load.worker, load.err = r.start(ctx, load, r.mlxDirectory(load))
	load.startup = time.Since(started)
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

func launchReady(ctx context.Context, cmd *exec.Cmd, speechWire bool, modelID string, backend backendChoice) (*modelWorker, error) {
	return launchReadyWithOptions(ctx, cmd, speechWire, modelID, backend, false)
}

func launchReadyWithOptions(ctx context.Context, cmd *exec.Cmd, speechWire bool, modelID string, backend backendChoice, dflashRequested bool) (*modelWorker, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	worker, err := startWorker(cmd, speechWire)
	if err != nil {
		return nil, fmt.Errorf("local ASR: launch worker: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { worker.killFor(exitReasonFor(contextError(ctx))) })
	worker.backend = backend
	err = worker.readyWithOptions(modelID, dflashRequested)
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
	var timing WorkerTiming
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
		queued := time.Now()
		r.lockFinal(load)
		timing.Queue = time.Since(queued)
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
			request.timing.Queue += timing.Queue
			options.timing = &timing
			prefix := request.takePreview(load.generation, audio.ReceivedSamples)
			options.draft = prefix.text
			short := request.tail.shortSamples != 0
			options.windowParent = request.takeTailWindow(load.generation, audio.ReceivedSamples)
			if prefix.windowID != "" {
				options.windowParent = prefix.windowID
			} else if short && options.windowParent != "" {
				// Collect on the stack until generation and cancellation checks pass.
				options.tailReceipt = new(ShortTailStats)
			}
			if request.audio.ReceivedSamples > 0 && audio.HasNonZeroPCM && audio.ReceivedSamples >= tailWindowSamples && options.tailReceipt == nil {
				options.windowReceipt = new(AcousticWindowStats)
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
	var decoderOwner *workerRequest
	if managedQwenModel(load.model) {
		decoderOwner, options.decoder = request.decoderLink(id, preview)
		if preview && decoderOwner != nil && (options.retainWindows || options.prefetch) && load.worker != nil && load.worker.supportsDecoder {
			options.Prompt, options.LocalContext = decoderOwner.options.Prompt, decoderOwner.options.LocalContext
		}
	}
	if preview && (options.retainWindows || options.prefetch || options.prefetchDraft) {
		request.windowID = id
	}
	r.mu.Unlock()

	var text string
	var issued bool
	var err error
	if preview {
		text, issued, err = r.runPreview(ctx, load, id, pcm, request, options)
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
	if !preview && request != nil {
		request.timing.ReadyWait += timing.ReadyWait
		if issued {
			request.timing.Decode += timing.Decode
			request.timing.Tail = timing.Decode
			request.timing.Requests++
			request.timing.Reviews += timing.Reviews
			request.timing.Trimmed += timing.Trimmed
		}
	}
	if cause := contextError(ctx); cause != nil {
		if r.load == load {
			if !preview {
				r.releaseWorker(cause)
			} else if err != nil && !errors.Is(err, ErrWorkerProtocolCancelled) {
				r.discardPreview(load, cause)
			}
		}
		// Record the fenced cancellation before unlocking the protocol reader.
		// A confirmed piece cannot be replayed. Only its suffix may restart.
		if preview && r.failedPreview == load && load.exitReason == WorkerExitReasonContextCancelled {
			if owner := request.refreshOwner; owner != nil && owner.issued.Load() {
				owner.retiredTail = load.generation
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
	if decoderOwner != nil && issued {
		decoderOwner.decoder.add(options.decoder.stats)
	}
	if s := options.windowReceipt; s != nil && issued {
		request.windows.Eligible += s.Eligible
		request.windows.Parents += s.Parents
		request.windows.Reported += s.Reported
		request.windows.Hits += s.Hits
		request.windows.Reused += s.Reused
		request.windows.MissEmpty += s.MissEmpty
		request.windows.MissOwner += s.MissOwner
		request.windows.MissShort += s.MissShort
		request.windows.MissFeatures += s.MissFeatures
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
	wait := time.Now()
	select {
	case <-ctx.Done():
	case <-l.done:
	}
	if options.timing != nil {
		options.timing.ReadyWait = time.Since(wait)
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
	start := time.Now()
	text, issued, err := l.worker.transcribe(id, pcm, options)
	if options.timing != nil {
		options.timing.Decode = time.Since(start)
	}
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
		Generation:      load.generation,
		ExitReason:      load.exitReason,
		DFlashRequested: load.dflashEnabled,
	}
	if workerExitReasonUnset(metadata.ExitReason) {
		metadata.ExitReason = WorkerExitReasonNone
	}
	if request != nil {
		metadata.Timing = request.timing
		metadata.RecoveryFrom = request.recoveryFrom
		metadata.RequestIssued = request.recoveryFrom != 0 || request.issued.Load()
		metadata.Audio = request.audio
		metadata.ShortTail = request.shortTail
		metadata.Decoder = request.decoder
		metadata.Windows = request.windows
	}
	select {
	case <-load.done:
		metadata.Timing.Startup = load.startup
		if w := load.worker; w != nil && load.err == nil {
			metadata.DFlashLoaded = w.dflashLoaded
			if w.backend == mlxBackend {
				metadata.Backend = "mlx"
			} else if w.backend == bundledBackend {
				switch load.model.Runtime {
				case "speech.cpp":
					metadata.Backend = "gguf"
					metadata.MLXFallback = load.mlxFallback
				case "whisper.cpp":
					metadata.Backend = "whisper"
				case "sherpa-onnx":
					metadata.Backend = "sherpa"
				}
			}
		}
	default:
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
	case errors.Is(cause, errWorkerInference):
		return WorkerExitReasonInferenceFailed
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
	backend backendChoice
	cmd     *exec.Cmd
	input   *os.File
	output  *os.File
	lines   *bufio.Scanner
	done    chan struct{}
	mu      sync.Mutex
	err     error
	reason  WorkerExitReason
	closed  bool

	supportsPrompt  bool // immutable after ready
	contextTerms    int
	supportsDraft   bool
	supportsDecoder bool
	supportsWindows bool
	supportsTail    bool
	supportsShort   bool
	dflashRequested bool
	dflashLoaded    bool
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

var errWorkerInference = errors.New("local ASR: worker inference failed")

type workerResponse struct {
	Decoder         json.RawMessage `json:"decoder"`
	Backend         string          `json:"backend"`
	Type            string          `json:"type"`
	ID              string          `json:"id"`
	ModelID         string          `json:"model_id"`
	Protocol        int             `json:"protocol"`
	Version         json.RawMessage `json:"version"`
	Model           json.RawMessage `json:"model"`
	Defaults        json.RawMessage `json:"defaults"`
	WindowMiss      json.RawMessage `json:"window_miss"`
	ReusedWindows   json.RawMessage `json:"reused_windows"`
	DraftChecked    json.RawMessage `json:"draft_checked"`
	DraftKept       json.RawMessage `json:"draft_kept"`
	TailDraft       json.RawMessage `json:"tail_draft"`
	TailPrefetch    json.RawMessage `json:"tail_prefetch"`
	DecoderPrefix   json.RawMessage `json:"decoder_prefix"`
	PrefixWindows   json.RawMessage `json:"prefix_windows"`
	Text            string          `json:"text"`
	Plain           *string         `json:"plain"`
	DFlashRequested *bool           `json:"dflash_requested"`
	DFlashLoaded    *bool           `json:"dflash_loaded"`
}

func (w *modelWorker) ready(modelID string) error {
	return w.readyWithOptions(modelID, false)
}

func (w *modelWorker) readyWithOptions(modelID string, dflashRequested bool) error {
	response, err := w.read()
	if err != nil {
		return fmt.Errorf("local ASR: worker initialization: %w", err)
	}
	if response.Type != "ready" ||
		(w.lines != nil && response.Protocol != workerProtocol) ||
		(w.lines == nil && (string(response.Version) != strconv.Itoa(workerProtocol) || response.ModelID != modelID)) {
		return errors.New("local ASR: worker could not load the model or has an incompatible protocol")
	}
	model, matched := response.speechModel(modelID)
	matched = matched && w.lines != nil
	w.supportsPrompt = matched && model.supportsTextOption(response, "prompt", true)
	w.supportsDraft = matched && model.supportsTextOption(response, "draft", false)
	if w.backend == mlxBackend && (response.Backend != "mlx" || response.ModelID != modelID || !w.supportsPrompt || w.supportsDraft) {
		return errors.New("local ASR: incompatible MLX worker")
	}
	if w.backend == mlxBackend {
		if response.DFlashRequested == nil || response.DFlashLoaded == nil {
			if dflashRequested {
				return errors.New("local ASR: MLX worker did not identify the requested DFlash state")
			}
			// Older signed app runtimes remain compatible with the disabled default.
			w.dflashRequested, w.dflashLoaded = false, false
		} else {
			if *response.DFlashRequested != dflashRequested || *response.DFlashLoaded && !*response.DFlashRequested {
				return errors.New("local ASR: MLX worker DFlash identity mismatch")
			}
			w.dflashRequested, w.dflashLoaded = *response.DFlashRequested, *response.DFlashLoaded
		}
	}
	// Window v1 describes complete normalized encoder rows. Text drafts
	// are a separate decoder capability. Reject a foreign provider label.
	w.supportsWindows = matched && (response.Backend == "" || w.backend == mlxBackend) && string(response.PrefixWindows) == "1"
	w.supportsDecoder = w.backend == mlxBackend && w.supportsWindows && string(response.DecoderPrefix) == "1"
	if w.backend == mlxBackend && w.supportsPrompt {
		w.contextTerms = MLXContextTermLimit(modelID)
	}
	w.supportsTail = w.supportsWindows && string(response.TailPrefetch) == "1"
	w.supportsShort = w.supportsDraft && w.supportsTail && string(response.TailDraft) == "1"
	return nil
}

// MLXContextTermLimit is the advertised ceiling, not a guarantee that an
// individual chunk will receive hints. The worker must also negotiate prompts.
func MLXContextTermLimit(modelID string) int {
	switch modelID {
	case "qwen3-asr-0-6b":
		return 30
	case "qwen3-asr-1-7b":
		return MaxContextTerms
	}
	return 0
}

// Optional capabilities must never turn a compatible ready into a hard failure.
type speechModelInfo struct {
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

func (response workerResponse) speechModel(modelID string) (model speechModelInfo, ok bool) {
	if response.ModelID != "" && response.ModelID != modelID {
		return model, false
	}
	var size string
	switch modelID {
	case "qwen3-asr-0-6b":
		size = "0.6B"
	case "qwen3-asr-1-7b":
		size = "1.7B"
	default:
		return model, false
	}
	if json.Unmarshal(response.Model, &model) != nil || model.Architecture != "qwen3-asr" || model.Size != size || model.Rate != SampleRate {
		return model, false
	}
	return model, true
}

func (model speechModelInfo) supportsTextOption(response workerResponse, name string, steers bool) bool {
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
	// runPreview bypasses this branch. One lease and deadline cover both passes.
	if !options.prefetch && !options.prefetchDraft && (options.decoder == nil || !options.decoder.preview) {
		if prompt := w.promptFor(options); prompt != "" {
			options.review = &finalReview{prompt: prompt, pcm: pcm, timing: options.timing}
		}
	}
	issued, err := w.send(context.Background(), id, pcm, options)
	if err != nil {
		return "", issued, fmt.Errorf("local ASR: send PCM: %w", err)
	}
	return w.result(id, issued, options)
}

func (w *modelWorker) result(id string, issued bool, options RequestOptions) (string, bool, error) {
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
		case "candidate":
			if w.backend != mlxBackend || !issued || options.review == nil || options.review.decided {
				return "", issued, errors.New("local ASR: unexpected review candidate")
			}
			if err := options.review.decide(w, id, response.Text); err != nil {
				return "", issued, err
			}
			continue
		case "end", "result":
			// The replacement worker's negotiated capabilities are published
			// only after load.done. Count them here, with the matching result.
			if issued && options.windowReceipt != nil && w.supportsWindows {
				options.windowReceipt.Eligible++
				if options.windowParent != "" {
					options.windowReceipt.record(response.ReusedWindows, response.WindowMiss)
				}
			}
			if d := options.decoder; d != nil && w.supportsDecoder && issued {
				d.record(response.Decoder)
			}
			if issued && options.tailReceipt != nil {
				options.tailReceipt.record(response)
			}
			if review := options.review; review != nil && issued {
				text, err := review.finish(w, id, response)
				return text, issued, err
			}
			return response.Text, issued, nil
		case "error":
			return "", issued, errWorkerInference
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

func (w *modelWorker) promptFor(o RequestOptions) string {
	if !w.supportsPrompt {
		return ""
	}
	if w.contextTerms > 0 && o.LocalContext != "" {
		text := o.LocalContext
		if len(text) > 4*MaxContextChars || !utf8.ValidString(text) || utf8.RuneCountInString(text) > MaxContextChars || strings.Contains(text, "<|") {
			return ""
		}
		// Truncate only between whole entries, keeping the frozen order.
		cursor := 0
		for i := 0; i < w.contextTerms; i++ {
			part, _, more := strings.Cut(text[cursor:], "\n")
			if strings.TrimSpace(part) == "" {
				return ""
			}
			cursor += len(part)
			if !more || i+1 == w.contextTerms {
				return text[:cursor]
			}
			cursor++
		}
	}
	if validPrompt(o.Prompt) && !strings.Contains(o.Prompt, "<|") {
		return o.Prompt
	}
	return ""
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
		if d := options.decoder; d != nil && w.supportsDecoder {
			message["decode_owner"] = d.key
			if d.preview {
				message["preview"] = true
			}
		}
		preview := options.decoder != nil && options.decoder.preview && w.supportsDecoder
		if w.supportsWindows && (!options.prompted() || preview) {
			if options.prefetchDraft && w.supportsShort && !options.prompted() {
				message["prefetch_draft"] = true
			} else if options.prefetch && w.supportsTail {
				message["prefetch"] = true
			}
			if options.retainWindows {
				message["retain_windows"] = true
			}
		}
		// A text prompt changes decoding, never the encoder input. Prompted
		// requests can borrow complete acoustic rows but not speculative text.
		if w.supportsWindows && options.windowParent != "" && (!options.prompted() || len(pcm)/2 >= tailWindowSamples) {
			message["window_parent"] = options.windowParent
		}
		if prompt := w.promptFor(options); prompt != "" {
			switch {
			case !preview || (options.prefetch && w.supportsTail):
				message["prompt"] = prompt
				if options.review != nil && w.backend == mlxBackend {
					message["review_echo"] = true
				}
			case options.retainWindows && w.supportsWindows:
				// Keep captions independent. Only the idle Final pass uses this hint.
				message["final_prompt"] = prompt
			}
		} else if !options.prompted() && w.supportsDraft && options.draft != "" {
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
