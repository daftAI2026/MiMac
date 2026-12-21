// Package bridge contains the single-owner, side-effect-free state core used
// to coordinate button presses, voice sessions, and synthesized key leases.
// It deliberately has no platform, audio, timer, or goroutine dependencies.
package bridge

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidInput   = errors.New("bridge: invalid input")
	ErrInvalidBinding = errors.New("bridge: invalid binding")
	ErrUnknownEvent   = errors.New("bridge: unknown event")
)

// Key is an abstract key identifier. The core does not infer OS keycodes or
// assign special semantics to names such as Fn; an adapter owns that mapping
// and should canonicalize aliases before sending keys to this package.
type Key string

func NewKey(name string) (Key, error) {
	key := Key(name)
	if !validKey(key) {
		return "", fmt.Errorf("%w: empty or malformed key name", ErrInvalidInput)
	}
	return key, nil
}

func validKey(key Key) bool {
	name := string(key)
	return strings.TrimSpace(name) != "" && !strings.ContainsRune(name, '\x00') && utf8.ValidString(name)
}

// EndPolicy determines how a voice session interacts with a target. The
// key-based policies release their held key lease at the physical edge or
// source-drain boundary, or use a toggle tap. Audio has no target key output.
// Cancellation never guesses a toggle's external state.
type EndPolicy uint8

const (
	PolicyExactEdge EndPolicy = iota + 1
	PolicyAfterDrain
	PolicyToggle
	PolicyAudio
)

func (p EndPolicy) valid() bool {
	return p == PolicyExactEdge || p == PolicyAfterDrain || p == PolicyToggle || p == PolicyAudio
}

// Binding is immutable outside this package. Keys preserves the caller's
// order, which is used for key-downs and reversed for key-ups.
type Binding struct {
	policy   EndPolicy
	isolated bool
	keys     []Key
}

func NewBinding(policy EndPolicy, keys ...Key) (Binding, error) {
	b := Binding{policy: policy, keys: cloneKeys(keys)}
	if err := b.validate(); err != nil {
		return Binding{}, err
	}
	return b, nil
}

// NewAudioBinding creates an immutable voice binding that manages an audio
// source without requesting any keyboard output.
func NewAudioBinding() Binding { return Binding{policy: PolicyAudio} }

// SupportsLock excludes protocols that keep a synthetic key held.
func (b Binding) SupportsLock() bool { return b.policy == PolicyAudio || b.policy == PolicyToggle }

// Isolated reserves the output sink for an external voice shortcut.
func (b Binding) Isolated() Binding { b.isolated = true; return b }

func (b Binding) Policy() EndPolicy { return b.policy }

func (b Binding) Keys() []Key { return cloneKeys(b.keys) }

func (b Binding) clone() Binding {
	return Binding{policy: b.policy, isolated: b.isolated, keys: cloneKeys(b.keys)}
}

func (b Binding) validate() error {
	if !b.policy.valid() {
		return fmt.Errorf("%w: unknown end policy", ErrInvalidBinding)
	}
	if b.policy == PolicyAudio {
		if len(b.keys) != 0 {
			return fmt.Errorf("%w: audio binding cannot contain keys", ErrInvalidBinding)
		}
		return nil
	}
	return validateKeys(b.keys, ErrInvalidBinding)
}

func cloneKeys(keys []Key) []Key {
	return append([]Key(nil), keys...)
}

