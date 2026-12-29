// [INPUT] Synthetic samples and controlled JSON Lines and framed subprocesses.
// [OUTPUT] Preview cancellation, process reuse, generation and result isolation.
// [POS] Managed request scheduling and protocol tests.
package localasr

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

// Signal the parent at an actual wire boundary. For chunk and framed cases
// the parent opens the gate only after the final has signalled preemption.
func TestPreviewWorkerHelper(t *testing.T) {
	dir := os.Getenv("MIMAC_PREVIEW_FIXTURE")
	if dir == "" {
		return
	}
	mode := os.Getenv("MIMAC_PREVIEW_MODE")
	signal := func() {
		if os.WriteFile(filepath.Join(dir, "entered"), nil, 0600) != nil {
			os.Exit(2)
		}
		if mode == "chunk" || mode == "framed" {
			for {
				if _, err := os.Stat(filepath.Join(dir, "resume")); err == nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
		}
	}
	framed := mode == "framed"
	emit := func(kind, id, text string) {
		line, _ := json.Marshal(map[string]any{"type": kind, "id": id, "text": text, "version": 3, "protocol": 3, "model_id": "qwen3-asr-0-6b"})
		if framed {
			_ = binary.Write(os.Stdout, binary.BigEndian, uint32(len(line)))
		} else {
			line = append(line, '\n')
		}
		if _, err := os.Stdout.Write(line); err != nil {
			os.Exit(3)
		}
	}
	if strings.HasPrefix(mode, "tail_") {
		_, _ = os.Stdout.WriteString(strings.Replace(previewReady, `"protocol":3`, `"protocol":3,"prefix_windows":1,"tail_prefetch":1`, 1) + "\n")
	} else if mode == "window_cancel" {
		_, _ = os.Stdout.WriteString(strings.Replace(previewReady, `"protocol":3`, `"protocol":3,"prefix_windows":1`, 1) + "\n")
	} else {
		emit("ready", "", "")
	}
	in := bufio.NewReader(os.Stdin)
	var pending string
	var first byte
	for {
		var m struct {
			ID, Type, Op string
			PCM          []byte
			Frames, Seq  int
			Prefetch     bool
			Retain       bool `json:"retain_windows"`
		}
		if framed {
			var n uint32
			if binary.Read(in, binary.BigEndian, &n) != nil {
				os.Exit(0)
			}
			raw := make([]byte, n)
			if _, err := io.ReadFull(in, raw); err != nil || json.Unmarshal(raw, &m) != nil || m.Op != "transcribe" || m.Frames != 1 {
				os.Exit(4)
			}
			m.PCM = make([]byte, 2)
			if _, err := io.ReadFull(in, m.PCM); err != nil {
				os.Exit(5)
			}
			if m.PCM[0] == 'P' {
				signal()
			}
			emit("result", m.ID, string(m.PCM[0]))
			continue
		}
		line, err := in.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		if json.Unmarshal(line, &m) != nil || m.ID == "" || pending != "" && pending != m.ID {
			os.Exit(6)
		}
		switch m.Type {
		case "chunk":
			if m.Seq == 0 {
				pending, first = m.ID, m.PCM[0]
				if first == 'P' && (mode == "chunk" || mode == "blocked") {
					signal()
					if mode == "blocked" {
						time.Sleep(time.Minute)
					}
				}
			}
		case "transcribe":
			if m.Prefetch {
				signal()
				first = 'P'
				if mode == "tail_hung" {
					time.Sleep(time.Minute)
				}
				continue
			}
			if strings.HasPrefix(mode, "tail_") {
				emit("end", m.ID, "part")
				pending = ""
				continue
			}
			if first == 'P' && (mode != "window_cancel" || m.Retain) {
				if mode == "chunk" {
					os.Exit(7)
				}
				signal()
				if mode == "hung" {
					time.Sleep(time.Minute)
				}
				continue
			}
			emit("end", m.ID, string(first))
			pending = ""
		case "cancel":
			if pending == "" || first != 'P' {
				os.Exit(8)
			}
			switch mode {
			case "window_cancel":
				// The current native graph must finish before the worker can acknowledge cancellation.
				time.Sleep(125 * time.Millisecond)
				emit("cancelled", m.ID, "")
			case "late":
				emit("progress", m.ID, "")
				time.Sleep(10 * time.Millisecond)
				emit("end", m.ID, "stale")
			case "wrong":
				emit("end", "wrong-id", "stale")
			default:
				emit("cancelled", m.ID, "")
			}
			pending = ""
		default:
			os.Exit(9)
		}
	}
}

func previewFixture(t *testing.T, mode string) (*Runtime, string, string) {
	t.Helper()
	r, path := managedFixture(t)
	dir := t.TempDir()
	r.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPreviewWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_PREVIEW_FIXTURE="+dir, "MIMAC_PREVIEW_MODE="+mode)
		return cmd, mode != "framed", nil
	}
	testutil.NoError(t, r.Warm(t.Context(), path))
	return r, path, dir
}

