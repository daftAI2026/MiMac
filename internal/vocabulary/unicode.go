// [INPUT] Bounded UTF-8 literals.
// [OUTPUT] NFC check and case-insensitive collision keys.
// [POS] Unicode operations for schema validation, never transcript matching.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"sort"
	"strings"
	"sync"
	"unicode"
)

type pair struct{ a, b rune }
type normalization struct {
	class    map[rune]uint8
	parts    map[rune]pair
	composed map[pair]rune
}

var tables = sync.OnceValue(func() normalization {
	t := normalization{map[rune]uint8{}, map[rune]pair{}, map[pair]rune{}}
	for c, chars := range combiningClasses {
		for _, r := range chars {
			t.class[r] = c
		}
	}
	triples := []rune(canonicalTriples)
	for i := 0; i < len(triples); i += 3 {
		p := pair{triples[i+1], triples[i+2]}
		t.parts[triples[i]] = p
		t.composed[p] = triples[i]
	}
	return t
})

func (t normalization) decompose(out []rune, r rune) []rune {
	if p, ok := t.parts[r]; ok {
		return t.decompose(t.decompose(out, p.a), p.b)
	}
	out = append(out, r)
	if c := t.class[r]; c != 0 {
		for i := len(out) - 1; i > 0 && t.class[out[i-1]] > c; i-- {
			out[i], out[i-1] = out[i-1], r
		}
	}
	return out
}

func isNFC(s string) bool {
	var prev rune
	needsCheck := false
	for _, r := range s {
		if r >= 128 {
			i := sort.Search(len(nonCanonical), func(i int) bool { return nonCanonical[i][1] >= r })
			if i < len(nonCanonical) && nonCanonical[i][0] <= r {
				return false
			}
			// Modern Hangul L+V and LV+T must already be composed.
			if prev >= 0x1100 && prev <= 0x1112 && r >= 0x1161 && r <= 0x1175 ||
				prev >= 0xac00 && prev <= 0xd7a3 && (prev-0xac00)%28 == 0 && r >= 0x11a8 && r <= 0x11c2 {
				return false
			}
			needsCheck = needsCheck || unicode.IsMark(r) || tables().composed[pair{prev, r}] != 0
		}
		prev = r
	}
	if !needsCheck {
		return true
	}
	t := tables()
	var seq []rune
	for _, r := range s {
		seq = t.decompose(seq, r)
	}
	out := seq[:0]
	starter := -1
	var last uint8
	for _, r := range seq {
		c := t.class[r]
		if starter >= 0 && (last == 0 || last < c) {
			if x := t.composed[pair{out[starter], r}]; x != 0 {
				out[starter] = x
				continue
			}
		}
		if c == 0 {
			starter = len(out)
		}
		last = c
		out = append(out, r)
	}
	return string(out) == s
}

func fold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if expansion, ok := fullFolds[r]; ok {
			b.WriteString(fold(expansion))
			continue
		}
		// Choose the least rune in the simple-fold orbit, including final sigma.
		for next := unicode.SimpleFold(r); ; next = unicode.SimpleFold(r) {
			if next <= r {
				r = next
				break
			}
			r = next
		}
		b.WriteRune(r)
	}
	return b.String()
}
