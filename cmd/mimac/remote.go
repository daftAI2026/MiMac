// [INPUT] Remote generation, reservation and shared audio host.
// [OUTPUT] Target-based device switching and remote teardown on the shared host.
// [POS] Remote lifecycle.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

const remotePlugin = "remote-control"

var (
	errRemoteCleanupPending = errors.New("remote control: audio cleanup is not confirmed")
	errRemoteNoReservation  = errors.New("remote control: monitor did not return a voice-key reservation")
)

type remoteVoiceReservation interface {
	Close() error
}

type remoteReserveFunc func(snapshotPath string) (remoteVoiceReservation, error)

type remoteState struct {
	deviceID              string
	enabling              bool
	autoEnableAttempted   bool // One attempt per confirmed permission cycle.
	readPermissions       func() permissionGuideSnapshot
	permissionPoll        *time.Timer
	reservation           remoteVoiceReservation
	reservationGeneration uint64
	reserve               remoteReserveFunc
	snapshotPath          string
	postMain              func(func())
	closeAudio            func(context.Context, *audioSessionHost) error
	cleanedAudio          *audiosession.Runtime
	reserveQueued         uint64
	reserveQueueSequence  uint64
	cleanupSequence       uint64
	reservationRetry      remoteReservationRetry
	retryAfter            remoteReservationRetryAfterFunc
	retryNow              func() time.Time
	reserveInFlight       bool
	cleanupInFlight       bool
	stopPending           bool
	suppressInputPrompt   bool
	reportRecovery        bool
	err                   error
}

// Monitor callbacks bind this logical slot even before takeover. Global
// state (sessions and leases) remains on the one shared Core.
func (s *shell) remoteSnapshot() bridge.Snapshot {
	if s.remoteState.deviceID == "" {
		return s.coordinator.core.Snapshot()
	}
	return s.coordinator.core.SnapshotForDevice(s.remoteState.deviceID)
}

func (s *shell) disconnectRemote() error {
	if s.remoteState.deviceID == "" {
		return nil
	}
	state := s.remoteSnapshot()
	if !state.Connected {
		return nil
	}
	device, err := bridge.NewDevice(state.DeviceID, state.Generation)
	if err != nil {
		return err
	}
	_, err = s.coordinator.accept(xiaomi.MonitorEvent{State: xiaomi.MonitorStateDisconnected, Device: device})
	return err
}

func (s *shell) otherInputOnline() bool {
	if s.coordinator == nil {
		return false
	}
	for _, device := range s.coordinator.core.ConnectedDevices() {
		if device.ID() != s.remoteState.deviceID {
			return true
		}
	}
	return false
}

// A shared host survives a local disconnect. A connection-bound host can
// only be retired by its exact owner. Never look up a replacement at finish.
func (s *shell) remoteAudioOwner(generation uint64) *audioSessionHost {
	h := s.audioSession
	if h == nil {
		return nil
	}
	if h.system != nil && h.connection == nil {
		return nil
	}
	if h.owner.Generation() != 0 {
		if !s.ownsAudioHost(h) || h.owner.ID() != s.remoteState.deviceID || h.owner.Generation() != generation {
			return nil
		}
	} else if s.otherInputOnline() {
		return nil
	}
	return h
}

func (s *shell) remoteStart() (func() error, error) {
	stop := func() error { return s.stopRemotePlugin() }
	if s.monitor == nil {
		return stop, errors.New("remote control: Xiaomi monitor is unavailable")
	}
	if err := s.configureRemoteReservation(); err != nil {
		return stop, err
	}
	if s.remoteState.snapshotPath == "" {
		path, err := hostDataPath("voice-mapping-recovery.plist")
		if err != nil {
			return stop, fmt.Errorf("remote control: user config directory: %w", err)
		}
		s.remoteState.snapshotPath = path
	}
	s.remoteState.err = nil
	if s.coordinator != nil {
		snapshot := s.remoteSnapshot()
		if snapshot.Connected {
			if err := s.acquireRemoteReservation(snapshot.Generation, true); err != nil {
				if s.beginRemoteReservationRetry(snapshot.Generation, err, true) {
					return stop, nil
				}
				s.remoteState.err = err
				return stop, err
			}
		}
	}
	return stop, nil
}

