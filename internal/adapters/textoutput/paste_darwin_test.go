//go:build darwin

package textoutput

import (
	"errors"
	"runtime"
	"testing"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

func TestPasteEligibilityRequiresPositiveEditabilityAndUnsupportedSetter(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		role                                       string
		editable                                   uintptr
		selected                                   int32
		value                                      int32
		readOnly                                   bool
		unfocused, editableRoot, protectedAncestor bool
		secure                                     bool
		wantError                                  error
	}{
		{name: "editable field and unsupported selector", role: "AXTextField", editable: 1, selected: axErrorAttrUnsupported},
		{name: "explicit editable area and unknown value", role: "AXTextArea", editable: 1, selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported},
		{name: "editable web area with read-only AX value", role: "AXWebArea", editable: 1, selected: axErrorAttrUnsupported, readOnly: true},
		{name: "editable group with unavailable text setters", role: "AXGroup", editable: 1, selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported},
		{name: "editable scroll area", role: "AXScrollArea", editable: 1, selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported},
		{name: "ambiguous web area", role: "AXWebArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "application focus without an editor", role: "AXApplication", editable: 1, selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "read only", role: "AXTextArea", editable: 2, selected: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "uncertain editability", role: "AXTextArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "other control", role: "AXButton", editable: 1, selected: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "focused editable root without editability or setters", role: "AXTextArea", editableRoot: true, selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported},
		{name: "unfocused editable root", role: "AXTextArea", editableRoot: true, unfocused: true, selected: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "protected ancestor", role: "AXTextArea", editable: 1, protectedAncestor: true, selected: axErrorAttrUnsupported, wantError: ErrSecureInput},
		{name: "writable AX takes precedence", role: "AXTextField", editable: 1, wantError: ErrUnsupportedTarget},
		{name: "password", role: "AXTextField", editable: 1, secure: true, selected: axErrorAttrUnsupported, wantError: ErrSecureInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := uintptr(10)
			strings := map[uintptr]string{}
			str := func(value string) uintptr {
				next++
				strings[next] = value
				return next
			}
			api := &nativeAPI{
				cfStringCreateCString: func(_ uintptr, data *byte, _ uint32) uintptr {
					// The fixture only needs the few complete names passed here.
					return str(readMarkedMockCString(data))
				},
				cfRelease: func(uintptr) {},
				cfEqual: func(a, b uintptr) uint8 {
					if a == b || (a > 10 && b > 10 && strings[a] == strings[b]) {
						return 1
					}
					return 0
				},
				cfGetTypeID: func(v uintptr) uintptr {
					if v == 1 || v == 2 {
						return 1
					}
					return 2
				},
				cfBooleanGetTypeID: func() uintptr { return 1 },
				cfStringGetTypeID:  func() uintptr { return 2 },
				cfBooleanGetValue:  func(v uintptr) uint8 { return uint8(2 - v) },
				isSecureEventInputOn: func() uint8 {
					if tc.secure {
						return 1
					}
					return 0
				},
				copyAttributeValue: func(element, attribute uintptr, value *uintptr) int32 {
					switch strings[attribute] {
					case "AXRole":
						*value = str(tc.role)
					case "AXIsEditable":
						*value = tc.editable
					case "AXContainsProtectedContent":
						*value = 2
						if element == 4 {
							*value = 1
						}
					case "AXParent":
						if tc.protectedAncestor && element == 3 {
							*value = 4
						}
					case "AXFocused":
						*value = 1
						if tc.unfocused {
							*value = 2
						}
					case "AXEditableAncestor":
						if tc.editableRoot {
							*value = 3
						}
					default:
						return axErrorAttrUnsupported
					}
					return axErrorSuccess
				},
				isAttributeSettable: func(_, attribute uintptr, settable *uint8) int32 {
					*settable = 1
					if strings[attribute] == "AXSelectedText" {
						return tc.selected
					}
					if tc.readOnly {
						*settable = 0
					}
					return tc.value
				},
				copyParameterizedNames: func(uintptr, *uintptr) int32 { return axErrorAttrUnsupported },
			}
			if err := validatePasteElement(api, 3); !errors.Is(err, tc.wantError) {
				t.Fatalf("eligibility = %v, want %v", err, tc.wantError)
			}
		})
	}
}

func TestPasteAXSetterOutcomeUsesReadback(t *testing.T) {
	setterError := errors.New("setter reported failure")
	readbackError := errors.New("readback unavailable")
	for _, tc := range []struct {
		name      string
		set, read error
	}{
		{name: "success and verified"},
		{name: "reported failure with confirmed insertion", set: setterError},
		{name: "reported success with unchanged field", read: readbackError},
		{name: "reported failure and unconfirmed write", set: setterError, read: readbackError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sets, reads := 0, 0
			err := completeSelectedTextWrite(func() error {
				sets++
				return tc.set
			}, func() error {
				reads++
				return tc.read
			})
			if sets != 1 || reads != 1 || (err != nil) != (tc.read != nil) ||
				(tc.read != nil && (!errors.Is(err, ErrInsertionUnconfirmed) || !errors.Is(err, tc.read))) {
				t.Fatalf("sets=%d reads=%d result=%v", sets, reads, err)
			}
		})
	}
}

