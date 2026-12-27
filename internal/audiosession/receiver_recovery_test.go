package audiosession

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

func TestStartupReceiverTransitionContinuesOriginalAudio(t *testing.T) {
	source, sink := newSourceStub(), newSinkStub()
	source.stopTail = []int16{7}
	sink.writeErrs = []error{nil, ErrReceiverTransition}
	waitStarted, newGraph := make(chan struct{}), make(chan struct{})
	var waits atomic.Int32
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.RecoverableReceiverStop = func(error) bool { return false }
		resources.WaitReceiver = func(ctx context.Context) error {
			if waits.Add(1) == 1 {
				return nil
			}
			close(waitStarted)
			select {
			case <-newGraph:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return resources, nil
	})
	core, device := newCoreForSessionTest(t, "receiver-graph-replacement")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	applySourceEffects(t, runtime, applyCompletion(t, core, waitCompletion(t, runtime)))
	sourceSamples(t, source, []int16{1, 2})
	var played []int16
	readBlock := func() {
		t.Helper()
		select {
		case pcm := <-sink.writes:
			played = append(played, pcm...)
		case <-time.After(audioSessionTestTimeout):
			t.Fatal("receiver did not receive the next PCM block")
		}
	}
	readBlock()
	sourceSamples(t, source, []int16{3, 4})
	waitSignal(t, waitStarted)
	sourceSamples(t, source, []int16{5, 6})
	waitSourceSamples(t, runtime, 6)
	// The press can end during the handoff. Its queued audio and physical
	// release must both survive until the same receiver is ready to drain.
	effects, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, effects)
	close(newGraph)
	final := waitCompletion(t, runtime)
	if final.Err != nil || final.Event != bridge.SourceDrained(token) || final.ReceiverPCM != nil ||
		final.PCMReceipt.ReceiverStoppedEarly || waits.Load() != 2 {
		t.Fatalf("startup replacement changed the dictation outcome: %+v waits=%d", final, waits.Load())
	}
	for len(played) < 7 {
		readBlock()
	}
	if !reflect.DeepEqual(played, []int16{1, 2, 3, 4, 5, 6, 7}) || sink.drainCalls.Load() != 1 {
		t.Fatalf("receiver got %v, drain calls=%d", played, sink.drainCalls.Load())
	}
	applySourceEffects(t, runtime, applyCompletion(t, core, final))
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestRecoverableReceiverStopRetainsSourceUntilPhysicalStop(t *testing.T) {
	for _, mode := range []string{"watch", "try-write"} {
		t.Run(mode, func(t *testing.T) {
			fault := errors.New("confirmed receiver stopped")
			source, sink := newSourceStub(), newSinkStub()
			source.stopTail = []int16{7, 8}
			watchStop := make(chan struct{})
			if mode == "try-write" {
				sink.writeErrs = []error{nil, fault}
			}
			runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
				resources := testResources(source, sink)
				resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
				if mode == "watch" {
					resources.WatchReceiver = func(ctx context.Context) error {
						select {
						case <-watchStop:
							return fault
						case <-ctx.Done():
							return ctx.Err()
						}
					}
				}
				return resources, nil
			})

			core, device := newCoreForSessionTest(t, "receiver-recovery-"+mode)
			press, token, prepare := beginVoiceSession(t, core, device, 1)
			testutil.NoError(t, runtime.Submit(prepare))
			prepared := waitCompletion(t, runtime)
			if prepared.Err != nil || prepared.Event != bridge.SourcePrepared(token, "audio-stream") {
				t.Fatalf("SourcePrepared completion = %+v", prepared)
			}
			testutil.NoError(t, applySourceEffectsResult(runtime, applyCompletion(t, core, prepared)))
			waitSignal(t, source.readStarted)

			source.reads <- readResult{pcm: []int16{1, 2}}
			select {
			case first := <-sink.writes:
				if !reflect.DeepEqual(first, []int16{1, 2}) {
					t.Fatalf("first sink write = %v", first)
				}
			case <-time.After(audioSessionTestTimeout):
				t.Fatal("first source block did not reach the sink")
			}

			if mode == "try-write" {
				source.reads <- readResult{pcm: []int16{3, 4}}
			} else {
				close(watchStop)
			}
			early := waitCompletion(t, runtime)
			if early.Event != bridge.ReceiverStopped(token) || !errors.Is(early.Err, fault) || early.ReceiverPCM != nil {
				t.Fatalf("early receiver completion = %+v", early)
			}
			if early.PCMReceipt.SourceStopRequested || !early.PCMReceipt.ReceiverStoppedEarly {
				t.Fatalf("early receipt did not identify a pre-release stop: %+v", early.PCMReceipt)
			}
			effects, err := core.Step(early.Event)
			testutil.NoError(t, err)
			if !hasAudioEffect[bridge.KeyUpEffect](effects) {
				t.Fatalf("receiver stop did not release the target shortcut: %#v", effects)
			}
			testutil.NoError(t, applySourceEffectsResult(runtime, effects))

			wantSamples := uint64(4)
			if mode == "try-write" {
				source.reads <- readResult{pcm: []int16{5}}
				wantSamples = 5
			} else {
				source.reads <- readResult{pcm: []int16{3, 4}}
			}
			waitSourceSamples(t, runtime, wantSamples)
			wantSinkWrites := int32(1)
			wantPCM := []int16{1, 2, 3, 4, 7, 8}
			if mode == "try-write" {
				wantSinkWrites = 2 // The second TryWrite is the receiver-stop trigger.
				wantPCM = []int16{1, 2, 3, 4, 5, 7, 8}
			}
			if got := sink.writeCalls.Load(); got != wantSinkWrites {
				t.Fatalf("sink TryWrite calls after early stop = %d, want %d", got, wantSinkWrites)
			}

			ended, err := core.Step(bridge.VoiceEnded(press))
			testutil.NoError(t, err)
			if !hasAudioEffect[bridge.StopSourceEffect](ended) {
				t.Fatalf("physical release did not stop source: %#v", ended)
			}
			testutil.NoError(t, applySourceEffectsResult(runtime, ended))

			terminal := waitCompletion(t, runtime)
			if terminal.Event != bridge.SourceFailed(token) || !errors.Is(terminal.Err, fault) {
				t.Fatalf("terminal recovery completion = %+v", terminal)
			}
			if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Token != token ||
				terminal.ReceiverPCM.SampleRate != 16000 || terminal.ReceiverPCM.Status != PCMHistoryComplete ||
				!reflect.DeepEqual(terminal.ReceiverPCM.Samples, wantPCM) {
				t.Fatalf("terminal PCM recovery = %+v, samples want %v", terminal.ReceiverPCM, wantPCM)
			}
			if !terminal.PCMReceipt.ReceiverStoppedEarly || !terminal.PCMReceipt.SourceStopRequested || !terminal.PCMReceipt.SourceEOF {
				t.Fatalf("terminal receipt lost early-stop/EOF facts: %+v", terminal.PCMReceipt)
			}
			if got := sink.drainCalls.Load(); got != 0 {
				t.Fatalf("stopped receiver sink was drained %d times", got)
			}

			failureEffects := applyExpectedFailure(t, core, terminal)
			testutil.NoError(t, applySourceEffectsResult(runtime, failureEffects))
			waitSignal(t, source.closeStart)
			waitSignal(t, sink.closeStart)
			select {
			case extra := <-runtime.Completions():
				t.Fatalf("receiver recovery emitted an extra completion: %+v", extra)
			default:
			}
		})
	}
}

