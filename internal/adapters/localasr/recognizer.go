// [INPUT] A live or recorded session, a verified model, its leased runtime and optional per-press hints or idle tail work.
// [OUTPUT] A bounded PCM sink for a final transcript or an optional warm preview, with press-local hint cleanup.
// [POS] Live and recorded local recognition. Update CLAUDE.md when this changes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package localasr

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

// Open retains the standalone loopback plugin entry point.
func Open(ctx context.Context, path string) (*Recognizer, error) {
	return (*Runtime)(nil).Open(ctx, path)
}

// RequestOptions applies only to the current managed recognition.
type RequestOptions struct {
	review  *finalReview // borrowed for one synchronous call, never stored on a press
	decoder *decoderLink
	timing  *WorkerTiming // call-local receipt, never sent or retained by the worker
	// Prompt is a speech-approved hint frozen by the caller for this press.
	// Leave empty for unknown speech evidence. Use at most eight LF-separated
	// terms and 128 UTF-8 bytes. Unsupported or invalid hints are ignored.
	Prompt string
	// LocalContext holds the scoped dictionary for models with a negotiated
	// larger context. Never sent to imported endpoints or legacy workers.
	LocalContext string
	// DFlashEnabled opts this press into the pinned model-specific MLX draft.
	// The value is captured before worker startup and cannot change mid-press.
	DFlashEnabled bool
	prefetch      bool                 // request one idle acoustic window, without decoder output
	prefetchDraft bool                 // request a checked short-tail hint, never a transcript
	draft         string               // set internally only after the same worker has completed a pause
	windowParent  string               // ID of the preceding preview in this press
	windowReceipt *AcousticWindowStats // one foreground request, merged on success only
	tailReceipt   *ShortTailStats      // only on a foreground handoff of a short tail
	retainWindows bool                 // only set on previews that can lend complete windows
}

func (o RequestOptions) prompted() bool { return o.Prompt != "" || o.LocalContext != "" }

// Open freezes the manifest for one press. Imported HTTP plugins revalidate
// files immediately. The managed worker validates files before a cold load.
func (r *Runtime) Open(ctx context.Context, path string) (*Recognizer, error) {
	return r.OpenWithOptions(ctx, path, RequestOptions{})
}

// OpenWithOptions freezes options for one press without changing worker defaults.
// Imported loopback services never receive the prompt.
func (r *Runtime) OpenWithOptions(ctx context.Context, path string, options RequestOptions) (*Recognizer, error) {
	plugin, err := readManifest(ctx, path)
	if err != nil {
		return nil, err
	}
	return r.openPlugin(ctx, plugin, options)
}

const maxPreviewGrace = 250 * time.Millisecond