func validateKeys(keys []Key, base error) error {
	if len(keys) == 0 {
		return fmt.Errorf("%w: key sequence is empty", base)
	}
	seen := make(map[Key]struct{}, len(keys))
	for _, key := range keys {
		if !validKey(key) {
			return fmt.Errorf("%w: empty or malformed key name", base)
		}
		if _, ok := seen[key]; ok {
			return fmt.Errorf("%w: duplicate key in chord", base)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// Device identifies one connection generation. A reconnect or replacement
// on one Core must use a strictly larger generation so callbacks from an
// earlier connection stay stale even if the same physical device returns.
type Device struct {
	id         string
	generation uint64
}

func NewDevice(id string, generation uint64) (Device, error) {
	d := Device{id: id, generation: generation}
	if !d.valid() {
		return Device{}, fmt.Errorf("%w: device id and nonzero generation are required", ErrInvalidInput)
	}
	return d, nil
}

func (d Device) ID() string         { return d.id }
func (d Device) Generation() uint64 { return d.generation }

func (d Device) valid() bool {
	return strings.TrimSpace(d.id) != "" && !strings.ContainsRune(d.id, '\x00') && utf8.ValidString(d.id) && d.generation != 0
}

// PressToken identifies one physical button press. PressID must be unique
// and monotonically increasing within a device generation.
type PressToken struct {
	device   Device
	buttonID string
	pressID  uint64
}

func NewPressToken(device Device, physicalButtonID string, pressID uint64) (PressToken, error) {
	p := PressToken{device: device, buttonID: physicalButtonID, pressID: pressID}
	if !p.valid() {
		return PressToken{}, fmt.Errorf("%w: invalid press token", ErrInvalidInput)
	}
	return p, nil
}

func (p PressToken) Device() Device           { return p.device }
func (p PressToken) PhysicalButtonID() string { return p.buttonID }
func (p PressToken) PressID() uint64          { return p.pressID }

func (p PressToken) valid() bool {
	return p.device.valid() && strings.TrimSpace(p.buttonID) != "" && !strings.ContainsRune(p.buttonID, '\x00') && utf8.ValidString(p.buttonID) && p.pressID != 0
}

// SessionToken scopes asynchronous source callbacks to one session and
// connection generation.
type SessionToken struct {
	device Device
	id     uint64
}

func (t SessionToken) Device() Device { return t.device }
func (t SessionToken) ID() uint64     { return t.id }

func (t SessionToken) valid() bool { return t.device.valid() && t.id != 0 }

// Event is sealed so adapters can only submit the event forms defined here.
// Constructors copy any supplied slices; Step still validates all payloads.
type Event interface{ bridgeEvent() }

type connectedEvent struct{ device Device }
type disconnectedEvent struct{ device Device }
type voiceBeganEvent struct {
	press      PressToken
	binding    Binding
	hasBinding bool
}
type voiceLockEvent struct{ token SessionToken }
type lockedStopEvent struct{ token SessionToken }

func (voiceLockEvent) bridgeEvent()  {}
func (lockedStopEvent) bridgeEvent() {}

// LockVoice releases the physical slot while retaining the same audio session.
func LockVoice(token SessionToken) Event { return voiceLockEvent{token} }

// StopLockedVoice cannot stop a replacement or a still-held session.
func StopLockedVoice(token SessionToken) Event { return lockedStopEvent{token} }

type voiceEndedEvent struct{ press PressToken }
type pressCancelledEvent struct{ press PressToken }
type deferredVoiceBeganEvent struct {
	press   PressToken
	binding Binding
}
type deferredVoiceReadyEvent struct{ press PressToken }
type deferredVoicePromoteEvent struct{ press PressToken }
type deferredVoiceCancelEvent struct{ press PressToken }
type observedBeganEvent struct{ press PressToken }
type targetActionBeganEvent struct {
	press PressToken
	plan  ActionPlan
}
type cancelToolActionsEvent struct{ toolID string }
type sourcePreparedEvent struct {
	token      SessionToken
	resourceID string
}
type receiverStoppedEvent struct{ token SessionToken }
type sourceFailedEvent struct{ token SessionToken }
type sourceDrainedEvent struct{ token SessionToken }

// AudioEventIdentity returns the session carried by a completion even when a later press is active.
func AudioEventIdentity(event Event) (string, SessionToken) {
	switch e := event.(type) {
	case sourcePreparedEvent:
		return "prepared", e.token
	case sourceDrainedEvent:
		return "drained", e.token
	case receiverStoppedEvent:
		return "receiver_stopped", e.token
	case sourceFailedEvent:
		return "failed", e.token
	default:
		return "", SessionToken{}
	}
}

type timeoutEvent struct{ token SessionToken }
type routeEvent struct{ available bool }
type scopeEvent struct{ available bool }
type configureEvent struct{ binding Binding }
type outputFailedEvent struct {
	failureID           uint64
	uncertainToggleKeys []Key
}
type outputRecoveredEvent struct{ failureID uint64 }
type ordinaryBeganEvent struct {
	press PressToken
	keys  []Key
}
type ordinaryEndedEvent struct{ press PressToken }
type confirmToggleIdleEvent struct{ keys []Key }

func (connectedEvent) bridgeEvent()            {}
func (disconnectedEvent) bridgeEvent()         {}
func (voiceBeganEvent) bridgeEvent()           {}
func (voiceEndedEvent) bridgeEvent()           {}
func (pressCancelledEvent) bridgeEvent()       {}
func (deferredVoiceBeganEvent) bridgeEvent()   {}
func (deferredVoiceReadyEvent) bridgeEvent()   {}
func (deferredVoicePromoteEvent) bridgeEvent() {}
func (deferredVoiceCancelEvent) bridgeEvent()  {}
func (observedBeganEvent) bridgeEvent()        {}
func (targetActionBeganEvent) bridgeEvent()    {}
func (cancelToolActionsEvent) bridgeEvent()    {}
func (sourcePreparedEvent) bridgeEvent()       {}
func (receiverStoppedEvent) bridgeEvent()      {}
func (sourceFailedEvent) bridgeEvent()         {}
func (sourceDrainedEvent) bridgeEvent()        {}
func (timeoutEvent) bridgeEvent()              {}
func (routeEvent) bridgeEvent()                {}
func (scopeEvent) bridgeEvent()                {}
func (configureEvent) bridgeEvent()            {}
func (outputFailedEvent) bridgeEvent()         {}
func (outputRecoveredEvent) bridgeEvent()      {}
func (ordinaryBeganEvent) bridgeEvent()        {}
func (ordinaryEndedEvent) bridgeEvent()        {}
func (confirmToggleIdleEvent) bridgeEvent()    {}

func DeviceConnected(device Device) Event    { return connectedEvent{device: device} }
func DeviceDisconnected(device Device) Event { return disconnectedEvent{device: device} }
func VoiceBegan(press PressToken) Event      { return voiceBeganEvent{press: press} }

// VoiceBeganWithBinding starts a press with the immutable binding resolved for
// that press without changing Core's adopted binding.
func VoiceBeganWithBinding(press PressToken, binding Binding) Event {
	return voiceBeganEvent{press: press, binding: binding.clone(), hasBinding: true}
}

func VoiceEnded(press PressToken) Event { return voiceEndedEvent{press: press} }

// PressCancelled retires one physical press as a cancellation. If it owns the
// active voice session, Core cancels that session instead of stopping it as a
// clean release.
func PressCancelled(press PressToken) Event { return pressCancelledEvent{press: press} }

// DeferredVoiceBegan records a held physical voice press while the prior
// session drains or the selected route is temporarily unavailable. It owns
// no target action until VoiceRouteReady and PromoteDeferredVoice arrive.
func DeferredVoiceBegan(press PressToken, binding Binding) Event {
	return deferredVoiceBeganEvent{press: press, binding: binding.clone()}
}

// VoiceRouteReady acknowledges the existing route owner's readiness notice
// for this exact still-held physical press.
func VoiceRouteReady(press PressToken) Event { return deferredVoiceReadyEvent{press: press} }

// PromoteDeferredVoice starts a deferred press only after the host has
// revalidated its target and route. It is idempotent for stale press tokens.
func PromoteDeferredVoice(press PressToken) Event { return deferredVoicePromoteEvent{press: press} }

// CancelDeferredVoice forgets a pending start while retaining the physical
// press ledger until its matching release arrives.
func CancelDeferredVoice(press PressToken) Event { return deferredVoiceCancelEvent{press: press} }

// ObservedBegan records a physical press that has no adopted ordinary-key
// mapping. It never acquires a key lease; release it with OrdinaryEnded.
func ObservedBegan(press PressToken) Event { return observedBeganEvent{press: press} }

// TargetActionBegan freezes one resolved tool action to a physical press.
// Release and interruption use the same active-press ledger as ordinary keys.
func TargetActionBegan(press PressToken, plan ActionPlan) Event {
	return targetActionBeganEvent{press: press, plan: plan.clone()}
}

// CancelToolActions interrupts active actions for toolID. It only releases
// local key leases; it never guesses a target-side cancel action.
func CancelToolActions(toolID string) Event { return cancelToolActionsEvent{toolID: toolID} }

// SourcePrepared reports one resource prepared for token. resourceID names a
// resource within that session; disposal effects carry both values.
func SourcePrepared(token SessionToken, resourceID string) Event {
	return sourcePreparedEvent{token: token, resourceID: resourceID}
}

// ReceiverStopped releases the target shortcut while the physical press still
// owns its source. Only the matching release or cancellation ends collection.
func ReceiverStopped(token SessionToken) Event { return receiverStoppedEvent{token: token} }
func SourceFailed(token SessionToken) Event    { return sourceFailedEvent{token: token} }

// SourceDrained means local source delivery has drained. It does not mean a
// target app received audio, recognized speech, or committed text.
func SourceDrained(token SessionToken) Event  { return sourceDrainedEvent{token: token} }
func SessionTimeout(token SessionToken) Event { return timeoutEvent{token: token} }
func RouteAvailable(available bool) Event     { return routeEvent{available: available} }
func ScopeAvailable(available bool) Event     { return scopeEvent{available: available} }
func Configure(binding Binding) Event         { return configureEvent{binding: binding.clone()} }

// OutputFailed reports a failure from the system key-output sink. failureID
// must be nonzero and increase monotonically for each distinct failure within
// this Core's lifetime. If a TargetTapEffect may have been partially submitted,
// pass its full chord in uncertainToggleKeys. The returned effects cancel work
// and release logical key leases; the physical press ledger remains until
// matching releases arrive.
func OutputFailed(failureID uint64, uncertainToggleKeys ...Key) Event {
	return outputFailedEvent{failureID: failureID, uncertainToggleKeys: cloneKeys(uncertainToggleKeys)}
}

// OutputRecovered reports that the sink has successfully cleaned every key it
// may have submitted for failureID. Output remains blocked until all presses
// recorded during that failure have ended or their device is retired.
func OutputRecovered(failureID uint64) Event { return outputRecoveredEvent{failureID: failureID} }

func OrdinaryBegan(press PressToken, keys ...Key) Event {
	return ordinaryBeganEvent{press: press, keys: cloneKeys(keys)}
}
func OrdinaryEnded(press PressToken) Event { return ordinaryEndedEvent{press: press} }
func ConfirmToggleIdle(keys ...Key) Event {
	return confirmToggleIdleEvent{keys: cloneKeys(keys)}
}

// Effect is a typed request for an adapter. Effects never report that a
// target app actually started, stopped, received PCM, or recognized speech.
type Effect interface{ bridgeEffect() }

type KeyDownEffect struct{ Key Key }
type KeyUpEffect struct{ Key Key }
type TargetTapEffect struct{ keys []Key }
type PrepareSourceEffect struct{ Token SessionToken }
type StopSourceEffect struct{ Token SessionToken }
type OpenGateEffect struct{ Token SessionToken }
type CloseGateEffect struct{ Token SessionToken }
type DisposeResourceEffect struct {
	Token      SessionToken
	ResourceID string
}
type BlockedEffect struct{ Reason BlockReason }

func (KeyDownEffect) bridgeEffect()         {}
func (KeyUpEffect) bridgeEffect()           {}
func (TargetTapEffect) bridgeEffect()       {}
func (PrepareSourceEffect) bridgeEffect()   {}
func (StopSourceEffect) bridgeEffect()      {}
func (OpenGateEffect) bridgeEffect()        {}
func (CloseGateEffect) bridgeEffect()       {}
func (DisposeResourceEffect) bridgeEffect() {}
func (BlockedEffect) bridgeEffect()         {}

// Keys returns the ordered chord for one atomic target tap. The adapter
// should press in this order and release in reverse, without retaining a
// lease for the tap.
func (e TargetTapEffect) Keys() []Key { return cloneKeys(e.keys) }

type BlockReason uint8

const (
	BlockTapConflictsWithHeldKey BlockReason = iota + 1
	BlockOrdinaryConflictsWithToggle
	BlockToggleRecoveryRequired
	BlockActionScopeUnsupported
	BlockActionConflictsWithToggle
	BlockActionConflictsWithHeldKey
)

type Phase uint8

const (
	PhasePreparing Phase = iota + 1
	PhaseCapturing
	PhaseDraining
)

type ownerKind uint8

const (
	ownerVoice ownerKind = iota + 1
	ownerOrdinary
	ownerObserved
	ownerAction
)

type leaseOwner struct {
	kind    ownerKind
	press   PressToken
	session SessionToken
}

type buttonSlot struct {
	device Device
	button string
}

type deviceConnection struct {
	device      Device
	online      bool
	lastPressID uint64
}

type activePress struct {
	token  PressToken
	kind   ownerKind
	keys   []Key
	owned  bool
	action ActionSpec
}

func pressLess(left, right PressToken) bool {
	if left.device.id != right.device.id {
		return left.device.id < right.device.id
	}
	if left.pressID != right.pressID {
		return left.pressID < right.pressID
	}
	if left.device.generation != right.device.generation {
		return left.device.generation < right.device.generation
	}
	return left.buttonID < right.buttonID
}

type sessionState struct {
	token           SessionToken
	press           PressToken
	binding         Binding
	phase           Phase
	resourceID      string
	stopOnRelease   bool
	receiverStopped bool
}

type deferredVoiceState struct {
	press   PressToken
	binding Binding
	ready   bool
}

type coreState struct {
	devices             map[string]deviceConnection
	routeKnown          bool
	routeAvailable      bool
	scopeKnown          bool
	scopeAvailable      bool
	nextSessionID       uint64
	configured          bool
	adopted             Binding
	pending             Binding
	hasPending          bool
	lastOutputFailureID uint64
	outputFailureID     uint64
	outputRecovered     bool
	session             *sessionState
	deferredVoice       *deferredVoiceState
	lastAction          *ActionSnapshot
	active              map[buttonSlot]activePress
	leases              map[Key]map[leaseOwner]struct{}
	uncertain           map[Key]struct{}
}

// Core is single-owner state. Call Step and Snapshot on one serialized
// owner; audio, device and UI adapters communicate by events and effects.
type Core struct {
	state       coreState
	initialized bool
}

func NewCore(initial Binding) (*Core, error) {
	if err := initial.validate(); err != nil {
		return nil, err
	}
	return newCore(initial, true), nil
}

// NewUnconfiguredCore creates a usable core with no adopted voice binding.
// Physical presses can still be observed, but voice presses cannot start
// sessions or request key/audio effects until Configure adopts a binding.
func NewUnconfiguredCore() *Core {
	return newCore(Binding{}, false)
}

func newCore(initial Binding, configured bool) *Core {
	return &Core{initialized: true, state: coreState{
		devices:       make(map[string]deviceConnection),
		nextSessionID: 1,
		configured:    configured,
		adopted:       initial.clone(),
		active:        make(map[buttonSlot]activePress),
		leases:        make(map[Key]map[leaseOwner]struct{}),
		uncertain:     make(map[Key]struct{}),
	}}
}

// Step applies one event and returns new effects. Invalid/unknown events do
// not mutate state. Stale callbacks are harmless; stale prepared resources
// are explicitly disposed.
func (c *Core) Step(event Event) ([]Effect, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: nil core", ErrInvalidInput)
	}
	if !c.initialized {
		return nil, fmt.Errorf("%w: zero-value core must be constructed with NewCore or NewUnconfiguredCore", ErrInvalidInput)
	}
	effects := make([]Effect, 0, 4)
	switch e := event.(type) {
	case connectedEvent:
		if !e.device.valid() {
			return nil, fmt.Errorf("%w: invalid device", ErrInvalidInput)
		}
		c.connect(e.device, &effects)
	case disconnectedEvent:
		if !e.device.valid() {
			return nil, fmt.Errorf("%w: invalid device", ErrInvalidInput)
		}
		c.disconnect(e.device, &effects)
	case voiceBeganEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid voice press", ErrInvalidInput)
		}
		binding := c.state.adopted
		requireConfigured := true
		if e.hasBinding {
			if err := e.binding.validate(); err != nil {
				return nil, err
			}
			binding = e.binding
			requireConfigured = false
		}
		c.voiceBegan(e.press, binding, requireConfigured, &effects)
	case voiceLockEvent:
		if !e.token.valid() {
			return nil, ErrInvalidInput
		}
		s := c.state.session
		if s != nil && s.token == e.token && s.stopOnRelease && s.phase != PhaseDraining && s.binding.SupportsLock() && !s.receiverStopped {
			s.stopOnRelease = false
			c.pressEnded(s.press, &effects)
		}
	case lockedStopEvent:
		if !e.token.valid() {
			return nil, ErrInvalidInput
		}
		if s := c.state.session; s != nil && s.token == e.token && !s.stopOnRelease {
			c.requestVoiceStop(e.token, &effects)
		}
	case voiceEndedEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid voice release", ErrInvalidInput)
		}
		c.pressEnded(e.press, &effects)
	case pressCancelledEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid press cancellation", ErrInvalidInput)
		}
		c.pressCancelled(e.press, &effects)
	case deferredVoiceBeganEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid deferred voice press", ErrInvalidInput)
		}
		if err := e.binding.validate(); err != nil {
			return nil, err
		}
		c.deferredVoiceBegan(e.press, e.binding, &effects)
	case deferredVoiceReadyEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid deferred voice readiness", ErrInvalidInput)
		}
		c.deferredVoiceReady(e.press)
	case deferredVoicePromoteEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid deferred voice promotion", ErrInvalidInput)
		}
		c.promoteDeferredVoice(e.press, &effects)
	case deferredVoiceCancelEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid deferred voice cancellation", ErrInvalidInput)
		}
		c.cancelDeferredVoice(e.press)
	case observedBeganEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid observed press", ErrInvalidInput)
		}
		c.beginPress(e.press, ownerObserved, nil)
	case targetActionBeganEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid action press", ErrInvalidInput)
		}
		if err := e.plan.validate(); err != nil {
			return nil, err
		}
		c.targetActionBegan(e.press, e.plan, &effects)
	case cancelToolActionsEvent:
		if !validKey(Key(e.toolID)) {
			return nil, fmt.Errorf("%w: invalid tool ID", ErrInvalidInput)
		}
		c.cancelToolActions(e.toolID, &effects)
	case sourcePreparedEvent:
		if !e.token.valid() || strings.TrimSpace(e.resourceID) == "" || strings.ContainsRune(e.resourceID, '\x00') || !utf8.ValidString(e.resourceID) {
			return nil, fmt.Errorf("%w: invalid prepared source", ErrInvalidInput)
		}
		c.sourcePrepared(e.token, e.resourceID, &effects)
	case receiverStoppedEvent:
		if !e.token.valid() {
			return nil, fmt.Errorf("%w: invalid receiver session", ErrInvalidInput)
		}
		if s := c.state.session; s != nil && s.token == e.token && s.resourceID != "" {
			s.receiverStopped = true
			c.releaseKeys(s.binding.keys, leaseOwner{kind: ownerVoice, session: s.token}, &effects)
		}
	case sourceFailedEvent:
		if !e.token.valid() {
			return nil, fmt.Errorf("%w: invalid failed session", ErrInvalidInput)
		}
		if c.state.session != nil && c.state.session.token == e.token {
			c.cancelSession(&effects)
		}
	case sourceDrainedEvent:
		if !e.token.valid() {
			return nil, fmt.Errorf("%w: invalid drained session", ErrInvalidInput)
		}
		c.sourceDrained(e.token, &effects)
	case timeoutEvent:
		if !e.token.valid() {
			return nil, fmt.Errorf("%w: invalid timeout session", ErrInvalidInput)
		}
		if c.state.session != nil && c.state.session.token == e.token {
			c.cancelSession(&effects)
		}
	case routeEvent:
		if !c.state.routeKnown || c.state.routeAvailable != e.available {
			c.state.routeKnown = true
			c.state.routeAvailable = e.available
			if !e.available {
				c.cancelSession(&effects)
			}
		}
	case scopeEvent:
		if !c.state.scopeKnown || c.state.scopeAvailable != e.available {
			c.state.scopeKnown = true
			c.state.scopeAvailable = e.available
			if !e.available {
				c.state.deferredVoice = nil
				if c.state.session != nil && c.state.session.binding.policy != PolicyAudio {
					c.cancelSession(&effects)
				}
				c.releaseOrdinary(&effects)
			}
		}
	case configureEvent:
		if err := e.binding.validate(); err != nil {
			return nil, err
		}
		binding := e.binding.clone()
		if c.state.session == nil {
			c.state.adopted = binding
			c.state.pending = Binding{}
			c.state.hasPending = false
		} else {
			c.state.pending = binding
			c.state.hasPending = true
		}
		c.state.configured = true
	case outputFailedEvent:
		if e.failureID == 0 {
			return nil, fmt.Errorf("%w: output failure ID is required", ErrInvalidInput)
		}
		if len(e.uncertainToggleKeys) != 0 {
			if err := validateKeys(e.uncertainToggleKeys, ErrInvalidInput); err != nil {
				return nil, err
			}
		}
		c.outputFailed(e.failureID, e.uncertainToggleKeys, &effects)
	case outputRecoveredEvent:
		if e.failureID == 0 {
			return nil, fmt.Errorf("%w: output recovery ID is required", ErrInvalidInput)
		}
		c.outputRecovered(e.failureID)
	case ordinaryBeganEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid ordinary press", ErrInvalidInput)
		}
		if err := validateKeys(e.keys, ErrInvalidInput); err != nil {
			return nil, err
		}
		c.ordinaryBegan(e.press, e.keys, &effects)
	case ordinaryEndedEvent:
		if !e.press.valid() {
			return nil, fmt.Errorf("%w: invalid ordinary release", ErrInvalidInput)
		}
		c.pressEnded(e.press, &effects)
	case confirmToggleIdleEvent:
		if err := validateKeys(e.keys, ErrInvalidInput); err != nil {
			return nil, err
		}
		if c.state.session == nil {
			for _, key := range e.keys {
				delete(c.state.uncertain, key)
			}
		}
	default:
		return nil, ErrUnknownEvent
	}
	return effects, nil
}

