// [INPUT] MyGo host lifecycle, settings window callbacks and isolated Dev checks.
// [OUTPUT] Host egress policy, workspace and plugin lifecycle, tray recovery receipts and opt-in host diagnostics.
// [POS] Product entry point and composition root. Update CLAUDE.md.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
// MiMac uses MyGo as its desktop host. Device and audio adapters are activated
// separately; starting the menu bar host does not request capture permissions.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"mimac.local/mimac/internal/bridge"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	brand "mimac.local/mimac/Assets/Brand"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/audiobackendprefs"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/platform/navigation"
	"mimac.local/mimac/internal/platform/permissionguide"
	nativeprefs "mimac.local/mimac/internal/platform/preferences"
	"mimac.local/mimac/internal/platform/typography"
	"mimac.local/mimac/internal/pluginrt"
)

type hostReport struct {
	ProcessID           int                   `json:"pid"`
	Executable          string                `json:"executable"`
	AppName             string                `json:"app_name"`
	ConfigDirectory     string                `json:"config_directory"`
	IsolatedDevelopment bool                  `json:"isolated_development"`
	Ready               bool                  `json:"host_ready"`
	TrayCreated         bool                  `json:"tray_created"`
	WindowsCreated      int                   `json:"windows_created"`
	WindowsClosed       int                   `json:"windows_closed"`
	ClosedBeforeQuit    bool                  `json:"settings_closed_before_quit"`
	QuitCallbacks       int                   `json:"quit_callbacks"`
	CaptureWritten      bool                  `json:"capture_written"`
	NormalExit          bool                  `json:"normal_exit"`
	Error               string                `json:"error,omitempty"`
	MonitorStarts       int                   `json:"monitor_starts,omitempty"`
	MonitorStopAttempts int                   `json:"monitor_stop_attempts,omitempty"`
	MonitorStates       map[string]int        `json:"monitor_states,omitempty"`
	ButtonDowns         map[string]int        `json:"button_downs,omitempty"`
	ButtonUps           map[string]int        `json:"button_ups,omitempty"`
	LastButtonAt        string                `json:"last_button_at,omitempty"`
	MonitorSamples      []xiaomi.MonitorStats `json:"monitor_samples,omitempty"`
	Core                coreReport            `json:"core"`
	VoiceOverlayError   string                `json:"voice_overlay_error,omitempty"`
	AudioError          string                `json:"audio_error,omitempty"`
	AudioBackend        string                `json:"audio_backend"` // Resolved configuration, not route readiness.
	AudioCleanupFailed  bool                  `json:"audio_cleanup_failed,omitempty"`
	OnboardingError     string                `json:"onboarding_error,omitempty"`
	Onboarding          []onboardingEvent     `json:"onboarding,omitempty"`
	RemoteRecovery      []remoteRecoveryEvent `json:"remote_recovery,omitempty"`
}

type shell struct {
	releaseVersion      string
	isolatedDevelopment bool
	development         bool

	sourceCheck *sourceCheck

	settingsState
	preferencesState
	vocabulary     *vocabularyHost
	localRevision  *localRevisionConfig
	languageModels *languagePanel
	voiceToolsState
	openAISpeechDraft *openAISpeechSettingsDraft
	onboarding        onboardingState
	remoteState
	permissionGuideState
	appInstallState
	voiceOverlay    voiceOverlayState
	readyIndicator  readyIndicatorState
	keyboardInput   keyboardInput
	conflicts       keyboardConflictState
	keyboardProfile devicePlugin
	powerState      powerState
	liveAudio       liveAudioState
	window          *mygo.Window
	navigation      *navigation.Control
	preferencesForm *nativeprefs.Control
	tray            trayMenuHost
	trayState       trayState
	dictationHistoryState
	initialOnboarding                bool
	lateDictationResults             []string
	uninsertedDictation              string
	uninsertedReceipt                dictationCopyReceipt
	dictationDeliveryNotice          *dictationDeliveryNotice
	interruptedDictation             *interruptedDictation
	automaticFallbackContext         context.Context
	cancelAutomaticFallback          context.CancelFunc
	interruptedRecognizer            chan struct{}
	interruptedRecording             *audiosession.ReceiverPCM
	interruptedRecordingSavePending  bool
	closing                          bool // Main-thread state, independent of framework dispatcher shutdown.
	cancel                           context.CancelFunc
	monitor                          hidMonitor // Main-thread device adapter, survives settings closure.
	plugins                          *pluginrt.Runtime
	coordinator                      *deviceCoordinator
	output                           keySink
	audioOutput                      *audioOutputOwner
	audioSession                     *audioSessionHost
	audioSource                      audioSourceFactory
	audioResources                   audiosession.Prepare
	audioResourcesReady              func() bool
	audioResourcesBeforeStart        func(context.Context) error
	audioResourcesClose              func(context.Context) error
	audioResourcesDeliver            func(bridge.SessionToken, string) (bool, error)
	audioPost                        func(func())
	audioQuitPending, audioQuitReady bool
	deviceProfiles                   []devicePlugin
	selectedProfile                  string
	report                           hostReport
}

