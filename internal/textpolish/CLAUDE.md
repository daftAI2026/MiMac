# 单句听写润色

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

本包以单句或同一代次的累计确认稿产生候选。宿主确认来源、结束、保护状态、目标、模型和本次授权，冻结输入，持有原稿并负责撤权取消和最终取舍。包内没有发布、历史、剪贴板、音频或词库读取。取消不能撤回已发送的字节。

## 文件与边界

- [adapter.go](adapter.go) 定义 `Polisher.Polish`、`Request`、`Response`、`Mode` 和 `Status`。调用期间不得修改术语切片。仅 `StatusAccepted` 且错误为空时可读候选。前置或护栏拒绝为 `StatusRejected`，传输、协议或取消失败为 `StatusFailed`。两者均返回错误和空候选，父上下文取消优先。
- [live.go](live.go) 仅允许显式启用的本机回环客户端。已确认文字严格延长，在累计快照上只保留待发末端索引，单消费者串行处理。[carry.go](carry.go) 可将未完成的尾句留到下一轮。延后模式在录音达到 45 秒后的下一个确认事件启动。未进入多轮时按短稿或整句收尾。只有本机多轮中的完整回复触发内容变化或编辑量超限时，这一轮采用原段，后文沿用实际采用的版本，最后再校验整句。撤权、取消、超时、前缀变更、保护片段变化或请求失败丢弃候选。宿主负责授权上下文和生命周期。实验路径单轮仍限 1,024 码点，累计原文和候选分别限 8,192 码点，含历史的序列化请求限 32 KiB，超限不截断。普通及远端请求预算不变。
- [poststop.go](poststop.go) 只处理已停止、授权有效的完整听写。授权前用 PlanPostStopPrefixes 将空白快照归入下一段，末尾空白随末句处理，保留原始字节。已冻结的请求不重新分组。先校验累计前缀及每轮实际发送的增量，包含非空尾句。只有空白的分段在首次授权前拒绝。末个前缀覆盖整句时只核验结果，不发空请求。预检通过后逐轮获取许可并校验代次。网络出口核销用途授权后、实际传输前再次检查原会话归属。已经发出的字节无法撤回。调用方拥有取消权和原稿。该接口不改变应用的云端策略。宿主使用 ValidPostStopText 预先检查待确认原文，并在进入工作线程后再次校验。云服务的凭据、余额及限流失败只返回固定分类。
- [turns.go](turns.go) 的多轮接口仅供实验。每轮核授权，只发新增后缀和历史对话，前轮的术语字段不沿用。仅回环可处理录音中候选。远端逐轮显式确认已经停止，并复核当前出口策略。Final 核整句，不发送空尾。已接收首轮的对话一旦观察到授权拒绝就清除上下文，恢复授权后须另开对话。首轮前的阶段预检不创建上下文。调用方在撤权、换代或退出时仍须 Cancel。无默认生产入口。
- [prompt.go](prompt.go) 只编码固定指令、完整原稿和本句逐字命中的术语，最多 16 项，每项 128 字节。常规正文至多 1024 个 Unicode 码点，整包至多 16 KiB。超限直接拒绝。适用的聊天协议显式关闭思考，固定单路生成，上限 1536 个输出 token。
- [openai_client.go](openai_client.go) 由 `NewClient(Config)` 绑定端点、模型和凭据。`CustomProtocol` 空值维持原行为，[ValidateCustomEndpoint](provider.go) 对 `chat` 和 `responses` 校验完整 HTTPS URL。对 `ollama`、`lmStudio`、`magpie` 限定 127.0.0.1、端口和标准路径。自定义 URL 可用非 443 端口，但连接时仍拦截非公网地址。仅内置固定 HTTPS 端点的 443 端口允许通过 198.18.0.0/15 虚拟地址连接，保持原域名 TLS 验证，不跟随重定向。除通用 `/chat/completions` 外，空值仍按完整 URL 识别 OpenAI Responses、Anthropic Messages、Gemini OpenAI chat、DeepSeek chat 和 OpenRouter chat。Responses 与 Messages 仅限非流式。默认关闭，未知模式拒绝。逐次确认可用两种后端。自动本机仅允许显式启用的 HTTP 字面回环地址 `127.0.0.1` 或 `::1`，自动云端仅允许公网 HTTPS 443。各模式均需独立的本句授权。宿主在配置或凭据变化时取消旧调用并换客户端。一次 HTTP/1.1 短连接 POST，无代理、重定向、重放或跨端点回退。调用受父上下文与 8 秒上限约束，关闭响应体后才返回。
- [catalog.go](catalog.go) 复用受限传输，按用户操作查询模型，不提交正文。Magpie 在模型目录和推理前都需先核对身份。
- [provider.go](provider.go) 为 Responses 与 Messages 构造最小 JSON，并要求完整终态、精确模型名、单一助手纯文本输出；Responses 允许官方 envelope 元数据，拒绝错误、工具和非文本。自定义 Chat 使用通用 Chat Completions 且不发送 DeepSeek 专用 `thinking`。Gemini/OpenRouter 同样不发送该字段。仅在内置 OpenAI Responses 配置 `gpt-5.4-mini` 且回包精确为官方 `gpt-5.4-mini-2026-03-17` 时接受该固定快照；其他别名和快照保持严格相等。
- [completion.go](completion.go) 校验至多 64 KiB 的通用聊天响应，默认 JSON。显式 `Stream` 才接受 SSE，整流在本次调用内私有缓冲。固定模型、首帧助手角色、唯一零号候选、非空正文和唯一 `stop` 均须成立。SSE 额外要求一致的请求 ID、完整事件边界、最终 `[DONE]` 与正常收尾。禁止工具、推理、混流、截断及部分结果。
- [guard.go](guard.go) 的 `ValidateCandidate` 独立校验可见性、受保护片段、否定、问答和改动量。按码点对齐，只允许有限标点与空格变更。汉字数词和小数点两侧不得因增删标点而拆分或合并。以“吗”或“嗎”收尾的无标点问句不能补为陈述或感叹。原有问号必须保留在相同文字边界，不得新增其他问句。没有问号时只允许已识别疑问句在句末补问号。短于 12 个码点至多两次编辑，其余新增、删除和总改动分别最多 20%、25%、30%。替换同时计入增删。启发式检查可能拒绝合理改写，无法证明语义等价。

