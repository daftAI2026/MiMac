// [INPUT] Frozen, explicitly classified aliases and protected input.
// [OUTPUT] Leftmost longest whole-word restorations and raw-coordinate suggestions.
// [POS] Single-pass term matching with no recursive substitution.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type AliasMode string

const (
	AliasExact   AliasMode = "exact"
	AliasSuggest AliasMode = "suggest"
)

type Alias struct {
	Source, Target string
	Mode           AliasMode
}

// Suggestion refers to a half-open byte interval in RawText, even after edits.
type Suggestion struct {
	Start, End int
	Target     string
}

// AliasTable is an immutable byte trie. Its zero value has no rules.
type AliasTable struct{ root *node }

type node struct {
	children map[byte]*node
	entry    Alias
	conflict bool
}

var (
	sourceWords = regexp.MustCompile(`^[a-zA-Z]+(?: [a-zA-Z]+)*$`)
	targetWords = regexp.MustCompile(`^[a-zA-Z]+(?:[ .-][a-zA-Z]+)*$`)
	separators  = strings.NewReplacer(" ", "", ".", "", "-", "")
)

// FreezeAliases accepts literal, case-sensitive sources. Exact restoration
// may change case and separators only. Ambiguity consumes the match without editing.
func FreezeAliases(entries ...Alias) AliasTable {
	var table AliasTable
	for _, a := range entries {
		if !sourceWords.MatchString(a.Source) || strings.TrimSpace(a.Target) == "" || !utf8.ValidString(a.Target) {
			continue
		}
		switch a.Mode {
		case AliasExact:
			if !targetWords.MatchString(a.Target) || negation.MatchString(a.Target) ||
				!strings.EqualFold(separators.Replace(a.Source), separators.Replace(a.Target)) {
				continue
			}
		case AliasSuggest:
		default:
			continue
		}
		if table.root == nil {
			table.root = &node{}
		}
		n := table.root
		for i := 0; i < len(a.Source); i++ {
			if n.children == nil {
				n.children = make(map[byte]*node)
			}
			ch := a.Source[i]
			if n.children[ch] == nil {
				n.children[ch] = &node{}
			}
			n = n.children[ch]
		}
		if n.entry.Source != "" && n.entry != a {
			n.conflict = true
		}
		n.entry = a
	}
	return table
}

func wordPart(r rune) bool {
	return unicode.IsMark(r) || unicode.IsNumber(r) || unicode.IsLetter(r) && !unicode.Is(unicode.Han, r) ||
		r == '_' || r == '-' || r == '\'' || r == '’'
}

func (t AliasTable) longest(s string, start int, locked mask) *node {
	before, _ := utf8.DecodeLastRuneInString(s[:start])
	if wordPart(before) {
		return nil
	}
	var best *node
	n := t.root
	for i := start; i < len(s) && !locked[i]; i++ {
		n = n.children[s[i]]
		if n == nil {
			break
		}
		if n.entry.Source != "" {
			after, _ := utf8.DecodeRuneInString(s[i+1:])
			if !wordPart(after) {
				best = n
			}
		}
	}
	return best
}

func (t AliasTable) apply(s string, locked mask) (string, []Suggestion) {
	var b strings.Builder
	var suggestions []Suggestion
	last := 0
	for i := 0; i < len(s); {
		if locked[i] || t.root.children[s[i]] == nil {
			i++
			continue
		}
		n := t.longest(s, i, locked)
		if n == nil {
			i++
			continue
		}
		a := n.entry
		end := i + len(a.Source)
		if !n.conflict {
			switch a.Mode {
			case AliasExact:
				b.WriteString(s[last:i])
				b.WriteString(a.Target)
				last = end
			case AliasSuggest:
				suggestions = append(suggestions, Suggestion{Start: i, End: end, Target: a.Target})
			}
		}
		i = end
	}
	if last == 0 {
		return s, suggestions
	}
	b.WriteString(s[last:])
	return b.String(), suggestions
}
