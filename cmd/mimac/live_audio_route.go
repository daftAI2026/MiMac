// [INPUT] Prepared source and receiver routes with optional action checks.
// [OUTPUT] A live audio route and scoped release of its selection lease.
// [POS] Shared compatibility receiver and per-tool microphone preference ownership.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/adapters/doubao"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/audioroute"
	"mimac.local/mimac/internal/platform/processidentity"
	"mimac.local/mimac/internal/voicetools"
)

const (
	compatAudioDeviceUID       = "dev.mimac.audio.compat.v1"
	compatDoubaoBundleID       = "com.bytedance.inputmethod.doubaoime"
	compatDoubaoBundleName     = "DoubaoIme.app"
	compatDoubaoExecutableName = "DoubaoIme"
	compatAudioSampleRate      = 16000
	compatTargetIdleTimeout    = 1500 * time.Millisecond
	compatTargetIdlePoll       = 20 * time.Millisecond
)

var (
	errCompatRouteContext           = errors.New("mimac-compat route: context is required")
	errCompatRouteGeneration        = errors.New("mimac-compat route: nonzero device generation is required")
	errCompatRouteTarget            = errors.New("mimac-compat route: only a verified input method target is supported")
	errCompatRouteTargetBusy        = errors.New("mimac-compat route: target input is busy")
	errCompatRouteTargetMissing     = errors.New("mimac-compat route: captured target process is no longer the unique Core Audio client")
	errCompatRouteTargetNil         = errors.New("mimac-compat route: captured target identity is unavailable")
	errCompatRouteDeviceUID         = errors.New("mimac-compat route: verified MiMac endpoint is unavailable")
	errCompatRouteOwnerNil          = errors.New("mimac-compat route: Xiaomi device owner is unavailable")
	errCompatRouteUnavailable       = errors.New("mimac-compat route: Xiaomi route is unavailable")
	errCompatRouteOperationBusy     = errors.New("mimac-compat route: start or close operation is already in progress")
	errCompatRouteRetirementPending = errors.New("mimac-compat route: process identity read failed while its audio client remains listed")
)

type compatAudioInspector interface {
	DeviceByUID(string) (audioroute.DeviceCapabilities, error)
	InputsForBundle(string) ([]audioroute.ProcessInput, error)
	ProcessInput(int32) (audioroute.ProcessInput, error)
	WaitForInput(context.Context, int32, string) error
}

type compatProcessIdentity interface {
	Check() error
}

type compatAudioRouteTarget struct {
	keepSourceOnReceiverStop bool
	bundleID                 string
	bundleName               string
	executableName           string
	name                     string
}

type compatAudioSelection struct {
	preferredUID *string
}

// The adapter keeps atvv's concrete return type behind a testable boundary.
type compatATVVOwner interface {
	newSource(context.Context, atvv.StreamKey) (audiosession.Source, error)
	close() error
}

type compatAudioRouteDependencies struct {
	systemMic        bool
	preference       *compatPreference
	newInspector     func() (compatAudioInspector, error)
	readSelection    func(context.Context, voicetools.Locator) (compatAudioSelection, error)
	requestSelection func(context.Context, voicetools.Locator, *string) error
	// prepareControl belongs to the tool adapter, after native sink preparation
	// and before resource readiness. It must not start recording or send keys.
	prepareControl func(context.Context, voicetools.Locator, int32) error
	checkControl   func(bridge.ActionPlan, uint64) error
	// Tools that rebuild their capture graph when input changes prepare that
	// preference before device startup. A press then verifies, without writing.
	prepareSelection func(context.Context, voicetools.Locator, *string) error
	verifySelection  func(context.Context, voicetools.Locator, *string) error
	captureIdentity  func(int32, string) (compatProcessIdentity, error)
	openDeviceOwner  func(uint64, string) (compatATVVOwner, error)
	openSink         xiaomiAudioSinkFactory
	editorRecovery   *doubaoEditorRecovery

	idleTimeout time.Duration
	idlePoll    time.Duration
}

type nativeCompatATVVOwner struct{ owner *atvv.DeviceOwner }

func (o *nativeCompatATVVOwner) newSource(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
	if o == nil || o.owner == nil {
		return nil, errCompatRouteOwnerNil
	}
	return o.owner.PrepareSource(ctx, key)
}

