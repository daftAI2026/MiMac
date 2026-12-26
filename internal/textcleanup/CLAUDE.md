# 本地定稿清理

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

## 边界与入口

本包只计算候选。调用方冻结一次按压的策略、原文、语言与词表，负责授权、取消、选择正文和唯一投递。本包不持有设备、目标、历史或剪贴板，不加载模型，不联网，不记录正文。调用方不得将建议或失败原因当成写入指令。

- [processor.go](processor.go) 定义 `Request`、`Policy`、`Result` 和六种状态。`Process(r)` 只运行确定性规则。总开关关闭、无规则、空白、无效 UTF-8 或超过 16 KiB 时原样旁路。候选不得超过 16 KiB 或原字节数的两倍。仅接受再过一遍规则仍保持不变的候选，链和环整体退回。
- [protect.go](protect.go) 用 `FreezeTerms` 复制字面保护词。按字节合并代码、地址、路径、标识符、版本、前导零编号、否定及保护词区间。未闭合反引号锁定整句。
- [alias.go](alias.go) 用 `FreezeAliases` 建立只读前缀树。总开关开启后按原文整词、大小写敏感、左起最长匹配。源为单空格分隔的 ASCII 字母词。`AliasExact` 只允许同一字母序列恢复大小写、空格、点或连字符。`AliasSuggest` 只返回原稿 UTF-8 字节半开区间和建议目标。无效项忽略，同源冲突保留原文。
- [spacing.go](spacing.go) 按 `MixedSpacing` 在未保护的汉字与拉丁字母或十进制数字交界处插入半角空格，保留全部已有空白。
- [filename.go](filename.go) 按 `Filenames` 优先识别完整拼读句，保留引导和句末标点。仅接受“文件名”“文件名为”“保存为”、1 至 32 个 ASCII 字母和 `sh/go/py/txt/ts` 后缀，各段以单个空格分隔。只还原字面点号。
- [plugin.go](plugin.go) 的 `ProcessWithPlugin(ctx, r, p)` 仅为显式启用 `EnglishTagger` 的英语请求调用插件。接受 `en` 或两字母地区变体，含中日韩文字或语言未明时只走规则。适用但未热或缺失则直接回原文。插件适配器负责非阻塞热态查询、独占租约、响应取消与回收。插件只收到预算上下文和候选字符串，返回删除标签。共用父截止与 25 毫秒中较早者，迟到结果无采纳路径。Go 无法强停忽略取消的适配器。
- [safety.go](safety.go) 独立检查删除范围、词界、比例和风险。空标签表示保留。只开放整词 `um`、`uh`，最多两处且不超过词数三分之一。保护句、含否定或数字的句子、已有规则改动或建议的句子均禁删。超时、取消、异常和否决整句回原稿，清空变更记录。调用方仍须丢弃已撤销会话的结果。

## 验证

[processor_test.go](processor_test.go) 覆盖规则、快照并发和固定点模糊测试。[plugin_test.go](plugin_test.go) 使用本地替身和标准库虚拟时钟验证语言门、预算、迟到回执、回滚与安全否决。测试不启动应用或真实插件。

```sh
GOWORK=off go test -race -v ./internal/textcleanup/...
GOWORK=off go vet ./internal/textcleanup/...
```
