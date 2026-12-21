// [INPUT] Synthetic slot callbacks and editor receipts.
// [OUTPUT] Single delivery, manual recovery and clipboard guard regressions.
// [POS] Host capture settlement tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/imecapture"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

type captureTestTarget struct {
	guard      *textoutput.ClipboardGuard
	unchanged  bool
	open       *bool
	writes     []string
	focusErr   error
	paste      bool
	insertErr  error
	windowOnly bool
	closed     bool
}

func (d *captureTestTarget) BindCommitFocus() error { return d.focusErr }

func (d *captureTestTarget) HasFieldIdentity() bool { return !d.windowOnly }

func (d *captureTestTarget) CheckFocus() error {
	if *d.open {
		return errors.New("slot still open")
	}
	return d.focusErr
}
func (d *captureTestTarget) OriginalUnchanged() bool { return d.unchanged }
func (d *captureTestTarget) InsertFinalWithClipboardGuard(text string, _ bool, allowed func() bool, guard *textoutput.ClipboardGuard) (bool, error) {
	if err := d.CheckFocus(); err != nil {
		return false, err
	}
	if allowed != nil && !allowed() {
		return false, textoutput.ErrTargetChanged
	}
	d.guard = guard
	d.writes = append(d.writes, text)
	return d.paste, d.insertErr
}
func (d *captureTestTarget) Close() error { d.closed = true; return nil }

func TestIMECaptureLeavesWindowOnlyTargetOnNativeDirectPath(t *testing.T) {
	s := &shell{}
	open := false
	target := &captureTestTarget{open: &open, windowOnly: true}
	valid := func() bool { return true }
	r, reason, err := s.tryIMECapture(xiaomiRouteSessionToken(t, 1), valid, valid,
		func() (imeCaptureTarget, error) { return target, nil },
		func(*imecapture.Sink, func() bool, func()) func() {
			open = true
			return func() { open = false }
		}, func(f func()) { f() })
	if r != nil || reason != imeCaptureNoField || err != nil || open || !target.closed {
		t.Fatalf("window-only target returned lease=%t reason=%q err=%v opened=%t closed=%t", r != nil, reason, err, open, target.closed)
	}
}

func TestIMECaptureSettlesOnceAfterCloseAndKeepsToolText(t *testing.T) {
	for _, paste := range []bool{false, true} {
		s := &shell{}
		token := xiaomiRouteSessionToken(t, 1)
		open := true
		target := &captureTestTarget{open: &open, paste: paste}
		s.preferencesState.value.KeepDictationText = true
		id, err := dictationhistory.NewID()
		testutil.NoError(t, err)
		p := &historyPress{token: token, id: id, text: true, toolID: wetypeVoiceToolID, toolName: "微信输入法", start: time.Now()}
		p.observed, p.cancel = context.WithCancel(context.Background())
		defer p.cancel()
		feed := &s.voiceOverlay.interim
		feed.SetEnabled(true)
		feed.Begin(token)
		r := newIMECaptureRelay(token, target, func() bool { return true }, func(f func()) { f() })
		r.panel = func() { open = false }
		s.stagedIMECapture = r
		s.beginDictationRelay(p)
		r.sink.Arm()
		r.sink.SetMarkedText(nil, "草😀稿", ui.TextInputRange{})
		if draft := feed.Snapshot(token); draft.Tentative != "草😀稿" {
			t.Fatalf("draft=%+v", draft)
		}
		r.sink.ReplaceText(nil, "中间")
		p.released.Store(true)
		r.sourceEOF = true
		s.beginIMECaptureFinish(token)(nil)
		r.sink.ReplaceText(nil, "定稿。")
		r.Stop()
		r.sink.ReplaceText(nil, "迟到")
		if got := s.completeAudioRelay(p, dictationFinal{}, true, false); got != relayDelivered {
			t.Fatal(got)
		}
		if s.completeAudioRelay(p, dictationFinal{}, true, false) != relaySuperseded ||
			open || len(target.writes) != 1 || target.writes[0] != "中间定稿。" ||
			p.pendingFinal.text != "中间定稿。" ||
			p.pendingFinal.source != dictationhistory.TranscriptSourceIMECapture {
			t.Fatalf("open=%v writes=%v final=%+v", open, target.writes, p.pendingFinal)
		}
		s.historyJobs = newHistoryJobQueue()
		s.audioPost = func(f func()) { f() }
		s.storeHistoryCompletion(p, audiosession.Completion{})
		store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
		testutil.NoError(t, err)
		runHistoryJobForTest(t, s.historyJobs, store)
		record, err := store.Get(id)
		if err != nil || record.ToolID != wetypeVoiceToolID || record.TranscriptState != dictationhistory.TranscriptAvailable {
			t.Fatalf("record=%+v err=%v", record, err)
		}
		row := historyRow(record)
		if row.Text != "中间定稿。" || row.TranscriptSource != "微信输入法（接收槽）" {
			t.Fatal(row)
		}
	}
}

