// [INPUT] Workspace settings, catalog generations, offline transfer hooks, memory size, bound device profile and guide.
// [OUTPUT] Workspace, device status rows and grouped, wrapping connection instructions.
// [POS] Workspace view and persistent UI state. Update CLAUDE.md.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Settings state survives disposal of the settings window.
type settingsState struct {
	keyboardAccess permissionGuideSnapshot
	pageHistoryStack
	mappingView    mappingViewState
	battery        remoteBatteryState
	selectedButton string
	revealButton   string

	permissionScrollRequest uint64
	permissionScrollApplied uint64

	profile               mappingProfile
	mappingPath           string
	inputBindingsPath     string
	bindings              inputBindings
	mappingError          string
	mappingLoadFailed     bool
	menuOpen              bool
	editButton            string
	recorderAccelerators  map[*mygo.MenuItem]string
	recorderFocus         ui.Handle
	recorderModifier      ui.KeyCode
	outputNeedsPermission bool
	outputNeedsRestart    bool

	deviceReadBusy                 bool
	deviceNeedsConnection          bool
	deviceReadSequence             uint64
	deviceStatus                   string
	deviceDetail                   string
	deviceNeedsPermission          bool
	deviceNeedsRestart             bool
	deviceLastPress                string
	deviceTone                     statusTone
	brandMark                      *ui.SVG
	modelAssets                    map[string]modelArtwork
	navigationSymbols              map[symbolKey]*ui.Bitmap
	appIcon                        *ui.Bitmap
	socialIcons                    map[string]*ui.SVG
	voiceToolIcons                 map[string]*voiceToolIcon
	aboutError                     string
	settingsModalID                string
	sheet                          *settingsSheet
	licenses                       *licenseModal
	privacy                        []privacySection
	modalScroll                    *ui.ScrollState
	keyboardModal                  keyboardSettingsModalSnapshot
	offlineFilesExpanded           bool
	deviceConnectionModalProfileID string
	settingsModalFromOnboarding    bool
	pluginFilter                   pluginCategory
	cloudProviderStatuses          map[string]bool
	cloudProviderLabels            map[string]speechModelLabels
	cloudDisplay                   *cloudSpeechDisplay
	cloudSpeechConfiguredChoices   []speechProvider
	cloudProviderStatusesLoaded    bool
	cloudProviderStatusesBusy      bool
	cloudProviderStatusSequence    uint64
	cloudProviderRefreshPending    bool
	catalogEditInstance            uint64
	offlineResources               string
	offlineTransfers               mlxTransferIO
	modelMemoryBytes               uint64
	modelTransfers                 map[string]*modelTransfer
	vocabularyEditor               vocabularyEditorState
}

type settingsPage string

const (
	pageGeneral  settingsPage = "通用"
	pageAbout    settingsPage = "关于"
	pageMappings settingsPage = "按键映射"
	pageHistory  settingsPage = "听写记录"
	pagePlugins  settingsPage = "插件"
)

func windowCloseShortcut(c *ui.Context) bool {
	return (c.Shortcut(ui.Cmd, ui.KeyW) || c.Shortcut(0, ui.KeyEscape)) && !c.ShortcutRepeated()
}

