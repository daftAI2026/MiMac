package textoutput

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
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
	kind string
	data []byte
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

func (p *pasteTransaction) copyIfUnchanged(board pasteboard, expected int, text string) error {
	if err := validateText(text); err != nil {
		return err
	}
	if !p.mu.TryLock() {
		return ErrClipboardUnavailable
	}
	defer p.mu.Unlock()
	if p.pending != nil || board.changeCount() != expected {
		return ErrClipboardChanged
	}
	before, original, err := p.borrow(board)
	if err != nil {
		return err
	}
	if before != expected {
		return ErrClipboardChanged
	}
	_, err = p.replace(board, before, original, []pasteboardItem{{{kind: pasteTextType, data: []byte(text)}}})
	return err
}

func (p *pasteTransaction) run(board pasteboard, text string, keep bool, check func() error, post func() error) error {
	return p.runWithReadWait(board, text, keep, check, post, p.wait)
}

func (p *pasteTransaction) runWithReadWait(board pasteboard, text string, keep bool, check func() error, post func() error, wait func()) error {
	p.queued.Add(1)
	p.mu.Lock()
	p.queued.Add(-1)
	defer p.mu.Unlock()

	if err := check(); err != nil {
		return errors.Join(err, p.restore(board))
	}
	before, original, err := p.borrow(board)
	if err != nil {
		return err
	}

	p.serial++
	lease := strconv.Itoa(os.Getpid()) + ":" + strconv.FormatUint(p.serial, 10)
	payload := []pasteboardItem{{
		{kind: pasteTextType, data: []byte(text)},
		{kind: pasteTransientType},
		{kind: pasteConcealedType},
		{kind: pasteLeaseType, data: []byte(lease)},
	}}
	owned, err := p.replace(board, before, original, payload)
	if err != nil {
		return err
	}
	p.pending = &pasteRestore{count: owned, lease: lease, items: original}
	if err := check(); err != nil {
		// A selection conflict blocks the key pair. With explicit retention
		// the payload already on our lease is the user's requested copy.
		// Never issue a second write or reclaim another owner's clipboard.
		if keep && errors.Is(err, ErrSelectionChanged) && board.owns(owned, lease) {
			p.pending = nil
			return err
		}
		return errors.Join(err, p.restore(board))
	}
	if !board.owns(owned, lease) {
		return errors.Join(ErrClipboardChanged, p.restore(board))
	}

	if err := post(); err != nil {
		return errors.Join(err, p.restore(board))
	}
	wait()
	if keep {
		p.pending = nil
		return nil
	}
	// Leave the original snapshot with a queued successor. Once this target's
	// read window ends, the next payload may replace ours directly.
	if p.queued.Load() != 0 {
		return nil
	}
	return p.restore(board)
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

func (p *pasteTransaction) borrow(board pasteboard) (int, []pasteboardItem, error) {
	if pending := p.pending; pending != nil && pending.lease != "" && board.owns(pending.count, pending.lease) {
		return pending.count, pending.items, nil
	}
	// Resolve a previous partial write or drop a lease lost to a fresh copy.
	if err := p.restore(board); err != nil {
		return 0, nil, err
	}
	before := board.changeCount()
	items, err := board.readItems()
	if board.changeCount() != before {
		return 0, nil, ErrClipboardChanged
	}
	if err != nil {
		return 0, nil, errors.Join(ErrClipboardSnapshotUnavailable, err)
	}
	return before, items, nil
}

func (p *pasteTransaction) restore(board pasteboard) error {
	pending := p.pending
	if pending == nil {
		return nil
	}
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
			if flavor.kind != other.kind || !bytes.Equal(flavor.data, other.data) {
				return false
			}
		}
	}
	return true
}
