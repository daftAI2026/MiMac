// [INPUT] Frozen transcript, per-press policy and dictionaries.
// [OUTPUT] Candidate text, status, applied rules and advisory matches.
// [POS] Value-only rule entry point and fixed-point check.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
// Package textcleanup computes a candidate transcript. It has no delivery authority.
package textcleanup

import (
	"strings"
	"unicode/utf8"
)

// Request is a per-utterance value. Frozen tables can be shared by concurrent callers.
type Request struct {
	RawText        string
	Language       string
	Policy         Policy
	ExactAliases   AliasTable
	ProtectedTerms Terms
}

// Policy enables configured aliases with the master switch. Other rules are opt-in.
type Policy struct {
	Enabled       bool
	MixedSpacing  bool
	Filenames     bool
	EnglishTagger bool
}

type Status string

const (
	StatusUnchanged       Status = "unchanged"
	StatusCleaned         Status = "cleaned"
	StatusBypassed        Status = "bypassed"
	StatusTimeoutFallback Status = "timeout_fallback"
	StatusVetoFallback    Status = "veto_fallback"
	StatusErrorFallback   Status = "error_fallback"
)

// Result belongs to the caller. Only accepted changes are listed in AppliedSteps.
type Result struct {
	Text           string
	Changed        bool
	Status         Status
	AppliedSteps   []string
	FallbackReason string
	Suggestions    []Suggestion
}

const maxBytes = 16 << 10

func (r Request) raw(status Status, reason string) Result {
	return Result{Text: r.RawText, Status: status, FallbackReason: reason}
}

func (r Request) rulesEnabled() bool {
	return r.Policy.MixedSpacing || r.Policy.Filenames || r.ExactAliases.root != nil
}

func (r Request) eligible() bool {
	return r.Policy.Enabled && len(r.RawText) <= maxBytes && utf8.ValidString(r.RawText) && strings.TrimSpace(r.RawText) != ""
}

// Process runs only deterministic rules. Use ProcessWithPlugin for the optional tagger.
func Process(r Request) Result {
	if !r.rulesEnabled() || !r.eligible() {
		return r.raw(StatusBypassed, "")
	}
	first := r.pass()
	if first.Changed {
		// Check a fixed point once. Never chase an alias chain or publish second-pass edits.
		next := r
		next.RawText = first.Text
		if len(first.Text) > maxBytes || len(first.Text) > 2*len(r.RawText) || next.pass().Text != first.Text {
			return r.raw(StatusVetoFallback, "unstable_or_oversize")
		}
	}
	return first
}

func (r Request) pass() Result {
	out := r.raw(StatusUnchanged, "")
	locks := protect(r.RawText, r.ProtectedTerms)
	if r.Policy.Filenames {
		if name, ok := filename(r.RawText, locks); ok {
			return Result{Text: name, Changed: true, Status: StatusCleaned, AppliedSteps: []string{"filename"}}
		}
	}
	if r.ExactAliases.root != nil {
		out.Text, out.Suggestions = r.ExactAliases.apply(r.RawText, locks)
		if out.Text != r.RawText {
			out.AppliedSteps = append(out.AppliedSteps, "alias")
			if r.Policy.MixedSpacing {
				locks = protect(out.Text, r.ProtectedTerms)
			}
		}
	}
	if r.Policy.MixedSpacing {
		if spaced := spaceMixed(out.Text, locks); spaced != out.Text {
			out.Text = spaced
			out.AppliedSteps = append(out.AppliedSteps, "spacing")
		}
	}
	if out.Text != r.RawText {
		out.Changed = true
		out.Status = StatusCleaned
	}
	return out
}
