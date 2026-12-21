//go:build darwin

// [INPUT] Native keyboard and pointer edges, shortcut recording and secure input state.
// [OUTPUT] Selective trigger suppression and ordered gesture events.
// [POS] Run-loop thread owns edge pairing and tap recovery.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	cgEventLeftMouseUp   uint32 = 2
	cgEventRightMouseUp  uint32 = 4
	cgEventOtherMouseUp  uint32 = 26
	cgEventScrollWheel   uint32 = 22
	keyboardEventKeycode uint32 = 9
	keyboardEventRepeat  uint32 = 8
	eventSourceUserData  uint32 = 42
	eventMarker          int64  = 0x4d694d61634b6579

	cgEventLeftMouseDown      uint32 = 1
	cgEventRightMouseDown     uint32 = 3
	cgEventKeyDown            uint32 = 10
	cgEventKeyUp              uint32 = 11
	cgEventFlagsChanged       uint32 = 12
	cgEventOtherMouseDown     uint32 = 25
	cgEventTapDisabledTimeout uint32 = 0xfffffffe
	cgEventTapDisabledUser    uint32 = 0xffffffff

	cgEventTapSession    int32  = 1
	cgEventTapHeadInsert int32  = 0
	cgEventTapDefault    uint32 = 0

	flagShift   uint64 = 1 << 17
	flagControl uint64 = 1 << 18
	flagOption  uint64 = 1 << 19
	flagCommand uint64 = 1 << 20
	flagFn      uint64 = 1 << 23

	deviceLeftControl  uint64 = 0x0001
	deviceLeftShift    uint64 = 0x0002
	deviceRightShift   uint64 = 0x0004
	deviceLeftCommand  uint64 = 0x0008
	deviceRightCommand uint64 = 0x0010
	deviceLeftOption   uint64 = 0x0020
	deviceRightOption  uint64 = 0x0040
	deviceRightControl uint64 = 0x2000
)

type listenerAPI struct {
	tapCreate    func(int32, int32, uint32, uint64, uintptr, uintptr) uintptr
	tapEnable    func(uintptr, bool)
	eventInteger func(uintptr, uint32) int64
	eventFlags   func(uintptr) uint64
	preflight    func() bool
	timestamp    func(uintptr) uint64
	uptime       func(int32) uint64
	copyNative   func(*uintptr, uintptr, uintptr)
	callback     uintptr

	runLoopGetCurrent func() uintptr
	runLoopRun        func(uintptr, float64, bool) int32
	runLoopStop       func(uintptr)
	invalidate        func(uintptr)
	runLoopAddSource  func(uintptr, uintptr, uintptr)
	runLoopRemove     func(uintptr, uintptr, uintptr)
	portRunLoopSource func(uintptr, uintptr, int64) uintptr
	cfRelease         func(uintptr)
	defaultMode       uintptr
	isSecureInput     func() bool
}

var defaultListenerAPI = struct {
	sync.Once
	api *listenerAPI
	err error
}{}

