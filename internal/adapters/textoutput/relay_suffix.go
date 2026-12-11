package textoutput

import (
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
			return r.settleSuffix(field, fallback, write, keep), true
		}
	}
	return DictationRelayResult{}, false
}

func (r *relayTarget) settleSuffix(field *relayField, full string, write, keep bool) DictationRelayResult {
	result := DictationRelayResult{Text: full, Delivery: DeliveryBlockedBeforeSend, Diagnostic: r.diagnostic}
	if !write {
		result.Suffix = SuffixIneligible
		return result
	}
	expected := field.current
	input := field.lastInput
	if len(r.fields) != 1 || r.focus != field || r.incomplete || r.gap != nil ||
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
		deliverRelayText(&result, field.editor, expected, suffix, keep, guard, false)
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
