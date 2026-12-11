package dictation

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type SuffixAlignment string

const (
	SuffixReady           SuffixAlignment = "ready"
	SuffixAlreadyComplete SuffixAlignment = "already_complete"
	SuffixNoAlignment     SuffixAlignment = "no_alignment"
	SuffixAmbiguous       SuffixAlignment = "ambiguous_anchor"
)

// AlignSuffix requires exact prefix evidence and a unique trailing anchor.
func AlignSuffix(committedPrefix, fullTranscript string) (string, SuffixAlignment) {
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
	if unicode.IsMark(next) || next == '\u200d' {
		return "", SuffixNoAlignment
	}
	return remainder, SuffixReady
}

func suffixSeparator(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("，。．！？；：、,.!?;:…", r)
}
