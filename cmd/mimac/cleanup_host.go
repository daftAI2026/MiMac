// [INPUT] Frozen rules, final target evidence and a successful direct drain.
// [OUTPUT] One local copy for publication, history and single-use delivery.
// [POS] Host settlement, before the middle layer claims the final.
package main

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/textcleanup"
)

type pressPipeline struct {
	vocab   *compiledVocabulary
	cleanup textcleanup.Request
	safe    atomic.Bool
}

func (s *shell) freezePipeline() *pressPipeline {
	var v *compiledVocabulary
	if s.vocabulary != nil {
		v = s.vocabulary.current.Load()
	}
	prefs := &s.preferencesState.value
	enabled := prefs.CleanupEnabled && (prefs.CleanupSpacing || prefs.CleanupFilenames || v != nil && v.hasExact)
	if v == nil && !enabled {
		return nil
	}
	p := &pressPipeline{vocab: v}
	if enabled {
		p.cleanup.Policy = textcleanup.Policy{Enabled: true, MixedSpacing: prefs.CleanupSpacing, Filenames: prefs.CleanupFilenames}
		if v != nil {
			p.cleanup.ExactAliases = v.aliases
			p.cleanup.ProtectedTerms = v.terms
		}
	}
	return p
}

// The caller already matched the draining Core press, audio binding and deliver function.
func (s *shell) cleanupDirectFinal(host *audioSessionHost, plan sessionPlan, t bridge.SessionToken, press *historyPress, c audiosession.Completion) (audiosession.Completion, textcleanup.Status, bool) {
	p := plan.pipeline
	if !p.cleanup.Policy.Enabled || !p.safe.Load() {
		return c, "", false
	}
	if c.Event != bridge.SourceDrained(t) || !c.SourceFinished || c.Err != nil || c.CleanupFailed || c.Transcript == nil || c.Transcript.Token != t {
		return c, "", false
	}
	if press == nil || !press.direct || press.relay != nil || press.capture != nil || press.token != t || press.host != host || s.desktopPress != press || !s.desktopAllowed(press) {
		return c, "", false
	}
	if plan.owner != t.Device() || plan.generation != t.Device().Generation() || plan.toolID != press.toolID || plan.identity.changed(s.selectedVoiceTool()) {
		return c, "", false
	}
	switch plan.toolID {
	case localASRToolID, appleSpeechToolID, openAISpeechToolID, volcASRToolID:
	default:
		return c, "", false
	}
	req := p.cleanup
	req.RawText = c.Transcript.Text
	result := textcleanup.Process(req)
	if result.Changed {
		tr := *c.Transcript
		tr.Text = result.Text
		c.Transcript = &tr
	}
	return c, result.Status, result.Changed
}

// File I/O must not consume the captured target's delivery budget.
func traceCleanup(t bridge.SessionToken, plan sessionPlan, status textcleanup.Status, changed bool) {
	if path := audioSessionMetricsPath(); path != "" {
		p := plan.pipeline
		var revision uint64
		if p.vocab != nil {
			revision = p.vocab.view.Revision()
		}
		line := audioTraceRecord(time.Now(), os.Getpid(), plan.generation, plan.press.PressID(), t.ID(), "cleanup", nil)
		appendPrivateTrace(path, line+fmt.Sprintf(" cleanup_status=%s cleanup_changed=%d vocab_revision=%d", status, boolNumber(changed), revision))
	}
}