func (c *Core) connect(device Device, effects *[]Effect) {
	previous, exists := c.state.devices[device.id]
	if exists {
		if device.generation <= previous.device.generation {
			// A duplicate or stale connect cannot revive a disconnected generation.
			return
		}
		if previous.online {
			c.teardownDevice(previous.device, effects)
		}
	}
	c.state.devices[device.id] = deviceConnection{device: device, online: true}
}

func (c *Core) disconnect(device Device, effects *[]Effect) {
	connection, exists := c.state.devices[device.id]
	if !exists || !connection.online || device != connection.device {
		return
	}
	c.teardownDevice(device, effects)
	connection.online = false
	c.state.devices[device.id] = connection
}

func (c *Core) teardownDevice(device Device, effects *[]Effect) {
	if session := c.state.session; session != nil && session.token.device == device {
		c.cancelSession(effects)
	}
	c.releaseOrdinaryForDevice(device, effects)
	if pending := c.state.deferredVoice; pending != nil && pending.press.device == device {
		c.state.deferredVoice = nil
	}
	for slot := range c.state.active {
		if slot.device == device {
			delete(c.state.active, slot)
		}
	}
	c.finishOutputRecovery()
}

func (c *Core) voiceBegan(press PressToken, binding Binding, requireConfigured bool, effects *[]Effect) {
	if !c.beginPress(press, ownerVoice, nil) {
		return
	}
	if c.deferredFromOtherDevice(press) {
		c.observePress(press)
		return
	}
	allowed, reason := c.voiceBindingAdmission(binding, requireConfigured)
	if reason != 0 {
		*effects = append(*effects, BlockedEffect{Reason: reason})
	}
	if !allowed {
		return
	}
	c.startVoiceSession(press, binding, effects)
}

