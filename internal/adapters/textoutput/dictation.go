// [INPUT] 听写目标与选区快照
// [OUTPUT] 复核原框与切框恢复写入
// [POS] 文本适配器的听写目标检查。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"
)

// ErrNoInsertionTarget means no insertion was attempted. Recognition and
// the choice of how to present the final text are independent of AX support.
var ErrNoInsertionTarget = errors.New("textoutput: no insertion target for this dictation")

// The editor confirmed replacement before a separate caret adjustment failed.
var errReplacementAccepted = errors.New("textoutput: replacement already accepted")

// DictationTarget holds a best-effort snapshot for automatic text delivery.
// Slow or unavailable editors must not delay receiving the first audio frame.
type DictationTarget struct {
	mu            sync.Mutex
	target        *Target
	used          bool
	captureCancel context.CancelFunc
	capturePID    int32
	captureReady  chan struct{}
}

// DictationSelectionObserver exposes only read-only editor recovery methods.
type DictationSelectionObserver interface {
	CaptureCurrentSelection() (*Target, error)
	ClassifyCurrentField() DictationFieldIdentity
	CapturedProcessID() int32
	Close() error
}

// DictationFieldIdentity is a metadata-only comparison between the current
// focused AX field and the field captured when dictation began.
type DictationFieldIdentity uint8

const (
	DictationFieldUnknown DictationFieldIdentity = iota
	DictationFieldSame
	DictationFieldSwitched
)

type dictationFieldClassifier interface {
	classifyField(snapshot) DictationFieldIdentity
}

var editorProbe sync.Mutex

// BeginDictation records the foreground app at key-down. AX inspection runs
// off the input thread. Never queue a lookup to be made against a later focus.
func BeginDictation() *DictationTarget {
	pid, err := frontmostProcessID()
	if err != nil || pid <= 0 {
		return &DictationTarget{}
	}
	return beginDictationForProcess(defaultNative(), pid, true)
}

// ObserveDictationSelection records the current editor location for recovery
// without asking the native adapter to enable renderer accessibility.
func ObserveDictationSelection() DictationSelectionObserver {
	pid, err := frontmostProcessID()
	if err != nil || pid <= 0 {
		return &DictationTarget{}
	}
	return observeDictationSelectionForProcess(defaultNative(), pid)
}

// ObserveDictationSelectionWithEmptyFieldEvidence asynchronously captures the
// same identity and selection plus whether AXNumberOfCharacters is zero. The
// native adapter never returns the field contents. This evidence supports a
// later one-shot write only after the field and selection are checked again.
func ObserveDictationSelectionWithEmptyFieldEvidence() DictationSelectionObserver {
	pid, err := frontmostProcessID()
	if err != nil || pid <= 0 {
		return &DictationTarget{}
	}
	return observeDictationSelectionForProcessWithEmptyFieldEvidence(defaultNative(), pid)
}

// CaptureFocusedDictationTarget synchronously binds the focused editable
// element and selection when a final result is ready to be delivered. Unlike
// BeginDictation, it does not defer AX capture to a worker that could observe
// a later field in the same app. The AX message timeout is bounded; a slow or
// unsupported editor returns an error and the caller can retain the sentence
// for menu recovery.
func CaptureFocusedDictationTarget() (*DictationTarget, error) {
	pid, err := frontmostProcessID()
	if err != nil || pid <= 0 {
		if err == nil {
			err = ErrNoFrontmostApp
		}
		return nil, err
	}
	return captureFocusedDictationTargetWith(defaultNative(), pid, 250*time.Millisecond)
}

// CaptureFinalDictationTarget binds one final delivery with positive AX editor
// evidence. Use this policy when an external input method may have submitted.
func CaptureFinalDictationTarget() (*DictationTarget, error) {
	return captureFinalDictationTarget(captureRequest{})
}

// CaptureOwnedDeliveryTarget binds one final delivery of text exclusively owned
// by the caller. A protected or explicitly non-editable focus is always rejected.
// A valid foreground container can receive one paste when AX exposes no editor.
func CaptureOwnedDeliveryTarget() (*DictationTarget, error) {
	return captureFinalDictationTarget(captureRequest{ownedText: true})
}

