//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"mimac.local/mimac/internal/testutil"
)

type markedMockObject struct {
	kind       string
	text       string
	units      []uint16
	key        string
	pid        int32
	rangeValue nativeRange
	boolean    uint8
}

type markedMockAX struct {
	nextID         uintptr
	objects        map[uintptr]markedMockObject
	refs           map[uintptr]int
	doubleReleases []uintptr

	pid                  int32
	focusedKey           string
	secureSubrole        bool
	secureEventInput     bool
	editableKnown        bool
	editable             bool
	role                 string
	selectedTextSettable bool
	valueSettable        bool
	settableReads        []string
	focusMu              sync.RWMutex
	contentUnits         []uint16
	markedRanges         []nativeRange
	selectedRange        nativeRange
	attributeErrors      map[string]int32
	markedRangeIndex     int
	parameterQueries     []nativeRange
	parameterizedNames   []string
	attributeReads       []string

	api *nativeAPI
}

func newMarkedMockAX(content string, ranges ...nativeRange) *markedMockAX {
	contentUnits := utf16.Encode([]rune(content))
	m := &markedMockAX{
		objects:         make(map[uintptr]markedMockObject),
		refs:            make(map[uintptr]int),
		pid:             int32(len(contentUnits) + 1), // synthetic identity; no process is queried
		focusedKey:      "original-editor",
		contentUnits:    contentUnits,
		markedRanges:    append([]nativeRange(nil), ranges...),
		attributeErrors: make(map[string]int32),
	}
	if len(ranges) > 0 {
		m.selectedRange = nativeRange{location: ranges[0].location + ranges[0].length}
	}
	m.api = &nativeAPI{
		createApplication: func(pid int32) uintptr {
			return m.alloc(markedMockObject{kind: "application", pid: pid})
		},
		copyAttributeValue:  m.copyAttributeValue,
		setMessagingTimeout: func(uintptr, float32) int32 { return axErrorSuccess },
		isAttributeSettable: func(element, attribute uintptr, settable *uint8) int32 {
			name := m.objects[attribute].text
			m.settableReads = append(m.settableReads, name)
			if settable == nil || m.objects[element].kind != "element" {
				return axErrorNoValue
			}
			switch name {
			case "AXSelectedText":
				if m.selectedTextSettable {
					*settable = 1
				}
				return axErrorSuccess
			case "AXValue":
				if m.valueSettable {
					*settable = 1
				}
				return axErrorSuccess
			default:
				return axErrorAttrUnsupported
			}
		},
		getPID: func(element uintptr, pid *int32) int32 {
			object, ok := m.objects[element]
			if !ok || pid == nil {
				return axErrorNoValue
			}
			*pid = object.pid
			return axErrorSuccess
		},
		cfStringCreateCString: func(_ uintptr, value *byte, _ uint32) uintptr {
			return m.alloc(markedMockObject{kind: "string", text: readMarkedMockCString(value)})
		},
		cfStringCreateBytes: func(_ uintptr, value *byte, length int64, _ uint32, _ uint8) uintptr {
			if value == nil || length < 0 {
				return 0
			}
			text := string(unsafe.Slice(value, int(length)))
			return m.alloc(markedMockObject{kind: "string", text: text, units: utf16.Encode([]rune(text))})
		},
		cfStringGetTypeID: func() uintptr { return 12 },
		cfStringGetLength: func(value uintptr) int64 {
			object, ok := m.objects[value]
			if !ok || object.kind != "string" {
				return -1
			}
			return int64(len(m.stringUnits(object)))
		},
		cfStringGetCharacters: func(value uintptr, r nativeRange, buffer *uint16) {
			object, ok := m.objects[value]
			if !ok || object.kind != "string" || buffer == nil || r.location < 0 || r.length < 0 {
				return
			}
			units := m.stringUnits(object)
			start, end := int(r.location), int(r.location+r.length)
			if end > len(units) {
				return
			}
			copy(unsafe.Slice(buffer, int(r.length)), units[start:end])
		},
		cfEqual: func(a, b uintptr) uint8 {
			left, leftOK := m.objects[a]
			right, rightOK := m.objects[b]
			if !leftOK || !rightOK || left.kind != right.kind {
				return 0
			}
			switch left.kind {
			case "element":
				if left.pid == right.pid && left.key == right.key {
					return 1
				}
			case "string":
				if left.text == right.text {
					return 1
				}
			}
			return 0
		},
		cfRelease: m.release,
		cfGetTypeID: func(value uintptr) uintptr {
			object, ok := m.objects[value]
			if !ok {
				return 0
			}
			switch object.kind {
			case "string":
				return 12
			case "axvalue":
				return 13
			case "boolean":
				return 15
			default:
				return 14
			}
		},
		cfBooleanGetTypeID: func() uintptr { return 15 },
		cfBooleanGetValue: func(value uintptr) uint8 {
			object, ok := m.objects[value]
			if !ok || object.kind != "boolean" {
				return 0
			}
			return object.boolean
		},
		axValueGetTypeID: func() uintptr { return 13 },
		axValueGetType: func(value uintptr) uint32 {
			if object, ok := m.objects[value]; ok && object.kind == "axvalue" {
				return axValueCFRange
			}
			return 0
		},
		axValueGetValue: func(value uintptr, valueType uint32, output unsafe.Pointer) uint8 {
			object, ok := m.objects[value]
			if !ok || object.kind != "axvalue" || valueType != axValueCFRange || output == nil {
				return 0
			}
			*(*nativeRange)(output) = object.rangeValue
			return 1
		},
		axValueCreate: func(valueType uint32, input unsafe.Pointer) uintptr {
			if valueType != axValueCFRange || input == nil {
				return 0
			}
			r := *(*nativeRange)(input)
			return m.alloc(markedMockObject{kind: "axvalue", rangeValue: r})
		},
		copyParameterizedValue: m.copyParameterizedValue,
		isSecureEventInputOn: func() uint8 {
			if m.secureEventInput {
				return 1
			}
			return 0
		},
	}
	return m
}

