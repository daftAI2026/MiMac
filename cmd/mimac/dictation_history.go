// [INPUT] A captured voice press, editor observation or final text and the matching audio receipt.
// [OUTPUT] At most one retained record with independently settled outcomes whose tool_name preserves the concrete provider or model used at press start. Late fallback updates the original token and stores the actual recognizer separately.
// [POS] Dictation history capture and workspace actions. Update CLAUDE.md with this contract.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/dictationhistory"
)

// The shared host can change its remote connection during a keyboard press.
type pressSource struct {
	system     *systemMicRoute
	owner      bridge.Device
	connection *liveAudioConnection
	identity   recognitionIdentity
}

// Each physical press captures its tool and retention choices before audio starts.
// Switching tools or toggling retention cannot reattribute an older result.
type historyPress struct {
	polishLife            context.Context
	stopPolish            context.CancelFunc
	source                pressSource
	token                 bridge.SessionToken
	clipboardGuard        *textoutput.ClipboardGuard
	finalDiagnostic       textoutput.DeliveryDiagnostic
	finalTargetTiming     directTargetTiming
	recognitionTrace      *recognitionFinalReceipt // Published by Transcript before the drained completion. Never persisted in history.
	host                  *audioSessionHost
	revoked               atomic.Bool
	released              atomic.Bool
	awaitingCommit        atomic.Bool
	relay                 dictationRelayObserver
	capture               *imeCaptureRelay
	observed              context.Context
	cancel                context.CancelFunc
	middle                *dictation.MiddleLayerSession
	pendingFinal          dictationFinal
	pendingOutcome        dictationhistory.Outcome
	saved                 bool
	id, toolID, toolName  string
	recognizer, pluginID  string
	start                 time.Time
	text, audio, direct   bool
	textEpoch, audioEpoch uint64
}

type dictationCommitWatcher func(context.Context, func() bool, func(string), func(string), func(bool))

type dictationHistoryState struct {
	recordedHistoryState
	desktopPress                        *historyPress
	relayPress                          *historyPress
	stagedIMECapture                    *imeCaptureRelay
	relayTranscriber                    dictationFallbackRecognizer
	clipboardPress                      *historyPress // The most recent press opted in to leaving its final on the pasteboard.
	clipboardWrite                      func(string) error
	historyObserved                     *historyPress
	historyList                         ui.ListState
	historyNext                         *dictationhistory.Cursor
	historyReadSequence                 uint64
	historyRows                         []historyPanelEntry
	historyPlayback                     historyPlaybackState
	historyError                        string
	historyLoading                      bool
	historyTextEpoch, historyAudioEpoch uint64
	historyJobs                         *historyJobQueue
	historyDone                         chan struct{}
	historyCancel                       context.CancelFunc
}

const maxQueuedHistoryAudioBytes = 64 << 20
const (
	historyAudioFull     = "录音队列已满，本次录音未保存"
	historyAudioOverflow = "录音超出保存上限，本次录音未保存"
)

type historyJob struct {
	run        func(*dictationhistory.Store, error)
	audioBytes int
}

// historyJobQueue keeps accepted history mutations until the serial store
// worker can run them. It has no fixed channel capacity that can silently
// reject a completed press behind unrelated page reads.
type historyJobQueue struct {
	mu                sync.Mutex
	jobs              []historyJob
	pendingAudioBytes int
	ready             *sync.Cond
	closed            bool
}

func newHistoryJobQueue() *historyJobQueue {
	q := &historyJobQueue{}
	q.ready = sync.NewCond(&q.mu)
	return q
}

func (q *historyJobQueue) enqueue(job func(*dictationhistory.Store, error), audioBytes int) bool {
	if q == nil || job == nil || audioBytes < 0 || audioBytes > maxQueuedHistoryAudioBytes {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	if audioBytes > maxQueuedHistoryAudioBytes-q.pendingAudioBytes {
		return false
	}
	q.jobs = append(q.jobs, historyJob{run: job, audioBytes: audioBytes})
	q.pendingAudioBytes += audioBytes
	q.ready.Signal()
	return true
}

// The main thread is the only producer. Skip a recovery-owned PCM copy
// that cannot fit. The worker can only release bytes before enqueue.
func (q *historyJobQueue) canCopy(samples int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.closed && samples <= (maxQueuedHistoryAudioBytes-q.pendingAudioBytes)/2
}

func (q *historyJobQueue) next() (historyJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.jobs) == 0 && !q.closed {
		q.ready.Wait()
	}
	if len(q.jobs) == 0 {
		return historyJob{}, false
	}
	job := q.jobs[0]
	q.jobs[0] = historyJob{}
	q.jobs = q.jobs[1:]
	return job, true
}

