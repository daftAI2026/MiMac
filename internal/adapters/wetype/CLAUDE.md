# Recording prompt adapter

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- Position and application visibility leases retain separate eligibility checks. The adapter reports layer, geometry, role, capability and child mismatches from existing window metadata.
- `presentation.go` supplies fixed candidate categories to the [shared window lease](../windowlease/CLAUDE.md). The trace excludes titles, identifiers and accessibility values.
- `presentation_test.go` checks eligible windows and rejection categories.
