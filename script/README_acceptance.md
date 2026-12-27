# 合并语音验收

一轮使用一个正式 App 身份、一个语音工具和一个输入框。准备前选定单句或有序句子列表，准备完成且输出 `READY` 后才让用户按键。沿用 `live_acceptance.py`，不另开监听器、不预触发快捷键。

```sh
python3 script/live_acceptance.py prepare \
  --go /absolute/path/to/go \
  --audio-backend mimac-compat --target-pid TARGET_PID \
  --expected-text 'PLANNED_SENTENCE'
python3 script/live_acceptance.py status /absolute/path/to/run
python3 script/live_acceptance.py finish /absolute/path/to/run
```

默认合同仍是一次准备、一次按压和一个语音会话。若要在同一 run 连续验收多句，在 `prepare` 前一次性为每次按压重复 `--expected-text`，顺序就是预期会话顺序：

```sh
python3 script/live_acceptance.py prepare \
  --go /absolute/path/to/go \
  --audio-backend mimac-compat --target-pid TARGET_PID \
  --expected-text 'PLANNED_SENTENCE_1' \
  --expected-text 'PLANNED_SENTENCE_2'
```

每句按压必须产生一个独立会话；下一次按压开始前，夹具中必须已有上一句的精确、已提交文本。`finish` 按会话分别核对非空源 PCM 与本地投递、适用时的目标输入路径、会话期间及前句提交时的焦点，以及该句的精确新增文本。总文本正确不能代替逐句检查。单个 `--expected-text` 的调用仍使用原单句合同；未指定时仍不作整句准确性判断。

Apple 本机识别和 Hex 本机识别省略 `--audio-backend` 与 `--target-pid`。Hex 先创建并取消一条空流，确认引擎可用并释放占用后再准备遥控器。未加载模型时停在此步。已核验的固定包使用原有 `--reuse-build --previous-run`；这些参数不会跳过当前权限、连接、输入法和焦点检查。

冻结 Dev 的真机验收用 `prepare --fixed-dev-receipt /path/to/bundle-verification.json`。省略 `--audio-backend` 会沿用应用的正常选路，可验证已安装的声音组件是否被自动采用。

本机托管模型的直连落字验收使用固定 Dev、已有的本机模型和已开启的文字历史。每句预先指定 `--expected-text`，不传 `--target-pid` 或 `--audio-backend`。准备先复用 `localasr.Inspect` 校验所选模型和文件，再交接日用遥控器。模型校验不启动推理。脚本沿用 Dev 现有历史保留设置，包含可能已启用的录音保留。只说约定的测试句。

原生框握手后冻结当前输入源。收到 `READY` 并复核 `status` 后才按键。收尾按本轮进程、代次、会话关联按压与释放、识别请求、源 EOF、实收样本及唯一投递。首次清理前固定截止时间，重试不延长观察期。输入源、会话日志和历史使用相同起止时间。只比本轮模型新产生的历史与清理前新增文字。原生框投递路径以回执为准，不能代替网页编辑器或另一个目标的签收。

复查粘贴时，加 `--paste-field` 复用同一个多行框和系统粘贴菜单。此模式仅由夹具拒绝 AX 直接改字，准备阶段从外部实测选区、写入能力与标记。此模式只接收一句明确的预设文本。要求同轮仅一个会话，一条已发且无拒绝的 `pid_paste` / `sent_unverified` 回执，前台框恰好收到一次 Command-V。实际新增文字须与预设句按整句规则一致，并与该条历史逐字相同。历史须在本次时段内开始和结束，按原记录 ID、起始时间及独立投递回执核对。允许已结束的会话在正常退出排空时完成磁盘写入。实际历史回执须标为已发未确认，不能用另一条历史或清理后到达的结果补证。默认模式保留原生编辑能力，要求 `confirmed_inserted`。两条路径分开报告。

安装包专项验收用 `prepare --installed-beta-manifest /path/to/release.json`，外部输入法仍传 `--target-pid`，整句验收传 `--expected-text`；多句时重复该参数。该入口启动已安装且已退出的 `/Applications/MiMac.app`，沿用正常配置。绑定日用进程之前先结束日用会话，按准备阶段结果推进；Beta 安装、系统要求重开及球体实窗变化另行核对。

启动后先读按键映射的实际权限快照。出现缺权限状态时停止准备，按[固定权限流程](README_permissions.md)用同一 App 路径、可执行文件 SHA 与回执运行 `permission_acceptance.py`。只验遥控器时用 `--general-permissions --remote-only` 在同一小卡内依次核对输入监控、设备控制和蓝牙，保留已记录的原生投放，认证后核对旧新 PID 与实际权限。系统麦克风不在本次请求内。成功须同时有 `GENERAL_REMOTE_PASS` 和 `GENERAL_PERMISSIONS_CLEANUP_PASS`。收尾被阻断的准备轮，复核原固定 App 再重新准备。遥控器已自动启用时直接核对本轮连接。界面仍提供「启用遥控器」时按一次，再读回权限和启用状态。观察器返回新鲜焦点样本后才报就绪，外部输入法还需本轮接收端样本。本机直连也核对当前按键映射状态。