func loadListenerAPI() (*listenerAPI, error) {
	defaultListenerAPI.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			defaultListenerAPI.err = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			defaultListenerAPI.err = err
			return
		}
		api := &listenerAPI{}
		for _, binding := range []struct {
			library uintptr
			dst     any
			name    string
		}{
			{cg, &api.tapCreate, "CGEventTapCreate"},
			{cg, &api.tapEnable, "CGEventTapEnable"},
			{cg, &api.eventInteger, "CGEventGetIntegerValueField"},
			{cg, &api.eventFlags, "CGEventGetFlags"},
			{cg, &api.preflight, "CGPreflightListenEventAccess"},
			{cg, &api.timestamp, "CGEventGetTimestamp"},
			{purego.RTLD_DEFAULT, &api.uptime, "clock_gettime_nsec_np"},
			{purego.RTLD_DEFAULT, &api.copyNative, "memcpy"},
			{cf, &api.runLoopGetCurrent, "CFRunLoopGetCurrent"},
			{cf, &api.runLoopRun, "CFRunLoopRunInMode"},
			{cf, &api.runLoopStop, "CFRunLoopStop"},
			{cf, &api.invalidate, "CFMachPortInvalidate"},
			{cf, &api.runLoopAddSource, "CFRunLoopAddSource"},
			{cf, &api.runLoopRemove, "CFRunLoopRemoveSource"},
			{cf, &api.portRunLoopSource, "CFMachPortCreateRunLoopSource"},
			{cf, &api.cfRelease, "CFRelease"},
		} {
			address, err := purego.Dlsym(binding.library, binding.name)
			if err != nil || address == 0 {
				defaultListenerAPI.err = fmt.Errorf("keyboard: resolve native symbol %s: %w", binding.name, err)
				return
			}
			purego.RegisterFunc(binding.dst, address)
		}
		modes, err := purego.Dlsym(cf, "kCFRunLoopDefaultMode")
		if err != nil || modes == 0 {
			defaultListenerAPI.err = fmt.Errorf("keyboard: resolve default run-loop mode: %w", err)
			return
		}
		api.copyNative(&api.defaultMode, modes, unsafe.Sizeof(api.defaultMode))
		if api.defaultMode == 0 {
			defaultListenerAPI.err = errors.New("keyboard: default run-loop mode is unavailable")
			return
		}
		if hitoolbox, openErr := purego.Dlopen("/System/Library/Frameworks/Carbon.framework/Frameworks/HIToolbox.framework/HIToolbox", purego.RTLD_NOW|purego.RTLD_LOCAL); openErr == nil {
			if address, symbolErr := purego.Dlsym(hitoolbox, "IsSecureEventInputEnabled"); symbolErr == nil {
				purego.RegisterFunc(&api.isSecureInput, address)
			}
		}
		if api.isSecureInput == nil {
			defaultListenerAPI.err = errors.New("keyboard: secure input state unavailable")
			return
		}
		// Register one process-lifetime trampoline. No callback retains a closed host.
		api.callback = purego.NewCallback(func(_ uintptr, eventType uint32, event uintptr, _ uintptr) uintptr {
			if d := currentTap.Load(); d != nil {
				return d.nativeCallback(eventType, event)
			}
			return event
		})
		defaultListenerAPI.api = api
	})
	return defaultListenerAPI.api, defaultListenerAPI.err
}

var currentTap atomic.Pointer[darwinListener]

type darwinListener struct {
	listener         Listener
	paused           bool
	api              *listenerAPI
	state            *listenerState
	dispatcher       *eventDispatcher
	tap              uintptr
	secureSuppressed bool
	stopping         atomic.Bool
	done             chan struct{}
	mu               sync.Mutex // protects the run loop only while Close interrupts a wait
	runLoop          uintptr
}

// ListenWithFeedback starts a selective session tap. emit runs serially on a dedicated
// background goroutine, not on the native tap thread or the MyGo main thread.
// Hosts that require main-thread delivery should enqueue from emit.
func ListenWithFeedback(trigger string, emit func(Event), feedback func(), paused bool) (*Listener, error) {
	if !ValidTrigger(trigger) {
		return nil, ErrInvalidTrigger
	}
	if emit == nil {
		return nil, errors.New("keyboard: nil event callback")
	}
	plan, ok := nativeTrigger(trigger)
	if !ok {
		return nil, ErrUnsupportedTrigger
	}
	api, err := loadListenerAPI()
	if err != nil {
		return nil, err
	}
	if !api.preflight() {
		return nil, errors.New("keyboard: input monitoring unavailable")
	}
	d := &darwinListener{api: api, done: make(chan struct{}), dispatcher: newEventDispatcher(emit, feedback)}
	d.state = newListenerState(plan, d.dispatcher)
	d.listener.closeFn = d.close
	d.listener.snapshot = &d.dispatcher.snapshot
	d.listener.SetPaused(paused)
	if !currentTap.CompareAndSwap(nil, d) {
		d.dispatcher.Close()
		return nil, errors.New("keyboard: listener already active")
	}
	ready := make(chan error, 1)
	go d.runTap(ready)
	if err := <-ready; err != nil {
		d.close()
		return nil, err
	}
	return &d.listener, nil
}

