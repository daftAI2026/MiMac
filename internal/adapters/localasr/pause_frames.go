// [INPUT] A growing pending mono s16le PCM prefix for one fixed pause-search mode.
// [OUTPUT] Ordinary and early cuts using incrementally accumulated frame energy.
// [POS] One consumer owns the cache and resets it whenever pending audio is consumed or discarded.
package localasr

import (
	"encoding/binary"
	"slices"
)

const (
	pauseFrameSamples     = SampleRate / 50 // 20 ms
	pauseSearchEndFrame   = earlyPieceWindowEnd / pauseFrameSamples
	pauseSearchFrameCount = (managedPieceMaxSamples - managedPieceMinSamples + managedPiecePauseSamples) / pauseFrameSamples
)

// pauseFrameCache stores only per-frame energy, never PCM. It is valid while
// successive cut calls receive the same pending prefix with appended samples.
// Reset it after any consume attempt, success or failure, before searching a
// different pending prefix.
type pauseFrameCache struct {
	voice            *pauseVoice // only for explicitly enabled early cuts
	energy           [pauseSearchFrameCount]int64
	frameCount       int
	peak, secondPeak int64
	preferSparse     bool
	scannedSamples   int64
}

// cut applies the early schedule while scanning only newly complete 20 ms frames.
// The relative threshold can change as the prefix grows, so classification is
// repeated over cached scalar energies on each call.
func (c *pauseFrameCache) cut(pcm []byte) (int, bool) {
	return c.cutFrom(pcm, earlyPieceWindowStart)
}

