// [INPUT] Device intent, reconciled capabilities, recovery slots and first-run progress.
// [OUTPUT] Native menus with separate insert and copy commands for unsent dictation.
// [POS] MyGo tray projection. AppKit owns placement, tracking and dismissal.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"hash/maphash"
	"strings"
	"sync"
	"weak"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/audiosession"
)

type trayMenuHost interface {
	SetMenu(*mygo.Menu)
	Destroy()
}

type trayDevice struct {
	id, label         string
	checked, disabled bool
}

type trayState struct {
	remote, keyboard            trayDevice
	recovery                    string
	recoveryDisabled            bool
	permission                  permissionGuideID
	permissionLabel, onboarding string
	trayRetrieval
}

// Compare the issuing press, disposition and a process-local fingerprint
// without retaining discarded text or PCM in a menu.
var trayTextSeed = maphash.MakeSeed()

type trayRetrieval struct {
	current     uint64
	slot        dictationCopyReceipt
	receipt     weak.Pointer[dictationDeliveryNotice]
	currentLen  int
	notice      string
	interrupted weak.Pointer[interruptedDictation]
	late        weak.Pointer[string]
	recording   weak.Pointer[audiosession.ReceiverPCM]
	saving      bool
}

func (s *shell) trayRetrieval() (r trayRetrieval) {
	if text := s.uninsertedDictation; text != "" {
		r.slot = s.uninsertedReceipt
		r.current, r.currentLen = maphash.String(trayTextSeed, text), len(text)
		if n := s.dictationDeliveryNotice; n != nil {
			r.notice, r.receipt = n.message, weak.Make(n)
		}
	}
	if job := s.interruptedDictation; job != nil && job.text != "" {
		r.interrupted = weak.Make(job)
	}
	if len(s.lateDictationResults) > 0 {
		r.late = weak.Make(&s.lateDictationResults[0])
	}
	if hasRetainedInterruptedRecording(s.interruptedRecording) {
		r.recording, r.saving = weak.Make(s.interruptedRecording), s.interruptedRecordingSavePending
	}
	return r
}

// The system category title depends on the OS version. Resolve it once,
// outside the recurring device projection.
var trayOutputTitle = sync.OnceValue(func() string {
	return permissionGuideRowFor(permissionGuidePostEvent).title
})

type trayPermissionGap struct {
	id     permissionGuideID
	access permissionGuideAccess
}

func (g trayPermissionGap) suffix() string {
	if g.id == 0 {
		return ""
	}
	switch g.access {
	case permissionGuideUnknown:
		return "待检查"
	case permissionGuideRestricted:
		return "权限受限"
	}
	if g.id == permissionGuideBluetooth {
		return "语音待授权"
	}
	return "待授权"
}

func (g trayPermissionGap) rank() int {
	switch {
	case g.id == 0:
		return 0
	case g.access == permissionGuideUnknown:
		return 1
	case g.access == permissionGuideRestricted:
		return 3
	default:
		return 2
	}
}

func (s *shell) trayPermissions(remote, keys bool) (r, k trayPermissionGap, target permissionGuideID, label string) {
	if !remote && !keys {
		return // The setup guide falls back to a selected but disabled device.
	}
	var count int
	var check, confirmed bool
	for _, id := range s.requiredPermissionGuideIDs() {
		if id == permissionGuideBluetooth && !s.activeDevicePlugin().UsesBluetoothAudio {
			continue
		}
		access, _ := permissionGuideAccessForID(s.keyboardAccess, id)
		if access == permissionGuideGranted {
			continue
		}
		gap := trayPermissionGap{id, access}
		if remote && id != permissionGuideMicrophone && gap.rank() > r.rank() {
			r = gap
		}
		if keys && id != permissionGuideBluetooth && gap.rank() > k.rank() {
			k = gap
		}
		count++
		uncertain := access == permissionGuideRestricted || access == permissionGuideUnknown
		check = check || uncertain
		if target == 0 || !confirmed && !uncertain {
			target, confirmed = id, !uncertain
		}
	}
	switch {
	case check:
		label = "检查系统权限…"
	case count > 1:
		label = "系统权限…"
	case target == permissionGuidePostEvent:
		label = trayOutputTitle() + "权限…"
	case target != 0:
		label = permissionGuideRowFor(target).title + "权限…"
	}
	return
}

