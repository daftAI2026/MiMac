// Package hanfold provides a platform-backed Traditional to Simplified Chinese
// conversion for text normalization.
package hanfold

import "unicode/utf8"

// Simplified converts Traditional Chinese characters in s to their Simplified
// Chinese forms when the platform supports it. Unsupported platforms and any
// failed or unsafe conversion return s unchanged.
func Simplified(s string) string {
	return simplified(s)
}

func sameLineBreaks(before, after string) bool {
	for len(before) > 0 && len(after) > 0 {
		beforeRune, beforeSize := utf8.DecodeRuneInString(before)
		afterRune, afterSize := utf8.DecodeRuneInString(after)
		if beforeRune != afterRune && (isLineBreak(beforeRune) || isLineBreak(afterRune)) {
			return false
		}
		before = before[beforeSize:]
		after = after[afterSize:]
	}
	return len(before) == 0 && len(after) == 0
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\u0085', '\u2028', '\u2029':
		return true
	default:
		return false
	}
}