func readMarkedMockCString(value *byte) string {
	if value == nil {
		return ""
	}
	var result []byte
	for offset := uintptr(0); offset < 4096; offset++ {
		b := *(*byte)(unsafe.Add(unsafe.Pointer(value), offset))
		if b == 0 {
			break
		}
		result = append(result, b)
	}
	return string(result)
}

func (m *markedMockAX) alloc(object markedMockObject) uintptr {
	m.nextID++
	id := m.nextID
	m.objects[id] = object
	m.refs[id]++
	return id
}

func (m *markedMockAX) setFocusedKey(key string) {
	m.focusMu.Lock()
	m.focusedKey = key
	m.focusMu.Unlock()
}

func (m *markedMockAX) stringUnits(object markedMockObject) []uint16 {
	if object.units != nil {
		return object.units
	}
	return utf16.Encode([]rune(object.text))
}

func (m *markedMockAX) release(value uintptr) {
	if value == 0 {
		return
	}
	if m.refs[value] <= 0 {
		m.doubleReleases = append(m.doubleReleases, value)
		return
	}
	m.refs[value]--
}

func (m *markedMockAX) copyAttributeValue(element, attribute uintptr, output *uintptr) int32 {
	if output == nil {
		return axErrorNoValue
	}
	name := m.objects[attribute].text
	m.attributeReads = append(m.attributeReads, name)
	owner := m.objects[element]
	if code, ok := m.attributeErrors[name]; ok {
		return code
	}
	switch {
	case owner.kind == "application" && name == "AXFocusedUIElement":
		m.focusMu.RLock()
		key := m.focusedKey
		m.focusMu.RUnlock()
		*output = m.alloc(markedMockObject{kind: "element", pid: owner.pid, key: key})
		return axErrorSuccess
	case owner.kind == "element" && name == "AXSubrole" && m.secureSubrole:
		*output = m.alloc(markedMockObject{kind: "string", text: "AXSecureTextField"})
		return axErrorSuccess
	case owner.kind == "element" && name == "AXIsEditable" && m.editableKnown:
		value := uint8(0)
		if m.editable {
			value = 1
		}
		*output = m.alloc(markedMockObject{kind: "boolean", boolean: value})
		return axErrorSuccess
	case owner.kind == "element" && name == "AXRole" && m.role != "":
		*output = m.alloc(markedMockObject{kind: "string", text: m.role})
		return axErrorSuccess
	case owner.kind == "element" && name == "AXTextInputMarkedRange":
		if len(m.markedRanges) == 0 {
			return axErrorNoValue
		}
		index := m.markedRangeIndex
		if index >= len(m.markedRanges) {
			index = len(m.markedRanges) - 1
		}
		m.markedRangeIndex++
		*output = m.alloc(markedMockObject{kind: "axvalue", rangeValue: m.markedRanges[index]})
		return axErrorSuccess
	case owner.kind == "element" && name == "AXSelectedTextRange":
		*output = m.alloc(markedMockObject{kind: "axvalue", rangeValue: m.selectedRange})
		return axErrorSuccess
	}
	*output = 0
	return axErrorNoValue
}