// CaptureDirectFinalDeliveryTarget binds a direct recognizer's final text
// to the current focus. It can use the direct fallback policy when the host
// does not expose a standard AX editing surface.
func CaptureDirectFinalDeliveryTarget() (*DictationTarget, error) {
	target, err := captureFinalDictationTarget(captureRequest{ownedText: true, directFinal: true})
	if err == nil {
		return target, err
	}
	// Native capture already recorded the exact step and retry disposition.
	if DeliveryDiagnostics(err).Step != "" {
		return nil, err
	}
	reason := "lookup_failed"
	switch {
	case errors.Is(err, ErrNoFrontmostApp), errors.Is(err, ErrNoFocusedElement):
		reason = "no_focus"
	case errors.Is(err, ErrTargetChanged):
		reason = "target_changed"
	}
	return nil, &directFinalReceipt{cause: err, detail: DeliveryDiagnostic{
		Stage: "capture", Step: "anchor", Operation: "capture_focus", FinalTransport: "unknown",
		HasRejection: true, Reason: reason, RefetchSkip: "no_anchor", Readback: "none",
	}}
}

const (
	directFinalBudgetMS = 600
	directFinalAXBudget = directFinalBudgetMS * time.Millisecond
)

func captureFinalDictationTarget(request captureRequest) (*DictationTarget, error) {
	pid, err := frontmostProcessID()
	if err != nil {
		return nil, err
	}
	timeout := 250 * time.Millisecond
	if request.directFinal {
		timeout = directFinalAXBudget
	}
	request.pid, request.axTimeout, request.finalDelivery = pid, timeout, true
	return captureFocusedDictationTargetWithRequest(defaultNative(), request)
}

// CaptureFocusedDictationTargetWithEmptyFieldEvidence captures a bounded
// snapshot for an interrupted dictation. It proves only that
// AXNumberOfCharacters is currently zero and never returns editor contents.
func CaptureFocusedDictationTargetWithEmptyFieldEvidence() (*DictationTarget, error) {
	pid, err := frontmostProcessID()
	if err != nil || pid <= 0 {
		if err == nil {
			err = ErrNoFrontmostApp
		}
		return nil, err
	}
	return captureFocusedDictationTargetWithEmptyFieldEvidence(defaultNative(), pid, 250*time.Millisecond)
}

func captureFocusedDictationTargetWith(n native, pid int32, axTimeout time.Duration) (*DictationTarget, error) {
	return captureFocusedDictationTargetWithRequest(n, captureRequest{pid: pid, axTimeout: axTimeout})
}

func captureFocusedDictationTargetWithEmptyFieldEvidence(n native, pid int32, axTimeout time.Duration) (*DictationTarget, error) {
	return captureFocusedDictationTargetWithRequest(n, captureRequest{pid: pid, axTimeout: axTimeout, captureEmptyField: true})
}

func captureFocusedDictationTargetWithRequest(n native, request captureRequest) (*DictationTarget, error) {
	if n == nil {
		return nil, ErrUnsupported
	}
	if request.pid <= 0 {
		return nil, ErrNoFrontmostApp
	}
	if request.axTimeout <= 0 {
		return nil, ErrInvalidTarget
	}
	target, err := captureRequestWithContext(context.Background(), n, request)
	if err != nil {
		return nil, err
	}
	d := &DictationTarget{capturePID: request.pid, target: target, captureReady: make(chan struct{})}
	close(d.captureReady)
	return d, nil
}

// CompareDictationTargets compares the captured process and exact AX element
// identity. It does not query the current focus or read field contents. Unknown
// is returned if either capture is pending, consumed, or closed.
func CompareDictationTargets(origin, candidate *DictationTarget) DictationFieldIdentity {
	a, ok := comparisonTarget(origin)
	if !ok {
		return DictationFieldUnknown
	}
	b, ok := comparisonTarget(candidate)
	if !ok {
		return DictationFieldUnknown
	}
	if a == b {
		return DictationFieldSame
	}
	if reflect.ValueOf(a).Pointer() < reflect.ValueOf(b).Pointer() {
		a.mu.Lock()
		b.mu.Lock()
	} else {
		b.mu.Lock()
		a.mu.Lock()
	}
	defer a.mu.Unlock()
	defer b.mu.Unlock()
	if a.closed || b.closed || a.native == nil || b.native == nil {
		return DictationFieldUnknown
	}
	if a.native.sameField(a.snapshot, b.snapshot) {
		return DictationFieldSame
	}
	return DictationFieldSwitched
}

// HasVerifiedEmptyField reports whether capture completed with
// AXNumberOfCharacters known to be zero. Pending, unavailable, closed, or
// non-empty targets return false without waiting for accessibility work.
func (d *DictationTarget) HasVerifiedEmptyField() bool {
	target, ok := comparisonTarget(d)
	if !ok {
		return false
	}
	target.mu.Lock()
	defer target.mu.Unlock()
	return !target.closed && target.snapshot.fieldEmptyKnown && target.snapshot.fieldEmpty
}

