package main

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"mimac.local/mimac/internal/adapters/applespeech"
)

func TestTranscribeInterruptedLocallyReplaysWholePCMAndCloses(t *testing.T) {
	samples := make([]int16, applespeech.MaxBlockSamples+17)
	for index := range samples {
		samples[index] = int16(index - 2000)
	}
	var events []string
	session := &interruptedSpeechSessionStub{
		text:          "complete synthetic sentence",
		queueFullOnce: true,
		events:        &events,
	}
	cfg := applespeech.Config{LibraryPath: "/fixture/libMiMacSpeech.dylib", Locale: "zh-CN", SampleRate: 16000}
	text, err := transcribeInterruptedWithSession(context.Background(), cfg, samples, func(_ context.Context, got applespeech.Config) (interruptedSpeechSession, error) {
		if got != cfg || got.InstallAssets {
			t.Fatalf("recognizer configuration did not preserve the explicit local-only request")
		}
		return session, nil
	})
	if err != nil {
		t.Fatalf("transcribe complete PCM: %v", err)
	}
	if text != session.text {
		t.Fatalf("final text mismatch: got_bytes=%d expected_bytes=%d", len(text), len(session.text))
	}
	var replayed []int16
	for _, block := range session.accepted {
		replayed = append(replayed, block...)
	}
	if len(replayed) != len(samples) {
		t.Fatalf("replayed sample count=%d want=%d", len(replayed), len(samples))
	}
	for index := range samples {
		if replayed[index] != samples[index] {
			t.Fatalf("PCM order/content differs at sample index %d", index)
		}
	}
	if got, want := strings.Join(events, ","), "write,write,drain,final,close"; got != want {
		t.Fatalf("session order=%s want=%s", got, want)
	}
}

func TestTranscribeInterruptedLocallyCancellationStopsReplayAndCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	samples := make([]int16, applespeech.MaxBlockSamples+1)
	samples[0] = 1
	session := &interruptedSpeechSessionStub{
		queueFullOnce: true,
		onQueueFull:   cancel,
	}
	called := false
	text, err := transcribeInterruptedWithSession(ctx, applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, samples,
		func(context.Context, applespeech.Config) (interruptedSpeechSession, error) {
			called = true
			return session, nil
		})
	if !called || text != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled transcription: called=%t text_bytes=%d err=%v", called, len(text), err)
	}
	if session.drainCalls != 0 || session.finalCalls != 0 || !session.closed {
		t.Fatalf("cancelled session lifecycle: drains=%d finals=%d closed=%t", session.drainCalls, session.finalCalls, session.closed)
	}
}

func TestTranscribeInterruptedLocallyClosesPartialOpenAndReturnsError(t *testing.T) {
	marker := errors.New("synthetic open failure")
	session := &interruptedSpeechSessionStub{}
	text, err := transcribeInterruptedWithSession(context.Background(), applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, []int16{1},
		func(context.Context, applespeech.Config) (interruptedSpeechSession, error) { return session, marker })
	if text != "" || !errors.Is(err, marker) || !session.closed || session.drainCalls != 0 {
		t.Fatalf("partial open cleanup: text_bytes=%d err=%v closed=%t drains=%d", len(text), err, session.closed, session.drainCalls)
	}
}

func TestTranscribeInterruptedLocallyRejectsInvalidInputBeforeOpen(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
		cfg  applespeech.Config
		pcm  []int16
		want error
	}{
		{name: "cancelled", ctx: cancelledInterruptedContext(), cfg: applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, pcm: []int16{1}, want: context.Canceled},
		{name: "wrong rate", ctx: context.Background(), cfg: applespeech.Config{Locale: "zh-CN", SampleRate: 8000}, pcm: []int16{1}, want: applespeech.ErrSampleRate},
		{name: "empty", ctx: context.Background(), cfg: applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, want: errInterruptedTranscriptionEmpty},
		{name: "digital silence", ctx: context.Background(), cfg: applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, pcm: make([]int16, 14640), want: errInterruptedTranscriptionNoText},
		{name: "exceeds retained limit", ctx: context.Background(), cfg: applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, pcm: make([]int16, interruptedTranscriptionMaxSamples+1), want: errInterruptedTranscriptionTooLarge},
		{name: "unspecified locale", ctx: context.Background(), cfg: applespeech.Config{SampleRate: 16000}, pcm: []int16{1}, want: applespeech.ErrInvalidLocale},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			opened := false
			_, err := transcribeInterruptedWithSession(test.ctx, test.cfg, test.pcm, func(context.Context, applespeech.Config) (interruptedSpeechSession, error) {
				opened = true
				return &interruptedSpeechSessionStub{}, nil
			})
			if opened || !errors.Is(err, test.want) {
				t.Fatalf("validation opened=%t err=%v want=%v", opened, err, test.want)
			}
		})
	}
}