func (q *historyJobQueue) finish(job historyJob) {
	if q == nil || job.audioBytes == 0 {
		return
	}
	q.mu.Lock()
	q.pendingAudioBytes -= job.audioBytes
	q.mu.Unlock()
}

func (q *historyJobQueue) isClosed() bool {
	if q == nil {
		return true
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.closed
}

func (q *historyJobQueue) close() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.closed = true
	q.ready.Broadcast()
	q.mu.Unlock()
}

func (s *shell) beginHistoryPress(token bridge.SessionToken) *historyPress {
	return s.beginHistoryPressWithObserver(token, nil)
}

func (s *shell) beginHistoryPressWithObserver(token bridge.SessionToken, watch dictationCommitWatcher) *historyPress {
	if s.languageModels != nil {
		s.manualPolish().Cancel()
	}
	s.revokeVoiceDesktop()
	s.desktopPress = nil
	s.supersedeDictationRelay()
	s.stopHistoryObservation()
	s.clipboardPress = nil
	prefs := s.preferencesState.value
	tool := s.selectedVoiceTool()
	if tool != nil && tool.id == openAISpeechToolID {
		s.voiceOverlay.providerToken, s.voiceOverlay.providerCapability = token, tool.liveText
		s.configureVoiceInterim()
	}
	native := voiceToolUsesNativeMarkedText(tool) && s.pressTargetMatches(token, tool)
	captions := s.voiceOverlay.interim.PartialsEnabled()
	relay := native && watch == nil && s.audioSession != nil
	direct := voiceToolUsesDirectText(tool)
	if !prefs.KeepDictationText && !prefs.KeepDictationAudio && !prefs.CopyDictationToClipboard && !direct && !relay && !(native && captions) {
		return nil
	}
	press := &historyPress{token: token, start: time.Now(), text: prefs.KeepDictationText, audio: prefs.KeepDictationAudio,
		textEpoch: s.historyTextEpoch, audioEpoch: s.historyAudioEpoch}
	press.host = s.audioSession
	if h := press.host; h != nil {
		if plan, ok := h.planFor(token); ok {
			if direct && plan.pipeline != nil && plan.pipeline.model != nil {
				press.polishLife, press.stopPolish = context.WithCancel(context.Background())
			}
			press.source = pressSource{plan.system, plan.owner, plan.connection, plan.identity}
		} else {
			press.source = pressSource{nil, h.owner, h.connection, h.identity}
		}
	}
	s.desktopPress = press
	if prefs.CopyDictationToClipboard {
		s.clipboardPress = press
	}
	if s.clipboardWrite == nil && (direct || native || prefs.CopyDictationToClipboard) {
		press.clipboardGuard = textoutput.NewClipboardGuard(func() bool { return s.desktopAllowed(press) }, func() bool { return s.shouldKeepFinalOnClipboard(press) })
	}
	if press.audio || press.text {
		id, err := dictationhistory.NewID()
		if err != nil {
			press.audio, press.text = false, false
			s.setHistoryError("无法创建本次听写记录")
		} else {
			press.id = id
		}
	}
	if tool != nil {
		press.toolID, press.toolName, press.direct = tool.id, s.voiceToolSelectionName(tool), direct
		if tool.id == openAISpeechToolID || tool.id == localASRToolID {
			press.recognizer = press.toolName
		}
		if tool.id == localASRToolID && tool.snapshot.AppPath != "" {
			press.pluginID = "localasr/" + filepath.Base(filepath.Dir(tool.snapshot.AppPath))
		}
		if direct {
			s.voiceOverlay.interim.bindWorkflow(token, press.middleSession())
		}
	}
	if native && (relay || press.text || captions || s.clipboardPress == press) {
		press.observed, press.cancel = context.WithCancel(context.Background())
		s.historyObserved = press
		if relay {
			s.beginDictationRelay(press)
			return press
		}
		if watch == nil {
			watch = textoutput.WatchDictationCommitWithEligibility
		}
		post := s.audioPost
		if post == nil {
			post = mygo.RunOnMain
		}
		var onEligibility func(bool)
		if c := s.audioSession.localCaptionFor(token); c != nil {
			onEligibility = c.SetEligible
		}
		middle := press.middleSession()
		watch(press.observed, press.released.Load, func(draft string) {
			if projection, ok := middle.Receive(dictation.Event{Token: token, Kind: dictation.EventDraft, Text: draft}); ok {
				s.voiceOverlay.interim.publish(press.observed, token, projection.Confirmed, projection.Draft)
			}
		}, func(text string) {
			// Cancellation ends observation. A receipt already verified for this
			// token can still reach its history after a new press takes the UI.
			if press.observed.Err() != nil {
				return
			}
			post(func() {
				if !s.closing {
					s.acceptDictationFinal(token, press, text, dictationhistory.TranscriptSourceObservedEditor)
				}
			})
		}, onEligibility)
	}
	return press
}

