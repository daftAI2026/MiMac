// [INPUT] A growing pending mono s16le PCM prefix for one early-piece search.
// [OUTPUT] The legacy early-piece cut using incrementally accumulated frame energy.
// [POS] One consumer owns the cache and resets it whenever pending audio is consumed or discarded.
package localasr

import "encoding/binary"

const (
	pauseFrameSamples     = SampleRate / 50 // 20 ms
	pauseSearchStartFrame = earlyPieceWindowStart / pauseFrameSamples
	pauseSearchEndFrame   = earlyPieceWindowEnd / pauseFrameSamples
	pauseSearchFrameCount = pauseSearchEndFrame - pauseSearchStartFrame
)

// pauseFrameCache stores only per-frame energy, never PCM. It is valid while
// successive cut calls receive the same pending prefix with appended samples.
// Reset it after any consume attempt, success or failure, before searching a
// different pending prefix.
type pauseFrameCache struct {
	energy         [pauseSearchFrameCount]int64
	frameCount     int
	peak           int64
	scannedSamples int64
}

// cut matches earlyPieceCut while scanning only newly complete 20 ms frames.
// The relative threshold can change as the prefix grows, so classification is
// repeated over cached scalar energies on each call.
func (c *pauseFrameCache) cut(pcm []byte) (int, bool) {
	samples := len(pcm) / 2
	if samples < earlyPieceMinPending {
		c.resetIfShrunk(0)
		return 0, false
	}
	end := min(pauseSearchEndFrame, samples/pauseFrameSamples)
	if end <= pauseSearchStartFrame {
		c.resetIfShrunk(0)
		return 0, false
	}
	targetFrames := end - pauseSearchStartFrame
	c.resetIfShrunk(targetFrames)
	for i := c.frameCount; i < targetFrames; i++ {
		begin := (pauseSearchStartFrame + i) * pauseFrameSamples * 2
		frame := pcm[begin : begin+pauseFrameSamples*2]
		var sum int64
		for j := 0; j < len(frame); j += 2 {
			v := int64(int16(binary.LittleEndian.Uint16(frame[j:])))
			if v < 0 {
				v = -v
			}
			sum += v
		}
		c.energy[i] = sum
		c.peak = max(c.peak, sum)
		c.scannedSamples += pauseFrameSamples
	}
	c.frameCount = targetFrames

	energy := c.energy[:c.frameCount]
	threshold := c.peak / 32
	minFrames := earlyPiecePauseSamples / pauseFrameSamples
	best, bestRun := -1, 0
	for i := 0; i < len(energy); {
		if energy[i] > threshold {
			i++
			continue
		}
		j := i + 1
		for j < len(energy) && energy[j] <= threshold {
			j++
		}
		closed := j < len(energy) || samples > earlyPieceWindowEnd
		if run := j - i; closed && run >= minFrames && run > bestRun {
			best, bestRun = i+(run/2), run
		}
		i = j
	}
	if best >= 0 {
		return (pauseSearchStartFrame + best) * pauseFrameSamples * 2, true
	}
	if samples < earlyPieceWindowEnd {
		return 0, false
	}
	fallbackFrames := earlyPieceFallbackSamples / pauseFrameSamples
	bestWindow, lowest := 0, int64(-1)
	var sum int64
	for i := 0; i < fallbackFrames; i++ {
		sum += energy[i]
	}
	lowest = sum
	for i := 1; i+fallbackFrames <= len(energy); i++ {
		sum += energy[i+fallbackFrames-1] - energy[i-1]
		if sum < lowest {
			bestWindow, lowest = i, sum
		}
	}
	return ((pauseSearchStartFrame+bestWindow)*pauseFrameSamples + earlyPieceFallbackSamples/2) * 2, true
}

// reset clears cached measurements and scan accounting before the cache is
// used with another pending prefix.
func (c *pauseFrameCache) reset() {
	clear(c.energy[:])
	c.frameCount = 0
	c.peak = 0
	c.scannedSamples = 0
}

func (c *pauseFrameCache) resetIfShrunk(targetFrames int) {
	if targetFrames < c.frameCount {
		c.reset()
	}
}