func (o *nativeCompatATVVOwner) DiscardUnclaimedPress() { o.owner.DiscardUnclaimedPress() }

func (o *nativeCompatATVVOwner) close() error {
	if o == nil || o.owner == nil {
		return nil
	}
	return o.owner.Close()
}

func defaultCompatAudioRouteDependencies() compatAudioRouteDependencies {
	return compatAudioRouteDependencies{
		newInspector: func() (compatAudioInspector, error) { return audioroute.New() },
		captureIdentity: func(pid int32, executable string) (compatProcessIdentity, error) {
			return processidentity.Capture(pid, executable)
		},
		openDeviceOwner: func(generation uint64, path string) (compatATVVOwner, error) {
			owner, err := atvv.OpenDeviceOwner(generation, path)
			if owner == nil {
				return nil, err
			}
			return &nativeCompatATVVOwner{owner: owner}, err
		},
		openSink:    openXiaomiAudioSink,
		idleTimeout: compatTargetIdleTimeout,
		idlePoll:    compatTargetIdlePoll,
	}
}

func defaultDoubaoAudioRouteDependencies() compatAudioRouteDependencies {
	deps := defaultCompatAudioRouteDependencies()
	control := new(doubao.PreparedControl)
	deps.prepareControl, deps.checkControl = control.PrepareControl, control.CheckAction
	deps.readSelection = func(ctx context.Context, locator voicetools.Locator) (compatAudioSelection, error) {
		selection, err := doubao.ReadMicrophoneSelection(ctx, locator)
		if err != nil {
			return compatAudioSelection{}, err
		}
		return compatAudioSelection{preferredUID: cloneMicrophoneOptional(selection.SelectedMicrophoneID)}, nil
	}
	deps.requestSelection = doubao.RequestMicrophoneSelection
	return deps
}

func doubaoAudioRouteTarget() compatAudioRouteTarget {
	return compatAudioRouteTarget{
		bundleID: compatDoubaoBundleID, bundleName: compatDoubaoBundleName,
		executableName: compatDoubaoExecutableName, name: "Doubao", keepSourceOnReceiverStop: true,
	}
}

func openLiveXiaomiRouteWithDependencies(
	ctx context.Context,
	generation uint64,
	libraryPath string,
	targetBundleID string,
	targetExecutablePath string,
	locator voicetools.Locator,
	deps compatAudioRouteDependencies,
) (liveAudioRoute, error) {
	if targetBundleID != compatDoubaoBundleID {
		return nil, errCompatRouteTarget
	}
	return openCompatRoute(
		ctx, generation, libraryPath, doubaoAudioRouteTarget(), targetExecutablePath, locator, deps,
	)
}