func (s *shell) configureRemoteReservation() error {
	if s.remoteState.reserve != nil {
		return nil
	}
	s.remoteState.reserve = func(path string) (remoteVoiceReservation, error) {
		monitor, ok := s.monitor.(interface {
			ReserveVoiceKey(string) (*xiaomi.VoiceKeyReservation, error)
		})
		if !ok {
			return nil, errors.New("remote control: monitor does not support voice-key reservation")
		}
		reservation, err := monitor.ReserveVoiceKey(path)
		if reservation == nil {
			return nil, err
		}
		return reservation, err
	}
	return nil
}

func (s *shell) acquireRemoteReservation(generation uint64, starting bool) (err error) {
	defer func() { s.recordRemoteRecovery("acquire", generation, err) }()
	if s.closing || s.powerInputBlocked() || generation == 0 || s.coordinator == nil || s.remoteState.reserve == nil {
		return nil
	}
	if s.remoteState.cleanupInFlight || s.remoteState.stopPending {
		return nil
	}
	if !starting && !s.remoteEnabled() {
		return nil
	}
	snapshot := s.remoteSnapshot()
	if !snapshot.Connected || snapshot.Generation != generation {
		return nil
	}
	if s.remoteState.reservation != nil {
		if s.remoteState.reservationGeneration == generation {
			return nil
		}
		return errors.New("remote control: prior device reservation is still owned")
	}
	if s.audioSession != nil && snapshot.HasSession {
		return errors.New("remote control: finish the active voice session before takeover")
	}
	if s.remoteState.snapshotPath == "" {
		path, err := hostDataPath("voice-mapping-recovery.plist")
		if err != nil {
			return fmt.Errorf("remote control: user config directory: %w", err)
		}
		s.remoteState.snapshotPath = path
	}
	s.remoteState.reserveInFlight = true
	reservation, err := s.remoteState.reserve(s.remoteState.snapshotPath)
	s.remoteState.reserveInFlight = false
	if reservation != nil {
		// A non-nil reservation returned with an error still owns native
		// recovery resources and must remain reachable by Stop.
		s.remoteState.reservation = reservation
		s.remoteState.reservationGeneration = generation
	}
	if err != nil {
		s.remoteState.err = err
		return err
	}
	if reservation == nil {
		s.remoteState.err = errRemoteNoReservation
		return errRemoteNoReservation
	}
	if err := s.reconcileRemoteKeys(); err != nil {
		s.remoteState.err = err
		return err
	}
	s.remoteState.err = nil
	s.syncVoiceBinding()
	return nil
}