func (s *shell) showWorkspace() {
	if s.closing {
		return
	}
	if s.page == "" {
		s.page = initialWorkspacePage
	}
	s.checkMappingConflicts()
	if s.window != nil {
		s.refreshBatteryForVisiblePage()
		s.syncPreferencesForm()
		s.window.Invalidate()
		s.window.Show()
		return
	}
	s.window = mygo.NewWindow(settingsWindowOptions(mygo.App.Name(), s.settings))
	s.bindHistoryRevision()
	s.navigation = s.attachNavigation(s.window, s.navigateHistory)
	s.syncNavigation()
	s.syncPreferencesForm()
	s.report.WindowsCreated++
	s.refreshBatteryForVisiblePage()
	s.refreshHistoryPanel()
	if s.page == pageMappings {
		s.refreshRemotePermissions()
	}
	if s.page == pageMappings && !s.deviceReadBusy && s.monitor == nil && !s.deviceNeedsPermission && !s.deviceNeedsRestart {
		s.detectDevice()
	}
	s.window.OnShow(s.scheduleRemotePermissionPoll)
	s.window.OnShow(s.bindLanguagePolish)
	s.window.OnHide(func() {
		s.clearLanguagePolish()
		s.closeSheetFor(s.window)
		s.scheduleRemotePermissionPoll()
	})
	s.window.OnClose(func(e *mygo.CloseEvent) { s.closeSheetFor(s.window) })
	s.scheduleRemotePermissionPoll()
	s.window.OnFocus(func() {
		if s.closing {
			return
		}
		if s.permissionGuideVisible() {
			s.refreshPermissionGuide()
		} else if !s.onboardingPermissionSurfaceVisible() {
			s.refreshRemotePermissions()
		}
		if !s.showsRemoteBattery() {
			return
		}
		s.refreshBatteryForVisiblePage()
		if s.page == pageMappings && s.monitor == nil && !s.deviceReadBusy {
			s.detectDevice()
		}
	})
	s.window.OnClosed(func() {
		if s.permissionGuideVisible() {
			permissionGuideTrace(permissionGuideTraceHostClosed, s.currentID, permissionGuideTraceObserved, permissionGuideUnknown, permissionGuideUnknown)
		}
		s.closePreferencesForm()
		s.closeSheetFor(s.window)
		s.clearOpenAISpeechDraft()
		s.battery.cancelRead()
		s.clearReadyIndicator()
		if s.navigation != nil {
			s.navigation.Close()
			s.navigation = nil
		}
		s.releaseSettingsAssets()
		s.closeHistoryPage()
		s.endShortcutRecording()
		s.window = nil
		s.scheduleRemotePermissionPoll()
		s.report.WindowsClosed++
		s.report.ClosedBeforeQuit = !s.closing
	})
}

