// [INPUT] Original press identity and allowlisted history facts.
// [OUTPUT] Optional private outcome, independent of v1 and transcript revisions.
// [POS] Store-locked settlement metadata.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package dictationhistory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	outcomeName     = "outcome.json"
	maxOutcomeBytes = 1024

	ReasonTextNotRetained = "text_not_retained"
	ReasonInterrupted     = "interrupted"
	ReasonCancelled       = "cancelled"
	ReasonTimeout         = "timeout"
	ReasonFailed          = "failed"
	ReasonEmptyFinal      = "empty_final"

	DeliveryBlocked        = "blocked_before_send"
	DeliveryUnverified     = "sent_unverified"
	DeliveryRestoreFailed  = "clipboard_restore_failed"
	DeliveryAvailable      = "available_to_copy"
	DeliveryIMEUnobserved  = "ime_unobserved"
	DetailSelectionChanged = "selection_changed"
)

var (
	// ErrOutcomeNotSaved means Save committed the primary record. Never retry Save.
	ErrOutcomeNotSaved = errors.New("dictationhistory: optional outcome not saved")
	ErrOutcomeConflict = errors.New("dictationhistory: conflicting outcome")
)

type Outcome struct {
	Reason   string `json:"reason,omitempty"`
	Delivery string `json:"delivery,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

func (o Outcome) valid() bool {
	switch o.Reason {
	case "", ReasonTextNotRetained, ReasonInterrupted, ReasonCancelled, ReasonTimeout, ReasonFailed, ReasonEmptyFinal:
	default:
		return false
	}
	switch o.Delivery {
	case "", DeliveryBlocked, DeliveryUnverified, DeliveryRestoreFailed, DeliveryAvailable, DeliveryIMEUnobserved:
	default:
		return false
	}
	return o != (Outcome{}) && (o.Detail == "" || o.Delivery == DeliveryBlocked && o.Detail == DetailSelectionChanged)
}

type outcomeFile struct {
	Version   int       `json:"version"`
	ID        string    `json:"id"`
	StartedAt time.Time `json:"started_at"`
	Outcome
}

func encodeOutcome(r Record) ([]byte, error) {
	if !r.Outcome.valid() {
		return nil, ErrInvalidRecord
	}
	data, err := json.Marshal(outcomeFile{1, r.ID, r.StartedAt, r.Outcome})
	if err != nil || len(data) >= maxOutcomeBytes {
		return nil, ErrInvalidRecord
	}
	return append(data, '\n'), nil
}

func readOutcome(dir string, r Record) (Outcome, error) {
	f, info, err := openPrivateRegular(filepath.Join(dir, outcomeName))
	if errors.Is(err, os.ErrNotExist) {
		return Outcome{}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	defer f.Close()
	if info.Size() <= 0 || info.Size() > maxOutcomeBytes {
		return Outcome{}, ErrInvalidRecord
	}
	data, err := io.ReadAll(io.LimitReader(f, maxOutcomeBytes+1))
	if err != nil || int64(len(data)) != info.Size() {
		return Outcome{}, ErrInvalidRecord
	}
	// Flat, exact keys only. A struct decoder alone accepts duplicate keys,
	// case variants and null strings.
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return Outcome{}, ErrInvalidRecord
	}
	var doc outcomeFile
	fields := map[string]any{"version": &doc.Version, "id": &doc.ID, "started_at": &doc.StartedAt,
		"reason": &doc.Reason, "delivery": &doc.Delivery, "detail": &doc.Detail}
	for dec.More() {
		k, err := dec.Token()
		key, ok := k.(string)
		if err != nil || !ok || fields[key] == nil {
			return Outcome{}, ErrInvalidRecord
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, fields[key]) != nil {
			return Outcome{}, ErrInvalidRecord
		}
		delete(fields, key)
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') || dec.Decode(new(any)) != io.EOF ||
		doc.Version != 1 || doc.ID != r.ID || !doc.StartedAt.Equal(r.StartedAt) || !doc.Outcome.valid() {
		return Outcome{}, ErrInvalidRecord
	}
	return doc.Outcome, nil
}

// UpdateOutcome adds facts only to the original press. Never replace unreadable
// or newer metadata, nor a terminal receipt from an earlier callback.
func (s *Store) UpdateOutcome(id string, startedAt time.Time, patch Outcome) error {
	if s == nil || !patch.valid() || startedAt.IsZero() {
		return ErrInvalidRecord
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.readPrimaryLocked(id)
	if err != nil {
		return err
	}
	if !r.StartedAt.Equal(startedAt) {
		return ErrOutcomeConflict
	}
	dir := filepath.Join(s.root, id)
	old, err := readOutcome(dir, r)
	if err != nil {
		return err
	}
	if patch.Delivery == DeliveryIMEUnobserved && r.editorConfirmed() {
		patch.Delivery = ""
	}
	if patch.Reason == "" {
		patch.Reason = old.Reason
	}
	if patch.Delivery == "" {
		patch.Delivery = old.Delivery
	}
	if patch.Detail == "" {
		patch.Detail = old.Detail
	}
	if old == patch {
		return nil
	}
	if old.Reason != "" && old.Reason != patch.Reason || old.Delivery != "" && old.Delivery != patch.Delivery ||
		old.Detail != "" && old.Detail != patch.Detail {
		return ErrOutcomeConflict
	}
	r.Outcome = patch
	return writeOutcome(dir, r)
}

func writeOutcome(dir string, r Record) error {
	if r.Outcome == (Outcome{}) {
		if err := os.Remove(filepath.Join(dir, outcomeName)); err != nil {
			return err
		}
		return syncDirectory(dir)
	}
	data, err := encodeOutcome(r)
	if err != nil {
		return err
	}
	return writeAtomicFile(context.Background(), filepath.Join(dir, outcomeName), data)
}