func (c *pauseFrameCache) cutFrom(pcm []byte, windowStartSamples int) (int, bool) {
	samples := len(pcm) / 2
	if samples < earlyPieceMinPending {
		c.resetIfShrunk(0)
		return 0, false
	}
	start := windowStartSamples / pauseFrameSamples
	end := min(pauseSearchEndFrame, samples/pauseFrameSamples)
	if end <= start {
		c.resetIfShrunk(0)
		return 0, false
	}
	energy := c.measure(pcm, start, start, end)
	threshold := c.speechPeak() / 32
	quiet := threshold
	if c.preferSparse {
		quiet = lowNoiseCeiling(energy, threshold)
	}
	minFrames := earlyPiecePauseSamples / pauseFrameSamples
	best, bestRun := -1, 0
	for i := 0; i < len(energy); {
		if energy[i] > threshold {
			i++
			continue
		}
		// Bridge only isolated fluctuations. Three consecutive frames
		// above the original threshold mark an onset even at low level.
		j, below, above := i, 0, 0
		for j < len(energy) && energy[j] <= quiet {
			if energy[j] <= threshold {
				below++
				above = 0
			} else {
				above++
				if above == 3 {
					j -= above - 1
					break
				}
			}
			j++
		}
		closed := j < len(energy) || samples > earlyPieceWindowEnd
		if run := j - i; closed && below >= minFrames && 2*below >= run && run > bestRun {
			best, bestRun = i+(run/2), run
			// When the search starts in silence and an impulse masks
			// the soft onset, the true gap midpoint is unknown. Keep
			// one pause of lead-in for the next chunk, never moving
			// past a confirmed return to activity.
			if i == 0 && j < len(energy) && run > 2*minFrames && c.peak > c.speechPeak() {
				best = j - minFrames
			}
		}
		i = j
	}
	if best >= 0 {
		return (start + best) * pauseFrameSamples * 2, true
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
	return ((start+bestWindow)*pauseFrameSamples + earlyPieceFallbackSamples/2) * 2, true
}

// Low-level background noise can interrupt an otherwise quiet gap. Allow
// fluctuations up to 6 dB above its lower decile only for a low noise floor
// (at most -60 dBFS) already below the original threshold. Never lower
// the required count of quiet frames or reclassify a sustained weak word.
func lowNoiseCeiling(energy []int64, threshold int64) int64 {
	const limit = 32 * pauseFrameSamples
	if threshold >= 2*limit || threshold == 0 || len(energy) == 0 {
		return threshold
	}
	var scratch [pauseSearchEndFrame]int64
	values := scratch[:len(energy)]
	copy(values, energy)
	slices.Sort(values)
	floor := values[len(values)/10]
	if floor > limit || floor > threshold {
		return threshold
	}
	return max(threshold, 2*floor)
}

// reset clears cached measurements and scan accounting before the cache is
// used with another pending prefix.
func (c *pauseFrameCache) reset() {
	clear(c.energy[:])
	c.frameCount = 0
	c.peak, c.secondPeak = 0, 0
	c.scannedSamples = 0
}

func (c *pauseFrameCache) resetIfShrunk(targetFrames int) {
	if targetFrames < c.frameCount {
		c.reset()
	}
}

// measure visits each complete frame once. The press chooses one schedule
// before accepting audio, so start and peakBegin stay fixed until reset.
func (c *pauseFrameCache) measure(pcm []byte, start, peakBegin, end int) []int64 {
	targetFrames := end - start
	c.resetIfShrunk(targetFrames)
	if c.voice != nil && c.frameCount == 0 && targetFrames > 0 {
		c.voice.prime(pcm[:start*pauseFrameSamples*2])
	}
	for i := c.frameCount; i < targetFrames; i++ {
		begin := (start + i) * pauseFrameSamples * 2
		frame := pcm[begin : begin+pauseFrameSamples*2]
		var sum int64
		if c.voice != nil {
			sum = c.voice.energy(frame)
		} else {
			for j := 0; j < len(frame); j += 2 {
				v := int64(int16(binary.LittleEndian.Uint16(frame[j:])))
				if v < 0 {
					v = -v
				}
				sum += v
			}
		}
		c.energy[i] = sum
		if start+i >= peakBegin {
			c.secondPeak = max(c.secondPeak, min(c.peak, sum))
			c.peak = max(c.peak, sum)
		}
		c.scannedSamples += pauseFrameSamples
	}
	c.frameCount = targetFrames

	return c.energy[:c.frameCount]
}

// A single transient must not classify every other frame as silence.
// Keep the usual threshold whenever a second frame exceeds it.
func (c *pauseFrameCache) speechPeak() int64 {
	if c.secondPeak <= c.peak/32 {
		return c.secondPeak
	}
	return c.peak
}

// managedCut prefers a completed low-energy pause between 20 and 45
// seconds. An open quiet tail is left alone while more capture may arrive.
// At 45 seconds, retain pieceCut's existing near-30-second fallback.
func (c *pauseFrameCache) managedCut(pcm []byte) (int, bool) {
	const frameSamples = SampleRate / 50 // 20 ms
	const minFrames = managedPiecePauseSamples / frameSamples
	const minFrame = managedPieceMinSamples / frameSamples
	const maxFrame = managedPieceMaxSamples / frameSamples
	const targetFrame = 30 * 50
	const lookStartFrame = minFrame - minFrames
	samples := len(pcm) / 2
	endFrame := min(samples, managedPieceMaxSamples) / frameSamples
	if endFrame <= minFrame {
		return 0, false
	}
	energy := c.measure(pcm, lookStartFrame, minFrame, endFrame)
	threshold := c.speechPeak() / 32
	best, bestRun := -1, 0
	bestDistance := maxFrame
	var prevEnd, prevRun, prevCenter int
	for i := 0; i < len(energy); {
		if energy[i] > threshold {
			i++
			continue
		}
		j := i + 1
		for j < len(energy) && energy[j] <= threshold {
			j++
		}
		run := j - i
		center := lookStartFrame + i + run/2
		closed := j < len(energy)
		if closed && run >= minFrames && center >= minFrame && center <= maxFrame {
			// Two long pauses around a brief utterance are a safer place
			// to bound repeated speech than a later, longer silence. Use
			// only closed gaps in the original search range. A lone pop
			// separating quiet frames does not qualify as an utterance.
			if c.preferSparse {
				gap := min(prevRun, run)
				voice := i - prevEnd
				if gap >= SampleRate/frameSamples && voice >= minFrames && voice <= gap {
					return prevCenter * frameSamples * 2, true
				}
				prevEnd, prevRun, prevCenter = j, run, center
			}
			distance := center - targetFrame
			if distance < 0 {
				distance = -distance
			}
			if run > bestRun || run == bestRun && distance < bestDistance {
				best, bestRun, bestDistance = center, run, distance
			}
		}
		i = j
	}
	if best >= 0 {
		return best * frameSamples * 2, true
	}
	if samples < managedPieceMaxSamples {
		return 0, false
	}
	return fullWindowCut(energy[minFrames:], c.speechPeak()), true
}

// Choose the midpoint of the longest quiet run (at least 300 ms), or the
// quietest 100 ms when speech continues. Ties favor 30 s. This is a relative
// energy heuristic, never an endpoint or a license to discard weak samples.
func pieceCut(pcm []byte) int {
	var c pauseFrameCache
	energy := c.measure(pcm, 20*50, 20*50, 45*50)
	return fullWindowCut(energy, c.speechPeak())
}

func fullWindowCut(energy []int64, peak int64) int {
	const frame = pauseFrameSamples * 2
	const lo, target = 20 * 50, 30 * 50
	distance := func(i int) int { return max(i-(target-lo), target-lo-i) }
	best, run, longest := target-lo, 0, 0
	var window, lowest int64 = 0, -1
	for i, e := range energy {
		window += e
		if i >= 5 {
			window -= energy[i-5]
		}
		if i >= 4 && longest == 0 && (lowest < 0 || window < lowest || window == lowest && distance(i-2) < distance(best)) {
			lowest, best = window, i-2
		}
		if e > peak/32 {
			run = 0
			continue
		}
		run++
		center := i + 1 - run/2
		if run >= 15 && (run > longest || run == longest && distance(center) < distance(best)) {
			longest, best = run, center
		}
	}
	return (lo + best) * frame
}
