
// Appended to SettingsForm.swift only by test_dictation_model_layout.sh.
@main struct DictationFormLayout {
    @MainActor static func main() {
        _ = NSApplication.shared.setActivationPolicy(.prohibited)
        for size in [12.0, 13.0, 15.0] {
            verify(size)
        }
    }

    @MainActor static func verify(_ size: Double) {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 680),
                              styleMask: .borderless, backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        defer { window.close() }

        var state = PreferencesState()
        state.Disabled = false
        state.BodySize = size
        state.CaptionSize = max(12, size - 1)
        state.ToolbarHeight = 52
        state.CanManageVocabulary = true
        state.CanManageOfflineComponents = true
        state.Permissions = (1...3).map { PermissionRow(ID: Int32($0), Title: "权限", Status: "未授权", Granted: false) }
        state.DictationModels = [
            ProviderOption(Key: "a", Label: "local-A"),
            ProviderOption(Key: "b", Label: "local-B"),
            ProviderOption(Key: "c", Label: String(repeating: "C", count: 120))
        ]
        let toolbar = ToolbarScrollModel()
        func form() -> SettingsForm {
            SettingsForm(toolbarScroll: toolbar, state: state, scrollToPermissions: false,
                         changed: { _, _ in preconditionFailure("render changed the selection") })
        }
        let host = PreferencesHostingView(rootView: form())
        host.frame = NSRect(x: 184.5, y: 0, width: 715.5, height: 680)
        host.safeAreaRegions = []
        host.toolbarHeight = 52
        window.contentView!.addSubview(host)
        func layout() {
            host.layoutSubtreeIfNeeded()
            RunLoop.current.run(until: Date(timeIntervalSinceNow: 0.2))
            host.layoutSubtreeIfNeeded()
            precondition(!window.isVisible && !window.isKeyWindow)
        }
        layout()
        guard let scroll = host.formScrollView, let document = scroll.documentView,
              document.frame.height > scroll.contentView.frame.height else {
            preconditionFailure("form did not become scrollable")
        }
        scroll.contentView.scroll(to: NSPoint(x: 0, y: document.frame.height - scroll.contentView.frame.height))
        scroll.reflectScrolledClipView(scroll.contentView)
        layout()
        let initial = (window.frame, document.frame.height, scroll.contentView.bounds.minY)
        let cases = [
            ("idle", "", false, false, ""),
            ("saving", "", false, true, ""),
            ("first", "a", false, false, "停录后发送文字至 127.0.0.1，本机服务可能转发"),
            ("enable", "a", true, false, ""),
            ("switching", "a", true, true, ""),
            ("changed", "b", true, false, ""),
            ("long", "c", false, false, "停录后发送文字至 " + String(repeating: "x", count: 128) + "，可能计费"),
            ("restored", "b", true, false, ""),
            ("failure", "b", true, false, "切换失败，仍使用原模型。")
        ]
        for (step, id, enabled, busy, note) in cases {
            state.SelectedDictationModel = id
            state.DictationPolish = enabled
            state.DictationPolishBusy = busy
            state.DictationPolishNote = note
            state.DictationPolishProblem = step == "failure"
            host.rootView = form()
            layout()
            let height = document.frame.height - initial.1
            let offset = scroll.contentView.bounds.minY - initial.2
            print(size, step, "height change", height, "offset change", offset)
            precondition(window.frame == initial.0 && host.formScrollView === scroll && scroll.documentView === document)
            precondition(abs(height) <= 0.5 && abs(offset) <= 0.5, "form moved during " + step)
        }
    }
}
