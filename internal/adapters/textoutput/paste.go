// [INPUT] 剪贴板代次和目标资格
// [OUTPUT] 借板、提交与有条件恢复
// [POS] 剪贴板租约和恢复事务。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pasteTextType      = "public.utf8-plain-text"
	pasteTransientType = "org.nspasteboard.TransientType"
	pasteConcealedType = "org.nspasteboard.ConcealedType"
	pasteLeaseType     = "dev.mimac.paste-lease"
)

var (
	ErrClipboardChanged             = errors.New("textoutput: pasteboard changed")
	ErrClipboardUnavailable         = errors.New("textoutput: pasteboard unavailable")
	ErrClipboardSnapshotUnavailable = errors.New("textoutput: cannot preserve the current pasteboard")
	ErrClipboardRestoreFailed       = errors.New("textoutput: clipboard restore failed")
)

type pasteboardFlavor struct {
	kind        string
	data        []byte
	nativeFlags uint32 // Preserve the source flavor attributes across a temporary lease.
}

type pasteboardItem []pasteboardFlavor

type pasteboard interface {
	changeCount() int
	readItems() ([]pasteboardItem, error)
	// On failure, replace returns the generation it acquired, if any.
	replace(int, []pasteboardItem) (int, error)
	owns(int, string) bool
}

type pasteRestore struct {
	count int
	lease string
	items []pasteboardItem
}

type pasteTransaction struct {
	mu      sync.Mutex
	queued  atomic.Int64
	serial  uint64
	pending *pasteRestore
	wait    func()
}

// ClipboardGuard freezes the pasteboard generation at key-down and keeps the
// host's live press and preference checks available through final delivery.
// Normal temporary paste transactions may borrow and restore a newer value.
// Recovery also requires the original generation before any automatic write.
type ClipboardGuard struct {
	strict      bool
	mu          sync.Mutex
	board       pasteboard
	generation  int
	captured    bool
	allowed     func() bool
	keep        func() bool
	safe        func() error
	sourceErr   error
	disposition string
}

// Recovery protects the original generation even for a temporary borrow.
func (g *ClipboardGuard) Recovery() *ClipboardGuard {
	if g == nil {
		return nil
	}
	return &ClipboardGuard{board: g.board, generation: g.generation, captured: g.captured, allowed: g.allowed, keep: g.keep, safe: g.safe, sourceErr: g.sourceErr, strict: true}
}

func (g *ClipboardGuard) checkRecovery() error {
	if g != nil && g.strict && !g.Unchanged() {
		return ErrClipboardChanged
	}
	return nil
}

func (g *ClipboardGuard) Unchanged() bool {
	return g != nil && g.captured && g.board != nil && g.board.changeCount() == g.generation
}

func newClipboardGuard(board pasteboard, allowed, keep func() bool, safe func() error, sourceErr error) *ClipboardGuard {
	g := &ClipboardGuard{
		board: board, allowed: allowed, keep: keep, safe: safe,
		sourceErr: sourceErr, disposition: "none",
	}
	if board != nil && sourceErr == nil {
		g.generation = board.changeCount()
		g.captured = true
	}
	return g
}

// Copy uses the press-time pasteboard generation. A later user copy is never
// replaced by automatic recovery text.
func (g *ClipboardGuard) Copy(text string) error {
	if err := validateText(text); err != nil {
		g.setDisposition("failed")
		return err
	}
	if g == nil {
		return ErrClipboardUnavailable
	}
	if g.sourceErr != nil {
		g.setDisposition(dispositionForClipboardError(g.sourceErr))
		return g.sourceErr
	}
	if !g.captured || g.board == nil {
		g.setDisposition("blocked")
		return ErrClipboardUnavailable
	}
	err := copyClipboardGuard(g, text)
	if err == nil {
		g.setDisposition("retained")
	} else {
		g.setDisposition(dispositionForClipboardError(err))
	}
	return err
}

func (g *ClipboardGuard) copyUsingTransaction(tx *pasteTransaction, text string) error {
	if g == nil || !g.captured || g.board == nil {
		if g != nil {
			g.setDisposition("blocked")
		}
		return ErrClipboardUnavailable
	}
	if tx == nil {
		g.setDisposition("blocked")
		return ErrClipboardUnavailable
	}
	err := tx.copyIfUnchangedGuarded(g.board, g.generation, text, g.allowed, g.keep, g.safe)
	if err == nil {
		g.setDisposition("retained")
	} else {
		g.setDisposition(dispositionForClipboardError(err))
	}
	return err
}