func TestRecoverableReceiverStopDoesNotDeliverIncompleteSource(t *testing.T) {
	fault := errors.New("confirmed receiver stopped")
	source, sink := newSourceStub(), newSinkStub()
	watchStop := make(chan struct{})
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
		resources.WatchReceiver = func(ctx context.Context) error {
			select {
			case <-watchStop:
				return fault
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return resources, nil
	})
	core, device := newCoreForSessionTest(t, "receiver-recovery-source-error")
	_, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	prepared := waitCompletion(t, runtime)
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
	waitSignal(t, source.readStarted)
	source.reads <- readResult{pcm: []int16{1, 2}}
	select {
	case <-sink.writes:
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("source block did not reach sink")
	}
	close(watchStop)
	early := waitCompletion(t, runtime)
	if early.Event != bridge.ReceiverStopped(token) {
		t.Fatalf("early event = %#v", early)
	}
	if _, err := core.Step(early.Event); err != nil {
		t.Fatal(err)
	}
	readFault := errors.New("source disconnected during recovery")
	source.reads <- readResult{err: readFault}
	terminal := waitCompletion(t, runtime)
	if terminal.Event != bridge.SourceFailed(token) || !errors.Is(terminal.Err, readFault) {
		t.Fatalf("source disconnect completion = %+v", terminal)
	}
	if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Status != PCMHistorySourceIncomplete || len(terminal.ReceiverPCM.Samples) != 0 {
		t.Fatalf("source disconnect was represented as complete PCM: %+v", terminal.ReceiverPCM)
	}
	if terminal.PCMReceipt.SourceEOF {
		t.Fatalf("source disconnect falsely reported EOF: %+v", terminal.PCMReceipt)
	}
	applySourceEffects(t, runtime, applyExpectedFailure(t, core, terminal))
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestReceiverStopTerminalAcceptsNextPressDuringOldResourceCleanup(t *testing.T) {
	fault := errors.New("confirmed receiver stopped")
	firstSource, secondSource := newSourceStub(), newSourceStub()
	firstSource.stopTail = []int16{2}
	firstSinkBase, secondSink := newSinkStub(), newSinkStub()
	closeRelease := make(chan struct{})
	firstSink := &delayedCloseSink{Sink: firstSinkBase, started: make(chan struct{}), release: closeRelease}
	watchStop := make(chan struct{})
	var prepares atomic.Int32
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		if prepares.Add(1) == 1 {
			resources := Resources{Source: firstSource, Sink: firstSink, SampleRate: 16000}
			resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
			resources.WatchReceiver = func(ctx context.Context) error {
				select {
				case <-watchStop:
					return fault
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return resources, nil
		}
		return testResources(secondSource, secondSink), nil
	})
	t.Cleanup(func() {
		select {
		case <-closeRelease:
		default:
			close(closeRelease)
		}
	})

	core, device := newCoreForSessionTest(t, "receiver-recovery-next-press")
	press1, token1, prepare1 := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare1))
	prepared1 := waitCompletion(t, runtime)
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared1))
	source1PCM := []int16{1}
	sourceSamples(t, firstSource, source1PCM)
	select {
	case <-firstSinkBase.writes:
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("first session PCM did not reach the sink")
	}
	close(watchStop)
	early := waitCompletion(t, runtime)
	if early.Event != bridge.ReceiverStopped(token1) {
		t.Fatalf("early stop event = %+v", early)
	}
	if _, err := core.Step(early.Event); err != nil {
		t.Fatal(err)
	}
	ended1, err := core.Step(bridge.VoiceEnded(press1))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended1)
	terminal1 := waitCompletion(t, runtime)
	if terminal1.ReceiverPCM == nil || terminal1.ReceiverPCM.Status != PCMHistoryComplete ||
		!reflect.DeepEqual(terminal1.ReceiverPCM.Samples, []int16{1, 2}) {
		t.Fatalf("first terminal PCM = %+v", terminal1.ReceiverPCM)
	}
	applySourceEffects(t, runtime, applyExpectedFailure(t, core, terminal1))
	waitSignal(t, firstSink.started)

	// Terminal SourceFailed retires the Core session and Runtime cancels the old
	// session context before emitting it. A new press may therefore queue behind
	// the still-owned native Close without opening overlapping resources.
	press2, token2, prepare2 := beginVoiceSession(t, core, device, 2)
	testutil.NoError(t, runtime.Submit(prepare2), "next press rejected while prior cleanup owns resources")
	if prepares.Load() != 1 {
		t.Fatalf("next session prepared before prior Close returned: calls=%d", prepares.Load())
	}
	close(closeRelease)
	prepared2 := waitCompletion(t, runtime)
	if prepared2.Event != bridge.SourcePrepared(token2, "audio-stream") || prepared2.Err != nil {
		t.Fatalf("next session readiness = %+v", prepared2)
	}
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared2))
	waitSignal(t, secondSource.readStarted)
	ended2, err := core.Step(bridge.VoiceEnded(press2))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended2)
	completion2 := waitCompletion(t, runtime)
	if completion2.Event != bridge.SourceDrained(token2) || completion2.Err != nil {
		t.Fatalf("next session did not drain normally: %+v", completion2)
	}
	applySourceEffects(t, runtime, applyCompletion(t, core, completion2))
}

