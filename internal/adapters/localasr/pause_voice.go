// [INPUT] A remote live session and frozen PCM from its current unconfirmed prefix.
// [OUTPUT] Speech-band energy for early pause selection only, in original sample coordinates.
// [POS] Owned by the continuous consumer. Neither capture nor recognition sees filtered PCM.
package localasr

import (
	"encoding/binary"
	"math"
)

// UseRemotePauseScoring opts this press into low-frequency rejection when
// selecting early cuts. Never wait for a model load to plan a piece.
func (r *Recognizer) UseRemotePauseScoring() {
	s, ok := r.Sink.(*continuousSink)
	if !ok || r.load == nil || r.load.model.ID != "qwen3-asr-0-6b" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.earlyEnabled && s.preferSparse && s.acceptedSamples == 0 && !s.sealed && !s.closed {
		s.remoteScoring = r.load
	}
}

func (s *continuousSink) newPauseFrames() *pauseFrameCache {
	c := &pauseFrameCache{preferSparse: s.preferSparse}
	if load := s.remoteScoring; load != nil && s.earlyEnabled {
		select {
		case <-load.done:
			if load.err == nil && load.worker != nil && load.worker.backend == mlxBackend {
				c.voice = &pauseVoice{}
			}
		default:
		}
	}
	return c
}

// Two second-order Butterworth sections, 80 Hz high-pass at SampleRate.
// Keep delay elements per prefix, coefficients shared by all presses.
type pauseSection struct{ gain, feedback1, feedback2 float64 }

var pauseCoefficients = func() [2]pauseSection {
	var sections [2]pauseSection
	w := 2 * math.Pi * 80 / SampleRate
	sn, cs := math.Sincos(w)
	for i := range sections {
		alpha := sn * math.Cos(float64(2*i+1)*math.Pi/8)
		sections[i] = pauseSection{(1 + cs) / (2 * (1 + alpha)), 2 * cs / (1 + alpha), (alpha - 1) / (1 + alpha)}
	}
	return sections
}()

type pauseVoice struct{ delay [2][2]float64 }

func (v *pauseVoice) filter(x float64) float64 {
	for i, b := range pauseCoefficients {
		a := x * b.gain
		y := a + v.delay[i][0]
		v.delay[i][0] = v.delay[i][1] - 2*a + b.feedback1*y
		v.delay[i][1] = a + b.feedback2*y
		x = y
	}
	return x
}

// A new search begins well inside the pending audio. Replay one second of
// real lead-in to settle the filter (>180 time constants at the slowest pole).
// This also handles a shifted or half-frame cut without keeping a second PCM buffer.
func (v *pauseVoice) prime(prefix []byte) {
	*v = pauseVoice{}
	for i := max(0, len(prefix)-2*SampleRate); i < len(prefix); i += 2 {
		v.filter(float64(int16(binary.LittleEndian.Uint16(prefix[i:]))))
	}
}

func (v *pauseVoice) energy(frame []byte) int64 {
	var sum int64
	for j := 0; j < len(frame); j += 2 {
		x := float64(int16(binary.LittleEndian.Uint16(frame[j:])))
		y := int64(math.Round(v.filter(x)))
		y = max(int64(math.MinInt16), min(int64(math.MaxInt16), y))
		sum += max(y, -y)
	}
	return sum
}