func (s *shell) setHistoryError(message string) {
	s.historyError = message
	if s.page == pageHistory && s.window != nil {
		s.window.Invalidate()
	}
}

// Only the worker touches the store. Opening, encoding and syncing files never
// take the audio or UI thread. Accepted writes finish, in order, during quit.
func (s *shell) queueHistory(work func(*dictationhistory.Store, error)) bool {
	if !s.ensureHistoryWorker() {
		return false
	}
	if !s.historyJobs.enqueue(work, 0) {
		s.setHistoryError("听写记录正忙，本次操作未保存")
		return false
	}
	return true
}

func (s *shell) ensureHistoryWorker() bool {
	if s.closing {
		return false
	}
	if s.historyJobs == nil {
		path, err := hostDataPath("DictationHistory")
		if err != nil {
			s.setHistoryError("听写记录目录不可用")
			return false
		}
		s.historyJobs = newHistoryJobQueue()
		s.historyDone = make(chan struct{})
		go func(jobs *historyJobQueue, done chan<- struct{}) {
			defer close(done)
			var store *dictationhistory.Store
			for {
				job, ok := jobs.next()
				if !ok {
					return
				}
				var err error
				if store == nil {
					store, err = dictationhistory.Open(path, dictationhistory.Options{})
				}
				job.run(store, err)
				jobs.finish(job)
			}
		}(s.historyJobs, s.historyDone)
	}
	return true
}

// Only Recording belongs to the history consumer. Recovery may still read
// ReceiverPCM. A successful handoff detaches Samples before deferred cleanup.
func discardHistoryRecording(pcm *audiosession.ReceiverPCM) {
	if pcm != nil {
		clear(pcm.Samples)
		pcm.Samples = nil
	}
}