func TestIMECaptureRejectsBlurLateInputAndChangedFocus(t *testing.T) {
	for _, blur := range []bool{true, false} {
		open := true
		target := &captureTestTarget{open: &open, focusErr: textoutput.ErrTargetChanged}
		r := newIMECaptureRelay(xiaomiRouteSessionToken(t, 1), target, func() bool { return true }, func(f func()) { f() })
		r.panel = func() { open = false }
		r.released = func() bool { return true }
		r.sourceEOF = true
		r.sink.Arm()
		r.sink.ReplaceText(nil, "封存")
		if blur {
			r.interrupt()
			<-r.Done()
		} else {
			r.Stop()
		}
		r.sink.ReplaceText(nil, "迟到")
		next := newIMECaptureRelay(xiaomiRouteSessionToken(t, 2), target, func() bool { return true }, func(f func()) { f() })
		next.sink.Arm()
		next.released = r.released
		next.sourceEOF = true
		next.sink.ReplaceText(nil, "下一轮")
		next.Stop()
		got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true})
		if got.Text != "封存" || got.Delivered || len(target.writes) != 0 || open ||
			next.Settle("", textoutput.DictationRelayDelivery{}).Text != "下一轮" {
			t.Fatalf("blur=%v got=%+v writes=%v open=%v", blur, got, target.writes, open)
		}
	}
}

func TestIMECapturePreflightOnlyCreatesAnEligibleSlot(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		targetErr error
		slotOK    bool
		opens     int
	}{
		{name: "default"},
		{name: "secure", enabled: true, targetErr: textoutput.ErrSecureInput},
		{name: "slot failure", enabled: true, opens: 1},
		{name: "slot ready", enabled: true, slotOK: true, opens: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{}
			s.preferencesState.value.ExperimentalIMECapture = tc.enabled
			var opens int
			open := false
			if !tc.enabled {
				return
			}
			r, _, err := s.tryIMECapture(xiaomiRouteSessionToken(t, 1), func() bool { return true }, func() bool { return true }, func() (imeCaptureTarget, error) {
				return &captureTestTarget{open: &open}, tc.targetErr
			}, func(_ *imecapture.Sink, _ func() bool, _ func()) func() {
				opens++
				if !tc.slotOK {
					return nil
				}
				open = true
				return func() { open = false }
			}, func(f func()) { f() })
			if err != nil || opens != tc.opens || (r != nil) != tc.slotOK {
				t.Fatalf("opens=%d relay=%v", opens, r)
			}
			if r != nil {
				r.Stop()
				r.Close()
			}
		})
	}
}

func TestIMECaptureDispatchPreparesBeforeStartAndReceiptsOnlyRealFinish(t *testing.T) {
	for _, policy := range []bridge.EndPolicy{bridge.PolicyAfterDrain, bridge.PolicyToggle} {
		t.Run(fmt.Sprint(policy), func(t *testing.T) {
			d, device := newEffectsTestCoordinator(t, policy, "RightCommand")
			order := []string{}
			keys := d.sink.(*routedEffectsKeySink)
			keys.order = &order
			audio := d.audio.(*routedEffectsAudioSink)
			audio.order = &order
			var staged, finished bridge.SessionToken
			d.stageIMECapture = func(token bridge.SessionToken) (func(), error) {
				staged = token
				order = append(order, "stage")
				return func() { order = append(order, "retire-unadopted") }, nil
			}
			d.beginIMECaptureFinish = func(token bridge.SessionToken) func(error) {
				order = append(order, "finish-in-flight")
				return func(err error) {
					if err == nil {
						finished = token
						order = append(order, "finish-submitted")
					}
				}
			}
			press, err := bridge.NewPressToken(device, "voice", 1)
			testutil.NoError(t, err)
			testutil.NoError(t, d.step(bridge.VoiceBegan(press)))
			token := d.core.Snapshot().Session.Token
			if staged != token || len(order) != 4 || order[0] != "stage" || order[3] != "retire-unadopted" ||
				finished.ID() != 0 || len(keys.batches) != 1 {
				t.Fatalf("staged=%v finished=%v order=%v keys=%v", staged, finished, order, keys.batches)
			}
			for _, event := range []bridge.Event{
				bridge.SourcePrepared(token, "source"),
				bridge.VoiceEnded(press),
				bridge.SourceDrained(token),
			} {
				testutil.NoError(t, d.step(event))
			}
			if finished != token || len(keys.batches) != 2 || order[len(order)-5] != "finish-in-flight" || order[len(order)-3] != "finish-submitted" {
				t.Fatalf("finished=%v keys=%v order=%v", finished, keys.batches, order)
			}
		})
	}
}

