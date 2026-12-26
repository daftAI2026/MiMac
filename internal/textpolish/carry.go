// [INPUT]: An append-only confirmed transcription snapshot.
// [OUTPUT]: The byte-exact prefix ending at the last apparent sentence boundary.
// [POS]: Stateless carry boundary for continuous dictation.
// [PROTOCOL]: Pure helper; callers retain ownership of revised snapshots.

package textpolish

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const carryPrefixMaxRunes = 400

type carryRune struct {
	r   rune
	end int
}

// CompletePrefix returns the prefix of confirmed that ends at its last
// apparent sentence boundary. It holds a shorter unfinished tail for the next
// dictation piece, but releases the whole string once that tail exceeds 400
// runes. The result is always a byte-for-byte prefix of confirmed.
//
// This is a stateless punctuation heuristic. If recognition revises an earlier
// byte, callers must keep their own previous-prefix policy; a pure function
// cannot make revised snapshots monotonic.
func CompletePrefix(confirmed string) string {
	units := make([]carryRune, 0, utf8.RuneCountInString(confirmed))
	for offset := 0; offset < len(confirmed); {
		r, size := utf8.DecodeRuneInString(confirmed[offset:])
		offset += size
		units = append(units, carryRune{r: r, end: offset})
	}
	if len(units) == 0 {
		return ""
	}

	urlPart := carryURLParts(units)
	lastBoundary := 0
	for i := 0; i < len(units); i++ {
		if urlPart[i] {
			continue
		}
		if isCarrySentenceMark(units[i].r) {
			end := i + 1
			for end < len(units) && !urlPart[end] && isCarrySentenceMark(units[end].r) {
				end++
			}
			for end < len(units) && isCarryCloser(units[end].r) {
				end++
			}
			lastBoundary = units[end-1].end
			i = end - 1
			continue
		}
		if units[i].r == '.' && isCarryPeriodBoundary(units, i, urlPart) {
			end := i + 1
			for end < len(units) && isCarryCloser(units[end].r) {
				end++
			}
			lastBoundary = units[end-1].end
			i = end - 1
		}
	}

	if utf8.RuneCountInString(confirmed[lastBoundary:]) > carryPrefixMaxRunes {
		return confirmed
	}
	return confirmed[:lastBoundary]
}

func isCarrySentenceMark(r rune) bool {
	switch r {
	case '。', '！', '？', '!', '?':
		return true
	default:
		return false
	}
}

func isCarryCloser(r rune) bool {
	switch r {
	case '"', '\'', '’', '”', '」', '』', '）', ')', ']', '】', '〕', '〉', '》', '〗', '〙', '〛', '»', '›', '}':
		return true
	default:
		return false
	}
}

func isCarryPeriodBoundary(units []carryRune, at int, urlPart []bool) bool {
	if urlPart[at] || at > 0 && units[at-1].r == '.' || at+1 < len(units) && units[at+1].r == '.' {
		return false
	}
	if at > 0 && at+1 < len(units) && unicode.IsDigit(units[at-1].r) && unicode.IsDigit(units[at+1].r) {
		return false
	}

	// A bare dot is only a boundary when it ends a token. This keeps dotted
	// names and URL hosts intact even when they have no URL scheme.
	end := at + 1
	for end < len(units) && isCarryCloser(units[end].r) {
		end++
	}
	if end == len(units) {
		// A final ASCII dot can still become part of a decimal, version, or
		// host when the next recognition snapshot extends this token.
		return end > at+1
	}
	if unicode.IsSpace(units[end].r) || end > at+1 {
		return true
	}
	return isCarryCJKLetter(units[end].r)
}

