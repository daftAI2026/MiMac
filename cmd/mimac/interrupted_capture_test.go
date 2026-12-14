// [INPUT] Interrupted audio sessions and retained completions.
// [OUTPUT] Cancellation and stale completion isolation assertions.
// [POS] Host interrupted-capture tests.
package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

func TestInterruptedPressKeepsWholeSourceWithoutTextDelivery(t *testing.T) {
	for _, fault := range []error{errCompatReceiverStopped, errCompatActiveReceiverMissing} {
		t.Run(fault.Error(), func(t *testing.T) { verifyInterruptedCapture(t, fault) })
	}
}

func verifyInterruptedCapture(t *testing.T, fault error) {
	interrupt := make(chan struct{})
	consumed := make(chan struct{})
	host, tasks, src, sink, _ := newTranscriptAudioHost(t, nil, func(r *audiosession.Resources) {
		r.RecoverableReceiverStop = retainSourceAfterReceiverLoss
		r.WatchReceiver = func(ctx context.Context) error {
			select {
			case <-interrupt:
				return fault
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		r.Observer = &captureObserver{consumed: consumed}
	})
	host.audioSession.deliver = func(bridge.SessionToken, string) (bool, error) {
		t.Fatal("interrupted press tried to write to the editor")
		return false, nil
	}
	press, token := beginTranscriptAudioSession(t, host)
	runHostTask(t, tasks)
	src.samples <- []int16{1, 2, 3}
	select {
	case <-sink.writes:
	case <-time.After(time.Second):
		t.Fatal("did not deliver initial source samples to the active target")
	}
	close(interrupt)
	runHostTask(t, tasks)
	if !host.coordinator.core.Snapshot().HasSession || host.interruptedRecording != nil {
		t.Fatal("did not keep collecting until physical release")
	}
	src.samples <- []int16{4, 5, 6}
	waitHostSignal(t, consumed)
	if err := host.coordinator.step(bridge.VoiceEnded(press)); err != nil {
		t.Fatal(err)
	}
	runHostTask(t, tasks)
	waitHostSignal(t, sink.closed)
	want := []int16{1, 2, 3, 4, 5, 6, 7, -7, 9}
	clip := host.interruptedRecording
	if clip == nil || clip.Token != token || clip.SampleRate != 16000 || !reflect.DeepEqual(clip.Samples, want) {
		t.Fatal("recovered recording did not match the original press through its final source block")
	}
	if len(sink.writes) != 0 || sink.drains.Load() != 0 || sink.transcriptCalls.Load() != 0 {
		t.Fatal("continued delivering to retired target")
	}
	stale := *clip
	stale.Samples = []int16{99}
	host.acceptInterruptedRecording(audiosession.Completion{ReceiverPCM: &stale, Event: bridge.SourceFailed(token)}, host.coordinator.core.Snapshot())
	if host.interruptedRecording != clip || stale.Samples != nil {
		t.Fatal("late completion replaced the available recording")
	}
}

type captureObserver struct{ consumed chan struct{} }

func (o *captureObserver) Observe(pcm []int16, _ time.Time) {
	if len(pcm) != 0 && pcm[0] == 4 {
		close(o.consumed)
	}
}
func (*captureObserver) Clear() {}