func (s *shell) settings(c *ui.Context) {
	s.syncRecorderAccelerators()
	if s.editButton == "" && s.settingsModalID == "" && windowCloseShortcut(c) {
		if !s.dismissPermissionGuide(permissionGuideTraceCloseShortcut) && s.window != nil {
			s.window.Close()
			return
		}
	}
	a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
	c.SetTheme(&a.theme)
	if s.page == "" {
		s.page = initialWorkspacePage
	}
	if s.page != pageMappings {
		s.clearReadyIndicator()
	}
	s.settingsSplit(c, a, sidebarEntries, sidebarIconSize, s.page, s.navigate, func() {
		s.settingsEntry(c, a, func() { s.navigate(pageAbout) })
	}, func(scroll *ui.ScrollState) {
		switch s.page {
		case pageHistory:
			s.historySettings(c, a, scroll)
		case pageMappings:
			// The preview and its 13-row reference frame stay anchored.
			// Only the options list inside the mapping view can scroll.
			settingsContentInsets(ui.Box(c).Fill().MinWidth(0).MinHeight(0)).Children(func() {
				s.mappingSettings(c, a)
			})
		case pagePlugins:
			settingsScroll(c, s.page, scroll, func() { s.pluginSettings(c, a) })
		case pageGeneral:
			settingsScroll(c, s.page, scroll, func() { s.preferencesFormFallback(c, a) })
		case pageAbout:
			settingsScroll(c, s.page, scroll, func() { s.aboutSettings(c, a) })
		}
	})
	if s.window == nil && !s.settingsModalFromOnboarding {
		s.renderSettingsModal(c, a)
	}
}

func (s *shell) deviceSettings(c *ui.Context, a appearance) {
	s.deviceSettingsForProfile(c, a, s.activeProfile().ID)
}

func (s *shell) deviceSettingsForProfile(c *ui.Context, a appearance, profileID string) {
	plugin := s.activeDevicePlugin()
	for _, candidate := range s.deviceProfiles {
		if candidate.Profile.ID == profileID {
			plugin = candidate
			break
		}
	}
	profile := plugin.Profile
	selected := profile.ID == s.activeProfile().ID
	connection := "未选择"
	if selected {
		connection = s.deviceConnectionLabel()
	}
	settingsGroup(c, a, func() {
		ui.Row(c).AlignItems(ui.Center).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).
			Gap(spaceSM).Padding(settingsRowPadding, 0).Children(func() {
			ui.Text(c, profile.Name).Grow(1).MinWidth(0).FontSize(a.fonts.body).FontWeight(600)
			if selected {
				s.remoteBatteryIndicator(c, a, ui.End)
			} else {
				ui.Text(c, "选择此设备后检测电量").Shrink(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			}
		})
		sectionLine(c, a)
		settingsValueRow(c, &a.theme, a.fonts.body, "连接", connection)
		sectionLine(c, a)
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).AlignItems(ui.Center).Justify(ui.End).Gap(spaceSM).Children(func() {
			if appButton(c, a, "蓝牙设置", false).Clicked() {
				s.performSetupAction(setupBluetoothConnection)
			}
			if selected && s.canRetryDeviceDetection() && appButton(c, a, "重试", false).Clicked() {
				s.detectDevice()
			}
		})
		if selected && s.deviceDetail != "" {
			ui.Text(c, s.deviceDetail).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Padding(spaceSM, 0)
		}
		// The first-use guide is for connection only. Its draft must not
		// start an audio retry or open the workspace permission flow.
		if s.settingsModalFromOnboarding {
			return
		}
		if action := s.nextSetupAction(); selected && action != setupNone {
			ui.Row(c).FillWidth().Justify(ui.End).Gap(spaceSM).Padding(spaceSM, 0).Children(func() {
				if action != setupBluetoothConnection && appButton(c, a, action.label(), false).Clicked() {
					s.performSetupAction(action)
				}
				if action == setupBluetoothPermission || action == setupBluetoothConnection {
					_, _, blocked := s.audioRetryBlocked()
					if appButton(c, a, "重新连接音频", blocked).Clicked() && !blocked {
						s.performSetupAction(setupRetryAudio)
					}
				}
			})
		}
		if selected && s.deviceNeedsPermission {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, "请在权限设置中授权输入监控").Grow(1).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
				if appButton(c, a, "打开权限设置", false).Clicked() {
					s.closeSettingsModal()
					s.focusWorkspacePage(pageGeneral)
					s.showPermissionGuide()
				}
			})
		}
	})
	// People open the first-use guide for the instructions themselves.
	// Keep them visible when discovery finishes or the remote wakes up.
	if s.settingsModalFromOnboarding || !selected || s.deviceNeedsConnection || connection != "已连接" {
		guide := profile.ConnectionGuide
		if guide.FirstPairing == "" {
			guide.FirstPairing = "按照设备说明进入配对模式，然后在蓝牙设置中选择设备连接。"
		}
		if guide.Reconnect == "" {
			guide.Reconnect = "唤醒设备，然后在蓝牙设置中连接。"
		}
		instruction := func(title, detail string) func() {
			return func() {
				ui.Column(c).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).Padding(settingsRowPadding, 0).Gap(spaceXS).Children(func() {
					ui.Text(c, title).FillWidth().FontSize(a.fonts.body).FontWeight(600)
					ui.Text(c, detail).FillWidth().FontSize(a.fonts.body).TextColor(a.theme.TextMuted)
				})
			}
		}
		settingsListGroup(c, a,
			instruction("首次连接", guide.FirstPairing),
			instruction("已经配对", guide.Reconnect),
		).Role(ui.RoleGroup).Label("连接说明")
	}
}