func (s *shell) storeHistoryCompletion(press *historyPress, c audiosession.Completion) {
	defer discardHistoryRecording(c.Recording)
	if press == nil {
		return
	}
	// The editor may commit after the receiver has stopped and the remote
	// finished normally. This receipt belongs to the released press.
	awaitingCommit := !c.CleanupFailed && (c.Err == nil || (c.SourceFinished && press.released.Load()))
	if press.relay == nil {
		press.awaitingCommit.Store(awaitingCommit)
		if press.cancel != nil {
			if !awaitingCommit {
				press.cancel()
			} else {
				time.AfterFunc(dictationCommitWindow, func() {
					press.awaitingCommit.Store(false)
					press.cancel()
				})
			}
		}
	}

	prefs := s.preferencesState.value
	text := press.text && prefs.KeepDictationText && press.textEpoch == s.historyTextEpoch
	audio := press.audio && prefs.KeepDictationAudio && press.audioEpoch == s.historyAudioEpoch
	if press.id == "" || (!text && !audio) {
		press.pendingFinal = dictationFinal{}
		return
	}
	if c.Err != nil && !c.SourcePCMRead && press.pendingFinal.text == "" && !(audio && hasHistoryRecordingPCM(c.Recording)) && !hasHistoryRecordingPCM(c.ReceiverPCM) {
		return
	}
	r := dictationhistory.Record{ID: press.id, StartedAt: press.start, EndedAt: time.Now(), CreatedAt: press.start,
		ToolID: press.toolID, ToolName: press.toolName, TranscriptState: dictationhistory.TranscriptUnavailable}
	switch {
	case text && press.pendingFinal.text != "":
		r.Transcript, r.TranscriptState, r.TranscriptSource = press.pendingFinal.text, dictationhistory.TranscriptAvailable, press.pendingFinal.source
		r.TranscriptRecognizer = press.pendingFinal.recognizer
		r.TranscriptPluginID = press.pendingFinal.pluginID
	// A relay has its own final settlement. Only the legacy editor watcher
	// needs the temporary v1 projection while its commit window is open.
	case press.relay == nil && press.capture == nil && !press.direct && c.Err == nil && !c.CleanupFailed && text:
		r.TranscriptState = dictationhistory.TranscriptUnobservedInputMethod
	}
	r.Outcome = press.pendingOutcome
	if r.TranscriptSource == dictationhistory.TranscriptSourceObservedEditor && r.Outcome.Delivery == dictationhistory.DeliveryIMEUnobserved {
		r.Outcome.Delivery = ""
	}
	press.pendingOutcome = dictationhistory.Outcome{}
	press.pendingFinal = dictationFinal{}
	var wav *dictationhistory.WAV
	if audio && !s.ensureHistoryWorker() {
		return
	}
	if audio {
		if pcm := c.Recording; hasHistoryRecordingPCM(pcm) && pcm.Token == press.token {
			wav = &dictationhistory.WAV{SampleRate: pcm.SampleRate, Samples: pcm.Samples, Incomplete: pcm.Status != audiosession.PCMHistoryComplete}
			pcm.Samples = nil
		} else if pcm := c.ReceiverPCM; hasHistoryRecordingPCM(pcm) && pcm.Token == press.token {
			// ReceiverPCM may still be owned by interrupted recovery. Give the
			// history worker a bounded copy so persistence cannot clear samples
			// while the recovery path reads them.
			if s.historyJobs.canCopy(len(pcm.Samples)) {
				wav = &dictationhistory.WAV{SampleRate: pcm.SampleRate, Samples: slices.Clone(pcm.Samples), Incomplete: pcm.Status != audiosession.PCMHistoryComplete}
			} else {
				s.setHistoryError(historyAudioFull)
			}
		} else if recordingOverflowed(c.Recording, press.token) || recordingOverflowed(c.ReceiverPCM, press.token) {
			// Both sources have been checked. No attachment can be recovered
			// for this press. The text and delivery receipt remain independent.
			s.setHistoryError(historyAudioOverflow)
		}
	}
	// Preserve every sample. Use the existing fragment warning and
	// replacement confirmation even when the source drained normally.
	if wav != nil && sparseAudioSource(c.PCMReceipt) {
		wav.Incomplete = true
	}
	save := func(payload *dictationhistory.WAV) func(*dictationhistory.Store, error) {
		record := r
		if payload != nil && record.Transcript == "" {
			record.Outcome.Reason = historyReason(press, c, text)
		}
		return func(store *dictationhistory.Store, err error) {
			if payload != nil {
				defer clear(payload.Samples)
			}
			if err == nil {
				err = store.Save(record, payload)
			}
			s.historyMutationFinished(store, record.ID, false, err)
		}
	}
	if wav != nil {
		if s.historyJobs.enqueue(save(wav), len(wav.Samples)*2) {
			press.saved = true
			return
		}
		clear(wav.Samples)
		s.setHistoryError(historyAudioFull)
	}
	if !text {
		// Audio-only retention without a WAV has no recoverable payload.
		return
	}
	press.saved = s.queueHistory(save(nil))
}

// A retained WAV alone says nothing about recognition. Use the runtime's
// typed failure boundary, never the message from a provider.
func historyReason(p *historyPress, c audiosession.Completion, keepText bool) string {
	if !keepText {
		return dictationhistory.ReasonTextNotRetained
	}
	if c.CleanupFailed || c.Transcript != nil && c.Transcript.Token != p.token {
		return ""
	}
	if c.Err == nil {
		if p.direct && c.SourceFinished && c.Transcript != nil && strings.TrimSpace(c.Transcript.Text) == "" && (c.Event == nil || c.Event == bridge.SourceDrained(p.token)) {
			return dictationhistory.ReasonEmptyFinal
		}
		return ""
	}
	if c.Event != bridge.SourceFailed(p.token) {
		return ""
	}
	if c.PCMReceipt.ReceiverStoppedEarly || errors.Is(c.Err, errCompatReceiverStopped) {
		return dictationhistory.ReasonInterrupted
	}
	stage := audiosession.FailureStage(c.Err)
	if stage == "source_read" || stage == "source_stop" {
		return dictationhistory.ReasonInterrupted
	}
	if !p.direct {
		return ""
	}
	return recognitionFailureReason(stage, c.Err, c.PCMReceipt)
}