- [停顿整理](preview_live.go) 和分段整理共用一个执行线程。最近三份短稿只在本次按压内查找，优先同稿，其次复核最新候选的局部差异。已拒绝的同稿不重发。松键关闭预览入口，已开始的同稿由定稿在原时限内接收。首段取代短稿，短稿不进入多轮上下文。
- [短指令](prompt.go) 限显式启用的 HTTP 回环客户端，示范数据与当前输入分开。带术语时沿用完整模板。[请求测试](compact_test.go) 和[会话测试](preview_live_test.go)覆盖内容、授权、撤销及并发。[段级回退测试](live_piece_test.go)覆盖模型漏字、尾轮与数字、否定、代码、协议负控。

## 本机验证

- [openai_client_test.go](openai_client_test.go) 验证成功、零请求、端点策略、重定向、重试、注入隔离与取消断连。
- [provider_test.go](provider_test.go) 用内存传输回归五条固定 HTTPS 协议、自定义完整 URL、protocol/path 配对、非 443 端口、载荷、身份头、终态、错误回包、无重试和无误投。
- [live_test.go](live_test.go) 复核持有、串行差量、整句回退、取消、未完句与 80 轮合成输入。
- [turns_test.go](turns_test.go) 验累计前缀、多轮协议、撤权、停前零外发、尾句与取消。
- [completion_test.go](completion_test.go) 回放 JSON 与 SSE 正反控，覆盖混流、重复键、推理、工具、截断和丢尾。
- [guard_test.go](guard_test.go) 同时验证纯函数与适配器的拒绝结果、保护片段、语义及编辑阈值。短稿复用和整句整理均保留否定词至下一处分句边界的文字，允许补句末标点。
- 运行 `GOWORK=off go test -race -v ./internal/textpolish/...` 和 `GOWORK=off go vet ./internal/textpolish/...`。仅使用合成数据和回环服务。宿主链路、真实模型、独立授权和现场资源验收另行进行。
- [短句复用](short_match.go)仅比对预览、已整理候选与定稿。无法证明保留原意时不复用，交宿主沿用定稿路径。
