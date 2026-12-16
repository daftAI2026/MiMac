package main

import (
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/testutil"

	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"mimac.local/mimac/internal/bridge"
)

func TestVoiceInterimRelayDiscardsDraftWhenFocusBecomesIneligible(t *testing.T) {
	ctx := context.Background()
	token := voiceInterimTestToken(t, 1)
	var feed voiceInterimFeed
	feed.SetEnabled(true)
	feed.Begin(token)
	feed.allowLocal(ctx, token, true)
	feed.Publish(token, "", "before focus change")
	feed.publishNative(ctx, token, "native")
	if got := feed.Snapshot(token); got.Tentative != "native" {
		t.Fatalf("draft in an eligible editor = %+v", got)
	}
	feed.allowLocal(ctx, token, false)
	if feed.Publish(token, "", "late local draft") {
		t.Error("a local partial was accepted while focus was ineligible")
	}
	feed.publishNative(ctx, token, "late native draft")
	if got := feed.Snapshot(token); !got.Clear || got.Tentative != "" || got.Stable != "" {
		t.Fatalf("draft in an ineligible editor = %+v", got)
	}
	feed.allowLocal(ctx, token, true)
	if got := feed.Snapshot(token); !got.Clear || got.Tentative != "" || got.Stable != "" {
		t.Fatalf("old draft revived in newly eligible editor: %+v", got)
	}
	feed.publishNative(ctx, token, "new editor")
	if got := feed.Snapshot(token); got.Tentative != "new editor" {
		t.Fatalf("fresh draft in newly eligible editor = %+v", got)
	}
}

func voiceInterimTestToken(t *testing.T, generation uint64) bridge.SessionToken {
	t.Helper()
	binding, err := bridge.NewBinding(bridge.PolicyAfterDrain, "Control", "Space")
	testutil.NoError(t, err)
	core, err := bridge.NewCore(binding)
	testutil.NoError(t, err)
	device, err := bridge.NewDevice("voice-interim-test", generation)
	testutil.NoError(t, err)
	press, err := bridge.NewPressToken(device, "voice", 1)
	testutil.NoError(t, err)
	for _, event := range []bridge.Event{bridge.DeviceConnected(device), bridge.RouteAvailable(true), bridge.ScopeAvailable(true), bridge.VoiceBegan(press)} {
		if _, err := core.Step(event); err != nil {
			t.Fatal(err)
		}
	}
	token := core.Snapshot().Session.Token
	if token == (bridge.SessionToken{}) {
		t.Fatal("Core did not issue a test session token")
	}
	return token
}

func TestVoiceInterimFeedBoundsLatestTextToTheActiveSession(t *testing.T) {
	var feed voiceInterimFeed
	first := voiceInterimTestToken(t, 1)
	second := voiceInterimTestToken(t, 2) // Same numeric ID; different device generation.
	if first.ID() != second.ID() || first == second {
		t.Fatal("test tokens did not isolate the device generation")
	}
	if feed.WantsPartials(first) {
		t.Fatal("uninitialized feed requested partial text")
	}
	if feed.PartialsEnabled() {
		t.Fatal("uninitialized feed enabled provider partials")
	}
	feed.SetEnabled(true)
	if !feed.PartialsEnabled() {
		t.Fatal("enabled feed did not expose its provider subscription")
	}
	if feed.WantsPartials(first) {
		t.Fatal("enabled feed without an active token requested partial text")
	}
	feed.Begin(first)
	if !feed.WantsPartials(first) || feed.WantsPartials(second) {
		t.Fatal("feed subscription did not bind to the exact Core token")
	}
	if !feed.Publish(first, "  first\nsecond", "  tentative\tline  ") {
		t.Fatal("active session interim was rejected")
	}
	if got := feed.Snapshot(first); got.Stable != "  first second" || got.Tentative != "  tentative line  " {
		t.Fatalf("interim = %+v, want preserved whitespace on one line", got)
	}
	if !feed.Publish(first, "", "") {
		t.Fatal("active empty publication was rejected")
	}
	if got := feed.Snapshot(first); got != (voiceInterimDraft{Clear: true}) {
		t.Fatalf("empty publication did not explicitly clear the current draft: %+v", got)
	}
	if !feed.Publish(first, "restored draft", "") || feed.Snapshot(first).Clear {
		t.Fatal("new marked text did not replace the explicit clear")
	}

	long := strings.Repeat("你好", maxVoiceInterimBytes)
	if !feed.Publish(first, long, "") {
		t.Fatal("bounded active interim was rejected")
	}
	got := feed.Snapshot(first)
	if len(got.Stable)+len(got.Tentative) > maxVoiceInterimBytes || !utf8.ValidString(got.Stable) || !strings.HasPrefix(got.Stable, "…") || !strings.HasSuffix(got.Stable, "你好") {
		t.Fatalf("bounded interim lost its newest stable words: %+v", got)
	}
	longCJK := strings.Repeat("起始", maxVoiceInterimScanBytes) + "最新词组终点"
	draft, valid := boundVoiceInterim(longCJK, "")
	if !valid || !strings.HasPrefix(draft.Stable, "…") || !strings.HasSuffix(draft.Stable, "最新词组终点") {
		t.Fatalf("bounded CJK interim lost its newest words: %+v", draft)
	}
	if feed.Publish(second, "late old text", "") {
		t.Fatal("stale session publication was accepted")
	}
	if feed.Publish(first, string([]byte{0xff}), "") {
		t.Fatal("invalid UTF-8 interim was accepted")
	}
	if feed.Snapshot(first) != got {
		t.Fatal("rejected publication replaced the current draft")
	}

	feed.Begin(second)
	if feed.WantsPartials(first) || !feed.WantsPartials(second) {
		t.Fatal("new session did not replace the partial subscription")
	}
	if feed.Snapshot(first) != (voiceInterimDraft{}) || feed.Snapshot(second) != (voiceInterimDraft{}) {
		t.Fatal("a new session retained prior interim text")
	}
	if !feed.Publish(second, "new session", "") {
		t.Fatal("new session interim was rejected")
	}
	feed.End(first)
	if feed.Snapshot(second).Stable != "new session" {
		t.Fatal("late old-session end cleared the current draft")
	}
	feed.End(second)
	if feed.Snapshot(second) != (voiceInterimDraft{}) || feed.Publish(second, "after end", "") || feed.WantsPartials(second) {
		t.Fatal("retired session accepted or retained interim text")
	}
}

