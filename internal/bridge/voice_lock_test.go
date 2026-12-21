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
