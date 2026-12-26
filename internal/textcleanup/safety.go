// [INPUT] Untrusted deletion offsets and original frozen request.
// [OUTPUT] Validated rendering or whole-utterance veto.
// [POS] Closed deletion grammar and independent high-risk sentence guard.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"regexp"
	"strings"
)

// Only complete, space-delimited filler tokens are enabled. Consume exactly
// one adjacent separator and never trust adapter-provided replacement text.
func render(s string, labels []Deletion) (string, bool) {
	if len(labels) > 2 || 3*len(labels) > len(strings.Fields(s)) {
		return "", false
	}
	var b strings.Builder
	last := 0
	for _, d := range labels {
		start, end := d.Start, d.End
		if start < last || end <= start || end > len(s) {
			return "", false
		}
		if start > 0 && s[start-1] != ' ' || end < len(s) && s[end] != ' ' {
			return "", false
		}
		switch strings.ToLower(s[start:end]) {
		case "um", "uh":
		default:
			return "", false
		}
		if end < len(s) {
			end++
		} else if start > last {
			start--
		} else {
			return "", false
		}
		b.WriteString(s[last:start])
		last = end
	}
	b.WriteString(s[last:])
	return b.String(), true
}

var numberWord = regexp.MustCompile(`(?i)\b(?:zero|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|(?:thir|four|fif|six|seven|eigh|nine)teen|(?:twen|thir|for|fif|six|seven|eigh|nine)ty|hundred|thousand|million|billion)\b|\p{N}`)

// Independently veto all deletions in high-risk utterances. This is stronger
// than checking substring presence, which can miss duplicate or moved atoms.
func safeDeletion(r Request, base Result, candidate string) bool {
	if strings.TrimSpace(candidate) == "" || base.Changed || len(base.Suggestions) != 0 {
		return false
	}
	for _, s := range []string{r.RawText, candidate} {
		if cjk.MatchString(s) || numberWord.MatchString(s) || protect(s, r.ProtectedTerms).touches(0, len(s)) {
			return false
		}
	}
	// Deleting a filler must not expose a new exact alias or spelling.
	r.RawText = candidate
	check := Process(r)
	return !check.Changed && check.Status != StatusVetoFallback && len(check.Suggestions) == 0
}
