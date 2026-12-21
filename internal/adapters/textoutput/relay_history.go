// [INPUT] 按下时的进程、窗口、输入计数、原框与选区快照
// [OUTPUT] 同一编辑根下只供历史使用的已验证净新增
// [POS] 普通输入法观察的字段连续性与候选撤销。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxRelayUTF16 = 16 * 1024

type relayHistoryWatcher interface {
	watchHistoryChanges() (changed <-chan struct{}, takeDestroyed func() bool, stop func())
}

// The baseline never follows caret movement or a later field. It is
// independent of the mutable documents used by relay delivery.
type relayHistory struct {
	field                   *relayField
	before                  relayDocument
	candidate               string
	delayed, retired, ended bool
	refresh                 bool
	changed                 bool // once a possible commit is seen, never infer an empty editor again
}

func (r *relayTarget) rejectHistory(reason string) {
	r.history.candidate = ""
	r.history.ended, r.incomplete = true, true
	r.diagnostic.ReanchorReject = reason
	r.diagnostic.RescuedBeforeClear = false
}

func (r *relayTarget) leaveHistory(reason string) {
	if r.history.candidate == "" {
		r.rejectHistory(reason)
		return
	}
	r.history.ended, r.incomplete = true, true
}

func (r *relayTarget) retireHistory(reason string) {
	h := &r.history
	if h.field == nil || h.ended || h.field.invalidated {
		return
	}
	h.field.invalidated, h.field.readable = true, false
	h.retired, r.incomplete = true, true
	r.diagnostic.Invalidated++
	r.diagnostic.ReanchorReason = reason
}

// A new leaf cannot inherit an old document merely because both belong
// to the same window. Even a shared root cannot displace a live sibling.
func (r *relayTarget) bindHistory(focus relayEditor) bool {
	h := &r.history
	if h.field == nil {
		return !h.ended
	}
	a := r.pressAnchor
	if a.currentInput() != a.startInput() || (focus != nil && readRelayInput(focus) != a.startInput()) {
		r.rejectHistory("input_changed")
	}
	if h.ended {
		return false
	}
	if focus == nil {
		if (!h.field.invalidated && !h.refresh) || !a.currentWindowMatches() {
			r.leaveHistory("window_changed")
		}
		return false
	}
	if !a.sameProcess(focus) || !a.sameWindow(focus) {
		r.leaveHistory("target_changed")
		return false
	}
	f := h.field
	same := f.editor.same(focus)
	root, hasRoot := f.editor.(interface{ sameEditingRoot(relayEditor) bool })
	if same && hasRoot && !root.sameEditingRoot(focus) {
		r.leaveHistory("root_changed")
		return false
	}
	if !f.invalidated && same && !h.refresh {
		return true
	}
	if !f.invalidated && !same {
		check, ok := f.editor.(interface{ leafGone() bool })
		if !ok || !check.leafGone() {
			r.leaveHistory("live_sibling")
			return false
		}
		if h.refresh {
			r.retireHistory("destroyed")
		} else {
			r.retireHistory("invalid_element")
		}
	}
	h.refresh = false
	if !same && (!hasRoot || !root.sameEditingRoot(focus)) {
		r.leaveHistory("root_changed")
		return false
	}
	if !f.invalidated {
		// A destruction elsewhere in the application also wakes us. Swap
		// the equal leaf reference without attributing that event to it.
		f.editor.close()
		f.editor = focus
		r.focus = f
		return true
	}
	// Preserve only the immutable snapshot. Never install it as a fresh
	// writable baseline, or use a replacement to prove absence of a write.
	f.editor.close()
	*f = relayField{editor: focus, known: true, before: h.before, anchorInput: a.startInput()}
	r.focus, r.lastFocus, r.gap = f, f, nil
	r.diagnostic.Reanchored = true
	return true
}