同一轮分别收集以下证据，不能用其中一项替代其他项：

| 验收范围 | 同轮证据 | 判定边界 |
| --- | --- | --- |
| 按下、松开与会话清理 | host.json、voice.json | 单会话、按键释放、正常退出 |
| 源 PCM 与本地投递 | voice.json | 源样本、投递计数和未知接受量；不等于目标逐样本消费 |
| 接收设备 | target-timeline.jsonl | 本次实际 PID 和输入 UID；只适用于外部输入法 |
| 输入焦点与输入法 | timeline.jsonl | 从开始至提交期间的连续采样 |
| 正文及尾句完整性 | final-field.json、预设句子 | 只匹配 baseline 后的本轮新增文字，忽略标点和空白；缺字、错字、额外旧字均不通过 |
| 清理后迟到文字 | post-cleanup-field.json、field/events.jsonl | 单列观察，不补救清理前的完整性失败 |
| 电平传给球体 | voice.json 的 sample/render | 只证明观测及调用结果，视觉随声仍须看实际画面 |

不提供 `--expected-text` 时，报告明确标记 `NOT_REQUESTED`，原有“新增文字”通过不能视为整句完整或普遍识别准确率通过。固定句子只用于预先约定的测试；自由口述不用这个判据。

若需要区别源音频缺失与外部输入法漏字，在用户已经同意该诊断时加原有 `--source-check`。它复用本次源 PCM 的内存镜像做 Apple 对照，不额外开麦、不落盘录音；以报告的完整捕获及重放检查为准。

未重复 `--expected-text` 时，每个 `prepare/finish` run 仍只允许一个会话；多句 run 只允许与预先声明句数一致的会话数。`finish` 会关闭 App 和自有输入窗口。一个批次若安排不同合同的完整句和短句，应分别准备两个 run。连续输入、同窗口前缀保留和旧结果隔离仍需按对应会话逐句核对，不能由合并后的总文本或两次独立 run 推导。冷启动、断连或撤权也各需对应前置条件。每轮先收齐同一会话的所有证据，再决定是否还需要现场操作。

对于直接返回整句的工具，在松键后、最终结果返回前从 A 切到 B，确认 B 只收到一次整句。另验最终回执已生成、主线程尚未投递时再切到 C，三个框均无错写，整句可从已有输出菜单取用。桌面输入法自行提交时，按同一会话分别记录接到原生组字和最终提交的字段。

### 豆包在按住期间提前停录

在同一固定 Dev 上先验正常整句，再让已就绪的豆包在遥控器松键前停读。确认目标快捷键已释放，继续在原编辑器打字或切到另一个窗口。松键后通过菜单栏存储本次中断的 WAV。用已知合成音频时，读回 WAV 的采样率、声道和全部样本，并与这次按压的源逐样本比较。另验本机恢复结果交付：明确切至另一可写字段且尚未开始下一按时，只能在该字段写一次。回原字段、目的地不确定或已有新按压时，保留手动取回。核对原框已有文本、选区和剪贴板。取消存储后可以重试。正常听写、源断连、超过保留上限及过期会话分别验收。最后再做一次真实遥控器按压，检查前一按的结果不会混入新句。

### Apple 和 Hex 的听写与字幕

在两个自有输入框和不可编辑窗口之间切换。分别覆盖留在原框、切往另一框、切走再切回和移动光标。检查按下后持续收音，最终结果到达时在当时的可写位置只写一次，其余内容保持原样。结果就绪时没有可写目标，可从菜单取回。在「通用 → 听写记录」关闭「将听写结果保留在剪贴板」时，验原剪贴板内容保留。开启后验整句自动输入一次，剪贴板留下同一句。取消、重复回执或上一按的迟到结果均不得改写剪贴板。

使用点阵时分别核对关闭字幕、Apple 实时文字、支持中间结果的 Hex 模型、只返回最终文字的模型。记录首个中间结果是否在松键前可见，以及最终文字是否重复。只点亮开关或弹出语音条不足以验证字幕。

### 输入法跨框落字

原厂接力使用真实输入法、接收槽和两个自有输入框。先在 A 不切框跑一次，再分别在同一应用和两个应用之间测试 A 到 B。覆盖按住时切框、松键后定稿前切框、切回 A、取消和紧邻第二句。每种工具各测开启字幕与关闭点阵。固定合成句、候选与工具配置，合成回放和实体遥控器分开记录。

