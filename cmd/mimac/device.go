// [INPUT] 设备与插件状态
// [OUTPUT] 主窗刷新与监听准入
// [POS] 主线程的设备状态与界面同步。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/devices"
)

// The host owns the monitor lifetime, independently of disposable settings
// windows. Monitor callbacks and all methods here run on the MyGo main thread.
func (s *shell) toggleDeviceMonitor() {
	if s.closing || s.deviceNeedsRestart || s.powerInputBlocked() {
		return
	}
	s.deviceReadSequence++ // A discovery result must not overwrite live monitor state.
	s.deviceReadBusy = false
	if s.monitor != nil {
		err := s.plugins.Disable(s.deviceModule())
		s.deviceStatus = "已停止监听"
		s.deviceDetail = ""
		s.deviceTone = toneNeutral
		if err != nil {
			s.deviceNeedsRestart = true
			s.deviceStatus = "请重启 MiMac"
			s.deviceTone = toneError
			s.report.Error = fmt.Sprintf("device stop: %v", err)
		}
		s.invalidateDeviceView()
		return
	}
	s.deviceNeedsPermission = false
	s.deviceLastPress = ""
	s.deviceTone = toneNeutral
	s.deviceStatus = "等待支持的遥控器"
	s.deviceDetail = ""
	err := s.plugins.Enable(s.deviceModule())
	if err != nil {
		if errors.Is(err, xiaomi.ErrInputMonitoringRequired) {
			s.deviceNeedsPermission = true
			s.deviceStatus = "需要输入监控权限"
			s.deviceDetail = ""
			s.deviceTone = toneWarning
		} else if errors.Is(err, xiaomi.ErrMonitorRestartRequired) {
			s.deviceNeedsRestart = true
			s.deviceStatus = "请重启 MiMac"
			s.deviceTone = toneError
		} else {
			s.deviceStatus = "无法开始监听"
			s.deviceTone = toneError
		}
	}
	s.invalidateDeviceView()
}

func (s *shell) handleDeviceEvent(event xiaomi.MonitorEvent) {
	if s.closing || s.powerInputBlocked() || s.remoteState.stopPending {
		return
	}
	if id := s.remoteState.deviceID; id != "" && event.Device.ID() != "" && event.Device.ID() != id {
		// A foreign report cannot borrow this monitor's reservation or replace
		// its connection. Account for physical edges without dispatching actions.
		_, _ = s.coordinator.acceptEdges(event, true, false)
		return
	}
	var accepted bool
	var err error
	if s.editButton != "" {
		accepted, err = s.coordinator.acceptWhileShortcutRecording(event)
	} else if !s.remoteHasReservation() {
		// Observe down edges until native suppression is confirmed. This
		// isolation still delivers up edges to release Core's frozen plan.
		accepted, err = s.coordinator.acceptEdges(event, true, false)
	} else {
		accepted, err = s.coordinator.accept(event)
	}
	s.report.Core = s.coordinator.report()
	if accepted {
		switch event.State {
		case xiaomi.MonitorStateConnected:
			s.remoteState.deviceID = event.Device.ID()
			if generation := event.Device.Generation(); generation != s.battery.generation {
				s.battery.clear()
				s.battery.generation = generation
				s.refreshBatteryForVisiblePage()
			}
		case xiaomi.MonitorStateWaiting, xiaomi.MonitorStateDisconnected, xiaomi.MonitorStateAmbiguous, xiaomi.MonitorStateUnsupported:
			s.battery.clear()
		}
	}
	// Core may accept an observed physical press while rejecting its start
	// preflight. Keep accepted-edge diagnostics even when that event has an
	// error; stale identities still return accepted=false and stay uncounted.
	if accepted {
		for _, edge := range event.Edges {
			s.report.LastButtonAt = time.Now().UTC().Format(time.RFC3339Nano)
			if s.report.ButtonDowns == nil {
				s.report.ButtonDowns = make(map[string]int)
				s.report.ButtonUps = make(map[string]int)
			}
			if edge.Kind == xiaomi.EdgeDown {
				s.report.ButtonDowns[edge.Press.PhysicalButtonID()]++
			} else {
				s.report.ButtonUps[edge.Press.PhysicalButtonID()]++
			}
		}
	}
	if err != nil {
		if accepted && (event.State == xiaomi.MonitorStateConnected || event.State == xiaomi.MonitorStateDisconnected) {
			s.remoteDeviceEvent(event)
		}
		s.outputNeedsPermission = errors.Is(err, keyoutput.ErrPermissionRequired)
		s.report.Error = fmt.Sprintf("core event: %v", err)
		s.deviceStatus = "按键处理异常"
		s.deviceTone = toneError
		s.invalidateDeviceView()
		return
	}
	if !accepted {
		return
	}
	// A source fault can arrive while a physical press is active. The route
	// watcher leaves recovery deferred until Core has observed a matching
	// release; reconsider only then, without touching HID.
	for _, edge := range event.Edges {
		if edge.Kind == devices.EdgeUp {
			if connection := s.liveAudio.connection; connection != nil {
				s.recoverFailedLiveAudio(connection)
			}
			break
		}
	}
	if len(event.Edges) == 0 {
		if s.report.MonitorStates == nil {
			s.report.MonitorStates = make(map[string]int)
		}
		s.report.MonitorStates[event.State]++
	}
	switch event.State {
	case "connected":
		s.deviceNeedsConnection = false
		s.deviceStatus = "正在监听"
		s.deviceDetail = ""
		s.deviceTone = toneActive
	case "waiting", "disconnected":
		s.deviceNeedsConnection = true
		s.deviceStatus = "等待支持的遥控器"
		s.deviceDetail = ""
		s.deviceTone = toneNeutral
	case "ambiguous":
		s.deviceNeedsConnection = false
		s.deviceStatus = "发现多个匹配项"
		s.deviceDetail = "暂时无法确定遥控器"
		s.deviceTone = toneWarning
	case "unsupported":
		s.deviceNeedsConnection = false
		s.deviceStatus = "按键格式暂不支持"
		s.deviceDetail = ""
		s.deviceTone = toneWarning
	case "report_error":
		s.deviceStatus = "按键信号异常"
		s.deviceDetail = ""
		s.deviceTone = toneWarning
	}
	for _, edge := range event.Edges {
		if edge.Kind == xiaomi.EdgeDown {
			if _, known := s.activeProfile().Button(edge.Press.PhysicalButtonID()); known && s.editButton == "" {
				s.selectedButton = edge.Press.PhysicalButtonID()
				if s.page == pageMappings {
					s.revealButton = s.selectedButton
				}
			}
		}
		label := s.buttonLabel(edge.Press.PhysicalButtonID())
		action := "已按下"
		if edge.Kind == devices.EdgeCancel {
			action = "已取消"
		} else if edge.Kind == xiaomi.EdgeUp {
			action = "已松开"
			if event.State != "connected" {
				action = "已结束"
			}
		}
		s.deviceLastPress = label + " " + action
	}
	if event.State == xiaomi.MonitorStateConnected || event.State == xiaomi.MonitorStateDisconnected {
		s.remoteDeviceEvent(event)
	}
	s.invalidateDeviceView()
}

func (s *shell) invalidateDeviceView() {
	s.syncKeyboardGate()
	s.syncVoiceOverlay()
	s.updateTrayMenu()
	s.invalidateOnboardingWindow()
	s.invalidateSettingsModal()
}

func (s *shell) openInputPermissionSettings() {
	_ = mygo.Shell.OpenExternal("x-apple.systempreferences:com.apple.preference.security?Privacy_ListenEvent")
}