// VerifiedFieldStillEmpty rechecks the captured editable AX element's numeric
// character count, even if it no longer has focus. Unsupported native adapters
// fail closed. This is used only before recovery into a different empty field.
func (d *DictationTarget) VerifiedFieldStillEmpty() bool {
	target, ok := comparisonTarget(d)
	if !ok {
		return false
	}
	target.mu.Lock()
	defer target.mu.Unlock()
	if target.closed || !target.snapshot.requireEmptyField || !target.snapshot.fieldEmptyKnown || !target.snapshot.fieldEmpty {
		return false
	}
	verifier, ok := target.native.(emptyFieldVerifier)
	return ok && verifier.verifiedStillEmpty(target.snapshot)
}

// InsertInSameVerifiedEmptyField sends text once only when both snapshots
// identify the same field and selection, and both observed that field empty.
// The candidate target rechecks that the field remains empty at write time.
func InsertInSameVerifiedEmptyField(origin, candidate *DictationTarget, text string, guard *ClipboardGuard) error {
	if text == "" {
		return nil
	}
	if origin == nil || candidate == nil || !origin.HasVerifiedEmptyField() || !candidate.HasVerifiedEmptyField() ||
		CompareDictationTargets(origin, candidate) != DictationFieldSame || !sameCapturedSelection(origin, candidate) {
		return ErrNoInsertionTarget
	}
	return candidate.insertRecovery(text, guard)
}

// InsertInDifferentVerifiedEmptyField writes once to a new, currently focused
// blank field only while the original captured field still has zero characters.
// The native insertion rechecks the candidate's identity, selection, and empty
// count immediately before sending text.
func InsertInDifferentVerifiedEmptyField(origin, candidate *DictationTarget, text string, guard *ClipboardGuard) error {
	if text == "" {
		return nil
	}
	if origin == nil || candidate == nil || !origin.VerifiedFieldStillEmpty() || !candidate.HasVerifiedEmptyField() ||
		CompareDictationTargets(origin, candidate) != DictationFieldSwitched {
		return ErrNoInsertionTarget
	}
	return candidate.insertRecovery(text, guard)
}

type selectionComparer interface {
	sameSelection(snapshot, snapshot) bool
}

type emptyFieldVerifier interface {
	verifiedStillEmpty(snapshot) bool
}

func sameCapturedSelection(a, b *DictationTarget) bool {
	left, leftOK := comparisonTarget(a)
	right, rightOK := comparisonTarget(b)
	if !leftOK || !rightOK {
		return false
	}
	if left == right {
		return true
	}
	compare, ok := left.native.(selectionComparer)
	return ok && compare.sameSelection(left.snapshot, right.snapshot)
}

// InsertInDifferentCapturedField inserts only when the final target's saved
// process/AX element differs from the original target. The target itself then
// rechecks the captured process, element and selection immediately before its
// single native write.
func InsertInDifferentCapturedField(origin, candidate *DictationTarget, text string, guard *ClipboardGuard) error {
	if text == "" {
		return nil
	}
	if CompareDictationTargets(origin, candidate) != DictationFieldSwitched {
		return ErrNoInsertionTarget
	}
	return candidate.insertRecovery(text, guard)
}

func comparisonTarget(d *DictationTarget) (*Target, bool) {
	if d == nil {
		return nil, false
	}
	d.mu.Lock()
	ready, target, used := d.captureReady, d.target, d.used
	d.mu.Unlock()
	if ready != nil {
		select {
		case <-ready:
		default:
			return nil, false
		}
	}
	return target, !used && target != nil
}

func observeDictationSelectionForProcess(n native, pid int32) DictationSelectionObserver {
	return beginDictationForProcess(n, pid, false)
}

func observeDictationSelectionForProcessWithEmptyFieldEvidence(n native, pid int32) DictationSelectionObserver {
	return beginDictationForProcessWithEvidence(n, pid, false, true)
}

func beginDictationForProcess(n native, pid int32, prepareEditor bool) *DictationTarget {
	return beginDictationForProcessWithEvidence(n, pid, prepareEditor, false)
}

