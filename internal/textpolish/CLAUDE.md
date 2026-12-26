# 单句听写润色

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

本包以单句或同一代次的累计确认稿产生候选。宿主确认来源、结束、保护状态、目标、模型和本次授权，冻结输入，持有原稿并负责撤权取消和最终取舍。包内没有发布、历史、剪贴板、音频、词库读取或后台队列。取消不能撤回已发送的字节。

## 文件与边界

- [adapter.go](adapter.go) 定义 `Polisher.Polish`、`Request`、`Response`、`Mode` 和 `Status`。调用期间不得修改术语切片。仅 `StatusAccepted` 且错误为空时可读候选。前置或护栏拒绝为 `StatusRejected`，传输、协议或取消失败为 `StatusFailed`。两者均返回错误和空候选，父上下文取消优先。
- [turns.go](turns.go) 的多轮接口仅供实验。每轮核授权，只发新增后缀和历史对话，前轮的术语字段不沿用。仅回环可处理录音中候选。远端逐轮显式确认已经停止，并复核当前出口策略。Final 核整句，不发送空尾。调用方在撤权、换代或退出时 Cancel。无生产调度。
- [prompt.go](prompt.go) 只编码固定指令、完整原稿和本句逐字命中的术语，最多 16 项，每项 128 字节。正文至多 1024 个 Unicode 码点，整包至多 16 KiB。超限直接拒绝。模型端必须支持显式关闭思考，固定单路生成，上限 1536 个输出 token。
- [openai_client.go](openai_client.go) 由 `NewClient(Config)` 绑定完整的 `/chat/completions` 路径、模型和凭据。默认关闭，未知模式拒绝。逐次确认可用两种后端。自动本机仅允许显式启用的 HTTP 字面回环地址 `127.0.0.1` 或 `::1`，自动云端仅允许公网 HTTPS 443。各模式均需独立的本句授权。宿主在配置或凭据变化时取消旧调用并换客户端。一次 HTTP/1.1 短连接 POST，无代理、重定向、重放或跨端点回退。调用受父上下文与 8 秒上限约束，关闭响应体后才返回。
- [completion.go](completion.go) 校验至多 64 KiB 的完整响应，默认 JSON。显式 `Stream` 才接受 SSE，整流在本次调用内私有缓冲。固定模型、首帧助手角色、唯一零号候选、非空正文和唯一 `stop` 均须成立。SSE 额外要求一致的请求 ID、完整事件边界、最终 `[DONE]` 与正常收尾。禁止工具、推理、混流、截断及部分结果。
- [guard.go](guard.go) 的 `ValidateCandidate` 独立校验可见性、受保护片段、否定、问答和改动量。按码点对齐，只允许有限标点与空格变更。短于 12 个码点至多两次编辑，其余新增、删除和总改动分别最多 20%、25%、30%。替换同时计入增删。启发式检查可能拒绝合理改写，无法证明语义等价。

## 本机验证

- [openai_client_test.go](openai_client_test.go) 验证成功、零请求、端点策略、重定向、重试、注入隔离与取消断连。
- [turns_test.go](turns_test.go) 验累计前缀、多轮协议、撤权、停前零外发、尾句与取消。
- [completion_test.go](completion_test.go) 回放 JSON 与 SSE 正反控，覆盖混流、重复键、推理、工具、截断和丢尾。
- [guard_test.go](guard_test.go) 同时验证纯函数与适配器的拒绝结果、保护片段、语义及编辑阈值。
- 运行 `GOWORK=off go test -race -v ./internal/textpolish/...` 和 `GOWORK=off go vet ./internal/textpolish/...`。仅使用合成数据和回环服务。宿主链路、真实模型、独立授权和现场资源验收另行进行。