func sourceSamples(t *testing.T, source *sourceStub, pcm []int16) {
	t.Helper()
	source.reads <- readResult{pcm: pcm}
}

func TestRetainedPCMHistoryCanRecordTwentyMinutesAt16k(t *testing.T) {
	history := newPCMHistory(true, true)
	wantSamples := 20 * 60 * 16000
	if history.max < wantSamples {
		t.Fatalf("retained PCM limit = %d samples, want at least %d for 20 minutes at 16 kHz", history.max, wantSamples)
	}
	block := make([]int16, 16000)
	for i := range block {
		block[i] = int16(i - len(block)/2)
	}
	for second := 0; second < 20*60; second++ {
		history.append(block)
	}
	if history.overflow || len(history.samples) != wantSamples {
		t.Fatalf("20-minute recording = %d samples, overflow=%t; want %d", len(history.samples), history.overflow, wantSamples)
	}
	recording := history.take(bridge.SessionToken{}, 16000, true)
	defer clear(recording.Samples)
	if recording.Status != PCMHistoryComplete || len(recording.Samples) != wantSamples ||
		recording.Samples[0] != block[0] || recording.Samples[len(recording.Samples)-1] != block[len(block)-1] {
		t.Fatalf("20-minute recording transfer = status %q, samples %d", recording.Status, len(recording.Samples))
	}
}

func TestPCMHistoryLongLimitRequiresBothOptIns(t *testing.T) {
	for _, tc := range []struct {
		name            string
		retainRecording bool
		longHistory     bool
		wantLimit       int
	}{
		{name: "recovery only", wantLimit: maxReceiverPCMHistoryBytes},
		{name: "long flag without recording", longHistory: true, wantLimit: maxReceiverPCMHistoryBytes},
		{name: "recording without long flag", retainRecording: true, wantLimit: maxReceiverPCMHistoryBytes},
		{name: "retained long recording", retainRecording: true, longHistory: true, wantLimit: maxRecordingPCMHistoryBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := newPCMHistory(tc.retainRecording, tc.longHistory)
			if got := history.max * 2; got != tc.wantLimit {
				t.Fatalf("PCM byte limit = %d, want %d", got, tc.wantLimit)
			}
		})
	}
}