func (m *markedMockAX) copyParameterizedValue(element, attribute, parameter uintptr, output *uintptr) int32 {
	if output == nil {
		return axErrorNoValue
	}
	name := m.objects[attribute].text
	m.parameterizedNames = append(m.parameterizedNames, name)
	field := m.objects[element]
	argument := m.objects[parameter]
	if field.kind != "element" || field.key != "original-editor" || argument.kind != "axvalue" || name != "AXStringForRange" {
		return axErrorParamUnsupported
	}
	r := argument.rangeValue
	m.parameterQueries = append(m.parameterQueries, r)
	if r.location < 0 || r.length < 0 || r.location+r.length > int64(len(m.contentUnits)) {
		return axErrorParamUnsupported
	}
	start, end := int(r.location), int(r.location+r.length)
	units := append([]uint16(nil), m.contentUnits[start:end]...)
	text := string(utf16.Decode(units))
	*output = m.alloc(markedMockObject{kind: "string", text: text, units: units})
	return axErrorSuccess
}

func (m *markedMockAX) newField(t *testing.T, anchor int64) markedTextField {
	t.Helper()
	pid := m.pid
	element := m.alloc(markedMockObject{kind: "element", pid: pid, key: "original-editor"})
	rangeAttribute, err := m.api.makeString("AXTextInputMarkedRange")
	testutil.NoError(t, err)
	stringAttribute, err := m.api.makeString("AXStringForRange")
	testutil.NoError(t, err)
	t.Cleanup(func() {
		m.api.cfRelease(stringAttribute)
		m.api.cfRelease(rangeAttribute)
		m.api.cfRelease(element)
		for id, count := range m.refs {
			if count != 0 {
				t.Errorf("native reference %d remains retained %d time(s)", id, count)
			}
		}
		if len(m.doubleReleases) != 0 {
			t.Errorf("native references released more than once: %v", m.doubleReleases)
		}
	})
	return markedTextField{
		api: m.api, frontmostPID: func() (int32, error) { return m.pid, nil },
		element: element, rangeAttribute: rangeAttribute,
		stringAttribute: stringAttribute, pid: pid, anchor: anchor,
	}
}

func TestMarkedTextElementValidationDoesNotRequireWritableAXSelectedText(t *testing.T) {
	r := nativeRange{location: 4, length: 0}
	mock := newMarkedMockAX("old text", r)
	field := mock.newField(t, r.location)
	settableCalls := 0
	mock.api.isAttributeSettable = func(uintptr, uintptr, *uint8) int32 {
		settableCalls++
		return axErrorSuccess
	}

	if err := validateMarkedTextElement(mock.api, field.element); err != nil {
		t.Fatalf("read-only editor validation = %v, want nil", err)
	}
	if settableCalls != 0 {
		t.Fatalf("caption validation checked %d writable AX attributes, want none", settableCalls)
	}
	for _, name := range mock.attributeReads {
		if name == "AXSelectedText" || name == "AXValue" {
			t.Fatalf("read-only validation inspected editor content attribute %q", name)
		}
	}
}

func TestMarkedTextStatusSeparatesUnsupportedSecureAndFocusExit(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want MarkedTextWatchStatus
	}{
		{name: "unsupported marked range", err: errMarkedTextUnsupported, want: MarkedTextWatchUnsupported},
		{name: "secure input", err: ErrSecureInput, want: MarkedTextWatchSecure},
		{name: "focus changed", err: ErrTargetChanged, want: MarkedTextWatchFocusChanged},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := markedTextWatchStatusForError(test.err); got != test.want {
				t.Fatalf("status(%v) = %q, want %q", test.err, got.Code(), test.want.Code())
			}
		})
	}
}

func TestExistingMarkedTextWatchersDoNotRequireEligibilityOptIn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	WatchMarkedTextWithStatus(ctx, func(string) {}, nil)
	WatchDictationCommit(ctx, func() bool { return false }, func(string) {}, func(string) {})
}

func TestMarkedTextQueryErrorIsReclassifiedWhenFocusOrSecurityChanges(t *testing.T) {
	mock := newMarkedMockAX("synthetic marked text", nativeRange{})
	field := mock.newField(t, 0)

	if got := field.errorWithFocus(errMarkedTextUnsupported); !errors.Is(got, errMarkedTextUnsupported) {
		t.Fatalf("same-field unsupported query error = %v, want preserved unsupported error", got)
	}

	field.frontmostPID = func() (int32, error) { return mock.pid + 1, nil }
	if got := field.errorWithFocus(errMarkedTextUnsupported); !errors.Is(got, ErrTargetChanged) {
		t.Fatalf("focus-raced unsupported query error = %v, want focus-changed", got)
	}

	field.frontmostPID = func() (int32, error) { return mock.pid, nil }
	mock.secureEventInput = true
	if got := field.errorWithFocus(errMarkedTextUnsupported); !errors.Is(got, ErrSecureInput) {
		t.Fatalf("secure-raced unsupported query error = %v, want secure-input", got)
	}
}