func TestIMECaptureDoesNotFinalizeShortCanceledOrMarkedInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ended bool
		mark  bool
	}{
		{name: "short press"},
		{name: "unfinished composition", ended: true, mark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := false
			target := &captureTestTarget{open: &open}
			r := newIMECaptureRelay(xiaomiRouteSessionToken(t, 1), target, func() bool { return true }, func(f func()) { f() })
			r.released = func() bool { return tc.ended }
			r.sourceEOF = tc.ended
			r.sink.Arm()
			r.sink.ReplaceText(nil, "片段")
			if tc.mark {
				r.sink.SetMarkedText(nil, "未定稿", ui.TextInputRange{})
			}
			r.Stop()
			r.sink.ReplaceText(nil, "已经超时")
			got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true})
			want := ""
			if tc.mark {
				want = "片段"
			}
			if got.Text != want || got.Delivered || len(target.writes) > 0 {
				t.Fatalf("result = %+v, writes = %v", got, target.writes)
			}
		})
	}
}

func TestIMECapturePreferencePersistsWithoutChangingDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	pref := defaultHostPreferences()
	if pref.ExperimentalIMECapture {
		t.Fatal("capture defaults to on")
	}
	pref.ExperimentalIMECapture = true
	testutil.NoError(t, saveHostPreferences(path, pref))
	reopened, err := readHostPreferences(path)
	if err != nil || !reopened.ExperimentalIMECapture {
		t.Fatalf("preference=%+v err=%v", reopened, err)
	}
}

func TestIMECaptureEarlyInsertSettlesWithoutSecondCallback(t *testing.T) {
	s := &shell{}
	token := xiaomiRouteSessionToken(t, 1)
	open := true
	target := &captureTestTarget{open: &open}
	p := &historyPress{token: token}
	r := newIMECaptureRelay(token, target, func() bool { return true }, func(f func()) { f() })
	r.panel = func() { open = false }
	s.stagedIMECapture = r
	s.beginDictationRelay(p)
	r.sink.Arm()
	r.sink.ReplaceText(nil, "首段😀")
	r.sink.ReplaceText(nil, "末段。")
	p.released.Store(true)
	r.sourceEOF = true
	s.beginIMECaptureFinish(token)(nil)
	r.Stop()
	guard := (&textoutput.ClipboardGuard{}).Recovery()
	if got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true, Recovery: guard}); got.Text != "首段😀末段。" || !got.Delivered || target.guard != guard {
		t.Fatalf("early insert settlement: %+v", got)
	}
}

func TestIMECaptureReceiverStoppedKeepsFallbackForCopy(t *testing.T) {
	open := false
	target := &captureTestTarget{open: &open}
	r := newIMECaptureRelay(xiaomiRouteSessionToken(t, 1), target, func() bool { return true }, func(f func()) { f() })
	r.released = func() bool { return true }
	r.sourceEOF = true
	r.Stop()
	got := r.Settle("停读转写😀", textoutput.DictationRelayDelivery{Allowed: true, ReceiverStopped: true})
	if got.Text != "停读转写😀" || got.Delivered || len(target.writes) != 0 {
		t.Fatalf("receiver-stop settlement: %+v, writes=%v", got, target.writes)
	}
}

func TestIMECaptureReceiverStopSnapshotsPCMAndPreservesProvenance(t *testing.T) {
	for _, confirmed := range []string{"", "已确认😀"} {
		t.Run(confirmed, func(t *testing.T) {
			token := xiaomiRouteSessionToken(t, 1)
			p := &historyPress{token: token, id: "capture", text: true}
			p.released.Store(true)
			open := false
			target := &captureTestTarget{open: &open}
			r := newIMECaptureRelay(token, target, func() bool { return true }, func(f func()) { f() })
			r.released = p.released.Load
			p.relay, p.capture = r, r
			r.sink.Arm()
			if confirmed != "" {
				r.sink.ReplaceText(nil, confirmed)
				r.sink.SetMarkedText(nil, "未知草稿", ui.TextInputRange{})
			}
			s := &shell{relayPress: p}
			s.preferencesState.value.KeepDictationText = true
			fallbackCalls := make(chan []int16, 1)
			s.relayTranscriber = func(_ context.Context, _ int, pcm []int16) (dictationFinal, error) {
				fallbackCalls <- append([]int16(nil), pcm...)
				return dictationFinal{text: "停读转写😀", recognizer: "测试识别"}, nil
			}
			post := make(chan func(), 1)
			pcm := &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: []int16{7, -9}, Status: audiosession.PCMHistoryComplete}
			s.settleAudioRelay(p, audiosession.Completion{
				Event: bridge.SourceFailed(token), Err: errCompatReceiverStopped, SourceFinished: true, SourcePCMRead: true, ReceiverPCM: pcm,
			}, func(fn func()) { post <- fn })
			clear(pcm.Samples)
			r.Stop()
			select {
			case fn := <-post:
				fn()
			case <-time.After(time.Second):
				t.Fatal("capture settlement did not return")
			}
			want, source := "停读转写😀", dictationhistory.TranscriptSourceFallback
			select {
			case samples := <-fallbackCalls:
				if len(samples) != 2 || samples[0] != 7 || samples[1] != -9 {
					t.Fatalf("retained PCM = %v", samples)
				}
			default:
				t.Fatal("receiver-stop PCM did not reach the recognizer")
			}

			if len(fallbackCalls) != 0 || p.pendingFinal.text != want || p.pendingFinal.source != source ||
				s.uninsertedDictation != want || len(target.writes) != 0 {
				t.Fatalf("final = %+v, copy = %q, writes = %v", p.pendingFinal, s.uninsertedDictation, target.writes)
			}
		})
	}
}

