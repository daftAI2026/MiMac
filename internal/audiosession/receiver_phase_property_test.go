package audiosession

import (
	"context"
	"errors"
	"testing"
)

// Receiver-stop fixes introduced separate handling for stops before physical
// release and stops discovered at Drain (7410395/31f9dca/693bbe8). This model
// checks arbitrary gate/stop/EOF/terminal orderings: one phase and its error
// are published together, duplicates do not replace them, and only the held
// phase emits the early ReceiverStopped event or marks its receipt.
func FuzzReceiverStopPhaseAndReceiptStayCoupled(f *testing.F) {
	f.Add([]byte{132, 137, 137})      // Gate, held-phase confirmation, duplicate.
	f.Add([]byte{132, 133, 137, 137}) // Gate, physical stop, after-release confirmation.
	f.Add([]byte{5, 132, 137})        // Ignore pre-gate confirmation, then confirm.
	f.Fuzz(func(t *testing.T, trace []byte) {
		if len(trace) > 128 {
			trace = trace[:128]
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := &resource{ctx: ctx, resources: Resources{}}
		r := &Runtime{}
		fault := errors.New("synthetic receiver stop")
		wantPhase := receiverStopPhase(receiverStopNone)
		var wantErr error
		for step, op := range trace {
			value := op&0x80 != 0
			switch op % 6 {
			case 0:
				s.gateOpened = value
			case 1:
				s.stopStarted = value
			case 2:
				s.sourceEOF = value
			case 3:
				s.terminalSent = value
				s.finished = op&0x40 != 0
			case 4:
				cancel()
			case 5:
				eligible := wantPhase == receiverStopNone && !s.finished && !s.terminalSent && ctx.Err() == nil && s.gateOpened
				wantNew := eligible
				if eligible {
					if s.stopStarted || s.sourceEOF {
						wantPhase = receiverStopConfirmedAtDrain
					} else {
						wantPhase = receiverStoppedWhileHeld
					}
					wantErr = fault
				}
				completion, newlyConfirmed, active := r.confirmReceiverStopLocked(s, fault)
				if newlyConfirmed != wantNew || active != (wantPhase != receiverStopNone) {
					t.Fatalf("step %d confirmed=%t active=%t, want confirmed=%t phase=%d", step, newlyConfirmed, active, wantNew, wantPhase)
				}
				if got := s.receiverStopState.Load(); got != int32(wantPhase) {
					t.Fatalf("step %d phase=%d, want %d", step, got, wantPhase)
				}
				if wantPhase != receiverStopNone && s.receiverStopErr != wantErr {
					t.Fatalf("step %d receiver stop error changed: got %v want %v", step, s.receiverStopErr, wantErr)
				}
				if wantNew && wantPhase == receiverStoppedWhileHeld {
					if completion.Event == nil || completion.Err != fault || !completion.PCMReceipt.ReceiverStoppedEarly {
						t.Fatalf("step %d held stop completion lost its event/receipt: %+v", step, completion)
					}
				} else if completion.Event != nil {
					t.Fatalf("step %d emitted an early event in phase %d: %+v", step, wantPhase, completion)
				}
			}
			if got := s.receiverStopState.Load(); got != int32(wantPhase) {
				t.Fatalf("step %d phase=%d, model=%d", step, got, wantPhase)
			}
			if (pcmReceiptLocked(s, true).ReceiverStoppedEarly) != (wantPhase == receiverStoppedWhileHeld) {
				t.Fatalf("step %d phase=%d mislabeled PCM receipt", step, wantPhase)
			}
		}
	})
}

// After an early receiver stop a subsequent source failure never produces
// replayable audio. Only opted-in history may own the captured prefix.
func TestFailedReceiverPrefixHasExactlyOneOwner(t *testing.T) {
	for _, retain := range []bool{false, true} {
		for _, count := range []int{0, 1, 3, 4} {
			r := &Runtime{}
			pcm := &pcmHistory{max: 3}
			data := []int16{7, -8, 9, 10}[:count]
			pcm.append(data)
			original := pcm.samples
			s := &resource{ctx: t.Context(), gateOpened: true, pcmRate: 16000, receiverPCM: pcm, resources: Resources{RetainRecording: retain}}
			_, started, _ := r.confirmReceiverStopLocked(s, errors.New("receiver stopped"))
			s.cause = errors.New("source failed")
			c, claimed := r.claimFailureLocked(s)
			if !started || !claimed || c.ReceiverPCM == nil || len(c.ReceiverPCM.Samples) != 0 || c.SourceFinished || !c.PCMReceipt.ReceiverStoppedEarly || pcm.samples != nil {
				t.Fatalf("receiver retained a prefix: retain=%v count=%d", retain, count)
			}
			want := PCMHistorySourceIncomplete
			if count > 3 {
				want = PCMHistoryOverflow
			}
			if c.ReceiverPCM.Status != want {
				t.Fatal("receipt lost the source failure status")
			}
			if retain && count > 0 && count <= 3 {
				if c.Recording == nil || c.Recording.Status != want || len(c.Recording.Samples) != count || &c.Recording.Samples[0] != &original[0] {
					t.Fatal("history must receive original storage")
				}
				for i, v := range data {
					if c.Recording.Samples[i] != v {
						t.Fatal("recording data lost")
					}
				}
			} else {
				if c.Recording != nil {
					t.Fatal("unexpected history payload")
				}
				for _, v := range original {
					if v != 0 {
						t.Fatal("unretained audio not cleared")
					}
				}
			}
			if _, duplicate := r.claimFailureLocked(s); duplicate {
				t.Fatal("transferred twice")
			}
		}
	}
}