func beginDictationForProcessWithEvidence(n native, pid int32, prepareEditor, captureEmptyField bool) *DictationTarget {
	d := &DictationTarget{capturePID: pid, captureReady: make(chan struct{})}
	if pid <= 0 || n == nil || !editorProbe.TryLock() {
		close(d.captureReady)
		return d
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.mu.Lock()
	d.captureCancel = cancel
	d.mu.Unlock()
	go func() {
		defer editorProbe.Unlock()
		defer close(d.captureReady)
		target, _ := captureRequestWithContext(ctx, n, captureRequest{
			pid: pid, prepareEditor: prepareEditor, captureEmptyField: captureEmptyField,
		})
		d.attach(pid, target)
	}()
	return d
}

// CapturedProcessID returns the process ID sampled when BeginDictation or
// ObserveDictationSelection began. It never re-reads the current foreground
// process; zero means no process was available at key-down.
func (d *DictationTarget) CapturedProcessID() int32 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.capturePID
}

// ClassifyCurrentField compares the currently focused editor against the AX
// field captured for this dictation. It only reads process/element identity
// metadata and never reads or edits field contents.
func (d *DictationTarget) ClassifyCurrentField() DictationFieldIdentity {
	if d == nil {
		return DictationFieldUnknown
	}
	d.mu.Lock()
	if d.used {
		d.mu.Unlock()
		return DictationFieldUnknown
	}
	ready := d.captureReady
	d.mu.Unlock()
	if ready != nil {
		<-ready
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used || d.target == nil {
		return DictationFieldUnknown
	}
	classifier, ok := d.target.native.(dictationFieldClassifier)
	if !ok {
		return DictationFieldUnknown
	}
	return classifier.classifyField(d.target.snapshot)
}

func (d *DictationTarget) attach(pid int32, target *Target) {
	d.mu.Lock()
	cancel := d.captureCancel
	d.captureCancel = nil
	if target != nil && !d.used && target.snapshot.processID == pid {
		d.target = target
		d.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if target != nil {
		_ = target.Close()
	}
}

// CaptureCurrentSelection remembers where an interrupted input method left its
// composition. The original field must still be focused, but the input method
// may have moved its selection since key-down.
func (d *DictationTarget) CaptureCurrentSelection() (*Target, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used || d.target == nil {
		return nil, ErrNoInsertionTarget
	}
	t := d.target
	current, err := captureWith(t.native)
	if err != nil {
		return nil, err
	}
	if !t.native.sameField(t.snapshot, current.snapshot) {
		_ = current.Close()
		return nil, ErrTargetChanged
	}
	return current, nil
}

// CheckFocus checks the retained field and selection without consuming the write.
func (d *DictationTarget) CheckFocus() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used || d.target == nil {
		return ErrNoInsertionTarget
	}
	return d.target.CheckFocus()
}

func (d *DictationTarget) insertRecovery(text string, guard *ClipboardGuard) error {
	_, err := d.InsertFinalWithClipboardGuard(text, false, guard)
	return err
}

func (d *DictationTarget) Insert(text string) error {
	_, err := d.InsertFinal(text, false)
	return err
}

// InsertFinal consumes this target once. If delivery settled the clipboard
// decision, the caller should skip any separate copy-on-completion write.
func (d *DictationTarget) InsertFinal(text string, keep bool) (clipboardHandled bool, err error) {
	return d.InsertFinalWithClipboardGuard(text, keep, nil)
}

// InsertFinalWithClipboardGuard preserves the one-shot target lifecycle while
// passing the press-time clipboard generation and live host guards into the
// native PID paste transaction.
func (d *DictationTarget) InsertFinalWithClipboardGuard(text string, keep bool, guard *ClipboardGuard) (clipboardHandled bool, err error) {
	if text == "" {
		return false, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used {
		return false, ErrAlreadySubmitted
	}
	d.used = true
	if d.target == nil {
		if d.captureCancel != nil {
			d.captureCancel()
			d.captureCancel = nil
		}
		if err := validateText(text); err != nil {
			return false, err
		}
		return false, ErrNoInsertionTarget
	}
	// Target rechecks the app, field and selection immediately before writing.
	handled, err := d.target.InsertFinalWithClipboardGuard(text, keep, guard)
	if errors.Is(err, errReplacementAccepted) && !errors.Is(err, ErrSentUnverified) {
		return false, nil
	}
	if errors.Is(err, ErrTargetChanged) && !errors.Is(err, ErrInsertionUnconfirmed) && !errors.Is(err, ErrClipboardRestoreFailed) {
		return handled, errors.Join(ErrNoInsertionTarget, err)
	}
	return handled, err
}

func (d *DictationTarget) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.used = true
	if d.captureCancel != nil {
		d.captureCancel()
		d.captureCancel = nil
	}
	if err := d.target.Close(); err != nil {
		return err
	}
	d.target = nil
	return nil
}
