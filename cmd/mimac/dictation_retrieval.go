// [INPUT] A user command bound to the current unsent dictation.
// [OUTPUT] One new insertion at the user's current focus or a copy-only result.
// [POS] Menu recovery, separate from automatic delivery and history settlement.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"os"

	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
)

func (s *shell) currentTrayDictation(r trayRetrieval) bool {
	now := s.trayRetrieval()
	return !s.closing && r.currentLen != 0 && now.slot == r.slot && now.current == r.current && now.currentLen == r.currentLen &&
		(now.notice == "" || now.receipt == r.receipt)
}

// The original recognition and write lease are finished. Only an explicit
// click can bind a new destination. Never capture the transcript in the menu.
func (s *shell) insertUnsent(r trayRetrieval, insert func(string, func() bool) error) {
	if !r.slot.canInsert || !s.currentTrayDictation(r) {
		return
	}
	s.uninsertedReceipt.canInsert = false
	r.slot.canInsert = false
	active := s.desktopPress
	valid := func() bool {
		return active == s.desktopPress && (active == nil || !active.revoked.Load()) && s.currentTrayDictation(r)
	}
	err := insert(s.uninsertedDictation, valid)
	if !valid() {
		return
	}
	s.clearDictationDeliveryNotice()
	switch textoutput.DictationDeliveryStatus(err) {
	case textoutput.DeliveryConfirmedInserted:
		s.rememberDictationCopy(bridge.SessionToken{}, "", dictationNoDelivery)
	case textoutput.DeliverySentUnverified:
		s.uninsertedReceipt.delivery = dictationSentUnverified
		s.showDictationDeliveryNotice(r.slot.token, "已发送，请先核对原窗口")
	case textoutput.DeliveryClipboardRestoreFailed:
		s.uninsertedReceipt.delivery = dictationClipboardRestoreFailed
		s.showDictationDeliveryNotice(r.slot.token, "请核对输入和剪贴板")
	default:
		s.showDictationDeliveryNotice(r.slot.token, "未写入，可复制听写")
	}
	s.updateTrayMenu()
}

func insertAtCurrentFocus(text string, valid func() bool) error {
	guard := textoutput.NewClipboardGuard(valid, nil).Recovery()
	target, err := textoutput.CaptureDirectFinalDeliveryTarget()
	if err != nil {
		return err
	}
	defer target.Close()
	if target.CapturedProcessID() == int32(os.Getpid()) {
		return textoutput.ErrNoInsertionTarget
	}
	_, err = target.InsertFinalWithClipboardGuard(text, false, guard)
	return err
}