func TestIMECaptureFinishDispatchPreservesSynchronousInsertOnUncertainReceipt(t *testing.T) {
	for _, dispatchErr := range []error{nil, errors.New("partial post")} {
		token := xiaomiRouteSessionToken(t, 1)
		p := &historyPress{token: token}
		p.released.Store(true)
		open := false
		r := newIMECaptureRelay(token, &captureTestTarget{open: &open}, func() bool { return true }, func(f func()) { f() })
		r.released = p.released.Load
		r.sourceEOF = true
		p.capture = r
		s := &shell{relayPress: p}
		r.sink.Arm()
		confirm := s.beginIMECaptureFinish(token)
		if r.finishState != imeFinishInFlight || confirm == nil {
			t.Fatal("finish was not recorded before dispatch")
		}
		r.sink.ReplaceText(nil, "同步定稿")
		confirm(dispatchErr)
		r.Stop()
		if got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true}); got.Text != "同步定稿" || got.Delivered != (dispatchErr == nil) {
			t.Fatalf("dispatch err = %v, receipt = %+v", dispatchErr, got)
		}
	}
}

func TestIMECapturePreparationRequiresVerifiedKeyboardReturn(t *testing.T) {
	for _, tc := range []struct {
		reason                            imeCapturePreparation
		changed, canceled, differentField bool
	}{
		{reason: imeCaptureContextMismatch},
		{reason: imeCaptureContextMismatch, differentField: true},
		{reason: imeCaptureContextChanged, changed: true},
		{reason: imeCaptureCanceled, canceled: true},
	} {
		open, valid, requested := false, true, true
		target := &captureTestTarget{open: &open}
		s := &shell{}
		relay, reason, err := s.tryIMECapture(xiaomiRouteSessionToken(t, 1), func() bool { return valid }, func() bool { return requested },
			func() (imeCaptureTarget, error) { return target, nil },
			func(*imecapture.Sink, func() bool, func()) func() {
				open = true
				valid, requested = !tc.changed, !tc.canceled
				if tc.differentField {
					target.focusErr = textoutput.ErrTargetChanged
				}
				if !tc.changed && !tc.canceled {
					open = false
					return nil
				}
				return func() { open = false }
			}, func(f func()) { f() })
		wantReject := tc.changed || tc.canceled || tc.differentField
		if relay != nil || open || reason != tc.reason || errors.Is(err, errIMECaptureFocusNotRestored) != wantReject {
			t.Fatalf("case %+v: relay=%v open=%v reason=%v err=%v", tc, relay, open, reason, err)
		}
	}
}

func TestIMECaptureAbortedPreparationSubmitsNoKeyAndAllowsNextPress(t *testing.T) {
	for _, policy := range []bridge.EndPolicy{bridge.PolicyAfterDrain, bridge.PolicyToggle} {
		d, device := newEffectsTestCoordinator(t, policy, "RightCommand")
		keys := d.sink.(*routedEffectsKeySink)
		d.stageIMECapture = func(bridge.SessionToken) (func(), error) {
			return nil, errIMECaptureFocusNotRestored
		}
		press, err := bridge.NewPressToken(device, "voice", 1)
		testutil.NoError(t, err)
		if err := d.step(bridge.VoiceBegan(press)); !errors.Is(err, errIMECaptureFocusNotRestored) {
			t.Fatal(err)
		}
		if d.core.Snapshot().HasSession || len(keys.batches) != 0 || keys.releases != 0 {
			t.Fatalf("unsafe preparation left a session or sent keys: %v", keys.batches)
		}
		testutil.NoError(t, d.step(bridge.VoiceEnded(press)))
		next, err := bridge.NewPressToken(device, "voice", 2)
		testutil.NoError(t, err)
		d.stageIMECapture = nil
		if err := d.step(bridge.VoiceBegan(next)); err != nil || !d.core.Snapshot().HasSession || len(keys.batches) != 1 {
			t.Fatalf("next press blocked: %v, batches = %v", err, keys.batches)
		}
	}
}

