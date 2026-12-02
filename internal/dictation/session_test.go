package dictation

import (
	"context"
	"errors"
	"slices"
	"testing"

	"mimac.local/mimac/internal/bridge"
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
