# MiMac

macOS 小米遥控器桥接应用，连接现有语音输入工具，保留遥控器各按钮的自定义映射。首个硬件目标为小米蓝牙遥控器 2 Pro。

首次设置先选键盘、小米蓝牙遥控器或两者，再选择语音工具并按需授权。遥控器可以稍后连接。完成页显示说话用的按键和待办项，可直接点击键帽换键。未完成时可从菜单栏继续，完成后可在「关于」重新查看。

当前为开发预览：MyGo 承担菜单栏、设置窗口与主线程；设备和按键输出使用编译期插件。已实测 RC003 按键监听，提供小米遥控器外观与按钮热点、按键映射、快捷键录入及按设备保存配置。通用设置提供登录时启动、Dock 显示、系统／浅色／深色外观和文字大小；设置即时生效。关闭设置窗口后继续运行。遥控器默认未启用；启用后接管语音键，普通按钮设置自定义映射时由 MiMac 接管并输出映射快捷键，选择设备默认时恢复该键的原生映射。语音键只关联所选工具的已验证动作，没有工具时提示启用语音插件且不启动麦克风；停用和退出时恢复设备映射。豆包的真实遥控器听写已在可选音频入口通过验收，仍有偶发启动失败和转写完整性问题待排查。豆包输入法、Typeless、微信输入法、闪电说和 ChatGPT 各有独立的配置发现插件，在插件页启用后自动只读查找，并在语音工具页单选当前工具；已验证格式的快捷键可从预设菜单复制到映射。未找到或未支持的配置会明确显示。

音频会话与定向输出已通过指定设备上的合成音频验收，支持 8/16 kHz 单声道 PCM、系统格式转换、本地结束排空与资源取消清理。该能力默认不启动。可选兼容端点已通过豆包 1.0.2 的合成语音及小米遥控器真实听写验收，包含连续会话和 AirPods 连接后的使用。该路径不更改系统默认输入或输出；外部中断、睡眠唤醒和其他目标仍待验证。

微信输入法的 Fn 按住说话动作已接入共享音频桥，选择工具时会切换系统输入法。已通过合成语音识别、冷启动与连续重开验收，使用微信自身的输入设备偏好接口，不更改系统默认音频设备。真实遥控器连续听写已通过两轮验收，冷进程首次真实输入及外部改选后的恢复仍待验收。原版 Esc 会结束并提交，暂不提供撤销承诺。

Apple 语音识别是独立的可选插件，使用 macOS 26+ 的本机 SpeechTranscriber，当前提供简体中文。缺少模型时可在工具选项内下载。小米 PCM 直接交给识别器，不依赖音频兼容组件；文字写入前复核按下时的输入框与选区，不自动提交。两轮真实遥控器连续听写已在原生文本框通过，合成语音、取消重开及已提供辅助功能焦点的浏览器控件已验证；浏览器事件输入暂不支持多行或控制字符。默认浏览器的首次焦点发现和更多应用输入框仍待验收。

Apple 和 Hex 在没有可编辑焦点时也能听写。有可用目标时，最终文字写回原选区；本轮没有写入目标时，可从菜单栏选「复制本次听写」。通用设置的「语音提示」可选择点阵语音条及其位置。点阵实时字幕取决于识别工具是否提供中间文字。Hex 的应用安装和本地听写服务就绪分别检测。

在「插件 → 语言模型」中保存可用的连接，再到「通用 → 文字整理」选择整理模型并开启听写整理。听写和历史润色可以各用一个模型。直连听写停录后，所选服务只收到本句文字和整理指令，可能产生费用。关闭整理不影响识别和本机格式规则。

开发需要 macOS、含 macOS 26+ SDK 的 Xcode Command Line Tools（含 Swift 编译器）、Python 3、Go 1.27.1+，以及 `rust-toolchain.toml` 指定的 Rust 1.100.1。Rust 构建直接使用 `rustc --crate-type cdylib`，不解析 Cargo 依赖；工具链需预先安装才能离线构建，并提供 arm64 与 x86_64 Apple targets。App 最低系统版本仍为 macOS 14.2，Apple 识别按系统能力启用。构建脚本同时编译原生设置视图与语音点阵模型；窗口与事件循环仍由 MyGo 承担。