func (d *darwinListener) runTap(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(d.done)
	api := d.api
	var mask uint64
	for _, kind := range []uint32{cgEventLeftMouseUp, cgEventRightMouseUp, cgEventOtherMouseUp, cgEventScrollWheel, cgEventLeftMouseDown, cgEventRightMouseDown, cgEventOtherMouseDown, cgEventKeyDown, cgEventKeyUp, cgEventFlagsChanged} {
		mask |= 1 << kind
	}
	d.tap = api.tapCreate(cgEventTapSession, cgEventTapHeadInsert, cgEventTapDefault, mask, api.callback, 0)
	if d.tap == 0 {
		ready <- errors.New("keyboard: active event tap unavailable")
		return
	}
	defer api.cfRelease(d.tap)
	defer api.invalidate(d.tap)
	loop := api.runLoopGetCurrent()
	src := api.portRunLoopSource(0, d.tap, 0)
	if src == 0 {
		ready <- errors.New("keyboard: missing tap source")
		return
	}
	defer api.cfRelease(src)
	api.runLoopAddSource(loop, src, api.defaultMode)
	defer api.runLoopRemove(loop, src, api.defaultMode)
	d.mu.Lock()
	d.runLoop = loop
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.runLoop = 0; d.mu.Unlock() }()
	d.secureSuppressed = api.isSecureInput()
	api.tapEnable(d.tap, !d.secureSuppressed)
	ready <- nil
	// Secure input can hide the matching Up entirely. Check on the same thread
	// as the callback, including while there is no keyboard traffic.
	for !d.stopping.Load() {
		if api.runLoopRun(api.defaultMode, 0.1, false) == 1 {
			d.state.reset()
			d.dispatcher.push(Event{Kind: Reset, At: time.Now()})
			break
		}
		if !d.stopping.Load() {
			d.checkSecureInput()
			d.checkRecording()
		}
	}
}

func (d *darwinListener) close() error {
	d.stopping.Store(true)
	d.dispatcher.Close()
	d.mu.Lock()
	if d.runLoop != 0 {
		d.api.runLoopStop(d.runLoop)
	}
	d.mu.Unlock()
	<-d.done
	currentTap.CompareAndSwap(d, nil)
	return nil
}

func (d *darwinListener) checkRecording() bool {
	if paused := d.listener.recording.Load(); paused != d.paused {
		d.paused = paused
		paired := d.state.suppressed
		d.state.reset()
		d.state.suppressed = paired
		d.dispatcher.push(Event{Kind: Reset, At: time.Now()})
	}
	return d.paused
}

func (d *darwinListener) checkSecureInput() {
	if secure := d.api.isSecureInput(); secure != d.secureSuppressed {
		d.secureSuppressed = secure
		d.state.reset()
		d.dispatcher.push(Event{Kind: Reset, At: time.Now()})
		d.api.tapEnable(d.tap, !secure)
	}
}

func (d *darwinListener) nativeCallback(eventType uint32, event uintptr) uintptr {
	if d.stopping.Load() {
		return event
	}
	if eventType == cgEventTapDisabledTimeout || eventType == cgEventTapDisabledUser {
		d.state.reset()
		d.dispatcher.push(Event{Kind: Reset, At: time.Now()})
		d.secureSuppressed = d.api.isSecureInput()
		d.api.tapEnable(d.tap, !d.secureSuppressed)
		return event
	}
	if event == 0 || d.api.eventInteger(event, eventSourceUserData) == eventMarker || d.api.eventInteger(event, 41) == int64(os.Getpid()) {
		return event
	}
	d.checkSecureInput()
	if d.secureSuppressed {
		return event
	}
	if d.checkRecording() {
		if d.state.suppressed && uint16(d.api.eventInteger(event, keyboardEventKeycode)) == d.state.suppressedCode {
			switch eventType {
			case cgEventKeyDown:
				return 0
			case cgEventFlagsChanged, cgEventKeyUp:
				d.state.suppressed = false
				return 0
			}
		}
		return event
	}
	// CG timestamps and CLOCK_UPTIME_RAW both count nanoseconds excluding sleep.
	at := time.Now()
	if stamp, now := d.api.timestamp(event), d.api.uptime(8); stamp != 0 && stamp <= now {
		at = at.Add(-time.Duration(now - stamp))
	}
	if d.state.process(nativeObservation{
		kind: eventType, at: at, flags: d.api.eventFlags(event),
		code:   uint16(d.api.eventInteger(event, keyboardEventKeycode)),
		repeat: d.api.eventInteger(event, keyboardEventRepeat) != 0,
	}) {
		return 0
	}
	return event
}

