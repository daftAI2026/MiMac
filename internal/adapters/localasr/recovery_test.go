// [INPUT] Real local worker pipes, synthetic audio, controlled exits and cancellation.
// [OUTPUT] Exact suffix boundaries and at most one replacement under the original lease.
// [POS] No inference service, personal recordings or external network.
package localasr

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exit after accepting a complete request, before returning its text.
func TestSuffixWorkerProcess(t *testing.T) {
	ledger := os.Getenv("MIMAC_SUFFIX_LEDGER")
	if ledger == "" {
		return
	}
	fmt.Println(previewReady)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, workerMessageLimit)
	wire := json.NewEncoder(os.Stdout)
	hash := sha256.New()
	size, index := 0, 0
	for in.Scan() {
		var msg struct {
			Type, ID      string
			PCM           []byte
			Prompt, Draft string
			WindowParent  string `json:"window_parent"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			os.Exit(11)
		}
		switch msg.Type {
		case "chunk":
			hash.Write(msg.PCM)
			size += len(msg.PCM)
		case "transcribe":
			if msg.Prompt != "词表" || msg.Draft != "" || msg.WindowParent != "" {
				os.Exit(12)
			}
			index++
			id := fmt.Sprintf("%s-%d", os.Getenv("MIMAC_SUFFIX_START"), index)
			f, err := os.OpenFile(ledger, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
			if err != nil {
				os.Exit(13)
			}
			_, err = fmt.Fprintf(f, "%s %d %x\n", id, size/2, hash.Sum(nil))
			if err != nil || f.Close() != nil {
				os.Exit(14)
			}
			if id == "1-2" || id == os.Getenv("MIMAC_SUFFIX_FAIL") {
				os.Exit(41)
			}
			if wire.Encode(map[string]any{"type": "end", "id": msg.ID, "text": "part" + id}) != nil {
				os.Exit(15)
			}
			size = 0
			hash.Reset()
		default:
			os.Exit(16)
		}
	}
	os.Exit(0)
}

func TestSuffixAfterExit(t *testing.T) {
	for _, mode := range []string{"early", "ordinary", "continued", "continued_early", "released", "new_audio", "first_exit", "second_exit", "reclaim", "bind", "cancel", "close", "expired", "new_press", "manifest", "reclaim_on_start", "cancel_on_start", "backlog"} {
		t.Run(mode, func(t *testing.T) {
			rt, path := managedFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			ledger := filepath.Join(t.TempDir(), "ranges")
			fail := ""
			switch mode {
			case "first_exit":
				fail = "1-1"
			case "second_exit":
				fail = "2-1"
			}
			var starts, activities atomic.Int32
			rt.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
				n := starts.Add(1)
				cmd := exec.Command(os.Args[0], "-test.run=^TestSuffixWorkerProcess$")
				cmd.Env = append(os.Environ(), fmt.Sprintf("MIMAC_SUFFIX_START=%d", n), "MIMAC_SUFFIX_LEDGER="+ledger, "MIMAC_SUFFIX_FAIL="+fail, "GORACE=atexit_sleep_ms=0")
				return cmd, true, nil
			}
			rt.keepRunning = func(reason string) func() {
				if reason == activityForPressStartup && activities.Add(1) == 2 {
					if mode == "reclaim_on_start" {
						rt.BindReclaim()()
					}
					if mode == "cancel_on_start" {
						cancel()
					}
				}
				return func() {}
			}
			rec, err := rt.OpenWithOptions(ctx, path, RequestOptions{Prompt: "词表"})
			if err != nil {
				t.Fatal(err)
			}
			defer rec.Close()
			s := rec.Sink.(*continuousSink)
			length, p1, p2 := 32, 12, 25
			if mode == "ordinary" || mode == "continued" || mode == "released" {
				length, p1, p2 = 92, 30, 61
			} else if err := rec.EnableEarlySegmentation(); err != nil {
				t.Fatal(err)
			}
			life, endPlanning := context.WithCancel(ctx)
			defer endPlanning()
			rec.BindPiecePlanning(life, false)
			input := earlyTestPCM(length, [2]int{p1 * SampleRate, (p1 + 1) * SampleRate}, [2]int{p2 * SampleRate, (p2 + 1) * SampleRate})
			first, second := p1*SampleRate+SampleRate/2, p2*SampleRate+SampleRate/2
			if err := rec.TryWrite(input); err != nil {
				t.Fatal(err)
			}
			waitTailConsumer(t, s, ctx)
			if starts.Load() != 1 {
				t.Fatal("restarted before Drain")
			}
			select {
			case <-rec.load.worker.done:
			default:
				t.Fatal("child not reaped")
			}
			if txt, final, _ := s.Transcript(); txt != "" || final {
				t.Fatal("published a partial final")
			}
			wire := func(id string, a []int16) string {
				return fmt.Sprintf("%s %d %x\n", id, len(a), sha256.Sum256(testPCMBytes(a)))
			}
			expect := wire("1-1", input[:first])
			if mode != "first_exit" {
				expect += wire("1-2", input[first:second])
			}
			wantStarts := int32(1)
			drain := ctx
			switch mode {
			case "reclaim":
				rt.Reclaim()
			case "bind":
				defer rt.BindReclaim()()
			case "cancel":
				cancel()
			case "close":
				if err := rec.Close(); err != nil {
					t.Fatal(err)
				}
			case "expired":
				var stop context.CancelFunc
				drain, stop = context.WithDeadline(ctx, time.Unix(1, 0))
				defer stop()
			case "manifest":
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "new_press":
				other, err := rt.Open(ctx, path)
				if err != nil {
					t.Fatal(err)
				}
				wantStarts = 2
				select {
				case <-other.load.done:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if err := other.Close(); err != nil {
					t.Fatal(err)
				}
			case "backlog":
				if !errors.Is(rec.TryWrite(make([]int16, maxOutstandingBytes/2)), errRecognitionBacklog) {
					t.Fatal("backlog cap bypassed")
				}
			case "continued", "continued_early", "released":
				if mode == "released" {
					endPlanning()
				}
				// No new worker for a partial second or a short pending tail.
				until := max(pieceRecheckSamples, startPieceBytes/2-(len(input)-first))
				extra := earlyTestPCM(45)
				if err := rec.TryWrite(extra[:until-1]); err != nil {
					t.Fatal(err)
				}
				waitTailConsumer(t, s, ctx)
				if starts.Load() != 1 {
					t.Fatal("eager recovery before the next full backlog")
				}
				if err := rec.TryWrite(extra[until-1 : until]); err != nil {
					t.Fatal(err)
				}
				input = append(input, extra[:until]...)
				waitTailConsumer(t, s, ctx)
				if mode == "released" {
					if starts.Load() != 1 {
						t.Fatal("planning restarted after release")
					}
				} else if starts.Load() != 2 || s.coveredSamples <= int64(first) {
					t.Fatal("continued capture left a full decode window for Drain")
				}
				if _, final, _ := s.Transcript(); final {
					t.Fatal("premature final")
				}
			case "new_audio":
				tail := []int16{7, 9, -19}
				if err := rec.TryWrite(tail); err != nil {
					t.Fatal(err)
				}
				input = append(input, tail...)
			}
			success := mode == "continued" || mode == "continued_early" || mode == "released" || mode == "early" || mode == "ordinary" || mode == "new_audio"
			if success || mode == "second_exit" {
				wantStarts = 2
			}
			err = rec.Drain(drain)
			txt, final, readErr := rec.Transcript()
			if starts.Load() != wantStarts {
				t.Fatalf("starts=%d want=%d err=%v", starts.Load(), wantStarts, err)
			}
			if success {
				if err != nil || readErr != nil || !final {
					t.Fatalf("missing final: %v / %v", err, readErr)
				}
				m := rec.WorkerMetadata()
				if m.RecoveryFrom != rec.load.generation || m.Generation <= m.RecoveryFrom || m.Audio.ReceivedSamples != len(input) || !m.RequestIssued {
					t.Fatalf("wrong accounting: %+v", m)
				}
			} else if err == nil || final || txt != "" {
				t.Fatalf("failed press published final or lost failure: %v", err)
			}
			data, e := os.ReadFile(ledger)
			if e != nil || !strings.HasPrefix(string(data), expect) {
				t.Fatalf("original worker ranges: %v", e)
			}
			suffix := strings.TrimPrefix(string(data), expect)
			if !success && mode != "second_exit" {
				if suffix != "" {
					t.Fatal("ineligible replacement saw audio")
				}
				return
			}
			pos := first
			want := "part1-1"
			for i, row := range strings.Split(strings.TrimSpace(suffix), "\n") {
				var id string
				var n int
				if _, e := fmt.Sscanf(row, "%s %d", &id, &n); e != nil || n <= 0 || pos+n > len(input) || row+"\n" != wire(fmt.Sprintf("2-%d", i+1), input[pos:pos+n]) {
					t.Fatal("suffix gap, overlap, or wrong generation")
				}
				pos += n
				want += " part" + id
			}
			if success && (pos != len(input) || txt != want) {
				t.Fatalf("suffix coverage=%d/%d final matches=%t", pos, len(input), txt == want)
			}
		})
	}
}
