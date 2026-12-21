package bridge

import "testing"

func TestVoiceLockRetiresPhysicalSlotAndStopsBoundSession(t *testing.T) {
	c, d := setupCore(t, NewAudioBinding())
	p := mustPress(t, d, "voice", 1)
	token := prepareToken(t, mustStep(t, c, VoiceBegan(p)))
	if got := mustStep(t, c, StopLockedVoice(token)); len(got) != 0 {
		t.Fatal(got)
	}
	if got := mustStep(t, c, LockVoice(token)); len(got) != 0 || len(c.Snapshot().PressedButtons) != 0 || !c.Snapshot().HasSession {
		t.Fatal(got)
	}
	if got := mustStep(t, c, VoiceEnded(p)); len(got) != 0 {
		t.Fatal(got)
	}
	if got := mustStep(t, c, StopLockedVoice(token)); len(got) != 1 || !hasEffect[StopSourceEffect](got) {
		t.Fatal(got)
	}
	if got := mustStep(t, c, StopLockedVoice(token)); len(got) != 0 {
		t.Fatal(got)
	}
	mustStep(t, c, SourcePrepared(token, "mic"))
	mustStep(t, c, SourceDrained(token))
	next := prepareToken(t, mustStep(t, c, VoiceBegan(mustPress(t, d, "voice", 2))))
	mustStep(t, c, LockVoice(next))
	if got := mustStep(t, c, StopLockedVoice(token)); len(got) != 0 || c.Snapshot().Session.Token != next {
		t.Fatal(got)
	}
}

func TestToggleLockReceiverStoppedNeverRetaps(t *testing.T) {
	b, err := NewBinding(PolicyToggle, "RightOption")
	if err != nil {
		t.Fatal(err)
	}
	c, d := setupCore(t, b)
	p := mustPress(t, d, "voice", 1)
	token := prepareToken(t, mustStep(t, c, VoiceBegan(p)))
	mustStep(t, c, LockVoice(token))
	if len(c.Snapshot().PressedButtons) != 0 {
		t.Fatal("toggle did not lock")
	}
	mustStep(t, c, SourcePrepared(token, "mic"))
	mustStep(t, c, ReceiverStopped(token))
	mustStep(t, c, StopLockedVoice(token))
	if effects := mustStep(t, c, SourceDrained(token)); hasEffect[TargetTapEffect](effects) || len(c.Snapshot().RecoveryKeys) == 0 {
		t.Fatal("blind second tap", effects)
	}
}

func TestKeyboardIsolatedVoiceDoesNotLeakFlags(t *testing.T) {
	for _, policy := range []EndPolicy{PolicyAfterDrain, PolicyToggle} {
		binding, err := NewBinding(policy, "RightCommand")
		if err != nil {
			t.Fatal(err)
		}
		binding = binding.Isolated()
		c, d := setupCore(t, binding)
		ordinary := mustPress(t, d, "ordinary", 1)
		mustStep(t, c, OrdinaryBegan(ordinary, "C"))
		p := mustPress(t, d, "voice", 2)
		if c.CanBeginVoiceWithBinding(p, binding) {
			t.Fatal("overlapping output")
		}
		mustStep(t, c, OrdinaryEnded(ordinary))
		token := prepareToken(t, mustStep(t, c, VoiceBegan(p)))
		if got := mustStep(t, c, OrdinaryBegan(mustPress(t, d, "ordinary", 3), "S")); hasEffect[KeyDownEffect](got) {
			t.Fatal("flags leaked", got)
		}
		mustStep(t, c, LockVoice(token))
		if c.Snapshot().Session.Locked != (policy == PolicyToggle) {
			t.Fatal("unsafe lock")
		}
	}
}