func recognitionFailureReason(stage string, err error, pcm audiosession.PCMReceipt) string {
	switch stage {
	case "stop_deadline":
		// Only attribute the deadline to recognition once the whole stream
		// reached the sink. A timeout waiting for source EOF is ambiguous.
		if pcm.SourceEOF && pcm.SourceSamples > 0 && pcm.SourceSamples == pcm.SinkSamples && errors.Is(err, context.DeadlineExceeded) {
			return dictationhistory.ReasonTimeout
		}
	case "sink_write", "sink_drain", "transcript":
		switch {
		case errors.Is(err, hex.ErrStreamCancelled):
			return dictationhistory.ReasonCancelled
		case errors.Is(err, context.Canceled):
			return dictationhistory.ReasonInterrupted
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, hex.ErrFinishTimeout):
			return dictationhistory.ReasonTimeout
		default:
			return dictationhistory.ReasonFailed
		}
	}
	return ""
}

// Called on the owner after settlement. Capture values only, never the press
// or a provider error, and serialize the patch behind the original save.
func (s *shell) recordHistoryOutcome(p *historyPress, o dictationhistory.Outcome) {
	if p == nil || p.id == "" || p.start.IsZero() || o == (dictationhistory.Outcome{}) {
		return
	}
	prefs := s.preferencesState.value
	text := p.text && prefs.KeepDictationText && p.textEpoch == s.historyTextEpoch
	audio := p.audio && prefs.KeepDictationAudio && p.audioEpoch == s.historyAudioEpoch
	if !text && (!audio || o.Delivery == dictationhistory.DeliveryAvailable) {
		return
	}
	if !p.saved {
		p.pendingOutcome = o
		return
	}
	id, started := p.id, p.start
	s.queueHistory(func(store *dictationhistory.Store, err error) {
		if err == nil {
			err = store.UpdateOutcome(id, started, o)
		}
		if err != nil && !errors.Is(err, dictationhistory.ErrRecordNotFound) {
			err = dictationhistory.ErrOutcomeNotSaved
		}
		s.historyMutationFinished(store, id, false, err)
	})
}

// A burst at either edge can bias hold coverage. Require a shortfall of
// at least one second and 10% against both clocks. This is
// a history safeguard, never a transport failure or a reason to replay.
func sparseAudioSource(r audiosession.PCMReceipt) bool {
	s := r.SourceMetrics
	if !s.Known || s.ConnectionID == 0 || s.Packets < 2 || s.FirstPacketAt.IsZero() ||
		!r.SourceEOF || r.Cutoff || r.SampleRate <= 0 || s.DecodedSamples == 0 || s.DecodedSamples != r.SourceSamples {
		return false
	}
	span := min(r.HeldFor, s.LastPacketAt.Sub(s.FirstPacketAt))
	duration := float64(s.DecodedSamples) / float64(r.SampleRate)
	return span.Seconds()-duration >= 1 && duration <= 0.9*span.Seconds()
}

func recordingOverflowed(pcm *audiosession.ReceiverPCM, token bridge.SessionToken) bool {
	return pcm != nil && pcm.Token == token && pcm.Status == audiosession.PCMHistoryOverflow
}

func hasHistoryRecordingPCM(pcm *audiosession.ReceiverPCM) bool {
	return pcm != nil && (pcm.Status == audiosession.PCMHistoryComplete || pcm.Status == audiosession.PCMHistorySourceIncomplete) &&
		(pcm.SampleRate == 8000 || pcm.SampleRate == 16000) && len(pcm.Samples) > 0
}