type triggerPlan struct {
	members   [][]uint16 // Each member matches one physical side or either side.
	codeToken map[uint16]bool
}

var modifierCodes = map[string][]uint16{
	"alt": {58, 61}, "left_alt": {58}, "right_alt": {61},
	"ctrl": {59, 62}, "left_ctrl": {59}, "right_ctrl": {62},
	"shift": {56, 60}, "left_shift": {56}, "right_shift": {60},
	"meta": {55, 54}, "left_meta": {55}, "right_meta": {54}, "fn": {63},
}

func nativeTrigger(trigger string) (triggerPlan, bool) {
	parts, ok := parseTrigger(trigger)
	if !ok {
		return triggerPlan{}, false
	}
	plan := triggerPlan{codeToken: make(map[uint16]bool)}
	for _, token := range parts {
		codes := modifierCodes[token]
		if code, ok := macKeyCodes[token]; ok {
			codes = []uint16{code}
		}
		if len(codes) == 0 || token == "escape" {
			return triggerPlan{}, false
		}
		plan.members = append(plan.members, codes)
		for _, code := range codes {
			plan.codeToken[code] = true
		}
	}
	return plan, true
}

var macKeyCodes = map[string]uint16{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9,
	"b": 11, "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17,
	"1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25,
	"7": 26, "-": 27, "8": 28, "0": 29, "]": 30, "o": 31, "u": 32, "[": 33,
	"i": 34, "p": 35, "enter": 36, "l": 37, "j": 38, "'": 39, "k": 40, ";": 41,
	"\\": 42, ",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "tab": 48, "space": 49,
	"`": 50, "backspace": 51, "escape": 53,
	"keypad_decimal": 65, "keypad_multiply": 67, "keypad_add": 69, "keypad_enter": 76,
	"keypad_divide": 75, "keypad_subtract": 78,
	"keypad_0": 82, "keypad_1": 83, "keypad_2": 84, "keypad_3": 85, "keypad_4": 86,
	"keypad_5": 87, "keypad_6": 88, "keypad_7": 89, "keypad_8": 91, "keypad_9": 92,
	"f5": 96, "f6": 97, "f7": 98, "f3": 99, "f8": 100, "f9": 101, "f11": 103,
	"f13": 105, "f14": 107, "f10": 109, "f12": 111, "f15": 113,
	"home": 115, "page_up": 116, "delete": 117, "f4": 118, "end": 119, "f2": 120,
	"page_down": 121, "f1": 122, "left": 123, "right": 124, "down": 125, "up": 126,
	"f16": 106, "f17": 64, "f18": 79, "f19": 80, "f20": 90,
}

type nativeObservation struct {
	kind   uint32
	code   uint16
	flags  uint64
	repeat bool
	at     time.Time
}

var sideMasks = map[uint16]uint64{
	54: deviceRightCommand, 55: deviceLeftCommand, 56: deviceLeftShift, 60: deviceRightShift,
	58: deviceLeftOption, 61: deviceRightOption, 59: deviceLeftControl, 62: deviceRightControl,
}

type listenerState struct {
	plan            triggerPlan
	dispatcher      *eventDispatcher
	pressed         map[uint16]bool
	mice            map[uint32]bool
	active, blocked bool
	suppressed      bool
	suppressedCode  uint16
}

func newListenerState(plan triggerPlan, dispatcher *eventDispatcher) *listenerState {
	return &listenerState{plan: plan, dispatcher: dispatcher, pressed: make(map[uint16]bool), mice: make(map[uint32]bool)}
}

func (s *listenerState) reset() {
	clear(s.pressed)
	s.dispatcher.publish(0)
	clear(s.mice)
	s.active, s.blocked, s.suppressed = false, false, false
}

func (s *listenerState) publishMembers() {
	var mask uint32
	for i, member := range s.plan.members {
		for _, code := range member {
			if s.pressed[code] {
				mask |= 1 << i
			}
		}
	}
	s.dispatcher.publish(mask)
}

