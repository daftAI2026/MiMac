package applecaptions

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/applespeech"
)

type fakeSink struct {
	mu sync.Mutex

	partial      func(string, string)
	writes       chan []int16
	writeStarted chan struct{}
	writeGate    <-chan struct{}
	writeErr     error
	closeErrors  []error
	closeCalls   atomic.Int32
}

func newFakeSink() *fakeSink {
	return &fakeSink{writes: make(chan []int16, 256)}
}

func (s *fakeSink) TryWrite(samples []int16) error {
	if s.writeStarted != nil {
		select {
		case s.writeStarted <- struct{}{}:
		default:
		}
	}
	if s.writeGate != nil {
		<-s.writeGate
	}
	if s.writeErr != nil {
		return s.writeErr
	}
	copyOfSamples := append([]int16(nil), samples...)
	s.writes <- copyOfSamples
	return nil
}

func (s *fakeSink) SetPartialHandler(handler func(string, string)) error {
	s.mu.Lock()
	s.partial = handler
	s.mu.Unlock()
	return nil
}

func (s *fakeSink) Close() error {
	s.closeCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.closeErrors) == 0 {
		return nil
	}
	err := s.closeErrors[0]
	s.closeErrors = s.closeErrors[1:]
	return err
}

func (s *fakeSink) partialHandler() func(string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.partial
}

func TestNewAndEligibilityDoNotStartRecognizerBeforeFirstEligiblePCM(t *testing.T) {
	var probes, opens atomic.Int32
	sink := newFakeSink()
	c := newConsumer(context.Background(), "unused", "zh-CN", nil,
		func(string) ([]applespeech.Locale, error) {
			probes.Add(1)
			return []applespeech.Locale{{Identifier: "zh-CN", Installed: true}}, nil
		},
		func(context.Context, applespeech.Config) (speechSink, error) {
			opens.Add(1)
			return sink, nil
		},
	)

	c.SetEligible(false) // Initial false does not retire a dormant Consumer.
	c.Observe([]int16{7}, time.Now())
	if probes.Load() != 0 || opens.Load() != 0 {
		t.Fatal("ineligible observer touched Apple Speech")
	}
	c.SetEligible(true)
	if probes.Load() != 0 || opens.Load() != 0 {
		t.Fatal("arming eligibility performed native setup before PCM")
	}
	c.Observe([]int16{7, 8}, time.Now())
	if got := <-sink.writes; len(got) != 2 || got[0] != 7 || got[1] != 8 {
		t.Fatalf("first PCM block = %v", got)
	}
	c.Stop(KeyReleased)
	if err := c.Wait(waitContext(t)); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if probes.Load() != 1 || opens.Load() != 1 {
		t.Fatalf("probe/open calls = %d/%d, want 1/1", probes.Load(), opens.Load())
	}
	if got := c.Reason(); got != KeyReleased {
		t.Fatalf("Stop reason = %v, want KeyReleased", got)
	}
}

func TestObserveCopiesPCMAndNeverEnablesAssetInstallation(t *testing.T) {
	sink := newFakeSink()
	var gotConfig applespeech.Config
	c := newTestConsumer(t, sink, func(_ context.Context, cfg applespeech.Config) (speechSink, error) {
		gotConfig = cfg
		return sink, nil
	})
	c.SetEligible(true)
	samples := []int16{11, 22, 33}
	c.Observe(samples, time.Now())
	samples[0] = 999
	got := <-sink.writes
	if got[0] != 11 {
		t.Fatalf("source mutation changed copied PCM: %v", got)
	}
	c.Stop(Disabled)
	if err := c.Wait(waitContext(t)); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if gotConfig.SampleRate != applespeech.RequiredSampleRate || !gotConfig.EnablePartials || gotConfig.InstallAssets {
		t.Fatalf("unsafe recognizer config: %+v", gotConfig)
	}
}

func TestUninstalledLocaleDoesNotOpenRecognizer(t *testing.T) {
	var opens atomic.Int32
	c := newConsumer(context.Background(), "unused", "zh-CN", nil,
		func(string) ([]applespeech.Locale, error) {
			return []applespeech.Locale{{Identifier: "zh-CN", Installed: false}}, nil
		},
		func(context.Context, applespeech.Config) (speechSink, error) {
			opens.Add(1)
			return newFakeSink(), nil
		},
	)
	c.SetEligible(true)
	c.Observe([]int16{1}, time.Now())
	if err := c.Wait(waitContext(t)); !errors.Is(err, ErrLocaleNotInstalled) {
		t.Fatalf("Wait error = %v, want ErrLocaleNotInstalled", err)
	}
	if opens.Load() != 0 {
		t.Fatalf("open called %d times for uninstalled locale", opens.Load())
	}
	assertDone(t, c.Done())
}