```sh
./script/build_and_run.sh
./script/build_and_run.sh --verify
go test ./...
```

日用版本安装后，开发请运行 `./script/build_and_run.sh --dev`；Codex Run 也使用此入口。它构建独立的 `MiMac Dev.app`（`dev.mimac.app.dev`），配置位于 `~/Library/Application Support/MiMac Dev`，不会替换日用 App 或复制日用配置。源码位于 Desktop、Documents 或 Downloads 时，Dev App 固定输出到按 checkout 路径派生的 `~/Library/Caches/MiMac/dev-builds/.../.mygo/dev`，避开受保护源码目录；详见[构建与权限 SOP](script/README_permissions.md)。开发版默认不接管遥控器、按键输出、系统输入法或音频通路，仍可调整界面、映射和插件配置。`--dev --verify` 执行后台启动与退出检查，`--dev --build-only` 只构建。需要开发版做真实设备验收时，先退出日用 MiMac，再使用 `--dev run -- --device-access --show-settings`；同一遥控器和系统输入源必须串行交接，不能同时接管。

可用 `MIMAC_GO=/path/to/go` 指定工具链，`MIMAC_SIGN_IDENTITY` 指定本机已有签名身份。`--verify` 执行有界的设置窗口启动与退出检查。

Preview DMG 由干净、已提交的源码构建。运行 `script/package_preview.sh` 默认写入 Downloads；用 `script/package_preview.sh --output DIRECTORY` 指定输出根目录。批次使用上海时间的分钟值，候选目录不覆盖已有内容。`MIMAC_RELEASE_TRAIN=YYYY.MM.DD.HH.MM` 可复现批次；候选由现有目录递增。发布标识 `v0.YYYY.MM.DD.HH.MM.channel_NN` 派生两个相同的系统数字版本 `0.YYYY.MM.DD.HH.MM.NN`，没有独立构建号。权限验收、私有组件 profile 和 Stable 规划见[构建与权限 SOP](script/README_permissions.md)。

现场语音验收使用 `python3 script/live_acceptance.py prepare --help` 所示入口，统一执行构建、身份冻结、当次连接检查、输入窗口准备和被动取证；只有输出 `READY` 才开始按键测试。完成后使用 `python3 script/live_acceptance.py finish <结果目录>` 核对文字、音频桥交付与清理。需要刷新权限时先结束原运行，刷新后加 `--reuse-build --previous-run <上次结果目录>` 按原 SHA 复用同一二进制，避免重新构建使刚刷新的权限失效。 定位无字时可显式加 `--source-check`：同一源音频仅在有界内存中镜像，退出后交本机 Apple 模型复核，报告次级文字、统计和源摘要；不保存 PCM 文件，不把次级结果写进输入框。该诊断默认关闭，模型未就绪时阻止准备，不自动下载。

可选音频兼容组件使用 macOS HAL 和固定版本的 libASPL，独立于普通 App 构建。运行 `python3 script/build_audio_compat.py --package` 可构建、测试并生成本机验收安装包；脚本不会安装组件或重启音频服务。已安装并验证组件的开发环境可用 `./script/build_and_run.sh run -- --audio-backend mimac-compat --show-settings` 验收小米到所选兼容工具的接线；仍需在 App 内启用遥控器和相应语音插件。此入口不安装组件、不更改系统默认音频设备。

图标源文件为 `Assets/Brand/MiMac.icon`，可用 `./script/export_icon.sh` 更新同源 PNG。有 Xcode 时 MyGo 编译原生图标；否则使用 PNG。

在已验证兼容组件的环境，可运行 `dist/darwin-arm64/MiMac.app/Contents/MacOS/MiMac --set-audio-backend mimac-compat` 保存后端选择；命令写入配置后退出，普通启动会读取该选择。`--set-audio-backend=` 清除选择，`--audio-backend=` 仅对当次启动停用兼容后端。这些命令不会安装组件或启用遥控器。

本地开发工作台集中查看品牌、设计 token、组件状态、原生页面截图及可拖拽缩放的架构流程。运行 `./script/workbench.sh`，打开终端显示的本地地址；需要 Node.js 20+，不参与 App 构建。详见 [工作台入口](tools/workbench/README.md)。