func (s *listenerState) pollute(kind Kind, at time.Time) {
	s.active = false
	s.blocked = len(s.pressed)+len(s.mice) > 0
	s.dispatcher.push(Event{Kind: kind, At: at})
}

// The main key can outlive the gesture when a modifier is released first.
// A repeat never makes a fresh decision, even after cancellation.
func (s *listenerState) process(event nativeObservation) bool {
	paired := s.suppressed && s.suppressedCode == event.code
	if paired && event.kind == cgEventKeyDown && sideMasks[event.code] == 0 && event.code != 63 {
		return true
	}
	wasActive := s.active
	s.observe(event)
	if paired && !s.pressed[event.code] && (event.kind == cgEventKeyUp || event.kind == cgEventFlagsChanged) {
		s.suppressed = false
		return event.kind == cgEventKeyUp || event.flags&(flagShift|flagControl|flagOption|flagCommand|flagFn) == 0
	}
	if !wasActive && s.active && (event.kind == cgEventKeyDown || len(s.plan.members) == 1) {
		s.suppressed, s.suppressedCode = true, event.code
		return true
	}
	return false
}

func (s *listenerState) observe(event nativeObservation) {
	code, at := event.code, event.at
	var down bool
	switch event.kind {
	case cgEventLeftMouseDown, cgEventRightMouseDown, cgEventOtherMouseDown:
		s.mice[event.kind] = true
		s.pollute(Other, at)
		return
	case cgEventLeftMouseUp, cgEventRightMouseUp, cgEventOtherMouseUp:
		delete(s.mice, event.kind-1)
		if len(s.pressed)+len(s.mice) == 0 {
			s.blocked = false
		}
		return
	case cgEventScrollWheel:
		s.pollute(Other, at)
		return
	case cgEventFlagsChanged:
		if code == 179 {
			return
		}
		if code == 63 {
			down = event.flags&flagFn != 0
		} else if mask, known := sideMasks[code]; known {
			down = event.flags&mask != 0
		} else {
			s.pollute(Other, at)
			return
		}
		// If an unobserved partner was already held, do not infer a clean chord.
		for other, mask := range sideMasks {
			if other != code && event.flags&mask != 0 && !s.pressed[other] {
				s.pressed[other] = true
				s.pollute(Other, at)
			}
		}
	case cgEventKeyDown, cgEventKeyUp:
		// SecondaryFn on a navigation or function key is not a physical Fn edge.
		if code == 179 || code == 63 || sideMasks[code] != 0 {
			return
		}
		down = event.kind == cgEventKeyDown
		if down && event.repeat {
			if !s.active && isTypingKeyCode(code) {
				s.pollute(Typing, at)
			}
			return
		}
	default:
		return
	}
	if down == s.pressed[code] {
		return
	}
	if s.plan.codeToken[code] {
		defer s.publishMembers()
	}
	if !down {
		delete(s.pressed, code)
		if s.active && s.plan.codeToken[code] {
			s.active = false
			s.blocked = true
			s.dispatcher.push(Event{Kind: Up, At: at})
		}
		if len(s.pressed)+len(s.mice) == 0 {
			s.blocked = false
		}
		return
	}
	s.pressed[code] = true
	// A chord ends in its main key. An ordinary keystroke before the
	// modifiers still belongs to the typing stream.
	incomplete := event.kind == cgEventKeyDown && len(s.pressed) < len(s.plan.members)
	if !s.plan.codeToken[code] || incomplete {
		kind := Other
		if code == 53 {
			kind = Escape
		} else if isTypingKeyCode(code) {
			kind = Typing
		}
		s.pollute(kind, at)
		return
	}
	if s.blocked {
		return
	}
	// Never accept an extra modifier, even on the first event after a reset.
	if event.kind == cgEventFlagsChanged && event.flags&flagFn != 0 && !s.pressed[63] {
		s.pollute(Other, at)
		return
	}
	if event.kind == cgEventKeyDown {
		for other, mask := range sideMasks {
			if event.flags&mask != 0 && !s.pressed[other] {
				s.pollute(Other, at)
				return
			}
		}
	}
	if event.flags&(flagShift|flagControl|flagOption|flagCommand) != 0 {
		for flag, pair := range map[uint64][2]uint16{flagOption: {58, 61}, flagCommand: {54, 55}, flagShift: {56, 60}, flagControl: {59, 62}} {
			if event.flags&flag != 0 && !s.pressed[pair[0]] && !s.pressed[pair[1]] {
				s.pollute(Other, at)
				return
			}
		}
	}
	for _, member := range s.plan.members {
		matches := 0
		for _, candidate := range member {
			if s.pressed[candidate] {
				matches++
			}
		}
		if matches > 1 {
			s.pollute(Other, at)
			return
		}
		if matches == 0 {
			return
		}
	}
	if !s.active {
		s.active = true
		s.dispatcher.push(Event{Kind: Down, At: at})
	}
}