func (s *shell) trayRemoteStatus(on bool, gap trayPermissionGap) string {
	switch {
	case s.mappingLoadFailed:
		return "设置不可用"
	case s.remoteNeedsRestart():
		return "需重启"
	case s.powerState.stopping && !s.remoteBusy() || s.report.AudioCleanupFailed:
		return "清理未完成"
	case s.remoteState.stopPending:
		return "正在停用"
	case !on:
		return ""
	case s.powerPaused():
		return "已暂停"
	case gap.id != 0:
		return gap.suffix()
	case s.remoteState.err != nil:
		return "未就绪"
	case s.remoteBusy() || s.remoteState.reservationRetry.phase == reservationWaiting:
		return "正在连接"
	case !s.remoteHasReservation():
		return "等待连接"
	}
	label, tone := s.remoteStatus()
	switch label {
	case "请启用语音插件", "请选择语音工具", "请检查语音配置":
		return "语音未配置"
	case "输出已暂停", "输出未就绪":
		return label
	case "正在准备音频", "正在读取配置":
		return "准备中"
	}
	if tone == toneError || tone == toneWarning {
		return "语音未就绪"
	}
	return ""
}

func (s *shell) trayKeyboardStatus(on bool, gap trayPermissionGap) string {
	switch {
	case s.mappingLoadFailed:
		return "设置不可用"
	case s.plugins.Failure(keyboard.ProfileID) != nil:
		return "需重启"
	case !on:
		return ""
	case s.powerInputBlocked():
		return "已暂停"
	case gap.id != 0:
		return gap.suffix()
	}
	label, ready, _ := s.keyboardDeviceStatus()
	switch {
	case ready:
		return ""
	case label == "正在准备":
		return "准备中"
	case label == "请选择可用的语音识别工具":
		return "语音未配置"
	default:
		return "语音未就绪"
	}
}

func trayLabel(name, status string) string {
	if status == "" {
		return name
	}
	return name + "（" + status + "）"
}

func (s *shell) trayOnboardingLabel() string {
	if !s.initialOnboarding || s.onboarding.record.Completed {
		return ""
	}
	if s.onboarding.record.Started && (s.onboarding.window == nil || s.onboarding.step != onboardingStepWelcome) {
		return "继续设置…"
	}
	return "首次设置…"
}

func (s *shell) projectTray() trayState {
	profile := s.activeProfile()
	name := strings.TrimSpace(profile.Name)
	if name == "" {
		name = profile.ID
	}
	remote, keys := s.remoteSwitchOn(), s.keyboardSettings().Intent != inputIntentOff
	r, k, target, label := s.trayPermissions(remote, keys)
	blocked := s.closing || s.audioQuitPending || s.report.AudioCleanupFailed || s.keyboardInput.timer != nil
	recovery := s.remoteRecoveryAction()
	return trayState{
		remote: trayDevice{
			id: profile.ID, label: trayLabel(name, s.trayRemoteStatus(remote, r)),
			checked: remote, disabled: profile.ID == "" || s.remoteSwitchDisabled(),
		},
		keyboard: trayDevice{
			id: s.keyboardProfile.Profile.ID, label: trayLabel(keyboard.Name, s.trayKeyboardStatus(keys, k)), checked: keys,
			disabled: blocked || s.mappingLoadFailed || s.keyboardProfile.Profile.ID != keyboard.ProfileID ||
				s.plugins.Failure(keyboard.ProfileID) != nil || !s.mappingChangeAllowed(),
		},
		recovery: recovery, recoveryDisabled: recovery != "" && (s.remoteButtonDisabled() || s.audioQuitPending || s.closing),
		permission: target, permissionLabel: label, onboarding: s.trayOnboardingLabel(),
		trayRetrieval: s.trayRetrieval(),
	}
}

func (s *shell) showPage(page settingsPage) {
	if s.closing || s.modalSaving() {
		return
	}
	s.focusWorkspacePage(page)
	if page == pageMappings {
		s.invalidateDeviceView()
	}
}

func (s *shell) updateTrayMenu() {
	if s.closing || s.tray == nil {
		return
	}
	state := s.projectTray()
	if state == s.trayState {
		return
	}
	s.trayState = state
	s.tray.SetMenu(mygo.NewMenu(s.trayItems(state)))
}

func (s *shell) traySwitch(row trayDevice, remote bool) *mygo.MenuItem {
	return &mygo.MenuItem{Type: mygo.MenuItemCheckbox, Label: row.label, Checked: row.checked, Disabled: row.disabled,
		Click: func(item *mygo.MenuItem, _ *mygo.Window) {
			// MyGo toggles the native item before Click. Invalidate even if the
			// command is rejected or the persisted state remains unchanged.
			s.trayState = trayState{}
			defer s.updateTrayMenu()
			now := s.projectTray()
			current := now.keyboard
			if remote {
				current = now.remote
			}
			if row.disabled || current.disabled || row.id != current.id || row.checked != current.checked || item.Checked == current.checked {
				return
			}
			if remote {
				s.setWorkspaceRemote(row.id, item.Checked)
			} else if err := s.toggleWorkspaceKeyboard(item.Checked); err != nil {
				s.toolError = "无法更改键盘状态"
			}
		}}
}