func TestPasteFilePromiseIsNeverReplaced(t *testing.T) {
	if _, err := loadNativeAPI(); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))
	rawBoard := objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("pasteboardWithUniqueName"))
	defer rawBoard.Send(objc.RegisterName("releaseGlobally"))
	board := nativePasteboard(rawBoard)
	types := objc.ID(objc.GetClass("NSFilePromiseReceiver")).Send(objc.RegisterName("readableDraggedTypes"))
	promise := cstrings.NSStringToString(types.Send(objc.RegisterName("firstObject")))
	if promise == "" {
		t.Fatal("AppKit has no readable file promise type")
	}
	snapshot := []pasteboardItem{{{kind: "public.utf8-plain-text", data: []byte("user text")}, {kind: promise, data: []byte("metadata")}}}
	before, err := board.replace(board.changeCount(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	posts := 0
	tx := pasteTransaction{wait: func() {}}
	err = tx.run(board, "dictation", false, func() error { return nil }, func() error {
		posts++
		return nil
	})
	if !errors.Is(err, ErrClipboardSnapshotUnavailable) || posts != 0 || board.changeCount() != before {
		t.Fatalf("promise borrow result=%v, posts=%d, generation=%d (want %d)", err, posts, board.changeCount(), before)
	}
}

func TestPasteAXReadbackRequiresAChangeAtTheSelection(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		length              int64
		want                bool
	}{
		{name: "supplementary character inserted", before: "x🎙y", after: "x🎙🎙y", want: true},
		{name: "same text already after caret", before: "x🎙y", after: "x🎙y"},
		{name: "equal length but different original text", before: "xaby", after: "x🎙y", length: 2, want: true},
		{name: "same selected text", before: "x🎙y", after: "x🎙y", length: 2},
		{name: "different edited span", before: "xaby", after: "xcdy", length: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asUTF16 := func(s string) []uint16 { return utf16.Encode([]rune(s)) }
			field := tc.before
			selection := nativeRange{location: 1, length: tc.length}
			var rangeRead nativeRange
			names := map[uintptr]string{}
			var actual string
			const (
				selected    = 1
				fieldValue  = 2
				actualValue = 3
				expected    = 4
				element     = 5
				parameter   = 6
			)
			api := &nativeAPI{
				axValueGetTypeID: func() uintptr { return 1 },
				axValueGetType:   func(uintptr) uint32 { return axValueCFRange },
				axValueGetValue: func(_ uintptr, _ uint32, out unsafe.Pointer) uint8 {
					*(*nativeRange)(out) = selection
					return 1
				},
				axValueCreate: func(_ uint32, in unsafe.Pointer) uintptr {
					rangeRead = *(*nativeRange)(in)
					return parameter
				},
				cfGetTypeID: func(value uintptr) uintptr {
					if value == selected {
						return 1
					}
					return 2
				},
				cfStringGetTypeID: func() uintptr { return 2 },
				cfStringGetLength: func(uintptr) int64 { return int64(len(asUTF16(field))) },
				cfStringCreateCString: func(_ uintptr, data *byte, _ uint32) uintptr {
					id := uintptr(7 + len(names))
					names[id] = readMarkedMockCString(data)
					return id
				},
				cfRelease: func(uintptr) {},
				cfEqual: func(a, b uintptr) uint8 {
					if a == actualValue && b == expected && actual == "🎙" {
						return 1
					}
					return 0
				},
				isSecureEventInputOn: func() uint8 { return 0 },
				copyAttributeValue: func(_, name uintptr, out *uintptr) int32 {
					if names[name] != "AXValue" {
						return axErrorAttrUnsupported
					}
					*out = fieldValue
					return axErrorSuccess
				},
				copyParameterizedValue: func(_, name, span uintptr, out *uintptr) int32 {
					if names[name] != "AXStringForRange" || span != parameter || rangeRead != (nativeRange{1, 2}) {
						t.Fatalf("requested range %v", rangeRead)
					}
					actual = string(utf16.Decode(asUTF16(field)[1:3]))
					*out = actualValue
					return axErrorSuccess
				},
			}
			verify, err := selectedTextVerification(api, selected, "🎙", expected, func() (uintptr, error) { return element, nil })
			if err != nil {
				t.Fatal(err)
			}
			field = tc.after
			if err := verify(); (err == nil) != tc.want {
				t.Fatalf("readback=%v, want confirmation=%t", err, tc.want)
			}
		})
	}
}