func TestPublishedCaptionIsClearedAfterInFlightCallbackAndCannotReturn(t *testing.T) {
	sink := newFakeSink()
	entered := make(chan struct{})
	release := make(chan struct{})
	events := make(chan [2]string, 4)
	c := newConsumer(context.Background(), "unused", "zh-CN", func(stable, tentative string) {
		if stable != "" || tentative != "" {
			close(entered)
			<-release
		}
		events <- [2]string{stable, tentative}
	},
		func(string) ([]applespeech.Locale, error) {
			return []applespeech.Locale{{Identifier: "zh-CN", Installed: true}}, nil
		},
		func(context.Context, applespeech.Config) (speechSink, error) { return sink, nil },
	)
	c.SetEligible(true)
	c.Observe([]int16{1}, time.Now())
	<-sink.writes
	handler := waitPartialHandler(t, sink)
	partialDone := make(chan struct{})
	go func() {
		handler("volatile caption", "")
		close(partialDone)
	}()
	<-entered
	stopDone := make(chan struct{})
	go func() {
		c.Stop(Disabled)
		close(stopDone)
	}()
	waitForState(t, c, stateStopping)
	close(release)
	<-partialDone
	<-stopDone
	assertDone(t, c.Done())

	if got := <-events; got != [2]string{"volatile caption", ""} {
		t.Fatalf("first caption event = %v", got)
	}
	if got := <-events; got != [2]string{"", ""} {
		t.Fatalf("clear event = %v", got)
	}
	handler("late caption", "")
	select {
	case got := <-events:
		t.Fatalf("late callback overrode stop tombstone: %v", got)
	default:
	}
}

func TestKeyReleaseKeepsLastPublishedCaptionForSessionDrain(t *testing.T) {
	sink := newFakeSink()
	events := make(chan [2]string, 4)
	c := newConsumer(context.Background(), "unused", "zh-CN", func(stable, tentative string) {
		events <- [2]string{stable, tentative}
	},
		func(string) ([]applespeech.Locale, error) {
			return []applespeech.Locale{{Identifier: "zh-CN", Installed: true}}, nil
		},
		func(context.Context, applespeech.Config) (speechSink, error) { return sink, nil },
	)
	c.SetEligible(true)
	c.Observe([]int16{1}, time.Now())
	<-sink.writes
	handler := waitPartialHandler(t, sink)
	handler("last preview", "")
	if got := <-events; got != [2]string{"last preview", ""} {
		t.Fatalf("caption event = %v", got)
	}

	c.Stop(KeyReleased)
	if err := c.Wait(waitContext(t)); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got := c.Reason(); got != KeyReleased {
		t.Fatalf("Stop reason = %v, want KeyReleased", got)
	}
	select {
	case got := <-events:
		t.Fatalf("key release cleared the drain preview: %v", got)
	default:
	}
	handler("late after release", "")
	select {
	case got := <-events:
		t.Fatalf("stopped consumer accepted a late partial: %v", got)
	default:
	}
}

func TestNoClearIsSentWhenThisConsumerNeverPublished(t *testing.T) {
	events := make(chan [2]string, 2)
	c := newTestConsumer(t, newFakeSink(), nil)
	c.publish = func(stable, tentative string) {
		events <- [2]string{stable, tentative}
	}
	c.SetEligible(true)
	c.Stop(Disabled)
	if got := c.Reason(); got != Disabled {
		t.Fatalf("reason = %v, want Disabled", got)
	}
	select {
	case got := <-events:
		t.Fatalf("cleared unrelated text without publishing: %v", got)
	default:
	}
}

func TestObserveStaysNonblockingWhenSidecarQueueOverflows(t *testing.T) {
	sink := newFakeSink()
	sink.writeStarted = make(chan struct{}, 1)
	writeGate := make(chan struct{})
	sink.writeGate = writeGate
	c := newTestConsumer(t, sink, nil)
	c.SetEligible(true)
	c.Observe(make([]int16, 320), time.Now())
	select {
	case <-sink.writeStarted:
	case <-time.After(time.Second):
		t.Fatal("recognizer did not start writing")
	}

	var overflowed bool
	for i := 0; i < maxPendingBlocks+8; i++ {
		started := time.Now()
		c.Observe(make([]int16, 320), time.Now())
		if time.Since(started) > 50*time.Millisecond {
			t.Fatalf("Observe took %s while recognizer was blocked", time.Since(started))
		}
		if c.state.Load() == stateStopping || c.state.Load() == stateStopped {
			overflowed = true
			break
		}
	}
	if !overflowed {
		t.Fatal("expected bounded sidecar queue to stop itself")
	}
	close(writeGate)
	if err := c.Wait(waitContext(t)); !errors.Is(err, ErrPendingOverflow) {
		t.Fatalf("Wait error = %v, want ErrPendingOverflow", err)
	}
	if got := sink.closeCalls.Load(); got != 1 {
		t.Fatalf("Close calls = %d, want 1", got)
	}
	assertDone(t, c.Done())
}