func (s *shell) trayItems(state trayState) []*mygo.MenuItem {
	items := []*mygo.MenuItem{s.traySwitch(state.remote, true), s.traySwitch(state.keyboard, false)}
	if state.recovery != "" {
		items = append(items, &mygo.MenuItem{Label: state.recovery, Disabled: state.recoveryDisabled, Click: func(*mygo.MenuItem, *mygo.Window) {
			now := s.projectTray()
			if !state.recoveryDisabled && !now.recoveryDisabled && state.recovery == now.recovery && state.remote.id == now.remote.id {
				s.toggleRemote()
			}
		}})
	}
	if state.permission != 0 {
		items = append(items, &mygo.MenuItem{Label: state.permissionLabel, Click: func(*mygo.MenuItem, *mygo.Window) {
			if s.closing || s.modalSaving() {
				return
			}
			s.refreshRemotePermissions()
			if id := s.projectTray().permission; id != 0 {
				s.showPermissionGuideFor(id, permissionGuideOverview)
			}
		}})
	}
	if state.trayRetrieval != (trayRetrieval{}) {
		items = append(items, mygo.Separator())
		items = append(items, s.trayRetrievalItems(state.trayRetrieval)...)
	}
	items = append(items, mygo.Separator(),
		&mygo.MenuItem{Label: "听写记录…", Click: func(*mygo.MenuItem, *mygo.Window) { s.showPage(pageHistory) }},
		&mygo.MenuItem{Label: "按键映射…", Click: func(*mygo.MenuItem, *mygo.Window) { s.showPage(pageMappings) }},
		&mygo.MenuItem{Label: "设置…", Click: s.openPreferences})
	if state.onboarding != "" {
		items = append(items, &mygo.MenuItem{Label: state.onboarding, Click: func(*mygo.MenuItem, *mygo.Window) {
			if s.trayOnboardingLabel() != "" && !s.modalSaving() {
				s.openOnboarding(true, permissionGuideContinuation{})
			}
		}})
	}
	return append(items, mygo.Separator(), &mygo.MenuItem{Label: "退出 " + mygo.App.Name(), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }})
}

func (s *shell) trayRetrievalItems(r trayRetrieval) (items []*mygo.MenuItem) {
	if r.currentLen != 0 {
		if r.notice != "" {
			items = append(items, &mygo.MenuItem{Label: r.notice, Disabled: true})
		}
		if r.slot.canInsert {
			items = append(items, &mygo.MenuItem{Label: "插入到当前光标", Click: func(*mygo.MenuItem, *mygo.Window) {
				s.insertUnsent(r, insertAtCurrentFocus)
			}})
		}
		label := "复制本次听写"
		switch r.slot.delivery {
		case dictationAvailableToCopy:
			label = "复制未写入的听写"
		case dictationSentUnverified, dictationClipboardRestoreFailed:
			label = "复制待核对的听写"
		}
		items = append(items, &mygo.MenuItem{Label: label, Click: func(*mygo.MenuItem, *mygo.Window) {
			if s.currentTrayDictation(r) {
				s.copyUninsertedDictation()
			}
		}})
	}
	if r.interrupted.Value() != nil {
		items = append(items, &mygo.MenuItem{Label: "复制上次中断的听写", Click: func(*mygo.MenuItem, *mygo.Window) {
			job := s.interruptedDictation
			if s.closing || job == nil || job != r.interrupted.Value() || job.text == "" {
				return
			}
			if s.writeDictationClipboard(job.text) == nil && job == s.interruptedDictation {
				s.forgetInterruptedDictation()
				s.updateTrayMenu()
			}
		}})
	}
	if r.late.Value() != nil {
		items = append(items, &mygo.MenuItem{Label: "复制此前未送达的听写", Click: func(*mygo.MenuItem, *mygo.Window) {
			if !s.closing && len(s.lateDictationResults) > 0 && &s.lateDictationResults[0] == r.late.Value() {
				s.copyLateDictationResult()
			}
		}})
	}
	if r.recording.Value() != nil {
		label := "存储上次中断的录音…"
		if r.saving {
			label = "正在存储上次中断的录音…"
		}
		items = append(items, &mygo.MenuItem{Label: label, Disabled: r.saving, Click: func(_ *mygo.MenuItem, win *mygo.Window) {
			if !r.saving && r.recording.Value() == s.interruptedRecording {
				s.saveInterruptedRecording(win)
			}
		}})
	}
	return
}
