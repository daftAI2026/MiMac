// [INPUT] Keyboard edges, replay PCM and an authenticated loopback Hex server.
// [OUTPUT] Gesture, fence, startup, settlement and stale callback regressions.
// [POS] Shared audio host with synthetic input and editor.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

type keyboardHexServer struct {
	entered, resume                     chan struct{}
	creates, cancels, finishes, readers atomic.Int32
	mu                                  sync.Mutex
	pcm                                 []int16
}

func newKeyboardHex(t *testing.T, mode string) (*micFixture, *keyboardHexServer) {
	t.Helper()
	h := &keyboardHexServer{entered: make(chan struct{}), resume: make(chan struct{})}
	const token = "hex_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const owner = "hex_abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Path != "/streams" && r.Header.Get("X-Hex-Stream-Token") != owner {
			t.Error("missing credentials")
			http.Error(w, "unauthorized", 401)
			return
		}
		gate := func(phase string) {
			if h.creates.Load() == 1 && (mode == "slow_"+phase || mode == "timeout_"+phase || mode == "error" && phase == "ready") {
				close(h.entered)
				select {
				case <-h.resume:
				case <-r.Context().Done():
				case <-t.Context().Done():
				}
			}
		}
		switch r.URL.Path {
		case "/streams":
			h.creates.Add(1)
			var cfg struct {
				SampleFormat string
				SampleRate   int
			}
			if json.NewDecoder(r.Body).Decode(&cfg) != nil || cfg.SampleFormat != "s16le" || cfg.SampleRate != 16000 {
				t.Error("bad PCM format")
			}
			gate("create")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"id":9,"ownerToken":"%s","sampleRate":16000,"sampleFormat":"s16le","partials":true}`, owner)
		case "/streams/9/events":
			h.readers.Add(1)
			defer h.readers.Add(-1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			gate("ready")
			if mode == "error" && h.creates.Load() == 1 {
				io.WriteString(w, `data: {"type":"error","code":"model-not-loaded"}`+"\n\n")
				return
			}
			io.WriteString(w, `data: {"type":"ready","id":9,"partials":true}`+"\n\n")
			io.WriteString(w, `data: {"type":"partial","stable":"stable","tentative":"draft"}`+"\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
		case "/streams/9/audio":
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body)%2 != 0 {
				t.Error("invalid audio")
			}
			h.mu.Lock()
			h.pcm = append(h.pcm, decodeSamples(body)...)
			h.mu.Unlock()
			w.WriteHeader(204)
		case "/streams/9/finish":
			h.finishes.Add(1)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"text":"final"}`)
		case "/streams/9/cancel":
			h.cancels.Add(1)
			w.WriteHeader(204)
		case "/streams/9/heartbeat":
			w.WriteHeader(204)
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	tool := &voiceTool{id: hexStreamToolID, liveText: voiceToolLiveTextNeedsModel}
	tool.snapshot.AppPath = fmt.Sprintf("hex-local-api:%d:123", port)
	f := newMicFixture(t, tool)
	f.toolLocator.Home = t.TempDir()
	f.preferencesState.value.VoicePresentation = voicePresentationDotBar
	f.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
		return &keyboardCaptionView{}, nil
	}
	f.applyVoicePresentationSelection()
	f.configureKeyboard(t)
	// Discovery must run on the admitted worker, after configuration.
	path := hexapi.DiscoveryPath(f.toolLocator.Home)
	testutil.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	doc, err := json.Marshal(hexapi.Discovery{Port: uint16(port), Token: token, APIVersion: "2", PID: 123})
	testutil.NoError(t, err)
	testutil.NoError(t, os.WriteFile(path, doc, 0600))
	return f, h
}

func checkHexDraft(t *testing.T, f *micFixture, token bridge.SessionToken) {
	t.Helper()
	f.syncVoiceOverlay()
	waitMic(t, func() bool { return f.voiceOverlay.interim.Snapshot(token).Tentative == "draft" })
	frame := f.voiceOverlayFrameAt(time.Now())
	if frame.Token != token || frame.InterimStable != "stable" || frame.InterimTentative != "draft" || len(f.editor.inserted()) != 0 {
		t.Fatalf("draft mismatch: %+v", frame)
	}
}

func (h *keyboardHexServer) settled(t *testing.T, f *micFixture, want []int16) {
	t.Helper()
	f.settle(t, "final")
	waitMic(t, func() bool { return h.readers.Load() == 0 && f.editor.closeCalls.Load() == 1 })
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.pcm, want) || h.finishes.Load() != 1 || historyJobCountForTest(f.historyJobs) != 0 {
		t.Fatalf("wire samples=%d, finishes=%d", len(h.pcm), h.finishes.Load())
	}
}