func (s *shell) stopRemotePlugin() error {
	if !s.otherInputOnline() {
		s.clearDictationDeliveryNotice()
	}
	s.cancelRemoteReservationRetry()
	if s.coordinator != nil {
		if err := s.disconnectRemote(); err != nil {
			s.remoteState.err = err
			return err
		}
		if !s.otherInputOnline() && s.coordinator.sink != nil && len(s.coordinator.sink.Held()) != 0 {
			s.remoteState.err = errors.New("remote control: synthesized keys are still held")
			return s.remoteState.err
		}
	}
	reservation := s.remoteState.reservation
	if reservation == nil {
		return nil
	}
	if host := s.remoteAudioOwner(s.remoteState.reservationGeneration); host != nil && s.remoteState.cleanedAudio != host.runtime {
		if host.runtime == nil {
			s.remoteState.err = errRemoteCleanupPending
			return s.remoteState.err
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := host.close(ctx)
		if err != nil {
			s.remoteState.err = errors.Join(errRemoteCleanupPending, err)
			return s.remoteState.err
		}
		s.remoteState.cleanedAudio = host.runtime
	}
	if err := reservation.Close(); err != nil {
		s.remoteState.err = err
		return err
	}
	s.remoteState.reservation = nil
	s.remoteState.reservationGeneration = 0
	s.remoteState.err = nil
	s.syncVoiceBinding()
	return nil
}

func (s *shell) remoteHasReservation() bool {
	if s.coordinator == nil {
		return false
	}
	return s.remoteHasReservationWith(s.remoteSnapshot())
}

func (s *shell) remoteHasReservationWith(snapshot bridge.Snapshot) bool {
	if s.powerInputBlocked() || s.remoteState.reservation == nil || s.remoteState.err != nil ||
		s.remoteState.reserveInFlight || s.remoteState.cleanupInFlight || s.remoteState.stopPending ||
		!s.remoteEnabled() || s.plugins.Failure(remotePlugin) != nil || s.coordinator == nil {
		return false
	}
	return snapshot.Connected && snapshot.Generation == s.remoteState.reservationGeneration
}

func (s *shell) remoteEnabled() bool {
	return s.plugins != nil && s.plugins.Active(remotePlugin)
}

func (s *shell) remoteBusy() bool {
	if s.remoteState.enabling || s.liveAudio.retiring || s.remoteState.reserveInFlight || s.remoteState.cleanupInFlight ||
		s.remoteState.stopPending || s.remoteState.reserveQueued != 0 {
		return true
	}
	return s.remoteNeedsRestart()
}

func (s *shell) remoteNeedsRestart() bool {
	if s.deviceNeedsRestart || s.outputNeedsRestart {
		return true
	}
	if s.plugins != nil {
		for _, id := range []string{remotePlugin, xiaomiPlugin, outputPlugin, audioSessionPlugin} {
			if s.plugins.Failure(id) != nil {
				return true
			}
		}
	}
	return false
}

const remoteEnableLabel = "启用遥控器"

func (s *shell) remoteButtonLabel() string {
	if s.remoteNeedsRestart() {
		return "恢复失败"
	}
	if s.powerState.stopping && !s.remoteBusy() {
		return "重试清理"
	}
	if s.powerState.resumeRemote && !s.remoteBusy() {
		return "停用遥控器"
	}
	if s.remoteEnabled() && s.remoteState.reservationRetry.phase == reservationWaiting {
		return "停用遥控器"
	}
	if s.remoteBusy() {
		return "准备中"
	}
	if s.remoteEnabled() {
		return "停用遥控器"
	}
	if s.toggleRecoveryNeeded() {
		return toggleRecoveryLabel
	}
	return remoteEnableLabel
}

// remoteStatus projects existing owners into one UI result. A connected HID
// lease alone does not mean the selected voice action is executable.
func (s *shell) remoteStatus() (string, statusTone) {
	if s.remoteNeedsRestart() {
		return "恢复失败", toneError
	}
	if s.powerState.stopping && !s.remoteBusy() {
		return "请重试清理", toneWarning
	}
	if s.powerPaused() {
		return "已暂停", toneNeutral
	}
	if !s.audioQuitPending && s.report.AudioCleanupFailed && strings.HasPrefix(s.report.Error, "audio shutdown: ") {
		return "清理未完成，请再次退出", toneError
	}
	if s.deviceNeedsPermission {
		return "需要输入监控权限", toneWarning
	}
	if s.outputNeedsPermission {
		return "需要辅助功能权限", toneWarning
	}
	if s.remoteState.err != nil {
		return "恢复失败", toneError
	}
	if s.remoteState.stopPending {
		return "正在停用", toneNeutral
	}
	if s.remoteState.reservationRetry.phase == reservationWaiting {
		return "正在连接", toneNeutral
	}
	if s.remoteBusy() {
		return "正在连接", toneNeutral
	}
	if s.toggleRecoveryNeeded() {
		if !s.toggleRecoveryReady() {
			return "请先停用遥控器并结束语音", toneWarning
		}
		return "请确认语音工具已结束", toneWarning
	}
	if !s.remoteEnabled() {
		return "未启用", toneNeutral
	}
	var snapshot bridge.Snapshot
	if s.coordinator != nil {
		snapshot = s.remoteSnapshot()
	}
	if !s.remoteHasReservationWith(snapshot) {
		if s.coordinator != nil && !snapshot.Connected {
			return "等待遥控器", toneNeutral
		}
		return "正在连接", toneNeutral
	}
	if _, err := s.selectedVoiceAction(); err != nil && !s.directTextVoiceSelected() {
		label := s.remoteSetupPrompt()
		return label, toneNeutral
	}
	if s.outputFaulted() {
		return "输出已暂停", toneWarning
	}
	if s.directTextVoiceSelected() && s.outputNeedsPermission {
		return "请允许辅助功能权限", toneNeutral
	}
	if !s.directTextVoiceSelected() && (!s.plugins.Active(outputPlugin) || s.coordinator.sink == nil) {
		return "输出未就绪", toneWarning
	}
	if s.voiceStartBlocked != "" {
		return s.voiceStartBlocked, toneNeutral
	}
	if label, tone, applies := s.liveAudioStatus(snapshot); applies {
		return label, tone
	}
	if voice := presentVoiceSession(snapshot); voice.label != "" {
		return voice.label, toneActive
	}
	if notice := s.dictationDeliveryNotice; notice != nil {
		return notice.message, toneNeutral
	}
	return "已启用", toneActive
}

func (s *shell) remoteSetupPrompt() string {
	active := false
	for _, tool := range s.tools {
		if !tool.active {
			continue
		}
		active = true
		if tool.id == s.currentVoiceTool {
			if tool.busy {
				return "正在读取配置"
			}
			return "请检查语音配置"
		}
	}
	if !active {
		return "请启用语音插件"
	}
	return "请选择语音工具"
}

func (s *shell) remoteLabel() string    { label, _ := s.remoteStatus(); return label }
func (s *shell) remoteTone() statusTone { _, tone := s.remoteStatus(); return tone }

func (s *shell) remoteSwitchOn() bool {
	return s.remoteIntentAllowsStart() || s.remoteEnabled() || s.powerState.resumeRemote
}

func (s *shell) remoteRecoveryAction() string {
	action := s.remoteButtonLabel()
	if action == toggleRecoveryLabel || action == "重试清理" {
		return action
	}
	return ""
}

func (s *shell) remoteSwitchDisabled() bool {
	if s.mappingLoadFailed || s.closing || s.audioQuitPending || s.report.AudioCleanupFailed ||
		s.remoteButtonDisabled() || s.remoteRecoveryAction() != "" || s.keyboardInput.timer != nil {
		return true
	}
	// Cancelling a pending resume must remain possible while suspended.
	if s.powerState.resumeRemote && !s.powerState.stopping {
		return false
	}
	return s.powerState.resumeMonitor || !s.mappingChangeAllowed()
}

func (s *shell) setWorkspaceRemote(profileID string, enabled bool) {
	if s.remoteSwitchDisabled() || enabled == s.remoteSwitchOn() {
		return
	}
	if enabled && profileID != s.activeProfile().ID {
		if err := s.selectDeviceProfile(profileID); err != nil {
			s.toolError = "请先停用当前设备，再切换遥控器"
			return
		}
	}
	// An enabled intent may still be waiting for its first permission or lease.
	if !enabled && !s.remoteEnabled() && !s.powerState.resumeRemote {
		if !s.setRemoteManuallyDisabled(true) {
			s.toolError = "无法停用遥控器"
		}
		s.invalidateDeviceView()
		return
	}
	s.toggleRemote()
}

func (s *shell) toggleRemote() {
	if s.closing || s.plugins == nil {
		return
	}
	if s.powerState.resumeRemote || s.powerState.resumeMonitor || s.powerState.stopping {
		if s.powerState.resumeRemote && !s.powerState.stopping {
			s.setRemoteManuallyDisabled(true)
		}
		s.cancelPowerResume()
		s.stopForPowerWhenReady()
		s.invalidateDeviceView()
		return
	}
	if s.powerPaused() || s.remoteBusy() {
		return
	}
	if s.remoteEnabled() {
		s.setRemoteManuallyDisabled(true)
		s.beginRemoteStop()
		return
	}
	if s.toggleRecoveryNeeded() {
		s.requestToggleRecovery()
		return
	}
	if !s.setRemoteManuallyDisabled(false) {
		return
	}
	s.enableRemote(true)
	if s.tray != nil {
		s.refreshRemotePermissions()
	}
}

func (s *shell) setRemoteManuallyDisabled(disabled bool) bool {
	defer s.updateTrayMenu()
	intent := inputIntentOn
	if disabled {
		intent = inputIntentOff
	}
	if err := s.persistInputIntent(legacyXiaomiProfileID, intent); err != nil {
		s.mappingLoadFailed = true
		s.mappingError = "设备意图保存失败，自动启用已阻止"
		log.Printf("remote intent: %v", err)
		return false
	}
	// The new file owns input intent after the first explicit operation.
	// Keep the legacy field clear in memory so unrelated preference saves do
	// not write a second durable copy of that intent.
	s.preferencesState.value.RemoteManuallyDisabled = false
	return true
}

func (s *shell) enableRemote(requestPermission bool) {
	if s.mappingLoadFailed || s.remoteState.enabling || s.remoteEnabled() {
		return
	}
	s.remoteState.enabling = true
	s.remoteState.autoEnableAttempted = true
	defer func() {
		s.remoteState.enabling = false
		s.scheduleRemotePermissionPoll()
		s.invalidateDeviceView()
	}()
	if err := s.requireDeviceAccess(); err != nil {
		s.remoteState.err = err
		return
	}
	s.remoteState.err = nil
	s.deviceNeedsPermission = false
	if requestPermission {
		// Input-source selection is a user-triggered global change. A failure
		// leaves remote mappings available; voice actions retain their live gate.
		_ = s.ensureSelectedVoiceInputSource()
	}
	if err := s.enableInputPlugin(remotePlugin, requestPermission); err != nil {
		s.remoteState.err = err
		if errors.Is(err, xiaomi.ErrInputMonitoringRequired) {
			s.deviceNeedsPermission = true
			s.deviceStatus = "需要输入监控权限"
			s.deviceTone = toneWarning
		}
		if errors.Is(err, xiaomi.ErrMonitorRestartRequired) ||
			s.plugins.Failure(remotePlugin) != nil || s.plugins.Failure(xiaomiPlugin) != nil {
			s.deviceNeedsRestart = true
		}
		s.syncVoiceBinding()
		return
	}
	s.armRemoteReservationRetry()
	s.syncVoiceBinding()
	s.refreshRemoteOutput(requestPermission)
}

// refreshRemoteOutput is safe to call after mapping and tool configuration
// changes. It never opens a target or starts microphone capture.
func (s *shell) refreshRemoteOutput(requestPermission bool) {
	defer s.refreshLiveAudio()
	if s.plugins == nil || s.coordinator == nil || !s.remoteHasReservation() {
		return
	}
	if s.directTextVoiceSelected() {
		s.outputNeedsPermission = !textoutput.HasAccess()
		if s.outputNeedsPermission {
			if requestPermission {
				textoutput.RequestAccess()
			}
			return
		}
	}
	if !s.coordinator.hasExecutableMapping() || s.plugins.Active(outputPlugin) {
		return
	}
	if !keyoutput.HasAccess() {
		s.outputNeedsPermission = true
		if requestPermission {
			keyoutput.RequestAccess()
		}
		s.invalidateDeviceView()
		return
	}
	if err := s.plugins.Enable(outputPlugin); err != nil {
		s.outputNeedsPermission = errors.Is(err, keyoutput.ErrPermissionRequired)

		return
	}
	s.outputNeedsPermission = false

}

func (s *shell) beginRemoteStop() {
	if s.closing || s.remoteState.stopPending || s.remoteState.cleanupInFlight {
		return
	}
	s.cancelRemoteReservationRetry()
	// Stopping the remote adapter cancels any explicit TIS intent that was
	// waiting for tool discovery; cleanup completion must not revive it later.
	s.pendingInputSource = nil
	s.remoteState.stopPending = true
	s.remoteState.cleanupInFlight = true
	s.remoteState.cleanupSequence++
	sequence := s.remoteState.cleanupSequence
	var disconnectErr error
	if s.coordinator != nil {
		disconnectErr = s.disconnectRemote()
		s.report.Core = s.coordinator.report()
	}
	host := s.remoteAudioOwner(s.remoteState.reservationGeneration)
	s.closeRemoteInput(host, func(audioErr error) {
		s.finishRemoteStop(sequence, host, disconnectErr, audioErr)
	})
}

func (s *shell) remoteDeviceEvent(event xiaomi.MonitorEvent) {
	if event.State != xiaomi.MonitorStateConnected || len(event.Edges) == 0 {
		s.recordRemoteRecovery("device:"+event.State, event.Device.Generation(), nil)
	}
	if s.closing || s.powerInputBlocked() {
		return
	}
	if event.State == xiaomi.MonitorStateConnected {
		if s.remoteEnabled() && event.Device.Generation() != 0 {
			if s.remoteState.reservationRetry.generation != 0 &&
				s.remoteState.reservationRetry.generation != event.Device.Generation() {
				s.cancelRemoteReservationRetry()
			}
			s.queueRemoteReserve(event.Device.Generation())
		}
		for _, edge := range event.Edges {
			if edge.Kind == xiaomi.EdgeUp {
				s.retryPendingInputSourceSelection()
				break
			}
		}
		return
	}
	if event.State == xiaomi.MonitorStateDisconnected &&
		s.remoteState.reservationRetry.generation == event.Device.Generation() {
		s.cancelRemoteReservationRetry()
		s.syncVoiceBinding()
	}
	if event.State != xiaomi.MonitorStateDisconnected ||
		s.remoteState.reservation == nil ||
		s.remoteState.reservationGeneration != event.Device.Generation() ||
		s.remoteState.cleanupInFlight || s.remoteState.stopPending {
		return
	}
	s.beginRemoteDisconnectCleanup(event.Device.Generation())
}

func (s *shell) queueRemoteReserve(generation uint64) {
	if s.powerInputBlocked() || generation == 0 || s.remoteState.reserveQueued == generation ||
		s.remoteState.reservation != nil || s.remoteState.cleanupInFlight ||
		s.remoteState.stopPending || !s.remoteEnabled() {
		return
	}
	if s.remoteState.reservationRetry.blocks(generation) {
		return
	}
	if s.remoteState.reservationRetry.generation != 0 {
		s.cancelRemoteReservationRetry()
	}
	s.remoteState.reserveQueueSequence++
	queueSequence := s.remoteState.reserveQueueSequence
	retryEpoch := s.remoteState.reservationRetry.epoch
	s.remoteState.reserveQueued = generation
	s.postRemoteMain(func() {
		if s.remoteState.reserveQueueSequence != queueSequence || s.remoteState.reserveQueued != generation {
			return
		}
		s.remoteState.reserveQueued = 0
		if s.remoteState.reservationRetry.epoch != retryEpoch || s.closing || s.powerInputBlocked() ||
			!s.remoteEnabled() || s.remoteState.cleanupInFlight || s.remoteState.stopPending ||
			s.remoteState.reservationRetry.blocks(generation) {
			s.retryPendingInputSourceSelection()
			return
		}
		s.reserveConnectedRemote(generation)
		// The queued reservation is no longer a barrier. Complete an explicit
		// input-source choice before the refreshed route starts using the target.
		s.retryPendingInputSourceSelection()
		s.syncVoiceBinding()
		s.refreshRemoteOutput(false)
		s.invalidateDeviceView()
	})
}

func (s *shell) beginRemoteDisconnectCleanup(generation uint64) {
	if s.closing || s.remoteState.cleanupInFlight || s.remoteState.stopPending {
		return
	}
	if s.remoteState.reservationRetry.generation == generation {
		s.cancelRemoteReservationRetry()
	}
	s.remoteState.cleanupInFlight = true
	s.remoteState.cleanupSequence++
	sequence := s.remoteState.cleanupSequence
	host := s.remoteAudioOwner(generation)
	if host == nil {
		s.postRemoteMain(func() {
			s.finishRemoteDisconnect(sequence, generation, nil, nil)
		})
		return
	}
	s.closeRemoteInput(host, func(audioErr error) {
		s.finishRemoteDisconnect(sequence, generation, host, audioErr)
	})
}

// A shared host retains its Runtime and desktop lease. Only the exact
// remote connection can be retired by a monitor stop or disconnect.
func (s *shell) closeRemoteInput(h *audioSessionHost, done func(error)) {
	if h == nil || h.system == nil || h.connection == nil {
		s.closeRemoteAudio(h, done)
		return
	}
	connection, post := h.connection, s.remoteState.postMain
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := connection.Close(ctx)
		postRemoteMainWith(post, func() {
			if h.connection != connection {
				done(errLiveAudioClosed)
				return
			}
			done(err)
		})
	}()
}

