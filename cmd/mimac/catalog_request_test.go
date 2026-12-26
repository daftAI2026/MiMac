// [INPUT] Synthetic editor events and held main-thread callbacks.
// [OUTPUT] Deterministic generation, draft preservation and refresh regressions.
// [POS] Cloud model row and local credential inventory tests.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCatalogRequestGenerations(t *testing.T) {
	dir := t.TempDir()
	a, err := (cloudSpeechSettings{}).selection(dir, openAIProvider)
	if err != nil {
		t.Fatal(err)
	}
	b, err := (cloudSpeechSettings{}).selection(dir, customProvider)
	if err != nil {
		t.Fatal(err)
	}
	b.batch.BaseURL = a.batch.BaseURL
	b.batch.Model = "second"
	s := &shell{}
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	open := func() *openAISpeechSettingsDraft {
		d := &openAISpeechSettingsDraft{path: path, editInstance: s.nextCatalogEdit(), original: a, editing: a, key: "test-key", customModel: true}
		d.editing.batch.Model = "manual"
		s.openAISpeechDraft = d
		return d
	}
	d := open()
	// Capture completed work before editing, then deliver in arbitrary order.
	// No cancellation outcome can mask a missing generation check.
	request := func(result error) func() {
		t.Helper()
		ready := make(chan func(), 1)
		s.startCloudSpeechProbe(d, func(context.Context, cloudSpeechSelection, string) error { return result }, func(done func()) { ready <- done })
		if d.probe == nil {
			t.Fatalf("probe not started: %q", d.probeStatus)
		}
		return <-ready
	}
	change := func(edit func()) {
		before, key, custom := d.editing, d.key, d.customModel
		edit()
		d.catalogEdited(before, key != d.key, custom != d.customModel)
	}
	fail := errors.New("synthetic failure")
	first := request(nil)
	firstToken := d.probe.token
	change(func() { d.switchCatalogProvider(b) })
	if d.editing.batch.Model != "second" || d.customModel || d.key != "" {
		t.Fatal("provider inherited draft or secret")
	}
	second := request(fail)
	change(func() { d.switchCatalogProvider(a) })
	if d.editing.batch.Model != "manual" || !d.customModel || d.key != "" {
		t.Fatal("manual draft lost")
	}
	third := request(nil)
	active := d.probe
	if active.token == firstToken {
		t.Fatal("reused first generation")
	}
	for _, late := range []func(){first, second, first} {
		late()
		if d.probe != active || d.probeStatus != "" || d.probeFailed || d.editing.batch.Model != "manual" || !d.customModel {
			t.Fatal("stale result changed new edit")
		}
	}
	third()
	if d.probe != nil || d.probeStatus == "" || d.probeFailed {
		t.Fatal("current success not published")
	}
	d.probeStatus = "consumed"
	third()
	second()
	if d.probeStatus != "consumed" {
		t.Fatal("callback consumed twice")
	}
	previous := request(fail)
	old := d.probe.token
	change(func() { d.editing.batch.BaseURL += "/other" })
	change(func() { d.editing.batch.BaseURL = a.batch.BaseURL })
	changed := request(nil)
	if old.endpoint != d.probe.token.endpoint || old.requestSeq == d.probe.token.requestSeq {
		t.Fatal("endpoint round trip reused token")
	}
	old = d.probe.token
	change(func() { d.key = "temporary" })
	change(func() { d.key = "" })
	keyed := request(fail)
	if old.credentialGen == d.probe.token.credentialGen {
		t.Fatal("credential round trip reused generation")
	}
	change(func() { d.editing.batch.Model = "manual-edited" })
	latest := request(fail)
	active = d.probe
	for _, late := range []func(){previous, changed, keyed, third} {
		late()
		if d.probe != active || d.probeStatus != "" || d.editing.batch.Model != "manual-edited" || d.original != a {
			t.Fatal("late result changed manual text, busy state or selection")
		}
	}
	latest()
	if d.probe != nil || !d.probeFailed {
		t.Fatal("current failure did not release busy state")
	}
	late := request(nil)
	closed := d
	epoch := d.editInstance
	s.clearOpenAISpeechDraft()
	late()
	if closed.probe != nil || closed.probeStatus != "" || closed.editInstance == epoch {
		t.Fatal("close did not retire edit")
	}
	d = open()
	reopened := request(fail)
	active = d.probe
	late()
	if active != d.probe || d.editInstance == epoch {
		t.Fatal("old callback touched reopened editor")
	}
	s.finishCloudSpeechSave(nil, d, path, cloudSpeechSettings{}, a, false, nil)
	saved := request(nil)
	active = d.probe
	reopened()
	if d.probe != active || d.editing != a || d.probeStatus != "" {
		t.Fatal("in-place save retained old request")
	}
	saved()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unexpected configuration write: %v", err)
	}
}

