// [INPUT] Frozen local and explicitly approved cloud terms.
// [OUTPUT] Encoding, budget, allocation and revocation assertions.
// [POS] Pure compiler regression tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func view(t *testing.T, entries ...Entry) *PressView {
	t.Helper()
	d := Document{Version: 1, Revision: 1, Enabled: true, Entries: entries}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	return publish(d, nil)[Global]
}

func TestLocalPrompt(t *testing.T) {
	d, err := ParseDocument([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	v := publish(d, nil)["project:demo"]
	if got := CompileLocalPrompt(v, 8, 128); got != "Clove Code\nNode.js\n林知远" {
		t.Fatal(got)
	}
	var entries []Entry
	for i := range 17 {
		key := fmt.Sprintf("t%02d", i)
		entries = append(entries, hint(key, key))
	}
	v = view(t, entries...)
	for _, n := range []int{0, 2, 8, 16} {
		if got := CompileLocalPrompt(v, n, 128); len(strings.Fields(got)) != n {
			t.Fatal(n, got)
		}
	}
	a := hint("a", "词典")
	a.Priority = 2
	disabled := hint("b", "Disabled")
	disabled.Enabled = false
	v = view(t, hint("c", "Beta"), a, disabled, hint("d", "D"))
	if CompileLocalPrompt(v, 8, 1) != "" || CompileLocalPrompt(v, 8, 6) != "词典" || CompileLocalPrompt(v, 8, 7) != "词典\nBeta" {
		t.Fatal("rune truncation or skipped prefix")
	}
	if CompileLocalPrompt(view(t, hint("a", strings.Repeat("词", 43))), 8, 128) != "" {
		t.Fatal("byte budget exceeded")
	}
}

func TestDoubleEncoding(t *testing.T) {
	v := view(t, hint("a", "Local"), hint("b", "A&B", DoubaoProvider), hint("c", "词", DoubaoProvider), hint("d", "Other", "test"))
	context := CompileDoubaoCorpusContext(v, 100)
	wire, err := json.Marshal(map[string]any{"corpus": map[string]string{"context": context}})
	if err != nil {
		t.Fatal(err)
	}
	var outer struct{ Corpus struct{ Context string } }
	var inner struct{ Hotwords []struct{ Word string } }
	if json.Unmarshal(wire, &outer) != nil || json.Unmarshal([]byte(outer.Corpus.Context), &inner) != nil || len(inner.Hotwords) != 2 || inner.Hotwords[0].Word != "A&B" || inner.Hotwords[1].Word != "词" {
		t.Fatal(string(wire))
	}
	if CompileDoubaoCorpusContext(v, 0) != "" || CompileDoubaoCorpusContext(view(t, hint("a", "None", "test")), 100) != "" {
		t.Fatal("empty corpus")
	}
	for _, n := range []int{99, 100, 101} {
		word := strings.Repeat("词", 20) + strings.Repeat("A", n-60-len(`{"hotwords":[{"word":""}]}`))
		v = view(t, hint("a", word, DoubaoProvider))
		got := CompileDoubaoCorpusContext(v, 101)
		if n <= 100 && len(got) != n || n > 100 && got != "" || CompileDoubaoCorpusContext(v, n-1) != "" {
			t.Fatal(n, len(got))
		}
	}
}

func TestHTTPBudget(t *testing.T) {
	v := view(t, hint("a", "Local"), hint("b", "词", "test"), hint("c", "Beta", "test"), hint("d", "Other", "other"))
	keys, prompt := CompileOpenAIKeywords(v, "test", 10)
	if !slices.Equal(keys, []string{"词", "Beta"}) || prompt != "词、Beta" {
		t.Fatal(keys, prompt)
	}
	for _, n := range []int{4095, 4096, 4097} {
		base := strings.Repeat("a", n-4)
		keys, prompt = CompileOpenAIFields(v, "test", base, 5000, false)
		want := base
		if n <= 4096 {
			want += " 词"
		}
		if keys != nil || prompt != want {
			t.Fatal(n, len(prompt))
		}
		base += "x"
		keys, prompt = CompileOpenAIFields(v, "test", base, 5000, true)
		if prompt != base || len(keys) != map[bool]int{true: 1}[n <= 4096] {
			t.Fatal(n, len(prompt), keys)
		}
	}
	for _, bad := range []string{"\xff", "x\n", "x\r", "x\u202e", strings.Repeat("x", 4097)} {
		if k, p := CompileOpenAIFields(v, "test", bad, 4096, true); k != nil || p != "" {
			t.Fatal("invalid base")
		}
	}
	for _, key := range []string{"", "unknown"} {
		if k, p := CompileOpenAIKeywords(v, key, 4096); k != nil || p != "" {
			t.Fatal("unapproved destination")
		}
	}
	full := strings.Repeat("a", 4096)
	if k, p := CompileOpenAIFields(v, "test", full, 4096, false); k != nil || p != full {
		t.Fatal("base changed")
	}
	var entries []Entry
	for i := range 9 {
		key := fmt.Sprintf("e%d", i)
		entries = append(entries, hint(key, key, "test"))
	}
	if k, _ := CompileOpenAIKeywords(view(t, entries...), "test", 4096); len(k) != 8 {
		t.Fatal(k)
	}
}

func TestRevocation(t *testing.T) {
	s := newStore(t)
	save(t, s, Document{Version: 1, Enabled: true, Entries: []Entry{hint("a", "Alpha", "test", "other"), hint("b", "Beta", "test")}})
	frozen := s.Freeze()
	want := func(expected string) {
		t.Helper()
		allowed := FilterCloudAllowed(frozen, s.Freeze(), "test")
		if _, p := CompileOpenAIKeywords(allowed, "test", 4096); p != expected {
			t.Fatalf("%q != %q", p, expected)
		}
		if _, p := CompileOpenAIKeywords(allowed, "other", 4096); p != "" {
			t.Fatal("expanded destination")
		}
	}
	want("Alpha、Beta")
	d := s.Snapshot()
	d.Entries[0].Cloud = []string{"other"}
	save(t, s, d)
	want("Beta")
	d = s.Snapshot()
	d.Entries[0].Cloud = []string{"test", "other"}
	save(t, s, d)
	want("Beta")
	d = s.Snapshot()
	d.Enabled = false
	save(t, s, d)
	want("")
	d = s.Snapshot()
	d.Enabled = true
	save(t, s, d)
	want("")
	if _, p := CompileOpenAIKeywords(frozen, "test", 4096); p != "Alpha、Beta" {
		t.Fatal("mutated original view")
	}
}

func TestEmptyFastPath(t *testing.T) {
	s := newStore(t)
	for _, d := range []Document{{Version: 1, Entries: []Entry{hint("a", "Alpha")}}, {Version: 1, Enabled: true}, {Version: 1, Enabled: true, Entries: []Entry{{ID: "a", Term: "Alpha", Scope: Global, Replace: None, Enabled: true}}}} {
		d.Revision = s.Snapshot().Revision
		save(t, s, d)
		if n := testing.AllocsPerRun(1000, func() {
			v := s.Freeze()
			k, p := CompileOpenAIKeywords(v, "test", 4096)
			if v != nil || k != nil || p != "" || CompileLocalPrompt(v, 8, 128) != "" || CompileDoubaoCorpusContext(v, 100) != "" || FilterCloudAllowed(v, v, "test") != nil {
				panic("nonempty")
			}
		}); n != 0 {
			t.Fatal(n)
		}
	}
}

func TestLocalContextBoundaries(t *testing.T) {
	ignored := hint("skip", "私有别名")
	ignored.Hint = false
	v := &PressView{entries: []Entry{ignored, hint("a", "两字"), hint("b", " A  B "), hint("c", "a b"), hint("d", "<|audio_pad|>"), hint("e", "尾")}}
	for _, tc := range []struct {
		terms, chars int
		want         string
	}{
		{0, 10, ""}, {4, 0, ""}, {1, 5, "两字"}, {4, 5, "两字"}, {2, 6, "两字\nA B"}, {4, 8, "两字\nA B\n尾"},
	} {
		if got := CompileLocalContext(v, tc.terms, tc.chars); got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
	doc, err := ParseDocument([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	if got := CompileLocalContext(publish(doc, nil)["project:demo"], 500, 8000); got != "Clove Code\nNode.js\n林知远" {
		t.Fatalf("scope or priority lost: %q", got)
	}
	doc.Enabled = false
	if got := CompileLocalContext(publish(doc, nil)["project:demo"], 500, 8000); got != "" {
		t.Fatal("disabled vocabulary leaked")
	}
}