// Apply a single committed change. A long scroll position survives a new
// dictation, retranscription, or deletion without rereading older pages.
func (s *shell) historyMutationFinished(store *dictationhistory.Store, id string, removed bool, err error) {
	var row historyPanelEntry
	outcomeFailed := errors.Is(err, dictationhistory.ErrOutcomeNotSaved)
	if (err == nil || outcomeFailed && store != nil) && !removed {
		var record dictationhistory.Record
		record, err = store.Get(id)
		row = historyRow(record)
	}
	if s.historyJobs != nil && s.historyJobs.isClosed() {
		return
	}
	post := s.audioPost
	if post == nil {
		post = mygo.RunOnMain
	}
	post(func() {
		if s.closing || errors.Is(err, dictationhistory.ErrRecordNotFound) {
			return
		}
		if err != nil {
			s.setHistoryError("听写记录未能保存更改")
			return
		}
		if outcomeFailed {
			s.setHistoryError("听写状态未能保存")
		}
		if s.page != pageHistory || s.window == nil {
			return
		}
		if removed {
			for i, entry := range s.historyRows {
				if entry.ID == id {
					s.historyRows = slices.Delete(s.historyRows, i, i+1)
					break
				}
			}
		} else {
			s.mergeHistoryRow(row)
			if row.RecordingAvailable {
				s.refreshRecordedProviders()
			}
		}
		s.window.Invalidate()
	})
}

// A change older than the loaded range will appear as soon as the user
// scrolls to its page. Rows are ordered by the same key as the store cursor.
func (s *shell) mergeHistoryRow(row historyPanelEntry) {
	s.mergeHistoryRowWithRevision(row, false)
}

func (s *shell) mergeHistoryRowWithRevision(row historyPanelEntry, replaced bool) {
	at := sort.Search(len(s.historyRows), func(i int) bool {
		e := s.historyRows[i]
		return e.CreatedAt.Before(row.CreatedAt) || e.CreatedAt.Equal(row.CreatedAt) && e.ID <= row.ID
	})
	if at < len(s.historyRows) && s.historyRows[at].ID == row.ID {
		old := s.historyRows[at]
		row = preserveTemporaryHistoryRow(old, row)
		row.revision = old.revision
		if replaced || !old.storeRevision.Matches(row.storeRevision) || old.Text != row.Text || old.TranscriptSource != row.TranscriptSource {
			row.revision++
		}
		s.historyRows[at] = row
	} else if cursor := s.historyNext; cursor == nil || row.CreatedAt.After(cursor.StartedAt) ||
		row.CreatedAt.Equal(cursor.StartedAt) && row.ID >= cursor.ID {
		s.historyRows = slices.Insert(s.historyRows, at, row)
	}
}

func (s *shell) updateHistoryTranscript(p *historyPress, final dictationFinal) {
	if p == nil || !p.text || !s.preferencesState.value.KeepDictationText || s.historyTextEpoch != p.textEpoch {
		return
	}
	id := p.id
	s.queueHistory(func(store *dictationhistory.Store, err error) {
		if err == nil {
			err = store.UpdateTranscriptWithPlugin(id, final.text, final.source, final.recognizer, final.pluginID)
			if errors.Is(err, dictationhistory.ErrTranscriptConflict) {
				return
			}
		}
		s.historyMutationFinished(store, id, false, err)
	})
}

// Render from the worker's snapshot. Opening audio still revalidates the file.
func historyRow(r dictationhistory.Record) historyPanelEntry {
	row := historyPanelEntry{ID: r.ID, CreatedAt: r.StartedAt, ToolName: historyToolDisplayName(r), Text: r.Transcript, RecordingAvailable: r.HasAudio(), RecordingIncomplete: r.AudioIncomplete,
		storeRevision: r.Revision, wavBytes: r.AudioBytes, sampleRate: r.AudioSampleRate}
	switch r.TranscriptSource {
	case dictationhistory.TranscriptSourceEditorCommit:
		row.TranscriptSource = row.ToolName + "（编辑器确认）"
	case dictationhistory.TranscriptSourceObservedEditor:
		row.TranscriptSource = row.ToolName + "（编辑器观察）"
	case dictationhistory.TranscriptSourceIMECapture:
		row.TranscriptSource = row.ToolName + "（接收槽）"
	case dictationhistory.TranscriptSourceProvider:
		row.directFinal = true
		row.TranscriptSource = row.ToolName + "（直接返回）"
	case dictationhistory.TranscriptSourceUserLocal:
		row.TranscriptSource = "Apple 本机转写（旧记录）"
		row.retranscribedBy = "Apple 本机转写"
	case dictationhistory.TranscriptSourceFallback:
		row.retranscribedBy = r.TranscriptRecognizer
		row.TranscriptSource = "兜底转写（" + r.TranscriptRecognizer + "）"
	case dictationhistory.TranscriptSourceManual:
		row.retranscribedBy = r.TranscriptRecognizer
		row.TranscriptSource = "手动重转写（" + r.TranscriptRecognizer + "）"
	}
	row.outcome = r.Outcome
	if r.TranscriptState == dictationhistory.TranscriptUnobservedInputMethod && row.outcome.Delivery == "" {
		row.outcome.Delivery = dictationhistory.DeliveryIMEUnobserved
	}
	if row.outcome.Delivery == dictationhistory.DeliveryIMEUnobserved && (r.TranscriptSource == dictationhistory.TranscriptSourceEditorCommit || r.TranscriptSource == dictationhistory.TranscriptSourceObservedEditor) {
		row.outcome.Delivery = ""
	}
	row.manual = r.TranscriptSource == dictationhistory.TranscriptSourceManual
	return row
}

