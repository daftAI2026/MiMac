# Recording prompt adapter

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- The adapter checks the same layer, geometry, dialog role, writable position and two static children before parking. Rejections use the same predicates as eligibility.
- `presentation.go` supplies fixed candidate categories to the [shared window lease](../windowlease/CLAUDE.md). The trace excludes titles, identifiers and accessibility values.
- `presentation_test.go` checks eligible windows and rejection categories.