func (c *Core) startVoiceSession(press PressToken, binding Binding, effects *[]Effect) {
	binding = binding.clone()
	token := SessionToken{device: press.device, id: c.state.nextSessionID}
	c.state.nextSessionID++
	c.state.session = &sessionState{token: token, press: press, binding: binding, phase: PhasePreparing, stopOnRelease: true}
	if binding.policy == PolicyToggle {
		*effects = append(*effects, TargetTapEffect{keys: cloneKeys(binding.keys)})
	} else {
		c.acquire(binding.keys, leaseOwner{kind: ownerVoice, session: token}, effects)
	}
	*effects = append(*effects, PrepareSourceEffect{Token: token})
}

func (c *Core) deferredVoiceBegan(press PressToken, binding Binding, effects *[]Effect) {
	if !c.beginPress(press, ownerVoice, nil) {
		return
	}
	if c.deferredFromOtherDevice(press) {
		c.observePress(press)
		return
	}
	if session := c.state.session; session != nil &&
		(session.phase != PhaseDraining || session.press.device != press.device) {
		// A deferred start is only meaningful after the previous physical press
		// has ended. A different input source cannot take over a live or draining
		// session, so keep this edge observed only.
		c.observePress(press)
		return
	}
	c.state.deferredVoice = &deferredVoiceState{press: press, binding: binding.clone()}
}