func TestReleaseCancellationDoesNotBecomeRecognizerFailure(t *testing.T) {
	sink := newFakeSink()
	sink.writeStarted = make(chan struct{}, 1)
	writeGate := make(chan struct{})
	sink.writeGate = writeGate
	sink.writeErr = context.Canceled
	c := newTestConsumer(t, sink, nil)
	c.SetEligible(true)
	c.Observe([]int16{1}, time.Now())
	select {
	case <-sink.writeStarted:
	case <-time.After(time.Second):
		t.Fatal("recognizer write did not start")
	}
	stopDone := make(chan struct{})
	go func() {
		c.Stop(KeyReleased)
		close(stopDone)
	}()
	waitForState(t, c, stateStopping)
	close(writeGate)
	<-stopDone
	if err := c.Wait(waitContext(t)); err != nil {
		t.Fatalf("normal release returned error: %v", err)
	}
	if err := c.Err(); err != nil {
		t.Fatalf("normal release polluted session error: %v", err)
	}
	if got := c.Reason(); got != KeyReleased {
		t.Fatalf("reason = %v, want KeyReleased", got)
	}
}

func TestRecognizerWriteFailureRemainsVisible(t *testing.T) {
	sink := newFakeSink()
	sink.writeErr = errors.New("recognizer feed failed")
	c := newTestConsumer(t, sink, nil)
	c.SetEligible(true)
	c.Observe([]int16{1}, time.Now())
	err := c.Wait(waitContext(t))
	if err == nil || !strings.Contains(err.Error(), "recognizer feed failed") {
		t.Fatalf("Wait error = %v, want recognizer feed failure", err)
	}
	if got := c.Reason(); got != Failure {
		t.Fatalf("reason = %v, want Failure", got)
	}
	assertDone(t, c.Done())
}

func TestParentCancellationStopsActiveConsumerWithoutFailure(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	sink := newFakeSink()
	c := newConsumer(parent, "unused", "zh-CN", nil,
		func(string) ([]applespeech.Locale, error) {
			return []applespeech.Locale{{Identifier: "zh-CN", Installed: true}}, nil
		},
		func(context.Context, applespeech.Config) (speechSink, error) { return sink, nil },
	)
	c.SetEligible(true)
	c.Observe([]int16{1}, time.Now())
	<-sink.writes
	cancel()
	if err := c.Wait(waitContext(t)); err != nil {
		t.Fatalf("canceled session returned error: %v", err)
	}
	if c.Err() != nil {
		t.Fatalf("canceled session recorded error: %v", c.Err())
	}
	if got := c.Reason(); got != Canceled {
		t.Fatalf("reason = %v, want Canceled", got)
	}
	assertDone(t, c.Done())
}

func TestCleanupPendingRetriesButTerminalCloseErrorDoesNotLoop(t *testing.T) {
	t.Run("cleanup pending", func(t *testing.T) {
		sink := newFakeSink()
		sink.closeErrors = []error{fmt.Errorf("wait: %w", applespeech.ErrCleanupPending), nil}
		c := newTestConsumer(t, sink, nil)
		c.SetEligible(true)
		c.Observe([]int16{1}, time.Now())
		<-sink.writes
		c.Stop(KeyReleased)
		if err := c.Wait(waitContext(t)); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if got := sink.closeCalls.Load(); got != 2 {
			t.Fatalf("Close calls = %d, want 2", got)
		}
		assertDone(t, c.Done())
	})

	t.Run("terminal error", func(t *testing.T) {
		sink := newFakeSink()
		sink.closeErrors = []error{errors.New("terminal close failure")}
		c := newTestConsumer(t, sink, nil)
		c.SetEligible(true)
		c.Observe([]int16{1}, time.Now())
		<-sink.writes
		c.Stop(KeyReleased)
		err := c.Wait(waitContext(t))
		if err == nil || !strings.Contains(err.Error(), "terminal close failure") {
			t.Fatalf("Wait error = %v, want terminal close failure", err)
		}
		if got := sink.closeCalls.Load(); got != 1 {
			t.Fatalf("Close calls = %d, want one terminal attempt", got)
		}
		assertDone(t, c.Done())
	})
}