func isTypingKeyCode(code uint16) bool {
	if code <= 50 {
		return code != 48 // Tab is navigation, not ordinary text entry.
	}
	switch code {
	case 65, 67, 69, 75, 76, 78, 81, 82, 83, 84, 85, 86, 87, 88, 89, 91, 92:
		return true
	default:
		return false
	}
}

// Overlaps checks identical chords and a modifier-only trigger which
// can fire before the other chord is complete. It never installs a tap.
func Overlaps(trigger string, codes []uint16, flags uint64) bool {
	return len(codes) != 0 && overlaps(trigger, codes, flags)
}

func overlaps(trigger string, codes []uint16, flags uint64) bool {
	plan, ok := nativeTrigger(trigger)
	if !ok {
		return false
	}
	held := map[uint16]bool{}
	var main *uint16
	for _, code := range codes {
		if held[code] {
			return false
		}
		held[code] = true
		if sideMasks[code] == 0 && code != 63 {
			if main != nil || !knownMainCode(code) {
				return false
			}
			main = &code
		}
	}
	var saved [][]uint16
	for _, family := range []struct {
		name string
		mask uint64
	}{{"shift", flagShift}, {"ctrl", flagControl}, {"meta", flagCommand}, {"alt", flagOption}, {"fn", flagFn}} {
		sides := modifierCodes[family.name]
		explicit := false
		for _, code := range sides {
			if flags&sideMasks[code] != 0 {
				if flags&family.mask == 0 {
					return false
				}
				flags &^= sideMasks[code]
				held[code] = true
			}
			if held[code] {
				explicit = true
				saved = append(saved, []uint16{code})
			}
		}
		if !explicit && flags&family.mask != 0 {
			saved = append(saved, sides)
		}
		flags &^= family.mask
	}
	if flags != 0 {
		return false
	}
	if main != nil {
		saved = append(saved, []uint16{*main})
	}
	a, b := plan.members, saved
	if len(a) > len(b) {
		a, b = b, a
	}
	for _, member := range a {
		if len(a) != len(b) {
			if sideMasks[member[0]] == 0 && member[0] != 63 {
				return false
			}
		}
		found := false
		for i, other := range b {
			if slices.ContainsFunc(member, func(c uint16) bool { return slices.Contains(other, c) }) {
				b[i] = nil
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
func knownMainCode(code uint16) bool {
	for _, c := range macKeyCodes {
		if c == code {
			return true
		}
	}
	return false
}

// NamedOverlap accepts canonical shortcuts from verified named-key readers.
func NamedOverlap(trigger, shortcut string) bool {
	var codes []uint16
	var flags uint64
	for _, part := range strings.Split(shortcut, "+") {
		switch part {
		case "LeftOption":
			codes = append(codes, 58)
		case "LeftCommand":
			codes = append(codes, 55)
		case "LeftShift":
			codes = append(codes, 56)
		case "RightShift":
			codes = append(codes, 60)
		case "LeftControl":
			codes = append(codes, 59)
		case "RightControl":
			codes = append(codes, 62)
		case "RightOption":
			codes = append(codes, 61)
		case "RightCommand":
			codes = append(codes, 54)
		case "Fn":
			codes = append(codes, 63)
		case "Option":
			flags |= flagOption
		case "Command":
			flags |= flagCommand
		case "Control":
			flags |= flagControl
		case "Shift":
			flags |= flagShift
		default:
			if part == "Return" {
				part = "enter"
			}
			code, ok := macKeyCodes[strings.ToLower(part)]
			if !ok {
				return false
			}
			codes = append(codes, code)
		}
	}
	return overlaps(trigger, codes, flags)
}