func (c *Core) deferredFromOtherDevice(press PressToken) bool {
	pending := c.state.deferredVoice
	return pending != nil && pending.press != press && pending.press.device != press.device
}

func (c *Core) observePress(press PressToken) {
	slot := buttonSlot{device: press.device, button: press.buttonID}
	active, exists := c.state.active[slot]
	if !exists || active.token != press {
		return
	}
	active.kind = ownerObserved
	active.keys = nil
	active.owned = false
	c.state.active[slot] = active
}

func (c *Core) deferredVoiceReady(press PressToken) {
	pending := c.state.deferredVoice
	if pending == nil || pending.press != press || !c.deferredPressHeld(press) {
		return
	}
	pending.ready = true
}

func (c *Core) cancelDeferredVoice(press PressToken) {
	if pending := c.state.deferredVoice; pending != nil && pending.press == press {
		c.state.deferredVoice = nil
	}
}

func (c *Core) promoteDeferredVoice(press PressToken, effects *[]Effect) {
	if !c.CanPromoteDeferredVoice(press) {
		return
	}
	pending := c.state.deferredVoice
	c.state.deferredVoice = nil
	c.startVoiceSession(press, pending.binding, effects)
}

func (c *Core) deferredPressHeld(press PressToken) bool {
	if c == nil || !c.matchesCurrentDevice(press) {
		return false
	}
	active, ok := c.state.active[buttonSlot{device: press.device, button: press.buttonID}]
	return ok && active.token == press && active.kind == ownerVoice
}

func (c *Core) voiceBindingAdmission(binding Binding, requireConfigured bool) (allowed bool, reason BlockReason) {
	if c == nil || !c.initialized || c.state.outputFailureID != 0 || (requireConfigured && !c.state.configured) {
		return false, 0
	}
	if c.hasActionLease() {
		return false, BlockActionConflictsWithHeldKey
	}
	if !c.state.routeAvailable || c.state.session != nil {
		return false, 0
	}
	if binding.policy != PolicyAudio && !c.state.scopeAvailable {
		return false, 0
	}
	if c.hasUncertain(binding.keys) {
		return false, BlockToggleRecoveryRequired
	}
	if binding.isolated && len(c.state.leases) != 0 {
		return false, BlockActionConflictsWithHeldKey
	}
	if binding.policy == PolicyToggle && c.anyLeased(binding.keys) {
		return false, BlockTapConflictsWithHeldKey
	}
	return true, 0
}

// CanPromoteDeferredVoice reports whether this exact, still-held press is
// ready to start under the binding frozen when it was pressed.
func (c *Core) CanPromoteDeferredVoice(press PressToken) bool {
	if c == nil || !c.initialized || !press.valid() || !c.matchesCurrentDevice(press) {
		return false
	}
	connection := c.state.devices[press.device.id]
	pending := c.state.deferredVoice
	if pending == nil || pending.press != press || !pending.ready || press.pressID != connection.lastPressID || !c.deferredPressHeld(press) || c.state.session != nil {
		return false
	}
	allowed, _ := c.voiceBindingAdmission(pending.binding, false)
	return allowed
}

// CanBeginVoice reports whether VoiceBegan for press would pass this Core's
// current replay, device, button-slot, and session-admission checks. It does
// not reserve the press or mutate Core state; callers must serialize it with
// Configure and the subsequent VoiceBegan on the Core owner thread.
func (c *Core) CanBeginVoice(press PressToken) bool {
	if !c.canBeginPress(press) || c.deferredFromOtherDevice(press) {
		return false
	}
	allowed, _ := c.voiceBindingAdmission(c.state.adopted, true)
	return allowed
}

// CanBeginVoiceWithBinding reports whether the exact binding resolved for this
// press can be admitted. The caller must serialize this check and
// VoiceBeganWithBinding on the Core owner thread.
func (c *Core) CanBeginVoiceWithBinding(press PressToken, binding Binding) bool {
	if !c.canBeginPress(press) || binding.validate() != nil || c.deferredFromOtherDevice(press) {
		return false
	}
	allowed, _ := c.voiceBindingAdmission(binding, false)
	return allowed
}

func (c *Core) ordinaryBegan(press PressToken, keys []Key, effects *[]Effect) {
	if !c.beginPress(press, ownerOrdinary, keys) {
		return
	}
	slot := buttonSlot{device: press.device, button: press.buttonID}
	active := c.state.active[slot]
	if c.state.outputFailureID != 0 {
		return
	}
	if !c.state.scopeAvailable {
		return
	}
	if c.hasActionLease() {
		*effects = append(*effects, BlockedEffect{Reason: BlockActionConflictsWithHeldKey})
		return
	}
	if c.hasUncertain(keys) {
		*effects = append(*effects, BlockedEffect{Reason: BlockToggleRecoveryRequired})
		return
	}
	if s := c.state.session; s != nil && s.binding.isolated {
		*effects = append(*effects, BlockedEffect{Reason: BlockActionConflictsWithHeldKey})
		return
	}
	if s := c.state.session; s != nil && s.binding.policy == PolicyToggle && intersects(keys, s.binding.keys) {
		*effects = append(*effects, BlockedEffect{Reason: BlockOrdinaryConflictsWithToggle})
		return
	}
	owner := leaseOwner{kind: ownerOrdinary, press: press}
	c.acquire(keys, owner, effects)
	active.owned = true
	c.state.active[slot] = active
}

