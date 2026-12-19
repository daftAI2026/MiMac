// [INPUT] Explicit capture opt-in, authorized microphone UID and trial count.
// [OUTPUT] Timing-only JSON with paired idle and immediate-reopen trials.
// [POS] Standalone diagnostic. Does not request permissions or retain PCM.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"time"

	"mimac.local/mimac/internal/adapters/sysmic"
)

type trial struct {
	State    string   `json:"state"`
	Prepare  float64  `json:"prepare_ms"`
	Callback *float64 `json:"start_to_first_callback_ms"`
	Nonzero  *float64 `json:"start_to_first_nonzero_ms"`
	Released bool     `json:"queue_released"`
	Failure  string   `json:"error,omitempty"`
}

type summary struct {
	Count    int      `json:"trials"`
	Failures int      `json:"failures"`
	Callback *float64 `json:"callback_p95_ms"`
	Nonzero  *float64 `json:"nonzero_p95_ms"`
}

type report struct {
	UID       string  `json:"uid"`
	Transport string  `json:"transport"`
	Idle      float64 `json:"cold_idle_ms"`
	Trials    []trial `json:"trials"`
	Cold      summary `json:"cold"`
	Hot       summary `json:"hot"`
	Hold      int     `json:"hold_ms"`
	Threshold int     `json:"down_threshold_ms"`
	Pass      bool    `json:"cold_timing_pass"`
	Released  bool    `json:"all_queues_released"`
	Failure   string  `json:"error,omitempty"`
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
func elapsed(start, end time.Time) *float64 {
	if start.IsZero() || end.IsZero() {
		return nil
	}
	v := ms(end.Sub(start))
	return &v
}

func measure(parent context.Context, uid, state string) (out trial) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	out.State = state
	start := time.Now()
	c, err := sysmic.Prepare(ctx, uid, &sysmic.Fence{})
	out.Prepare = ms(time.Since(start))
	out.Released = c == nil
	defer func() {
		if c != nil {
			stats := c.Stats()
			out.Callback = elapsed(stats.Started, stats.FirstCallback)
			out.Nonzero = elapsed(stats.Started, stats.FirstNonzero)
			out.Released = stats.Closed
		}
		if err != nil {
			out.Failure = err.Error()
		}
	}()
	if err != nil {
		if c != nil {
			err = errors.Join(err, c.Discard())
		}
		return
	}
	s, err := c.Claim()
	if err != nil {
		err = errors.Join(err, c.Discard())
		return
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	if err = s.Start(ctx); err != nil {
		return
	}
	var buf [320]int16
	for c.Stats().FirstNonzero.IsZero() {
		if _, err = s.Read(ctx, buf[:]); err != nil {
			return
		}
	}
	err = s.Stop(ctx)
	return
}

func p95(v []float64) *float64 {
	if len(v) == 0 {
		return nil
	}
	slices.Sort(v)
	p := v[(95*len(v)-1)/100]
	return &p
}

func summarize(trials []trial, state string) summary {
	var s summary
	var callbacks, nonzero []float64
	for _, t := range trials {
		if t.State != state {
			continue
		}
		s.Count++
		if t.Failure != "" || t.Nonzero == nil || t.Callback == nil || !t.Released {
			s.Failures++
			continue
		}
		callbacks = append(callbacks, *t.Callback)
		nonzero = append(nonzero, *t.Nonzero)
	}
	s.Callback, s.Nonzero = p95(callbacks), p95(nonzero)
	return s
}

func run(ctx context.Context, uid string, n int, idle time.Duration) (r report) {
	r.Hold, r.Threshold, r.Idle, r.Released = 100, 150, ms(idle), true
	devices, err := sysmic.Devices()
	if err != nil {
		r.Failure = err.Error()
		return
	}
	d, err := sysmic.Select(devices, uid)
	if err != nil {
		r.Failure = err.Error()
		return
	}
	r.UID, r.Transport = d.UID, d.Transport
	defer func() {
		r.Cold, r.Hot = summarize(r.Trials, "cold"), summarize(r.Trials, "hot")
		r.Pass = r.Cold.Count == n && r.Cold.Failures == 0 && r.Cold.Callback != nil && *r.Cold.Callback <= 50 && *r.Cold.Nonzero <= 50
	}()
	for range n {
		select {
		case <-ctx.Done():
			r.Failure = ctx.Err().Error()
			return
		case <-time.After(idle):
		}
		for _, state := range []string{"cold", "hot"} {
			t := measure(ctx, d.UID, state)
			r.Trials = append(r.Trials, t)
			if !t.Released {
				r.Released = false
				r.Failure = "queue disposal failed"
				return
			}
			if t.Failure != "" && t.Callback == nil {
				r.Failure = t.Failure
				return
			}
		}
	}
	return
}

func main() {
	opt := flag.Bool("capture", false, "capture timing from an already authorized microphone")
	uid := flag.String("uid", "", "exact input UID (default selects a non-Bluetooth physical microphone)")
	n := flag.Int("pairs", 20, "number of cold/hot pairs")
	idle := flag.Duration("idle", 10*time.Second, "idle interval before each cold start")
	flag.Parse()
	if !*opt || *n < 1 || *idle <= 0 {
		fmt.Fprintln(os.Stderr, "requires -capture, positive -pairs and -idle")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	r := run(ctx, *uid, *n, *idle)
	cancel()
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil || r.Failure != "" || r.Cold.Failures+r.Hot.Failures > 0 {
		os.Exit(1)
	}
}
