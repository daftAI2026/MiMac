package textoutput

import "testing"

func TestDirectFinalSuccessDiagnostic(t *testing.T) {
	d := &DictationTarget{target: &Target{snapshot: snapshot{directFinal: true, directFinalRoute: "pid_paste", directFinalRole: "editor", directFinalReason: "setter_unavailable", directFinalReads: 1, directFinalAXDepth: 43}}}
	if got := d.FinalDiagnostic(); got != (DeliveryDiagnostic{}) {
		t.Fatalf("unsent target: %+v", got)
	}
	d.target.submitted = true
	d.target.snapshot.directFinalAXCode = -25204
	d.target.snapshot.directFinalFirstAXStep = "anchor"
	got := d.FinalDiagnostic()
	if got.FirstAXStep != "anchor" || got.FirstAXCode != -25204 || got.HasRejection || got.Operation != "pid_paste" || got.FinalTransport != "pid_paste" || got.FocusRefetches != 1 || got.Reason != "setter_unavailable" || got.Role != "editor" || got.AXDepth != 43 {
		t.Fatal(got)
	}
}

func TestPasteRejectedBeforeSend(t *testing.T) {
	for _, tc := range []struct {
		d    DeliveryDiagnostic
		want bool
	}{
		{DeliveryDiagnostic{Step: "before_borrow", HasRejection: true, Reason: "lookup_failed", LastAXCode: -25204}, true},
		{DeliveryDiagnostic{Step: "before_post", HasRejection: true, Reason: "expired"}, true},
		{DeliveryDiagnostic{Step: "borrow", HasRejection: true, Reason: "expired"}, true},
		{DeliveryDiagnostic{Step: "borrow", HasRejection: true, Sent: true}, false},
		{DeliveryDiagnostic{Step: "before_post", HasRejection: true, Sent: true}, false},
		{DeliveryDiagnostic{Step: "before_borrow"}, false},
		{DeliveryDiagnostic{Step: "readback", HasRejection: true}, false},
		{DeliveryDiagnostic{}, false},
	} {
		if tc.d.PasteRejectedBeforeSend() != tc.want {
			t.Errorf("misclassified receipt: %+v", tc.d)
		}
	}
}