func openCompatRoute(
	ctx context.Context,
	generation uint64,
	libraryPath string,
	target compatAudioRouteTarget,
	targetExecutablePath string,
	locator voicetools.Locator,
	deps compatAudioRouteDependencies,
) (liveAudioRoute, error) {
	if ctx == nil {
		return nil, errCompatRouteContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if generation == 0 {
		return nil, errCompatRouteGeneration
	}
	if err := validateCompatAudioRouteTarget(target, targetExecutablePath, locator); err != nil {
		return nil, err
	}
	if !deps.systemMic && (!filepath.IsAbs(libraryPath) || strings.ContainsRune(libraryPath, '\x00')) {
		return nil, errors.New("mimac-compat route: absolute ATVV library path is required")
	}
	if deps.newInspector == nil || deps.readSelection == nil || deps.requestSelection == nil ||
		deps.captureIdentity == nil || !deps.systemMic && deps.openDeviceOwner == nil || deps.openSink == nil {
		return nil, errors.New("mimac-compat route: native dependencies are incomplete")
	}
	if (deps.prepareSelection == nil) != (deps.verifySelection == nil) {
		return nil, errors.New("mimac-compat route: prepared selection requires a verifier")
	}
	if deps.idleTimeout <= 0 {
		deps.idleTimeout = compatTargetIdleTimeout
	}
	if deps.idlePoll <= 0 {
		deps.idlePoll = compatTargetIdlePoll
	}

	inspector, err := deps.newInspector()
	if err != nil {
		return nil, err
	}
	capabilities, err := inspector.DeviceByUID(compatAudioDeviceUID)
	if err != nil {
		return nil, fmt.Errorf("mimac-compat route: inspect endpoint: %w", err)
	}
	if !capabilities.Exists || capabilities.InputChannels == 0 || capabilities.OutputChannels == 0 {
		return nil, errCompatRouteDeviceUID
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	process, err := uniqueCompatTargetProcess(inspector, target.bundleID)
	if err != nil {
		return nil, err
	}
	identity, err := deps.captureIdentity(process.PID, targetExecutablePath)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, errCompatRouteTargetNil
	}
	if err := identity.Check(); err != nil {
		return nil, fmt.Errorf("mimac-compat route: capture target identity: %w", err)
	}
	if err := requireCompatTargetIdle(ctx, inspector, identity, process.PID); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Serialize the first snapshot and preset with last-owner restoration.
	pref := deps.preference
	if pref == nil {
		pref = &compatPreference{}
	}
	pref.mu.Lock()
	defer pref.mu.Unlock()
	var saved compatAudioSelection
	if pref.users == 0 {
		saved, err = deps.readSelection(ctx, locator)
		if err != nil {
			return nil, fmt.Errorf("mimac-compat route: snapshot %s microphone selection: %w", target.name, err)
		}
	} else {
		if pref.pid != process.PID || pref.path != targetExecutablePath || pref.identity.Check() != nil || pref.failed {
			return nil, errCompatRouteTargetMissing
		}
		saved.preferredUID = pref.saved
	}
	if err := identity.Check(); err != nil {
		return nil, fmt.Errorf("mimac-compat route: target changed while snapshotting selection: %w", err)
	}
	if err := requireCompatTargetIdle(ctx, inspector, identity, process.PID); err != nil {
		return nil, err
	}

	lease := &compatLiveAudioRoute{
		generation:      generation,
		locator:         locator,
		target:          target,
		pid:             process.PID,
		identity:        identity,
		inspector:       inspector,
		saved:           cloneMicrophoneOptional(saved.preferredUID),
		readSelection:   deps.readSelection,
		request:         deps.requestSelection,
		verifySelection: deps.verifySelection,
		checkControl:    deps.checkControl,
		idleTimeout:     deps.idleTimeout,
		idlePoll:        deps.idlePoll,
		closeGate:       make(chan struct{}, 1),
		editorRecovery:  deps.editorRecovery,
	}
	if deps.editorRecovery != nil {
		lease.editorRetirementReceipt = &editorRetirementReceipt{}
	}

	config := audiooutput.Config{DeviceUID: compatAudioDeviceUID, SampleRate: compatAudioSampleRate}
	var owner compatATVVOwner
	if deps.systemMic {
		lease.sinks, err = newPreparedAudioOwner(func(ctx context.Context) (audiosession.Resources, error) {
			receiver, err := lease.openReceiver(config, deps)
			res := audiosession.Resources{SampleRate: config.SampleRate}
			if receiver == nil {
				return res, errors.Join(err, errXiaomiAudioSinkNil)
			}
			res.Sink = receiver
			if err != nil {
				return res, err
			}
			res.WaitReceiver, res.WatchReceiver = receiver.WaitReceiver, receiver.WatchReceiver
			return res, receiver.Prepare(ctx)
		})
		if err != nil {
			return nil, err
		}
		lease.sinks.sinkOnly = true
	} else {
		newSource := func(sourceCtx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
			if owner == nil {
				return nil, errCompatRouteOwnerNil
			}
			return owner.newSource(sourceCtx, key)
		}
		closeDevice := func() error {
			if owner == nil {
				return nil
			}
			return owner.close()
		}

		inner, err := newXiaomiAudioRouteWithFactories(generation, newSource, closeDevice, config, func(cfg audiooutput.Config) (xiaomiPreparedSink, error) {
			receiver, err := lease.openReceiver(cfg, deps)
			if receiver == nil {
				return nil, err
			}
			return receiver, err
		})
		if err != nil {
			return nil, err
		}
		lease.route = inner
	}
	lease.preference = pref
	if pref.users == 0 {
		pref.pid, pref.path, pref.saved, pref.identity = process.PID, targetExecutablePath, lease.saved, identity
		pref.attempted, pref.failed = false, false
	}
	pref.users++
	if deps.prepareSelection != nil && pref.users > 1 {
		lease.preparedSelectionConfirmed = true
	} else if deps.prepareSelection != nil {
		pref.failed = true
		if err := lease.verifyCapturedTargetIdle(ctx); err != nil {
			return lease, err
		}
		// Preserve a reachable restoration lease even if a one-way post fails
		// locally after the target has received it.
		lease.selectionAttempted = true
		uid := compatAudioDeviceUID
		if err := deps.prepareSelection(ctx, locator, &uid); err != nil {
			return lease, fmt.Errorf("mimac-compat route: prepare microphone selection: %w", err)
		}
		lease.preparedSelectionConfirmed = true
		pref.failed = false
		if err := identity.Check(); err != nil {
			return lease, err
		}
	}

	if err := ctx.Err(); err != nil {
		return lease, err
	}
	if deps.prepareSelection == nil {
		if err := lease.verifyCapturedTargetIdle(ctx); err != nil {
			return lease, err
		}
	}

	if deps.systemMic {
		return lease, nil
	}
	owner, err = deps.openDeviceOwner(generation, libraryPath)
	if err != nil {
		return lease, fmt.Errorf("mimac-compat route: open Xiaomi device owner: %w", err)
	}
	if owner == nil {
		return lease, errCompatRouteOwnerNil
	}
	if device, ok := owner.(interface{ DiscardUnclaimedPress() }); ok {
		lease.route.discardUnclaimed = device.DiscardUnclaimedPress
	}
	if err := ctx.Err(); err != nil {
		return lease, err
	}
	return lease, nil
}

func (lease *compatLiveAudioRoute) openReceiver(config audiooutput.Config, deps compatAudioRouteDependencies) (*compatAudioReceiverSink, error) {
	sink, openErr := deps.openSink(config)
	if sink == nil {
		return nil, openErr
	}
	if deps.prepareControl != nil {
		sink = &compatControlPreparedSink{
			xiaomiPreparedSink: sink,
			prepareControl: func(ctx context.Context) error {
				if err := lease.identity.Check(); err != nil {
					return err
				}
				if deps.editorRecovery != nil {
					if err := deps.editorRecovery.prepareReplacement(ctx, lease); err != nil {
						return fmt.Errorf("mimac-compat route: reconnect editor: %w", err)
					}
				}
				if err := deps.prepareControl(ctx, lease.locator, lease.pid); err != nil {
					return fmt.Errorf("mimac-compat route: prepare control service: %w", err)
				}
				return lease.checkControlIdle(ctx)
			},
		}
	}
	receiver := &compatAudioReceiverSink{
		confirmStartup:     lease.target.bundleID == compatDoubaoBundleID,
		xiaomiPreparedSink: sink,
		inspector:          lease.inspector,
		identity:           lease.identity,
		pid:                lease.pid,
		deviceUID:          compatAudioDeviceUID,
	}
	if lease.editorRecovery != nil {
		receiver.onFault = lease.recordEditorOnExit
		receiver.onDrained = func() { lease.editorRecovery.releaseRoute(lease) }
	}
	return receiver, openErr
}

func validateCompatAudioRouteTarget(target compatAudioRouteTarget, executablePath string, locator voicetools.Locator) error {
	if target.bundleID == "" || target.bundleName == "" || target.executableName == "" || target.name == "" ||
		!filepath.IsAbs(executablePath) || filepath.Base(executablePath) != target.executableName {
		return errCompatRouteTarget
	}
	cleanExecutable := filepath.Clean(executablePath)
	for _, bundlePath := range voicetools.ApplicationCandidates(locator.InputMethodDirs, target.bundleName) {
		if cleanExecutable == filepath.Join(bundlePath, "Contents", "MacOS", target.executableName) {
			return nil
		}
	}
	return fmt.Errorf("%w: executable is outside the locator's %s bundle candidates", errCompatRouteTarget, target.name)
}

func uniqueCompatTargetProcess(inspector compatAudioInspector, bundleID string) (audioroute.ProcessInput, error) {
	processes, err := inspector.InputsForBundle(bundleID)
	if err != nil {
		return audioroute.ProcessInput{}, fmt.Errorf("mimac-compat route: inspect target process: %w", err)
	}
	if len(processes) != 1 || !processes[0].Found || processes[0].PID <= 0 {
		return audioroute.ProcessInput{}, fmt.Errorf("mimac-compat route: expected one Core Audio client for %q, found %d", bundleID, len(processes))
	}
	return processes[0], nil
}

func requireCompatTargetIdle(ctx context.Context, inspector compatAudioInspector, identity compatProcessIdentity, pid int32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := identity.Check(); err != nil {
		return err
	}
	process, err := inspector.ProcessInput(pid)
	if err != nil {
		return fmt.Errorf("mimac-compat route: inspect target input state: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := identity.Check(); err != nil {
		return err
	}
	if !process.Found || process.PID != pid {
		return errCompatRouteTargetMissing
	}
	if process.RunningInput {
		return errCompatRouteTargetBusy
	}
	return nil
}

func cloneMicrophoneOptional(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// One saved preference per installed target. Source owners can retire in either order.
type compatPreference struct {
	mu                sync.Mutex
	users             int
	pid               int32
	path              string
	identity          compatProcessIdentity
	saved             *string
	attempted, failed bool
}

func (s *shell) compatPreferenceFor(id string) *compatPreference {
	if s.liveAudio.preferences == nil {
		s.liveAudio.preferences = make(map[string]*compatPreference)
	}
	if s.liveAudio.preferences[id] == nil {
		s.liveAudio.preferences[id] = &compatPreference{}
	}
	return s.liveAudio.preferences[id]
}

type compatLiveAudioRoute struct {
	checkControl    func(bridge.ActionPlan, uint64) error
	preference      *compatPreference
	sinks           *preparedAudioOwner
	generation      uint64
	locator         voicetools.Locator
	target          compatAudioRouteTarget
	pid             int32
	identity        compatProcessIdentity
	inspector       compatAudioInspector
	route           *xiaomiAudioRoute
	saved           *string
	readSelection   func(context.Context, voicetools.Locator) (compatAudioSelection, error)
	request         func(context.Context, voicetools.Locator, *string) error
	verifySelection func(context.Context, voicetools.Locator, *string) error

	idleTimeout time.Duration
	idlePoll    time.Duration

	editorRecovery          *doubaoEditorRecovery
	editorRetirementReceipt *editorRetirementReceipt
	closeGate               chan struct{}
	mu                      sync.Mutex
	closing                 bool
	closed                  bool
	routeDone               bool
	leaseDone               bool
	retired                 bool
	selectionAttempted      bool
	// A one-way request can still be in flight when the saved value is read.
	// Only confirmed preparation establishes that value as a later choice.
	preparedSelectionConfirmed bool
}

// voicePromptTarget exposes only the already captured route identity to a
// per-tool presentation adapter. The adapter still validates its own bundle
// and window semantics before changing any native UI.
func (r *compatLiveAudioRoute) voicePromptTarget() (string, int32, string, bool) {
	if r == nil || r.pid <= 0 || r.target.bundleID == "" || r.target.executableName == "" {
		return "", 0, "", false
	}
	return r.target.bundleID, r.pid, r.target.executableName, true
}

var _ liveAudioRoute = (*compatLiveAudioRoute)(nil)

func (r *compatLiveAudioRoute) Start() error {
	if r != nil && r.sinks != nil {
		return r.sinks.Start()
	}
	if r == nil || r.route == nil {
		return errCompatRouteUnavailable
	}
	return r.route.Start()
}

// BeforeStart verifies a prepared input preference, or reasserts it for tools
// whose contract requires action-time selection. Preference confirmation never
// replaces WaitReceiver's exact PID/UID gate before PCM delivery.
func (r *compatLiveAudioRoute) BeforeStart(ctx context.Context) error {
	if r == nil || r.route == nil && r.sinks == nil {
		return errCompatRouteUnavailable
	}
	if ctx == nil {
		return errCompatRouteContext
	}
	select {
	case r.closeGate <- struct{}{}:
	default:
		return errCompatRouteOperationBusy
	}
	defer func() { <-r.closeGate }()
	if err := ctx.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	closing := r.closing || r.closed || r.routeDone
	r.mu.Unlock()
	if closing {
		return errCompatRouteUnavailable
	}
	if err := r.verifyCapturedTargetIdle(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.verifySelection != nil {
		uid := compatAudioDeviceUID
		if err := r.verifySelection(ctx, r.locator, &uid); err != nil {
			return fmt.Errorf("mimac-compat route: verify prepared microphone selection: %w", err)
		}
		return r.verifyCapturedTargetIdle(ctx)
	}
	if r.request == nil {
		return errors.New("mimac-compat route: microphone selection requester is unavailable")
	}

	uid := compatAudioDeviceUID
	// Mark before posting: a local error does not prove the notification was
	// undelivered, so Close must still attempt restoration of the captured Optional.
	r.mu.Lock()
	if r.closing || r.closed || r.routeDone {
		r.mu.Unlock()
		return errCompatRouteUnavailable
	}
	r.selectionAttempted = true
	r.mu.Unlock()

	if err := r.request(ctx, r.locator, &uid); err != nil {
		return fmt.Errorf("mimac-compat route: request MiMac microphone selection (unacknowledged): %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.verifyCapturedTargetIdle(ctx); err != nil {
		return fmt.Errorf("mimac-compat route: verify target after microphone request: %w", err)
	}
	if r.editorRecovery != nil {
		r.editorRecovery.begin(r)
	}
	return nil
}

func (r *compatLiveAudioRoute) verifyCapturedTargetIdle(ctx context.Context) error {
	if r.identity == nil || r.inspector == nil || r.pid <= 0 {
		return errCompatRouteTargetNil
	}
	process, err := uniqueCompatTargetProcess(r.inspector, r.target.bundleID)
	if err != nil {
		return err
	}
	if process.PID != r.pid {
		return errCompatRouteTargetMissing
	}
	return requireCompatTargetIdle(ctx, r.inspector, r.identity, r.pid)
}

func (r *compatLiveAudioRoute) DiscardUnclaimedPress() {
	if r != nil && r.route != nil {
		r.route.DiscardUnclaimedPress()
	}
}

func (r *compatLiveAudioRoute) Ready() bool {
	if r != nil && r.sinks != nil {
		return r.sinks.Ready()
	}
	if r == nil || r.route == nil {
		return false
	}
	return r.route.Ready()
}

func (r *compatLiveAudioRoute) Error() error {
	if r != nil && r.sinks != nil {
		return r.sinks.Error()
	}
	if r == nil {
		return errCompatRouteUnavailable
	}
	if r.route == nil {
		return errCompatRouteUnavailable
	}
	return r.route.Error()
}

func (r *compatLiveAudioRoute) sourceFailure() error {
	if r == nil || r.route == nil {
		return nil
	}
	return r.route.sourceFailure()
}

func (r *compatLiveAudioRoute) Changes() <-chan struct{} {
	if r != nil && r.sinks != nil {
		return r.sinks.Changes()
	}
	if r == nil || r.route == nil {
		return nil
	}
	return r.route.Changes()
}

func (r *compatLiveAudioRoute) Prepare(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
	if r == nil || r.route == nil && r.sinks == nil {
		return audiosession.Resources{}, errCompatRouteUnavailable
	}
	if token.Device().Generation() != r.generation {
		return audiosession.Resources{}, errXiaomiAudioTokenGeneration
	}
	if r.editorRecovery != nil {
		r.editorRecovery.bindSessionEditorIdentity(r, token)
	}
	prepare := r.sinks.Prepare
	if r.route != nil {
		prepare = r.route.Prepare
	}
	resources, err := prepare(ctx, token)
	if err == nil && r.target.keepSourceOnReceiverStop {
		resources.RecoverableReceiverStop = retainSourceAfterReceiverLoss
	}
	return resources, err
}

// Close first quiesces the audio resources and ATVV owner. Only then does it
// wait, with a bound, for the captured target process to become input-idle and
// post the saved Optional value. A new external choice retires the lease.
// For an unacknowledged request the original value may still be stale.
// A changed/exited original process retires its
// in-memory lease; the global notification is never sent to a known new PID.
// A nil result from RequestMicrophoneSelection confirms only local posting,
// not effective target restoration.
func (r *compatLiveAudioRoute) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		return errCompatRouteContext
	}
	if r.closeGate == nil {
		r.closeGate = make(chan struct{}, 1)
	}
	select {
	case r.closeGate <- struct{}{}:
	case <-ctx.Done():
		return errors.Join(audiosession.ErrCleanupPending, ctx.Err())
	}
	defer func() { <-r.closeGate }()
	if err := ctx.Err(); err != nil {
		return errors.Join(audiosession.ErrCleanupPending, err)
	}

	r.mu.Lock()
	closed, routeDone := r.closed, r.routeDone
	if !closed {
		r.closing = true
	}
	r.mu.Unlock()
	if closed {
		return nil
	}
	if !routeDone && r.sinks != nil {
		if err := r.sinks.Close(ctx); err != nil {
			return err
		}
	}
	if !routeDone && r.route != nil {
		if err := r.route.Close(ctx); err != nil {
			return err
		}
		r.mu.Lock()
		r.routeDone = true
		r.mu.Unlock()
	} else if r.route == nil {
		r.mu.Lock()
		r.routeDone = true
		r.mu.Unlock()
	}

	if r.editorRecovery != nil {
		r.editorRecovery.releaseRoute(r)
	}
	r.mu.Lock()
	selectionAttempted, leaseDone, retired := r.selectionAttempted, r.leaseDone, r.retired
	r.mu.Unlock()
	if p := r.preference; p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.attempted = p.attempted || selectionAttempted
		selectionAttempted = p.attempted && p.users == 1
	}
	if selectionAttempted && !leaseDone && !retired {
		retired, err := r.waitForCapturedTargetIdle(ctx)
		if err != nil {
			return err
		}
		if retired {
			r.mu.Lock()
			r.retired, r.leaseDone = true, true
			r.mu.Unlock()
			r.confirmEditorProcessRetired()
		} else {
			alive, err := r.capturedTargetAlive()
			if err != nil {
				return err
			}
			if !alive {
				r.mu.Lock()
				r.retired, r.leaseDone = true, true
				r.mu.Unlock()
				r.confirmEditorProcessRetired()
			}
			if err := r.verifyRestoreTargetIdle(ctx); err != nil {
				if !r.isLeaseDone() {
					return err
				}
			}
			if !r.isLeaseDone() {
				selection, err := r.readSelection(ctx, r.locator)
				if err != nil {
					return fmt.Errorf("mimac-compat route: inspect microphone ownership before restoring: %w", err)
				}
				current := selection.preferredUID
				ours := current != nil && *current == compatAudioDeviceUID
				unchanged := current == r.saved || (current != nil && r.saved != nil && *current == *r.saved)
				if !ours && (r.preparedSelectionConfirmed || !unchanged) {
					r.mu.Lock()
					r.retired, r.leaseDone = true, true
					r.mu.Unlock()
				} else if err := r.verifyRestoreTargetIdle(ctx); err != nil && !r.isLeaseDone() {
					return err
				}
			}
			if !r.isLeaseDone() {
				if err := r.identity.Check(); err != nil {
					if errors.Is(err, processidentity.ErrIdentityChanged) {
						r.mu.Lock()
						r.retired, r.leaseDone = true, true
						r.mu.Unlock()
						r.confirmEditorProcessRetired()
					} else {
						return fmt.Errorf("mimac-compat route: verify original target before restoring selection: %w", err)
					}
				}
			}
			if !r.isLeaseDone() {
				if r.request == nil {
					return errors.New("mimac-compat route: microphone selection requester is unavailable")
				}
				if err := ctx.Err(); err != nil {
					return errors.Join(audiosession.ErrCleanupPending, err)
				}
				if err := r.request(ctx, r.locator, cloneMicrophoneOptional(r.saved)); err != nil {
					return fmt.Errorf("mimac-compat route: restore saved microphone selection (unacknowledged): %w", err)
				}
				r.mu.Lock()
				r.leaseDone = true
				r.mu.Unlock()
			}
		}
	}

	r.mu.Lock()
	r.closed = true
	if r.preference != nil {
		r.preference.users--
	}
	r.mu.Unlock()
	if r.editorRecovery != nil {
		r.editorRecovery.finishRoute(r.editorRetirementReceipt)
	}
	return nil
}

func (r *compatLiveAudioRoute) isLeaseDone() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leaseDone
}

func (r *compatLiveAudioRoute) waitForCapturedTargetIdle(ctx context.Context) (bool, error) {
	if r.identity == nil || r.inspector == nil {
		return false, errCompatRouteTargetNil
	}
	waitCtx, cancel := context.WithTimeout(ctx, r.idleTimeout)
	defer cancel()
	for {
		if err := waitCtx.Err(); err != nil {
			return false, errors.Join(audiosession.ErrCleanupPending, err)
		}
		alive, err := r.capturedTargetAlive()
		if err != nil {
			if !errors.Is(err, errCompatRouteRetirementPending) {
				return false, err
			}
			if err := waitForCompatRouteRetirementPoll(waitCtx, r.idlePoll); err != nil {
				return false, errors.Join(audiosession.ErrCleanupPending, err)
			}
			continue
		}
		if !alive {
			return true, nil
		}
		process, err := r.inspector.ProcessInput(r.pid)
		if err != nil {
			return false, fmt.Errorf("mimac-compat route: wait for %s input idle: %w", r.target.name, err)
		}
		if err := waitCtx.Err(); err != nil {
			return false, errors.Join(audiosession.ErrCleanupPending, err)
		}
		if !process.Found {
			// The process identity is still alive but Core Audio no longer exposes
			// its client object; retain the lease instead of broadcasting to an
			// unverified notification recipient.
			return false, errCompatRouteTargetMissing
		}
		if process.PID != r.pid {
			return false, errCompatRouteTargetMissing
		}
		if !process.RunningInput {
			if err := r.identity.Check(); err != nil {
				if errors.Is(err, processidentity.ErrIdentityChanged) {
					return true, nil
				}
				return false, fmt.Errorf("mimac-compat route: verify idle %s identity: %w", r.target.name, err)
			}
			return false, nil
		}
		if err := waitForCompatRouteRetirementPoll(waitCtx, r.idlePoll); err != nil {
			return false, errors.Join(audiosession.ErrCleanupPending, err)
		}
	}
}

func waitForCompatRouteRetirementPoll(ctx context.Context, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// capturedTargetAlive distinguishes a retired target from a transient native
// identity read failure. It never considers another bundle PID to be the
// captured target and never requests restoration for that new generation.
func (r *compatLiveAudioRoute) capturedTargetAlive() (bool, error) {
	err := r.identity.Check()
	if err == nil {
		return true, nil
	}
	if errors.Is(err, processidentity.ErrIdentityChanged) {
		return false, nil
	}
	if !errors.Is(err, processidentity.ErrReadFailed) {
		return false, fmt.Errorf("mimac-compat route: check captured %s identity: %w", r.target.name, err)
	}
	processes, listErr := r.inspector.InputsForBundle(r.target.bundleID)
	if listErr != nil {
		return false, errors.Join(fmt.Errorf("mimac-compat route: check captured %s exit: %w", r.target.name, err), listErr)
	}
	for _, process := range processes {
		if process.PID == r.pid {
			return false, fmt.Errorf("%w: %w", errCompatRouteRetirementPending, err)
		}
	}
	return false, nil
}

func (r *compatLiveAudioRoute) confirmEditorProcessRetired() {
	if r != nil && r.editorRetirementReceipt != nil {
		r.editorRetirementReceipt.confirmed.Store(true)
	}
}

func (r *compatLiveAudioRoute) verifyRestoreTargetIdle(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(audiosession.ErrCleanupPending, err)
	}
	processes, err := r.inspector.InputsForBundle(r.target.bundleID)
	if err != nil {
		return fmt.Errorf("mimac-compat route: verify target before restoring selection: %w", err)
	}
	if len(processes) != 1 || !processes[0].Found || processes[0].PID != r.pid {
		return errCompatRouteTargetMissing
	}
	if err := r.identity.Check(); err != nil {
		return fmt.Errorf("mimac-compat route: verify target before restoring selection: %w", err)
	}
	process, err := r.inspector.ProcessInput(r.pid)
	if err != nil {
		return fmt.Errorf("mimac-compat route: verify target idle before restoring selection: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(audiosession.ErrCleanupPending, err)
	}
	if !process.Found || process.PID != r.pid {
		return errCompatRouteTargetMissing
	}
	if process.RunningInput {
		return errCompatRouteTargetBusy
	}
	return nil
}
