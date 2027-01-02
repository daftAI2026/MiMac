package main

import (
	"context"
	"errors"
	"mimac.local/mimac/internal/dictation"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

type hexRouteTestSource struct{ *hostPCMSource }

func (*hexRouteTestSource) Ready(context.Context) (int, error) { return 16000, nil }

type hexRouteTestStream struct {
	id                 uint64
	partials           bool
	initial            []hexapi.Event
	readErr            error
	returnAfterInitial bool
	events             chan hexapi.Event
	final              string
	finishErr          error
	writes             atomic.Int32
	finishes           atomic.Int32
	cancels            atomic.Int32
}

func newHexRouteTestStream(id uint64, initial ...hexapi.Event) *hexRouteTestStream {
	return &hexRouteTestStream{id: id, partials: true, initial: initial, events: make(chan hexapi.Event, 4)}
}

func (s *hexRouteTestStream) ID() uint64     { return s.id }
func (s *hexRouteTestStream) Partials() bool { return s.partials }
func (s *hexRouteTestStream) WritePCM(context.Context, []int16) error {
	s.writes.Add(1)
	return nil
}
func (s *hexRouteTestStream) ReadEvents(ctx context.Context, receive func(hexapi.Event)) error {
	for _, event := range s.initial {
		receive(event)
		if event.Type == "final" || event.Type == "error" || event.Type == "cancelled" {
			return nil
		}
	}
	if s.returnAfterInitial {
		return s.readErr
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event := <-s.events:
			receive(event)
			if event.Type == "final" || event.Type == "error" || event.Type == "cancelled" {
				return nil
			}
		}
	}
}
func (s *hexRouteTestStream) Finish(ctx context.Context) (string, error) {
	s.finishes.Add(1)
	if s.finishErr != nil {
		return "", s.finishErr
	}
	select {
	case s.events <- hexapi.Event{Type: "final", Text: s.final}:
		return s.final, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
func (*hexRouteTestStream) Heartbeat(context.Context) error { return nil }
func (s *hexRouteTestStream) Cancel(context.Context) error {
	s.cancels.Add(1)
	return nil
}

type hexRouteTestClient struct {
	mu      sync.Mutex
	streams []*hexRouteTestStream
	next    int
}

func (c *hexRouteTestClient) CreateStream(ctx context.Context) (hexStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next >= len(c.streams) {
		return nil, errors.New("test client has no stream")
	}
	stream := c.streams[c.next]
	c.next++
	return stream, nil
}

type blockingHexStreamClient struct {
	started chan struct{}
	release chan struct{}
	stream  hexStream
}

func (c *blockingHexStreamClient) CreateStream(ctx context.Context) (hexStream, error) {
	close(c.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.release:
		return c.stream, nil
	}
}

func TestHexRouteKeepsPartialsOutOfEditorAndDeliversFinalOnce(t *testing.T) {
	partial := make(chan struct {
		token     bridge.SessionToken
		stable    string
		tentative string
	}, 4)
	first := newHexRouteTestStream(1, hexapi.Event{Type: "ready"}, hexapi.Event{Type: "partial", Stable: "settled", Tentative: "draft"})
	first.final = "final transcript"
	second := newHexRouteTestStream(2, hexapi.Event{Type: "ready"})
	second.final = ""
	third := newHexRouteTestStream(3, hexapi.Event{Type: "ready"})
	client := &hexRouteTestClient{streams: []*hexRouteTestStream{first, second, third}}
	targets := []*transcriptTargetTestStub{{}, {}, {}}
	var capture atomic.Int32
	route, err := newHexAudioRoute(1,
		func(context.Context, atvv.StreamKey) (audiosession.Source, error) {
			return &hexRouteTestSource{hostPCMSource: newHostPCMSource()}, nil
		}, func() error { return nil }, client,
		func(token bridge.SessionToken, stable, tentative string) bool {
			partial <- struct {
				token     bridge.SessionToken
				stable    string
				tentative string
			}{token, stable, tentative}
			return true
		}, func() (transcriptTarget, error) {
			index := int(capture.Add(1)) - 1
			if index >= len(targets) {
				return nil, errors.New("too many text target captures")
			}
			return targets[index], nil
		})
	testutil.NoError(t, err)
	testutil.NoError(t, route.Start())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := route.Close(ctx); err != nil {
			t.Errorf("close Hex route: %v", err)
		}
	})
	waitHexRouteReady(t, route)

	tokens := hexRouteTestTokens(t, 3)
	firstToken := tokens[0]
	firstResources, firstSink := startHexRouteSession(t, route, firstToken)
	select {
	case got := <-partial:
		if got.token != firstToken || got.stable != "settled" || got.tentative != "draft" {
			t.Fatalf("partial callback = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("Hex partial did not reach the interim callback")
	}
	testutil.NoError(t, firstSink.TryWrite([]int16{1, -1}))
	testutil.NoError(t, firstSink.Drain(context.Background()))
	text, present, err := firstSink.Transcript()
	if err != nil || !present || text != first.final {
		t.Fatalf("first transcript = %q/%t, %v", text, present, err)
	}
	if got := targets[0].inserted(); len(got) != 0 {
		t.Fatalf("SSE partial was committed to the editor: %v", got)
	}
	testutil.NoError(t, route.DeliverTranscript(firstToken, text))
	if err := route.DeliverTranscript(firstToken, text); err == nil {
		t.Fatal("re-entrant final completion delivered twice")
	}
	if got, want := targets[0].inserted(), []string{first.final}; !equalStrings(got, want) {
		t.Fatalf("final editor inserts = %v, want %v", got, want)
	}
	closeHexRouteSession(t, firstResources)
	waitHexRouteReady(t, route)
	if first.cancels.Load() != 0 {
		t.Fatalf("completed upstream stream was cancelled %d times", first.cancels.Load())
	}

	secondToken := tokens[1]
	secondResources, secondSink := startHexRouteSession(t, route, secondToken)
	testutil.NoError(t, secondSink.Drain(context.Background()))
	text, present, err = secondSink.Transcript()
	if err != nil || !present || text != "" {
		t.Fatalf("empty transcript = %q/%t, %v", text, present, err)
	}
	testutil.NoError(t, route.DeliverTranscript(secondToken, text))
	if got := targets[1].inserted(); len(got) != 0 {
		t.Fatalf("empty transcript wrote to the editor: %v", got)
	}
	closeHexRouteSession(t, secondResources)
	waitHexRouteReady(t, route)
	if err := route.DeliverTranscript(firstToken, "stale first selection"); err == nil {
		t.Fatal("retired selection delivered into a newer target")
	}

	thirdToken := tokens[2]
	thirdResources, thirdSink := startHexRouteSession(t, route, thirdToken)
	testutil.NoError(t, thirdSink.Close())
	if third.cancels.Load() != 1 {
		t.Fatalf("cancelled upstream stream cancel count = %d, want 1", third.cancels.Load())
	}
	closeHexRouteSession(t, thirdResources)
	if err := route.DeliverTranscript(thirdToken, "late cancelled text"); err == nil {
		t.Fatal("cancelled session delivered late text")
	}
	for index, target := range targets {
		if target.closeCalls.Load() != 1 {
			t.Fatalf("target %d close count = %d, want 1", index, target.closeCalls.Load())
		}
	}
}

func TestHexSessionEOFBeforeReadyFailsAndCloseCancelsStream(t *testing.T) {
	stream := newHexRouteTestStream(1)
	stream.returnAfterInitial = true
	client := &hexRouteTestClient{streams: []*hexRouteTestStream{stream}}
	sink := &hexSessionSink{client: client, target: &transcriptTargetTestStub{}, token: preparedAudioToken(t)}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := sink.StartSession(ctx); err == nil {
		t.Fatal("SSE EOF before ready returned success")
	}
	closed := make(chan error, 1)
	go func() { closed <- sink.Close() }()
	select {
	case err := <-closed:
		testutil.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("close blocked after early SSE EOF")
	}
	if stream.cancels.Load() != 1 {
		t.Fatalf("early EOF stream cancel count = %d, want 1", stream.cancels.Load())
	}
}

func TestHexSessionLocalEventsFailureCancelsOrphanedStream(t *testing.T) {
	stream := newHexRouteTestStream(1, hexapi.Event{Type: "ready"})
	stream.returnAfterInitial = true
	stream.readErr = errors.New("local SSE connection closed")
	client := &hexRouteTestClient{streams: []*hexRouteTestStream{stream}}
	sink := &hexSessionSink{client: client, target: &transcriptTargetTestStub{}, token: preparedAudioToken(t)}
	_ = sink.StartSession(context.Background())
	select {
	case <-sink.eventsDone:
	case <-time.After(time.Second):
		t.Fatal("local SSE failure did not finish the event reader")
	}
	testutil.NoError(t, sink.Close())
	if stream.cancels.Load() != 1 {
		t.Fatalf("local SSE failure cancel count = %d, want 1", stream.cancels.Load())
	}
}

func TestHexSessionCloseDuringCreateCancelsLateStream(t *testing.T) {
	stream := newHexRouteTestStream(1, hexapi.Event{Type: "ready"})
	client := &blockingHexStreamClient{started: make(chan struct{}), release: make(chan struct{}), stream: stream}
	sink := &hexSessionSink{client: client, target: &transcriptTargetTestStub{}, token: preparedAudioToken(t)}
	startResult := make(chan error, 1)
	go func() { startResult <- sink.StartSession(context.Background()) }()
	select {
	case <-client.started:
	case <-time.After(time.Second):
		t.Fatal("stream creation did not start")
	}
	closeResult := make(chan error, 1)
	go func() { closeResult <- sink.Close() }()
	select {
	case err := <-closeResult:
		testutil.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("close blocked while stream creation was pending")
	}
	close(client.release)
	select {
	case err := <-startResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("late StartSession result = %v, want cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("late StartSession did not finish")
	}
	if stream.cancels.Load() != 1 {
		t.Fatalf("late stream cancel count = %d, want 1", stream.cancels.Load())
	}
}

func startHexRouteSession(t *testing.T, route *hexAudioRoute, token bridge.SessionToken) (audiosession.Resources, *hexSessionSink) {
	t.Helper()
	testutil.NoError(t, route.BeforeStart(context.Background()))
	resources, err := route.Prepare(context.Background(), token)
	testutil.NoError(t, err)
	prepared, ok := resources.Sink.(preparedAudioSink)
	if !ok {
		t.Fatalf("route sink = %T, want prepared sink", resources.Sink)
	}
	sink, ok := prepared.inner.(*hexSessionSink)
	if !ok {
		t.Fatalf("route inner sink = %T, want Hex session sink", prepared.inner)
	}
	testutil.NoError(t, resources.Sink.(audiosession.SessionSink).StartSession(context.Background()))
	if resources.DrainTimeout != hexStreamDrainTimeout {
		t.Fatalf("Hex drain timeout = %s, want %s", resources.DrainTimeout, hexStreamDrainTimeout)
	}
	return resources, sink
}

func closeHexRouteSession(t *testing.T, resources audiosession.Resources) {
	t.Helper()
	if resources.Source != nil {
		if err := resources.Source.Close(); err != nil {
			t.Errorf("close Hex source lease: %v", err)
		}
	}
	if resources.Sink != nil {
		if err := resources.Sink.Close(); err != nil {
			t.Errorf("close Hex sink lease: %v", err)
		}
	}
}

func waitHexRouteReady(t *testing.T, route *hexAudioRoute) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for !route.Ready() {
		select {
		case <-route.Changes():
		case <-timer.C:
			t.Fatal("timed out waiting for Hex route readiness")
		}
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func hexRouteTestTokens(t *testing.T, count int) []bridge.SessionToken {
	t.Helper()
	core, err := bridge.NewCore(bridge.NewAudioBinding())
	testutil.NoError(t, err)
	device, err := bridge.NewDevice("hex-route-test", 1)
	testutil.NoError(t, err)
	for _, event := range []bridge.Event{bridge.RouteAvailable(true), bridge.ScopeAvailable(true), bridge.DeviceConnected(device)} {
		if _, err := core.Step(event); err != nil {
			t.Fatal(err)
		}
	}
	tokens := make([]bridge.SessionToken, 0, count)
	for index := 1; index <= count; index++ {
		press, err := bridge.NewPressToken(device, "voice", uint64(index))
		testutil.NoError(t, err)
		if _, err := core.Step(bridge.VoiceBegan(press)); err != nil {
			t.Fatal(err)
		}
		snapshot := core.Snapshot()
		if !snapshot.HasSession {
			t.Fatal("test Core did not create a Hex session")
		}
		token := snapshot.Session.Token
		tokens = append(tokens, token)
		if _, err := core.Step(bridge.VoiceEnded(press)); err != nil {
			t.Fatal(err)
		}
		if _, err := core.Step(bridge.SourceFailed(token)); err != nil {
			t.Fatal(err)
		}
	}
	return tokens
}

var _ hexStream = (*hexRouteTestStream)(nil)
var _ hexStreamClient = (*hexRouteTestClient)(nil)
var _ audiosession.Source = (*hexRouteTestSource)(nil)

func TestDirectHexFinalReceiptsKeepFirstTextAndTarget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		httpFirst bool
		first     string
		second    string
	}{
		{name: "HTTP then matching SSE", httpFirst: true, first: "first", second: "first"},
		{name: "HTTP then conflicting SSE", httpFirst: true, first: "first", second: "different"},
		{name: "HTTP empty then conflicting SSE", httpFirst: true, second: "different"},
		{name: "SSE then conflicting HTTP", first: "first", second: "different"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			atFirst, later := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
			focus, captures := atFirst, 0
			target := &directTranscript{capture: func() (transcriptTarget, error) {
				captures++
				return focus, nil
			}}
			defer target.Close()
			stream := newHexRouteTestStream(1)
			stream.final = tc.first
			sink := &hexSessionSink{stream: stream, target: target}

			if tc.httpFirst {
				testutil.NoError(t, sink.Drain(context.Background()))
				focus = later
				sink.receiveEvent(hexapi.Event{Type: "final", Text: tc.second})
			} else {
				sink.receiveEvent(hexapi.Event{Type: "final", Text: tc.first})
				focus = later
				if err := sink.setFinal(tc.second); !errors.Is(err, errHexConflictingFinal) {
					t.Fatalf("conflicting HTTP result = %v", err)
				}
			}
			wantCaptures := 1
			if tc.first == "" {
				wantCaptures = 0
			}
			if captures != wantCaptures || sink.finalText != tc.first {
				t.Fatalf("captures=%d, first final=%q", captures, sink.finalText)
			}
			// Replaying the accepted text cannot clear a conflict.
			sink.receiveEvent(hexapi.Event{Type: "final", Text: tc.first})
			text, present, err := sink.Transcript()
			if tc.first != tc.second {
				if !errors.Is(err, errHexConflictingFinal) || present || text != "" {
					t.Fatalf("conflicting receipt published: %q, %v, %v", text, present, err)
				}
				return
			}
			if err != nil || !present || text != tc.first {
				t.Fatalf("matching receipt = %q, %v, %v", text, present, err)
			}
			if err := target.Insert(text); err != nil || len(atFirst.inserted()) != 1 || len(later.inserted()) != 0 {
				t.Fatalf("first delivery = %v, first=%v, later=%v", err, atFirst.inserted(), later.inserted())
			}
		})
	}
}

// Keep the shared caption path covered even when only the recognizer changes.
func TestHexCaptionContinuesAcrossStableAndTentativeRevisions(t *testing.T) {
	token := voiceInterimTestToken(t, 1)
	var feed voiceInterimFeed
	feed.SetEnabled(true)
	session := dictation.NewSession(token)
	feed.bindWorkflow(token, session)
	sink := &hexSessionSink{token: token, stream: newHexRouteTestStream(1), onPartial: feed.publishProvider}
	caption := &fakeVoiceCaption{}
	view := &voiceDotView{newCaption: func() (voiceCaptionView, error) { return caption, nil }}
	for i, e := range []hexapi.Event{
		{Type: "partial", Tentative: "先说"},
		{Type: "partial", Stable: "先说", Tentative: " 今天"},
		{Type: "partial", Stable: "先说", Tentative: " 明天"},
		{Type: "partial", Stable: strings.Repeat("长句", maxVoiceInterimScanBytes), Tentative: " 仍在继续"},
		{Type: "partial", Stable: strings.Repeat("长句", maxVoiceInterimScanBytes), Tentative: " 最后一句"},
	} {
		sink.receiveEvent(e)
		d := feed.Snapshot(token)
		view.syncCaption(voiceOverlayFrame{Visible: true, ShowLiveText: true, Token: token, InterimStable: d.Stable, InterimTentative: d.Tentative}, time.Now())
		if len(caption.updates) != i+1 || caption.updates[i].tentative != e.Tentative {
			t.Fatalf("revision %d did not reach caption renderer", i)
		}
	}
	session.Receive(dictation.Event{Token: token, Kind: dictation.EventFinal, Text: "整句"})
	sink.receiveEvent(hexapi.Event{Type: "partial", Tentative: "迟到"})
	if feed.Snapshot(token).Tentative != " 最后一句" {
		t.Fatal("late partial replaced sealed caption")
	}
}

// A completed streaming window can correct the last partial even when
// the speaker pauses before the next window. It is never an editor final.
func TestHexCaptionSegmentCompletesPartialWithoutCommitting(t *testing.T) {
	for _, streamable := range []bool{false, true} {
		stream := newHexRouteTestStream(1)
		stream.partials = streamable
		var drafts [][2]string
		sink := &hexSessionSink{stream: stream, onPartial: func(_ bridge.SessionToken, a, b string) bool {
			drafts = append(drafts, [2]string{a, b})
			return true
		}}
		sink.receiveEvent(hexapi.Event{Type: "partial", Stable: "今天", Tentative: "去开"})
		sink.receiveEvent(hexapi.Event{Type: "segment", Text: "今天去开会。"})
		sink.receiveEvent(hexapi.Event{Type: "partial", Tentative: "明天"})
		sink.finishing = true
		sink.receiveEvent(hexapi.Event{Type: "segment", Text: "收尾"})
		if _, done, err := sink.Transcript(); err != nil || done {
			t.Fatal("segment finalized press")
		}
		sink.receiveEvent(hexapi.Event{Type: "final", Text: "整句"})
		sink.receiveEvent(hexapi.Event{Type: "partial", Tentative: "迟到"})
		if text, done, err := sink.Transcript(); err != nil || !done || text != "整句" {
			t.Fatal(text, done, err)
		}
		if streamable {
			if len(drafts) != 3 || drafts[0] != [2]string{"今天", "去开"} || drafts[1] != [2]string{"今天去开会。", ""} || drafts[2] != [2]string{"", "明天"} {
				t.Fatalf("drafts=%q", drafts)
			}
		} else if len(drafts) > 0 {
			t.Fatal("non-streaming model exposed a caption")
		}
	}
}

// The next window can publish an empty placeholder before a single frame
// elapses. No timer or audio level should participate in this transition.
func TestHexCaptionWindowHandoffBeforePaint(t *testing.T) {
	token := voiceInterimTestToken(t, 1)
	var feed voiceInterimFeed
	feed.SetEnabled(true)
	session := dictation.NewSession(token)
	feed.bindWorkflow(token, session)
	sink := &hexSessionSink{token: token, stream: newHexRouteTestStream(1), onPartial: feed.publishProvider}
	sink.receiveEvent(hexapi.Event{Type: "partial", Stable: "The meeting starts"})
	for _, text := range []string{"The meeting starts at 3:30.", "Please turn off the lights"} {
		sink.receiveEvent(hexapi.Event{Type: "segment", Text: text})
		sink.receiveEvent(hexapi.Event{Type: "partial"})
		if d := feed.Snapshot(token); d.Clear || d.Stable != text || d.Tentative != "" {
			t.Fatalf("window correction lost before paint: %+v", d)
		}
	}
	sink.receiveEvent(hexapi.Event{Type: "partial", Tentative: "Next"})
	if d := feed.Snapshot(token); d.Clear || d.Stable != "" || d.Tentative != "Next" {
		t.Fatalf("new speech did not replace completed window: %+v", d)
	}
	sink.receiveEvent(hexapi.Event{Type: "partial"})
	if d := feed.Snapshot(token); !d.Clear {
		t.Fatalf("in-window revision did not clear: %+v", d)
	}
	if _, done, err := sink.Transcript(); done || err != nil {
		t.Fatalf("caption changed final state: done=%t err=%v", done, err)
	}
}
