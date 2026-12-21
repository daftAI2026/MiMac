// [INPUT] 可核实的前缀及完整句
// [OUTPUT] 按原选区和剪贴板代次补齐
// [POS] 已核实前缀后的剩余文本交付。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"strings"
	"unicode/utf16"

	"mimac.local/mimac/internal/dictation"
)

type SuffixStatus string

const (
	SuffixInserted            SuffixStatus = "inserted"
	SuffixReady               SuffixStatus = "ready"
	SuffixAlreadyComplete     SuffixStatus = "already_complete"
	SuffixNoAlignment         SuffixStatus = "no_alignment"
	SuffixAmbiguous           SuffixStatus = "ambiguous_anchor"
	SuffixUnverified          SuffixStatus = "unverified_editor"
	SuffixIneligible          SuffixStatus = "session_ineligible"
	SuffixDeliveryUnconfirmed SuffixStatus = "delivery_unconfirmed"
	SuffixCaptureOnly         SuffixStatus = "capture_slot_only"
	SuffixFallbackUnavailable SuffixStatus = "fallback_unavailable"
	SuffixCrossEditorMoved    SuffixStatus = "cross_editor_moved"
	SuffixSourceRetained      SuffixStatus = "cross_editor_source_retained"
)

func stitchSuffix(committedPrefix, fullTranscript string) (string, SuffixStatus) {
	suffix, status := dictation.AlignSuffix(committedPrefix, fullTranscript)
	if status == dictation.SuffixReady && validateText(suffix) != nil {
		return "", SuffixNoAlignment
	}
	return suffix, SuffixStatus(status)
}

func (r *relayTarget) settleStoppedPartial(fallback string, write, keep bool) (DictationRelayResult, bool) {
	for _, field := range r.fields {
		if field.commit != "" {
			if r.recoverAcrossEditors && r.focus != nil && r.focus != field {
				return r.settleStoppedAcrossEditors(field, r.focus, fallback, write, keep), true
			}
			return r.settleSuffix(field, fallback, write, keep), true
		}
	}
	return DictationRelayResult{}, false
}

func (r *relayTarget) settleStoppedAcrossEditors(source, dest *relayField, full string, write, keep bool) DictationRelayResult {
	result := DictationRelayResult{Text: full, Delivery: DeliveryBlockedBeforeSend, Diagnostic: r.diagnostic, Suffix: SuffixUnverified}
	if !write {
		result.Suffix = SuffixIneligible
		return result
	}
	if !r.canMoveCommit(source, dest) || dest.current != dest.before || source.commit != source.draft || source.current.start != source.before.start+len(utf16.Encode([]rune(source.commit))) {
		return result
	}
	// Require the same unique anchor used by single-field recovery. A
	// punctuation-only change or a second occurrence cannot authorize a move.
	if _, status := stitchSuffix(source.commit, full); status != SuffixReady || !strings.HasPrefix(full, source.commit) || validateText(full) != nil {
		result.Suffix = SuffixNoAlignment
		return result
	}
	r.moveRelayCommit(&result, source, dest, keep)
	return result
}

func (r *relayTarget) canMoveCommit(source, dest *relayField) bool {
	input := dest.lastInput
	return len(r.fields) == 2 && !r.incomplete && r.gap == nil && !r.handoffReadOnly &&
		source.editor.sameProcess(dest.editor) && !source.invalidated && !dest.invalidated &&
		!source.inferred && !source.unattributedEdit && source.draftSeenFocused &&
		source.confirmed && source.matchesCommit(source.commit) && !source.before.unreadableSelection &&
		source.before.length == 0 && !source.current.unreadableSelection && !dest.finalOnly && dest.commit == "" &&
		dest.unchanged(false) && !dest.before.unreadableSelection && !dest.current.unreadableSelection && dest.current.length == 0 &&
		input.known && dest.anchorInput == input && source.anchorInput.known && source.anchorInput.keys == input.keys &&
		source.draftInput.known && source.draftInput.keys == input.keys && source.lastInput == input
}

// Never remove the source before a single confirmed write and a separate
// readback of the complete destination document and resulting UTF-16 caret.
func (r *relayTarget) moveRelayCommit(result *DictationRelayResult, source, dest *relayField, keep bool) {
	expected, input := dest.current, dest.lastInput
	guard := func() bool {
		actual, err := source.editor.read()
		return err == nil && actual == source.current && readRelayInput(source.editor) == input && readRelayInput(dest.editor) == input
	}
	if !guard() {
		return
	}
	r.deliverRelayText(result, dest.editor, expected, result.Text, keep, guard, false)
	if !result.Delivered {
		if result.Delivery != DeliveryBlockedBeforeSend {
			result.Suffix = SuffixDeliveryUnconfirmed
		}
		return
	}
	result.Suffix = SuffixSourceRetained
	actual, err := dest.editor.read()
	added := utf16.Encode([]rune(result.Text))
	if err != nil || actual.composing || actual.unreadableValue || actual.unreadableSelection ||
		actual.length != 0 || actual.start != expected.start+len(added) || !relayReplacementValueMatches(expected, actual, added) {
		result.Delivered, result.Delivery = false, DeliverySentUnverified
		return
	}
	if guard() && source.editor.remove(source.before, source.current, source.commit, dest.editor, actual, input) {
		result.Suffix = SuffixCrossEditorMoved
	}
}

func (r *relayTarget) settleSuffix(field *relayField, full string, write, keep bool) DictationRelayResult {
	result := DictationRelayResult{Text: full, Delivery: DeliveryBlockedBeforeSend, Diagnostic: r.diagnostic}
	if !write {
		result.Suffix = SuffixIneligible
		return result
	}
	expected := field.current
	input := field.lastInput
	if len(r.fields) != 1 || r.focus != field || r.incomplete || r.gap != nil || r.handoffReadOnly ||
		field.unattributedEdit || !input.known || input != field.anchorInput ||
		expected.unreadableSelection || !field.matchesCommit(field.commit) ||
		expected.start != field.before.start+len(utf16.Encode([]rune(field.commit))) {
		result.Suffix = SuffixUnverified
		return result
	}
	suffix, status := stitchSuffix(field.commit, full)
	result.Suffix = status
	switch status {
	case SuffixAlreadyComplete:
		result.Delivered, result.Delivery = true, DeliveryConfirmedInserted
	case SuffixReady:
		guard := func() bool {
			if focused, ok := field.editor.(interface{ stillFocused() bool }); ok && !focused.stillFocused() {
				return false
			}
			actual, err := field.editor.read()
			return err == nil && actual == expected && readRelayInput(field.editor) == input
		}
		r.deliverRelayText(&result, field.editor, expected, suffix, keep, guard, false)
		switch {
		case result.Delivered:
			result.Suffix = SuffixInserted
		case result.Delivery == DeliveryBlockedBeforeSend:
			result.Suffix = SuffixUnverified
		default:
			result.Suffix = SuffixDeliveryUnconfirmed
		}
	}
	return result
}
