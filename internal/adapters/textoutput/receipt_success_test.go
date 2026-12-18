package textoutput

import "testing"

func TestDirectFinalSuccessDiagnostic(t *testing.T) {
	d := &DictationTarget{target: &Target{snapshot: snapshot{directFinal: true, directFinalRoute: "pid_paste", directFinalRole: "editor", directFinalReason: "setter_unavailable", directFinalReads: 1, directFinalAXDepth: 43}}}
	if got := d.FinalDiagnostic(); got != (DeliveryDiagnostic{}) {
		t.Fatalf("unsent target: %+v", got)
	}
	d.target.submitted = true
	got := d.FinalDiagnostic()
	if got.HasRejection || got.Operation != "pid_paste" || got.FinalTransport != "pid_paste" || got.FocusRefetches != 1 || got.Reason != "setter_unavailable" || got.Role != "editor" || got.AXDepth != 43 {
		t.Fatal(got)
	}
}
