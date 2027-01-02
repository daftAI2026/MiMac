// [INPUT] MyGo preference snapshots and native preference actions.
// [OUTPUT] The grouped macOS settings form and callbacks to the Go host.
// [POS] AppKit and SwiftUI presentation; MyGo owns persistence, navigation, and permission state.
import AppKit
import CoreImage
import SwiftUI

private struct PermissionRow: Decodable {
    let ID: Int32
    let Title: String
    let Status: String
    let Granted: Bool
}

private struct ProviderOption: Decodable, Equatable {
    let Key: String
    let Label: String
}

// Value snapshots come from the Go host. SwiftUI owns only the rendered form;
// preference persistence, login items and appearance stay with MyGo.
private enum PreferencePage: String, Decodable, Equatable {
    case general, dictation, permissions
}

private struct PreferencesState: Decodable {
    var Page = PreferencePage.general
    var Login = false
    var Dock = false
    var HasEnabledExternalIME: Bool? = nil
    var FallbackProviders: [ProviderOption]? = nil
    var SelectedFallbackProvider: String? = nil
    var VoicePresentation = 0
    var CanFollowVoiceTool: Bool? = nil
    var ShowLiveText = false
    var KeepDictationText: Bool? = nil
    var KeepDictationAudio: Bool? = nil
    var CopyDictationToClipboard = false
    var AutomaticDictationFallback: Bool? = nil
    var LocalCaptionFallback: Bool? = nil
    var DictationPolish = false
    var DictationModels: [ProviderOption]? = nil
    var SelectedDictationModel = ""
    var DictationPolishNote = ""
    var DictationPolishProblem = false
    var DictationPolishBusy = false
    var CleanupEnabled: Bool? = nil
    var CleanupSpacing: Bool? = nil
    var CleanupFilenames: Bool? = nil
    var EarlyLocalPieces: Bool? = nil
    var CanManageVocabulary = false
    var CanManageOfflineComponents = false
 var ExperimentalIMECapture: Bool? = nil
    var CanUseLocalCaptions: Bool? = nil
    var LiveTextSupported: Bool? = nil
    var LiveTextStatus: String? = nil
    var OnlyShowMiMacVoicePrompt = false
    var VoicePromptTools: String? = nil
    var DotAtBottom = false
    var Appearance = "system"
    var Dark = false
    var TextSize = 0
    var ToolbarHeight = 0.0
    var ToolbarBlurRadius = 0.0
    var ToolbarBackground: [UInt8] = [255, 255, 255]
    var ToolbarTint = 0.0
    var ToolbarLineWidth = 0.0
    var ToolbarLineOpacity = 0.0
    var ToolbarLineFade = 1.0
    var PermissionScrollRequest: UInt64 = 0
    var ManagePermissionID: Int32 = 0
    var BodySize = 13.0
    var CaptionSize = 12.0
    var Permissions: [PermissionRow] = []
    var Disabled = true
    var Error = ""

    var toolbarColor: NSColor {
        let rgb = ToolbarBackground
        return NSColor(srgbRed: CGFloat(rgb[0]) / 255, green: CGFloat(rgb[1]) / 255, blue: CGFloat(rgb[2]) / 255, alpha: 1)
    }
}

private enum VoicePresentationChoice: Int, CaseIterable {
    case miMacSphere = 0
    case dotBar = 1
    case followVoiceTool = 2

    var title: String {
        switch self {
        case .miMacSphere: return "MiMac 语音球"
        case .dotBar: return "点阵语音条"
        case .followVoiceTool: return "跟随语音工具"
        }
    }
}

@discardableResult
private func emitVoicePresentationSelection(_ index: Int, changed: (Int32, Int32) -> Void) -> Bool {
    guard VoicePresentationChoice(rawValue: index) != nil else { return false }
    changed(5, Int32(index))
    return true
}

private typealias PreferenceCallback = @convention(c) (UInt64, Int32, Int32) -> Void

@MainActor
private final class ToolbarScrollModel: ObservableObject {
    private(set) var page: PreferencePage = .general
    @Published private(set) var offset: Double = 0

    func update(page: PreferencePage, offset: Double) {
        self.page = page
        if self.offset != offset { self.offset = offset }
    }
}

private let systemPermissionsAnchor = "settings-system-permissions"

private struct ToolbarBlur: NSViewRepresentable {
    let radius: Double
    let background: NSColor
    let scrollOffset: Double

    func makeNSView(context: Context) -> ToolbarBlurView { ToolbarBlurView() }