func isCarryCJKLetter(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func carryURLParts(units []carryRune) []bool {
	protected := make([]bool, len(units))
	for i := 0; i < len(units); i++ {
		if !isCarryURLStart(units, i) || !isCarryURLStartBoundary(units, i) {
			continue
		}
		end := carryURLTokenEnd(units, i)
		if end <= i {
			continue
		}
		trimmed := trimCarryURLTail(units, i, end, end < len(units))
		if hasCarryURLPrefix(units, i, "http://") || hasCarryURLPrefix(units, i, "https://") || hasCarryURLPrefix(units, i, "ftp://") || hasCarryURLPrefix(units, i, "www.") || isCarryBareDomain(units, i, trimmed) {
			for j := i; j < trimmed; j++ {
				protected[j] = true
			}
			i = trimmed - 1
		}
	}
	return protected
}

func isCarryURLStart(units []carryRune, at int) bool {
	return hasCarryURLPrefix(units, at, "http://") || hasCarryURLPrefix(units, at, "https://") || hasCarryURLPrefix(units, at, "ftp://") || hasCarryURLPrefix(units, at, "www.") || isCarryBareDomainStart(units, at)
}

func isCarryURLStartBoundary(units []carryRune, at int) bool {
	if at == 0 {
		return true
	}
	prev := units[at-1].r
	return unicode.IsSpace(prev) || strings.ContainsRune("([{<\"'“‘「『（【〈《=：:，,；;", prev)
}

func hasCarryURLPrefix(units []carryRune, at int, prefix string) bool {
	for offset, want := range prefix {
		index := at + offset
		if index >= len(units) || units[index].r > unicode.MaxASCII || lowerCarryASCII(units[index].r) != want {
			return false
		}
	}
	return true
}

func lowerCarryASCII(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func carryURLTokenEnd(units []carryRune, start int) int {
	end := start
	for end < len(units) {
		r := units[end].r
		if unicode.IsSpace(r) || isCarryURLCloser(r) || isCarryURLCJKPunctuation(r) {
			break
		}
		end++
	}
	return end
}

func isCarryURLCloser(r rune) bool {
	return isCarryCloser(r) || r == '<' || r == '>' || r == '`' || r == '“' || r == '‘' || r == '（' || r == '【' || r == '〈' || r == '《'
}

func isCarryURLCJKPunctuation(r rune) bool {
	switch r {
	case '。', '！', '？', '；', '，', '：':
		return true
	default:
		return false
	}
}

func trimCarryURLTail(units []carryRune, start, end int, hasFollowingDelimiter bool) int {
	for end > start {
		switch units[end-1].r {
		case '.', ',', ';', ':':
			end--
		case '!', '?':
			if !hasFollowingDelimiter {
				return end
			}
			end--
		default:
			return end
		}
	}
	return end
}

func isCarryBareDomainStart(units []carryRune, at int) bool {
	if at >= len(units) || !isCarryASCIIHostRune(units[at].r) {
		return false
	}
	return at == 0 || !isCarryASCIIHostRune(units[at-1].r)
}

func isCarryASCIIHostRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.'
}

func isCarryBareDomain(units []carryRune, start, end int) bool {
	if start >= end {
		return false
	}
	hostEnd := start
	for hostEnd < end && units[hostEnd].r != '/' && units[hostEnd].r != '?' && units[hostEnd].r != '#' {
		hostEnd++
	}
	if hostEnd == start {
		return false
	}
	host := make([]byte, 0, hostEnd-start)
	for _, unit := range units[start:hostEnd] {
		if unit.r > unicode.MaxASCII {
			return false
		}
		host = append(host, byte(unit.r))
	}
	name := string(host)
	if at := strings.LastIndexByte(name, '@'); at >= 0 {
		name = name[at+1:]
	}
	if colon := strings.LastIndexByte(name, ':'); colon >= 0 && colon+1 < len(name) && isCarryASCIIDigits(name[colon+1:]) {
		name = name[:colon]
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 || len(labels[len(labels)-1]) < 2 || !isCarryASCIILetters(labels[len(labels)-1]) {
		return false
	}
	for _, label := range labels {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-') {
				return false
			}
		}
	}
	return true
}

func isCarryASCIILetters(text string) bool {
	if text == "" {
		return false
	}
	for _, char := range text {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z') {
			return false
		}
	}
	return true
}

func isCarryASCIIDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, char := range text {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}