// TestNativeCaptionConsumer is an opt-in offline integration test. It feeds a
// caller-provided synthetic PCM fixture and logs counts only; it never drains,
// reads final text, opens a microphone, or installs assets.
func TestNativeCaptionConsumer(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Apple Speech integration requires macOS")
	}
	libraryPath := strings.TrimSpace(os.Getenv("MIMAC_CAPTION_LIBRARY"))
	pcmPath := strings.TrimSpace(os.Getenv("MIMAC_CAPTION_PCM"))
	if libraryPath == "" || pcmPath == "" {
		t.Skip("set MIMAC_CAPTION_LIBRARY and MIMAC_CAPTION_PCM for offline native integration")
	}
	locales, err := applespeech.SupportedLocales(libraryPath)
	if err != nil {
		t.Fatalf("read installed Apple Speech locales: %v", err)
	}
	installed := false
	for _, locale := range locales {
		if locale.Identifier == "zh-CN" && locale.Installed {
			installed = true
		}
	}
	if !installed {
		t.Skip("zh-CN Apple Speech assets are not installed; no installation was requested")
	}

	pcmBytes, err := os.ReadFile(pcmPath)
	if err != nil {
		t.Fatalf("read synthetic PCM fixture: %v", err)
	}
	if len(pcmBytes) == 0 || len(pcmBytes)%2 != 0 {
		t.Fatalf("PCM fixture must contain whole s16le samples, got %d bytes", len(pcmBytes))
	}
	samples := make([]int16, len(pcmBytes)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(pcmBytes[i*2 : i*2+2]))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	slot := NewRecognizerSlot()
	var retired []*Consumer
	for round := 1; round <= 3; round++ {
		var updates, nonempty atomic.Int64
		c := slot.NewConsumer(ctx, libraryPath, "zh-CN", func(stable, tentative string) {
			updates.Add(1)
			if stable != "" || tentative != "" {
				nonempty.Add(1)
			}
		})
		c.SetEligible(true)
		for offset := 0; offset < len(samples); offset += 320 {
			end := min(offset+320, len(samples))
			c.Observe(samples[offset:end], time.Now())
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(250 * time.Millisecond)
		if err := c.Err(); err != nil {
			t.Fatalf("round %d consumer failed before stop: %v", round, err)
		}
		if nonempty.Load() == 0 {
			t.Fatalf("round %d produced no nonempty partial update", round)
		}
		c.Stop(KeyReleased)
		retired = append(retired, c)
		t.Logf("native quick press %d: %d source samples, %d partial callbacks (%d nonempty)", round, len(samples), updates.Load(), nonempty.Load())
	}
	for _, c := range retired {
		if err := c.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func newTestConsumer(t *testing.T, sink *fakeSink, open speechOpen) *Consumer {
	t.Helper()
	if open == nil {
		open = func(context.Context, applespeech.Config) (speechSink, error) { return sink, nil }
	}
	return newConsumer(context.Background(), "unused", "zh-CN", nil,
		func(string) ([]applespeech.Locale, error) {
			return []applespeech.Locale{{Identifier: "zh-CN", Installed: true}}, nil
		}, open)
}

func waitContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func waitPartialHandler(t *testing.T, sink *fakeSink) func(string, string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if handler := sink.partialHandler(); handler != nil {
			return handler
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("partial handler was not installed")
	return nil
}

func waitForState(t *testing.T, c *Consumer, state uint32) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if c.state.Load() == state {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("state = %d, want %d", c.state.Load(), state)
}

func assertDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Done did not close")
	}
}

func TestRapidPressKeepsFirstSamplesWhilePreviousRecognizerCloses(t *testing.T) {
	slot := NewRecognizerSlot()
	firstSink, nextSink := newFakeSink(), newFakeSink()
	firstSink.closeErrors = []error{applespeech.ErrCleanupPending}
	first, next := newTestConsumer(t, firstSink, nil), newTestConsumer(t, nextSink, nil)
	first.slot, next.slot = slot, slot
	first.SetEligible(true)
	first.Observe([]int16{1}, time.Now())
	select {
	case <-firstSink.writes:
	case <-waitContext(t).Done():
		t.Fatal("first recognizer did not receive PCM")
	}
	first.Stop(KeyReleased)
	next.SetEligible(true)
	next.Observe([]int16{2}, time.Now())
	next.Observe([]int16{3}, time.Now())
	for _, expected := range []int16{2, 3} {
		select {
		case got := <-nextSink.writes:
			if len(got) != 1 || got[0] != expected || firstSink.closeCalls.Load() != 2 {
				t.Fatalf("expected sample %d after first close, got %v; close calls %d", expected, got, firstSink.closeCalls.Load())
			}
		case <-waitContext(t).Done():
			t.Fatal("second recognizer lost the start of its press")
		}
	}
	next.Stop(KeyReleased)
	if err := next.Wait(waitContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := slot.WaitIdle(waitContext(t)); err != nil {
		t.Fatal(err)
	}
}
