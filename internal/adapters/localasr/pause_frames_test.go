package localasr

import (
	"context"
	"encoding/binary"
	"fmt"
	"testing"
)

func TestPauseFrameCacheMatchesLegacyOnGrowingPrefixes(t *testing.T) {
	const seconds = 26
	checkpoints := []int{15, 20, 21, 22, 23, 24, 25, 25*SampleRate + 1}
	cases := []struct {
		name  string
		setup func([]int16)
	}{
		{
			name: "closed threshold pause",
			setup: func(pcm []int16) {
				setPauseTestFrames(pcm, 900, 915, 32)
			},
		},
		{
			name:  "no pause",
			setup: func([]int16) {},
		},
		{
			name: "open quiet tail",
			setup: func(pcm []int16) {
				setPauseTestFrames(pcm, 1000, len(pcm)/(SampleRate/50), 0)
			},
		},
		{
			name: "equal pause runs",
			setup: func(pcm []int16) {
				setPauseTestFrames(pcm, 550, 565, 32)
				setPauseTestFrames(pcm, 600, 615, 32)
			},
		},
		{
			name: "above relative threshold",
			setup: func(pcm []int16) {
				setPauseTestFrames(pcm, 900, 915, 33)
			},
		},
		{
			name: "short quiet run",
			setup: func(pcm []int16) {
				setPauseTestFrames(pcm, 900, 914, 0)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pcm := pauseTestPCM(seconds, 1024)
			tc.setup(pcm)
			data := pauseTestBytes(pcm)
			var cache pauseFrameCache
			for _, endSamples := range checkpoints {
				prefix := data[:endSamples*2]
				gotCut, gotReady := cache.cut(prefix)
				wantCut, wantReady := legacyEarlyPieceCutForTest(prefix)
				if gotCut != wantCut || gotReady != wantReady {
					t.Fatalf("samples=%d got=(%d,%t), legacy=(%d,%t)", endSamples, gotCut, gotReady, wantCut, wantReady)
				}
			}
		})
	}
}

func TestPauseFrameCacheThresholdAndTieBreak(t *testing.T) {
	pcm := pauseTestPCM(26, 1024)
	setPauseTestFrames(pcm, 550, 565, 32) // energy == peak/32 is quiet.
	setPauseTestFrames(pcm, 600, 615, 32)
	data := pauseTestBytes(pcm)

	var cache pauseFrameCache
	cut, ready := cache.cut(data[:20*SampleRate*2])
	want := 557 * (SampleRate / 50) * 2
	if !ready || cut != want {
		t.Fatalf("equal longest runs: cut=%d ready=%t, want first midpoint %d", cut, ready, want)
	}

	pcm = pauseTestPCM(26, 1024)
	setPauseTestFrames(pcm, 550, 565, 33) // just above peak/32 is not quiet.
	data = pauseTestBytes(pcm)
	cache.reset()
	if cut, ready = cache.cut(data[:20*SampleRate*2]); ready || cut != 0 {
		t.Fatalf("above-threshold run got cut=%d ready=%t", cut, ready)
	}

	pcm = pauseTestPCM(26, 1024)
	data = pauseTestBytes(pcm)
	cache.reset()
	if cut, ready = cache.cut(data[:25*SampleRate*2]); !ready || cut != (10*SampleRate+earlyPieceFallbackSamples/2)*2 {
		t.Fatalf("equal fallback windows got cut=%d ready=%t", cut, ready)
	}
}

func TestPauseFrameCacheOpenQuietTailAndTruncation(t *testing.T) {
	pcm := pauseTestPCM(26, 1024)
	setPauseTestFrames(pcm, 1000, len(pcm)/(SampleRate/50), 0)
	data := pauseTestBytes(pcm)
	var cache pauseFrameCache

	for _, seconds := range []int{20, 24, 25} {
		cut, ready := cache.cut(data[:seconds*SampleRate*2])
		wantCut, wantReady := legacyEarlyPieceCutForTest(data[:seconds*SampleRate*2])
		if cut != wantCut || ready != wantReady {
			t.Fatalf("open tail at %ds got=(%d,%t), legacy=(%d,%t)", seconds, cut, ready, wantCut, wantReady)
		}
	}
	// Once a sample beyond the 25 s search ceiling arrives, the quiet run is
	// closed even though no additional search frame is eligible.
	cut, ready := cache.cut(data[:25*SampleRate*2+2])
	want := 1125 * (SampleRate / 50) * 2
	if !ready || cut != want {
		t.Fatalf("closed tail got cut=%d ready=%t, want midpoint %d", cut, ready, want)
	}

	cache.reset()
	prefix := 15 * SampleRate
	if _, _ = cache.cut(data[:prefix*2+1]); cache.scannedSamples != 5*SampleRate {
		t.Fatalf("odd byte changed scan count: %d", cache.scannedSamples)
	}
	if _, _ = cache.cut(data[:(prefix+pauseFrameSamples-1)*2]); cache.scannedSamples != 5*SampleRate {
		t.Fatalf("incomplete frame changed scan count: %d", cache.scannedSamples)
	}
	if _, _ = cache.cut(data[:(prefix+pauseFrameSamples)*2]); cache.scannedSamples != 5*SampleRate+pauseFrameSamples {
		t.Fatalf("complete frame scan count: %d", cache.scannedSamples)
	}
	cache.reset()
	if cache.scannedSamples != 0 || cache.frameCount != 0 || cache.peak != 0 {
		t.Fatalf("reset left measurements: %+v", cache)
	}
}