func TestIMECaptureHistoryDoesNotReportAnEditorObservationFailure(t *testing.T) {
	s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(f func()) { f() }}
	s.preferencesState.value.KeepDictationText = true
	token := xiaomiRouteSessionToken(t, 1)
	id, err := dictationhistory.NewID()
	testutil.NoError(t, err)
	p := &historyPress{token: token, id: id, text: true, start: time.Now()}
	open := true
	r := newIMECaptureRelay(token, &captureTestTarget{open: &open}, func() bool { return true }, func(f func()) { f() })
	p.capture, p.relay = r, r
	s.storeHistoryCompletion(p, audiosession.Completion{Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true})
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	runHistoryJobForTest(t, s.historyJobs, store)
	record, err := store.Get(id)
	testutil.NoError(t, err)
	if record.TranscriptState != dictationhistory.TranscriptUnavailable || historyRow(record).outcome.Delivery != "" {
		t.Fatalf("capture waiting for settlement was recorded as an editor observation failure: %+v", record)
	}
}

func TestIMECapturePreservesLayer4DeliveryStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		status  textoutput.DeliveryStatus
		outcome relayDeliveryOutcome
		handled bool
	}{
		{"sent without readback", fmt.Errorf("adapter: %w", textoutput.ErrSentUnverified), textoutput.DeliverySentUnverified, relaySentUnverified, false},
		{"clipboard restore takes precedence", errors.Join(textoutput.ErrSentUnverified, textoutput.ErrClipboardRestoreFailed), textoutput.DeliveryClipboardRestoreFailed, relayRestoreFailed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			makeRelay := func() (*imeCaptureRelay, *captureTestTarget) {
				open := true
				target := &captureTestTarget{open: &open, insertErr: tc.err, paste: tc.handled}
				r := newIMECaptureRelay(xiaomiRouteSessionToken(t, 1), target, func() bool { return true }, func(f func()) { f() })
				r.panel = func() { open = false }
				r.released, r.sourceEOF, r.finishState = func() bool { return true }, true, imeFinishSubmitted
				r.sink.Arm()
				r.sink.ReplaceText(nil, "定稿")
				r.Stop()
				return r, target
			}
			r, target := makeRelay()
			got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true})
			if got.Delivery != tc.status || got.Delivered || got.ClipboardHandled != tc.handled ||
				got.Text != "定稿" || len(target.writes) != 1 {
				t.Fatalf("receipt=%+v writes=%v", got, target.writes)
			}
			r, target = makeRelay()
			p := &historyPress{token: r.token, id: "capture", start: time.Now(), text: true, capture: r, relay: r}
			s := &shell{relayPress: p, uninsertedDictation: "old"}
			s.preferencesState.value.KeepDictationText = true
			if got := s.completeAudioRelay(p, dictationFinal{}, true, false); got != tc.outcome ||
				s.uninsertedDictation != "" || p.pendingFinal.text != "定稿" || p.pendingOutcome.Delivery != string(tc.status) || len(target.writes) != 1 {
				t.Fatalf("outcome=%s copy=%q history=%+v writes=%v", got, s.uninsertedDictation, p.pendingFinal, target.writes)
			}
		})
	}
}

type captureFinalTestTarget struct {
	writes []string
	closed bool
}

func (d *captureFinalTestTarget) InsertFinal(text string, _ bool) (bool, error) {
	d.writes = append(d.writes, text)
	return false, nil
}

func (d *captureFinalTestTarget) Close() error {
	d.closed = true
	return nil
}

func TestIMECaptureBlurKeepsCompletePCMAndRecoversAfterRelease(t *testing.T) {
	for _, receiverErr := range []error{nil, errCompatReceiverStopped, errCompatActiveRouteChanged} {
		t.Run(fmt.Sprintf("receiver stop=%v", receiverErr), func(t *testing.T) {
			testIMECaptureRecovery(t, receiverErr, nil, nil)
		})
	}
}