func TestRecoverableReceiverStopOverflowIsExplicit(t *testing.T) {
	history := newPCMHistory(false, false)
	if got, want := history.max*2, maxReceiverPCMHistoryBytes; got != want {
		t.Fatalf("recovery-only PCM byte limit = %d, want %d", got, want)
	}
	pcm := make([]int16, history.max)
	pcm[0], pcm[len(pcm)-1] = 17, 29
	history.append(pcm)
	if cap(history.samples) > history.max {
		t.Fatalf("history capacity = %d samples, limit = %d", cap(history.samples), history.max)
	}
	history.append([]int16{31})
	if !history.overflow || len(history.samples) != 0 {
		t.Fatal("overflow did not discard the incomplete retained audio")
	}
	retained := history.take(bridge.SessionToken{}, 8000, true)
	if retained.Status != PCMHistoryOverflow || retained.Samples != nil {
		t.Fatalf("overflow result = %+v", retained)
	}
}

func TestPCMHistoryAppendRacingTakeTransfersStablePrefix(t *testing.T) {
	history := &pcmHistory{max: 1024}
	history.append([]int16{7, 8})
	start := make(chan struct{})
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		<-start
		for i := 0; i < 64; i++ {
			history.append([]int16{1})
		}
	}()
	results := make(chan *ReceiverPCM, 1)
	go func() {
		defer workers.Done()
		<-start
		results <- history.take(bridge.SessionToken{}, 16000, true)
	}()
	close(start)
	workers.Wait()
	recording := <-results
	defer clear(recording.Samples)
	if recording.Status != PCMHistoryComplete || len(recording.Samples) < 2 || len(recording.Samples) > 66 ||
		recording.Samples[0] != 7 || recording.Samples[1] != 8 {
		t.Fatalf("concurrent take transferred an invalid recording: status=%q samples=%v", recording.Status, recording.Samples)
	}
	for _, sample := range recording.Samples[2:] {
		if sample != 1 {
			t.Fatalf("concurrent append mutated transferred sample to %d", sample)
		}
	}
}

func TestRetainedPCMHistoryCapsAt40MiBAndDropsOverflow(t *testing.T) {
	history := newPCMHistory(true, true)
	if got, want := history.max*2, maxRecordingPCMHistoryBytes; got != want {
		t.Fatalf("retained PCM byte limit = %d, want %d", got, want)
	}
	pcm := make([]int16, history.max)
	history.append(pcm)
	history.append([]int16{31})
	if !history.overflow || len(history.samples) != 0 {
		t.Fatal("over-limit recording did not discard the retained audio")
	}
	recording := history.take(bridge.SessionToken{}, 16000, true)
	if recording.Status != PCMHistoryOverflow || recording.Samples != nil {
		t.Fatalf("over-limit recording result = %+v", recording)
	}
}

