package localasr

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"testing"
)

// A low rumble masks the longer gap. Keep the exact input for the decoder,
// including the last incomplete frame, regardless of the scoring policy.
func TestRemotePauseScoringPreservesPCM(t *testing.T) {
	x := make([]int16, 20*SampleRate+83)
	for i := range x {
		freq, level := float64(700), float64(1600)
		switch {
		case i >= 13*SampleRate && i < 13*SampleRate+SampleRate*4/5:
			freq, level = 20, 520
		case i >= 16*SampleRate && i < 16*SampleRate+SampleRate*2/5:
			level = 0
		}
		x[i] = int16(level * math.Sin(2*math.Pi*freq*float64(i)/SampleRate))
	}
	x[len(x)-1] = -17326
	var original bytes.Buffer
	if err := binary.Write(&original, binary.LittleEndian, x); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                      string
		remote, mlx, ready, small bool
		want                      int
	}{
		{"remote", true, true, true, true, 13400},
		{"microphone", false, true, true, true, 16200},
		{"fallback", true, false, true, true, 16200},
		{"cold", true, true, false, true, 16200},
		{"other-model", true, true, true, false, 16200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got bytes.Buffer
			var ends []int
			s := newContinuousSink(t.Context(), func(_ context.Context, b []byte) (string, error) {
				got.Write(b)
				ends = append(ends, got.Len()/2)
				return "word", nil
			})
			defer s.Close()
			s.preferSparse = tc.small
			if err := s.enableEarlySegmentation(nil); err != nil {
				t.Fatal(err)
			}
			load := &workerLoad{worker: &modelWorker{}, done: make(chan struct{})}
			if tc.small {
				load.model.ID = "qwen3-asr-0-6b"
			}
			if tc.ready {
				close(load.done)
			}
			if tc.mlx {
				load.worker.backend = mlxBackend
			}
			rec := &Recognizer{Sink: s, load: load}
			if tc.remote {
				rec.UseRemotePauseScoring()
			}
			if err := s.TryWrite(x[:20*SampleRate]); err != nil {
				t.Fatal(err)
			}
			waitContinuousIdle(t, s)
			if err := s.TryWrite(x[20*SampleRate:]); err != nil {
				t.Fatal(err)
			}
			if err := s.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), original.Bytes()) || len(ends) != 2 {
				t.Fatalf("invalid coverage %v", ends)
			}
			ms := ends[0] * 1000 / SampleRate
			if ms < tc.want-20 || ms > tc.want+20 {
				t.Fatalf("cut %d ms, want %d ms within one frame", ms, tc.want)
			}
		})
	}
}

func TestRemotePauseEnergyRecheckAndRebase(t *testing.T) {
	samples := make([]int16, 45*SampleRate)
	for i := range samples {
		samples[i] = int16((i*137)%1933 - 815)
	}
	b := pauseTestBytes(samples)
	c := pauseFrameCache{preferSparse: true, voice: &pauseVoice{}}
	for _, start := range []int{0, 236480, 236480 + pauseFrameSamples/2} {
		c.reset()
		for _, sec := range []int{20, 21, 21, 25, 20} {
			p := b[2*start : 2*(start+sec*SampleRate)]
			cut, ok := c.cutFrom(p, earlyPieceWindowStart)
			fresh := pauseFrameCache{preferSparse: true, voice: &pauseVoice{}}
			want, ready := fresh.cutFrom(p, earlyPieceWindowStart)
			if cut != want || ok != ready || c.energy != fresh.energy || c.scannedSamples != fresh.scannedSamples {
				t.Fatalf("offset=%d seconds=%d: incremental measurement differs from a fresh prefix", start, sec)
			}
		}
	}
}
func BenchmarkRemotePauseScore(b *testing.B) {
	pcm := pauseTestBytes(pauseTestPCM(25, 512))
	for _, filtered := range []bool{false, true} {
		name := "raw"
		if filtered {
			name = "filtered"
		}
		b.Run(name, func(b *testing.B) {
			var c pauseFrameCache
			c.preferSparse = true
			if filtered {
				c.voice = &pauseVoice{}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				c.reset()
				for sec := 20; sec <= 25; sec++ {
					c.cutFrom(pcm[:2*sec*SampleRate], earlyPieceWindowStart)
				}
			}
		})
	}
}