func TestKeyboardSysMicHex(t *testing.T) {
	for i, mode := range []string{keyboard.Hold, keyboard.HoldOrTapLock, keyboard.DoubleTapLock} {
		t.Run(mode, func(t *testing.T) {
			f, h := newKeyboardHex(t, mode)
			f.keyboardInput.gesture.Mode = mode
			remote := f.connectRemote(t, f.route.device.Generation()+uint64(i))
			f.keyboardEdge(t, keyboard.Down, 0)
			if mode == keyboard.Hold {
				f.keyboardEdge(t, keyboard.Confirm, 100)
			} else {
				f.keyboardEdge(t, keyboard.Up, 50)
				if mode == keyboard.DoubleTapLock {
					if f.coordinator.core.Snapshot().HasSession {
						t.Fatal("first tap admitted")
					}
					f.keyboardEdge(t, keyboard.Down, 100)
					f.keyboardEdge(t, keyboard.Up, 150)
				}
			}
			waitHostSignal(t, f.prepared)
			waitMic(t, func() bool { return !f.capture.Stats().Started.IsZero() })
			token := f.keyboardInput.token
			want := markedPCM(711)
			f.feed(want)
			runHostTask(t, f.tasks)
			checkHexDraft(t, f, token)
			if mode == keyboard.DoubleTapLock {
				testutil.NoError(t, f.coordinator.step(bridge.DeviceDisconnected(remote)))
				testutil.NoError(t, f.releaseRemoteAudio(f.audioSession))
				checkHexDraft(t, f, token)
				f.connectRemote(t, remote.Generation()+1)
				checkHexDraft(t, f, token)
			}
			if mode != keyboard.Hold {
				f.keyboardEdge(t, keyboard.Down, 400)
			}
			f.keyboardEdge(t, keyboard.Up, 500)
			h.settled(t, f, want)
			if h.cancels.Load() != 0 || h.creates.Load() != 1 {
				t.Fatal("unexpected remote lifecycle")
			}
		})
	}
}

func TestKeyboardSysMicHexEarlyRelease(t *testing.T) {
	for _, phase := range []string{"create", "ready"} {
		t.Run(phase, func(t *testing.T) {
			f, h := newKeyboardHex(t, "slow_"+phase)
			f.keyboardInput.gesture.Mode = keyboard.Hold
			f.begin(t)
			waitHostSignal(t, h.entered)
			want := markedPCM(33777)
			f.feed(want[:32000])
			runHostTask(t, f.tasks)
			waitMic(t, func() bool { return f.capture.Stats().Read == 32000 })
			f.feed(want[32000:])
			f.keyboardEdge(t, keyboard.Up, 101)
			f.feed([]int16{11, 12})
			if f.capture.Stats().Samples != len(want) {
				t.Fatal("post-release audio admitted")
			}
			if phase == "ready" {
				// Exceed the normal two-second source stop deadline while
				// the full startup FIFO is waiting for the handshake.
				<-time.After(2200 * time.Millisecond)
			}
			close(h.resume)
			h.settled(t, f, want)
		})
	}
}

func TestKeyboardSysMicHexRetry(t *testing.T) {
	for _, mode := range []string{"timeout_create", "timeout_ready", "error", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f, h := newKeyboardHex(t, mode)
			old := f.begin(t)
			if mode != "cancel" {
				waitHostSignal(t, h.entered)
			}
			start := time.Now()
			f.feed(markedPCM(320))
			runHostTask(t, f.tasks)
			if mode == "cancel" {
				checkHexDraft(t, f, old)
				f.keyboardEdge(t, keyboard.Escape, 120)
			} else {
				if mode == "error" {
					close(h.resume)
				}
				select {
				case task := <-f.tasks:
					task()
				case <-time.After(5 * time.Second):
					t.Fatal("startup used drain deadline")
				}
				if mode != "error" && time.Since(start) < 2500*time.Millisecond || f.report.AudioError == "" {
					t.Fatalf("unexpected startup failure: %v", f.report.AudioError)
				}
			}
			waitMic(t, func() bool {
				return f.capture.Stats().Closed && h.readers.Load() == 0 && !f.audioSession.runtime.Owns(old)
			})
			k := f.keyboardInput
			if k.token.ID() != 0 || k.timer != nil || k.gesture != (keyboard.Gesture{Mode: keyboard.HoldOrTapLock}) ||
				f.coordinator.core.Snapshot().HasSession || len(f.editor.inserted()) != 0 || h.finishes.Load() != 0 {
				t.Fatal("session not retired")
			}
			if (mode == "timeout_ready" || mode == "cancel") != (h.cancels.Load() == 1) {
				t.Fatal("stream not cancelled")
			}
			if mode != "cancel" {
				// PCM was read before failure. The original history row has
				// no transcript and must remain distinct from the retry.
				store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
				testutil.NoError(t, err)
				runHistoryJobForTest(t, f.historyJobs, store)
				runHostTask(t, f.tasks) // historyMutationFinished
				rows, err := store.List()
				testutil.NoError(t, err)
				if len(rows) != 1 || rows[0].TranscriptState != dictationhistory.TranscriptUnavailable || rows[0].Transcript != "" {
					t.Fatal("failed stream produced text")
				}
			}
			if historyJobCountForTest(f.historyJobs) != 0 || f.editor.closeCalls.Load() != 1 {
				t.Fatal("prior press still owned")
			}
			f.prepared = make(chan struct{})
			f.editor = &transcriptTargetTestStub{}
			next := f.begin(t)
			f.feed(markedPCM(320))
			runHostTask(t, f.tasks)
			checkHexDraft(t, f, next)
			testutil.NoError(t, f.cancelKeyboardPress(old))
			if f.keyboardInput.token != next || f.voiceOverlay.interim.publishProvider(old, "late", "late") {
				t.Fatal("old draft accepted")
			}
			if _, err := f.route.deliver(old, "late"); err == nil {
				t.Fatal("old final accepted")
			}
			checkHexDraft(t, f, next)
			f.keyboardEdge(t, keyboard.Up, 400)
			f.settle(t, "final")
		})
	}
}