    func updateNSView(_ view: ToolbarBlurView, context: Context) {
        view.update(radius: radius, background: background, scrollOffset: scrollOffset)
    }
}

private final class ToolbarBlurView: NSView {
    private static let colorSpace = CGColorSpace(name: CGColorSpace.sRGB)!
    private static let renderer = CIContext(options: [.workingColorSpace: colorSpace])
    private var radius = 0.0
    private var scrollOffset = 0.0
    private var renderPending = false

    init() {
        super.init(frame: .zero)
        layer = CALayer()
        wantsLayer = true
    }

    required init?(coder: NSCoder) { nil }

    override func hitTest(_ point: NSPoint) -> NSView? { nil }

    func update(radius: Double, background: NSColor, scrollOffset: Double) {
        self.radius = radius
        self.scrollOffset = scrollOffset
        layer?.backgroundColor = background.cgColor
        scheduleRender()
    }

    override func layout() {
        super.layout()
        scheduleRender()
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        scheduleRender()
    }

    override func viewDidChangeBackingProperties() {
        super.viewDidChangeBackingProperties()
        scheduleRender()
    }

    private func scheduleRender() {
        guard !renderPending, window != nil else { return }
        renderPending = true
        // SwiftUI and the clip view settle their layout before reading the
        // document. Coalesce updates to the latest geometry in this turn.
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.renderPending = false
            self.layer?.contents = self.blurredDocument()
        }
    }

    private func blurredDocument() -> CGImage? {
        guard window != nil, !bounds.isEmpty, scrollOffset > 0,
              let base = layer?.backgroundColor,
              let document = documentView else { return nil }

        // The hosting compositor isolates ordinary background filters from
        // the Form. Read only the visible document band plus the blur halo.
        let bar = convert(bounds, to: document)
        let sample = bar.insetBy(dx: -3 * radius, dy: -3 * radius).intersection(document.visibleRect)
        guard !sample.isEmpty, let bitmap = document.bitmapImageRepForCachingDisplay(in: sample) else { return nil }
        document.cacheDisplay(in: sample, to: bitmap)
        guard let image = bitmap.cgImage else { return nil }

        let scale = CGFloat(image.width) / sample.width
        let y = document.isFlipped ? sample.maxY - bar.maxY : bar.minY - sample.minY
        let output = CGRect(x: (bar.minX - sample.minX) * scale, y: y * scale,
                            width: bar.width * scale, height: bar.height * scale)
        // The Form has a transparent background. Composite it over the same
        // background as MyGo before blurring and let the overlay apply tint.
        let source = CIImage(cgImage: image)
        let background = CIImage(color: CIColor(cgColor: base)).cropped(to: source.extent)
        let blurred = source.composited(over: background).clampedToExtent()
            .applyingFilter("CIGaussianBlur", parameters: [kCIInputRadiusKey: radius * scale])
        return Self.renderer.createCGImage(blurred, from: output, format: .RGBA8, colorSpace: Self.colorSpace)
    }

    private var documentView: NSView? {
        var ancestor = superview
        while let view = ancestor {
            if let host = view as? PreferencesHostingView { return host.formScrollView?.documentView }
            ancestor = view.superview
        }
        return nil
    }
}

private struct SettingsToolbar: View {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
    @Environment(\.displayScale) private var displayScale
    @ObservedObject var scroll: ToolbarScrollModel
    let state: PreferencesState

