// [INPUT] Direct settlement, repeated sentences and expired delivery notices.
// [OUTPUT] Separate explicit insertion of blocked results from copy-only receipts.
// [POS] Tests for the tray's existing current transcript slot.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"testing"

	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

func TestRecoveryAfterNoticeExpires(t *testing.T) {
	s := &shell{}
	sends, copies := 0, 0
	s.clipboardWrite = func(text string) error {
		copies++
		if text != "重复一句" {
			t.Fatal(text)
		}
		return nil
	}
	var old func()
	for i, tc := range []struct {
		err   error
		label string
	}{
		{textoutput.ErrFocusedElementChanged, "复制未写入的听写"},
		{textoutput.ErrSelectionChanged, "复制未写入的听写"},
		{textoutput.ErrSentUnverified, "复制待核对的听写"},
		{textoutput.ErrSentUnverified, "复制待核对的听写"},
	} {
		token := xiaomiRouteSessionToken(t, uint64(i+1))
		press := &historyPress{token: token}
		press.released.Store(true)
		c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "重复一句"}}
		for range 2 {
			s.finishDictationOutputWithTrace(token, press, c, func(bridge.SessionToken, string) (bool, error) {
				sends++
				return false, tc.err
			}, nil)
		}
		s.clearDictationDeliveryNotice()
		if old != nil {
			old()
			if copies != 0 || s.uninsertedDictation == "" {
				t.Fatal("stale menu consumed a later press")
			}
		}
		items := s.trayRetrievalItems(s.trayRetrieval())
		if len(items) != 1 {
			t.Fatalf("unexpected copy menu length %d", len(items))
		}
		if items[0].Label != tc.label {
			t.Fatalf("press %d: lost recovery status after notice expired: %+v", i+1, *items[0])
		}
		old = func() { items[0].Click(items[0], nil) }
	}
	old()
	old()
	if sends != 4 || copies != 1 || s.trayRetrieval() != (trayRetrieval{}) {
		t.Fatal(sends, copies)
	}
}

func TestTrayOffersInsertionOnlyForUnsentText(t *testing.T) {
	for _, tc := range []struct {
		err    error
		insert bool
	}{
		{textoutput.ErrSelectionChanged, true},
		{textoutput.ErrFocusedElementChanged, true},
		{textoutput.ErrSentUnverified, false},
		{textoutput.ErrInsertionUnconfirmed, false},
		{textoutput.ErrClipboardRestoreFailed, false},
		{textoutput.ErrSecureInput, false},
		{textoutput.ErrPermissionDenied, false},
	} {
		s := &shell{}
		token := xiaomiRouteSessionToken(t, 1)
		p := &historyPress{token: token, direct: true}
		p.released.Store(true)
		s.desktopPress = p
		c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "未送达的短句"}}
		s.finishDictationOutputWithTrace(token, p, c, func(bridge.SessionToken, string) (bool, error) { return false, tc.err }, nil)
		s.clearDictationDeliveryNotice()
		for i := 0; i < 2; i++ {
			menu := s.trayRetrievalItems(s.trayRetrieval())
			insert := len(menu) > 0 && menu[0].Label == "插入到当前光标"
			if insert != (tc.insert && i == 0) || len(menu) == 0 || len(menu) > 2 || len(menu) == 2 && !insert {
				t.Errorf("err=%v after revoke=%d items=%d insert=%t", tc.err, i, len(menu), insert)
			}
			s.revokeVoiceDesktop()
		}
	}
}

func TestUnsentMenuConsumption(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want dictationDelivery
	}{
		{"confirmed", nil, dictationNoDelivery},
		{"unverified", textoutput.ErrSentUnverified, dictationSentUnverified},
		{"restore", textoutput.ErrClipboardRestoreFailed, dictationClipboardRestoreFailed},
		{"blocked", textoutput.ErrSelectionChanged, dictationAvailableToCopy},
		{"superseded", nil, dictationAvailableToCopy},
		{"revoked", nil, dictationAvailableToCopy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{}
			token := xiaomiRouteSessionToken(t, 1)
			s.desktopPress = &historyPress{token: token}
			s.rememberDictationCopy(token, "同一句", dictationAvailableToCopy)
			s.uninsertedReceipt.canInsert = true
			old := s.trayRetrieval()
			calls := 0
			insert := func(text string, valid func() bool) error {
				calls++
				if text != "同一句" || !valid() || s.uninsertedReceipt.canInsert {
					t.Fatalf("invalid manual target or receipt")
				}
				switch tc.name {
				case "superseded":
					s.rememberDictationCopy(xiaomiRouteSessionToken(t, 2), text, dictationAvailableToCopy)
					s.uninsertedReceipt.canInsert = true
					if valid() {
						t.Fatal("old grant survived a new slot")
					}
				case "revoked":
					s.revokeVoiceDesktop()
					if valid() {
						t.Fatal("old grant survived cancellation")
					}
				}
				return tc.err
			}
			s.insertUnsent(old, insert)
			s.insertUnsent(old, insert)
			if calls != 1 || s.uninsertedReceipt.delivery != tc.want || s.uninsertedReceipt.canInsert != (tc.name == "superseded") || (s.uninsertedDictation == "") != (tc.want == dictationNoDelivery) {
				t.Fatal(calls, s.uninsertedReceipt)
			}
		})
	}
}
