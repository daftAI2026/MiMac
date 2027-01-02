// [INPUT] Synthetic press edges, independent PCM and recognizer startup, loopback recognition and pressure.
// [OUTPUT] Lease cause, retained samples, delivery and recovery assertions.
// [POS] Host offline session regression tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/memorypressure"
	"mimac.local/mimac/internal/testutil"
)

type offlineDrainProbe struct {
	localRecognizer
	result     chan<- string
	timeout    bool
	workerExit bool
}

func (p offlineDrainProbe) Drain(ctx context.Context) error {
	if p.workerExit {
		// Exercise how the host settles the adapter's pre-request failure.
		// The adapter tests trigger this condition in a real helper process.
		err := &localasr.WorkerFailure{Kind: localasr.ErrWorkerExited, Metadata: localasr.WorkerMetadata{Generation: 1, ExitReason: localasr.WorkerExitReasonUnexpected}}
		p.result <- audioTraceResult(err)
		return err
	}
	if p.timeout {
		deadline, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		ctx = deadline
	}
	err := p.localRecognizer.Drain(ctx)
	p.result <- audioTraceResult(err)
	return err
}

func TestOfflinePressureDuringCapture(t *testing.T) {
	for _, mode := range []string{"warning", "critical", "worker_exited", "parent_canceled", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			want := markedPCM(286800)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				f, _, err := r.FormFile("file")
				if err != nil {
					t.Error(err)
					return
				}
				defer f.Close()
				wav, err := io.ReadAll(f)
				if err != nil || len(wav) != 44+len(want)*2 || !slices.Equal(decodeSamples(wav[44:]), want) {
					t.Error("recognition PCM changed")
				}
				switch mode {
				case "warning":
					hostOffline.pressure(memorypressure.Warning, "")
				case "deadline":
					select {
					case <-r.Context().Done():
					case <-time.After(3 * time.Second):
						t.Error("client failed to cancel timed-out request")
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"text":"final"}`)
			}))
			defer server.Close()
			installLocalHTTPFixture(t, server.URL)
			tool := &voiceTool{id: localASRToolID}
			tool.snapshot = discoverLocalSelection(t.Context(), &tool.recognitionConfig)
			cfg := audioRouteConfig{recognitionConfig: tool.recognitionConfig, Generation: 12, AppPath: tool.snapshot.AppPath}
			t.Cleanup(hostOffline.shutdown)
			t.Cleanup(func() { hostOffline.pressure(memorypressure.Normal, "") })
			f := newMicFixture(t, tool)
			f.preferencesState.value.KeepDictationAudio = true
			route, _, err := localRecognition(cfg, f.target, nil, nil)
			testutil.NoError(t, err)
			results := make(chan string, 2)
			var opens atomic.Int32
			opened := make(chan struct{}, 1)
			allowOpen := make(chan struct{})
			open := route.open
			route.open = func(ctx context.Context) (localRecognizer, error) {
				if mode == "warning" {
					select {
					case <-allowOpen:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				rec, err := open(ctx)
				if err != nil {
					return nil, err
				}
				opened <- struct{}{}
				return offlineDrainProbe{localRecognizer: rec, result: results, timeout: mode == "deadline", workerExit: mode == "worker_exited" && opens.Add(1) == 1}, nil
			}
			f.install(t, route)
			result := func() string {
				t.Helper()
				select {
				case got := <-results:
					return got
				default:
					t.Fatal("terminal event without drain receipt")
					return ""
				}
			}
			path := filepath.Join(t.TempDir(), "pressure.log")
			press := func(inject bool) *offlineLease {
				f.begin(t)
				f.feed(want[:320])
				for f.coordinator.core.Snapshot().Session.Phase == bridge.PhasePreparing {
					runHostTask(t, f.tasks)
				}
				// ReadyOnPCM acknowledges the first source block. The sink
				// starts independently and owns the lease only after Open.
				if mode == "warning" && inject {
					close(allowOpen)
				}
				waitHostSignal(t, opened)
				hostOffline.mu.Lock()
				l := hostOffline.active
				hostOffline.mu.Unlock()
				if l == nil || l.kind != offlineLive {
					t.Fatal("missing live lease")
				}
				for i := 320; i < len(want); {
					end := min(i+8000, len(want))
					f.feed(want[i:end])
					waitMic(t, func() bool { return f.capture.Stats().Read == end })
					if inject && i < len(want)/2 && end >= len(want)/2 {
						switch mode {
						case "warning":
							hostOffline.pressure(memorypressure.Warning, path)
						case "critical":
							hostOffline.pressure(memorypressure.Critical, path)
						}
					}
					i = end
				}
				return l
			}
			l := press(true)
			switch mode {
			case "warning":
				if l.ctx.Err() != nil {
					t.Fatal("warning interrupted active press")
				}
			case "critical":
				if got := audioTraceResult(context.Cause(l.ctx)); got != "pressure_critical" {
					t.Errorf("cause=%s", got)
				}
			case "deadline":
				f.edge(t, devices.EdgeUp)
				runHostTask(t, f.tasks)
				waitHostSignal(t, l.done)
				if got := result(); got != "deadline" || requests.Load() != 1 || len(f.editor.inserted()) != 0 {
					t.Fatalf("deadline result=%s requests=%d", got, requests.Load())
				}
				return
			case "parent_canceled":
				f.edge(t, devices.EdgeCancel)
				waitHostSignal(t, l.done)
				if audioTraceResult(l.failure(l.ctx.Err())) != "parent_canceled" || !errors.Is(l.ctx.Err(), context.Canceled) || requests.Load() != 0 || len(f.editor.inserted()) != 0 {
					t.Fatal("cancelled press delivered")
				}
				return
			}
			if mode != "worker_exited" {
				line, err := os.ReadFile(path)
				testutil.NoError(t, err)
				expected := "stage=warn result=deferred"
				if mode == "critical" {
					expected = "stage=critical result=pressure_critical"
				}
				if !strings.Contains(string(line), "event=offline_pressure "+expected) {
					t.Fatalf("pressure trace %s", line)
				}
			}
			f.edge(t, devices.EdgeUp)
			if mode == "critical" || mode == "worker_exited" {
				wantResult := "pressure_critical"
				if mode == "worker_exited" {
					wantResult = mode
				}
				runHostTask(t, f.tasks)
				waitHostSignal(t, l.done)
				if got := result(); got != wantResult || requests.Load() != 0 || len(f.editor.inserted()) != 0 || f.coordinator.core.Snapshot().HasSession {
					t.Fatal("interrupted press delivered or stuck")
				}
				store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
				testutil.NoError(t, err)
				runHistoryJobForTest(t, f.historyJobs, store)
				rows, err := store.List()
				testutil.NoError(t, err)
				if len(rows) != 1 || rows[0].AudioIncomplete || rows[0].Transcript != "" {
					t.Fatal("missing complete recording")
				}
				wav, rate, err := store.ReadWAV(rows[0].ID)
				if err != nil || rate != 16000 || len(wav) != 44+len(want)*2 || !slices.Equal(decodeSamples(wav[44:]), want) {
					t.Fatalf("recording changed: %d bytes, %v", len(wav), err)
				}
				waitMic(t, func() bool { return f.capture.Stats().Closed })
				f.prepared = make(chan struct{})
				f.press = voiceAudioTestPress(t, f.press.Device(), 2)
				press(false)
				f.edge(t, devices.EdgeUp)
			}
			f.settle(t, "final")
			if got := result(); got != "ok" || requests.Load() != 1 {
				t.Fatal("expected one recognition")
			}
		})
	}
}

func TestOfflineLeaseFirstCause(t *testing.T) {
	var a offlineExecution
	ctx, cancel := context.WithCancel(t.Context())
	l, err := a.acquire(ctx, offlineLive)
	testutil.NoError(t, err)
	cancel()
	a.pressure(memorypressure.Critical, "")
	if !errors.Is(context.Cause(l.ctx), context.Canceled) {
		t.Fatal("parent cancellation overwritten")
	}
	l.release()
	parent, stop := context.WithCancelCause(t.Context())
	l, err = a.acquire(parent, offlineLive)
	testutil.NoError(t, err)
	stop(errors.New("upstream stopped"))
	if got := audioTraceResult(l.failure(l.ctx.Err())); got != "parent_canceled" {
		t.Errorf("custom parent cancellation classified as %q", got)
	}
	l.release()
	r := localasr.NewRuntime(t.TempDir(), nil)
	if !a.attach(r) {
		t.Fatal("attach failed")
	}
	live, err := a.acquire(t.Context(), offlineLive)
	testutil.NoError(t, err)
	done := make(chan struct{})
	go func() { a.retire(r); close(done) }()
	waitHostSignal(t, live.ctx.Done())
	a.pressure(memorypressure.Critical, "")
	if audioTraceResult(live.failure(live.ctx.Err())) != "retire" {
		t.Error("retirement overwritten")
	}
	live.release()
	waitHostSignal(t, done)
}

func TestOfflineTracePrioritizesSpecificCauses(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{errOfflinePressure, "pressure_critical"}, {errOfflineRetire, "retire"}, {errOfflineParent, "parent_canceled"},
		{localasr.ErrWorkerExited, "worker_exited"}, {localasr.ErrWorkerGenerationInvalid, "worker_generation_invalid"},
		{localasr.ErrWorkerProtocolCancelled, "worker_protocol_cancelled"},
	} {
		if got := audioTraceResult(errors.Join(context.Canceled, tc.cause)); got != tc.want {
			t.Errorf("result=%s want=%s", got, tc.want)
		}
	}
	if got := workerTraceFields(localasr.WorkerMetadata{Generation: 8, RecoveryFrom: 7, RequestIssued: true, ExitReason: localasr.WorkerExitReasonNone}); got != " worker_generation=8 worker_request_issued=1 worker_exit_reason=none worker_recovery_from=7" {
		t.Fatal(got)
	}
	if got := workerTraceFields(localasr.WorkerMetadata{Generation: 7, RequestIssued: true, ExitReason: "sensitive"}); got != " worker_generation=7 worker_request_issued=1 worker_exit_reason=unknown" {
		t.Fatal(got)
	}
}

func TestAcousticWindowTraceCounters(t *testing.T) {
	r := recognitionFinalReceipt{worker: localasr.WorkerMetadata{Generation: 1, RequestIssued: true}}
	if got := r.fields(); !strings.Contains(got, " window_eligible=0 window_parents=0 window_reported=0 window_hits=0 window_reused=0 ") {
		t.Fatalf("missing separate window counters: %s", got)
	}
	r.worker.Windows = localasr.AcousticWindowStats{Eligible: 11, Parents: 11, Reported: 11, Hits: 1, Reused: 1, MissEmpty: 1, MissOwner: 2, MissShort: 3, MissFeatures: 4}
	if got := r.fields(); !strings.Contains(got, " window_miss_empty=1 window_miss_owner=2 window_miss_short=3 window_miss_features=4 ") {
		t.Fatalf("window miss breakdown lost: %s", got)
	}
}
func TestShortTailTraceCounters(t *testing.T) {
	m := localasr.WorkerMetadata{Generation: 1, RequestIssued: true, Audio: localasr.AudioStats{ReceivedSamples: 384000, HasNonZeroPCM: true},
		ShortTail: localasr.ShortTailStats{Parents: 2, Reported: 1, Checked: 8, Kept: 7}}
	r := recognitionFinalReceipt{worker: m}
	if got := r.fields(); !strings.HasSuffix(got, " tail_parents=2 tail_reported=1 tail_checked=8 tail_kept=7") {
		t.Fatal(got)
	}
	if strings.Contains(workerTraceFields(m), "tail_") {
		t.Fatal("tail evidence outside successful local completion")
	}
}

func TestPressureWarmAdmissionAndNormal(t *testing.T) {
	for _, level := range []memorypressure.Level{memorypressure.Warning, memorypressure.Critical} {
		var a offlineExecution
		// A pressure event can arrive even before a device has a route.
		a.pressure(level, "")
		r := localasr.NewRuntime(t.TempDir(), nil)
		if !a.attach(r) {
			t.Fatal("attach")
		}
		defer r.Close()
		if l, err := a.acquire(t.Context(), offlineWarm); l != nil || !errors.Is(err, errOfflineBusy) {
			if l != nil {
				l.release()
			}
			t.Errorf("pressure %d admitted new warmup", level)
		}
		for _, kind := range []offlineUse{offlineManual, offlineLive} {
			l, err := a.acquire(t.Context(), kind)
			testutil.NoError(t, err)
			a.pressure(memorypressure.Warning, "")
			if l.ctx.Err() != nil {
				t.Fatal("warning canceled explicit work")
			}
			l.release()
		}
		a.pressure(memorypressure.Normal, "")
		warm, err := a.acquire(t.Context(), offlineWarm)
		testutil.NoError(t, err)
		a.pressure(memorypressure.Warning, "")
		if warm.ctx.Err() == nil {
			t.Error("queued or starting warmup survived warning")
		}
		warm.release()
	}
}

func TestWarningDeferAndRecovery(t *testing.T) {
	var a offlineExecution
	r := localasr.NewRuntime(t.TempDir(), nil)
	defer r.Close()
	if !a.attach(r) {
		t.Fatal("attach")
	}
	path := filepath.Join(t.TempDir(), "warning.log")
	l, err := a.acquire(t.Context(), offlineLive)
	testutil.NoError(t, err)
	a.pressure(memorypressure.Warning, path)
	a.pressure(memorypressure.Normal, path)
	l.release()
	l.release()
	b, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if !strings.Contains(string(b), "stage=warn result=deferred") || !strings.Contains(string(b), "stage=normal result=warm_allowed") || strings.Contains(string(b), "stage=idle ") {
		t.Fatalf("missing or stale warning action: %s", b)
	}
}

func TestWorkerTraceTimingUnits(t *testing.T) {
	got := workerTraceFields(localasr.WorkerMetadata{Generation: 2, Timing: localasr.WorkerTiming{
		Startup: time.Second, Queue: 5 * time.Millisecond, ReadyWait: 19 * time.Millisecond, Decode: 2005 * time.Millisecond, Tail: 22 * time.Millisecond, Requests: 3,
	}})
	if !strings.HasSuffix(got, " worker_start_ms=1000 worker_queue_ms=5 worker_ready_wait_ms=19 worker_decode_ms=2005 worker_tail_ms=22 worker_requests=3") {
		t.Fatal(got)
	}
}

func TestWarningYieldsToWaitingLiveAndChecksLastRelease(t *testing.T) {
	var a offlineExecution
	r := localasr.NewRuntime(t.TempDir(), nil)
	defer r.Close()
	if !a.attach(r) {
		t.Fatal("attach")
	}
	path := filepath.Join(t.TempDir(), "pressure.log")
	warm, err := a.acquire(t.Context(), offlineWarm)
	testutil.NoError(t, err)
	done := make(chan *offlineLease, 1)
	go func() {
		live, _ := a.acquire(t.Context(), offlineLive)
		done <- live
	}()
	waitHostSignal(t, warm.ctx.Done())
	a.pressure(memorypressure.Warning, path)
	warm.release()
	var live *offlineLease
	select {
	case live = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("live admission stalled")
	}
	if live == nil || live.ctx.Err() != nil {
		t.Fatal("live lost to warning")
	}
	live.release()
	waitMic(t, func() bool {
		b, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(b), "stage=idle result=no_eligible_worker")
	})
	b, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if strings.Count(string(b), "stage=idle ") != 1 || !strings.Contains(string(b), "stage=warn result=warm_cancel_requested") {
		t.Fatalf("bad handoff %s", b)
	}
	a.pressure(memorypressure.Normal, "")
}
