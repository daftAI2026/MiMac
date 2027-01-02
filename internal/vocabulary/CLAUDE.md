# Vocabulary

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

## Ownership and data flow

The host opens one Store per identity on a worker, using an absolute private directory under a trusted configuration parent. The host owns user confirmation, protected approval storage, session consent, endpoint identity and cancellation. This package starts no goroutines, watchers, timers or network requests. Release a view by dropping the reference when its press ends.

- [schema.go](schema.go) defines Document, Project, Entry and Replacement. Validate checks every global plus single-project combination. The initial in-memory revision is zero. Persisted revisions start at one.
- [decode.go](decode.go) reads strict JSON with Go 1.27. Legacy v1 entries missing enabled are enabled. Legacy off maps to none. New writes include enabled and use none, suggest or exact.
- [unicode.go](unicode.go) and [unicode_data.go](unicode_data.go) check NFC and compute collision keys. The tables contain Unicode 17 canonical composition pairs excluding Hangul, non-NFC ranges, nonzero combining classes and multi-rune case folds. Keep these aligned with the Go Unicode version. No normalization changes the spelling sent to an engine.
- [files.go](files.go) locks the private directory across writers, checks owner, mode and link count, bounds descriptor reads and replaces files with sync, rename, directory sync and readback. The directory is 0700 and files are 0600.
- [store.go](store.go) publishes after successful validation and persistence. Edit a Snapshot and call Save with its original revision only after explicit host approval. CommitProposal and Undo use the same transaction. Undo advances the revision and intersects sensitive grants. The previous snapshot is retained for recovery.
- [proposal.go](proposal.go) stages JSON, one selected regular file or plain text. Show the detached PreviewDiff, including the untrusted source. Discard the stage when its review expires or closes. Only explicit acceptance calls CommitProposal. Imports cannot set policy. Aliases produce suggestions and plain terms produce local hints. Imports leave the master switch unchanged.
- [view.go](view.go) precomputes the selected order. Freeze() uses the saved activeProject. Freeze(Global) selects global alone and Freeze("project:demo") includes global after project terms. A press keeps the same pointer, including nil, for its lifetime. Entries returns deep copies.
- [compiler.go](compiler.go) compiles whole standard terms until the first budget miss. CompileLocalPrompt uses LF and at most 128 bytes for the eight-term bundled prompt. CompileLocalContext prepares a separate whole-word prefix for capable local adapters. Each adapter applies its negotiated term budget. Neither local path grants cloud access. Cloud compilers use at most eight terms. CompileDoubaoCorpusContext uses destination doubao, charges one estimated token per inner JSON byte up to 100 and returns the string for the outer encoder. CompileOpenAIKeywords returns alternative representations. CompileOpenAIFields accounts for an existing prompt within 4096 bytes and emits one representation.

## Failure and approval boundaries

Open reads local hints and downgrades unverified exact and cloud policies. OpenVerified requires a digest previously secured by the host for this identity. A digest read from the same untrusted files cannot establish approval. Serialize any protected receipt update with the host edit. A rejected open returns an error and a read-only Store with nil presses. Snapshot may contain the last valid local preview. On disk conflict reopen and review again. There is no automatic file monitoring.

Immediately before cloud encoding, use FilterCloudAllowed with the frozen and current views and the exact destination. A removed and re-added grant has a new identity. The caller must independently gate session and transport consent, prevent sending on failed revocation, and check actual model capabilities and token limits. Omit empty fields. Suggest and protect are local metadata. The package never edits transcripts or sends requests.

## Verification

[Schema tests](schema_test.go) cover strict decoding, Unicode, scope conflicts and fuzz seeds. [Store tests](store_test.go) exercise competing writers, frozen copies, rollback and damaged files. [Proposal tests](proposal_test.go) exercise review isolation, imports and escalation attempts. [Compiler tests](compiler_test.go) cover budgets, nested JSON, revocation and nil-view allocations.

Run `GOWORK=off go test -race -v ./internal/vocabulary/...` and `GOWORK=off go vet ./internal/vocabulary/...` from the repository root.