1. 用同一会话编号关联收音、识别工具交给 MiMac 的定稿，以及 MiMac 的一次投递。采集双方各自的写入次数，区分输入法直接写入与 MiMac 投递。
2. 定稿时有焦点的框收到完整句一次，另一框保留原文。开启字幕时观察同一句的中间文字（工具支持时）和定稿。关闭点阵时，后台会话仍完成。
3. 开启历史时，以同一条记录核对定稿。剪贴板关闭时保留原内容，开启时留下同一句。取消或下一按到来时，旧结果不得写入新目标。

将接收槽就绪、快捷键按下和松开、原厂组字及定稿回调、焦点变化和两框实际提交按同一次按压对齐。保留回调次数与时点，结束时再核对旧框有无残留组字。桌面输入法自行提交或只能从编辑器事后读到文字时，将该工具的“回交 MiMac”记为未通过，即使屏幕已出现完整句。关闭自动备用做原厂对照，另验备用开启。仅记录测试句校验值、计数和时序。

### 输入法原生录音条

逐帧验收分别采集两路证据。一路只采本轮输入法进程，在采样缓冲区以纯黑填充其余区域。另一路按原样采集实屏的录音条和收尾区域。触发前确认自有编辑器在前台、输入源及进程匹配、黑底流已有空白帧且实屏已有基线。任一路缺失时保留预检结果并停止触发。

从冷启动首次触发前连续采到松键和窗口恢复，另跑暖启动与快速连按。用显示时间戳对齐两路，分别记录首次按下、按住、松键至恢复期间的可见帧数及最大采样间隔。实屏同时覆盖录音条位置和左上角回弹区域。逐帧对照窗口创建、分类、焦点核验、首次移位或隐藏及回读。实屏单独变化时复核窗口归属。缺帧、区域漏采或前台被打断时保留已观测的闪动，未覆盖时段记为未知。分别判定可见性、焦点和落字。

使用自有空白编辑器和合成音频，分别采集当前输入法的拼音候选窗、录音条及松键后的窗口。只对本次会话新出现且匹配当前工具的录音窗做位置验证。检查启用实验时录音全程和松键后仍不可见，跟随工具及关闭实验时正常显示，编辑器全程保有焦点，合成句只落字一次。换工具、取消和退出也要释放观察与窗口引用。每款输入法单独记录结果。微信另测短按后立即开始下一句：保留上一窗的 ID，记录下一次按键、建窗、画面和松键。核对旧窗与候选词窗原位，编辑焦点和两句输出分别验收。

微信另记说话中、松键和切窗后的原厂语音文字条。并行记录窗口 ID、尺寸、像素和编辑器组字事件，区分原录音窗变形、另一扇语音窗、普通拼音候选窗和输入框内组字。启用遮窗时，语音文字条可见也判失败。核对普通候选窗的位置，以及整句仍只提交一次。

选择语音球，在同一轮记录球的实际窗口位置、出现与收起、原编辑器焦点，并对齐本次会话的准备、收音、电平和结束记录。在第三方录音条识别成功、没有匹配和关闭隐藏时，分别验证本地球仍独立显示。

记录同一窗口编号从移开、松键到自然关闭的连续坐标、可见性和采样间隔。独立观察器确认移出后才送合成音频。松键后任何一次可见回返都记为失败，即使最后一帧已消失、文字也已写入。

### 日用收音故障日志

对直接识别的会话，将 `drained` 与同一会话的 `dictation_output_delivery` 回执配对。前者记录 PCM 和音源结束，后者标记定稿与共享投递的处理结果。捕获、权限、焦点、剪贴板及未确认结果按阶段和稳定错误码检查，诊断文件省去听写正文和原始 PCM。

在「控制台」选中当前 Mac，以类别 `remote-audio` 和应用的 Bundle ID 筛选。终端可查询最近十分钟的日用记录，独立 Dev 将子系统改为 `dev.mimac.app.dev`。

```sh
/usr/bin/log show --last 10m --style compact --predicate 'subsystem == "dev.mimac.app" AND category == "remote-audio"'
```

同一连接依次记录订阅就绪、遥控器开始发送、首个音频包和停止时收到的字节数。出现传输错误时记录数值错误码。日志只包含事件与计数；判断插件读入和整句结果仍用上面的现场流程。

在遥控器已启用时，从正在使用的输入法切到另一个已启用的输入法。核对旧音频路由已释放、系统当前输入源与新工具一致，再按一次并检查新工具收到这一句。切换期间保留同一次选择，旧路由或遥控器资源仍在释放时，核对同一次选择随后自动生效。关闭失败、改选、停用或退出时核对旧选择已撤销。启动预检回执用 `input_source_read_failed` 和 `input_source_mismatch` 区分查询失败与选中项不一致。