func historyToolDisplayName(r dictationhistory.Record) string {
	name := r.ToolName
	var aggregate string
	switch r.ToolID {
	case openAISpeechToolID:
		aggregate = "云端语音供应商"
	case localASRToolID:
		aggregate = "本机离线语音识别"
	default:
		return name
	}
	if name != "" && name != aggregate {
		return name
	}
	if r.TranscriptSource != dictationhistory.TranscriptSourceProvider || strings.TrimSpace(r.TranscriptRecognizer) == "" {
		return name
	}
	switch r.ToolID {
	case openAISpeechToolID:
		if r.TranscriptPluginID == openAISpeechToolID {
			return r.TranscriptRecognizer
		}
	case localASRToolID:
		if strings.HasPrefix(r.TranscriptPluginID, "localasr/") {
			return r.TranscriptRecognizer
		}
	}
	return name
}

func (s *shell) refreshHistoryPanel() {
	s.readHistoryPage(nil)
}

func (s *shell) readHistoryPage(before *dictationhistory.Cursor) {
	win := s.window
	if s.closing || s.page != pageHistory || win == nil || s.historyLoading {
		return
	}
	s.historyReadSequence++
	sequence := s.historyReadSequence
	s.historyLoading = true
	if !s.queueHistory(func(store *dictationhistory.Store, err error) {
		var rows []historyPanelEntry
		var next *dictationhistory.Cursor
		if err == nil {
			var records []dictationhistory.Record
			records, next, err = store.ListPage(before, historyPageSize)
			for _, record := range records {
				rows = append(rows, historyRow(record))
			}
		}
		if s.historyJobs != nil && s.historyJobs.isClosed() {
			return
		}
		mygo.RunOnMain(func() {
			if s.closing || s.window != win || s.page != pageHistory || s.historyReadSequence != sequence {
				return
			}
			s.historyLoading = false
			if err != nil {
				s.setHistoryError("暂时无法读取听写记录")
				return
			}
			if before == nil {
				s.historyRows = rows
			} else {
				s.historyRows = append(s.historyRows, rows...)
			}
			s.historyNext = next
			s.refreshRecordedProviders()
			if s.historyError == "暂时无法读取听写记录" {
				s.historyError = ""
			}
			win.Invalidate()
		})
	}) {
		s.historyLoading = false
	}
}

func (s *shell) setHistoryRetention(voice, enabled bool) {
	prefs := s.preferencesState.value
	if voice {
		if prefs.KeepDictationAudio == enabled {
			return
		}
		prefs.KeepDictationAudio = enabled
	} else {
		if prefs.KeepDictationText == enabled {
			return
		}
		prefs.KeepDictationText = enabled
	}
	if err := s.savePreferences(prefs); err != nil {
		s.setHistoryError("保存选项失败")
		return
	}
	if voice {
		s.historyAudioEpoch++
	} else {
		s.historyTextEpoch++
		if s.languageModels != nil {
			s.manualPolish().Cancel()
		}
		s.cancelManualHistory()
		if p := s.historyObserved; p != nil {
			p.text, p.pendingFinal = false, dictationFinal{}
			if !s.voiceOverlay.interim.PartialsEnabled() && s.clipboardPress != p {
				s.stopHistoryObservation()
			}
		}
	}
	s.setHistoryError("")
}

