// [INPUT] UTF-8 text and frozen literal terms.
// [OUTPUT] Union of byte ranges closed to edits.
// [POS] Shared protection for rule matching, spacing and final review.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Terms owns its snapshot. Zero value means no user-specified literals.
type Terms struct{ literals []string }

func FreezeTerms(terms ...string) Terms {
	return Terms{literals: slices.Clone(terms)}
}

// One flag per byte. Independent recognizers may overlap, including
// a protected literal straddling the edge of an email or a span of code.
type mask []bool

func (m mask) lock(start, end int) {
	for i := start; i < end; i++ {
		m[i] = true
	}
}

func (m mask) touches(start, end int) bool {
	return slices.Contains(m[start:end], true)
}

var negation = regexp.MustCompile(`(?i)\b(?:no|not|never|cannot|neither|nor|without|nothing|nobody|nowhere|[a-z]+n['’]t)\b|不要|不能|不是`)

var protectedPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|www\.)[^\s<>"，。！？；、]+`),
	regexp.MustCompile("[a-zA-Z0-9.!#$%&'*+/=?^_{|}~-]+@[a-zA-Z0-9.-]+"),
	// Keep spaces inside quoted paths.
	regexp.MustCompile(`"[^"\r\n]*[/\\][^"\r\n]*"|'[^'\r\n]*[/\\][^'\r\n]*'`),
	// Absolute, relative, home, drive and network paths, including non-ASCII components.
	regexp.MustCompile(`(?:[A-Za-z]:|[\w.~+-]*)[/\\][^\s<>"，。！？；、]*`),
	regexp.MustCompile(`[\w-]*_[\w-]*|[\w-]+(?:\.[\w-]+)+`),
	regexp.MustCompile(`\b[A-Za-z]*0[0-9]+[A-Za-z0-9]*|[vV][0-9]+(?:\.[0-9]+)*`),
	negation,
}

func protect(s string, terms Terms) mask {
	m := make(mask, len(s))
	// Match the opening run length, so a single tick cannot end a fenced block.
	for pos := 0; pos < len(s); {
		off := strings.IndexByte(s[pos:], '\x60')
		if off < 0 {
			break
		}
		start := pos + off
		pos = start + 1
		for pos < len(s) && s[pos] == '\x60' {
			pos++
		}
		delimiter := s[start:pos]
		end := strings.Index(s[pos:], delimiter)
		if end < 0 {
			m.lock(0, len(s))
			return m
		}
		pos += end + len(delimiter)
		m.lock(start, pos)
	}
	for _, pattern := range protectedPatterns {
		for _, pair := range pattern.FindAllStringIndex(s, -1) {
			m.lock(pair[0], pair[1])
		}
	}
	for _, term := range terms.literals {
		if term == "" || !utf8.ValidString(term) {
			continue
		}
		for i := 0; i < len(s); {
			offset := strings.Index(s[i:], term)
			if offset < 0 {
				break
			}
			start := i + offset
			m.lock(start, start+len(term))
			i = start + 1 // Keep overlapping occurrences.
		}
	}
	return m
}