func TestRelayFocusRevalidationPreservesAXError(t *testing.T) {
	mock := newMarkedMockAX("synthetic editor")
	field := &axRelayEditor{markedTextField: mock.newField(t, 0)}
	mock.attributeErrors["AXFocusedUIElement"] = axErrorCannotComplete
	var ax *axCallError
	if err := field.checkFocus(); !errors.As(err, &ax) || ax.code != axErrorCannotComplete {
		t.Fatalf("focus revalidation error = %v, want AXCannotComplete", err)
	}
	mock.secureEventInput = true
	if err := field.checkFocus(); !errors.Is(err, ErrSecureInput) {
		t.Fatalf("focus revalidation error = %v, want secure input", err)
	}
	mock.secureEventInput = false
	field.frontmostPID = func() (int32, error) { return mock.pid + 1, nil }
	if err := field.checkFocus(); !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("focus revalidation error = %v, want target changed", err)
	}
}

func TestRelayRevalidationScopesTemporaryMismatchToPinnedForeground(t *testing.T) {
	mock := newMarkedMockAX("synthetic editor")
	field := &axRelayEditor{markedTextField: mock.newField(t, 0)}
	mock.setFocusedKey("another-editor")
	var unavailable *relayFocusUnavailable
	if err := field.revalidateCaptureFocus(true); !errors.As(err, &unavailable) || unavailable.pid != mock.pid {
		t.Fatalf("pinned focus revalidation = %v, want temporary focus for PID %d", err, mock.pid)
	}
	if err := field.revalidateCaptureFocus(false); !errors.Is(err, ErrTargetChanged) || errors.As(err, &unavailable) {
		t.Fatalf("unpinned focus revalidation = %v, want hard target mismatch", err)
	}
	mock.secureEventInput = true
	if err := field.revalidateCaptureFocus(true); !errors.Is(err, ErrSecureInput) || errors.As(err, &unavailable) {
		t.Fatalf("protected focus revalidation = %v, want secure input", err)
	}
	mock.secureEventInput = false
	field.frontmostPID = func() (int32, error) { return mock.pid + 1, nil }
	if err := field.revalidateCaptureFocus(true); !errors.Is(err, ErrTargetChanged) || errors.As(err, &unavailable) {
		t.Fatalf("focus in a third process = %v, want hard target mismatch", err)
	}
}

func TestUnsupportedMarkedRangeDoesNotReadAnyEditorText(t *testing.T) {
	mock := newMarkedMockAX("synthetic marked text")
	mock.attributeErrors["AXTextInputMarkedRange"] = axErrorAttrUnsupported
	field := mock.newField(t, 0)

	_, err := field.markedRange()
	if !errors.Is(err, errMarkedTextUnsupported) {
		t.Fatalf("markedRange() error = %v, want explicit unsupported code", err)
	}
	if !errors.Is(err, errMarkedRangeUnsupported) {
		t.Fatal("explicit unsupported AXTextInputMarkedRange was not identified as the capability source")
	}
	if got := markedTextWatchStatusForError(errMarkedTextUnsupported).Code(); got != "unsupported" {
		t.Fatalf("unsupported status code = %q, want fixed unsupported", got)
	}
	if len(mock.parameterQueries) != 0 {
		t.Fatalf("unsupported range triggered AXStringForRange reads: %#v", mock.parameterQueries)
	}
}

