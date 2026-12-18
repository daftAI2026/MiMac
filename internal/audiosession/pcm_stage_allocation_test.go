package audiosession

import (
	"errors"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

var pcmStageBenchmarkSink *pcmStage

func BenchmarkPCMStagePrepareSession(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		pcmStageBenchmarkSink = newPCMStage(16000)
	}
}

func BenchmarkPCMStagePrepareSessionWithFirstBlock(b *testing.B) {
	pcm := make([]int16, 320)
	b.ReportAllocs()
	for b.Loop() {
		stage := newPCMStage(16000)
		if err := stage.append(pcm); err != nil {
			b.Fatal(err)
		}
		pcmStageBenchmarkSink = stage
	}
}

func TestPCMStageBackingGrowsWithoutChangingTwoSecondBudget(t *testing.T) {
	stage := newPCMStage(16000)
	if stage.capacity != 2*16000 || len(stage.samples) != 0 {
		t.Fatalf("initial logical/backing capacity=(%d,%d), want (32000,0)", stage.capacity, len(stage.samples))
	}
	if free, terminal := stage.readCapacity(320); free != 320 || terminal || len(stage.samples) != 0 {
		t.Fatalf("first source read capacity=(%d,%t), backing=%d", free, terminal, len(stage.samples))
	}
	block := make([]int16, 320)
	for i := range block {
		block[i] = int16(i + 1)
	}
	if err := stage.append(block); err != nil {
		t.Fatal(err)
	}
	if len(stage.samples) != len(block) || stage.freeLocked() != stage.capacity-len(block) {
		t.Fatalf("first growth backing=%d logical free=%d", len(stage.samples), stage.freeLocked())
	}
	if err := stage.append(block); err != nil {
		t.Fatal(err)
	}
	if len(stage.samples) != 2*len(block) || stage.capacity != 2*16000 {
		t.Fatalf("second growth backing=%d logical capacity=%d", len(stage.samples), stage.capacity)
	}
	remaining := make([]int16, stage.capacity-stage.count)
	for i := range remaining {
		remaining[i] = int16(i)
	}
	if err := stage.append(remaining); err != nil {
		t.Fatal(err)
	}
	if stage.freeLocked() != 0 || len(stage.samples) != stage.capacity {
		t.Fatalf("full stage backing=%d free=%d logical=%d", len(stage.samples), stage.freeLocked(), stage.capacity)
	}
	if err := stage.append([]int16{1}); !errors.Is(err, errPCMStageFull) || stage.count != stage.capacity {
		t.Fatalf("over-budget append error=%v count=%d capacity=%d", err, stage.count, stage.capacity)
	}
}

func TestPCMStageGrowthClearsRetiredBacking(t *testing.T) {
	stage := newPCMStage(16000)
	block := make([]int16, 320)
	for i := range block {
		block[i] = int16(i + 1)
	}
	testutil.NoError(t, stage.append(block))
	retired := stage.samples
	testutil.NoError(t, stage.append(block))
	if len(stage.samples) <= len(retired) {
		t.Fatal("second block did not grow the PCM stage")
	}
	for i, sample := range retired {
		if sample != 0 {
			t.Fatalf("retired PCM backing still contains a sample at offset %d", i)
		}
	}
}
