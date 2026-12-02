package textoutput

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"
)

type relayPasteEditor struct {
	relayFixture
	board *pasteBoardFixture
	tx    *pasteTransaction
	text  string
	posts int
}

func (e *relayPasteEditor) same(other relayEditor) bool { return e == other }

func (e *relayPasteEditor) insert(expected relayDocument, text string, keep bool, guard func() bool) (bool, bool) {
	check := func() error {
		if e.doc != expected || !guard() {
			return ErrTargetChanged
		}
		return nil
	}
	err := e.tx.run(e.board, text, keep, check, func() error {
		e.posts++
		e.text += string(e.board.items[0][0].data)
		return nil
	})
	return err == nil, true
}

func TestDictationRelayEndToEndOpaquePasteAcrossTwoPresses(t *testing.T) {
	original := []pasteboardItem{
		{{kind: "public.rtf", data: []byte{0, 7, 1}}, {kind: pasteTextType, data: []byte("原剪贴板")}},
		{{kind: "public.png", data: []byte{3, 1, 4}}},
	}
	board := &pasteBoardFixture{count: 5, items: original}
	firstPosted, releaseFirst := make(chan struct{}), make(chan struct{})
	tx := &pasteTransaction{wait: func() {
		if string(board.items[0][0].data) == "第一句" {
			close(firstPosted)
			<-releaseFirst
		}
	}}
	newOpaqueTarget := func() (*relayTarget, *relayPasteEditor) {
		target := &relayTarget{}
		field := &relayPasteEditor{board: board, tx: tx}
		field.doc.unreadableValue = true
		target.observe(t.Context(), field, false)
		target.observe(t.Context(), field, true)
		return target, field
	}
	healthy, field := newOpaqueTarget()
	if healthy.evidence() != DictationEditorUnobserved {
		t.Fatal("an opaque editor provided false negative evidence")
	}
	if result := healthy.settle("不应重放", true, false, false); result.Delivered || field.posts != 0 || len(board.log) != 0 {
		t.Fatalf("healthy press used paste: %+v", result)
	}

	first, firstField := newOpaqueTarget()
	second, secondField := newOpaqueTarget()
	firstResult, secondResult := make(chan DictationRelayResult, 1), make(chan DictationRelayResult, 1)
	go func() { firstResult <- first.settle("第一句", true, false, true) }()
	select {
	case <-firstPosted:
	case result := <-firstResult:
		t.Fatalf("first press did not post: %+v", result)
	case <-time.After(time.Second):
		t.Fatal("first paste did not reach its read window")
	}
	go func() { secondResult <- second.settle("第二句", true, false, true) }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for tx.queued.Load() == 0 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	queued := tx.queued.Load()
	close(releaseFirst)
	for _, result := range []DictationRelayResult{<-firstResult, <-secondResult} {
		if !result.Delivered || !result.ClipboardHandled || result.Observed {
			t.Errorf("recovered result = %+v", result)
		}
	}
	if queued != 1 || firstField.posts != 1 || secondField.posts != 1 ||
		firstField.text != "第一句" || secondField.text != "第二句" {
		t.Fatalf("delivery: queued=%d first=%q/%d second=%q/%d", queued,
			firstField.text, firstField.posts, secondField.text, secondField.posts)
	}
	if !slices.Equal(board.log, []string{"snapshot", "write", "write", "write", "snapshot"}) || !reflect.DeepEqual(board.items, original) {
		t.Fatalf("clipboard ownership and restoration: operations=%v, clipboard=%v", board.log, board.items)
	}
}