func (s *shell) closeRemoteAudio(host *audioSessionHost, done func(error)) {
	if host == nil {
		s.postRemoteMain(func() { done(nil) })
		return
	}
	if host.cancel != nil {
		host.cancel()
	}
	closeAudio := s.remoteState.closeAudio
	post := s.remoteState.postMain
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		var err error
		if closeAudio != nil {
			err = closeAudio(ctx, host)
		} else if host.runtime != nil {
			err = host.close(ctx)
		}
		cancel()
		postRemoteMainWith(post, func() { done(err) })
	}()
}

// Called only after the captured owner confirmed Close. A stale completion
// has no authority to disable a replacement plugin or detach its route.
func (s *shell) releaseRemoteAudio(host *audioSessionHost) error {
	if !s.ownsAudioHost(host) {
		return nil
	}
	if host.system != nil {
		host.owner, host.connection, host.prepare, host.deliver, host.closeResources = bridge.Device{}, nil, nil, nil, nil
		host.identity = recognitionIdentity{}
		s.liveAudio.owner, s.liveAudio.connection, s.liveAudio.generation = bridge.Device{}, nil, 0
		s.liveAudio.identity = recognitionIdentity{}
		s.audioResources, s.audioResourcesReady, s.audioResourcesBeforeStart, s.audioResourcesDeliver, s.audioResourcesClose = nil, nil, nil, nil, nil
		return nil
	}
	s.remoteState.cleanedAudio = host.runtime
	if s.plugins.Active(audioSessionPlugin) {
		return s.plugins.Disable(audioSessionPlugin)
	}
	s.detachAudioSession(host)
	return nil
}

