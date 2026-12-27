// [INPUT] Direct settlement, repeated sentences and expired delivery notices.
// [OUTPUT] One manual copy bound to the original receipt, without a second post.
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