func TestPauseFrameCacheScansOnlyNewFrames(t *testing.T) {
	pcm := pauseTestBytes(pauseTestPCM(25, 1024))
	var cache pauseFrameCache
	for seconds := 20; seconds <= 25; seconds++ {
		prefix := pcm[:seconds*SampleRate*2]
		cache.cut(prefix)
		wantScanned := int64((seconds - 10) * SampleRate)
		if cache.scannedSamples != wantScanned {
			t.Fatalf("at %ds scanned %d samples, want %d", seconds, cache.scannedSamples, wantScanned)
		}
	}
	cache.cut(pcm)
	if cache.scannedSamples != 15*SampleRate {
		t.Fatalf("same prefix rescanned audio: %d samples", cache.scannedSamples)
	}
	cache.reset()
	if _, _ = cache.cut(pcm[:20*SampleRate*2]); cache.scannedSamples != 10*SampleRate {
		t.Fatalf("reset did not start a fresh search: %d", cache.scannedSamples)
	}
}

var pauseBenchmarkCut int
var pauseBenchmarkReady bool

func BenchmarkPauseFrameCacheGrowingPrefixes(b *testing.B) {
	pcm := pauseTestBytes(pauseTestPCM(25, 1024))
	prefixes := make([][]byte, 0, 6)
	for seconds := 20; seconds <= 25; seconds++ {
		prefixes = append(prefixes, pcm[:seconds*SampleRate*2])
	}
	b.ReportAllocs()
	b.Run("legacy", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			for _, prefix := range prefixes {
				pauseBenchmarkCut, pauseBenchmarkReady = legacyEarlyPieceCutForTest(prefix)
			}
		}
	})
	b.Run("incremental", func(b *testing.B) {
		var cache pauseFrameCache
		for i := 0; i < b.N; i++ {
			for _, prefix := range prefixes {
				pauseBenchmarkCut, pauseBenchmarkReady = cache.cut(prefix)
			}
			cache.reset()
		}
	})
}

func pauseTestPCM(seconds int, value int16) []int16 {
	pcm := make([]int16, seconds*SampleRate)
	for i := range pcm {
		pcm[i] = value
	}
	return pcm
}

func setPauseTestFrames(pcm []int16, start, end int, value int16) {
	const frameSamples = SampleRate / 50
	for i := start * frameSamples; i < min(end*frameSamples, len(pcm)); i++ {
		pcm[i] = value
	}
}

func pauseTestBytes(pcm []int16) []byte {
	data := make([]byte, len(pcm)*2)
	for i, value := range pcm {
		binary.LittleEndian.PutUint16(data[i*2:], uint16(value))
	}
	return data
}

// Keep the pre-cache implementation as a differential oracle so updates to
// constants or boundary semantics have to pass the old behavior exactly.
func legacyEarlyPieceCutForTest(pcm []byte) (int, bool) {
	const frameSamples = SampleRate / 50
	const minFrames = earlyPiecePauseSamples / frameSamples
	const fallbackFrames = earlyPieceFallbackSamples / frameSamples
	samples := len(pcm) / 2
	if samples < earlyPieceMinPending {
		return 0, false
	}
	start := earlyPieceWindowStart / frameSamples
	end := min(earlyPieceWindowEnd/frameSamples, samples/frameSamples)
	if end <= start {
		return 0, false
	}
	energy := make([]int64, end-start)
	peak := int64(0)
	for i := range energy {
		begin := (start + i) * frameSamples * 2
		frame := pcm[begin : begin+frameSamples*2]
		for j := 0; j < len(frame); j += 2 {
			v := int64(int16(binary.LittleEndian.Uint16(frame[j:])))
			if v < 0 {
				v = -v
			}
			energy[i] += v
		}
		peak = max(peak, energy[i])
	}
	threshold := peak / 32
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
		return (start + best) * frameSamples * 2, true
	}
	if samples < earlyPieceWindowEnd {
		return 0, false
	}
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
	return ((start+bestWindow)*frameSamples + earlyPieceFallbackSamples/2) * 2, true
}