func TestTranscribeInterruptedLocallyRejectsEmptyFinalText(t *testing.T) {
	session := &interruptedSpeechSessionStub{text: " \n"}
	text, err := transcribeInterruptedWithSession(context.Background(), applespeech.Config{Locale: "zh-CN", SampleRate: 16000}, []int16{1},
		func(context.Context, applespeech.Config) (interruptedSpeechSession, error) { return session, nil })
	if text != "" || !errors.Is(err, errInterruptedTranscriptionNoText) || !session.closed {
		t.Fatalf("empty final result: text_bytes=%d err=%v closed=%t", len(text), err, session.closed)
	}
}

func TestInterruptedSpeechCleanupPendingWaitsAndRetriesSession(t *testing.T) {
	session := &interruptedSpeechSessionStub{closeResults: []error{applespeech.ErrCleanupPending, nil}, closedCh: make(chan struct{})}
	if err := closeInterruptedSpeechSession(session); err != nil {
		t.Fatalf("close after pending retry=%v", err)
	}
	if !session.closed || session.closeCalls != 2 {
		t.Fatalf("cleanup closed=%t close_calls=%d want true/2", session.closed, session.closeCalls)
	}
}

func TestNativeInterruptedTranscriptionSyntheticPhrase(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native Apple Speech requires macOS")
	}
	libraryPath := strings.TrimSpace(os.Getenv("MIMAC_INTERRUPTED_SPEECH_LIBRARY"))
	pcmPath := strings.TrimSpace(os.Getenv("MIMAC_INTERRUPTED_SPEECH_PCM"))
	locale := os.Getenv("MIMAC_INTERRUPTED_SPEECH_LOCALE")
	expected := os.Getenv("MIMAC_INTERRUPTED_SPEECH_EXPECTED")
	if libraryPath == "" || pcmPath == "" || locale == "" || expected == "" {
		t.Skip("set MIMAC_INTERRUPTED_SPEECH_LIBRARY, _PCM, _LOCALE, and _EXPECTED for local synthetic replay")
	}
	pcmBytes, err := os.ReadFile(pcmPath)
	if err != nil {
		t.Fatalf("read task-owned synthetic PCM: %v", err)
	}
	if len(pcmBytes) == 0 || len(pcmBytes)%2 != 0 {
		t.Fatalf("synthetic PCM must be non-empty s16le; byte_count=%d", len(pcmBytes))
	}
	samples := make([]int16, len(pcmBytes)/2)
	for index := range samples {
		samples[index] = int16(binary.LittleEndian.Uint16(pcmBytes[index*2 : index*2+2]))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	text, err := transcribeInterruptedLocally(ctx, libraryPath, locale, applespeech.RequiredSampleRate, samples)
	if err != nil {
		t.Fatalf("native interrupted transcription failed: %v", err)
	}
	if normalizeInterruptedSyntheticText(text) != normalizeInterruptedSyntheticText(expected) {
		t.Fatalf("native result did not match the whole synthetic phrase: got_bytes=%d expected_bytes=%d", len(text), len(expected))
	}
	t.Logf("native interrupted transcription passed: locale_explicit=true install_assets=false pcm_samples=%d final_utf8_bytes=%d whole_phrase_match=true", len(samples), len(text))
}

func normalizeInterruptedSyntheticText(value string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			return char
		}
		return -1
	}, value)
}

func cancelledInterruptedContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

type interruptedSpeechSessionStub struct {
	mu            sync.Mutex
	text          string
	accepted      [][]int16
	queueFullOnce bool
	onQueueFull   func()
	drainCalls    int
	finalCalls    int
	closed        bool
	closeResults  []error
	closeCalls    int
	events        *[]string
	closedCh      chan struct{}
}

func (s *interruptedSpeechSessionStub) TryWrite(samples []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queueFullOnce {
		s.queueFullOnce = false
		if s.onQueueFull != nil {
			s.onQueueFull()
		}
		return applespeech.ErrQueueFull
	}
	s.accepted = append(s.accepted, append([]int16(nil), samples...))
	if s.events != nil {
		*s.events = append(*s.events, "write")
	}
	return nil
}

func (s *interruptedSpeechSessionStub) Drain(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drainCalls++
	if s.events != nil {
		*s.events = append(*s.events, "drain")
	}
	return nil
}

func (s *interruptedSpeechSessionStub) FinalText() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finalCalls++
	if s.events != nil {
		*s.events = append(*s.events, "final")
	}
	return s.text, nil
}

func (s *interruptedSpeechSessionStub) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeCalls++
	if s.events != nil {
		*s.events = append(*s.events, "close")
	}
	if len(s.closeResults) != 0 {
		err := s.closeResults[0]
		s.closeResults = s.closeResults[1:]
		if err != nil {
			return err
		}
	}
	if !s.closed {
		s.closed = true
		if s.closedCh != nil {
			close(s.closedCh)
		}
	}
	return nil
}