func TestKeyboardSysMicHexReleasedDuringPrepare(t *testing.T) {
	f, h := newKeyboardHex(t, "")
	f.keyboardInput.gesture.Mode = keyboard.Hold
	prepare := f.route.prepare
	entered, resume := make(chan struct{}), make(chan struct{})
	f.route.prepare = func(ctx context.Context, uid string, fence *sysmic.Fence) (*sysmic.Capture, error) {
		close(entered)
		select {
		case <-resume:
		case <-ctx.Done():
		}
		return prepare(ctx, uid, fence)
	}
	f.keyboardEdge(t, keyboard.Down, 0)
	f.keyboardEdge(t, keyboard.Confirm, 100)
	waitHostSignal(t, entered)
	f.keyboardEdge(t, keyboard.Up, 101)
	close(resume)
	waitHostSignal(t, f.prepared)
	runHostTask(t, f.tasks)
	waitMic(t, func() bool { return f.capture.Stats().Closed && f.editor.closeCalls.Load() == 1 })
	if !f.capture.Stats().Started.IsZero() || h.creates.Load() != 0 || f.coordinator.core.Snapshot().HasSession || len(f.editor.inserted()) != 0 {
		t.Fatal("late capture after release")
	}
}

func TestKeyboardSysMicHexDiscoveryChanged(t *testing.T) {
	f, h := newKeyboardHex(t, "")
	path := hexapi.DiscoveryPath(f.toolLocator.Home)
	doc, _, err := hexapi.LoadDiscovery(t.Context(), f.toolLocator.Home)
	testutil.NoError(t, err)
	doc.PID++
	encoded, err := json.Marshal(doc)
	testutil.NoError(t, err)
	testutil.NoError(t, os.WriteFile(path, encoded, 0600))
	f.keyboardEdge(t, keyboard.Down, 0)
	f.keyboardEdge(t, keyboard.Confirm, 100)
	runHostTask(t, f.tasks)
	waitHostSignal(t, f.prepared)
	waitMic(t, func() bool { return f.capture.Stats().Closed && f.editor.closeCalls.Load() == 1 })
	if h.creates.Load() != 0 || f.report.AudioError == "" || f.keyboardInput.token.ID() != 0 || f.coordinator.core.Snapshot().HasSession {
		t.Fatal("service replacement accepted")
	}
}

// An SSE decoder may already have a complete event buffered when the host
// cancels. Exercise that gap before Close joins the reader and retires the lease.
func TestHexCancelledBufferedEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	target := &directTranscript{capture: func() (transcriptTarget, error) {
		t.Error("cancelled stream captured new focus")
		return &transcriptTargetTestStub{}, nil
	}}
	defer target.Close()
	sink := &hexSessionSink{ctx: ctx, stream: &hexRouteTestStream{partials: true}, target: target, onPartial: func(bridge.SessionToken, string, string) bool {
		t.Error("cancelled stream published a draft")
		return false
	}}
	cancel()
	sink.receiveEvent(hexapi.Event{Type: "partial", Tentative: "late"})
	sink.receiveEvent(hexapi.Event{Type: "final", Text: "late"})
	if err := sink.setFinal("late"); err != context.Canceled {
		t.Fatalf("late Finish returned %v", err)
	}
	if _, present, _ := sink.Transcript(); present {
		t.Fatal("cancelled stream retained a final")
	}
}