打包运行时，应用数据目录的 `audio-session.log` 记录宿主侧边界。用 UTC 时间与系统日志对时，再按 PID、设备代际、按压编号和会话编号关联。按下后若没有建立会话，查看同一按压的启动前检查。已建立的会话按 `prepared`、`drained` 或 `failed` 跟踪；失败的 `stage` 区分音源读取、等待读端、读端停读、写入、排空与获取最终文字。ATVV 源时序失败只记录固定枚举：`source_audio_before_start`（AUDIO_START 前音频）、`source_audio_after_stop`（AUDIO_STOP 后的迟到音频）、`source_stop_without_active_stream`（无活动流时收到 AUDIO_STOP；不进一步断言是重复 stop 还是缺少 start）；不记录逐包事件或内容。`source_rebuild` 和 `source_recovery_rearmed` 记录自动恢复及重新获得恢复机会的时点。

遇到漏字，先找到这一次按压。支持逐句计数的版本在终态行记录音频路由采样率 `pcm_rate_hz`、音源实际读出的样本数 `pcm_source_samples`、是否读到结尾 `pcm_source_eof` 和本机音频输出确认接收的样本数 `pcm_sink_accepted_samples`。失败行的 `pcm_cutoff=1` 表示计数仅覆盖终态时已确认的部分。若有 `receiver_stopped_early` 和 `source_stop_requested`，分别核对接收端提前停读和 生成终态回执时 MiMac 是否已请求停止音源。要判断哪一方先停止，将提前停读事件与该按压的松键时间对照。旧日志缺少的字段按未知处理。要验整句，使用已知测试语句并核对编辑器提交的最终文字。

复验豆包提前停读时，用同一次按压串起读端停录、MiMac 提交的 `shortcut_up`、物理松键和完整源尾段。若期间切走又切回，或松键后仍在另一个输入框，核对本机已安装模型完成后的 `interrupted_local_transcription` 回执与菜单里的完整测试句。原编辑器和新编辑器分别核对，下一按独立验收。整句恢复到菜单与整句直接落入编辑器分别记录。

验收音源重建时，覆盖新按键先于主线程故障通知的次序。持续按住时只启动一个会话，核对替换路由收到本次 PCM。若就绪前已经松手，核对零次启动。

虚拟麦输出改动用同一句合成语音做两轮。先连续送完，再在句中停写、原样续送剩余样本，每轮只触发输入法一次。在指定虚拟设备的独立读端分段比对停写前后的波形，并核对自有编辑器只提交一次完整句。记录源样本数、本地接收数、读端匹配结果和最终文字；前三项各自标明观测位置。

按进程、连接、流编号和事件顺序对齐系统日志的 `remote-audio`。开始通知中的 `codec` 为远端 AUDIO_START 声明的编码，`1`、`2` 分别对应 8、16 kHz IMA ADPCM。停止通知中的 `received_bytes` 是收到的蓝牙字节数，`stop_reason=-1` 表示设备未给原因，`host_close_sent` 表示 MiMac 在通知之前已向该流发出关闭请求。目标停读、遥控器停发与用户松键分别取各自的时间戳。同一停止通知中的 `packets` 为该流非空音频回调次数，`max_packet_gap_us` 为相邻回调的最大到达间隔，`last_packet_to_stop_us` 为最后一次回调到停止通知的时间。缺少对应样本时为 −1。主机回调间隔不能单独证明丢包。

同一语音会话的 `shortcut_down`、`shortcut_up`、`shortcut_tap` 记录 MiMac 向键盘输出层提交该动作的时间和返回结果。用它对齐物理松键与目标停读时间。目标是否接收该动作另取目标侧证据。日志只记录动作类型。

该文件按当前应用配置目录隔离，只写阶段和结果代号，达到 1 MiB 后在下一次写入时截断。普通启动即可保留这些事件。每个音频块的投递计数或识别文字仍需对应的现场验收证据。

离线按 press 核对可用 `script/inspect_audio_session_trace.py`。必须指定单个 `audio-session.log`、PID 和含时区的 UTC 起止时间，避免把进程重开或其他 PID 的事件拼在一起：

```sh
python3 script/inspect_audio_session_trace.py --trace "$HOME/Library/Application Support/MiMac/audio-session.log" --pid "$PID" --start "$START_UTC" --end "$END_UTC"
```

查短句或连按时，冻结本轮的两份宿主日志和同一进程的系统日志。`DATA` 指向该构建的日志副本目录，`OUT` 指向本轮缓存目录。时间范围须含最早的 AUDIO_START 和最后的终态回执。以下示例用于固定 Dev。

```sh
/usr/bin/log show --last 10m --style ndjson --predicate 'subsystem == "dev.mimac.app.dev" AND category == "remote-audio"' > "$OUT/remote-audio.ndjson"
python3 script/inspect_audio_session_trace.py --trace "$DATA/audio-session.log" \
  --metrics "$DATA/audio-session-metrics.log" --remote-audio "$OUT/remote-audio.ndjson" \
  --pid "$PID" --start "$START_UTC" --end "$END_UTC"
```

