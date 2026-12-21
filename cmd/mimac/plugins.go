package main

import (
	"errors"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/platform/permissionguide"
	"mimac.local/mimac/internal/pluginrt"
)

const (
	corePlugin   = "bridge"
	outputPlugin = "key-output"
	xiaomiPlugin = "xiaomi-hid"
)

type hidMonitor interface {
	Close() error
	Stats() xiaomi.MonitorStats
}

type startHIDMonitor func(func(xiaomi.MonitorEvent)) (hidMonitor, error)

// The composition root registers the built-in plugins.
// It alone joins the runtime, core and concrete device adapter. MyGo owns the
// thread and loop; the plugin runtime adds no event loop or background polling.
func (s *shell) setupPlugins() error {
	s.remoteState.deviceID = xiaomi.DeviceID
	s.remoteState.postMain = mygo.RunOnMain
	s.liveAudio.bluetoothAuthorized = func() bool {
		return permissionguide.ReadBluetoothAccess() == permissionguide.BluetoothAccessAuthorized
	}
	return s.setupPluginsWith(func(onEvent func(xiaomi.MonitorEvent)) (hidMonitor, error) {
		start := xiaomi.StartMonitor
		if s.remoteState.suppressInputPrompt {
			start = xiaomi.StartMonitorWithoutPrompt
		}
		monitor, err := start(onEvent)
		if err != nil {
			return nil, err
		}
		return monitor, nil
	})
}

// The runtime starts input dependencies synchronously on the host thread.
func (s *shell) enableInputPlugin(id string, requestPermission bool) error {
	previous := s.remoteState.suppressInputPrompt
	s.remoteState.suppressInputPrompt = !requestPermission
	defer func() { s.remoteState.suppressInputPrompt = previous }()
	return s.plugins.Enable(id)
}

func (s *shell) setupPluginsWith(start startHIDMonitor) error {
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		return err
	}
	s.deviceProfiles = []devicePlugin{{ModuleID: xiaomiPlugin, VoiceButtonID: xiaomi.VoiceButtonID, UsesBluetoothAudio: true, Profile: profile, BrandArtwork: "xiaomi-color.svg", Artwork: xiaomi.Artwork, ReadBattery: readXiaomiBattery, Discover: func() (deviceDiscovery, error) {
		devices, err := xiaomi.DiscoverHID()
		result := deviceDiscovery{Count: len(devices)}
		if len(devices) == 1 {
			result.Supported = devices[0].KnownReportLayout
			result.InterfaceID = devices[0].RegistryID
		}
		return result, err
	}}}
	// Keep the remote-only editor scoped to its original device list.
	s.keyboardProfile = devicePlugin{ModuleID: keyboard.ProfileID, VoiceButtonID: "voice", Profile: keyboard.DeviceProfile()}
	s.selectedProfile = profile.ID
	s.audioOutput = newAudioOutputOwner()
	manifests := []pluginrt.Manifest{
		pluginrt.Manifest{ID: corePlugin, Start: func() (pluginrt.StopFunc, error) {
			s.coordinator = newDeviceCoordinator()
			s.coordinator.voiceAdmitted = s.revokeVoiceDesktop
			s.coordinator.afterStep = s.settleKeyboard
			return func() error {
				err := s.coordinator.disconnect()
				s.report.Core = s.coordinator.report()
				return err
			}, nil
		}},
		pluginrt.Manifest{ID: outputPlugin, Requires: []string{corePlugin}, Start: func() (pluginrt.StopFunc, error) {
			if err := s.requireDeviceAccess(); err != nil {
				return func() error { return nil }, err
			}
			sink, err := keyoutput.Open(keyoutput.GlobalTarget)
			if err != nil {
				return func() error { return nil }, err
			}
			s.output = sink
			err = s.coordinator.attachOutput(sink)
			return func() error {
				err := s.coordinator.detachOutput()
				if err == nil {
					s.output = nil
				}
				return err
			}, err
		}},
		pluginrt.Manifest{ID: xiaomiPlugin, Requires: []string{corePlugin}, Start: func() (pluginrt.StopFunc, error) {
			if err := s.requireDeviceAccess(); err != nil {
				return func() error { return nil }, err
			}
			monitor, err := start(s.handleDeviceEvent)
			if err != nil {
				// StartMonitor cleans up partial opens itself; a failure to do so
				// is explicit ErrMonitorRestartRequired and locks its native slot.
				return func() error {
					if errors.Is(err, xiaomi.ErrMonitorRestartRequired) {
						return err
					}
					return nil
				}, err
			}
			s.monitor = monitor
			s.report.MonitorStarts++
			return func() error {
				coreErr := s.disconnectRemote()
				s.report.Core = s.coordinator.report()
				nativeErr := monitor.Close()
				s.report.MonitorSamples = append(s.report.MonitorSamples, monitor.Stats())
				s.report.MonitorStopAttempts++
				if nativeErr == nil {
					s.monitor = nil
				}
				return errors.Join(nativeErr, coreErr)
			}, nil
		}},
		pluginrt.Manifest{ID: remotePlugin, Requires: []string{corePlugin, xiaomiPlugin}, Start: func() (pluginrt.StopFunc, error) {
			stop, err := s.remoteStart()
			return pluginrt.StopFunc(stop), err
		}},
		pluginrt.Manifest{ID: audioOutputPlugin, Requires: []string{corePlugin}, Start: func() (pluginrt.StopFunc, error) {
			// Enable only registers the adapter. A session must supply its
			// verified device UID and PCM rate before any AudioQueue is opened.
			err := s.audioOutput.enable(openSystemAudioOutput)
			return s.audioOutput.disable, err
		}},
	}
	manifests = append(manifests, s.keyboardManifest(), s.audioSessionManifest(), s.voicePresentationManifest())
	manifests = append(manifests, s.voiceToolManifests()...)
	runtime, err := pluginrt.New(manifests...)
	if err != nil {
		return err
	}
	s.plugins = runtime
	return runtime.Enable(corePlugin)
}