func waitPreview(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("preview barrier timed out")
		case <-time.After(time.Millisecond):
		}
	}
}

func drainAsync(ctx context.Context, s *Recognizer) <-chan error {
	done := make(chan error, 1)
	go func() { done <- s.Drain(ctx) }()
	return done
}

func TestPreviewPreemption(t *testing.T) {
	for _, mode := range []string{"chunk", "cancelled", "late", "framed", "hung", "blocked", "wrong"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r, path, dir := previewFixture(t, mode)
			grace := 200 * time.Millisecond
			timeout := mode == "hung" || mode == "blocked"
			if timeout {
				grace = 40 * time.Millisecond
			}
			preview, err := r.OpenPreview(ctx, path, grace)
			testutil.NoError(t, err)
			defer preview.Close()
			old := preview.load.worker
			final, err := r.Open(ctx, path)
			testutil.NoError(t, err)
			defer final.Close()
			testutil.NoError(t, final.TryWrite([]int16{'F'}))
			pcm := []int16{'P'}
			chunks := mode == "chunk" || mode == "blocked"
			if chunks {
				pcm = append(pcm, make([]int16, 10*SampleRate)...)
			}
			testutil.NoError(t, preview.TryWrite(pcm))
			done := drainAsync(ctx, preview)
			waitPreview(t, ctx, func() bool { _, err := os.Stat(filepath.Join(dir, "entered")); return err == nil })
			start := time.Now()
			result := drainAsync(ctx, final)
			if mode == "chunk" || mode == "framed" {
				waitPreview(t, ctx, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.finals != 0 })
				testutil.NoError(t, os.WriteFile(filepath.Join(dir, "resume"), nil, 0600))
			}
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("preview returned %v", err)
			}
			if elapsed := time.Since(start); timeout && (elapsed < grace || elapsed > grace+500*time.Millisecond) {
				t.Fatalf("recovery took %s", elapsed)
			}
			if text, ok, _ := preview.Transcript(); ok || text != "" {
				t.Fatal("published stale preview")
			}
			testutil.NoError(t, <-result)
			text, err := final.FinalText()
			testutil.NoError(t, err)
			p, f := preview.WorkerMetadata(), final.WorkerMetadata()
			if text != "F" || !f.RequestIssued || f.Audio.ReceivedSamples != 1 || p.RequestIssued == chunks || p.Audio.ReceivedSamples != len(pcm) {
				t.Fatalf("text=%q preview=%+v final=%+v", text, p, f)
			}
			r.mu.Lock()
			current := r.load.worker
			r.mu.Unlock()
			replaced := timeout || mode == "wrong"
			if old.exited() != replaced || (old.cmd.Process.Pid != current.cmd.Process.Pid) != replaced || (f.Generation != p.Generation) != replaced || current.exited() {
				t.Fatalf("old=%d new=%d preview=%+v final=%+v", old.cmd.Process.Pid, current.cmd.Process.Pid, p, f)
			}
		})
	}
}

func TestPreviewAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, path := jsonRuntime(t, promptReady)
	open := func(sample int16) *Recognizer {
		s, err := r.OpenPreview(ctx, path, 0)
		testutil.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		testutil.NoError(t, s.TryWrite([]int16{sample}))
		return s
	}
	silent := open(0)
	testutil.NoError(t, silent.Drain(ctx))
	if m := silent.WorkerMetadata(); m.Audio.DigitalZeroSkips != 1 || m.RequestIssued {
		t.Fatal(m)
	}
	busy, stale := open(1), open(2)
	final, err := r.Open(ctx, path)
	testutil.NoError(t, err)
	defer final.Close()
	testutil.NoError(t, final.TryWrite([]int16{'F'}))
	r.requestMu.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			r.requestMu.Unlock()
		}
	}()
	done := drainAsync(ctx, final)
	waitPreview(t, ctx, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.finals != 0 })
	select {
	case err := <-drainAsync(ctx, busy):
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("preview queued behind final")
	}
	r.requestMu.Unlock()
	unlocked = true
	testutil.NoError(t, <-done)
	if err := stale.Drain(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("stale snapshot = %v", err)
	}
	fresh := open(3)
	testutil.NoError(t, fresh.Drain(ctx))
	if fresh.load.worker != busy.load.worker || stale.WorkerMetadata().RequestIssued || busy.WorkerMetadata().RequestIssued || !fresh.WorkerMetadata().RequestIssued {
		t.Fatal("unexpected preview admission or worker replacement")
	}
}

