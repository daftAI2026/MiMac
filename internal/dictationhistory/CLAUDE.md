# Dictation history

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- [store.go](store.go) commits a private directory per press. The host history worker serializes mutations. The store lock covers identity checks and atomic writes. Whole-record deletion and retention remove all attachments. Audio-only eviction keeps the text and original outcome.
- [record.go](record.go) keeps the strict v1 `record.json` shape. The comparable `Outcome` is excluded from JSON and from manual snapshot equality. Metadata and audio identity still guard transcript replacement. Only an accepted editor observation resolves an unobserved IME warning.
- [outcome.go](outcome.go) reads one optional `outcome.json` object of at most 1024 bytes, mode 0600 under a 0700 directory. Version 1 binds the original ID and normalized start time. Only enumerated reason, delivery and detail values are accepted. Never persist free text, native errors, targets or credentials. Missing, corrupt, linked or newer files leave the row readable.
- `Save` stages known facts with the primary record. `ErrOutcomeNotSaved` means the primary commit succeeded. `UpdateOutcome` fills missing fields on an existing matching press and rejects conflicting terminal facts. Neither duplicate receipts nor optional failures trigger another save or send.
- [index.go](index.go) orders by start time and ID. Backfill reads primary metadata only. Pagination looks ahead by key and reads outcomes only for returned rows. [outcome_test.go](outcome_test.go) covers compatibility, corruption, concurrent receipts, observation precedence and retention.