func TestRecoverableReceiverStopWatcherDoesNotBlockCaptureOnSinkBackpressure(t *testing.T) {
	fault := errors.New("confirmed receiver stopped")
	source, sink := newSourceStub(), newSinkStub()
	sink.defaultWriteErr = audiooutput.ErrBackpressure
	watchStop := make(chan struct{})
	source.stopTail = []int16{7, 8}
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
		resources.WatchReceiver = func(ctx context.Context) error {
			select {
			case <-watchStop:
				return fault
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return resources, nil
	})
	core, device := newCoreForSessionTest(t, "receiver-recovery-backpressure")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	prepared := waitCompletion(t, runtime)
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
	waitSignal(t, source.readStarted)
	source.reads <- readResult{pcm: []int16{1, 2}}
	waitSourceSamples(t, runtime, 2)
	source.reads <- readResult{pcm: []int16{3, 4}}
	waitSourceSamples(t, runtime, 4) // Source reader progresses while writer retries backpressure.
	close(watchStop)
	early := waitCompletion(t, runtime)
	if early.Event != bridge.ReceiverStopped(token) {
		t.Fatalf("backpressure recovery did not publish receiver stop: %+v", early)
	}
	effects, err := core.Step(early.Event)
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, effects)
	ended, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended)
	terminal := waitCompletion(t, runtime)
	if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Status != PCMHistoryComplete ||
		!reflect.DeepEqual(terminal.ReceiverPCM.Samples, []int16{1, 2, 3, 4, 7, 8}) {
		t.Fatalf("backpressure stopped source capture: %+v", terminal.ReceiverPCM)
	}
	if got := sink.drainCalls.Load(); got != 0 {
		t.Fatalf("stopped receiver sink drained %d times", got)
	}
	applySourceEffects(t, runtime, applyExpectedFailure(t, core, terminal))
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestRecoverableReceiverStopDiscoveredAtDrainRetainsCompleteSourceWithoutEarlyLabel(t *testing.T) {
	fault := errors.New("confirmed receiver stopped")
	source, sink := newSourceStub(), newSinkStub()
	source.stopTail = []int16{7, 8}
	sink.drainErr = fault
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
		return resources, nil
	})
	core, device := newCoreForSessionTest(t, "receiver-recovery-detected-at-drain")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	prepared := waitCompletion(t, runtime)
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
	waitSignal(t, source.readStarted)
	source.reads <- readResult{pcm: []int16{1, 2, 3}}
	select {
	case got := <-sink.writes:
		if !reflect.DeepEqual(got, []int16{1, 2, 3}) {
			t.Fatalf("sink received %v", got)
		}
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("source PCM did not reach the sink")
	}

	ended, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended)
	terminal := waitCompletion(t, runtime)
	if terminal.Event != bridge.SourceFailed(token) || !errors.Is(terminal.Err, fault) {
		t.Fatalf("drain-discovered receiver stop completion = %+v", terminal)
	}
	if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Token != token ||
		terminal.ReceiverPCM.Status != PCMHistoryComplete || !reflect.DeepEqual(terminal.ReceiverPCM.Samples, []int16{1, 2, 3, 7, 8}) {
		t.Fatalf("drain-discovered stop lost complete PCM: %+v", terminal.ReceiverPCM)
	}
	if !terminal.SourceFinished || !terminal.PCMReceipt.SourceStopRequested || !terminal.PCMReceipt.SourceEOF || terminal.PCMReceipt.ReceiverStoppedEarly {
		t.Fatalf("receipt mislabeled the post-release observation: %+v", terminal.PCMReceipt)
	}
	if got := sink.drainCalls.Load(); got != 1 {
		t.Fatalf("drain calls = %d, want one forced target check", got)
	}
	failureEffects := applyExpectedFailure(t, core, terminal)
	applySourceEffects(t, runtime, failureEffects)
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestRecoverableReceiverStopAtDrainRejectsUnhealthySource(t *testing.T) {
	stopFault := errors.New("confirmed receiver stopped")
	sourceFault := errors.New("source health check failed")
	baseSource, sink := newSourceStub(), newSinkStub()
	baseSource.stopTail = []int16{7, 8}
	source := &sourceHealthStub{sourceStub: baseSource}
	sink.drainErr = stopFault
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(baseSource, sink)
		resources.Source = source
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, stopFault) }
		return resources, nil
	})
	core, device := newCoreForSessionTest(t, "receiver-recovery-drain-source-health")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	prepared := waitCompletion(t, runtime)
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
	waitSignal(t, baseSource.readStarted)
	baseSource.reads <- readResult{pcm: []int16{1, 2, 3}}
	select {
	case <-sink.writes:
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("source PCM did not reach the sink")
	}
	source.setErr(sourceFault)
	ended, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended)
	terminal := waitCompletion(t, runtime)
	if terminal.Event != bridge.SourceFailed(token) || !errors.Is(terminal.Err, sourceFault) {
		t.Fatalf("unhealthy source completion = %+v", terminal)
	}
	if terminal.SourceFinished || terminal.ReceiverPCM != nil || !terminal.PCMReceipt.SourceEOF || terminal.PCMReceipt.ReceiverStoppedEarly {
		t.Fatalf("unhealthy source audio was admitted for recovery: %+v", terminal)
	}
	applySourceEffects(t, runtime, applyExpectedFailure(t, core, terminal))
	waitSignal(t, baseSource.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestPostReleaseReceiverStopAfterFullSinkAcceptanceDrainsNormally(t *testing.T) {
	fault := errors.New("confirmed receiver stopped")
	source, sink := newSourceStub(), newSinkStub()
	source.stopTail = []int16{3, 4}
	drainRelease := make(chan struct{})
	sink.drainRelease = drainRelease
	watchStop := make(chan struct{})
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
		resources.WatchReceiver = func(ctx context.Context) error {
			select {
			case <-watchStop:
				return fault
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return resources, nil
	})
	core, device := newCoreForSessionTest(t, "post-release-receiver-stop-full-drain")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	prepared := waitCompletion(t, runtime)
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
	waitSignal(t, source.readStarted)
	source.reads <- readResult{pcm: []int16{1, 2}}
	select {
	case first := <-sink.writes:
		if !reflect.DeepEqual(first, []int16{1, 2}) {
			t.Fatalf("first sink block = %v", first)
		}
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("initial source PCM did not reach the sink")
	}
	ended, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended)
	select {
	case tail := <-sink.writes:
		if !reflect.DeepEqual(tail, []int16{3, 4}) {
			t.Fatalf("final source block = %v", tail)
		}
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("final source PCM did not reach the sink")
	}
	waitSignal(t, sink.drainStarted)
	close(watchStop)
	deadline := time.Now().Add(audioSessionTestTimeout)
	lateStopObserved := func() bool {
		runtime.mu.Lock()
		active := runtime.active
		runtime.mu.Unlock()
		return active != nil && active.receiverStopState.Load() == receiverStopConfirmedAtDrain
	}
	for !lateStopObserved() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !lateStopObserved() {
		t.Fatal("post-release receiver stop was not observed before drain completed")
	}
	close(drainRelease)
	terminal := waitCompletion(t, runtime)
	if terminal.Event != bridge.SourceDrained(token) || terminal.Err != nil || terminal.ReceiverPCM != nil {
		t.Fatalf("fully accepted normal completion was recovered: %+v", terminal)
	}
	if terminal.PCMReceipt.SourceSamples != 4 || terminal.PCMReceipt.SinkSamples != 4 ||
		!terminal.PCMReceipt.SourceEOF || !terminal.PCMReceipt.SourceStopRequested || terminal.PCMReceipt.ReceiverStoppedEarly {
		t.Fatalf("normal drain receipt = %+v", terminal.PCMReceipt)
	}
	applySourceEffects(t, runtime, applyCompletion(t, core, terminal))
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestRecoverableReceiverStopRaceKeepsEarlyEventBeforeTerminal(t *testing.T) {
	for i := 0; i < 25; i++ {
		t.Run(fmt.Sprintf("iteration-%02d", i), func(t *testing.T) {
			fault := errors.New("confirmed receiver stopped")
			source, sink := newSourceStub(), newSinkStub()
			watchStop := make(chan struct{})
			runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
				resources := testResources(source, sink)
				resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
				resources.WatchReceiver = func(ctx context.Context) error {
					select {
					case <-watchStop:
						return fault
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return resources, nil
			})
			core, device := newCoreForSessionTest(t, "receiver-recovery-race")
			_, token, prepare := beginVoiceSession(t, core, device, 1)
			testutil.NoError(t, runtime.Submit(prepare))
			prepared := waitCompletion(t, runtime)
			applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
			waitSignal(t, source.readStarted)

			start := make(chan struct{})
			stopSubmitted := make(chan error, 1)
			go func() {
				<-start
				stopSubmitted <- runtime.Submit(bridge.StopSourceEffect{Token: token})
			}()
			go func() {
				<-start
				close(watchStop)
			}()
			close(start)
			testutil.NoError(t, <-stopSubmitted)

			first := waitCompletion(t, runtime)
			early := first.Event == bridge.ReceiverStopped(token)
			terminal := first
			if early {
				terminal = waitCompletion(t, runtime)
			}
			if terminal.Event != bridge.SourceFailed(token) && terminal.Event != bridge.SourceDrained(token) {
				t.Fatalf("terminal event order = first:%T terminal:%+v", first.Event, terminal)
			}
			if terminal.PCMReceipt.ReceiverStoppedEarly != early {
				t.Fatalf("terminal early-stop bit=%t, event seen=%t", terminal.PCMReceipt.ReceiverStoppedEarly, early)
			}
			if early {
				if terminal.Event != bridge.SourceFailed(token) || terminal.Err == nil || first.Err == nil || first.PCMReceipt.SourceStopRequested {
					t.Fatalf("early event was emitted after stop acceptance: %+v", first)
				}
				if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Status != PCMHistoryComplete {
					t.Fatalf("early completion did not retain complete PCM: %+v", terminal.ReceiverPCM)
				}
			} else if terminal.ReceiverPCM != nil || terminal.Event == bridge.SourceDrained(token) && terminal.Err != nil {
				t.Fatalf("post-release stop result retained recovery audio or has inconsistent error: %+v", terminal)
			}
			select {
			case extra := <-runtime.Completions():
				t.Fatalf("race emitted a late/duplicate completion: %+v", extra)
			default:
			}
		})
	}
}

func TestReceiverPCMHistoryIncompleteClearsSamples(t *testing.T) {
	history := newPCMHistory(false, false)
	history.append([]int16{3, 5, 8})
	backing := history.samples
	result := history.take(bridge.SessionToken{}, 16000, false)
	if result.Status != PCMHistorySourceIncomplete || result.Samples != nil {
		t.Fatalf("incomplete history = %+v", result)
	}
	if !reflect.DeepEqual(backing, []int16{0, 0, 0}) {
		t.Fatalf("cancelled/incomplete audio remained in backing storage: %v", backing)
	}
}

func TestReceiverPCMHistoryTransfersPartialOnlyToOptedInHistory(t *testing.T) {
	history := newPCMHistory(true, false)
	history.append([]int16{13, -21, 34})
	backing := history.samples
	result := history.takeForHistory(bridge.SessionToken{}, 16000, false)
	if result.Status != PCMHistorySourceIncomplete || !reflect.DeepEqual(result.Samples, []int16{13, -21, 34}) {
		t.Fatalf("history failure snapshot = %+v", result)
	}
	if history.samples != nil {
		t.Fatal("history retained ownership after transferring the failed recording")
	}
	clear(result.Samples)
	if !reflect.DeepEqual(backing, []int16{0, 0, 0}) {
		t.Fatalf("transferred samples remained after owner cleared them: %v", backing)
	}
}

func TestReceiverPCMHistoryClearedAfterNormalDrainAndCancellation(t *testing.T) {
	for _, mode := range []string{"normal-drain", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			source, sink := newSourceStub(), newSinkStub()
			source.stopTail = []int16{3}
			runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
				resources := testResources(source, sink)
				resources.RecoverableReceiverStop = func(error) bool { return true }
				resources.RetainRecording = true
				resources.LongHistoryAudio = mode == "normal-drain"
				resources.WatchReceiver = func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				}
				return resources, nil
			})
			core, device := newCoreForSessionTest(t, "receiver-history-clear-"+mode)
			press, token, prepare := beginVoiceSession(t, core, device, 1)
			testutil.NoError(t, runtime.Submit(prepare))
			prepared := waitCompletion(t, runtime)
			applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
			waitSignal(t, source.readStarted)
			runtime.mu.Lock()
			resource := runtime.active
			history := resource.receiverPCM
			runtime.mu.Unlock()
			if history == nil {
				t.Fatal("opted-in session did not allocate a PCM history")
			}
			wantLimit := maxReceiverPCMHistoryBytes
			if mode == "normal-drain" {
				wantLimit = maxRecordingPCMHistoryBytes
			}
			if got := history.max * 2; got != wantLimit {
				t.Fatalf("runtime PCM byte limit = %d, want %d", got, wantLimit)
			}
			source.reads <- readResult{pcm: []int16{1, 2}}
			select {
			case <-sink.writes:
			case <-time.After(audioSessionTestTimeout):
				t.Fatal("source PCM did not reach sink")
			}
			waitSourceSamples(t, runtime, 2)
			if mode == "cancel" {
				cancelled, err := core.Step(bridge.RouteAvailable(false))
				testutil.NoError(t, err)
				applySourceEffects(t, runtime, cancelled)
			} else {
				ended, err := core.Step(bridge.VoiceEnded(press))
				testutil.NoError(t, err)
				applySourceEffects(t, runtime, ended)
				drained := waitCompletion(t, runtime)
				if drained.Event != bridge.SourceDrained(token) || drained.Err != nil || drained.ReceiverPCM != nil || drained.Recording == nil ||
					drained.Recording.Status != PCMHistoryComplete || !reflect.DeepEqual(drained.Recording.Samples, []int16{1, 2, 3}) {
					t.Fatalf("normal drain exposed receiver recovery PCM: %+v", drained)
				}
				applySourceEffects(t, runtime, applyCompletion(t, core, drained))
			}
			select {
			case <-resource.done:
			case <-time.After(audioSessionTestTimeout):
				t.Fatal("resource cleanup did not finish")
			}
			history.mu.Lock()
			remaining := len(history.samples)
			released := history.released
			storage := append([]int16(nil), history.samples...)
			history.mu.Unlock()
			if !released || remaining != 0 || len(storage) != 0 {
				t.Fatalf("history survived %s: released=%t samples=%d", mode, released, remaining)
			}
		})
	}
}