func TestCatalogTokenRequiresEveryField(t *testing.T) {
	d := &openAISpeechSettingsDraft{editInstance: 1, credentialGen: 2, requestSeq: 3}
	token := d.catalogToken()
	d.probe = &cloudSpeechProbe{token: token}
	for _, mutate := range []func(*catalogRequestToken){
		func(x *catalogRequestToken) { x.editInstance++ },
		func(x *catalogRequestToken) { x.endpoint.provider = "different" },
		func(x *catalogRequestToken) { x.endpoint.account = "different" },
		func(x *catalogRequestToken) { x.credentialGen++ },
		func(x *catalogRequestToken) { x.requestSeq++ },
	} {
		bad := token
		mutate(&bad)
		if d.consumeProbe(bad) || d.probe == nil {
			t.Fatal("accepted mismatched token")
		}
	}
	d.editing.batch.Protocol = qwenProvider.protocol
	if d.consumeProbe(token) {
		t.Fatal("ignored current protocol")
	}
	d.editing.batch.Protocol = ""
	if !d.consumeProbe(token) || d.consumeProbe(token) {
		t.Fatal("token must be consumed exactly once")
	}
}

func TestCatalogInventoryCoalescesInvalidations(t *testing.T) {
	s := &shell{}
	if only, start := s.beginCloudInventory("a"); !start || only != "" {
		t.Fatal("missing baseline must force full scan")
	}
	first := s.cloudProviderStatusSequence
	if _, start := s.beginCloudInventory(""); start || s.cloudProviderRefreshPending {
		t.Fatal("redraw triggered reload")
	}
	if publish, reload := s.finishCloudInventory(first); !publish || reload {
		t.Fatal("initial full scan lost")
	}
	if only, start := s.beginCloudInventory("a"); !start || only != "a" {
		t.Fatal("local refresh scope lost")
	}
	stale := s.cloudProviderStatusSequence
	for _, key := range []string{"a", "b", "a", ""} {
		if _, start := s.beginCloudInventory(key); start {
			t.Fatal("overlapping inventory scans")
		}
	}
	if publish, reload := s.finishCloudInventory(stale); publish || !reload {
		t.Fatal("stale baseline published or refresh swallowed")
	}
	if only, start := s.beginCloudInventory(""); !start || only != "" {
		t.Fatal("no coalesced full scan")
	}
	current := s.cloudProviderStatusSequence
	if publish, reload := s.finishCloudInventory(stale); publish || reload || !s.cloudProviderStatusesBusy {
		t.Fatal("stale completion cleared busy")
	}
	if publish, reload := s.finishCloudInventory(current); !publish || reload {
		t.Fatal("current scan lost")
	}
	if publish, reload := s.finishCloudInventory(current); publish || reload {
		t.Fatal("duplicate completion")
	}
	s.beginCloudInventory("a")
	old := s.cloudProviderStatusSequence
	s.invalidateCloudInventory()
	s.beginCloudInventory("")
	if publish, reload := s.finishCloudInventory(old); publish || reload || !s.cloudProviderStatusesBusy {
		t.Fatal("invalidated completion cleared busy")
	}
}

func TestCatalogResourceDraftIsScopedToProvider(t *testing.T) {
	seed := cloudSpeechSelection{provider: seedProvider}
	d := openAISpeechSettingsDraft{editing: seed, customModel: true}
	d.editing.seed.ResourceID = "manual-resource"
	d.credentials.APIKey = "unsaved"
	other := cloudSpeechSelection{provider: customProvider}
	other.batch.Model = "manual-model"
	d.switchCatalogProvider(other)
	if d.editing != other || d.credentials.APIKey != "" || d.customModel {
		t.Fatal("resource or credential escaped provider scope")
	}
	d.switchCatalogProvider(seed)
	if d.editing.seed.ResourceID != "manual-resource" || !d.customModel || d.credentials.APIKey != "" {
		t.Fatal("resource draft or credential lifecycle mismatch")
	}
}