func Example_pauseFrameCache() {
	pcm := pauseTestBytes(pauseTestPCM(25, 1024))
	var cache pauseFrameCache
	cut, ready := cache.cut(pcm)
	fmt.Printf("cut=%d ready=%t scanned=%d", cut, ready, cache.scannedSamples)
	// Output: cut=321600 ready=true scanned=240000
}

func earlyPieceCut(pcm []byte) (int, bool) {
	var cache pauseFrameCache
	return cache.cut(pcm)
}

func TestConsumerOwnsPauseFrameCache(t *testing.T) {
	for _, stop := range []bool{true, false} {
		s := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "段", nil })
		if err := s.enableEarlyPieces(func(string, int64, int64) {}); err != nil {
			t.Fatal(err)
		}
		write := func(seconds int) {
			t.Helper()
			if err := s.TryWrite(pauseTestPCM(seconds, 512)); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			running := s.running
			s.mu.Unlock()
			if running != nil {
				<-running
			}
		}
		write(20)
		first := s.frames
		if first == nil || first.scannedSamples != 10*SampleRate {
			t.Fatal("first scan")
		}
		write(1)
		if s.frames != first || first.scannedSamples != 11*SampleRate {
			t.Fatal("lost growing prefix")
		}
		if !stop {
			write(4)
			if s.coveredSamples == 0 || first.scannedSamples != 0 {
				t.Fatal("stale frames after consumption")
			}
			if err := s.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if s.frames != nil || s.coveredSamples != 25*SampleRate {
				t.Fatal("incomplete seal")
			}
		}
		if err := s.Close(); err != nil || s.frames != nil {
			t.Fatal("cache survived close")
		}
	}
}

func TestManagedGrowingSearchKeepsCoverageAndScansOnlyNewFrames(t *testing.T) {
	data := pauseTestBytes(pauseTestPCM(45, 300))
	var growing pauseFrameCache
	for seconds := 30; seconds <= 45; seconds++ {
		prefix := data[:seconds*SampleRate*2]
		cut, ok := growing.managedCut(prefix)
		var fresh pauseFrameCache
		want, ready := fresh.managedCut(prefix)
		if cut != want || ok != ready || ok != (seconds == 45) || ok && cut != 30*SampleRate*2 {
			t.Fatalf("second %d: incremental (%d,%t) fresh (%d,%t)", seconds, cut, ok, want, ready)
		}
		if int(growing.scannedSamples) != seconds*SampleRate-managedPieceMinSamples+managedPiecePauseSamples {
			t.Fatalf("rescan at %ds: %d", seconds, growing.scannedSamples)
		}
	}
}

func TestSingleTransientCannotMaskQuietSpeech(t *testing.T) {
	for _, early := range []bool{false, true} {
		data := pauseTestPCM(35, 60)
		start := 20
		if early {
			start = 10
		}
		setPauseTestFrames(data, (start+5)*50, (start+5)*50+1, 20000)
		setPauseTestFrames(data, (start+7)*50, (start+8)*50, 0)
		pcm := pauseTestBytes(data)
		var c pauseFrameCache
		var n int
		var ok bool
		if early {
			n, ok = c.cut(pcm[:20*SampleRate*2])
		} else {
			n, ok = c.managedCut(pcm)
		}
		if want := (start*2 + 15) * SampleRate; !ok || n != want {
			t.Errorf("early=%t transient selected %d samples, want quiet gap at %d", early, n/2, want/2)
		}
	}
}

func TestSparsePauseRequiresTwoClosedGaps(t *testing.T) {
	for _, tc := range []struct {
		name             string
		start, end, want int
		sparse           bool
	}{
		{"brief voice", 1150, 1250, 21, true},
		{"different decoder", 1150, 1250, 32, false},
		{"long voice", 1250, 1350, 32, true},
		{"isolated pop", 1101, 1250, 32, true},
		{"single pause", 1150, 1150, 32, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pauseTestPCM(45, 200)
			setPauseTestFrames(p, 1000, 1100, 0)
			setPauseTestFrames(p, tc.start, tc.end, 0)
			setPauseTestFrames(p, 1500, 1700, 0)
			c := pauseFrameCache{preferSparse: tc.sparse}
			got, ok := c.managedCut(pauseTestBytes(p))
			if !ok || got != tc.want*SampleRate*2 {
				t.Fatalf("cut %d want %d seconds", got/2, tc.want)
			}
		})
	}
	p := pauseTestPCM(32, 200)
	setPauseTestFrames(p, 1000, 1100, 0)
	setPauseTestFrames(p, 1150, 1600, 0)
	c := pauseFrameCache{preferSparse: true}
	if n, ok := c.managedCut(pauseTestBytes(p)); !ok || n != 21*SampleRate*2 {
		t.Fatalf("unclosed tail cut at %d", n/2)
	}
}