func TestRecoverableReceiverStopAfterPreparedBeforeGateOpenRetainsSource(t *testing.T) {
	fault := errors.New("confirmed receiver stopped right after readiness")
	source, sink := newSourceStub(), newSinkStub()
	source.stopTail = []int16{7, 8}
	watchRan := make(chan struct{}, 1)
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.WaitReceiver = func(context.Context) error { return nil }
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
		resources.WatchReceiver = func(context.Context) error {
			select {
			case watchRan <- struct{}{}:
			default:
			}
			return fault
		}
		return resources, nil
	})

	core, device := newCoreForSessionTest(t, "receiver-watch-before-gate")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	prepared := waitCompletion(t, runtime)
	if prepared.Err != nil || prepared.Event != bridge.SourcePrepared(token, resourceID) {
		t.Fatalf("SourcePrepared completion = %+v", prepared)
	}
	// Give any prematurely started watcher a deterministic chance to execute
	// before Core submits OpenGateEffect (modeling main-thread dispatch latency).
	select {
	case <-watchRan:
	case <-time.After(20 * time.Millisecond):
	}
	applySourceEffects(t, runtime, applyCompletion(t, core, prepared))
	waitSignal(t, source.readStarted)

	early := waitCompletion(t, runtime)
	if early.Event != bridge.ReceiverStopped(token) || !errors.Is(early.Err, fault) {
		t.Fatalf("pre-gate recoverable receiver stop aborted healthy source: %+v", early)
	}
	if source.closeCalls.Load() != 0 {
		t.Fatalf("healthy source closed before physical release: closes=%d", source.closeCalls.Load())
	}
	effects, err := core.Step(early.Event)
	testutil.NoError(t, err)
	if !hasAudioEffect[bridge.KeyUpEffect](effects) {
		t.Fatalf("receiver stop did not release target shortcut: %#v", effects)
	}
	testutil.NoError(t, applySourceEffectsResult(runtime, effects))

	source.reads <- readResult{pcm: []int16{1, 2, 3}}
	waitSourceSamples(t, runtime, 3)

	ended, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	testutil.NoError(t, applySourceEffectsResult(runtime, ended))
	terminal := waitCompletion(t, runtime)
	if terminal.Event != bridge.SourceFailed(token) || !errors.Is(terminal.Err, fault) || !terminal.SourceFinished {
		t.Fatalf("terminal recovery completion = %+v", terminal)
	}
	if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Status != PCMHistoryComplete ||
		!reflect.DeepEqual(terminal.ReceiverPCM.Samples, []int16{1, 2, 3, 7, 8}) {
		t.Fatalf("terminal PCM recovery = %+v, want [1 2 3 7 8]", terminal.ReceiverPCM)
	}
	if sink.writeCalls.Load() != 0 || sink.drainCalls.Load() != 0 {
		t.Fatalf("stopped sink was written or drained: writes=%d drains=%d", sink.writeCalls.Load(), sink.drainCalls.Load())
	}
	applySourceEffects(t, runtime, applyExpectedFailure(t, core, terminal))
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func TestPostReleaseReceiverStopCancelsSinkBackpressureAndRetainsCompleteSource(t *testing.T) {
	fault := errors.New("confirmed receiver stopped after release")
	source, sink := newSourceStub(), newSinkStub()
	source.reads = make(chan readResult, 16)
	source.stopTail = []int16{13}
	watchStop := make(chan struct{})
	runtime := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		resources := testResources(source, sink)
		resources.RecoverableReceiverStop = func(err error) bool { return errors.Is(err, fault) }
		resources.WatchReceiver = func(ctx context.Context) error {
			select {
			case <-watchStop:
				return fault
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return resources, nil
	})

	core, device := newCoreForSessionTest(t, "post-release-backpressure")
	press, token, prepare := beginVoiceSession(t, core, device, 1)
	testutil.NoError(t, runtime.Submit(prepare))
	applySourceEffects(t, runtime, applyCompletion(t, core, waitCompletion(t, runtime)))
	waitSignal(t, source.readStarted)

	source.reads <- readResult{pcm: []int16{1, 2}}
	select {
	case <-sink.writes:
	case <-time.After(audioSessionTestTimeout):
		t.Fatal("initial PCM did not reach sink")
	}

	sink.writeMu.Lock()
	sink.defaultWriteErr = audiooutput.ErrBackpressure
	sink.writeMu.Unlock()

	// Queue ten realistic 20 ms (320-sample) tail blocks while the sink is
	// stalled in backpressure, then end the physical press and report the
	// post-release receiver stop.
	var want []int16
	want = append(want, 1, 2)
	for block := 0; block < 10; block++ {
		pcm := make([]int16, 320)
		pcm[0] = int16(block + 3)
		want = append(want, pcm...)
		source.reads <- readResult{pcm: pcm}
	}
	want = append(want, source.stopTail...)
	waitSourceSamples(t, runtime, 2+10*320)

	ended, err := core.Step(bridge.VoiceEnded(press))
	testutil.NoError(t, err)
	applySourceEffects(t, runtime, ended)
	waitSignal(t, source.stopStarted)
	close(watchStop)

	terminal := waitCompletion(t, runtime)
	if terminal.Event != bridge.SourceFailed(token) || !errors.Is(terminal.Err, fault) || !terminal.SourceFinished {
		t.Fatalf("post-release backpressure stall aborted healthy source: %+v", terminal)
	}
	if terminal.ReceiverPCM == nil || terminal.ReceiverPCM.Status != PCMHistoryComplete ||
		!reflect.DeepEqual(terminal.ReceiverPCM.Samples, want) {
		t.Fatalf("post-release recovery PCM status=%v len=%d, want complete len=%d",
			terminal.ReceiverPCM, len(terminal.ReceiverPCM.Samples), len(want))
	}
	if !terminal.PCMReceipt.SourceEOF || !terminal.PCMReceipt.SourceStopRequested || terminal.PCMReceipt.ReceiverStoppedEarly {
		t.Fatalf("post-release receipt = %+v", terminal.PCMReceipt)
	}
	applySourceEffects(t, runtime, applyExpectedFailure(t, core, terminal))
	waitSignal(t, source.closeStart)
	waitSignal(t, sink.closeStart)
}

func waitSourceSamples(t *testing.T, runtime *Runtime, want uint64) {
	t.Helper()
	timer := time.NewTimer(audioSessionTestTimeout)
	defer timer.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		runtime.mu.Lock()
		active := runtime.active
		var got uint64
		if active != nil {
			got = active.sourceSamples.Load()
		}
		runtime.mu.Unlock()
		if got >= want {
			return
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			t.Fatalf("source samples = %d, want at least %d", got, want)
		}
	}
}

func applySourceEffectsResult(runtime *Runtime, effects []bridge.Effect) error {
	for _, effect := range effects {
		switch effect.(type) {
		case bridge.OpenGateEffect, bridge.StopSourceEffect, bridge.CloseGateEffect, bridge.DisposeResourceEffect:
			if err := runtime.Submit(effect); err != nil {
				return err
			}
		}
	}
	return nil
}
