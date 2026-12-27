# Audio session runtime

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `runtime.go` owns resources until Close succeeds. Stop has a two-second device budget. Once Stop returns, a pending sink handshake can prevent a full FIFO from observing EOF. Its remaining opening allowance ends at sink startup completion. Stop and EOF together start the separate playout and drain deadline.
- `pcm_reader.go` owns the only Read loop. Direct routes with ReadyOnPCM emit SourcePrepared once on the first nonempty block for the admitted token. An empty end fails. Sink writes await both Core and sink readiness. Receiver-controlled routes keep their receiver check.
- [Host integration](../../cmd/mimac/sysmic_direct_test.go) checks release before startup, delayed acknowledgement, exact sample order, cancellation and failed cleanup.

Explicit audio retention can opt into a 40 MiB mono PCM attachment. Recovery-only sessions and temporary relay use retain the 16 MiB ceiling. The source owns the buffer until completion transfers it to the history worker. Overflow discards the attachment without changing recognition.
