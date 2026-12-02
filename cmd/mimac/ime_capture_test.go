package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/imecapture"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

type captureTestTarget struct {
	open     *bool
	writes   []string
	focusErr error
	paste    bool
}

func (d *captureTestTarget) CheckFocus() error {
	if *d.open {
		return errors.New("slot still open")
	}
	return d.focusErr
}
func (d *captureTestTarget) InsertFinal(text string, _ bool) (bool, error) {
	if err := d.CheckFocus(); err != nil {
		return false, err
	}
	d.writes = append(d.writes, text)
	return d.paste, nil
}
func (*captureTestTarget) Close() error { return nil }

func TestIMECaptureSettlesOnceAfterCloseAndKeepsToolText(t *testing.T) {
	for _, paste := range []bool{false, true} {
		s := &shell{}
		token := xiaomiRouteSessionToken(t, 1)
		open := true
		target := &captureTestTarget{open: &open, paste: paste}
		s.preferencesState.value.KeepDictationText = true
		id, err := dictationhistory.NewID()
		if err != nil {
			t.Fatal(err)
		}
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
		s.finishIMECaptureShortcut(token)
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
		if err != nil {
			t.Fatal(err)
		}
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
			r := s.tryIMECapture(xiaomiRouteSessionToken(t, 1), func() bool { return true }, func() (imeCaptureTarget, error) {
				return &captureTestTarget{open: &open}, tc.targetErr
			}, func(_ *imecapture.Sink, _ func() bool, _ func()) func() {
				opens++
				if !tc.slotOK {
					return nil
				}
				open = true
				return func() { open = false }
			}, func(f func()) { f() })
			if opens != tc.opens || (r != nil) != tc.slotOK {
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
			d.stageIMECapture = func(token bridge.SessionToken) func() {
				staged = token
				order = append(order, "stage")
				return func() { order = append(order, "retire-unadopted") }
			}
			d.finishIMECaptureShortcut = func(token bridge.SessionToken) { finished = token }
			press, err := bridge.NewPressToken(device, "voice", 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.step(bridge.VoiceBegan(press)); err != nil {
				t.Fatal(err)
			}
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
				if err := d.step(event); err != nil {
					t.Fatal(err)
				}
			}
			if finished != token || len(keys.batches) != 2 {
				t.Fatalf("finished=%v keys=%v", finished, keys.batches)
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
			r.sink.Arm()
			r.sink.ReplaceText(nil, "片段")
			if tc.mark {
				r.sink.SetMarkedText(nil, "未定稿", ui.TextInputRange{})
			}
			r.Stop()
			r.sink.ReplaceText(nil, "已经超时")
			got := r.Settle("", textoutput.DictationRelayDelivery{Allowed: true})
			if got.Text != "" || got.Delivered || len(target.writes) > 0 {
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
	if err := saveHostPreferences(path, pref); err != nil {
		t.Fatal(err)
	}
	reopened, err := readHostPreferences(path)
	if err != nil || !reopened.ExperimentalIMECapture {
		t.Fatalf("preference=%+v err=%v", reopened, err)
	}
}