func (r *relayTarget) sampleHistory(f *relayField, input relayInput, released bool) {
	h := &r.history
	if h.field == nil {
		if r.observesHandoff() || r.pressAnchor == nil || r.pressAnchorUntrusted || r.observationPID == 0 ||
			released || !f.known || f.before != f.current || !f.anchorInput.known || f.anchorInput != r.pressAnchor.startInput() ||
			f.before.unreadableSelection || f.before.unreadableValue || f.unattributedEdit ||
			(r.incomplete && !r.canReanchor(f)) {
			return
		}
		h.field, h.before, h.delayed = f, f.before, r.incomplete
		if !validRelaySelection(f.before, utf16.Encode([]rune(f.before.value))) {
			r.rejectHistory("invalid_baseline")
		}
		return
	}
	if f != h.field || h.ended {
		return
	}
	if input != f.anchorInput || f.lastInput != input || r.pressAnchor.currentInput() != input {
		r.rejectHistory("input_changed")
		return
	}
	doc := f.current
	switch {
	case doc.composing:
		h.candidate = ""
	case doc.unreadableValue || doc.unreadableSelection:
		r.rejectHistory("unreadable")
	case doc.value == "" && doc.start == 0 && doc.length == 0 && h.candidate != "":
		r.diagnostic.RescuedBeforeClear = true
		h.ended, r.incomplete = true, true
	case doc == h.before && !h.changed:
		return
	default:
		text, settled := relayDelta(h.before, doc)
		h.changed = true
		if text == "" || (h.delayed && !released) || r.frozen && text != h.candidate {
			r.rejectHistory("edit_conflict")
			return
		}
		if !settled {
			// Value and selection can be published separately. A pending
			// caret invalidates a previous candidate, never the baseline.
			h.candidate = ""
			return
		}
		h.candidate = text
		if h.delayed && !h.retired {
			r.diagnostic.Reanchored = true
			r.diagnostic.ReanchorReason = "stable_baseline"
		}
	}
}

func (r *relayTarget) historyReceipt(receiverStopped bool) (DictationRelayResult, bool) {
	h := &r.history
	result := DictationRelayResult{Delivery: DeliveryBlockedBeforeSend, Diagnostic: r.diagnostic, HistoryOnly: true}
	if h.candidate != "" {
		result.Text, result.Observed = h.candidate, true
		result.Diagnostic.DraftPhase = "anchored_change"
		result.Diagnostic.DraftUTF16 = len(utf16.Encode([]rune(result.Text)))
		if !receiverStopped && h.delayed && !h.retired && !h.ended {
			// Retain the existing confirmation for a stable fresh baseline.
			result.Delivered, result.Delivery = true, DeliveryConfirmedInserted
		}
		return result, true
	}
	if h.ended || h.retired || h.changed {
		result.Diagnostic.block("unverified_origin", nil)
		return result, true
	}
	return DictationRelayResult{}, false
}

func relayInvalidElement(err error) bool {
	var ax *axCallError
	return errors.As(err, &ax) && ax.code == axErrorInvalidUIElement
}

func validRelaySelection(doc relayDocument, units []uint16) bool {
	boundary := func(i int) bool {
		return i == len(units) || units[i] < 0xdc00 || units[i] > 0xdfff
	}
	return utf8.ValidString(doc.value) && len(units) <= maxRelayUTF16 && doc.start >= 0 && doc.start <= len(units) &&
		doc.length >= 0 && doc.length <= len(units)-doc.start && boundary(doc.start) && boundary(doc.start+doc.length)
}

func relayDelta(before, after relayDocument) (text string, settled bool) {
	if before.unreadableValue || before.unreadableSelection || after.unreadableValue || after.unreadableSelection ||
		before.composing || after.composing || before.value == after.value {
		return "", false
	}
	old, next := utf16.Encode([]rune(before.value)), utf16.Encode([]rune(after.value))
	if !validRelaySelection(before, old) || !validRelaySelection(after, next) {
		return "", false
	}
	p, s := before.start, before.length
	n := len(next) - len(old) + s
	if n <= 0 || !slices.Equal(old[:p], next[:p]) || !slices.Equal(old[p+s:], next[p+n:]) {
		return "", false
	}
	text = string(utf16.Decode(next[p : p+n]))
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, after.length == 0 && after.start == p+n
}