只查 Seed 时可单独传入 `--metrics`，无需导出遥控器日志。检查器按 PID、代际、会话、终态事件和原始时间戳匹配，在 `pcm_receipt` 中保留数值与固定枚举。`seed_final_kind` 区分 `text`、`blank`、`missing_text` 和 `no_payload`。`seed_partials` 统计收到的非空草稿，`seed_partials_accepted` 统计本轮接受的草稿。`seed_reported_audio_ms=-1` 表示服务时长未知，`seed_tail_to_final_ms` 从本地开始发送尾帧计到解出末帧。空定稿另核对 `delivery_receipts` 中的 `no_final` 和未尝试写入。

先按 PID、代际、会话、终态事件和时间核对两份宿主日志，再按连接号、流编号核对原生回调。流编号 0 有效。重复编号、截断或缺失时不按时间远近猜测。每次 `Audio arrival window` 记录相对 AUDIO_START 的到达区间、包数、字节数和同步派发到 Go 的耗时。相邻秒之间的间隔计入后包所在段。连续空段在下次到包或流结束时合并。没有后续事件时，尾段可能尚未输出。分别核对原生计数、解码、音源读出、接收队列和目标实际读入。`source_gap_ms` 为按住时长减去音源时长的非负差，最长回调间隔见 `max_packet_gap_us`。两者都不能独立证明蓝牙断开。

若最长间隔短但总时长不足，用每段 `audio_us` 对照时间窗，按有效载荷字节和采样率换算。对照首末包跨度 `packet_span_us`、跨度减去全部音频时长的非负差 `span_shortfall_us` 和末包至停止 `last_to_stop_us`。宿主侧对应 `ble_packet_span_ms`、`ble_span_shortfall_ms` 和 `ble_last_to_stop_ms`，时钟采样位置不同。仅控制消息有同步序号，`ble_sync_count` 和首末同步序号不能推算逐包丢失。读到 EOF 且未截断时，若解码与读源相符，音频比持键和首末包跨度都短至少 1 秒且至少 10%，检查 `ble_sparse=1` 和输入法历史录音片段提示。核对末样本保留、重新转写覆盖已有文字需要确认。

输入法观察回执的 `first_block`、首个 AX 错误对应的 `ax_block`、`last_block` 可来自不同阶段。`ax_invalidated` 只计已复核失效的字段。普通观察路径重新取得稳定编辑器时，核对 `ax_reanchored`、松键后光标处新增原文及实际落字次数。切窗、用户编辑、基线不明时不得用观察空档授权补写。

直连写入按同一令牌对照 `menu_available`、`clipboard_disposition` 和 `sent`。`clipboard_handled` 仅表示适配器接管处置。核对关闭保留、保护不明、按下后用户另行复制、借板后选区改变和已发送未确认。用户的新复制应在临时借板后原样恢复。捕获失败时单列 `recovery_copy`。重取限一次，核对 `capture_check_step`、`capture_check_ax_calls`、`capture_check_slowest_ms`、`refetch_start_remaining_ms` 与 `capture_check_reject`，确认焦点重取没有重置 600 ms 的 AX 与发送预算。

旧句完成回调排队时接纳下一次有效按压，再立即松开。旧句可按原记录和留存代次回填历史，不得更新当前菜单、提示或字幕，也不得再借板或投递。已发送的事件只核对租约收尾。无效按键和被忽略的本地按压不撤销旧句。

快速连按时另验首按已忙、上次收尾后转空闲、持续忙、等待中松键及目标换进程。核对原连接是否保留、是否误触发快捷键、设备和输出是否各自只释放一次。实验中转开启时，在同一会话核对 `panel_open_ms`、`armed_to_shortcut_ms`、`first_marked_from_shortcut_ms` 和 `first_insert_from_shortcut_ms`。接收槽就绪、原厂首次组字和实际定稿分开计，缺少的回调记为未知。核对原框和新框的新增文字，另记本机备用结果。检查首帧时将创建通知、分类、焦点核对、首次写入和回读与逐帧画面对齐。`notice_to_set_us=-1` 表示没有可配对的通知和写入。

