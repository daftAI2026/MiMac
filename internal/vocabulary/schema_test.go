// [INPUT] v1 examples, malformed documents and Unicode collisions.
// [OUTPUT] Wire and policy regression checks.
// [POS] Vocabulary schema tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"strings"
	"testing"
)

const example = `{
 "version":1,"revision":12,"enabled":true,"activeProject":"demo",
 "projects":[{"id":"demo","name":"演示项目"}],
 "entries":[
 {"id":"agent","scope":"project:demo","term":"Clove Code","aliases":["Cloud Code"],"hint":true,"replace":"suggest","protect":false,"cloud":[],"priority":8},
 {"id":"runtime","scope":"project:demo","term":"Node.js","aliases":["node js"],"hint":true,"replace":"exact","protect":false,"cloud":[],"priority":5},
 {"id":"person","scope":"global","term":"林知远","aliases":[],"hint":true,"replace":"off","protect":false,"cloud":[],"priority":3},
 {"id":"brand","scope":"global","term":"MyGo","aliases":[],"hint":false,"replace":"off","protect":true,"cloud":[],"priority":0}
 ]}`

func TestV1(t *testing.T) {
	d, err := ParseDocument([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	if d.Revision != 12 || !d.Entries[0].Enabled || d.Entries[2].Replace != None || !d.Entries[3].Protect {
		t.Fatal(d)
	}
	for _, tt := range []struct{ name, from, to string }{
		{"unknown", `"version":1`, `"version":1,"extra":0`},
		{"case", `"revision"`, `"Revision"`},
		{"duplicate", `"version":1`, `"version":1,"vers\u0069on":1`},
		{"missing", `"priority":8`, ``},
		{"missingTop", `"enabled":true,`, ``},
		{"version", `"version":1`, `"version":2`},
		{"zero", `"revision":12`, `"revision":0`},
		{"overflow", "12", "9007199254740992"},
		{"decimal", "12", "12.0"},
		{"exponent", "12", "12e0"},
		{"null", `"hint":true`, `"hint":null`},
		{"nullList", `"cloud":[]`, `"cloud":null`},
		{"active", "demo", "missing"},
		{"scope", "project:demo", "../demo"},
		{"dangling", "project:demo", "project:other"},
		{"duplicateID", `"runtime"`, `"agent"`},
		{"protect", `"protect":false`, `"protect":true`},
		{"unsafeExact", "suggest", "exact"},
		{"noAliases", `["Cloud Code"]`, `[]`},
		{"unexpectedAliases", `"suggest"`, `"none"`},
		{"mode", "suggest", "auto"},
		{"self", "Cloud Code", "CLOVE CODE"},
		{"chain", "Cloud Code", "NODE.JS"},
		{"aliasConflict", "Cloud Code", "Node JS"},
		{"protected", "Cloud Code", "MyGo"},
		{"duplicateAlias", `"Cloud Code"`, `"Cloud Code","CLOUD CODE"`},
		{"control", "Cloud Code", `A\nB`},
		{"surrogate", "Cloud Code", `A\ud800B`},
		{"badUTF8", "Cloud Code", "A\xffB"},
		{"bidi", "Cloud Code", "A\u202eB"},
		{"format", "Cloud Code", "A\u200bB"},
		{"long", "Cloud Code", strings.Repeat("a", 65)},
		{"longBytes", "Cloud Code", strings.Repeat("𠀀", 49)},
		{"wildcard", `"cloud":[]`, `"cloud":["*"]`},
		{"duplicateDest", `"cloud":[]`, `"cloud":["test","test"]`},
		{"priority", "8", "10"},
		{"negative", "8", "-1"},
		{"badSpaces", "Cloud Code", "a  b"},
		{"NFC", "Cloud Code", "Cafe\u0301"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := strings.Replace(example, tt.from, tt.to, 1)
			if input == example {
				t.Fatal("unchanged fixture")
			}
			if _, err := ParseDocument([]byte(input)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for _, bad := range []string{example + "{}", "\ufeff" + example, strings.Repeat(" ", maxDocument) + example, strings.Repeat("[", 9) + example + strings.Repeat("]", 9)} {
		if _, err := ParseDocument([]byte(bad)); err == nil {
			t.Fatal("accepted invalid envelope")
		}
	}
}

func TestUnicode(t *testing.T) {
	for _, s := range []string{"Café", "C++", "C#", "A&B", "한글", "हिन्दी", "東京", "q\u0301"} {
		if !literal(s) {
			t.Errorf("rejected %q", s)
		}
	}
	for _, s := range []string{"Ａ\u034f", "a\u0301", "a\u0315\u0300", "\u1100\u1161", "\u212a", "e\ufe0f", "..", "123"} {
		if literal(s) {
			t.Errorf("accepted %q", s)
		}
	}
	for _, pair := range [][2]string{{"ﬂag", "Flag"}, {"Straße", "STRASSE"}, {"İ", "i\u0307"}, {"Σ", "ς"}, {"ſ", "s"}} {
		if fold(pair[0]) != fold(pair[1]) {
			t.Errorf("missed equivalence %q", pair)
		}
	}
}

func TestScopePolicy(t *testing.T) {
	d, _ := ParseDocument([]byte(example))
	local := d.Entries[2]
	local.ID = "local"
	local.Scope = "project:demo"
	local.Priority = 0
	d.Entries = append(d.Entries, local)
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if v := publish(d, nil)[local.Scope]; len(v.entries) != 4 || v.entries[2].ID != "local" {
		t.Fatal(v)
	}
	d.Entries[4].Cloud = []string{"test"}
	if d.Validate() == nil {
		t.Fatal("union of permissions")
	}
	d.Entries[4].Term = "林知遠"
	d.Entries[4].Hint = false
	if d.Validate() == nil {
		t.Fatal("cloud without hint")
	}
	d.Entries[4].Cloud = nil
	d.Entries[4].Aliases = []string{"林知远"}
	d.Entries[4].Replace = Suggest
	if d.Validate() == nil {
		t.Fatal("alias collides with global term")
	}
	d.Entries[4].Aliases = []string{"Cloud Code"}
	if d.Validate() == nil {
		t.Fatal("ambiguous alias")
	}
	d.Projects = append(d.Projects, Project{"other", "Other"})
	d.Entries[4].Scope = "project:other"
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
}

func FuzzDocument(f *testing.F) {
	f.Add([]byte(example))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := ParseDocument(b); err == nil && d.Validate() != nil {
			t.Fatal("invalid document")
		}
	})
}

func TestDocumentLimits(t *testing.T) {
	for _, tt := range []struct {
		name  string
		apply func(*Document)
	}{
		{"maxRevision", func(d *Document) { d.Revision = MaxRevision + 1 }},
		{"projects", func(d *Document) { d.Projects = make([]Project, 65) }},
		{"entries", func(d *Document) { d.Entries = make([]Entry, 2049) }},
		{"duplicateProject", func(d *Document) { d.Projects = append(d.Projects, d.Projects[0]) }},
		{"aliases", func(d *Document) {
			d.Entries[0].Aliases = []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg", "hh", "ii"}
		}},
		{"cloud", func(d *Document) { d.Entries[0].Cloud = []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg", "hh", "ii"} }},
		{"id", func(d *Document) { d.Entries[0].ID = strings.Repeat("a", 49) }},
		{"reverseConflict", func(d *Document) { d.Entries[2].Term = "node js" }},
		{"inactiveConflict", func(d *Document) { d.ActiveProject = nil; d.Entries[2].Term = "Node.js" }},
		{"unsafeAlias", func(d *Document) { d.Entries[1].Aliases = []string{"NodeJS"} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, err := ParseDocument([]byte(example))
			if err != nil {
				t.Fatal(err)
			}
			tt.apply(&d)
			if d.Validate() == nil {
				t.Fatal("invalid policy")
			}
		})
	}
}

func TestCanonicalTables(t *testing.T) {
	for r, p := range tables().parts {
		if !isNFC(string(r)) || isNFC(string([]rune{p.a, p.b})) {
			t.Fatalf("composition U+%04X", r)
		}
	}
	if isNFC("Å\u0323x") {
		t.Fatal("missed combining mark reordering")
	}
}
