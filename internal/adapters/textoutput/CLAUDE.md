# Direct final delivery on macOS

- [普通输入法观察](relay.go)在按下时固定进程代次、窗口与硬件计数。工作线程采到首帧后在[应用对象](relay_darwin.go)注册值、选区、焦点和销毁通知，注册失败保留原轮询。回调仅合并信号，工作线程在 Done 前撤销订阅，宿主结算后 Close 释放字段、编辑根和按次锚。
- [历史差分](relay_history.go)按原选区核对 UTF-16 两端、光标与组字。失效叶只在同窗同进程且仍能证明同一编辑根时重取。清空或离框可保留最后已核对的候选，输入竞争和冲突撤销候选。HistoryOnly 不授权补贴、复制或清理组字。[失效回归](relay_expiry_test.go)与[原生通知回归](relay_history_darwin_test.go)分别核对归属和释放。

- [原框核验](ime_capture.go) 只在原编辑器仍聚焦、可读、无组合态且正文、选区及硬件输入计数与基线一致时确认未写入。槽稿重绑短期目标后继续使用按下时的严格剪贴板保护。[回归](ime_capture_test.go)覆盖重绑期间复制与原框证据丢失。
- `native_darwin.go` binds the frontmost PID, process start and focused window at finalization. `direct_budget_darwin.go` shares one 250 ms deadline, input counters and one focus refetch across capture and delivery. `direct_metadata_darwin.go` batches focused-leaf metadata (`AXWindow`, `AXEditableAncestor`, one-shot `AXSelectedTextRange`/`AXSelectedTextMarkerRange`) and fresh application anchor/focus queries via `AXUIElementCopyMultipleAttributeValues`, reusing equivalent (`CFEqual`) node metadata only within one synchronous pass.
- `direct_rebuild_darwin.go` runs the same capability probe on both attempts. An invalid leaf or parent before selection binding permits a fresh probe on the same control. A different leaf requires independent AX invalidation of the original leaf. A missing optional editable ancestor alone cannot identify a focus change. Conflicting live editors and unknown predecessor identity block replacement. Each attempt owns its roots and marker. Failure releases the candidate, success releases the discarded references.
- `constrained_paste_darwin.go` still requires an independently focused, unprotected editor ancestor when an editable wrapper lacks protection evidence. Static text still needs its active editable root.
- From selection capture onward, retain the field and selection evidence. `responder_darwin.go` revalidates PID paste at capture, before borrowing and before posting.
- `before_borrow` and `before_post` use the original shared 250 ms budget and one read retry across focus and selection checks. The legacy same-leaf range gap may retain its frozen value only on the already proven concrete-editor path, and it stays paste-only. A range first adopted during capture may reread only the same frozen UTF-16 range on the same leaf and same root. A static child may reread only with the same leaf and same nonzero active editor root in the bound window, after leaf and root protection checks. These newer paths reject a persistent missing range and never retain the old CF value. An existing marker must still be present and equal, with no marker retry. Root, range source, identity or input changes, AX errors, and exhausted budget block delivery. Capture and empty-field checks stay strict.
- Independent flags preserve range adoption, control changes, root requirements and legacy gaps. A safe range adoption cannot clear earlier changed-control history. The fixed diagnostics report the gap skip, paste-only reason, range source, leaf/root equality, and reread result without AX references, coordinates, or text.
- `paste_darwin.go` respects the clipboard lease and newer copies. Never retry a possible write.
- `direct_rebuild_darwin_test.go` covers invalid nodes and refusals. Run the [host matrix](../../../script/README_acceptance.md#直连听写与真实输入框) for actual edits, adjacent controls and history.

- 最后一次焦点检查后紧贴发键复核剪贴板租约。外部输入法未决时，恢复路径从原句取得剪贴板代次，换代后只保留手动取回。完整宿主夹具在最后一次检查期间插入新复制，核对零发键、原样保留和历史记录。

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