func TestPreviewCallerCancelAndReclaimFence(t *testing.T) {
	for _, mode := range []string{"cancelled", "hung"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			r, path, dir := previewFixture(t, mode)
			final, err := r.Open(ctx, path)
			testutil.NoError(t, err)
			defer final.Close()
			testutil.NoError(t, final.TryWrite([]int16{'F'}))
			session, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			// Allow for scheduling the race-instrumented child. The hung case
			// exercises the default watchdog without a response.
			var grace time.Duration
			if mode == "cancelled" {
				grace = 250 * time.Millisecond
			}
			preview, err := r.OpenPreview(session, path, grace)
			testutil.NoError(t, err)
			defer preview.Close()
			testutil.NoError(t, preview.TryWrite([]int16{'P'}))
			done := drainAsync(ctx, preview)
			waitPreview(t, ctx, func() bool { _, err := os.Stat(filepath.Join(dir, "entered")); return err == nil })
			cause := errors.New("preview withdrawn")
			start := time.Now()
			cancel(cause)
			if err := <-done; !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
				t.Fatalf("lost preview cause: %v", err)
			}
			elapsed := time.Since(start)
			if mode == "hung" {
				reclaim := r.BindReclaim()
				defer reclaim()
				if err := final.Drain(ctx); !errors.Is(err, ErrWorkerGenerationInvalid) || final.WorkerMetadata().RequestIssued {
					t.Fatalf("reclaimed generation retried: %v", err)
				}
				return
			}
			testutil.NoError(t, final.Drain(ctx))
			if preview.load.worker.exited() || final.WorkerMetadata().Generation != preview.WorkerMetadata().Generation {
				t.Fatalf("caller cancellation took %s, preview=%+v final=%+v", elapsed, preview.WorkerMetadata(), final.WorkerMetadata())
			}
		})
	}
}

// A pause races Stop while an encoder graph is still executing. Only this
// press's terminal response may unblock Final, with the entire PCM intact.
func TestPauseWindowCancellationKeepsWarmFinal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	r, path, dir := previewFixture(t, "window_cancel")
	defer r.Close()
	s, err := r.Open(ctx, path)
	testutil.NoError(t, err)
	defer s.Close()
	old := s.load.worker
	testutil.NoError(t, s.EnableEarlyPieces(func(string, int64, int64) { t.Error("unexpected early cut") }))
	life, stop := context.WithCancel(ctx)
	defer stop()
	testutil.NoError(t, s.EnablePausePreview(life, func(context.Context, string) { t.Error("canceled preview published") }))
	pcm := append(slices.Repeat([]int16{'P'}, SampleRate/50), make([]int16, SampleRate/2)...)
	testutil.NoError(t, s.TryWrite(pcm))
	waitPreview(t, ctx, func() bool { _, err := os.Stat(filepath.Join(dir, "entered")); return err == nil })
	stop()
	testutil.NoError(t, s.Drain(ctx))
	text, err := s.FinalText()
	testutil.NoError(t, err)
	meta := s.WorkerMetadata()
	if text != "P" || meta.Audio.ReceivedSamples != len(pcm) || !meta.RequestIssued {
		t.Fatalf("incomplete final: %q %+v", text, meta)
	}
	if old.exited() || meta.Generation != s.load.generation {
		t.Fatalf("healthy worker discarded: opened=%d final=%d", s.load.generation, meta.Generation)
	}
}

// Block the optional request at the protocol boundary after a real first
// piece. Stop must not wait for the whole Drain timeout or replay that piece.
func TestOrdinaryTailPreemption(t *testing.T) {
	for _, mode := range []string{"tail_cancel", "tail_hung", "tail_close", "tail_reclaim"} {
		t.Run(mode, func(t *testing.T) {
			rt, path, dir := previewFixture(t, mode)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			life, stop := context.WithCancel(ctx)
			defer stop()
			rec, err := rt.Open(ctx, path)
			testutil.NoError(t, err)
			defer rec.Close()
			rec.BindPiecePlanning(life, true)
			data := earlyTestPCM(60, [2]int{32 * SampleRate, 34 * SampleRate})
			testutil.NoError(t, rec.TryWrite(data))
			s := rec.Sink.(*continuousSink)
			waitPreview(t, ctx, func() bool {
				_, err := os.Stat(filepath.Join(dir, "entered"))
				s.mu.Lock()
				defer s.mu.Unlock()
				if err != nil && s.running == nil {
					t.Fatal("missing prefetch after confirmed piece")
				}
				return err == nil
			})
			first := rec.WorkerMetadata().Generation
			if mode == "tail_close" {
				testutil.NoError(t, rec.Close())
				if _, ok, _ := s.Transcript(); ok {
					t.Fatal("published after cancel")
				}
				return
			}
			if mode == "tail_reclaim" {
				rt.Reclaim()
			}
			stop()
			if mode == "tail_reclaim" {
				if rec.Drain(ctx) == nil || rec.WorkerMetadata().RecoveryFrom != 0 {
					t.Fatal("reclaimed worker recovered")
				}
				return
			}
			testutil.NoError(t, rec.Drain(ctx))
			text, err := rec.FinalText()
			testutil.NoError(t, err)
			m := rec.WorkerMetadata()
			if strings.Count(text, "part") != 2 || m.Audio.ReceivedSamples != len(data) || (m.RecoveryFrom == first) != (mode == "tail_hung") || (m.Generation == first) != (mode != "tail_hung") {
				t.Fatalf("result=%q first=%d metadata=%+v", text, first, m)
			}
		})
	}
}