func testIMECaptureRecovery(t *testing.T, receiverErr error, changeFocus func(), verify func(*shell, string)) {
	t.Helper()
	token := xiaomiRouteSessionToken(t, 1)
	open, originalFocus := true, true
	original := &captureTestTarget{open: &open}
	p := &historyPress{token: token, id: "blur", text: true, audio: true, start: time.Now()}
	p.observed, p.cancel = context.WithCancel(context.Background())
	defer p.cancel()
	r := newIMECaptureRelay(token, original, func() bool { return originalFocus }, func(f func()) { f() })
	r.panel = func() { open = false }
	s := &shell{}
	s.preferencesState.value.KeepDictationText = true
	s.preferencesState.value.KeepDictationAudio = true
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	s.stagedIMECapture = r
	feed := &s.voiceOverlay.interim
	feed.SetEnabled(true)
	s.beginDictationRelay(p)
	r.sink.Arm()
	r.sink.ReplaceText(nil, "the first ")
	r.sink.ReplaceText(nil, "spoken ")
	r.sink.ReplaceText(nil, "segment")
	r.sink.SetMarkedText(nil, "uncertain draft", ui.TextInputRange{})
	if draft := feed.Snapshot(token); draft.Stable != "the first spoken segment" || draft.Tentative != "uncertain draft" {
		t.Fatalf("draft = %+v", draft)
	}
	if changeFocus != nil {
		changeFocus()
	}
	originalFocus = false
	r.interrupt()
	<-r.Done()
	r.sink.ReplaceText(nil, "late callback")
	if open || r.middle.Projection().Confirmed != "the first spoken segment" {
		t.Fatal("blur did not seal the prefix and return the keyboard")
	}
	calls := make(chan []int16, 1)
	const want = "the first spoken segment, followed by the rest"
	s.relayTranscriber = func(_ context.Context, _ int, pcm []int16) (dictationFinal, error) {
		calls <- append([]int16(nil), pcm...)
		return dictationFinal{text: want, recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
	}
	p.released.Store(true)
	posts := make(chan func(), 1)
	completion := audiosession.Completion{
		Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true,
		Recording: &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: []int16{11, 22, 33}, Status: audiosession.PCMHistoryComplete},
	}
	if receiverErr != nil {
		completion.Event, completion.Err = bridge.SourceFailed(token), receiverErr
		completion.ReceiverPCM, completion.Recording = completion.Recording, nil
	}
	s.settleAudioRelay(p, completion, func(fn func()) { posts <- fn })
	s.storeHistoryCompletion(p, completion)
	select {
	case fn := <-posts:
		fn()
	case <-time.After(time.Second):
		t.Fatal("recovery settlement did not finish")
	}
	select {
	case pcm := <-calls:
		if len(pcm) != 3 || pcm[0] != 11 || pcm[2] != 33 {
			t.Fatalf("PCM = %v", pcm)
		}
	default:
		t.Fatal("recovery discarded retained audio")
	}
	if got := s.completeAudioRelay(p, dictationFinal{text: want}, true, receiverErr != nil); got != relaySuperseded {
		t.Fatalf("second settlement = %v", got)
	}
	if len(original.writes) != 0 || s.uninsertedDictation != want {
		t.Fatalf("original writes=%v, copy=%q", original.writes, s.uninsertedDictation)
	}
	if verify != nil {
		verify(s, want)
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	for range 2 {
		runHistoryJobForTest(t, s.historyJobs, store)
	}
	record, err := store.Get(p.id)
	if err != nil || record.Transcript != want || record.TranscriptSource != dictationhistory.TranscriptSourceFallback ||
		record.TranscriptPluginID != appleSpeechToolID || !record.HasAudio() {
		t.Fatalf("history=%+v err=%v", record, err)
	}
	wav, rate, wavErr := store.ReadWAV(p.id)
	if wavErr != nil || rate != 16000 || !slices.Equal(wav[44:], []byte{11, 0, 22, 0, 33, 0}) {
		t.Fatalf("WAV rate=%d data=%v err=%v", rate, wav, wavErr)
	}
}

func TestOwnedDictationDeliveryRequiresTextOwnershipAndCurrentPress(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	relay := &imeCaptureRelay{}
	s := &shell{relayPress: &historyPress{token: token, capture: relay}}
	sink := s.ownedDictationDelivery(relay, func() (finalDictationTarget, error) {
		t.Fatal("ineligible request captured a target")
		return nil, nil
	})
	for _, req := range []dictation.OwnedText{
		{Token: token, Text: "external", AllowFinalFocus: true},
		{Token: token, Text: "owned", OwnedByMiMac: true},
		{Token: xiaomiRouteSessionToken(t, 2), Text: "stale", OwnedByMiMac: true, AllowFinalFocus: true},
	} {
		if got := sink.Deliver(context.Background(), req); got.Status != dictation.BlockedBeforeSend {
			t.Fatalf("ineligible delivery: %+v", got)
		}
	}
}

func TestIMECaptureInterruptedRecoveryDoesNotSendSecondEdit(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	open := true
	original := &captureTestTarget{open: &open}
	r := newIMECaptureRelay(token, original, func() bool { return true }, func(fn func()) { fn() })
	r.panel = func() { open = false }
	r.released = func() bool { return true }
	r.sourceEOF = true
	r.sink.Arm()
	r.interrupt()
	<-r.Done()

	// Represent a late producer commit to the editor after the slot lost focus.
	original.writes = append(original.writes, "synthetic final")
	got := r.Settle("synthetic final", textoutput.DictationRelayDelivery{Allowed: true})
	if got.Delivered || got.Text != "synthetic final" || got.Observed || len(original.writes) != 1 {
		t.Fatalf("recovery was expected to preserve one external edit and the local transcript, got %+v (%d editor edits)", got, len(original.writes))
	}
}

type captureTargetWithOriginalCommit struct {
	*captureTestTarget
	original string
}

func (t *captureTargetWithOriginalCommit) ObserveOriginalCommit() string { return t.original }
func (*captureTargetWithOriginalCommit) CanObserveOriginalCommit() bool  { return true }

func TestIMECaptureKeepsInputMethodCommitAlreadyInOriginalField(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		late, stopped, keyboardToggle bool
	}{
		{name: "before automatic fallback"},
		{name: "receiver stopped with a confirmed original", stopped: true},
		{name: "keyboard toggle stopped without a finish tap", stopped: true, keyboardToggle: true},
		{name: "while automatic fallback runs", late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := xiaomiRouteSessionToken(t, 1)
			const original = "输入法已提交的整句"
			open := true
			target := &captureTargetWithOriginalCommit{captureTestTarget: &captureTestTarget{open: &open}, original: original}
			r := newIMECaptureRelay(token, target, func() bool { return true }, func(fn func()) { fn() })
			r.panel = func() { open = false }
			p := &historyPress{token: token, id: "capture", text: true, capture: r, relay: r}
			p.released.Store(true)
			r.released = p.released.Load
			if tc.keyboardToggle {
				p.source.system = &systemMicRoute{}
				p.source.connection = &liveAudioConnection{}
				r.interrupted = true
			} else {
				r.finishState = imeFinishSubmitted
			}
			r.sink.Arm()
			s := &shell{relayPress: p}
			s.preferencesState.value.KeepDictationText = true
			transcriptions := 0
			wantTranscriptions := 0
			if tc.late {
				target.original = ""
				wantTranscriptions = 1
			}
			s.relayTranscriber = func(context.Context, int, []int16) (dictationFinal, error) {
				transcriptions++
				target.original = original
				return dictationFinal{text: "备用稿"}, nil
			}
			posts := make(chan func(), 1)
			completion := audiosession.Completion{
				Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true,
				Recording: &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: []int16{1, 2}, Status: audiosession.PCMHistoryComplete},
			}
			if tc.stopped {
				completion.Event, completion.Err = bridge.SourceFailed(token), errCompatReceiverStopped
			}
			s.settleAudioRelay(p, completion, func(apply func()) { posts <- apply })
			r.Stop()
			select {
			case apply := <-posts:
				apply()
			case <-time.After(dictationCommitWindow + time.Second):
				t.Fatal("original edit was not settled")
			}
			if transcriptions != wantTranscriptions || len(target.writes) != 0 || s.uninsertedDictation != "" ||
				p.pendingFinal.text != original || p.pendingFinal.source != dictationhistory.TranscriptSourceObservedEditor {
				t.Fatalf("existing original was not preserved: recognitions=%d, writes=%v, final=%+v, copy=%q", transcriptions, target.writes, p.pendingFinal, s.uninsertedDictation)
			}
		})
	}
}

