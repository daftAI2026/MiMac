// [INPUT] Submitted direct target.
// [OUTPUT] Successful delivery diagnostics including the first AX stage and write-phase timings.
// [POS] Text delivery receipts.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

// FinalDiagnostic reports a submitted direct target while the caller still
// owns it. A successful submission has no error to carry this information.
func (d *DictationTarget) FinalDiagnostic() DeliveryDiagnostic {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.target == nil {
		return DeliveryDiagnostic{}
	}
	d.target.mu.Lock()
	defer d.target.mu.Unlock()
	s := d.target.snapshot
	if !s.directFinal || !d.target.submitted {
		return DeliveryDiagnostic{}
	}
	dgn := DeliveryDiagnostic{Stage: "post", Operation: s.directFinalRoute, Role: s.directFinalRole, Reason: s.directFinalReason, AXCode: s.directFinalAXCode, AXDepth: s.directFinalAXDepth, FocusRefetches: s.directFinalReads, FinalTransport: s.directFinalRoute}
	dgn.recordPasteDiagnostics(s)
	dgn.Timing = s.directTiming
	dgn.Step, dgn.Sent, dgn.Readback = "readback", true, "confirmed"
	dgn.FirstAXCode, dgn.LastAXCode = s.directFinalAXCode, s.directFinalAXCode
	dgn.FirstAXStep = s.directFinalFirstAXStep
	dgn.RemainingMS, dgn.RefetchAdopted, dgn.RefetchSkip = s.directFinalRemaining, s.directFinalReads == 1, "none"
	dgn.CaptureCheckStep = s.captureCheck.CaptureCheckStep
	dgn.CaptureCheckReject = s.captureCheck.CaptureCheckReject
	dgn.CaptureCheckAXCalls = s.captureCheck.CaptureCheckAXCalls
	dgn.CaptureCheckSlowestMS = s.captureCheck.CaptureCheckSlowestMS
	dgn.CaptureCheckStartRemainingMS = s.captureCheck.CaptureCheckStartRemainingMS
	return dgn.Sanitized()
}
