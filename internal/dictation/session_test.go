package dictation

import (
	"context"
	"errors"
	"slices"
	"testing"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

func TestSegmentsProjectTheWholeDocument(t *testing.T) {
	var token bridge.SessionToken
	session := NewSession(token)
	for _, segment := range []string{"first ", "second ", "third"} {
		session.Receive(Event{Token: token, Kind: EventSegment, Text: segment})
	}
	got, ok := session.Receive(Event{Token: token, Kind: EventDraft, Text: " fourth"})
	if !ok || got.Confirmed != "first second third" || got.Draft != " fourth" {
		t.Fatalf("projection = %+v, accepted=%t", got, ok)
	}
}

func TestWorkflowAcceptsNewPluginAndSettlesOnce(t *testing.T) {
	for _, stop := range []EventKind{EventStopped, EventFailed} {
		var token bridge.SessionToken
		session := NewSession(token)
		session.Receive(Event{Token: token, Kind: EventSegment, Text: "first words "})
		session.Receive(Event{Token: token, Kind: stop, Err: errors.New("recognition interrupted")})
		source := CaptureSource(func() CaptureSnapshot {
			return CaptureSnapshot{Token: token, Kind: CaptureReleased, SampleRate: 16000, PCM: []int16{1, 2, 3}, Complete: true}
		})
		plugin := RecognitionPlugin(func(_ context.Context, capture CaptureSnapshot, emit func(Event)) {
			if !slices.Equal(capture.PCM, []int16{1, 2, 3}) {
				t.Fatalf("PCM = %v", capture.PCM)
			}
			emit(Event{Token: capture.Token, Kind: EventDraft, Text: "first"})
			emit(Event{Token: capture.Token, Kind: EventFinal, Text: "first words after the stop", PluginID: "mock-model"})
		})
		final, err := session.Recover(context.Background(), source, plugin)
		if err != nil || final.PluginID != "mock-model" || final.Text != "first words after the stop" {
			t.Fatalf("final=%+v err=%v", final, err)
		}
		calls := 0
		sink := DeliveryFunc(func(_ context.Context, req OwnedText) DeliveryResult {
			calls++
			if !req.OwnedByMiMac || !req.AllowFinalFocus || req.Text != final.Text || req.SuffixAnchor != "first words " {
				t.Fatalf("request=%+v", req)
			}
			return DeliveryResult{Status: ConfirmedInserted}
		})
		req := OwnedText{Token: token, Text: final.Text, OwnedByMiMac: true, AllowFinalFocus: true, SuffixAnchor: final.SuffixAnchor}
		for range 2 {
			session.Settle(context.Background(), req, sink)
		}
		if calls != 1 {
			t.Fatalf("delivery calls=%d", calls)
		}
	}
}

func TestWorkflowPublishesOnlyTheSettledPluginFinal(t *testing.T) {
	var token bridge.SessionToken
	session := NewSession(token)
	source := CaptureSource(func() CaptureSnapshot {
		return CaptureSnapshot{Token: token, Kind: CaptureReleased, SampleRate: 16000, PCM: []int16{42}, Complete: true}
	})
	var plugin RecognitionPlugin = RecognitionPlugin(func(_ context.Context, source CaptureSnapshot, emit func(Event)) {
		emit(Event{Token: source.Token, Kind: EventDraft, Text: "draft"})
		emit(Event{Token: source.Token, Kind: EventFinal, Text: "finished", PluginID: "new-local", Source: "provider"})
	})
	var final Event
	plugin(context.Background(), source(), func(e Event) {
		if _, accepted := session.Receive(e); accepted && e.Kind == EventFinal {
			final = e
		}
	})
	if _, accepted := session.Receive(Event{Token: token, Kind: EventDraft, Text: "late"}); accepted {
		t.Fatal("a late draft displaced the plugin final")
	}
	writes := 0
	receipt, accepted := session.Settle(context.Background(), OwnedText{Token: token, Text: final.Text, OwnedByMiMac: true},
		DeliveryFunc(func(_ context.Context, req OwnedText) DeliveryResult {
			if !req.OwnedByMiMac || req.Text != "finished" {
				t.Fatalf("delivery = %+v", req)
			}
			writes++
			return DeliveryResult{Status: ConfirmedInserted}
		}))
	if !accepted || receipt.Status != ConfirmedInserted || writes != 1 {
		t.Fatalf("delivery = %+v, accepted = %v, writes = %d", receipt, accepted, writes)
	}
	publications := 0
	for range 2 {
		session.PublishFinal(final, func(event Event) {
			publications++
			if event.PluginID != "new-local" || event.Text != "finished" || event.Source != "provider" {
				t.Fatalf("final output = %+v", event)
			}
		})
	}
	if publications != 1 {
		t.Fatalf("final publications = %d", publications)
	}
}

func TestRecoveryPluginCanFinalizeAccumulatedSegments(t *testing.T) {
	var token bridge.SessionToken
	session := NewSession(token)
	session.Receive(Event{Token: token, Kind: EventSegment, Text: "confirmed words "})
	session.Receive(Event{Token: token, Kind: EventStopped})
	source := CaptureSource(func() CaptureSnapshot {
		return CaptureSnapshot{Token: token, Kind: CaptureReleased, SampleRate: 16000, PCM: []int16{42}, Complete: true}
	})
	plugin := RecognitionPlugin(func(_ context.Context, capture CaptureSnapshot, emit func(Event)) {
		emit(Event{Token: capture.Token, Kind: EventSegment, Text: "confirmed words "})
		emit(Event{Token: capture.Token, Kind: EventSegment, Text: "and a tail"})
		emit(Event{Token: capture.Token, Kind: EventDraft, Text: "unconfirmed draft"})
		emit(Event{Token: capture.Token, Kind: EventFinal, PluginID: "new-local-model"})
	})
	final, err := session.Recover(context.Background(), source, plugin)
	if err != nil || final.Text != "confirmed words and a tail" || final.PluginID != "new-local-model" {
		t.Fatalf("recovery = %+v, err = %v", final, err)
	}
}

func TestCaptureCancellationDuringRecoverySuppressesLateFinal(t *testing.T) {
	device, err := bridge.NewDevice("dictation-test", 1)
	testutil.NoError(t, err)
	core, err := bridge.NewCore(bridge.NewAudioBinding())
	testutil.NoError(t, err)
	for _, event := range []bridge.Event{
		bridge.DeviceConnected(device), bridge.RouteAvailable(true), bridge.ScopeAvailable(false),
	} {
		if _, err := core.Step(event); err != nil {
			t.Fatal(err)
		}
	}
	press, err := bridge.NewPressToken(device, "voice", 1)
	testutil.NoError(t, err)
	effects, err := core.Step(bridge.VoiceBegan(press))
	testutil.NoError(t, err)
	var token bridge.SessionToken
	for _, effect := range effects {
		if prepared, ok := effect.(bridge.PrepareSourceEffect); ok {
			token = prepared.Token
		}
	}
	if token.ID() == 0 {
		t.Fatalf("Core did not allocate a valid capture token: %#v", effects)
	}

	session := NewSession(token)
	session.Receive(Event{Token: token, Kind: EventStopped})
	source := CaptureSource(func() CaptureSnapshot {
		return CaptureSnapshot{Token: token, Kind: CaptureReleased, SampleRate: 16000, PCM: []int16{1}, Complete: true}
	})
	plugin := RecognitionPlugin(func(_ context.Context, capture CaptureSnapshot, emit func(Event)) {
		// A route/device cancellation may retire this token while local recovery
		// is still running. A final emitted after that edge must remain sealed.
		session.ObserveCapture(CaptureSnapshot{Token: capture.Token, Kind: CaptureCanceled})
		emit(Event{Token: capture.Token, Kind: EventFinal, Text: "late final", PluginID: "offline"})
	})
	recovered, err := session.Recover(context.Background(), source, plugin)
	testutil.NoError(t, err)
	if recovered.Text != "" || session.NeedsRecovery() {
		t.Fatalf("canceled session returned late recovery: %+v, needsRecovery=%t", recovered, session.NeedsRecovery())
	}
	writes := 0
	if _, accepted := session.Settle(context.Background(), OwnedText{Token: token, Text: recovered.Text}, DeliveryFunc(func(context.Context, OwnedText) DeliveryResult {
		writes++
		return DeliveryResult{Status: ConfirmedInserted}
	})); accepted || writes != 0 {
		t.Fatalf("canceled session reached delivery: accepted=%t writes=%d", accepted, writes)
	}
}

// Compare public effects with the old independent gates at every prefix.
// Six steps can cover stop, recovery, settlement, publication, cancel and replay.
func TestSessionGatesAtEveryPrefix(t *testing.T) {
	const actions = "dfsrwpc"
	source := func() CaptureSnapshot {
		return CaptureSnapshot{Kind: CaptureReleased, SampleRate: 16000, PCM: []int16{1}, Complete: true}
	}
	final := Event{Kind: EventFinal, Text: "final", Source: "provider"}
	for code := 0; code < 117649; code++ { // 7^6
		s := NewSession(bridge.SessionToken{})
		var stopped, received, recovered, settled, published bool
		var writes, publications int
		for digits, step := code, 0; step < 6; step, digits = step+1, digits/len(actions) {
			action := actions[digits%len(actions)]
			var want, got bool
			switch action {
			case 'd', 'f', 's':
				e := final
				if action == 'd' {
					e.Kind = EventDraft
				}
				if action == 's' {
					e.Kind = EventStopped
				}
				_, got = s.Receive(e)
				want = !received && !stopped && !settled
				if want {
					received = action == 'f'
					stopped = action == 's'
				}
			case 'r':
				want = stopped && !recovered && !settled
				if want {
					recovered = true
				}
				result, err := s.Recover(t.Context(), source, func(_ context.Context, _ CaptureSnapshot, emit func(Event)) { emit(final) })
				testutil.NoError(t, err)
				got = result.Text == final.Text
			case 'w':
				want = !settled
				settled = true
				_, got = s.Settle(t.Context(), OwnedText{Text: final.Text}, DeliveryFunc(func(context.Context, OwnedText) DeliveryResult { writes++; return DeliveryResult{} }))
			case 'p':
				want = settled && !published
				if want {
					published = true
				}
				got = s.PublishFinal(final, func(Event) { publications++ })
			case 'c':
				settled, published = true, true
				s.ObserveCapture(CaptureSnapshot{Kind: CaptureCanceled})
				if s.Projection() != (Projection{}) {
					t.Fatal("cancellation retained text")
				}
			}
			if got != want || s.NeedsRecovery() != (stopped && !recovered && !settled) || publications > writes || writes > 1 {
				t.Fatalf("trace=%d step=%d action=%c accepted=%t want=%t writes=%d publications=%d", code, step, action, got, want, writes, publications)
			}
		}
	}
}