// CanBeginTargetAction checks the same physical slot and output gates as
// TargetActionBegan before the host prepares an action on the owner thread.
func (c *Core) CanBeginTargetAction(press PressToken, plan ActionPlan) bool {
	if !c.canBeginPress(press) || plan.validate() != nil {
		return false
	}
	allowed, _ := c.targetActionAdmission(plan)
	return allowed
}

func (c *Core) canBeginPress(press PressToken) bool {
	if c == nil || !c.initialized || !press.valid() || !c.matchesCurrentDevice(press) {
		return false
	}
	if press.pressID <= c.state.devices[press.device.id].lastPressID {
		return false
	}
	_, held := c.state.active[buttonSlot{device: press.device, button: press.buttonID}]
	return !held
}

func (c *Core) targetActionAdmission(plan ActionPlan) (bool, BlockReason) {
	if plan.spec.Scope == ActionApp {
		return false, BlockActionScopeUnsupported
	}
	if c.state.outputFailureID != 0 || !c.state.scopeAvailable {
		return false, 0
	}
	if c.hasUncertain(plan.keys) {
		return false, BlockToggleRecoveryRequired
	}
	if session := c.state.session; session != nil && session.binding.policy == PolicyToggle && intersects(plan.keys, session.binding.keys) {
		return false, BlockActionConflictsWithToggle
	}
	if len(c.state.leases) != 0 {
		return false, BlockActionConflictsWithHeldKey
	}
	return true, 0
}

func (c *Core) targetActionBegan(press PressToken, plan ActionPlan, effects *[]Effect) {
	if !c.beginPress(press, ownerAction, plan.keys) {
		return
	}
	slot := buttonSlot{device: press.device, button: press.buttonID}
	active := c.state.active[slot]
	active.action = plan.spec
	c.state.active[slot] = active

	if allowed, reason := c.targetActionAdmission(plan); !allowed {
		c.recordAction(press, plan, actionStatusInterrupted, RequestNone)
		if reason != 0 {
			*effects = append(*effects, BlockedEffect{Reason: reason})
		}
		return
	}

	if plan.spec.Trigger == ActionTap {
		c.recordAction(press, plan, actionStatusActive, plan.spec.Request)
		*effects = append(*effects, TargetTapEffect{keys: plan.Keys()})
		return
	}

	c.acquire(plan.keys, leaseOwner{kind: ownerAction, press: press}, effects)
	active.owned = true
	c.state.active[slot] = active
	c.recordAction(press, plan, actionStatusActive, plan.spec.Request)
}

func (c *Core) cancelToolActions(toolID string, effects *[]Effect) {
	presses := make([]activePress, 0)
	for _, active := range c.state.active {
		if active.kind == ownerAction && active.action.ToolID == toolID {
			presses = append(presses, active)
		}
	}
	sort.Slice(presses, func(i, j int) bool { return pressLess(presses[i].token, presses[j].token) })
	for _, active := range presses {
		if active.owned {
			c.releaseKeys(active.keys, leaseOwner{kind: ownerAction, press: active.token}, effects)
		}
		c.interruptAction(active.token)
		active.owned = false
		slot := buttonSlot{device: active.token.device, button: active.token.buttonID}
		c.state.active[slot] = active
	}
}

func (c *Core) recordAction(press PressToken, plan ActionPlan, status string, request TargetRequest) {
	c.state.lastAction = &ActionSnapshot{
		Press:         press,
		Plan:          plan.clone(),
		Status:        status,
		Request:       request,
		TargetOutcome: actionOutcomeUnknown,
	}
}

func (c *Core) interruptAction(press PressToken) {
	last := c.state.lastAction
	if last == nil || last.Press != press || last.Status != actionStatusActive {
		return
	}
	last.Status = actionStatusInterrupted
	last.Request = RequestNone
}

// beginPress applies the per-connection replay gate shared by every kind of
// physical press, then records the token in the active button slot.
func (c *Core) beginPress(press PressToken, kind ownerKind, keys []Key) bool {
	if !c.matchesCurrentDevice(press) || press.pressID <= c.state.devices[press.device.id].lastPressID {
		return false
	}
	c.advancePressID(press.device, press.pressID)
	slot := buttonSlot{device: press.device, button: press.buttonID}
	if _, exists := c.state.active[slot]; exists {
		return false
	}
	c.state.active[slot] = activePress{token: press, kind: kind, keys: cloneKeys(keys)}
	return true
}

// advancePressID makes every newer physical edge supersede an older deferred
// voice candidate. The active press itself remains recorded until its matching
// release, but an obsolete candidate must not block the next deferred gesture.
func (c *Core) advancePressID(device Device, pressID uint64) {
	connection, exists := c.state.devices[device.id]
	if !exists || !connection.online || connection.device != device || pressID <= connection.lastPressID {
		return
	}
	connection.lastPressID = pressID
	c.state.devices[device.id] = connection
	if pending := c.state.deferredVoice; pending != nil && pending.press.device == device && pending.press.pressID < pressID {
		c.state.deferredVoice = nil
	}
}

func (c *Core) pressEnded(press PressToken, effects *[]Effect) {
	if !c.matchesCurrentDevice(press) {
		return
	}
	// Reserve an observed press sequence even when its matching down event
	// was lost or reordered. A later stale began must not open a session.
	c.advancePressID(press.device, press.pressID)
	slot := buttonSlot{device: press.device, button: press.buttonID}
	active, exists := c.state.active[slot]
	if !exists || active.token != press {
		return
	}
	delete(c.state.active, slot)
	if pending := c.state.deferredVoice; pending != nil && pending.press == press {
		c.state.deferredVoice = nil
	}
	c.finishOutputRecovery()
	if active.kind == ownerObserved {
		return
	}
	if active.kind == ownerAction {
		if active.owned {
			c.releaseKeys(active.keys, leaseOwner{kind: ownerAction, press: press}, effects)
		}
		if last := c.state.lastAction; last != nil && last.Press == press && last.Status == actionStatusActive {
			if active.action.Trigger == ActionHold {
				last.Request = active.action.ReleaseRequest
			}
			last.Status = actionStatusReleased
		}
		return
	}
	if active.kind == ownerOrdinary {
		if active.owned {
			c.releaseKeys(active.keys, leaseOwner{kind: ownerOrdinary, press: press}, effects)
		}
		return
	}
	s := c.state.session
	if s == nil || s.press != press || !s.stopOnRelease {
		return
	}
	c.requestVoiceStop(s.token, effects)
}