func TestVoiceInterimFeedDisableDropsAndRejectsDrafts(t *testing.T) {
	var feed voiceInterimFeed
	token := voiceInterimTestToken(t, 1)
	feed.SetEnabled(true)
	feed.Begin(token)
	feed.Publish(token, "draft", "")
	feed.SetEnabled(false)
	if got := feed.Snapshot(token); got != (voiceInterimDraft{}) || feed.WantsPartials(token) || feed.PartialsEnabled() {
		t.Fatalf("disabled feed retained %+v", got)
	}
	feed.Begin(token)
	if feed.Publish(token, "after disable", "") || feed.Snapshot(token) != (voiceInterimDraft{}) {
		t.Fatal("disabled feed accepted or retained a callback")
	}
}

func TestVoiceInterimRequiresFreshDraftAfterRelayFocusLoss(t *testing.T) {
	token := voiceInterimTestToken(t, 1)
	var feed voiceInterimFeed
	feed.SetEnabled(true)
	feed.Begin(token)
	ctx := context.Background()
	feed.requireRelayFocus(token)
	if feed.Publish(token, "before editor verification", "") || !feed.Snapshot(token).Clear {
		t.Fatal("relay displayed text before its first focus receipt")
	}
	feed.allowLocal(ctx, token, true)
	feed.Publish(token, "old eligible draft", "")
	if got := feed.Snapshot(token); got.Stable != "old eligible draft" {
		t.Fatalf("eligible draft did not appear: %+v", got)
	}
	feed.allowLocal(ctx, token, false)
	if !feed.Snapshot(token).Clear {
		t.Fatal("lost focus did not clear the caption")
	}
	feed.Publish(token, "draft from unverified focus", "")
	feed.allowLocal(ctx, token, true)
	if got := feed.Snapshot(token); got.Stable != "" || got.Tentative != "" {
		t.Fatalf("focus recovery exposed an earlier draft: %+v", got)
	}
	feed.Publish(token, "new eligible draft", "")
	if got := feed.Snapshot(token); got.Stable != "new eligible draft" {
		t.Fatalf("a fresh eligible draft did not appear: %+v", got)
	}
}

func TestVoiceInterimAcceptsProviderDraftBeforeFirstFrame(t *testing.T) {
	token := voiceInterimTestToken(t, 1)
	var feed voiceInterimFeed
	feed.SetEnabled(true)
	feed.bindWorkflow(token, dictation.NewSession(token))
	if !feed.publishProvider(token, "synthetic stable", " synthetic partial") {
		t.Fatal("provider draft emitted before the first HUD frame was dropped")
	}
	feed.Begin(token)
	if got := feed.Snapshot(token); got.Stable != "synthetic stable" || got.Tentative != " synthetic partial" {
		t.Fatalf("first HUD frame got %+v", got)
	}
}