func TestCapabilityFocusStatusRequiresExplicitEditableSameField(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		known                bool
		editable             bool
		secure               bool
		secureSub            bool
		otherFocus           bool
		role                 string
		selectedTextSettable bool
		valueSettable        bool
		want                 MarkedTextWatchStatus
	}{
		{name: "verified editable", known: true, editable: true, want: MarkedTextWatchActive},
		{name: "editable attribute unknown", want: MarkedTextWatchUnavailable},
		{name: "not editable", known: true, want: MarkedTextWatchNotEditable},
		{name: "secure input", known: true, editable: true, secure: true, want: MarkedTextWatchSecure},
		{name: "secure subrole", known: true, editable: true, secureSub: true, want: MarkedTextWatchSecure},
		{name: "different focused element", known: true, editable: true, otherFocus: true, want: MarkedTextWatchFocusChanged},
		{name: "text view with writable selected text", role: "AXTextView", selectedTextSettable: true, want: MarkedTextWatchActive},
		{name: "text field with writable value", role: "AXTextField", valueSettable: true, want: MarkedTextWatchActive},
		{name: "text role without writable text", role: "AXTextView", want: MarkedTextWatchNotEditable},
		{name: "unsupported role with writable value", role: "AXGroup", valueSettable: true, want: MarkedTextWatchNotEditable},
		{name: "explicit false overrides writable fallback", known: true, role: "AXTextView", selectedTextSettable: true, want: MarkedTextWatchNotEditable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMarkedMockAX("synthetic editor text")
			mock.editableKnown, mock.editable = tc.known, tc.editable
			mock.secureEventInput, mock.secureSubrole = tc.secure, tc.secureSub
			mock.role = tc.role
			mock.selectedTextSettable, mock.valueSettable = tc.selectedTextSettable, tc.valueSettable
			field := mock.newField(t, 0)
			if tc.otherFocus {
				mock.focusedKey = "another-editor"
			}
			if got := field.capabilityFocusStatus(); got != tc.want {
				t.Fatalf("capabilityFocusStatus() = %q, want %q", got.Code(), tc.want.Code())
			}
			for _, name := range mock.attributeReads {
				if name == "AXValue" || name == "AXSelectedText" {
					t.Fatalf("capability check read editor contents through %q", name)
				}
			}
			if len(mock.parameterizedNames) != 0 {
				t.Fatalf("capability check queried text ranges: %v", mock.parameterizedNames)
			}
			for _, name := range mock.settableReads {
				if name == "AXSelectedTextRange" {
					t.Fatal("selection-position writability was treated as text editability")
				}
			}
		})
	}
}