func (c *Core) requestVoiceStop(token SessionToken, effects *[]Effect) {
	s := c.state.session
	if s == nil || s.token != token || s.phase == PhaseDraining {
		return
	}
	canDrainBeforePrepared := s.binding.policy == PolicyAfterDrain || s.binding.policy == PolicyToggle || s.binding.policy == PolicyAudio
	if s.resourceID == "" && !canDrainBeforePrepared {
		// Exact-edge releases its target keys with the physical edge. If source
		// readiness has not arrived yet, cancel preparation so a late callback
		// cannot start capture after the target action has already ended. Only
		// the policies that finish at the drain boundary keep this preparation.
		c.cancelSession(effects)
		return
	}
	if s.binding.policy == PolicyExactEdge {
		c.releaseKeys(s.binding.keys, leaseOwner{kind: ownerVoice, session: s.token}, effects)
	}
	s.phase = PhaseDraining
	*effects = append(*effects, StopSourceEffect{Token: s.token})
}

func (c *Core) pressCancelled(press PressToken, effects *[]Effect) {
	if !c.matchesCurrentDevice(press) {
		return
	}
	c.advancePressID(press.device, press.pressID)
	slot := buttonSlot{device: press.device, button: press.buttonID}
	active, exists := c.state.active[slot]
	if exists && active.token == press {
		delete(c.state.active, slot)
		if active.kind == ownerAction {
			if active.owned {
				c.releaseKeys(active.keys, leaseOwner{kind: ownerAction, press: press}, effects)
			}
			c.interruptAction(press)
		} else if active.kind == ownerOrdinary && active.owned {
			c.releaseKeys(active.keys, leaseOwner{kind: ownerOrdinary, press: press}, effects)
		}
	}
	if pending := c.state.deferredVoice; pending != nil && pending.press == press {
		c.state.deferredVoice = nil
	}
	if session := c.state.session; session != nil && session.press == press {
		c.cancelSession(effects)
	}
	c.finishOutputRecovery()
}

func (c *Core) sourcePrepared(token SessionToken, resourceID string, effects *[]Effect) {
	s := c.state.session
	if s == nil || s.token != token {
		*effects = append(*effects, DisposeResourceEffect{Token: token, ResourceID: resourceID})
		return
	}
	if s.resourceID != "" {
		if s.resourceID != resourceID {
			*effects = append(*effects, DisposeResourceEffect{Token: token, ResourceID: resourceID})
		}
		return
	}
	wasPreparing := s.phase == PhasePreparing
	drainingBeforePrepared := s.phase == PhaseDraining && s.resourceID == "" &&
		(s.binding.policy == PolicyAfterDrain || s.binding.policy == PolicyToggle || s.binding.policy == PolicyAudio)
	if !wasPreparing && !drainingBeforePrepared {
		*effects = append(*effects, DisposeResourceEffect{Token: token, ResourceID: resourceID})
		return
	}
	s.resourceID = resourceID
	if wasPreparing {
		s.phase = PhaseCapturing
	}
	*effects = append(*effects, OpenGateEffect{Token: token})
}

func (c *Core) sourceDrained(token SessionToken, effects *[]Effect) {
	s := c.state.session
	if s == nil || s.token != token || s.phase != PhaseDraining || s.resourceID == "" {
		return
	}
	if s.binding.policy == PolicyAfterDrain {
		c.releaseKeys(s.binding.keys, leaseOwner{kind: ownerVoice, session: token}, effects)
	}
	if s.binding.policy == PolicyToggle && s.receiverStopped {
		c.cancelSession(effects)
		return
	}
	if s.binding.policy == PolicyToggle {
		*effects = append(*effects, TargetTapEffect{keys: cloneKeys(s.binding.keys)})
	}
	*effects = append(*effects, CloseGateEffect{Token: token})
	*effects = append(*effects, DisposeResourceEffect{Token: token, ResourceID: s.resourceID})
	c.finishSession()
}

// cancelSession retires local ownership, not a target's queued transcript.
// Releasing a held shortcut may finish and submit in the target; an uncertain
// toggle must not be guessed. A target-specific discard needs its own verified
// adapter contract and cannot be inferred from this resource cleanup.
func (c *Core) cancelSession(effects *[]Effect) {
	s := c.state.session
	if s == nil {
		return
	}
	if s.binding.policy == PolicyToggle {
		for _, key := range s.binding.keys {
			c.state.uncertain[key] = struct{}{}
		}
	} else {
		c.releaseKeys(s.binding.keys, leaseOwner{kind: ownerVoice, session: s.token}, effects)
	}
	*effects = append(*effects, CloseGateEffect{Token: s.token}, StopSourceEffect{Token: s.token})
	if s.resourceID != "" {
		*effects = append(*effects, DisposeResourceEffect{Token: s.token, ResourceID: s.resourceID})
	}
	c.finishSession()
}

func (c *Core) finishSession() {
	c.state.session = nil
	if c.state.hasPending {
		c.state.adopted = c.state.pending.clone()
		c.state.pending = Binding{}
		c.state.hasPending = false
	}
}

func (c *Core) outputFailed(failureID uint64, uncertainToggleKeys []Key, effects *[]Effect) {
	if failureID <= c.state.lastOutputFailureID {
		return
	}
	c.state.lastOutputFailureID = failureID
	c.state.outputFailureID = failureID
	c.state.outputRecovered = false
	c.state.deferredVoice = nil
	for _, key := range uncertainToggleKeys {
		c.state.uncertain[key] = struct{}{}
	}
	c.cancelSession(effects)
	c.releaseOrdinary(effects)
	c.releaseOrphanLeases(effects)
}

func (c *Core) outputRecovered(failureID uint64) {
	if c.state.outputFailureID != failureID {
		return
	}
	c.state.outputRecovered = true
	c.finishOutputRecovery()
}

func (c *Core) finishOutputRecovery() {
	if c.state.outputFailureID == 0 || !c.state.outputRecovered || len(c.state.active) != 0 {
		return
	}
	c.state.outputFailureID = 0
	c.state.outputRecovered = false
}

func (c *Core) acquire(keys []Key, owner leaseOwner, effects *[]Effect) {
	for _, key := range keys {
		owners := c.state.leases[key]
		if owners == nil {
			owners = make(map[leaseOwner]struct{})
			c.state.leases[key] = owners
		}
		if len(owners) == 0 {
			*effects = append(*effects, KeyDownEffect{Key: key})
		}
		owners[owner] = struct{}{}
	}
}

func (c *Core) releaseKeys(keys []Key, owner leaseOwner, effects *[]Effect) {
	for i := len(keys) - 1; i >= 0; i-- {
		key := keys[i]
		owners := c.state.leases[key]
		if _, exists := owners[owner]; !exists {
			continue
		}
		delete(owners, owner)
		if len(owners) == 0 {
			delete(c.state.leases, key)
			*effects = append(*effects, KeyUpEffect{Key: key})
		}
	}
}

func (c *Core) releaseOrdinary(effects *[]Effect) {
	c.releaseOrdinaryForDevice(Device{}, effects)
}