    var body: some View {
        let offset = scroll.page == state.Page ? scroll.offset : 0
        let background = Color(nsColor: state.toolbarColor)
        let showBlur = offset > 0 && !reduceTransparency
        VStack(spacing: 0) {
            Color.clear
                .frame(height: state.ToolbarHeight)
                .background {
                    if showBlur {
                        ToolbarBlur(radius: state.ToolbarBlurRadius, background: state.toolbarColor, scrollOffset: offset)
                            .overlay(background.opacity(state.ToolbarTint))
                    } else {
                        background
                    }
                }
            if showBlur {
                let strength = min(offset / state.ToolbarLineFade, 1)
                let height = max(state.ToolbarLineWidth, 1 / displayScale)
                let opacity = state.ToolbarLineOpacity * strength * state.ToolbarLineWidth / height
                (state.Dark ? Color.white : Color.black)
                    .opacity(opacity)
                    .frame(height: height)
            }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

private struct SettingsForm: View {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency
    let toolbarScroll: ToolbarScrollModel
    let state: PreferencesState
    let scrollToPermissions: Bool
    let changed: (Int32, Int32) -> Void

    private func toggle(_ current: Bool, kind: Int32) -> Binding<Bool> {
        Binding(get: { current }, set: { changed(kind, $0 ? 1 : 0) })
    }

    private var appearance: Binding<Int> {
        let selected = ["system", "light", "dark"].firstIndex(of: state.Appearance) ?? 0
        return Binding(get: { selected }, set: { changed(3, Int32($0)) })
    }

    private var textSize: Binding<Int> {
        Binding(get: { state.TextSize }, set: { changed(4, Int32($0)) })
    }

    private var voicePresentation: Binding<Int> {
        Binding(get: { state.VoicePresentation }, set: { emitVoicePresentationSelection($0, changed: changed) })
    }

    private var fallbackProvider: Binding<Int> {
        let providers = state.FallbackProviders ?? []
        let selected = providers.firstIndex { $0.Key == (state.SelectedFallbackProvider ?? "") }.map { $0 + 1 } ?? 0
        return Binding(get: { selected }, set: { changed(20, Int32($0)) })
    }

    private var liveTextToggle: Binding<Bool> {
        Binding(
            get: { state.LiveTextSupported == false ? false : state.ShowLiveText },
            set: { value in
                guard state.LiveTextSupported != false else { return }
                changed(7, value ? 1 : 0)
            }
        )
    }

    private var liveTextToggleIdentity: String {
        "\(state.LiveTextSupported ?? true)-\(state.ShowLiveText)"
    }

    private func experimentalLabel(_ title: String) -> some View {
        HStack(spacing: 6) {
            Text(title)
            Text("实验")
                .font(.system(size: state.CaptionSize, weight: .medium))
                .foregroundStyle(.secondary)
                .padding(.horizontal, 7)
                .padding(.vertical, 2)
                .background(.quaternary, in: Capsule())
                .accessibilityHidden(true)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(title)，实验")
    }

    var body: some View {
        ScrollViewReader { proxy in
            formWithToolbar
                .onAppear {
                    if scrollToPermissions { scrollToPermissionSection(using: proxy) }
                }
                .onChange(of: scrollToPermissions) { _, requested in
                    if requested { scrollToPermissionSection(using: proxy) }
                }
        }
        .environment(\.colorScheme, state.Dark ? .dark : .light)
    }

    private func scrollToPermissionSection(using proxy: ScrollViewProxy) {
        guard state.Page == .general || state.Page == .permissions else { return }
        DispatchQueue.main.async {
            proxy.scrollTo(systemPermissionsAnchor, anchor: .top)
        }
    }

    @ViewBuilder
    private var formWithToolbar: some View {
        let pageForm = form.id(state.Page)
        if #available(macOS 26.0, *) {
            pageForm
                .onScrollGeometryChange(for: Double.self) { geometry in
                    let offset = geometry.contentOffset.y + geometry.contentInsets.top
                    return max(Double(offset), 0)
                } action: { _, offset in
                    toolbarScroll.update(page: state.Page, offset: offset)
                }
                .overlay(alignment: .top) {
                    SettingsToolbar(scroll: toolbarScroll, state: state)
                }
                .scrollEdgeEffectHidden(true, for: .top)
                .onChange(of: state.Page) { _, page in
                    if toolbarScroll.page != page { toolbarScroll.update(page: page, offset: 0) }
                }
        } else if reduceTransparency {
            pageForm.safeAreaInset(edge: .top, spacing: 0) {
                toolbarSpace.background(Color(nsColor: state.toolbarColor))
            }
        } else {
            pageForm.safeAreaInset(edge: .top, spacing: 0) {
                toolbarSpace.background(.regularMaterial)
            }
        }
    }

    private var toolbarSpace: some View {
        Color.clear
            .frame(height: state.ToolbarHeight)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }

    private var toolbarDocumentSpacer: CGFloat {
        if #available(macOS 26.0, *) { return CGFloat(state.ToolbarHeight) }
        return 0
    }

    private var form: some View {
        Form {
            let page = state.Page
            if page == .general {
                startupDisplaySection
                unifiedVoiceSection
                speechRecognitionSection
                if state.HasEnabledExternalIME == true {
                    inputMethodEnhancementSection
                }
                dictationRecordSection
                textCleanupSection
                permissionsSection
            }
            if page == .dictation {
                dictationSections
            }
            if page == .permissions {
                permissionsSection
            }
            if !state.Error.isEmpty {
                Text(state.Error)
                    .font(.system(size: state.CaptionSize))
                    .foregroundStyle(.primary)
                    .accessibilityAddTraits(.updatesFrequently)
            }
        }
        .formStyle(.grouped)
        .toggleStyle(.switch)
        .tint(.primary)
        .font(.system(size: state.BodySize))
        .disabled(state.Disabled)
        .scrollContentBackground(.hidden)
        .environment(\.colorScheme, state.Dark ? .dark : .light)
    }

    private var startupSection: some View {
        Section {
            Toggle("登录时启动", isOn: toggle(state.Login, kind: 1))
            Toggle("在 Dock 中显示", isOn: toggle(state.Dock, kind: 2))
        }
    }

    private var startupDisplaySection: some View {
        Section {
            Toggle("登录时启动", isOn: toggle(state.Login, kind: 1))
            Toggle("在 Dock 中显示", isOn: toggle(state.Dock, kind: 2))

            HStack(alignment: .center) {
                Text("外观")
                Spacer()
                Picker("外观", selection: appearance) {
                    Text("跟随系统").tag(0)
                    Text("浅色").tag(1)
                    Text("深色").tag(2)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .fixedSize()
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("appearance-row")

            HStack(alignment: .center) {
                Text("文字大小")
                Spacer()
                Picker("文字大小", selection: textSize) {
                    Text("小").tag(-1)
                    Text("标准").tag(0)
                    Text("大").tag(1)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .fixedSize()
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("text-size-row")
        } header: {
            Text("启动与显示")
                .font(.system(size: state.BodySize, weight: .semibold))
                .padding(.top, toolbarDocumentSpacer)
        }
    }

    @ViewBuilder
    private var unifiedVoiceSection: some View {
        Section {
            Picker("语音提示样式", selection: voicePresentation) {
                ForEach(VoicePresentationChoice.allCases.filter {
                    state.CanFollowVoiceTool != false || $0 != .followVoiceTool
                }, id: \.rawValue) { choice in
                    Text(choice.title).tag(choice.rawValue)
                }
            }
            .pickerStyle(.menu)
            .accessibilityIdentifier("voice-overlay-row")
            .accessibilityHint(state.CanFollowVoiceTool != false ? "跟随语音工具时，由工具决定是否显示提示" : "")

            if state.VoicePresentation == VoicePresentationChoice.dotBar.rawValue {
                Picker("点阵位置", selection: toggle(state.DotAtBottom, kind: 8)) {
                    Text("屏幕顶部").tag(false)
                    Text("屏幕底部").tag(true)
                }
                .pickerStyle(.menu)
                .accessibilityIdentifier("voice-dot-position")

                VStack(alignment: .leading, spacing: 4) {
                    Toggle(isOn: liveTextToggle) {
                        experimentalLabel("点阵实时字幕")
                    }
                        .id(liveTextToggleIdentity)
                        .accessibilityIdentifier("voice-live-text-row")
                        .disabled(!(state.LiveTextSupported ?? true))
                    if let status = state.LiveTextStatus, !status.isEmpty {
                        Text(status)
                            .font(.system(size: state.CaptionSize))
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("voice-live-text-status")
                    }
                }

                if state.ShowLiveText && state.CanUseLocalCaptions == true {
                    Toggle(isOn: toggle(state.LocalCaptionFallback ?? false, kind: 12)) {
                        experimentalLabel("用本机模型补充缺失的字幕")
                    }
                        .id(state.LocalCaptionFallback ?? false)
                        .accessibilityIdentifier("voice-local-caption-fallback")
                }
            }

        } header: {
            Text("语音提示").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    @ViewBuilder
    private var speechRecognitionSection: some View {
        Section {
            if state.CanManageVocabulary {
                HStack {
                    Text("个人热词")
                    Spacer(minLength: 8)
                    Button("管理…") { changed(26, 0) }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .accessibilityLabel("管理个人热词…")
                        .accessibilityIdentifier("speech-manage-vocabulary")
                }
            }
            if state.CanManageOfflineComponents {
                HStack {
                    Text("识别组件")
                    Spacer(minLength: 8)
                    Button("管理…") { changed(27, 0) }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .accessibilityLabel("管理识别组件…")
                        .accessibilityIdentifier("speech-manage-offline-components")
                }
            }

            VStack(alignment: .leading, spacing: 4) {
                Toggle(isOn: toggle(state.EarlyLocalPieces ?? false, kind: 25)) {
                    experimentalLabel("长句提前识别")
                }
                    .id("dictation-early-local-pieces-\(state.EarlyLocalPieces ?? false)")
                    .accessibilityIdentifier("dictation-early-local-pieces")
                Text("本机模型可在录音满 20 秒后按停顿分段，可能增加耗电。")
                    .font(.system(size: state.CaptionSize))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("dictation-early-local-pieces-help")
            }
        } header: {
            Text("语音识别").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    @ViewBuilder
    private var inputMethodEnhancementSection: some View {
        let providers = state.FallbackProviders ?? []
        let automatic = state.AutomaticDictationFallback ?? true
        Section {
            Toggle("输入法失败时自动备用转写", isOn: toggle(automatic, kind: 21))
                .id("dictation-automatic-fallback-\(automatic)")
                .accessibilityIdentifier("dictation-automatic-fallback")
                .accessibilityHint("只在本次输入法听写收尾失败后运行。云端服务需要另行授权。")

            Picker("输入法故障兜底", selection: fallbackProvider) {
                Text("Apple 语音识别").tag(0)
                ForEach(providers.indices, id: \.self) { index in
                    Text(providers[index].Label).tag(index + 1)
                }
            }
            .pickerStyle(.menu)
            .accessibilityIdentifier("dictation-fallback-provider")

            if state.VoicePresentation != VoicePresentationChoice.followVoiceTool.rawValue {
                VStack(alignment: .leading, spacing: 4) {
                    Toggle(isOn: toggle(state.OnlyShowMiMacVoicePrompt, kind: 9)) {
                        experimentalLabel("仅显示 MiMac 语音提示")
                    }
                        .id(state.OnlyShowMiMacVoicePrompt)
                        .accessibilityIdentifier("voice-prompt-suppression-row")
                    if let tools = state.VoicePromptTools, !tools.isEmpty {
                        Text("可隐藏\(tools)的录音条")
                            .font(.system(size: state.CaptionSize))
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("voice-prompt-suppression-status")
                    }
                }
            }

            Toggle(isOn: toggle(state.ExperimentalIMECapture ?? false, kind: 19)) {
                experimentalLabel("中转接收输入法原文")
            }
                .id("dictation-ime-capture-\(state.ExperimentalIMECapture ?? false)")
                .accessibilityIdentifier("dictation-ime-capture")
                .accessibilityHint("用于豆包输入法和微信输入法。听写期间会暂时接管键盘焦点。")
        } header: {
            Text("输入法增强").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    private func dictationModelSelection(_ models: [ProviderOption]) -> Binding<Int> {
        let selected = models.firstIndex { $0.Key == state.SelectedDictationModel }.map { $0 + 1 } ?? 0
        return Binding(get: { selected }, set: { index in
            if index == -1 { changed(29, 0) }
            else if index > 0 && index != selected { changed(30, Int32(index)) }
        })
    }

    private var dictationRecordSection: some View {
        Section {
            Toggle("保存最终文字", isOn: toggle(state.KeepDictationText ?? true, kind: 13))
            Toggle("保留录音", isOn: toggle(state.KeepDictationAudio ?? true, kind: 14))
            Toggle("将听写结果保留在剪贴板", isOn: toggle(state.CopyDictationToClipboard, kind: 15))
                .id(state.CopyDictationToClipboard)
                .accessibilityIdentifier("dictation-copy-clipboard-row")
                .accessibilityHint("开启后保留本次听写，供再次粘贴。关闭时保留原剪贴板内容。")
        } header: {
            Text("听写记录").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    private var textCleanupSection: some View {
        let enabled = state.CleanupEnabled ?? false
        let spacing = state.CleanupSpacing ?? false
        let filenames = state.CleanupFilenames ?? false
        return Section {
            Toggle("启用本机定稿整理", isOn: toggle(enabled, kind: 22))
                .id("dictation-cleanup-enabled-\(enabled)")
                .accessibilityIdentifier("dictation-cleanup-enabled")
                .accessibilityHint("只使用本机固定规则处理最终文字，不调用生成式或联网服务。设置在下一次按下时生效。")

            Toggle("中英文与数字间距", isOn: toggle(spacing, kind: 23))
                .id("dictation-cleanup-spacing-\(enabled)-\(spacing)")
                .accessibilityIdentifier("dictation-cleanup-spacing")
                .accessibilityHint("在汉字与拉丁字母或数字相邻处插入半角空格。")
                .disabled(!enabled)

            Toggle("文件名格式", isOn: toggle(filenames, kind: 24))
                .id("dictation-cleanup-filenames-\(enabled)-\(filenames)")
                .accessibilityIdentifier("dictation-cleanup-filenames")
                .accessibilityHint("只整理明确拼读且符合支持格式的文件名。")
                .disabled(!enabled)

            if let models = state.DictationModels {
                if models.isEmpty {
                    HStack {
                        Text("听写时使用语言模型")
                        Spacer(minLength: 8)
                        Button("选择语言模型…") { changed(29, 0) }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .accessibilityIdentifier("dictation-choose-model")
                            .disabled(state.DictationPolishBusy)
                    }
                } else {
                    Toggle(isOn: toggle(state.DictationPolish, kind: 28)) {
                        HStack(alignment: .firstTextBaseline, spacing: 8) {
                            Text("听写时使用语言模型").fixedSize()
                            Spacer(minLength: 0)
                            Text(state.DictationPolish && !state.DictationPolishProblem ? "" : state.DictationPolishNote)
                                .font(.system(size: state.CaptionSize))
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }
                    }
                    .accessibilityLabel("听写时使用语言模型")
                    .accessibilityHint(state.DictationPolishNote)
                    .accessibilityIdentifier("dictation-model-post-stop")
                    .help(state.DictationPolishNote)
                    .disabled(state.DictationPolishBusy || state.SelectedDictationModel.isEmpty)

                    Picker("整理模型", selection: dictationModelSelection(models)) {
                        if state.SelectedDictationModel.isEmpty {
                            Text("选择模型…").tag(0)
                        }
                        ForEach(models.indices, id: \.self) { index in
                            Text(models[index].Label).tag(index + 1)
                        }
                        Divider()
                        Text("管理语言模型…").tag(-1)
                    }
                    .pickerStyle(.menu)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .disabled(state.DictationPolishBusy)
                    .accessibilityIdentifier("dictation-polish-model")
                    .help(state.DictationPolishNote)
                }
            }
        } header: {
            Text("文字整理").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    @ViewBuilder
    private var dictationSections: some View {
        Section {
            Picker("语音提示样式", selection: voicePresentation) {
                ForEach(VoicePresentationChoice.allCases.filter {
                    state.CanFollowVoiceTool != false || $0 != .followVoiceTool
                }, id: \.rawValue) { choice in
                    Text(choice.title).tag(choice.rawValue)
                }
            }
            .pickerStyle(.menu)
            .accessibilityIdentifier("voice-overlay-row")
            .accessibilityHint(state.CanFollowVoiceTool != false ? "跟随语音工具时，由工具决定是否显示提示" : "")

            if state.VoicePresentation == VoicePresentationChoice.dotBar.rawValue {
                Picker("点阵位置", selection: toggle(state.DotAtBottom, kind: 8)) {
                    Text("屏幕顶部").tag(false)
                    Text("屏幕底部").tag(true)
                }
                .pickerStyle(.menu)
                .accessibilityIdentifier("voice-dot-position")
            }
        }

        if state.VoicePresentation != VoicePresentationChoice.followVoiceTool.rawValue {
            Section {
                if state.VoicePresentation == VoicePresentationChoice.dotBar.rawValue {
                    VStack(alignment: .leading, spacing: 4) {
                        Toggle(isOn: liveTextToggle) {
                            experimentalLabel("点阵实时字幕")
                        }
                            .id(liveTextToggleIdentity)
                            .accessibilityIdentifier("voice-live-text-row")
                            .disabled(!(state.LiveTextSupported ?? true))
                        if let status = state.LiveTextStatus, !status.isEmpty {
                            Text(status)
                                .font(.system(size: state.CaptionSize))
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                                .accessibilityIdentifier("voice-live-text-status")
                        }
                    }

                    if state.ShowLiveText && state.CanUseLocalCaptions == true {
                        Toggle(isOn: toggle(state.LocalCaptionFallback ?? false, kind: 12)) {
                            experimentalLabel("用本机模型补充缺失的字幕")
                        }
                            .id(state.LocalCaptionFallback ?? false)
                            .accessibilityIdentifier("voice-local-caption-fallback")
                    }
                }

                VStack(alignment: .leading, spacing: 4) {
                    Toggle(isOn: toggle(state.OnlyShowMiMacVoicePrompt, kind: 9)) {
                        experimentalLabel("仅显示 MiMac 语音提示")
                    }
                        .id(state.OnlyShowMiMacVoicePrompt)
                        .accessibilityIdentifier("voice-prompt-suppression-row")
                    if let tools = state.VoicePromptTools, !tools.isEmpty {
                        Text("可隐藏\(tools)的录音条")
                            .font(.system(size: state.CaptionSize))
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("voice-prompt-suppression-status")
                    }
                }
            }
        }

        Section {
            Toggle(isOn: toggle(state.ExperimentalIMECapture ?? false, kind: 19)) {
                experimentalLabel("中转接收输入法原文")
            }
                .id(state.ExperimentalIMECapture ?? false)
                .accessibilityIdentifier("dictation-ime-capture")
                .accessibilityHint("用于豆包输入法和微信输入法。听写期间会暂时接管键盘焦点。")
        }

        Section {
            Toggle("保存最终文字", isOn: toggle(state.KeepDictationText ?? true, kind: 13))
            Toggle("保留录音", isOn: toggle(state.KeepDictationAudio ?? true, kind: 14))
            Toggle("将听写结果保留在剪贴板", isOn: toggle(state.CopyDictationToClipboard, kind: 15))
                .id(state.CopyDictationToClipboard)
                .accessibilityIdentifier("dictation-copy-clipboard-row")
                .accessibilityHint("开启后保留本次听写，供再次粘贴。关闭时保留原剪贴板内容。")
        } header: {
            Text("听写记录").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    private var appearanceSection: some View {
        Section {
            HStack(alignment: .center) {
                Text("外观")
                Spacer()
                Picker("外观", selection: appearance) {
                    Text("跟随系统").tag(0)
                    Text("浅色").tag(1)
                    Text("深色").tag(2)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .fixedSize()
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("appearance-row")

            HStack(alignment: .center) {
                Text("文字大小")
                Spacer()
                Picker("文字大小", selection: textSize) {
                    Text("小").tag(-1)
                    Text("标准").tag(0)
                    Text("大").tag(1)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .fixedSize()
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("text-size-row")
        } header: {
            Text("显示").font(.system(size: state.BodySize, weight: .semibold))
        }
    }

    @ViewBuilder
    private var permissionsSection: some View {
        if !state.Permissions.isEmpty {
            Section {
                ForEach(state.Permissions, id: \.ID) { permission in
                    LabeledContent(permission.Title) {
                        if permission.Granted {
                            Label(permission.Status, systemImage: "checkmark.circle")
                                .foregroundStyle(.green)
                        } else {
                            Text(permission.Status).foregroundStyle(.secondary)
                        }
                    }
                }
                HStack {
                    Spacer(minLength: 0)
                    Button("管理权限…") { changed(6, state.ManagePermissionID) }
                        .accessibilityIdentifier("manage-system-permissions")
                }
            } header: {
                Text("系统权限")
                    .font(.system(size: state.BodySize, weight: .semibold))
                    .id(systemPermissionsAnchor)
            }
        }
    }
}

private final class PreferencesHostingView: NSHostingView<SettingsForm> {
    var toolbarHeight: CGFloat = 0 {
        didSet { needsLayout = true }
    }

    private(set) weak var formScrollView: NSScrollView?

    override func layout() {
        super.layout()
        formScrollView = nil
        applySettingsScrollerStyle(in: self)
    }

    override func hitTest(_ point: NSPoint) -> NSView? {
        // The native form covers MyGo's draggable toolbar.
        let local = convert(point, from: superview)
        let fromTop = isFlipped ? local.y - bounds.minY : bounds.maxY - local.y
        if fromTop >= 0 && fromTop < toolbarHeight { return nil }
        return super.hitTest(point)
    }

    private func applySettingsScrollerStyle(in view: NSView) {
        if let scroll = view as? NSScrollView {
            if formScrollView == nil { formScrollView = scroll }
            if scroll.scrollerStyle != .overlay { scroll.scrollerStyle = .overlay }
            if !scroll.autohidesScrollers { scroll.autohidesScrollers = true }
            let insets = scroll.scrollerInsets
            if insets.top != toolbarHeight || insets.left != 0 || insets.bottom != 0 || insets.right != 0 {
                scroll.scrollerInsets = NSEdgeInsets(top: toolbarHeight, left: 0, bottom: 0, right: 0)
            }
        }
        for child in view.subviews {
            applySettingsScrollerStyle(in: child)
        }
    }
}

@MainActor
private final class PreferencesHost {
    private let window: NSWindow
    private let view: PreferencesHostingView
    private var constraints: [NSLayoutConstraint] = []
    private let token: UInt64
    private let callback: PreferenceCallback
    private let toolbarScroll = ToolbarScrollModel()
    private var closed = false
    private var fallbackProviders: [ProviderOption] = []
    private var dictationModels: [ProviderOption]?

    init(window: NSWindow, left: Double, top: Double, right: Double, bottom: Double,
         token: UInt64, callback: @escaping PreferenceCallback) {
        self.window = window
        self.token = token
        self.callback = callback
        view = PreferencesHostingView(rootView: SettingsForm(
            toolbarScroll: toolbarScroll, state: PreferencesState(), scrollToPermissions: false,
            changed: { _, _ in }
        ))
        view.translatesAutoresizingMaskIntoConstraints = false
        // The first General section reserves the toolbar space in document
        // content. AppKit's title-bar safe area would count that space twice.
        view.safeAreaRegions = []
        let content = window.contentView!
        content.addSubview(view)
        constraints = [
            view.leadingAnchor.constraint(equalTo: content.leadingAnchor, constant: left),
            view.trailingAnchor.constraint(equalTo: content.trailingAnchor, constant: -right),
            view.topAnchor.constraint(equalTo: content.topAnchor, constant: top),
            view.bottomAnchor.constraint(equalTo: content.bottomAnchor, constant: -bottom)
        ]
        NSLayoutConstraint.activate(constraints)
    }

    func update(_ json: UnsafePointer<CChar>) -> Int32 {
        guard !closed else { return 2 }
        let data = Data(String(cString: json).utf8)
        guard let state = try? JSONDecoder().decode(PreferencesState.self, from: data),
              state.BodySize.isFinite, state.BodySize >= 12,
              state.ToolbarHeight.isFinite, state.ToolbarHeight >= 0,
              state.ToolbarBlurRadius.isFinite, state.ToolbarBlurRadius >= 0,
              state.ToolbarBackground.count == 3,
              (0...1).contains(state.ToolbarTint),
              (0...1).contains(state.ToolbarLineWidth),
              (0...1).contains(state.ToolbarLineOpacity),
              state.ToolbarLineFade.isFinite, state.ToolbarLineFade > 0,
              state.CaptionSize.isFinite, state.CaptionSize >= 12,
              (-1...1).contains(state.TextSize),
              VoicePresentationChoice(rawValue: state.VoicePresentation) != nil,
              ["system", "light", "dark"].contains(state.Appearance) else { return 1 }
        let providers = state.FallbackProviders ?? []
        fallbackProviders = providers
        dictationModels = state.DictationModels
        view.toolbarHeight = CGFloat(state.ToolbarHeight)
        let scrollToPermissions = state.PermissionScrollRequest != 0
        view.rootView = SettingsForm(
            toolbarScroll: toolbarScroll, state: state, scrollToPermissions: scrollToPermissions,
            changed: { [weak self] kind, value in
                guard let self, !self.closed else { return }
                guard kind != 20 || self.fallbackProviders == providers else { return }
                guard (kind != 30 && kind != 28) || self.dictationModels == state.DictationModels else { return }
                self.callback(self.token, kind, value)
            }
        )
        return 0
    }

    func close() {
        guard !closed else { return }
        closed = true
        view.rootView = SettingsForm(
            toolbarScroll: toolbarScroll, state: PreferencesState(), scrollToPermissions: false,
            changed: { _, _ in }
        )
        NSLayoutConstraint.deactivate(constraints)
        constraints.removeAll()
        view.removeFromSuperview()
    }
}

@MainActor
@_cdecl("MiMacPreferencesCreate")
public func createPreferences(_ rawWindow: UnsafeRawPointer?, _ left: Double, _ top: Double,
                       _ right: Double, _ bottom: Double, _ token: UInt64,
                       _ callback: @escaping @convention(c) (UInt64, Int32, Int32) -> Void) -> UnsafeMutableRawPointer? {
    guard Thread.isMainThread, let rawWindow,
          [left, top, right, bottom].allSatisfy({ $0.isFinite && $0 >= 0 }) else { return nil }
    let window = Unmanaged<NSWindow>.fromOpaque(rawWindow).takeUnretainedValue()
    guard window.contentView != nil else { return nil }
    let host = PreferencesHost(window: window, left: left, top: top, right: right, bottom: bottom,
                               token: token, callback: callback)
    return Unmanaged.passRetained(host).toOpaque()
}

@MainActor
@_cdecl("MiMacPreferencesUpdate")
public func updatePreferences(_ rawHost: UnsafeRawPointer?, _ json: UnsafePointer<CChar>?) -> Int32 {
    guard Thread.isMainThread, let rawHost, let json else { return 1 }
    return Unmanaged<PreferencesHost>.fromOpaque(rawHost).takeUnretainedValue().update(json)
}

@MainActor
@_cdecl("MiMacPreferencesClose")
public func closePreferences(_ rawHost: UnsafeRawPointer?) {
    guard Thread.isMainThread, let rawHost else { return }
    let host = Unmanaged<PreferencesHost>.fromOpaque(rawHost).takeRetainedValue()
    host.close()
}
