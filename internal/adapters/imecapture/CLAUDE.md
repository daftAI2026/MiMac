# 输入法接收槽

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- [接收槽](sink.go) 由窗口所属线程维护，按 UTF-16 选区替换文档并收集已确认片段。只有已启用且仍有效、没有标记文本、非空并全部确认的文档才返回 `Complete`。
- [回归](sink_test.go) 覆盖空槽、空回调、清空文档、组合态、范围替换和容量上限。原框核验由[文本适配器](../textoutput/ime_capture.go)负责，[宿主](../../../cmd/mimac/ime_capture.go)决定本次是否交付。
