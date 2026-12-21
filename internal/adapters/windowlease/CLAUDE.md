# Shared window lease

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `Baseline` and `HiddenBaseline` keep window identity, geometry, focus, and write checks. Candidate diagnostics run alongside those checks and never broaden eligibility.
- `WithTiming` scopes diagnostics to one discovery. Candidate IDs stay in memory only for deduplication. Traces expose only a count, fixed rejection categories, and elapsed microseconds.
- Adapters can pass a `CandidateClassifier` through the context. Only candidates rejected by an adapter predicate use that classifier. Unknown or missing categories become `other`.
- The fixed rejection categories are `geometry`, `layer`, `children`, `identity`, `capability`, `visibility`, `ambiguous`, and `other`.
