package textoutput

import (
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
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
	if !utf8.ValidString(committedPrefix) || !utf8.ValidString(fullTranscript) {
		return "", SuffixNoAlignment
	}
	core := strings.TrimRightFunc(committedPrefix, suffixSeparator)
	if core == "" || !strings.HasPrefix(fullTranscript, core) {
		return "", SuffixNoAlignment
	}
	remainder := fullTranscript[len(core):]
	if strings.TrimRightFunc(remainder, suffixSeparator) == "" {
		return "", SuffixAlreadyComplete
	}
	// Require an exact prefix and a single occurrence of its trailing
	// anchor. Advance by one rune so overlapping repeated phrases count.
	tail := []rune(core)
	anchor := string(tail[max(0, len(tail)-6):])
	letters := 0
	for _, r := range anchor {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			letters++
		}
	}
	if letters < 2 {
		return "", SuffixAmbiguous
	}
	_, width := utf8.DecodeRuneInString(anchor)
	first := strings.Index(fullTranscript, anchor)
	if first != len(core)-len(anchor) || strings.Contains(fullTranscript[first+width:], anchor) {
		return "", SuffixAmbiguous
	}
	if core != committedPrefix {
		afterSeparator := strings.TrimLeftFunc(remainder, suffixSeparator)
		if afterSeparator == remainder {
			// Insertion cannot remove provisional punctuation or spacing
			// already committed inside a word or phrase.
			return "", SuffixNoAlignment
		}
		remainder = afterSeparator
	}
	next, _ := utf8.DecodeRuneInString(remainder)
	if unicode.IsMark(next) || next == '\u200d' || validateText(remainder) != nil {
		return "", SuffixNoAlignment
	}
	return remainder, SuffixReady
}

func suffixSeparator(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("，。．！？；：、,.!?;:…", r)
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