func (c *Core) releaseOrdinaryForDevice(device Device, effects *[]Effect) {
	presses := make([]activePress, 0)
	for _, active := range c.state.active {
		if (active.kind == ownerOrdinary && active.owned) || active.kind == ownerAction {
			if device.id == "" || active.token.device == device {
				presses = append(presses, active)
			}
		}
	}
	sort.Slice(presses, func(i, j int) bool { return pressLess(presses[i].token, presses[j].token) })
	for _, active := range presses {
		if active.owned {
			kind := ownerOrdinary
			if active.kind == ownerAction {
				kind = ownerAction
			}
			c.releaseKeys(active.keys, leaseOwner{kind: kind, press: active.token}, effects)
		}
		if active.kind == ownerAction {
			c.interruptAction(active.token)
		}
		active.owned = false
		slot := buttonSlot{device: active.token.device, button: active.token.buttonID}
		c.state.active[slot] = active
	}
}

func (c *Core) releaseOrphanLeases(effects *[]Effect) {
	keys := make([]Key, 0, len(c.state.leases))
	for key := range c.state.leases {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, key := range keys {
		delete(c.state.leases, key)
		*effects = append(*effects, KeyUpEffect{Key: key})
	}
}

func (c *Core) anyLeased(keys []Key) bool {
	for _, key := range keys {
		if len(c.state.leases[key]) > 0 {
			return true
		}
	}
	return false
}

func (c *Core) hasUncertain(keys []Key) bool {
	for _, key := range keys {
		if _, exists := c.state.uncertain[key]; exists {
			return true
		}
	}
	return false
}

func (c *Core) hasActionLease() bool {
	for _, owners := range c.state.leases {
		for owner := range owners {
			if owner.kind == ownerAction {
				return true
			}
		}
	}
	return false
}

func (c *Core) matchesCurrentDevice(press PressToken) bool {
	connection, exists := c.state.devices[press.device.id]
	return exists && connection.online && connection.device == press.device
}

func intersects(left, right []Key) bool {
	// Chords used for routing are normally tiny; avoid map setup on that hot
	// path while keeping linear behavior for unusually large caller sequences.
	if len(left) > 0 && len(right) > 64/len(left) {
		set := make(map[Key]struct{}, len(left))
		for _, key := range left {
			set[key] = struct{}{}
		}
		for _, key := range right {
			if _, exists := set[key]; exists {
				return true
			}
		}
		return false
	}
	for _, a := range left {
		for _, b := range right {
			if a == b {
				return true
			}
		}
	}
	return false
}

type SessionSnapshot struct {
	Locked, ReceiverStopped bool
	Token                   SessionToken
	Press                   PressToken
	Binding                 Binding
	Phase                   Phase
}

// Snapshot contains copies only. No slice or map aliases mutable core state.
type Snapshot struct {
	HasDevice      bool
	DeviceID       string
	Generation     uint64
	Connected      bool
	LastPressID    uint64
	RouteKnown     bool
	RouteAvailable bool
	ScopeKnown     bool
	ScopeAvailable bool
	// Configured reports whether an adopted voice binding exists. It does not
	// describe mappings for ordinary physical buttons.
	Configured bool
	// OutputFailureID is nonzero while system key output is faulted or waiting
	// for the sink to confirm cleanup and all physical presses to end.
	OutputFailureID      uint64
	Adopted              Binding
	HasPending           bool
	Pending              Binding
	HasSession           bool
	Session              SessionSnapshot
	HasDeferredVoice     bool
	DeferredVoice        PressToken
	DeferredVoiceReady   bool
	DeferredVoiceBinding Binding
	LastAction           *ActionSnapshot
	// PressedButtons lists every physical press still active, regardless of
	// whether it owns a voice session or an ordinary key lease.
	PressedButtons []PressToken
	HeldKeys       []Key
	RecoveryKeys   []Key
}

func (c *Core) Snapshot() Snapshot {
	return c.snapshot("", false)
}

// SnapshotForDevice reports the device-specific connection and button state
// together with shared Core state such as the active session and key leases.
func (c *Core) SnapshotForDevice(id string) Snapshot {
	return c.snapshot(id, true)
}

func (c *Core) snapshot(deviceID string, scoped bool) Snapshot {
	if c == nil {
		return Snapshot{}
	}
	s := Snapshot{
		RouteKnown:      c.state.routeKnown,
		RouteAvailable:  c.state.routeAvailable,
		ScopeKnown:      c.state.scopeKnown,
		ScopeAvailable:  c.state.scopeAvailable,
		Configured:      c.state.configured,
		OutputFailureID: c.state.outputFailureID,
		Adopted:         c.state.adopted.clone(),
		HasPending:      c.state.hasPending,
		HasSession:      c.state.session != nil,
	}
	if !scoped {
		deviceID = c.snapshotDeviceID()
	}
	if connection, exists := c.state.devices[deviceID]; exists {
		s.HasDevice = true
		s.DeviceID = connection.device.id
		s.Generation = connection.device.generation
		s.Connected = connection.online
		s.LastPressID = connection.lastPressID
	}
	if c.state.hasPending {
		s.Pending = c.state.pending.clone()
	}
	if current := c.state.session; current != nil {
		s.Session = SessionSnapshot{
			Token: current.token, Locked: !current.stopOnRelease, ReceiverStopped: current.receiverStopped,
			Press:   current.press,
			Binding: current.binding.clone(),
			Phase:   current.phase,
		}
	}
	if pending := c.state.deferredVoice; pending != nil {
		s.HasDeferredVoice = true
		s.DeferredVoice = pending.press
		s.DeferredVoiceReady = pending.ready
		s.DeferredVoiceBinding = pending.binding.clone()
	}
	if last := c.state.lastAction; last != nil {
		action := last.clone()
		s.LastAction = &action
	}
	for _, active := range c.state.active {
		if scoped && active.token.device.id != deviceID {
			continue
		}
		s.PressedButtons = append(s.PressedButtons, active.token)
	}
	for key := range c.state.leases {
		s.HeldKeys = append(s.HeldKeys, key)
	}
	for key := range c.state.uncertain {
		s.RecoveryKeys = append(s.RecoveryKeys, key)
	}
	sort.Slice(s.HeldKeys, func(i, j int) bool { return s.HeldKeys[i] < s.HeldKeys[j] })
	sort.Slice(s.RecoveryKeys, func(i, j int) bool { return s.RecoveryKeys[i] < s.RecoveryKeys[j] })
	sort.Slice(s.PressedButtons, func(i, j int) bool { return pressLess(s.PressedButtons[i], s.PressedButtons[j]) })
	return s
}

func (c *Core) snapshotDeviceID() string {
	selected := ""
	selectedOnline := false
	for id, connection := range c.state.devices {
		if selected == "" || (connection.online && !selectedOnline) ||
			(connection.online == selectedOnline && id < selected) {
			selected, selectedOnline = id, connection.online
		}
	}
	return selected
}

// ConnectedDevices returns a stable, ID-sorted copy of online device
// generations. It is suitable for global lifecycle cleanup without exposing
// the mutable connection map.
func (c *Core) ConnectedDevices() []Device {
	if c == nil || len(c.state.devices) == 0 {
		return nil
	}
	ids := make([]string, 0, len(c.state.devices))
	for id, connection := range c.state.devices {
		if connection.online {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	devices := make([]Device, 0, len(ids))
	for _, id := range ids {
		devices = append(devices, c.state.devices[id].device)
	}
	return devices
}