// Connection is a projection of discovery or the existing live device owner,
// independently of whether the user has enabled mapped output.
func (s *shell) deviceConnectionLabel() string {
	if s.monitor != nil && s.coordinator != nil && s.coordinator.core.Snapshot().Connected {
		return "已连接"
	}
	if s.deviceReadBusy {
		return "正在检测"
	}
	switch s.deviceStatus {
	case "", "未启用", "已停止监听":
		return "未连接"
	case "等待支持的遥控器", "未连接":
		return "未连接"
	case "已连接", "正在监听", "按键格式暂不支持":
		return "已连接"
	case "检测失败":
		return "检测失败"
	default:
		if strings.HasPrefix(s.deviceStatus, "发现 ") {
			return "未连接"
		}
		return "检测失败"
	}
}

func (s *shell) canRetryDeviceDetection() bool {
	return s.deviceStatus == "检测失败" && !s.deviceReadBusy && s.monitor == nil
}

func (s *shell) detectDevice() {
	discover := s.activeDevicePlugin().Discover
	if discover == nil {
		return
	}
	s.deviceReadSequence++
	sequence := s.deviceReadSequence
	s.deviceReadBusy = true
	s.deviceStatus = "正在检测"
	s.deviceTone = toneNeutral
	go func() {
		result, err := discover()
		mygo.RunOnMain(func() {
			if s.closing || sequence != s.deviceReadSequence {
				return
			}
			s.deviceReadBusy = false
			s.deviceDetail = ""
			s.deviceTone = toneNeutral
			s.deviceNeedsConnection = err == nil && result.Count == 0
			switch {
			case err != nil:
				s.deviceStatus = "检测失败"
				s.deviceTone = toneError
			case result.Count == 0:
				s.deviceStatus = "未连接"
			case result.Count > 1:
				s.deviceStatus = fmt.Sprintf("发现 %d 个匹配项", result.Count)
				s.deviceTone = toneWarning
			default:
				s.deviceStatus = "已连接"
				if !result.Supported {
					s.deviceStatus = "按键格式暂不支持"
					s.deviceTone = toneWarning
				}
			}
			if err == nil && s.monitor == nil {
				s.battery.observeDiscovery(result)
				if result.Count == 1 && result.Supported && !s.battery.available {
					s.refreshBatteryForVisiblePage()
				}
			}
			s.invalidateDeviceView()
		})
	}()
}

func settingsValueRow(c *ui.Context, t *ui.Theme, size float32, label, value string) {
	ui.Row(c).Gap(spaceLG).AlignItems(ui.Center).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).Padding(settingsRowPadding, 0).Children(func() {
		ui.Text(c, label).MinWidth(labelColumnWidth).Shrink(0).SingleLine().FontSize(size)
		ui.Text(c, value).Grow(1).Shrink(1).MinWidth(0).FontSize(size).TextColor(t.TextMuted).TextAlign(ui.End)
	})
}