// Disposition reports the last clipboard outcome for this physical press.
func (g *ClipboardGuard) Disposition() string {
	if g == nil {
		return "none"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.disposition == "" {
		return "none"
	}
	return g.disposition
}

func (g *ClipboardGuard) setDisposition(value string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.disposition = value
	g.mu.Unlock()
}

func (g *ClipboardGuard) allowedNow() bool { return g != nil && g.allowed != nil && g.allowed() }
func (g *ClipboardGuard) keepNow() bool    { return g != nil && g.keep != nil && g.keep() }
func (g *ClipboardGuard) mayRetain() bool  { return g.allowedNow() && g.keepNow() }

func dispositionForClipboardError(err error) string {
	switch {
	case errors.Is(err, ErrClipboardRestoreFailed):
		return "failed"
	case errors.Is(err, ErrClipboardChanged):
		return "changed"
	case errors.Is(err, ErrTargetChanged), errors.Is(err, ErrSecureInput), errors.Is(err, ErrProtectionUnknown), errors.Is(err, ErrPermissionDenied):
		return "blocked"
	default:
		return "failed"
	}
}

func (p *pasteTransaction) copyIfUnchangedGuarded(board pasteboard, expected int, text string, allowed, keep func() bool, safe func() error) error {
	if err := validateText(text); err != nil {
		return err
	}
	if allowed == nil || keep == nil || !allowed() || !keep() {
		return ErrTargetChanged
	}
	if !p.mu.TryLock() {
		return ErrClipboardUnavailable
	}
	defer p.mu.Unlock()
	if !allowed() || !keep() {
		return ErrTargetChanged
	}
	if p.pending != nil || board.changeCount() != expected {
		return ErrClipboardChanged
	}
	if safe == nil {
		return ErrSecureInput
	}
	before, original, err := p.borrow(board, nil)
	if err != nil {
		return err
	}
	if before != expected {
		return ErrClipboardChanged
	}
	return p.copyFromSnapshot(board, before, original, []pasteboardItem{{{kind: pasteTextType, data: []byte(text)}}}, allowed, keep, safe)
}

// Called with p.mu held and an unmodified snapshot. A recovery copy must
// neither borrow a second time nor replace a user's concurrent copy.
func (p *pasteTransaction) copyFromSnapshot(board pasteboard, expected int, original, payload []pasteboardItem, allowed, keep func() bool, safe func() error) error {
	if safe == nil {
		return ErrSecureInput
	}
	if !allowed() || !keep() {
		return ErrTargetChanged
	}
	if err := safe(); err != nil {
		return err
	}
	if !allowed() || !keep() {
		return ErrTargetChanged
	}
	if board.changeCount() != expected {
		return ErrClipboardChanged
	}
	owned, err := p.replace(board, expected, original, payload)
	if err != nil {
		return err
	}
	if board.changeCount() != owned {
		return ErrClipboardChanged
	}
	return nil
}

func (p *pasteTransaction) run(board pasteboard, text string, keep bool, check func() error, post func() error) error {
	return p.runWithReadWait(board, text, keep, check, post, p.wait)
}

func (p *pasteTransaction) runWithReadWait(board pasteboard, text string, keep bool, check func() error, post func() error, wait func()) error {
	return p.runWithReadWaitGuarded(board, text, keep, check, post, wait, pasteChecks{})
}

type pasteChecks struct {
	guard          *ClipboardGuard
	safeToRetain   func() error
	beforeSnapshot func() error
	afterSnapshot  func(start time.Time, elapsed time.Duration) error
}

func (p *pasteTransaction) runWithReadWaitGuarded(board pasteboard, text string, keep bool, check func() error, post func() error, wait func(), checks pasteChecks) error {
	guard, safeToRetain := checks.guard, checks.safeToRetain
	p.queued.Add(1)
	p.mu.Lock()
	p.queued.Add(-1)
	defer p.mu.Unlock()

	// A direct target already has a captured editor. Check its live grant
	// before reading, then do the full focus check as close to mutation as
	// possible. Legacy callers still require their check before any read.
	prepare := checks.beforeSnapshot
	if prepare == nil {
		prepare = check
	}
	if err := prepare(); err != nil {
		return errors.Join(err, p.restore(board))
	}
	if guard != nil && !guard.allowedNow() {
		guard.setDisposition("blocked")
		return errors.Join(ErrTargetChanged, p.restore(board))
	}
	if guard != nil && guard.strict && !guard.Unchanged() {
		return errors.Join(ErrClipboardChanged, p.restoreForGuard(board, guard))
	}
	retentionWanted := keep && guard != nil && guard.captured && guard.mayRetain() && p.pending == nil
	before, original, err := p.borrow(board, checks.afterSnapshot)
	if err != nil {
		return err
	}
	// The captured source generation must be the generation this transaction
	// actually borrowed. An owned lease from an older transaction is not proof
	// that the original clipboard has not changed since this press.
	if guard != nil && guard.strict && before != guard.generation {
		return errors.Join(ErrClipboardChanged, p.restoreForGuard(board, guard))
	}
	retentionEligible := retentionWanted && before == guard.generation

	p.serial++
	lease := strconv.Itoa(os.Getpid()) + ":" + strconv.FormatUint(p.serial, 10)
	payload := []pasteboardItem{{
		{kind: pasteTextType, data: []byte(text)},
		{kind: pasteTransientType},
		{kind: pasteConcealedType},
		{kind: pasteLeaseType, data: []byte(lease)},
	}}
	if guard != nil && !guard.allowedNow() {
		guard.setDisposition("blocked")
		return errors.Join(ErrTargetChanged, p.restore(board))
	}
	// Reused leases skip readItems but never skip the commit gate.
	if checks.beforeSnapshot != nil {
		if err := check(); err != nil {
			// The direct editor lost its selection before any mutation. Honor
			// the same opt-in as a conflict after replacement. Never send keys.
			if retentionEligible && !guard.strict && errors.Is(err, ErrSelectionChanged) {
				copyErr := p.copyFromSnapshot(board, before, original, payload, guard.allowed, guard.keep, safeToRetain)
				if copyErr != nil {
					guard.setDisposition(dispositionForClipboardError(copyErr))
					// Preserve the reason for zero sends. A refused copy says
					// nothing about the original editor's protection state.
					if errors.Is(copyErr, ErrClipboardRestoreFailed) {
						return errors.Join(err, copyErr)
					}
					return err
				}
				guard.setDisposition("retained")
				return err
			}
			return errors.Join(err, p.restoreForGuard(board, guard))
		}
	}
	owned, err := p.replace(board, before, original, payload)
	if err != nil {
		return err
	}
	p.pending = &pasteRestore{count: owned, lease: lease, items: original}
	if err := check(); err != nil {
		// A selection conflict blocks the key pair. Retain the already-pasted
		// text only when a live host guard, a fresh safe-focus readback, the
		// press-time generation and this exact lease all still match.
		var retentionErr error
		canRetain := false
		if retentionEligible && errors.Is(err, ErrSelectionChanged) {
			canRetain, retentionErr = p.canRetain(board, owned, lease, guard, safeToRetain)
		}
		if canRetain {
			p.pending = nil
			guard.setDisposition("retained")
			return err
		}
		restoreErr := p.restoreForGuard(board, guard)
		return errors.Join(err, retentionErr, restoreErr)
	}
	if !board.owns(owned, lease) {
		return errors.Join(ErrClipboardChanged, p.restoreForGuard(board, guard))
	}

	if guard != nil && !guard.allowedNow() {
		return errors.Join(ErrTargetChanged, p.restoreForGuard(board, guard))
	}
	if err := post(); err != nil {
		return errors.Join(err, p.restoreForGuard(board, guard))
	}
	wait()
	// Leave the original snapshot with a queued successor. Once this target's
	// read window ends, the next payload may replace ours directly.
	if p.queued.Load() != 0 {
		return nil
	}
	if retentionEligible {
		if ok, _ := p.canRetain(board, owned, lease, guard, safeToRetain); ok {
			p.pending = nil
			guard.setDisposition("retained")
			return nil
		}
	}
	return p.restoreForGuard(board, guard)
}

func (p *pasteTransaction) canRetain(board pasteboard, count int, lease string, guard *ClipboardGuard, safe func() error) (bool, error) {
	if guard == nil || !guard.mayRetain() || !board.owns(count, lease) || safe == nil {
		if safe == nil {
			return false, ErrSecureInput
		}
		if !board.owns(count, lease) {
			return false, ErrClipboardChanged
		}
		return false, ErrTargetChanged
	}
	if err := safe(); err != nil {
		return false, err
	}
	if !guard.mayRetain() {
		return false, ErrTargetChanged
	}
	if !board.owns(count, lease) {
		return false, ErrClipboardChanged
	}
	return true, nil
}

// A native replacement can fail after clearing the board. Both explicit
// retention and temporary pastes must restore that partial acquisition.
func (p *pasteTransaction) replace(board pasteboard, before int, original, payload []pasteboardItem) (int, error) {
	owned, err := board.replace(before, payload)
	if err != nil {
		if owned != before && !errors.Is(err, ErrClipboardChanged) {
			p.pending = &pasteRestore{count: owned, items: original}
		}
		return owned, errors.Join(err, p.restore(board))
	}
	return owned, nil
}

func (p *pasteTransaction) borrow(board pasteboard, afterSnapshot func(time.Time, time.Duration) error) (int, []pasteboardItem, error) {
	if pending := p.pending; pending != nil && pending.lease != "" && board.owns(pending.count, pending.lease) {
		return pending.count, pending.items, nil
	}
	// Resolve a previous partial write or drop a lease lost to a fresh copy.
	if err := p.restore(board); err != nil {
		return 0, nil, err
	}
	before := board.changeCount()
	started := time.Now()
	items, err := board.readItems()
	elapsed := time.Since(started)
	if board.changeCount() != before {
		return 0, nil, ErrClipboardChanged
	}
	if err != nil {
		return 0, nil, errors.Join(ErrClipboardSnapshotUnavailable, err)
	}
	// Only this first, generation-stable snapshot can consume a read allowance.
	// A refusal here is not a snapshot failure and must not trigger a fallback.
	if afterSnapshot != nil {
		if err := afterSnapshot(started, elapsed); err != nil {
			return 0, nil, err
		}
	}
	return before, items, nil
}

func (p *pasteTransaction) restore(board pasteboard) error {
	return p.restoreForGuard(board, nil)
}

func (p *pasteTransaction) restoreForGuard(board pasteboard, guard *ClipboardGuard) (result error) {
	pending := p.pending
	if pending == nil {
		return nil
	}
	// Only verified byte-for-byte readback constitutes restoration. A user
	// copy can win between the ownership check and native replacement.
	disposition := "changed"
	defer func() {
		if result != nil {
			disposition = "failed"
		}
		guard.setDisposition(disposition)
	}()
	if board.changeCount() != pending.count {
		p.pending = nil
		return nil
	}
	if pending.lease != "" && !board.owns(pending.count, pending.lease) {
		return errors.Join(ErrClipboardRestoreFailed, ErrClipboardUnavailable)
	}
	count, err := board.replace(pending.count, pending.items)
	if errors.Is(err, ErrClipboardChanged) {
		p.pending = nil
		return nil
	}
	if err == nil {
		p.pending = nil
		if board.changeCount() != count {
			return nil
		}
		actual, readErr := board.readItems()
		if board.changeCount() != count {
			return nil
		}
		if readErr != nil || !samePasteboardItems(pending.items, actual) {
			return errors.Join(ErrClipboardRestoreFailed, readErr)
		}
		disposition = "restored"
		return nil
	}
	// Keep the original snapshot available if a failed restore took ownership
	// but could not finish writing. A later transaction must settle it first.
	if count != pending.count {
		pending.count, pending.lease = count, ""
	}
	return errors.Join(ErrClipboardRestoreFailed, err)
}

func samePasteboardItems(expected, actual []pasteboardItem) bool {
	if len(expected) != len(actual) {
		return false
	}
	for i, item := range expected {
		if len(item) != len(actual[i]) {
			return false
		}
		for j, flavor := range item {
			other := actual[i][j]
			if flavor.kind != other.kind || flavor.nativeFlags != other.nativeFlags || !bytes.Equal(flavor.data, other.data) {
				return false
			}
		}
	}
	return true
}

func (p *pasteTransaction) checkBeforePost(board pasteboard, allowed func() bool) error {
	if allowed != nil && !allowed() {
		return ErrTargetChanged
	}
	// The final focus check can cross processes. Read the lease again after it.
	if p.pending == nil || !board.owns(p.pending.count, p.pending.lease) {
		return ErrClipboardChanged
	}
	return nil
}