func TestIMECaptureEmptyDeadlineReplaysCompleteRecording(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		marked, lostContext, moved               bool
		fallbackDisabled, unknown, changedAtBind bool
	}{
		{name: "empty"},
		{name: "no original readback", unknown: true},
		{name: "original changed while binding", changedAtBind: true},
		{name: "marked only", marked: true},
		{name: "silent context loss", lostContext: true},
		{name: "original editor moved", moved: true},
		{name: "automatic fallback off", fallbackDisabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := xiaomiRouteSessionToken(t, 1)
			open := true
			target := &captureTestTarget{open: &open, unchanged: !tc.unknown}
			r := newIMECaptureRelay(token, target, func() bool { return true }, func(fn func()) { fn() })
			p := &historyPress{token: token, id: "capture", text: true, capture: r, relay: r}
			p.released.Store(true)
			r.released = p.released.Load
			r.finishState = imeFinishSubmitted
			r.panel = func() { open = false }
			r.sink.Arm()
			if tc.marked {
				r.sink.SetMarkedText(nil, "synthetic draft", ui.TextInputRange{})
			}
			s := &shell{relayPress: p}
			finalTarget := &captureFinalTestTarget{}
			r.ownsKeyboard = func() bool { return open && !tc.lostContext }
			if tc.moved {
				target.focusErr = textoutput.ErrTargetChanged
			}
			r.recoverySink = s.ownedDictationDelivery(r, func() (finalDictationTarget, error) {
				if open {
					t.Fatal("delivery bound before keyboard handoff")
				}
				if tc.changedAtBind {
					target.unchanged = false
				}
				return finalTarget, nil
			})
			s.preferencesState.value.KeepDictationText = true
			s.preferencesState.value.DisableDictationFallback = tc.fallbackDisabled
			s.relayTranscriber = func(_ context.Context, _ int, _ []int16) (dictationFinal, error) {
				if tc.fallbackDisabled {
					t.Error("disabled automatic fallback invoked the Apple recognizer")
				}
				return dictationFinal{text: "synthetic recovered text", recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
			}
			post := make(chan func(), 1)
			s.settleAudioRelay(p, audiosession.Completion{
				Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true,
				Recording: &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: []int16{1, 2}, Status: audiosession.PCMHistoryComplete},
			}, func(fn func()) { post <- fn })
			r.stop(true) // The same close used when the final-event deadline expires.
			select {
			case fn := <-post:
				fn()
			case <-time.After(time.Second):
				t.Fatal("settlement did not finish")
			}
			if got := s.completeAudioRelay(p, dictationFinal{text: "duplicate"}, true, false); got != relaySuperseded {
				t.Fatalf("second settlement = %v", got)
			}
			var wantWrites []string
			var wantCopy string
			wantDelivery := !tc.changedAtBind && !tc.unknown && !tc.lostContext && !tc.moved && !tc.fallbackDisabled
			wantSource := dictationhistory.TranscriptSourceFallback
			if tc.fallbackDisabled {
				wantSource = ""
			} else if wantDelivery {
				wantWrites = []string{"synthetic recovered text"}
			} else {
				wantCopy = "synthetic recovered text"
			}
			if p.pendingFinal.source != wantSource ||
				s.uninsertedDictation != wantCopy || len(target.writes) != 0 || open ||
				!slices.Equal(finalTarget.writes, wantWrites) || finalTarget.closed != (wantDelivery || tc.changedAtBind) {
				t.Fatalf("final=%+v copy=%q origin writes=%v delivery writes=%v closed=%t open=%v",
					p.pendingFinal, s.uninsertedDictation, target.writes, finalTarget.writes, finalTarget.closed, open)
			}
		})
	}
}