func (s *shell) finishRemoteStop(sequence uint64, host *audioSessionHost, disconnectErr, audioErr error) {
	if s.closing {
		return
	}
	if sequence != s.remoteState.cleanupSequence {
		return
	}
	s.remoteState.cleanupInFlight = false
	s.remoteState.stopPending = false
	if audioErr != nil {
		s.remoteState.err = errors.Join(disconnectErr, audioErr)
		if s.ownsAudioHost(host) {
			s.report.AudioCleanupFailed = true
			s.report.AudioError = audioErr.Error()
		}
		s.invalidateDeviceView()
		return
	}
	if err := s.releaseRemoteAudio(host); err != nil {
		s.remoteState.err = errors.Join(disconnectErr, err)
		s.report.AudioCleanupFailed = true
		s.report.AudioError = err.Error()
		s.invalidateDeviceView()
		return
	}

	var stopErr error
	if !s.otherInputOnline() && s.plugins.Active(outputPlugin) {
		if err := s.plugins.Disable(outputPlugin); err != nil {
			s.outputNeedsRestart = true
			s.remoteState.err = errors.Join(disconnectErr, err)
			s.invalidateDeviceView()
			return
		}
	}
	if err := s.plugins.Disable(remotePlugin); err != nil {
		s.remoteState.err = errors.Join(disconnectErr, err)
		s.deviceNeedsRestart = true
		s.invalidateDeviceView()
		return
	}
	if s.plugins.Active(xiaomiPlugin) {
		if err := s.plugins.Disable(xiaomiPlugin); err != nil {
			s.deviceNeedsRestart = true
			stopErr = errors.Join(stopErr, err)
		}
	}
	s.remoteState.err = errors.Join(disconnectErr, stopErr)
	s.deviceNeedsPermission = false
	s.outputNeedsPermission = false

	if s.page == pageMappings {
		s.refreshRemotePermissions()
	}
	if s.remoteState.err == nil {
		if s.audioSession == nil {
			s.report.AudioCleanupFailed = false
			s.report.AudioError = ""
		}
		s.finishPowerStop()
	}
	s.syncVoiceBinding()
	s.invalidateDeviceView()
}