func (s *shell) ready(ctx context.Context, show, showSpecified bool, smoke time.Duration, capturePath string) {
	systemTextSize = typography.SystemSize()
	if err := s.setupPlugins(); err != nil {
		s.report.Error = fmt.Sprintf("plugins: %v", err)
		mygo.App.Quit()
		return
	}
	s.voiceOverlay.open = func(read func() voiceOverlayFrame, failed func(error)) (voiceOverlayView, error) {
		if s.voiceOverlay.mode == voicePresentationDotBar {
			return newVoiceDotView(read)
		}
		view, err := newVoiceOverlayView(read, failed)
		if native, ok := view.(*mygoVoiceOverlay); ok {
			native.trace = s.voiceOverlay.meter.trace
		}
		return view, err
	}
	s.watchPower()
	s.loadMappings()
	s.loadVoiceTools()
	s.refreshKeyboardConflicts()
	s.applyVoicePresentationSelection()
	s.refreshAudioComponent()
	s.report.AudioBackend = s.effectiveAudioBackend()
	tray, err := mygo.NewTray(mygo.TrayOptions{ID: "dev.mimac.app.status", Icon: brand.TrayPNG, IconIsTemplate: true, ToolTip: mygo.App.Name()})
	if err != nil {
		s.report.Error = err.Error()
		mygo.App.Quit()
		return
	}
	s.tray = tray
	s.report.Ready, s.report.TrayCreated = true, true
	mygo.App.SetMenu(s.applicationMenu())
	var continuation permissionGuideContinuation
	var automaticFirstRun bool
	if !showSpecified && !s.onboarding.showOnboardingOnLaunch {
		continuation = readPermissionGuideResumeOnLaunch()
		automaticFirstRun = s.shouldPresentInitialOnboarding()
	}
	s.initialOnboarding = automaticFirstRun
	s.updateTrayMenu()
	settingsPlan := planInitialSettings(showSpecified, show, false)
	s.refreshRemotePermissions()
	if !s.isolatedDevelopment {
		s.scheduleRemotePermissionPoll()
	}
	if settingsPlan.open {
		s.showWorkspace()
	}
	if !showSpecified {
		if s.onboarding.showOnboardingOnLaunch {
			s.showOnboarding()
		} else {
			if automaticFirstRun || continuation.onboarding {
				s.openOnboarding(automaticFirstRun, continuation)
			}
			s.resumePermissionGuideOnLaunch(continuation)
		}
	}
	settingsShown := s.window != nil || s.onboarding.window != nil
	if capturePath != "" {
		s.captureSettings(ctx, capturePath)
	}
	if smoke > 0 {
		go func() {
			first := smoke
			if settingsShown {
				first = smoke / 2
			}
			timer := time.NewTimer(first)
			defer timer.Stop()
			if settingsShown {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
					mygo.RunOnMain(func() {
						if !s.closing && s.window != nil {
							s.window.Close()
						}
						if !s.closing && s.onboarding.window != nil {
							s.closeOnboarding()
						}
					})
				}
				timer.Reset(smoke - first)
			}
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				mygo.RunOnMain(func() {
					if !s.closing {
						mygo.App.Quit()
					}
				})
			}
		}()
	}
}