type captureSegmentTarget struct {
	*captureTestTarget
	field, bound string
	binds        int
}

func (d *captureSegmentTarget) BindCommitFocus() error {
	d.bound = d.field
	d.binds++
	return nil
}

func (d *captureSegmentTarget) InsertFinalWithClipboardGuard(text string, keep bool, allowed func() bool, guard *textoutput.ClipboardGuard) (bool, error) {
	if d.bound != d.field {
		return false, textoutput.ErrTargetChanged
	}
	return d.captureTestTarget.InsertFinalWithClipboardGuard(text, keep, allowed, guard)
}

func TestIMECaptureUsesLastNativeSegmentFocus(t *testing.T) {
	for _, tc := range []struct {
		name             string
		move, superseded bool
	}{
		{name: "two post-release segments"},
		{name: "another edit target after final", move: true},
		{name: "superseded press", superseded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open, released := true, false
			target := &captureSegmentTarget{captureTestTarget: &captureTestTarget{open: &open}, field: "A"}
			r := newIMECaptureRelay(xiaomiRouteSessionToken(t, 1), target, func() bool { return true }, func(fn func()) { fn() })
			defer r.Close()
			r.released = func() bool { return released }
			r.panel = func() { open = false }
			r.ownsKeyboard = func() bool { return open }
			r.sink.Arm()
			r.sink.ReplaceText(nil, "前")
			released = true
			r.finishState = imeFinishInFlight
			r.sink.ReplaceText(nil, "中")
			r.finishState = imeFinishSubmitted
			target.field = "B"
			r.sink.ReplaceText(nil, "后")
			if target.binds != 2 || target.bound != "B" || len(target.writes) != 0 {
				t.Fatal("incorrect focus binding or early write")
			}
			r.sourceEOF = true
			r.stop(true)
			if tc.move {
				target.field = "C"
			}
			r.current = func() bool { return !tc.superseded }
			got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true})
			if got.Delivered != (!tc.move && !tc.superseded) || got.Text != "前中后" || got.Delivered && !slices.Equal(target.writes, []string{"前中后"}) || !got.Delivered && len(target.writes) != 0 {
				t.Fatalf("got=%+v writes=%v", got, target.writes)
			}
		})
	}
}

func TestIMECaptureScopesRelayOptionsToExperimentAndTool(t *testing.T) {
	s := &shell{}
	for _, tool := range []string{wetypeVoiceToolID, "voice-doubao", appleSpeechToolID, openAISpeechToolID} {
		for _, enabled := range []bool{false, true} {
			for _, failed := range []bool{false, true} {
				s.preferencesState.value.ExperimentalIMECapture = enabled
				s.preferencesState.loadFailed = failed
				options := s.imeRelayOptions(tool)
				if options.ClearStaleMarkedText != (enabled && !failed && tool == wetypeVoiceToolID) || options.RecoverAcrossEditors != (enabled && !failed && tool == "voice-doubao") {
					t.Fatalf("tool=%s enabled=%v failed=%v got=%+v", tool, enabled, failed, options)
				}
			}
		}
	}
}

func TestIMECaptureSlotRequiresPressClipboardGeneration(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	open := false
	target := &captureTestTarget{open: &open, paste: true}
	r := newIMECaptureRelay(token, target, func() bool { return true }, func(f func()) { f() })
	p := &historyPress{token: token, capture: r, relay: r, clipboardGuard: &textoutput.ClipboardGuard{}}
	s := &shell{relayPress: p, clipboardPress: p}
	r.released = func() bool { return true }
	r.sourceEOF, r.finishState = true, imeFinishSubmitted
	r.sink.Arm()
	r.sink.ReplaceText(nil, "槽稿")
	r.Stop()
	if got := s.completeAudioRelay(p, dictationFinal{}, true, false); got != relayAvailableToCopy || len(target.writes) != 0 || s.uninsertedDictation != "槽稿" {
		t.Fatalf("outcome=%v writes=%v manual=%q", got, target.writes, s.uninsertedDictation)
	}
}