func (s *shell) historyPanelActions() historyPanelActions {
	return historyPanelActions{
		OpenSettings: func() { s.navigate(pageGeneral) },
		Snapshot: func() historyPanelSnapshot {
			p := s.preferencesState.value
			var status, activeID string
			if s.manual != nil {
				activeID = s.manual.recordID
			}
			if job := s.interruptedDictation; job != nil && job.text != "" {
				status = recoveredDictationAvailable
			}
			return historyPanelSnapshot{TextEnabled: p.KeepDictationText, AudioEnabled: p.KeepDictationAudio, Loading: s.historyLoading,
				Busy: s.historyTranscribing(), ActiveRecordID: activeID, Error: s.historyError, Status: status, PlayingID: s.historyPlayback.playingID, Entries: s.historyRows,
				RetryRetained: s.canRetryRetainedDictation()}
		},
		CopyText: func(id string) bool {
			for _, r := range s.historyRows {
				if r.ID == id && r.Text != "" {
					if err := s.writeDictationClipboard(r.Text); err != nil {
						s.setHistoryError("复制文字失败")
						return false
					}
					if s.historyError == "复制文字失败" {
						s.setHistoryError("")
					}
					return true
				}
			}
			return false
		},
		PlayRecording: s.playHistoryRecording,
		DeleteEntry: func(id string) {
			if s.manual != nil && s.manual.recordID == id {
				s.cancelManualHistory()
			}
			if s.historyPlayback.playingID == id {
				s.stopHistoryPlayback()
			}
			s.queueHistory(func(store *dictationhistory.Store, err error) {
				if err == nil {
					err = store.Delete(id)
				}
				s.historyMutationFinished(store, id, true, err)
			})
		},
		Providers: s.recordedProviders, ProviderStatus: s.recordedStatus, Retranscribe: s.confirmHistoryProvider,
		Configure: func() { s.navigate(pagePlugins) },
		Symbol: func(name string, dark bool, size float32, tint ui.Color) *ui.Bitmap {
			if s.window == nil {
				return nil
			}
			return s.systemSymbol(name, dark, size, tint)
		},
		RetryRetained: func() { s.retryRetainedDictation(transcribeAppleFallback, mygo.RunOnMain) },
	}
}

func historyRetranscriptionError(err error) string {
	switch {
	case errors.Is(err, applespeech.ErrAssetsUnavailable):
		return "当前 Apple 语音模型未安装。可在设置中选择已安装的语言后重试。"
	case errors.Is(err, errInterruptedTranscriptionNoText):
		return "Apple 未从本次录音识别出文字。"
	default:
		return "本次备用转写未完成。可用已安装的 Apple 语音模型重试。"
	}
}

func recordedWAVSamples(size int64, rate int) (int, error) {
	if size == pcmWAVHeaderSize || size == 0 {
		return 0, errInterruptedTranscriptionEmpty
	}
	if size < pcmWAVHeaderSize || size > dictationhistory.MaxPCMBytes+pcmWAVHeaderSize || size%2 != 0 || (rate != 8000 && rate != 16000) {
		return 0, dictationhistory.ErrInvalidWAV
	}
	return (int(size) - pcmWAVHeaderSize) / 2 * (16000 / rate), nil
}

// ReadWAV returns the store's validated, canonical PCM16 mono file.
func transcribeHistoryWAV(ctx context.Context, gate chan struct{}, rate int, b []byte, p recordedProvider) (dictationFinal, error) {
	count, err := recordedWAVSamples(int64(len(b)), rate)
	if err != nil {
		return dictationFinal{}, err
	}
	if err := p.checkSamples(manualMode, count); err != nil {
		return dictationFinal{}, err
	}
	step := 16000 / rate
	pcm := make([]int16, count)
	defer clear(pcm)
	for i := 0; i < count; i += step {
		value := int16(binary.LittleEndian.Uint16(b[pcmWAVHeaderSize+i/step*2:]))
		pcm[i] = value
		if step == 2 {
			if i > 0 {
				pcm[i-1] = int16((int32(pcm[i-2]) + int32(value)) / 2)
			}
			pcm[i+1] = value
		}
	}
	if err := p.checkPCM(manualMode, pcm); err != nil {
		return dictationFinal{}, err
	}
	return transcribeRecordedDictation(ctx, gate, &interruptedRecordingSnapshot{sampleRate: 16000, samples: pcm}, dictationhistory.TranscriptSourceManual, p.recognize)
}

func (s *shell) stopHistoryObservation() {
	if old := s.historyObserved; old != nil {
		old.cancel()
		s.historyObserved = nil
	}
}