摘要只读取该日志的固定字段，不打开音频或听写正文。旧记录的八字段格式继续可读；冻结基线增加的第九字段 `end_policy` 只接受 `release_edge`、`release_after_drain`、`toggle`、`audio_only`。普通 `press` 和 `press_promoted` 中非零 session 才表示实际接纳。`press_deferred` 的 session 只引用旧会话；后续 `press_promoted`（兼容旧 `press`）才分配新 session。`press_deferred_released` 或 `press_deferred_cancelled` 表示未接纳；没有 promotion 或最终释放/取消记录则保持 `unknown`。因此临近到达的旧句 `prepared`/`drained`/`failed` 不会归给 pending press。生命周期回执按 PID、generation 和实际接纳的 session 精确关联。`failure_count` 是失败 press 数，不是错误日志行数。可选 `--voice-report PATH` 用既有 `inspect_voice_report.py` 单独摘要本地 I/O 计数；报告没有 PID，因此会明确保持未关联，不按可重复的 session 编号合并。退出码 1 表示有失败、未知终态或未匹配生命周期事件，2 表示输入无效。

新增的 `dictation_output_delivery` 在直接结果经过共享结算后记录固定码回执：`stage=settlement` 表示未派发写入器的结算结果，`stage=delivery` 表示共享写入适配器已被调用；`result` 是结算结果，`delivery_status` 是写入适配器状态，`delivery_attempted` 表示是否调用写入，`clipboard_handled` 表示适配器是否接管了本次剪贴板事务，`delivery_error` 是已知写入错误枚举；未识别的错误只记 `unknown`，绝不写原始错误字符串。回执只按 PID、generation 和实际接纳 session 附到 press，不含正文；旧日志没有该回执时显示空列表，表示未观测，不能推断投递失败。未能关联到唯一接纳 press 的回执单独列在 `unmatched_delivery_receipts`，摘要将其标为 `unknown`。历史 `available-to-copy` 枚举会规范化为 `available_to_copy`。

直连定稿回执中的 `step`、`remaining_ms`、`focus_refetches`、`sent` 和 `readback` 分别记录所在步骤、发出前剩余预算、焦点重取次数、是否已发送以及读回结果。按键已发但未确认时，核对目标字段的实际变化，不重复投递。Seed 失败另在 `audio-session-metrics.log` 按同一会话记录 `seed_phase`、HTTP 状态及连接、升级、首包写入、初始应答和等待定稿耗时。未到达的阶段没有可归因的耗时。

### 本机整理实验

默认关闭。使用固定 Dev 的设备验收流程，先确认日用已退出、映射已释放，并核回执、实际授权和目标。仅在这次启动的原有参数中同时传入 `--device-access`、`--experiment-local-revision-port=<端口>`、`--experiment-local-revision-model=<模型标识>`、`--experiment-local-revision-during-speech=true`。重开后不传实验参数即关闭。不能与持久化音频路由命令混用。

选托管本机 Qwen 识别器。该实验会在松键前向指定的 `http://127.0.0.1:<端口>/v1/chat/completions` 发送听写文字，包含本次已完成的整理轮次。只选已确认归属、留存及转发行为的本机服务。回环地址本身无法证明服务不会转发。实验不保存配置，不使用云端凭据。

同一按压分别核停顿后请求的正文、松键时的在途状态、终稿和实际新增文字。同稿在途只等原请求，等待至多 1.5 秒且最多占排空剩余时间的一半。首段前已满 20 秒也要丢弃旧短稿。长句核对累计确认前缀、每轮增量、前序回答及未完尾句。模型删掉重复句时，本段保留原文，后续请求必须含实际采用的版本。核对数字、否定、代码、撤权、断流、迟到、密码框和抢占负控。完整宿主与固定包现场分别出回执。

### 直连听写与真实输入框

贴字、锁靶、剪贴板、覆盖层、抢占或历史回填的实验与软件验收须在完整宿主夹具中复现本次故障并跑负控。按同一次按键边沿，从 Core、audiosession、识别定稿追到主线程呈现与结算，核对真实浏览器或原生编辑器的写入、邻框和历史。仅直调 textoutput 的运行（如未加 `--direct-workflow` 或 `--race-workflow` 的适配器矩阵）只计组件回归，不能作为贴字通过依据。最终签收须在同一固定打包候选上用真遥控器、真实识别器或输入法和真实编辑器跑通全链路。

在已具备辅助功能和事件发送权限的测试环境中，串行独占前台和剪贴板。分别为每轮启动独立的临时浏览器进程。不要预先启用渲染器辅助功能。

```sh
python3 script/verify_text_output.py --direct-workflow
python3 script/verify_text_output.py --race-workflow
python3 script/verify_browser_text_output.py --direct-workflow --short-first
python3 script/verify_browser_text_output.py --direct-workflow
python3 script/verify_browser_text_output.py --direct-workflow --short-first --electron "$ELECTRON_APP"
python3 script/verify_browser_text_output.py --direct-workflow --electron "$ELECTRON_APP"
```