func TestTransientPeakRecoversOnGrowthAndResets(t *testing.T) {
	p := pauseTestPCM(21, 60)
	setPauseTestFrames(p, 750, 751, 20000)
	setPauseTestFrames(p, 1010, 1011, 15000)
	data := pauseTestBytes(p)
	c := pauseFrameCache{preferSparse: true}
	if _, ok := c.cut(data[:20*SampleRate*2]); ok {
		t.Fatal("single transient manufactured a pause")
	}
	if c.speechPeak() != 60*pauseFrameSamples {
		t.Fatal("lost low speech peak")
	}
	c.cut(data)
	if c.speechPeak() != 20000*pauseFrameSamples || c.scannedSamples != 11*SampleRate {
		t.Fatal("threshold or incremental scan changed")
	}
	c.reset()
	if c.peak != 0 || c.secondPeak != 0 || !c.preferSparse {
		t.Fatal("cache reset lost policy or kept energy")
	}
}

func TestEarlyClippedPauseWithTransientKeepsOnsetContext(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, last int
		pop         bool
		want        int
	}{
		{"clipped left gap", 500, 725, true, 710},
		{"same gap without transient", 500, 725, false, 612},
		{"short left gap", 500, 520, true, 510},
		{"complete quiet interval", 520, 720, true, 620},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := pauseTestPCM(20, 60)
			setPauseTestFrames(data, tc.first, tc.last, 0)
			if tc.pop {
				setPauseTestFrames(data, 950, 951, 22000)
			}
			var c pauseFrameCache
			cut, ok := c.cut(pauseTestBytes(data))
			if !ok || cut != tc.want*pauseFrameSamples*2 {
				t.Fatalf("got frame %d want %d", cut/(pauseFrameSamples*2), tc.want)
			}
		})
	}
}

// A quiet recording with soft background noise can have enough quiet frames
// even though individual frames keep crossing the fixed relative threshold.
func TestEarlyQuietFloor(t *testing.T) {
	for _, tc := range []struct {
		name string
		qwen bool
		high int16
		open bool
		want int
	}{
		{"low noise", true, 9, false, 562},
		{"open tail", true, 9, true, 0},
		{"unrelated model", false, 9, false, 0},
		{"weak syllables", true, 15, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcm := pauseTestPCM(20, 256)
			for _, start := range []int{550, 700, 850, 975} {
				end := start + 25
				if !tc.open && start == 975 {
					continue
				}
				if tc.open && start != 975 {
					end = start + 14
				}
				setPauseTestFrames(pcm, start, end, 5)
				for j := start + 3; j < end; j += 4 {
					setPauseTestFrames(pcm, j, j+1, tc.high)
				}
			}
			f := pauseFrameCache{preferSparse: tc.qwen}
			got, ok := f.cut(pauseTestBytes(pcm))
			if ok != (tc.want > 0) || got != tc.want*pauseFrameSamples*2 {
				t.Fatalf("cut %d, ready %v, want frame %d", got/2, ok, tc.want)
			}
		})
	}
}

func TestLowNoiseCannotBridgeWeakWord(t *testing.T) {
	// The 240 ms weak word is above the original quiet threshold but below
	// twice the noise floor. Its midpoint is not a pause.
	pcm := pauseTestPCM(20, 256)
	setPauseTestFrames(pcm, 550, 602, 5)
	setPauseTestFrames(pcm, 570, 582, 9)
	setPauseTestFrames(pcm, 800, 812, 5)
	f := pauseFrameCache{preferSparse: true}
	got, ok := f.cut(pauseTestBytes(pcm))
	if !ok || got != 560*pauseFrameSamples*2 {
		t.Fatalf("expected middle of first gap, got frame %d", got/2/pauseFrameSamples)
	}
}

func BenchmarkEarlyQuietFloor(b *testing.B) {
	pcm := pauseTestPCM(20, 256)
	for i := 500; i < 1000; i += 5 {
		setPauseTestFrames(pcm, i, i+1, 5)
	}
	data := pauseTestBytes(pcm)
	f := pauseFrameCache{preferSparse: true}
	f.cut(data)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f.cut(data)
	}
}
