// [INPUT] Untrusted JSON and plain-text imports.
// [OUTPUT] Approval, preview isolation and rejection checks.
// [POS] Proposal protocol tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const proposal = `{"version":1,"proposalId":"p-01","source":"agent","baseRevision":0,"scope":"global","add":[{"term":"Clove Code","aliases":["Cloud Code"]},{"term":"Google Cloud Code","aliases":[]}]}`

func TestReview(t *testing.T) {
	s := newStore(t)
	path := filepath.Join(t.TempDir(), "review.json")
	if err := os.WriteFile(path, []byte(proposal), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := s.StageProposalFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageProposalFile(path); err == nil {
		t.Fatal("accepted changed file")
	}
	if err = os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageProposalFile(path + ".link"); err == nil {
		t.Fatal("accepted symlink")
	}
	preview := p.PreviewDiff()
	if preview.BaseRevision != 0 || s.Snapshot().Revision != 0 || preview.Source != "agent" || len(preview.Added) != 2 {
		t.Fatal(preview)
	}
	preview.Added[0].Replace = Exact
	preview.Added[0].Aliases[0] = "Changed"
	preview.Added[0].Cloud = []string{"other"}
	if err = newStore(t).CommitProposal(p); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = s.CommitProposal(p); err != nil {
		t.Fatal(err)
	}
	if s.Freeze() != nil {
		t.Fatal("import enabled master switch")
	}
	d := s.Snapshot()
	a, b := d.Entries[0], d.Entries[1]
	if a.Aliases[0] != "Cloud Code" || a.Replace != Suggest || !a.Hint || len(a.Cloud) > 0 || b.Term != "Google Cloud Code" || b.Replace != None || a.ID == b.ID {
		t.Fatal(d)
	}
	if !errors.Is(s.CommitProposal(p), ErrConflict) {
		t.Fatal("replayed")
	}
	if _, err = s.StageProposal([]byte(proposal)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = s.StageProposal([]byte(strings.Replace(proposal, "ion\":0", "ion\":1", 1))); err == nil {
		t.Fatal("duplicate proposal")
	}
	if err = s.Undo(1); err != nil || len(s.Snapshot().Entries) != 0 || s.Snapshot().Revision != 2 {
		t.Fatal(err)
	}
}

func TestBadProposal(t *testing.T) {
	s := newStore(t)
	for _, extra := range []string{`"replace":"exact"`, `"cloud":["doubao"]`, `"cloud":[]`, `"priority":0`, `"hint":false`, `"protect":false`, `"enabled":false`, `"id":"x"`, `"aliases":[]`, `"path":"../file"`, `"regex":"a"`, `"script":"a"`} {
		t.Run(extra, func(t *testing.T) {
			if _, err := s.StageProposal([]byte(strings.Replace(proposal, `"term"`, extra+`,"term"`, 1))); err == nil {
				t.Fatal("policy injection")
			}
		})
	}
	for _, bad := range []string{"../name", `a\nb`, ".*", "a.+b", "a|b", "[a-z]+", "(abc)", "/expr/g", "#!/bin/sh", "<script>", "$(cmd)", "${x}", "a\x00", "a\xff", strings.Repeat("a", 65)} {
		if _, err := s.StageProposal([]byte(strings.Replace(proposal, "Cloud Code", bad, 1))); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, bad := range []string{
		strings.Replace(proposal, "global", "project:absent", 1),
		strings.Replace(proposal, `"source"`, `"Source"`, 1),
		strings.Replace(proposal, `"aliases":[]`, `"aliases":null`, 1),
		strings.Replace(proposal, `"baseRevision":0,`, "", 1),
		strings.Replace(proposal, `"add":`, `"delete":`, 1),
		strings.Replace(proposal, `"term":"Clove Code"`, `"replace":"exact"`, 1),
		strings.Repeat(" ", maxProposal) + proposal,
	} {
		if _, err := s.StageProposal([]byte(bad)); err == nil {
			t.Fatal("invalid proposal")
		}
	}
	if s.Snapshot().Revision != 0 {
		t.Fatal("rejection mutated active state")
	}
}

func TestTextImport(t *testing.T) {
	s := newStore(t)
	p, err := s.StageText([]byte(" # notes\r\n\n  Go \r\nGO\nC#\n林知远\n"), Global)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.PreviewDiff().Added) != 3 {
		t.Fatal(p.PreviewDiff())
	}
	if err = s.CommitProposal(p); err != nil {
		t.Fatal(err)
	}
	for _, e := range s.Snapshot().Entries {
		if e.Protect || !e.Enabled || !e.Hint || e.Replace != None || len(e.Cloud) > 0 || len(e.Aliases) > 0 {
			t.Fatal(e)
		}
	}
	next, err := s.StageText([]byte("go\nMiMac"), Global)
	if err != nil || len(next.PreviewDiff().Added) != 1 {
		t.Fatal(err)
	}
	save(t, s, s.Snapshot())
	if !errors.Is(s.CommitProposal(next), ErrConflict) {
		t.Fatal("accepted stale preview")
	}
	for _, bad := range []string{"# only comments", "x\ry", "x\ty", "a\u2028b", "x\xff", "\ufefftext", "foo\n../bad", strings.Repeat("a", maxProposal+1)} {
		if _, err := s.StageText([]byte(bad), Global); err == nil {
			t.Fatal("invalid text")
		}
	}
}

func TestProjectImportConflicts(t *testing.T) {
	s := newStore(t)
	save(t, s, Document{Version: 1, Projects: []Project{{"demo", "Demo"}}, Entries: []Entry{hint("a", "Google Cloud Code")}})
	data := strings.NewReplacer(`"baseRevision":0`, `"baseRevision":1`, `"global"`, `"project:demo"`).Replace(proposal)
	if _, err := s.StageProposal([]byte(data)); err == nil {
		t.Fatal("import shadows global term")
	}
	p, err := s.StageProposal([]byte(strings.Replace(data, "Google Cloud Code", "Gamma", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CommitProposal(p); err != nil {
		t.Fatal(err)
	}
	if s.Snapshot().Entries[1].Scope != "project:demo" {
		t.Fatal("wrong scope")
	}
}

func TestImportLimits(t *testing.T) {
	s := newStore(t)
	var lines []string
	for i := range 129 {
		lines = append(lines, "字"+string(rune(0x4e00+i)))
	}
	if _, err := s.StageText([]byte(strings.Join(lines, "\n")), Global); err == nil {
		t.Fatal("too many additions")
	}
	if _, err := s.StageText([]byte(strings.Join(lines[:128], "\n")), Global); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StageProposal([]byte(proposal + strings.Repeat(" ", maxProposal-len(proposal)))); err != nil {
		t.Fatal(err)
	}
}