Cocoa 直连入口覆盖原生编辑器、密码框、窗口、按钮与内嵌网页。另跑原有输入法宿主回归及不带参数的组件矩阵。浏览器和 Cocoa 直连首句从磁盘恢复当前工具和点阵偏好，核对按下前已激活且未建窗、首帧绘制与显现、离线字幕构造次数为零及退场。浏览器深层富文本须实测 `ax_depth > 32`，核对多段文本、表情选区和邻框。仅测试程序统计批读、单读、PID 查询、超时设置与已核尾链命中。异常属性和父链环用受控注入单列。

直连宿主矩阵在首次捕获时模拟缺失可选编辑祖先，并向叶节点或第二层父节点的元数据读取注入一次 `-25202`。浏览器叶节点用例同时替换真实 DOM 控件。核对一次重取、一次落字、邻框不变与原历史单次结算。同窗切到另一活框时检查未采纳、零发送和零落字。锁定后的换壳、移焦和选区漂移另测。

可用 `python3 script/verify_slow_ax_regression.py --baseline 2f05ef4` 复跑本轮对照。脚本只替换指定的投递与结算实现，保留当前工具链、模块、测试、元数据清理辅助方法和真实编辑器，打印源码指纹。四层组件必须在借板前超期，真实原生控件必须在发键前超期且零落字，随后候选须通过两项及超期负控。

复现超期先在同一完整夹具中替换为修复前的投递实现，冻结输入和注入参数，核对真实字段未变、发键为零、明确的发送前超期回执及当时阶段。只有目标路径、失败原因和编辑器证据同时符合才算红。然后换入修复实现，核对同一输入只写一次，并运行真实超期不写入的负控。浏览器已提交整句事件而首帧未观察到事件时，保留首次计数，再只读一次同一焦点和相邻字段。严禁补发。

两个脚本的 `--direct-workflow --short-first --slow-ax-only` 可单跑慢读与超期回归。普通矩阵也包含慢读和快照的四项，另加三项锁定后键鼠计数变化、一项含原生标记的多条目旧格式还原。仅测试构建模拟按键和鼠标按钮计数变化，原生与浏览器夹具实际保持同选区、切到第二框或移动光标。首项须一次实际写入，后两项须分别报告换框和选区冲突、邻框不变、零发送且历史可取回。日用录音容许切换目标，验收过程中仍要求测试窗一直在前台。测试构建从锁定的实际输入框读取选区，模拟只支持粘贴的控件。原生框每次读加 34 ms，浏览器深层路径加 6 ms，首读均为 52 ms。两者保持相同的 600 ms 产品预算。成功时核对一次快捷键、精确落字、邻框未动、剪贴板恢复和原历史。负控在借板前首次读取额外模拟一次 650 ms 阻塞，核对零发键、零写入、剪贴板未变和原记录标明发送前阻断。快照组在定稿后模拟 350 ms 调度延迟，随后现有剪贴板的原生读取额外耗时 410 ms 或 650 ms。前者要求发键前原预算余量不超过 250 ms，后者要求在 `borrow` 拒绝且剪贴板代次不变。`clipboard_snapshot_ms` 单独记录本次稳定快照读取时间，上限 60000 ms。延迟是测试输入，不能用作现场耗时统计。

浏览器首句分别按 1 秒和 9 秒回放。测试只在专用 Go 测试二进制中启动 MyGo 主循环。用合成设备按键、16 kHz PCM 和本机 HTTP 回环应答，经过宿主按键入口、Core、音频运行时、定稿、主线程结算、实际写入和独立历史目录。核对每个样本、每句一次识别请求、相同会话令牌、定稿时的目标与相邻字段、历史和输入源。失焦时停止。密码框必须零发送。仅对已发且未确认的整句 Unicode 事件，若宿主空闲但页面无事件和内容变化，可在空闲后最多 250 ms 内连续观察。每次验证原窗口、焦点、输入源和邻框。出现变化立即核对，不重发。超期、错误落点或未收到文字均失败。网页未向 AX 报告只读时，最多一次未确认事件，原文不得变化，定稿应可取回。分别记录首次结果和后续独立运行。离线回环核对点阵条收音至退场无字幕、留板与新复制保护、锁靶后换壳及移焦和选区负控。点阵库由仓内 Rust 源码在临时目录构建。批量识别回环核对排队期间快按快松后旧句仅回填原历史。

用 `python3 script/verify_browser_text_output.py --expect-unsupported` 单独验证浏览器关闭渲染器辅助功能时的拒绝路径。先从网页确认焦点和原值，再核对普通输入框、多行框、可编辑区域及密码框都没有发送事件，目标和相邻字段保持原值。可用的 AX 文本标记仍需在正常矩阵中验证。

### Verify the ordinary-launch audio route

A session driven by an explicit backend argument verifies only that diagnostic launch. Check the ordinary launch with the same packaged identity, current tool, and installed audio endpoint before a Beta handoff. With a missing backend sidecar, a verified compatibility endpoint and a supported current tool select the existing route automatically. A saved or one-run empty value preserves shortcut-only mode. The independent restart verifier needs the expected automatic route for the fixed test machine. Confirm real source, target consumption and text in the live acceptance flow.

