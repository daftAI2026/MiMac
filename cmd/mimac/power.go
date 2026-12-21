// [INPUT] MyGo suspend, resume, lock and unlock notifications.
// [OUTPUT] Idle model reclamation and device pause or restoration, respecting explicit opt-out.
// [POS] Main-thread host power lifecycle. Update CLAUDE.md when this changes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"errors"
	"log"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/bridge"
)

// MyGo owns the native notifications and main thread. Only the host combines
// pause reasons and remembers intent; adapters retain their existing Close.
type powerState struct {
	sleeping, locked            bool
	resumeRemote, resumeMonitor bool
	stopping                    bool
	off                         []func()
}

func (s *shell) watchPower() {
	s.powerState.off = []func(){
		mygo.Power.OnSuspend(func() { s.setPowerSuspended(true) }),
		mygo.Power.OnResume(func() { s.setPowerSuspended(false) }),
		mygo.Power.OnLockScreen(func() { s.setPowerLocked(true) }),
		mygo.Power.OnUnlockScreen(func() { s.setPowerLocked(false) }),
	}
}

func (s *shell) unwatchPower() {
	s.cancelPowerResume()
	for _, off := range s.powerState.off {
		off()
	}
	s.powerState.off = nil
}

func (s *shell) cancelPowerResume() {
	s.powerState.resumeRemote, s.powerState.resumeMonitor = false, false
}

func (s *shell) powerPaused() bool       { return s.powerState.sleeping || s.powerState.locked }
func (s *shell) powerInputBlocked() bool { return s.powerPaused() || s.powerState.stopping }

func (s *shell) setPowerSuspended(value bool) { s.setPowerReason(&s.powerState.sleeping, value) }
func (s *shell) setPowerLocked(value bool)    { s.setPowerReason(&s.powerState.locked, value) }

func (s *shell) setPowerReason(reason *bool, value bool) {
	if s.closing || *reason == value {
		return
	}
	wasPaused := s.powerPaused()
	*reason = value // Close the input gate before cancelling any active session.
	if value && !wasPaused {
		if err := s.stopKeyboard(); err != nil {
			s.keyboardInput.err = err
		}
		hostOffline.cancelBackground()
		if h := s.audioSession; h != nil && h.system != nil && s.coordinator != nil {
			state := s.coordinator.core.Snapshot()
			if state.HasSession && state.Session.Token.Device() == h.system.device {
				if err := s.coordinator.step(bridge.PressCancelled(state.Session.Press)); err != nil {
					s.report.AudioError = err.Error()
				}
			}
		}
		if s.manual != nil && s.manual.kind == "local" {
			s.cancelManualHistory()
		}
		// Reclaim a background model load before the existing power stop begins.
		// The route checks its active press state and leaves live recognition alone.
		if connection := s.liveAudio.connection; connection != nil {
			connection.ReclaimIdle()
		} else {
			hostOffline.mu.Lock()
			r := hostOffline.route
			hostOffline.mu.Unlock()
			if r != nil {
				go r.ReclaimIdle()
			}
		}
	}
	log.Printf("power: sleeping=%t locked=%t cleanup=%t", s.powerState.sleeping, s.powerState.locked, s.powerState.stopping)
	if s.powerPaused() && !wasPaused && !s.powerState.stopping {
		// A user stop already in flight must never become a request to resume.
		if !s.remoteState.stopPending {
			s.powerState.resumeRemote = s.remoteEnabled() && s.remoteIntentAllowsStart()
			s.powerState.resumeMonitor = s.monitor != nil && !s.remoteEnabled()
		}
		s.cancelRemoteReservationRetry()
		s.endShortcutRecording()
		s.powerState.stopping = s.remoteEnabled() || s.monitor != nil || s.audioSession != nil && (s.audioSession.system == nil || s.audioSession.connection != nil) || s.remoteState.reservation != nil
		if s.coordinator != nil {
			if err := s.disconnectRemote(); err != nil {
				s.remoteState.err = err
			}
			s.report.Core = s.coordinator.report()
		}
		s.stopForPowerWhenReady()
	}
	if !s.powerPaused() {
		s.restorePowerIntent()
	}
	s.invalidateDeviceView()
}

// A disconnect or tool swap may already own Close. Its completion resumes
// this stop; never close the same native owner concurrently.
func (s *shell) stopForPowerWhenReady() {
	if s.closing || !s.powerState.stopping || s.plugins == nil ||
		s.remoteState.cleanupInFlight || s.remoteState.stopPending || s.liveAudio.retiring || s.remoteNeedsRestart() {
		return
	}
	s.beginRemoteStop()
}

func (s *shell) finishPowerStop() {
	if !s.powerState.stopping || s.remoteState.err != nil {
		return
	}
	s.powerState.stopping = false
	s.restorePowerIntent()
}

func (s *shell) restorePowerIntent() {
	if s.closing || s.powerInputBlocked() || s.plugins == nil {
		return
	}
	if s.keyboardSettings().Intent != inputIntentOff && !s.isolatedDevelopment {
		snapshot := s.readRemotePermissionSnapshot()
		input, _ := permissionGuideAccessForID(snapshot, permissionGuideInput)
		output, _ := permissionGuideAccessForID(snapshot, permissionGuidePostEvent)
		mic, _ := permissionGuideAccessForID(snapshot, permissionGuideMicrophone)
		s.reconcileKeyboard(input, output, mic)
	}
	remote, monitor := s.powerState.resumeRemote, s.powerState.resumeMonitor
	s.cancelPowerResume() // One attempt. Missing permission never prompts on wake.
	if s.remoteNeedsRestart() || s.remoteState.err != nil {
		return
	}
	if remote {
		s.enableRemote(false)
	} else if monitor {
		if err := s.enableInputPlugin(xiaomiPlugin, false); err != nil {
			s.remoteState.err = err
			s.deviceNeedsPermission = errors.Is(err, xiaomi.ErrInputMonitoringRequired)
			s.deviceNeedsRestart = errors.Is(err, xiaomi.ErrMonitorRestartRequired) || s.plugins.Failure(xiaomiPlugin) != nil
		}
	}
}