// OpenPreview borrows an already ready managed worker for one unprompted
// snapshot. A final Drain takes precedence, including over snapshots opened
// before it but not yet submitted. Busy previews return context.Canceled.
// grace bounds waiting for the old terminal response, excluding process
// teardown and model reload. Zero selects 80 ms. The maximum is 250 ms.
func (r *Runtime) OpenPreview(ctx context.Context, path string, grace time.Duration) (*Recognizer, error) {
	plugin, err := readManifest(ctx, path)
	if err != nil {
		return nil, err
	}
	if _, ok := plugin.managedModel(); !ok || r == nil {
		return nil, errors.New("local ASR: preview requires a managed runtime")
	}
	if grace <= 0 {
		grace = 80 * time.Millisecond
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	load := r.matchingWorker(plugin)
	request, err := r.previewRequestLocked(ctx, load, grace)
	if err != nil {
		return nil, err
	}
	r.presses++
	return r.managedRecognizer(ctx, load, r.pressRelease(ctx), request), nil
}

// Both public snapshots and in-press previews share the exact worker fence.
func (r *Runtime) previewRequestLocked(ctx context.Context, load *workerLoad, grace time.Duration) (*workerRequest, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	if r.closed {
		return nil, errRuntimeClosed
	}
	if load == nil || load != r.load || load.reclaimPending {
		return nil, context.Canceled
	}
	select {
	case <-load.done:
		if load.err != nil || load.worker == nil || load.worker.exited() {
			return nil, context.Canceled
		}
	default:
		return nil, context.Canceled
	}
	return &workerRequest{priority: PriorityPreview, epoch: load.epoch, grace: min(grace, maxPreviewGrace)}, nil
}

func managedQwenModel(model Recommendation) bool {
	_, supported := earlySegmentationWindowStart(model)
	return supported && model.Family == FamilyQwen
}

func earlySegmentationWindowStart(model Recommendation) (int, bool) {
	recommended, ok := RecommendedModel(model.ID)
	if !ok || model.Family != recommended.Family || model.Runtime != recommended.Runtime {
		return 0, false
	}
	switch {
	case model.Family == FamilyQwen && model.Runtime == "speech.cpp":
		return earlyPieceWindowStart, true
	case model.Family == FamilyWhisper && model.Runtime == "whisper.cpp":
		return earlyOtherWindowStart, true
	case (model.Family == FamilyOther || model.Family == FamilyParakeet) && model.Runtime == "sherpa-onnx":
		return earlyOtherWindowStart, true
	default:
		return 0, false
	}
}

func (r *Runtime) managedRecognizer(ctx context.Context, load *workerLoad, release func(), request *workerRequest) *Recognizer {
	decode := func(ctx context.Context, pcm []byte) (string, error) {
		return r.transcribeRequest(ctx, pcm, load, request)
	}
	var sink Sink
	if request != nil && request.priority == PriorityPreview {
		sink = openaispeech.NewBatchSink(decode)
	} else {
		managed := newContinuousSink(ctx, decode)
		managed.request = request
		if load != nil && managedQwenModel(load.model) && request != nil {
			managed.preferSparse = load.model.ID == "qwen3-asr-0-6b"
			managed.restart = func(ctx context.Context, confirmed int64, failure error) (pieceDecoder, error) {
				return r.resumeSuffix(ctx, load, request, confirmed, failure)
			}
			managed.prefetch = func(ctx context.Context, start int64, pcm []byte) {
				r.prefetchTail(ctx, load, request, start, pcm)
			}
		}
		sink = managed
	}
	return &Recognizer{Sink: sink, session: ctx, release: release, runtime: r, load: load, request: request}
}

// InspectModel validates a specific catalog entry without writing the selected ID.
func InspectModel(ctx context.Context, root, id string) (*Plugin, error) {
	if !pluginID.MatchString(id) {
		return nil, ErrManifest
	}
	return load(ctx, filepath.Join(root, id, "plugin.json"))
}

// InspectModelWithResources verifies an MLX-only selection against the signed
// app runtime and either bundled or fixed external data. It never writes selection.
func InspectModelWithResources(ctx context.Context, root, resources, id string) (*Plugin, error) {
	if !pluginID.MatchString(id) || !filepath.IsAbs(root) {
		return nil, ErrManifest
	}
	if model, ok := RecommendedModel(id); ok && managedQwenModel(model) && resources != "" {
		status, _, err := inspectMLXModelStatus(ctx, root, resources, id)
		if err != nil {
			return nil, err
		}
		if status.BackendReady {
			return loadWithVerifiedMLX(ctx, root, id)
		}
	}
	return load(ctx, filepath.Join(root, id, "plugin.json"))
}

// OpenVerified rejects a manifest replacement between menu validation and admission.
func (r *Runtime) OpenVerified(ctx context.Context, verified *Plugin) (*Recognizer, error) {
	return r.OpenVerifiedWithOptions(ctx, verified, RequestOptions{})
}

// OpenVerifiedWithOptions binds per-press options to the same checked
// manifest and assets as the worker, with a single read on admission.
func (r *Runtime) OpenVerifiedWithOptions(ctx context.Context, verified *Plugin, options RequestOptions) (*Recognizer, error) {
	if r == nil {
		return nil, errors.New("local ASR: managed runtime unavailable")
	}
	p, err := verifyOpenPlugin(ctx, verified, false, r.resources)
	if err != nil {
		return nil, err
	}
	return r.openPlugin(ctx, p, options)
}

func (r *Runtime) openPlugin(ctx context.Context, plugin *Plugin, options RequestOptions) (*Recognizer, error) {
	if model, managed := plugin.managedModel(); managed {
		if r == nil {
			return nil, errors.New("local ASR: managed runtime unavailable")
		}
		load, release, err := r.beginPressWithOptions(ctx, plugin, model, options.DFlashEnabled)
		if err != nil {
			return nil, err
		}
		return r.managedRecognizer(ctx, load, release, &workerRequest{priority: PriorityFinal, options: options}), nil
	}
	if err := plugin.checkAssets(ctx); err != nil {
		return nil, err
	}
	cfg, err := plugin.httpConfig()
	if err != nil {
		return nil, err
	}
	client, err := openaispeech.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Recognizer{Sink: client.NewSink(), session: ctx}, nil
}

func verifyOpenPlugin(ctx context.Context, verified *Plugin, warm bool, resources string) (*Plugin, error) {
	if verified == nil {
		return nil, ErrManifest
	}
	p, err := readManifest(ctx, verified.Path)
	if errors.Is(err, os.ErrNotExist) {
		model, ok := RecommendedModel(verified.ID)
		root := mlxDataRoot(verified.Path)
		if ok && managedQwenModel(model) && verified.IsManaged() &&
			filepath.Clean(verified.Path) == filepath.Clean(mlxPluginPath(root, model.ID)) &&
			sameManifest(verified.Manifest, model.ManagedManifest()) {
			status, _, statusErr := inspectMLXModelStatus(ctx, root, resources, model.ID)
			if statusErr != nil {
				return nil, statusErr
			}
			if status.BackendReady {
				return mlxPluginForModel(root, model.ID), nil
			}
		}
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if p.legacyDownload != verified.legacyDownload || !sameManifest(p.Manifest, verified.Manifest) {
		return nil, ErrManifest
	}
	if model, managed := p.managedModel(); managed && !managedQwenModel(model) && !warm {
		if err := p.checkAssets(ctx); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// Sink preserves the same one-final contract for managed and HTTP workers.
type Sink interface {
	TryWrite([]int16) error
	Drain(context.Context) error
	Transcript() (string, bool, error)
	FinalText() (string, error)
	Close() error
}

type Recognizer struct {
	Sink
	session context.Context
	release func()
	runtime *Runtime
	load    *workerLoad
	request *workerRequest
}

// EnableEarlyPieces opts a managed recognizer into incremental confirmed-piece
// callbacks. Call it before the first TryWrite. Counts are cumulative 16 kHz
// samples; acceptedSamples is the total accepted when the callback is issued.
func (s *Recognizer) EnableEarlyPieces(notify func(confirmed string, coveredSamples, acceptedSamples int64)) error {
	c, ok := s.Sink.(*continuousSink)
	if !ok {
		return errors.New("local ASR: early pieces require a managed recognizer")
	}
	if s.load != nil && !managedQwenModel(s.load.model) {
		return errEarlyPiecesUnsupported
	}
	return c.enableEarlyPieces(notify)
}

// EnableEarlySegmentation opts a managed recognizer into the early piece
// schedule without publishing confirmed-piece callbacks. Call it before the
// first TryWrite.
func (s *Recognizer) EnableEarlySegmentation() error {
	c, ok := s.Sink.(*continuousSink)
	if !ok {
		return errors.New("local ASR: early segmentation requires a managed recognizer")
	}
	if s.load == nil {
		return c.enableEarlySegmentation(nil)
	}
	windowStart, ok := earlySegmentationWindowStart(s.load.model)
	if !ok {
		return errEarlySegmentationUnsupported
	}
	return c.enableEarlySegmentationAt(nil, windowStart)
}

// SetPartialHandler publishes confirmed spans and, on managed Qwen, optional
// tentative captions. Neither advances the final request or the piece cursor.
func (s *Recognizer) SetPartialHandler(handler func(string, string)) error {
	if c, ok := s.Sink.(*continuousSink); ok {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.sealed || c.closed {
			return openaispeech.ErrSessionEnded
		}
		c.cancelCaptionLocked()
		c.caption = nil
		if handler != nil {
			c.caption = s.newCaptionPreview(c)
		}
		c.partial = handler
	}
	return nil
}

func (s *Recognizer) Drain(ctx context.Context) error {
	if err := contextError(s.session); err != nil {
		return s.wrapDrainError(err, err)
	}
	drain, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(s.session, func() { cancel(contextError(s.session)) })
	err := s.Sink.Drain(drain)
	stop()
	defer cancel(context.Canceled)
	if cause := contextError(s.session); cause != nil {
		return s.wrapDrainError(err, cause)
	}
	if cause := contextError(ctx); cause != nil {
		return s.wrapDrainError(err, cause)
	}
	if err == nil || s.runtime == nil {
		return err
	}
	if _, ok := FailureInfo(err); ok {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return s.workerFailure(ErrWorkerContextCanceled, err)
	}
	return s.workerFailure(ErrWorkerRequestFailed, err)
}

func (s *Recognizer) wrapDrainError(err, cause error) error {
	if s.runtime == nil {
		return preserveContextCause(err, cause)
	}
	failure := s.workerFailure(ErrWorkerContextCanceled, cause)
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return failure
	}
	return errors.Join(err, failure)
}

func preserveContextCause(err, cause error) error {
	if cause == nil {
		return err
	}
	if err == nil || errors.Is(err, cause) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return cause
	}
	return errors.Join(err, cause)
}

func (s *Recognizer) workerFailure(kind, cause error) error {
	return &WorkerFailure{Kind: kind, Metadata: s.WorkerMetadata(), Cause: cause}
}

// WorkerMetadata snapshots the worker generation and request state for this
// recognizer. Non-managed recognizers return a zero-valued snapshot.
func (s *Recognizer) WorkerMetadata() WorkerMetadata {
	if s == nil || s.runtime == nil {
		return WorkerMetadata{ExitReason: WorkerExitReasonNone}
	}
	s.runtime.mu.Lock()
	defer s.runtime.mu.Unlock()
	return s.runtime.workerMetadataLocked(s.load, s.request)
}

func (s *Recognizer) Close() error {
	err := s.Sink.Close()
	if s.request != nil && s.runtime != nil {
		s.runtime.mu.Lock()
		s.request.preview = pauseDraft{}
		s.runtime.mu.Unlock()
	}
	if s.release != nil {
		s.release()
	}
	return err
}