func main() {
	polishScope := installHostEgressPolicy()
	if len(os.Args) > 1 && os.Args[1] == permissionguide.RegistrationProbeFlag {
		if err := runPermissionRegistrationProbe(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	releaseVersion := initializeHostIdentity()
	deviceAccess := flag.Bool("device-access", false, "development only: explicit serial device testing; quit daily MiMac first")
	show := flag.Bool("show-settings", false, "open the settings window on launch")
	showSettingsSpecified := false
	smoke := flag.Duration("smoke-duration", 0, "quit after a bounded host smoke run (1s to 30s)")
	capturePath := flag.String("host-capture", "", "capture this app settings content as PNG to this explicit path")
	verifyASR := flag.Bool("verify-offline-asr", false, "isolated Dev only: verify one synthetic managed Qwen request and exit")
	reportPath := flag.String("host-report", "", "write host lifecycle metadata to this explicit path")
	hostDataDir := flag.String("host-data-dir", "", "isolated development only: use an existing configuration directory")
	voiceReportPath := flag.String("voice-overlay-report", "", "write bounded I/O timing and frequency/display metadata on exit; excludes PCM and text")
	sourceCheckPath := flag.String("source-check-report", "", "explicit diagnostic: mirror one source in memory and replay to local Apple ASR on exit; report text/statistics only, no PCM file")
	appearance := flag.String("host-theme", "system", "app appearance for visual checks: system, light, or dark")
	showOnboarding := flag.Bool("show-onboarding", false, "open the welcome, three-step setup and completion without changing saved setup state")
	audioBackend := flag.String("audio-backend", "", "one-run override: mimac-compat or empty; never installs a component")
	setAudioBackend := flag.String("set-audio-backend", "", "persist mimac-compat or empty, then exit before app startup")
	experimentRevisionPort := flag.String("experiment-local-revision-port", "", localRevisionExperimentPortHelp)
	experimentRevisionModel := flag.String("experiment-local-revision-model", "", localRevisionExperimentModelHelp)
	experimentRevisionDuringSpeech := flag.String("experiment-local-revision-during-speech", "", localRevisionExperimentDuringSpeechHelp)
	flag.Parse()
	audioBackendProvided, setAudioBackendProvided := false, false
	experimentArgs := localRevisionExperimentArgs{
		Port: *experimentRevisionPort, Model: *experimentRevisionModel, DuringSpeech: *experimentRevisionDuringSpeech,
	}
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "show-settings":
			showSettingsSpecified = true
		case "audio-backend":
			audioBackendProvided = true
		case "set-audio-backend":
			setAudioBackendProvided = true
		case "experiment-local-revision-port":
			experimentArgs.PortProvided = true
		case "experiment-local-revision-model":
			experimentArgs.ModelProvided = true
		case "experiment-local-revision-during-speech":
			experimentArgs.DuringSpeechProvided = true
		}
	})
	if experimentArgs.provided() && setAudioBackendProvided {
		fmt.Fprintln(os.Stderr, "local revision experiment cannot be combined with a persistent settings command")
		os.Exit(2)
	}
	if err := validateAudioBackend(*audioBackend); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *appearance != "system" && *appearance != "light" && *appearance != "dark" {
		fmt.Fprintln(os.Stderr, "host-theme must be system, light, or dark")
		os.Exit(2)
	}
	if *smoke != 0 && (*smoke < time.Second || *smoke > 30*time.Second) {
		fmt.Fprintln(os.Stderr, "smoke-duration must be 1s to 30s")
		os.Exit(2)
	}
	if *capturePath != "" && (!*show || (*smoke != 0 && *smoke < 2*time.Second)) {
		fmt.Fprintln(os.Stderr, "host-capture requires show-settings and at least 2s if smoke-duration is set")
		os.Exit(2)
	}
	if audioBackendProvided && setAudioBackendProvided {
		fmt.Fprintln(os.Stderr, "set-audio-backend cannot be combined with audio-backend")
		os.Exit(2)
	}
	bundleID, _ := permissionguide.MainBundleIdentifier()
	development, identityErr := developmentIdentity(mygo.App.Name(), bundleID, *deviceAccess)
	if identityErr != nil {
		fmt.Fprintln(os.Stderr, identityErr)
		os.Exit(2)
	}
	if *verifyASR {
		if !development || bundleID != "dev.mimac.app.dev" || *deviceAccess || flag.NFlag() != 1 || flag.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "verify-offline-asr runs alone in the isolated development bundle")
			os.Exit(2)
		}
		if !mygo.App.RequestSingleInstanceLock() {
			os.Exit(2)
		}
		if err := verifyOfflineASR(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "offline ASR check:", err)
			os.Exit(1)
		}
		return
	}
	if *hostDataDir != "" {
		if !development || *deviceAccess || !filepath.IsAbs(*hostDataDir) {
			fmt.Fprintln(os.Stderr, "host-data-dir requires an isolated development bundle and an absolute directory")
			os.Exit(2)
		}
		if info, err := os.Stat(*hostDataDir); err != nil || !info.IsDir() {
			fmt.Fprintln(os.Stderr, "host-data-dir must be an existing directory")
			os.Exit(2)
		}
		mygo.App.SetPath(mygo.PathUserData, *hostDataDir)
	}
	if development && *deviceAccess {
		if err := checkDevelopmentDeviceAccess(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	localRevision, revokeLocalRevision, experimentErr := buildLocalRevisionExperiment(
		experimentArgs, mygo.App.Name(), bundleID, *deviceAccess, ctx,
	)
	if experimentErr != nil {
		fmt.Fprintln(os.Stderr, experimentErr)
		os.Exit(2)
	}
	if revokeLocalRevision != nil {
		defer revokeLocalRevision()
	}
	preferencePath := ""
	if !audioBackendProvided || setAudioBackendProvided {
		var err error
		preferencePath, err = hostDataPath("audio-backend.json")
		if err != nil {
			fmt.Fprintln(os.Stderr, "audio backend preference path:", err)
			os.Exit(2)
		}
	}
	startup, err := audiobackendprefs.Prepare(preferencePath, *audioBackend, audioBackendProvided, *setAudioBackend, setAudioBackendProvided)
	if err != nil {
		fmt.Fprintln(os.Stderr, "audio backend preference:", err)
		os.Exit(2)
	}
	if startup.Exit {
		return
	}
	// MyGo scopes the development single-instance lock by packaged identity.
	// The preference-only command above can still exit without starting App.
	if development && !mygo.App.RequestSingleInstanceLock() {
		return
	}
	s := &shell{
		releaseVersion:      releaseVersion,
		cancel:              cancel,
		development:         development,
		isolatedDevelopment: development && !*deviceAccess,
		localRevision:       localRevision,
	}
	if mygo.App.IsPackaged() {
		s.offlineResources, _ = mygo.App.Path(mygo.PathResources)
	}
	if localRevision == nil && mygo.App.IsPackaged() {
		s.languageModels = newLanguagePanel(mygo.App.Name(), bundleID, polishScope)
		if d := s.languageModels; d != nil {
			if *hostDataDir != "" {
				d.openStore = polishStore(bundleID, *hostDataDir)
			}
			d.path, _ = hostDataPath("text-polish.json")
			d.selection, d.loadErr = readLanguageSelection(d.path)
			d.bindDictation()
		}
	}
	s.configureAudioBackend(startup, mygo.App.IsPackaged())
	s.onboarding.showOnboardingOnLaunch = *showOnboarding
	sourceCheckLibrary := ""
	if *sourceCheckPath != "" {
		for _, other := range []string{*reportPath, *voiceReportPath, *capturePath} {
			if other != "" {
				left, _ := filepath.Abs(*sourceCheckPath)
				right, _ := filepath.Abs(other)
				if left == right {
					fmt.Fprintln(os.Stderr, "source diagnostic: report paths must be distinct")
					os.Exit(2)
				}
			}
		}
	}
	s.sourceCheck, err = newSourceCheck(*sourceCheckPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "source diagnostic:", err)
		os.Exit(2)
	}
	if s.sourceCheck != nil {
		executable, pathErr := os.Executable()
		if pathErr != nil {
			fmt.Fprintln(os.Stderr, "source diagnostic executable:", pathErr)
			os.Exit(2)
		}
		sourceCheckLibrary = filepath.Join(filepath.Dir(filepath.Dir(executable)), "Resources", "libMiMacSpeech.dylib")
		if modelErr := sourceCheckModelReady(sourceCheckLibrary); modelErr != nil {
			fmt.Fprintln(os.Stderr, "source diagnostic model:", modelErr)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "source check: model_ready=true locale=zh-CN install_assets=false")
	}

	s.report.AudioBackend = s.liveAudio.backend
	s.remoteState.reportRecovery = *reportPath != ""
	if *reportPath != "" {
		s.report.Onboarding = []onboardingEvent{}
	}
	trace, traceFile, err := openVoiceOverlayTrace(*voiceReportPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "voice overlay report:", err)
		os.Exit(2)
	}
	s.voiceOverlay.meter.trace = trace
	s.report.ProcessID = os.Getpid()
	s.report.Executable, _ = os.Executable()
	s.report.AppName = mygo.App.Name()
	s.report.ConfigDirectory, _ = mygo.App.Path(mygo.PathUserData)
	s.report.IsolatedDevelopment = s.isolatedDevelopment
	s.loadPreferences()
	s.applySavedAppearance()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "host-theme" {
			mygo.Theme.SetSource(mygo.ThemeSource(*appearance))
		}
	})
	mygo.Theme.OnUpdated(func() {
		s.syncVoiceOverlay()
		if s.preferencesForm != nil {
			s.syncPreferencesForm()
		}
	})
	// Reconcile current capabilities on real activation, including tray-only use.
	mygo.App.OnDidBecomeActive(func() {
		if !s.report.Ready || s.closing {
			return
		}
		if s.permissionGuideRefreshSurfaceVisible() {
			s.refreshPermissionGuide()
		} else {
			s.refreshRemotePermissions()
			if s.preferencesForm != nil {
				s.syncPreferencesForm()
			}
		}
	})
	mygo.App.OnActivate(func(_ bool) {
		if s.report.Ready && !s.closing {
			if s.guideWindow != nil {
				s.refreshSetupAfterActivation()
				if s.guideWindow != nil && !s.guideWindow.IsVisible() {
					s.guideWindow.ShowInactive()
				}
				return
			}
			if s.onboarding.window != nil {
				s.refreshOnboardingAfterActivation()
				return
			}
			s.showWorkspace()
			if s.window != nil {
				s.window.Focus()
			}
			s.refreshSetupAfterActivation()
		}
	})
	// A settings window is disposable; closing it must leave the menu bar host running.
	mygo.App.OnWindowAllClosed(func() {})
	stopPressure := hostOffline.watchPressure()
	defer hostOffline.shutdown()
	defer stopPressure()
	mygo.App.OnBeforeQuit(func(event *mygo.QuitEvent) {
		if s.deferPolishQuit(event.PreventDefault, mygo.App.Quit) {
			return
		}
		s.stopAutomaticDictationFallback()
		hostOffline.cancelBackground()
		s.stopRecordedHistory()
		if s.recordedWorkers > 0 {
			event.PreventDefault()
			s.recordedQuitPending = true
			return
		}
		if s.deferInstallQuit(event.PreventDefault) {
			return
		}
		s.clearOpenAISpeechDraft()
		s.stopVoicePresentation()
		s.waitVoicePromptPresentationRestore()
		s.cancelPowerResume()
		s.cancelRemoteReservationRetry()
		if s.deferAudioQuit(event.PreventDefault, mygo.RunOnMain, func() {
			if s.audioQuitReady && !s.report.AudioCleanupFailed && s.audioSession != nil {
				s.remoteState.cleanedAudio = s.audioSession.runtime
			}
			mygo.App.Quit()
		}) {
			return
		}
		s.savePendingPermissionGuide()
		s.closing = true
		s.languageModels.revokeDictation()
		s.clearLanguagePolish()
		s.closeSettingsModal()
		s.clearDictationDeliveryNotice()
		s.stopRemotePermissionPoll()
		s.cancelModelTransfers()
		s.battery.clear()
		s.stopHistoryPlayback()
		s.stopHistoryObservation()
		if s.historyJobs != nil {
			s.historyJobs.close()
		}
		s.forgetInterruptedDictation()
		s.replaceInterruptedRecording(nil)
		s.closeOnboarding()
		s.closePermissionGuide()
		s.clearReadyIndicator()
		s.unwatchPower()
		s.closePreferencesForm()
		if s.navigation != nil {
			s.navigation.Close()
			s.navigation = nil
		}
		s.cancel()
		if s.plugins != nil {
			if err := s.plugins.Close(); err != nil {
				s.report.Error = fmt.Sprintf("plugin shutdown: %v", err)
			}
		}
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		s.closeVoiceOverlay()
		s.report.QuitCallbacks++
		if s.tray != nil {
			s.tray.Destroy()
		}
	})
	mygo.App.WhenReady(func() {
		s.installFromDiskImage(ctx, func() {
			s.ready(ctx, *show, showSettingsSpecified, *smoke, *capturePath)
		})
	})
	if err := mygo.App.Run(); err != nil {
		s.report.Error = err.Error()
	}
	if s.historyDone != nil && s.closing {
		<-s.historyDone
	}
	if s.sourceCheck != nil {
		if diagErr := s.sourceCheck.Finish(sourceCheckLibrary); diagErr != nil {
			fmt.Fprintln(os.Stderr, "source diagnostic:", diagErr)
		}
	}
	if traceFile != nil {
		writeErr := trace.write(traceFile)
		closeErr := traceFile.Close()
		if writeErr != nil || closeErr != nil {
			s.report.Error = fmt.Sprintf("voice overlay report: write=%v close=%v", writeErr, closeErr)
		}
	}
	if *capturePath != "" && !s.report.CaptureWritten && s.report.Error == "" {
		s.report.Error = "settings capture did not complete"
	}
	s.report.NormalExit = s.report.Error == "" && s.report.QuitCallbacks == 1
	if *reportPath != "" {
		data, err := json.MarshalIndent(s.report, "", "  ")
		if err == nil {
			err = os.WriteFile(*reportPath, append(data, '\n'), 0600)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	if !s.report.NormalExit {
		os.Exit(1)
	}
}

// Capture only our own renderer through MyGo; no desktop recording API is used.
// The explicit diagnostic flag is off by default and never selects a path itself.
func (s *shell) captureSettings(ctx context.Context, path string) {
	go func() {
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		// Keep capture, explicit diagnostic write, and reporting in one main-thread
		// operation so shutdown cannot leave a background write after App.Run exits.
		mygo.RunOnMain(func() {
			if s.closing {
				return
			}
			if s.window == nil || s.window.IsDestroyed() {
				s.report.Error = "settings capture: window is unavailable"
				return
			}
			png, err := s.window.CapturePage()
			if err == nil {
				var file *os.File
				file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if err == nil {
					_, err = file.Write(png)
					if closeErr := file.Close(); err == nil {
						err = closeErr
					}
				}
			}
			if err != nil {
				s.report.Error = fmt.Sprintf("settings capture: %v", err)
			} else {
				s.report.CaptureWritten = true
			}
		})
	}()
}
