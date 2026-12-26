// [INPUT] Candidate text and byte protection mask.
// [OUTPUT] Original bytes plus single ASCII spaces at eligible boundaries.
// [POS] Opt-in mixed-script spacing.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"strings"
	"unicode"
)

func latinOrDigit(r rune) bool {
	return unicode.Is(unicode.Latin, r) || r >= '0' && r <= '9'
}

func spaceMixed(s string, locked mask) string {
	var b strings.Builder
	var prev rune
	last := 0
	for i, r := range s {
		if i > 0 && !locked[i-1] && !locked[i] &&
			(unicode.Is(unicode.Han, prev) && latinOrDigit(r) || latinOrDigit(prev) && unicode.Is(unicode.Han, r)) {
			b.WriteString(s[last:i])
			b.WriteByte(' ')
			last = i
		}
		prev = r
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}