func TestUnsupportedCapabilityContinuesOnEditableFocusAndWithdrawsOnPassword(t *testing.T) {
	mock := newMarkedMockAX("synthetic editor text")
	mock.editableKnown, mock.editable = true, true
	field := mock.newField(t, 0)
	checkedSecond := make(chan struct{}, 1)
	copyAttribute := mock.api.copyAttributeValue
	mock.api.copyAttributeValue = func(element, attribute uintptr, output *uintptr) int32 {
		owner, name := mock.objects[element], mock.objects[attribute].text
		if owner.key == "password" && name == "AXSubrole" {
			*output = mock.alloc(markedMockObject{kind: "string", text: "AXSecureTextField"})
			return axErrorSuccess
		}
		code := copyAttribute(element, attribute, output)
		if owner.key == "another-editor" && name == "AXIsEditable" {
			select {
			case checkedSecond <- struct{}{}:
			default:
			}
		}
		return code
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan bool, 4)
	update := newMarkedTextEligibilityUpdater(ctx, nil, func(eligible bool) { updates <- eligible })
	update(false)
	if got := <-updates; got {
		t.Fatal("initial capability state = eligible, want false")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		followCaptionEligibility(ctx, field, nil, update, func(MarkedTextWatchStatus) {}, false)
	}()
	select {
	case got := <-updates:
		if !got {
			t.Fatal("eligible monitor did not publish true for the verified original field")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for eligible state")
	}

	mock.setFocusedKey("another-editor")
	select {
	case <-checkedSecond:
	case <-updates:
		t.Fatal("a verified editable field stopped the local captions")
	case <-time.After(time.Second):
		t.Fatal("did not verify the new focused field")
	}
	mock.setFocusedKey("password")
	select {
	case got := <-updates:
		if got {
			t.Fatal("password field left capability eligible")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for focus-change withdrawal")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("capability monitor did not stop after focus changed")
	}
	for _, name := range mock.attributeReads {
		if name == "AXValue" || name == "AXSelectedText" {
			t.Fatalf("eligibility monitor read editor contents through %q", name)
		}
	}
	if len(mock.parameterizedNames) != 0 {
		t.Fatalf("eligibility monitor queried text ranges: %v", mock.parameterizedNames)
	}
}

func TestUnsupportedCapabilityStaysIneligibleWhenEditableStateIsUnknownOrReleased(t *testing.T) {
	for _, tc := range []struct {
		name     string
		known    bool
		editable bool
		released bool
	}{
		{name: "unknown editable state"},
		{name: "released press", known: true, editable: true, released: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMarkedMockAX("synthetic editor text")
			mock.editableKnown, mock.editable = tc.known, tc.editable
			field := mock.newField(t, 0)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var updates []bool
			update := newMarkedTextEligibilityUpdater(ctx, func() bool { return tc.released }, func(eligible bool) {
				updates = append(updates, eligible)
			})
			update(false)
			followCaptionEligibility(ctx, field, func() bool { return tc.released }, update, func(MarkedTextWatchStatus) {}, false)
			for _, eligible := range updates {
				if eligible {
					t.Fatalf("unverified state became eligible: %v", updates)
				}
			}
			if len(mock.parameterizedNames) != 0 {
				t.Fatalf("eligibility check read text ranges: %v", mock.parameterizedNames)
			}
		})
	}
}

func TestUnsupportedCapabilityWithdrawsAtRelease(t *testing.T) {
	mock := newMarkedMockAX("synthetic editor text")
	mock.editableKnown, mock.editable = true, true
	field := mock.newField(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var released atomic.Bool
	updates := make(chan bool, 4)
	update := newMarkedTextEligibilityUpdater(ctx, released.Load, func(eligible bool) { updates <- eligible })
	update(false)
	if got := <-updates; got {
		t.Fatal("initial capability state = eligible, want false")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		followCaptionEligibility(ctx, field, released.Load, update, func(MarkedTextWatchStatus) {}, false)
	}()
	select {
	case got := <-updates:
		if !got {
			t.Fatal("press did not become eligible before release")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for eligible state")
	}

	released.Store(true)
	select {
	case got := <-updates:
		if got {
			t.Fatal("release kept capability eligible")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for release withdrawal")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("capability monitor did not stop after release")
	}
}

func markedUTF16Length(text string) int64 {
	return int64(len(utf16.Encode([]rune(text))))
}

func TestMarkedDraftReadsOnlyTheOriginalMarkedRangeWithSurroundingText(t *testing.T) {
	prefix, draft, suffix := "先前内容|", "草稿", "|后续内容"
	content := prefix + draft + suffix
	r := nativeRange{location: markedUTF16Length(prefix), length: markedUTF16Length(draft)}
	mock := newMarkedMockAX(content, r, r)
	field := mock.newField(t, r.location)

	got, stable, err := field.draft()
	if err != nil || !stable || got != draft {
		t.Fatalf("draft() = (%q, %t, %v), want (%q, true, nil)", got, stable, err, draft)
	}
	if len(mock.parameterQueries) != 1 || mock.parameterQueries[0] != r {
		t.Fatalf("AXStringForRange queries = %#v, want only marked range %#v", mock.parameterQueries, r)
	}
	if len(mock.parameterizedNames) != 1 || mock.parameterizedNames[0] != "AXStringForRange" {
		t.Fatalf("parameterized AX attributes = %#v, want only AXStringForRange", mock.parameterizedNames)
	}
	for _, name := range mock.attributeReads {
		if name == "AXValue" || name == "AXSelectedText" {
			t.Fatalf("draft path read unrelated editor attribute %q", name)
		}
	}
}

func TestMarkedDraftDropsOnlyAnIncompleteUTF16TailAndKeepsEmbeddedNUL(t *testing.T) {
	t.Run("surrogate pair clipped by bounded tail", func(t *testing.T) {
		composition := "😀" + strings.Repeat("界", 255)
		r := nativeRange{location: 0, length: markedUTF16Length(composition)}
		mock := newMarkedMockAX(composition, r, r)
		field := mock.newField(t, r.location)

		got, stable, err := field.draft()
		want := strings.Repeat("界", 255)
		if err != nil || !stable || got != want {
			t.Fatalf("bounded draft = (%q, %t, %v), want intact UTF-16 tail (%q, true, nil)", got, stable, err, want)
		}
		if len(mock.parameterQueries) != 1 || mock.parameterQueries[0] != (nativeRange{location: 1, length: 256}) {
			t.Fatalf("bounded query = %#v, want tail range {1 256}", mock.parameterQueries)
		}
	})

	t.Run("embedded NUL is retained", func(t *testing.T) {
		composition := "草稿\x00后续"
		r := nativeRange{location: 0, length: markedUTF16Length(composition)}
		mock := newMarkedMockAX(composition, r, r)
		field := mock.newField(t, r.location)

		got, stable, err := field.draft()
		if err != nil || !stable || got != composition {
			t.Fatalf("embedded-NUL draft = (%q, %t, %v), want exact content (%q, true, nil)", got, stable, err, composition)
		}
	})
}

func TestMarkedDraftWaitsForAnIMERevisionBeforePublishing(t *testing.T) {
	composition := "初稿修订稿"
	start := markedUTF16Length("原有内容|")
	first := nativeRange{location: start, length: markedUTF16Length("初稿")}
	revised := nativeRange{location: start, length: markedUTF16Length("初稿修订稿")}
	mock := newMarkedMockAX("原有内容|"+composition+"|后文", first, revised)
	field := mock.newField(t, start)

	got, stable, err := field.draft()
	if err != nil || stable || got != "" {
		t.Fatalf("draft during range revision = (%q, %t, %v), want empty unstable result", got, stable, err)
	}
	mock.markedRanges = []nativeRange{revised, revised}
	mock.markedRangeIndex = 0
	got, stable, err = field.draft()
	if err != nil || !stable || got != composition {
		t.Fatalf("revised draft = (%q, %t, %v), want (%q, true, nil)", got, stable, err, composition)
	}
}

func TestMarkedDraftAbortsForSecureOrChangedFocusBeforeReadingText(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*markedMockAX)
	}{
		{name: "secure text field", change: func(mock *markedMockAX) { mock.secureSubrole = true }},
		{name: "secure event input", change: func(mock *markedMockAX) { mock.secureEventInput = true }},
		{name: "different focused element", change: func(mock *markedMockAX) { mock.focusedKey = "replacement-editor" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := nativeRange{location: 0, length: markedUTF16Length("private")}
			mock := newMarkedMockAX("private", r, r)
			field := mock.newField(t, r.location)
			test.change(mock)

			wantErr := ErrTargetChanged
			if test.name != "different focused element" {
				wantErr = ErrSecureInput
			}
			if got, stable, err := field.draft(); stable || !errors.Is(err, wantErr) || got != "" {
				t.Fatalf("draft() = (%q, %t, %v), want empty, unstable %v abort", got, stable, err, wantErr)
			}
			for _, name := range mock.attributeReads {
				if name == "AXTextInputMarkedRange" {
					t.Fatal("composition range was queried after secure-input or focus validation failed")
				}
			}
			if len(mock.parameterQueries) != 0 {
				t.Fatalf("draft text reads after abort = %#v, want none", mock.parameterQueries)
			}
		})
	}
}

func TestMarkedDraftTreatsEmptyCompositionAsStableAndReleasesAXValues(t *testing.T) {
	r := nativeRange{location: markedUTF16Length("existing"), length: 0}
	mock := newMarkedMockAX("existing tail", r)
	field := mock.newField(t, r.location)

	got, stable, err := field.draft()
	if err != nil || !stable || got != "" {
		t.Fatalf("empty marked range = (%q, %t, %v), want (\"\", true, nil)", got, stable, err)
	}
	if len(mock.parameterQueries) != 0 {
		t.Fatalf("empty composition caused text reads: %#v", mock.parameterQueries)
	}
}

func TestRealCFStringGetCharactersABIWithSyntheticText(t *testing.T) {
	api, err := loadNativeAPI()
	testutil.NoError(t, err, "load CoreFoundation API")
	text := "context|😀\x00tail"
	raw := []byte(text)
	value := api.cfStringCreateBytes(0, &raw[0], int64(len(raw)), cfStringEncodingUTF8, 0)
	if value == 0 {
		t.Fatal("CFStringCreateWithBytes returned null for synthetic content")
	}
	defer api.cfRelease(value)
	// CFStringCreateWithBytes copies this synthetic buffer before returning.

	units := api.cfStringGetLength(value)
	if want := markedUTF16Length(text); units != want {
		t.Fatalf("CFString UTF-16 length = %d, want %d", units, want)
	}
	start := markedUTF16Length("context|")
	length := units - start
	buffer := make([]uint16, length)
	api.cfStringGetCharacters(value, nativeRange{location: start, length: length}, &buffer[0])
	if got, want := string(utf16.Decode(buffer)), "😀\x00tail"; got != want {
		t.Fatalf("CFStringGetCharacters ABI returned %q, want %q", got, want)
	}

	lowSurrogate := make([]uint16, 1)
	api.cfStringGetCharacters(value, nativeRange{location: start + 1, length: 1}, &lowSurrogate[0])
	if lowSurrogate[0] < 0xDC00 || lowSurrogate[0] > 0xDFFF {
		t.Fatalf("single UTF-16 code unit at surrogate boundary = %#04x, want low surrogate", lowSurrogate[0])
	}
}

func TestConfirmCommittedDraftReadsOnlyPreviouslyMarkedSpan(t *testing.T) {
	for _, tc := range []struct {
		name, value                    string
		cursor                         int64
		secure, other, composing, want bool
	}{
		{name: "same field confirmed", value: "字", cursor: 2, want: true},
		{name: "IME revised final", value: "词", cursor: 2},
		{name: "different cursor", value: "字", cursor: 3},
		{name: "different editor", value: "字", cursor: 2, other: true},
		{name: "secure", value: "字", cursor: 2, secure: true},
		{name: "still composing", value: "字", cursor: 2, composing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMarkedMockAX("左" + tc.value + "右")
			f := mock.newField(t, 1)
			mock.selectedRange = nativeRange{location: tc.cursor}
			mock.secureEventInput = tc.secure
			if tc.other {
				mock.focusedKey = "another-editor"
			}
			if tc.composing {
				mock.markedRanges = []nativeRange{{location: 1, length: 1}}
			}
			if got := f.confirmCommittedDraft("字"); got != tc.want {
				t.Fatalf("commit confirmed = %v", got)
			}
			for _, r := range mock.parameterQueries {
				if r != (nativeRange{location: 1, length: 1}) {
					t.Fatal("read outside attributed span")
				}
			}
		})
	}
}

func TestHistoryWatcherSkipsNewCompositionAfterKeyRelease(t *testing.T) {
	r := nativeRange{location: 0, length: 1}
	m := newMarkedMockAX("新", r, r)
	field := m.newField(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var drafts, commits int
	followMarkedComposition(ctx, field, func(string) { drafts++ }, func(MarkedTextWatchStatus) {},
		func() bool { return true }, func(string) { commits++ }, nil)
	if drafts != 0 || commits != 0 || len(m.parameterQueries) != 0 {
		t.Fatalf("composition started after release: drafts=%d commits=%d text reads=%d", drafts, commits, len(m.parameterQueries))
	}
}

func TestHistoryWatcherFinishesTheCompositionObservedWhileHeld(t *testing.T) {
	r := nativeRange{location: 0, length: 1}
	m := newMarkedMockAX("字", r, r)
	m.selectedRange = nativeRange{location: 1}
	field := m.newField(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	released := false
	var words []string
	followMarkedComposition(ctx, field, func(draft string) {
		if draft == "字" {
			released = true
			m.markedRanges = []nativeRange{{}}
			m.markedRangeIndex = 0
		}
	}, func(MarkedTextWatchStatus) {}, func() bool { return released }, func(word string) { words = append(words, word) }, nil)
	if len(words) != 1 || words[0] != "字" {
		t.Fatalf("attributed commits = %v", words)
	}
}

func TestLocalCaptionsInVerifiedFieldUntilFirstNativeDraft(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ranges []nativeRange
		want   string
	}{
		{"no value for entire press", nil, "local,withdraw"},
		{"empty then native composition", []nativeRange{{}, {}, {length: 1}, {length: 1}}, "local,withdraw,字"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMarkedMockAX("字", tc.ranges...)
			m.editableKnown, m.editable = true, true
			field := m.newField(t, 0)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			// Release the silent press after its first real draft query.
			released := func() bool {
				return tc.ranges == nil && slices.Contains(m.attributeReads, "AXTextInputMarkedRange")
			}
			var events []string
			update := newMarkedTextEligibilityUpdater(ctx, released, func(eligible bool) {
				if eligible {
					events = append(events, "local")
				} else if len(events) != 0 {
					events = append(events, "withdraw")
				}
			})
			update(false)
			followMarkedComposition(ctx, field, func(draft string) {
				events = append(events, draft)
				cancel()
			}, func(MarkedTextWatchStatus) {}, released, nil, update)
			update(false) // watchMarkedField withdraws eligibility on every exit.
			if got := strings.Join(events, ","); got != tc.want {
				t.Fatalf("caption source events = %q, want %q", got, tc.want)
			}
			if tc.ranges == nil && len(m.parameterQueries) != 0 {
				t.Fatalf("read editor text from an empty composition: %v", m.parameterQueries)
			}
		})
	}
}

func TestCaptionEligibilityOnlyNeverReadsCompositionText(t *testing.T) {
	m := newMarkedMockAX("字", nativeRange{}, nativeRange{length: 1})
	m.editableKnown, m.editable = true, true
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var events []bool
	followCaptionEligibility(ctx, m.newField(t, 0), nil, func(v bool) { events = append(events, v) },
		func(MarkedTextWatchStatus) {}, true)
	if len(events) != 2 || !events[0] || events[1] || len(m.parameterQueries) > 0 {
		t.Fatalf("events = %v, queried text ranges = %v", events, m.parameterQueries)
	}
}

func TestVerifiedDraftCanBeConfirmedAfterReturnToOriginalField(t *testing.T) {
	m := newMarkedMockAX("字", nativeRange{length: 1})
	field := m.newField(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	away := false
	checksAway := 0
	field.frontmostPID = func() (int32, error) {
		if away && checksAway < 3 {
			checksAway++
			return m.pid + 1, nil
		}
		return m.pid, nil
	}
	var events []string
	followMarkedComposition(ctx, field, func(s string) {
		events = append(events, s)
		if s == "字" {
			away = true
			m.markedRanges = []nativeRange{{}}
			m.markedRangeIndex = 0
		}
	}, func(MarkedTextWatchStatus) {}, func() bool { return away }, func(s string) { events = append(events, "commit="+s) }, nil)
	if !slices.Equal(events, []string{"字", "", "commit=字"}) {
		t.Fatalf("editor receipt after return = %q", events)
	}
}