固定 Dev 用单独的回执和全新目录验证五次启动。脚本按当前工作树校验 App、原生库和回执，在结果目录下创建独立配置，逐次核对实际配置路径、后端、宿主退出及映射监听状态。Dev 隔离启动时缺省后端为空。日用配置和安装包的自动选路另验。

```sh
python3 script/verify_audio_backend_restart.py --bundle "$DEV_APP" \
  --fixed-dev-receipt "$DEV_RECEIPT" --result-dir "$NEW_RESULT_DIR"
```

微信切框复验全程使用同一输入法和两个自有输入框。在已经收音时点入第二框，持续送入已知音频，直到遥控器松键和源 EOF。合成按键按同一设备路径投递，输入法快捷键的按下与释放跟随产品实际发出的按键事件。即使实际读端提前退出，保持测试音源并收集产品恢复回执。分开记录正常提交和恢复补写的次数，核对最终字段、另一框的原文及下一按。另覆盖松键后收尾才发现停读，以及完整正常提交后接收端回到空闲。

语音工具切换另验。第一句完成后在设置里改选已启用的工具，保持遥控器启用。选定依赖输入法的工具后先手动改回其他源，按一次验证系统选中动作要求的输入法、同一按压开始收音且整句只提交一次。另测延后期间松键、拒绝启动及取消后没有迟到切换。改为本地模型、Apple 或云端 API 后，分别在按键前、收音、松键、定稿和旧回调结束后核对当前输入源不变。

### 点阵字幕

在自有可编辑框开启点阵字幕与本机补充，从真实焦点观察器触发同一次按压。分别覆盖标记范围不受支持、持续为空、从空变为本句组字。用同源合成音频核对首个非空字幕、原生字幕窗、组字接手、松键后的处理态和字幕退场。分开核对两个时点：松键结束观察，收尾时保留本句可用草稿；会话结束后核对草稿退场。本机补字幕期间，按住点击第二个普通输入框，确认同一按压继续出字幕，再验切入密码框会清空。新输入框的正文与组字均不得用作这句的输入。复核只读框。把测试字段、输入法、最终落字及是否用到真人遥控器写入回执。

### 听写记录与输入位置

新建隔离配置，在「通用 → 听写记录」核对「保存最终文字」「保留录音」均开启。分别关闭并重开验证各自持久化。旧配置保留原有开关值。再从主窗口侧栏进入「听写记录」，核对行首右侧的复制、播放和删除操作。纯录音条目禁用复制文字，播放后可从同一处停止。用隔离配置保存至少两次听写，核对倒序、每条正文与各自的录音。播放一条后换播另一条，验证停止、离页和关窗会释放播放器。通过菜单栏快捷入口重开，仍应进入同一主窗口和同一批记录。用超过两页的合成记录往返滚动，核对跨页连续、无重复；浏览旧记录时新增一次听写，再核对当前条目和滚动位置。记录读取与录音解码分别计时。

[本机存储格式](../internal/dictationhistory/store.go)按一次按键分配一个 ID。每条有独立的 `record.json`，启用保留录音且收到音频时另存同目录的 `audio.wav`。列表读取元数据，开始播放时才打开对应的 WAV。

使用 Dev 专属配置、合成语句和两个自有输入框。分别验证关闭保存、仅文字、仅录音和两者开启。上一句仍占用资源时提交下一按，核对原观察器和记录仍属于上一句。释放资源后重试同一次按压，核对只创建一次新观察器和记录。连续两按应有各自的记录 ID；直接识别的最终文字只投递一次。取消、错位或迟到的回执不能进入下一条记录。覆核删除和重开后的持久状态。

外部输入法另验原编辑器的预编辑区解除、已知文字逐字匹配及光标位置。移焦、修改文字或无法取得预编辑区时不采集编辑器正文。将编辑器短回执与完整转写按两种先后顺序送达同一条目，重开历史仍须能复制完整句。手动 Apple 转写只更新选中的历史条目，操作前后核对外部编辑器内容。对于声明由 MiMac 接管落字的工具，最终结果到达前 A、B 均不得出现提交；到达时只在最终字段写入一次。另验切回 A 和没有可写目标。真实键盘、麦克风和录音条首帧结果另记。


输入法停读或未定稿的合成回放应使用本轮完整 PCM。分别检查自动备用开启、关闭、关闭时已有排队或在途任务，以及显式手动重转写。下次按压开始后返回的旧结果只更新旧记录，可从「复制此前未送达的听写」取回。用 `ime_capture_sealed_*` 的计数、备用识别的阶段结果与 `dictation_output_delivery` 交叉核对同一按压。