func (s *shell) finishRemoteDisconnect(sequence uint64, generation uint64, host *audioSessionHost, audioErr error) {
	defer s.recordRemoteRecovery("disconnect-cleanup", generation, nil)
	if s.closing {
		return
	}
	if sequence != s.remoteState.cleanupSequence {
		return
	}
	s.remoteState.cleanupInFlight = false
	if audioErr != nil {
		s.finishInputSourceHandoff(host, audioErr)
		s.remoteState.err = audioErr
		if s.ownsAudioHost(host) {
			s.report.AudioCleanupFailed = true
			s.report.AudioError = audioErr.Error()
		}
		s.retryPendingInputSourceSelection()
		s.invalidateDeviceView()
		return
	}
	if err := s.releaseRemoteAudio(host); err != nil {
		s.finishInputSourceHandoff(host, err)
		s.remoteState.err = err
		s.report.AudioCleanupFailed = true
		s.report.AudioError = err.Error()
		s.retryPendingInputSourceSelection()
		s.invalidateDeviceView()
		return
	}
	s.finishInputSourceHandoff(host, nil)
	// Do not restore the device mapping until the output adapter has confirmed
	// that its synthesized key ledger is empty and its target is closed.
	if !s.otherInputOnline() && s.plugins.Active(outputPlugin) {
		if err := s.plugins.Disable(outputPlugin); err != nil {
			s.outputNeedsRestart = true
			s.remoteState.err = err
			s.retryPendingInputSourceSelection()
			s.invalidateDeviceView()
			return
		}
	}
	if s.remoteState.reservation != nil && s.remoteState.reservationGeneration == generation {
		if err := s.remoteState.reservation.Close(); err != nil {
			s.remoteState.err = err
			s.retryPendingInputSourceSelection()
			s.invalidateDeviceView()
			return
		}
		s.remoteState.reservation = nil
		s.remoteState.reservationGeneration = 0
	}
	s.remoteState.err = nil
	s.syncVoiceBinding()
	if !s.powerInputBlocked() && s.remoteEnabled() && s.plugins.Failure(remotePlugin) == nil && s.coordinator != nil {
		snapshot := s.remoteSnapshot()
		if snapshot.Connected {
			s.reserveConnectedRemote(snapshot.Generation)
		}
	}
	// A pending explicit source choice may have waited for this cleanup even
	// when no audio host was attached to the disconnect. Complete it before
	// refreshing the replacement route.
	s.retryPendingInputSourceSelection()
	s.refreshRemoteOutput(false)
	s.stopForPowerWhenReady()
	s.invalidateDeviceView()
}

func (s *shell) postRemoteMain(fn func()) {
	postRemoteMainWith(s.remoteState.postMain, fn)
}

func postRemoteMainWith(post func(func()), fn func()) {
	if post == nil {
		// setupPlugins supplies MyGo's dispatcher in production. The fallback is
		// for synchronous tests that don't install one.
		fn()
		return
	}
	go post(fn)
}
