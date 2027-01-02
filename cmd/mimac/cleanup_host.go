// [INPUT] Frozen recognition schedule, rules, final target evidence and a successful direct drain.
// [OUTPUT] One local copy for publication, history and single-use delivery.
// [POS] Host settlement, before the middle layer claims the final.
package main

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/textcleanup"
)

type pressPipeline struct {
	earlyLocalPieces bool
	ordinaryWindow   bool // Dev-only until the extra work has a measured benefit.
	pieceLife        context.Context
	endPieces        context.CancelFunc
	revision         *revisionPress
	model            *dictationWork
	vocab            *compiledVocabulary
	cleanup          textcleanup.Request
	safe             atomic.Bool
}

func (s *shell) freezePipeline() *pressPipeline {
	var v *compiledVocabulary
	if s.vocabulary != nil {
		v = s.vocabulary.current.Load()
	}
	prefs := &s.preferencesState.value
	enabled := prefs.CleanupEnabled && (prefs.CleanupSpacing || prefs.CleanupFilenames || v != nil && v.hasExact)
	var model *dictationWork
	if d := s.languageModels; d != nil && !d.saving && d.auto != nil && d.auto.ctx.Err() == nil && s.localRevision == nil && !s.closing {
		model = &dictationWork{grant: d.auto}
	}
	if model == nil && !s.development && v == nil && !enabled && s.localRevision == nil && !prefs.EarlyLocalPieces {
		return nil
	}
	p := &pressPipeline{model: model, ordinaryWindow: s.development, vocab: v, earlyLocalPieces: prefs.EarlyLocalPieces}
	if p.earlyLocalPieces || s.localRevision != nil {
		p.pieceLife, p.endPieces = context.WithCancel(context.Background())
	}
	if cfg := s.localRevision; cfg != nil {
		p.revision = &revisionPress{config: *cfg}
	}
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
	if (!p.cleanup.Policy.Enabled && p.revision == nil && p.model == nil) || !p.safe.Load() {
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
	text := c.Transcript.Text
	if plan.toolID == localASRToolID {
		text = p.revision.choose(t, text)
	}
	text, status := p.clean(text)
	if p.model != nil {
		text = p.model.choose(t, text)
	}
	if text == c.Transcript.Text {
		return c, status, false
	}
	tr := *c.Transcript
	tr.Text = text
	c.Transcript = &tr
	return c, textcleanup.StatusCleaned, true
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

func (p *pressPipeline) clean(text string) (string, textcleanup.Status) {
	var status textcleanup.Status
	if p.cleanup.Policy.Enabled {
		req := p.cleanup
		req.RawText = text
		result := textcleanup.Process(req)
		status = result.Status
		if result.Changed {
			text = result.Text
		}
	}
	return text, status
}
