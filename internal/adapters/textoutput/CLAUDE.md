# Direct final delivery on macOS

- `native_darwin.go` binds the frontmost PID, process start and focused window at finalization. `direct_budget_darwin.go` shares one 250 ms deadline, input counters and one focus refetch across capture and delivery.
- `direct_rebuild_darwin.go` runs the same capability probe on both attempts. An invalid leaf or parent before selection binding permits a fresh probe on the same control. A different leaf requires independent AX invalidation of the original leaf. A missing optional editable ancestor alone cannot identify a focus change. Conflicting live editors and unknown predecessor identity block replacement. Each attempt owns its roots and marker. Failure releases the candidate, success releases the discarded references.
- `constrained_paste_darwin.go` still requires an independently focused, unprotected editor ancestor when an editable wrapper lacks protection evidence. Static text still needs its active editable root.
- From selection capture onward, retain the field and selection evidence. `responder_darwin.go` revalidates PID paste at capture, before borrowing and before posting.
- Only `before_borrow` and `before_post` on a direct PID paste can tolerate a missing locked range or marker. Recheck the absent attribute once within the original budget on the same concrete focused editor, with unchanged input counters and fresh protection checks. If still absent, retain the original evidence through posting and disable Unicode fallback. Any observed difference, AX failure, changed identity or input blocks this exception. Capture, empty-field checks and native replacements stay strict.
- `paste_darwin.go` respects the clipboard lease and newer copies. Never retry a possible write.
- `direct_rebuild_darwin_test.go` covers invalid nodes and refusals. Run the [host matrix](../../../script/README_acceptance.md#直连听写与真实输入框) for actual edits, adjacent controls and history.

[PROTOCOL] Update this map and the host delivery diagram when capture ownership or retry boundaries change.
