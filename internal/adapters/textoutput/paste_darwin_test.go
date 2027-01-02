//go:build darwin

// [INPUT] Synthetic clipboard, selection and protection evidence.
// [OUTPUT] Paste refusal, caret gaps and recovery assertions.
// [POS] Direct paste tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"runtime"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"

	"mimac.local/mimac/internal/testutil"
)

func TestPasteEligibilityRequiresPositiveEditabilityAndUnsupportedSetter(t *testing.T) {
	for _, tc := range []struct {
		name                                                        string
		role                                                        string
		editable                                                    uintptr
		selected                                                    int32
		value                                                       int32
		readOnly                                                    bool
		readOnlyAttribute                                           bool
		readOnlyMalformed                                           bool
		readOnlyValueEvidence                                       bool
		directFinal                                                 bool
		directUnicode, directMarker, directStrong                   bool
		legacyOwned                                                 bool
		directEditable                                              bool
		unfocused, focusUnknown, editableRoot                       bool
		disabled, enabledKnown, enabledMalformed, protectedAncestor bool
		secure                                                      bool
		wantError                                                   error
		wantReason                                                  string
	}{
		{name: "strong setter lost focus", role: "AXTextArea", editable: 1, unfocused: true, directStrong: true, wantError: ErrNotEditable, wantReason: "unfocused"},
		{name: "strong setter explicitly readonly", role: "AXTextField", editable: 1, readOnlyAttribute: true, directStrong: true, wantError: ErrNotEditable, wantReason: "readonly_true"},
		{name: "marker explicitly uneditable", role: "AXTextField", editable: 2, directMarker: true, wantError: ErrNotEditable, wantReason: "editable_false"},
		{name: "marker explicitly readonly", role: "AXTextField", editable: 1, readOnlyAttribute: true, directMarker: true, wantError: ErrNotEditable, wantReason: "readonly_true"},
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
		{name: "direct final focused web area without AX editor evidence", role: "AXWebArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, directFinal: true},
		{name: "direct final web area uses focused element identity when AXFocused is unavailable", role: "AXWebArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, focusUnknown: true, directFinal: true},
		{name: "direct final focused group without AX editor evidence", role: "AXGroup", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, directFinal: true},
		{name: "direct final focused scroll area without AX editor evidence", role: "AXScrollArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, directFinal: true},
		{name: "direct final focused text area without AX editor evidence", role: "AXTextArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, directFinal: true},
		{name: "direct final text area with explicit AXIsEditable false", role: "AXTextArea", editable: 2, selected: axErrorAttrUnsupported, directFinal: true, wantError: ErrNotEditable, wantReason: "editable_false"},
		{name: "direct final text area with explicit AXReadOnly true", role: "AXTextArea", selected: axErrorAttrUnsupported, readOnlyAttribute: true, directFinal: true, wantError: ErrNotEditable, wantReason: "readonly_true"},
		{name: "direct final text area with malformed AXReadOnly", role: "AXTextArea", selected: axErrorAttrUnsupported, readOnlyMalformed: true, directFinal: true, wantError: ErrNotEditable},
		{name: "direct final text area with malformed AXIsEditable", role: "AXTextArea", editable: 3, directFinal: true, wantError: ErrNotEditable},
		{name: "direct final text area with AXEnabled false", role: "AXTextArea", enabledKnown: true, disabled: true, directFinal: true, wantError: ErrNotEditable},
		{name: "direct final text area with malformed AXEnabled", role: "AXTextArea", enabledKnown: true, enabledMalformed: true, directFinal: true, wantError: ErrNotEditable},
		{name: "direct final setter-unavailable text is a paste candidate without reading AXValue", role: "AXTextArea", readOnlyValueEvidence: true, editableRoot: true, directFinal: true},
		{name: "explicit editable evidence preserves direct final text role", role: "AXTextArea", editable: 1, readOnlyValueEvidence: true, editableRoot: true, directFinal: true},
		{name: "weak group remains eligible when AXValue is read-only", role: "AXGroup", readOnlyValueEvidence: true, directFinal: true},
		{name: "direct final button remains blocked", role: "AXButton", editable: 1, selected: axErrorAttrUnsupported, directFinal: true, wantError: ErrNotEditable},
		{name: "direct final checkbox remains blocked", role: "AXCheckBox", editable: 1, selected: axErrorAttrUnsupported, directFinal: true, wantError: ErrNotEditable},
		{name: "direct final password role remains blocked", role: "AXSecureTextField", directFinal: true, wantError: ErrSecureInput},
		{name: "direct final web area allows AXFocused false when focused element matches", role: "AXWebArea", unfocused: true, directFinal: true},
		{name: "caller-owned web area remains blocked", role: "AXWebArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "legacy owned AXUnknown policy remains unchanged", role: "AXUnknown", legacyOwned: true},
		{name: "direct final known AXUnknown role uses guarded paste", role: "AXUnknown", directFinal: true},
		{name: "direct final AXUnknown cannot use a Unicode event", role: "AXUnknown", directUnicode: true, wantError: ErrNotEditable},
		{name: "unrecognized role cannot receive direct final paste", role: "AXOtherUnclassifiedControl", directFinal: true, wantError: ErrNotEditable},
		{name: "explicit AXReadOnly blocks a writable AX setter", role: "AXTextField", editable: 1, readOnlyAttribute: true, directEditable: true, wantError: ErrNotEditable},
		{name: "malformed AXReadOnly blocks a writable AX setter", role: "AXTextField", editable: 1, readOnlyMalformed: true, directEditable: true, wantError: ErrNotEditable},
		{name: "direct final target remains blocked during secure event input", role: "AXWebArea", secure: true, directFinal: true, wantError: ErrSecureInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := uintptr(10)
			strings := map[uintptr]string{}
			axValueReads := 0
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
						if tc.focusUnknown {
							return axErrorAttrUnsupported
						}
						*value = 1
						if tc.unfocused {
							*value = 2
						}
					case "AXEnabled":
						if !tc.enabledKnown {
							return axErrorAttrUnsupported
						}
						*value = 1
						if tc.enabledMalformed {
							*value = 3
						}
						if tc.disabled {
							*value = 2
						}
					case "AXEditableAncestor":
						if tc.editableRoot {
							*value = 3
						}
					case "AXValue":
						axValueReads++
						if tc.readOnlyValueEvidence {
							*value = str("synthetic fixture value")
						}
					case "AXReadOnly":
						if tc.readOnlyMalformed {
							*value = 3
						} else if tc.readOnlyAttribute {
							*value = 1
						} else {
							return axErrorAttrUnsupported
						}
					default:
						return axErrorAttrUnsupported
					}
					return axErrorSuccess
				},
				isAttributeSettable: func(_, attribute uintptr, settable *uint8) int32 {
					if tc.directFinal {
						t.Fatal("paste policy probed an optional setter")
					}
					*settable = 1
					if strings[attribute] == "AXSelectedText" {
						if tc.readOnlyValueEvidence {
							*settable = 0
							return axErrorSuccess
						}
						return tc.selected
					}
					if strings[attribute] == "AXValue" && tc.readOnlyValueEvidence {
						*settable = 0
						return axErrorSuccess
					}
					if tc.readOnly {
						*settable = 0
					}
					return tc.value
				},
				copyParameterizedNames: func(uintptr, *uintptr) int32 { return axErrorAttrUnsupported },
			}
			var err error
			if tc.directFinal {
				err = validateDeliveryFocus(api, 3, snapshot{directFinal: true, pasteText: true})
			} else if tc.directStrong {
				err = validateDeliveryFocus(api, 3, snapshot{directFinal: true})
			} else if tc.directMarker {
				err = validateDeliveryFocus(api, 3, snapshot{directFinal: true, marker: 4})
			} else if tc.directUnicode {
				err = validateDeliveryFocus(api, 3, snapshot{directFinal: true, marker: 4, pasteText: true, unicodeText: true})
			} else if tc.legacyOwned {
				err = validateDeliveryFocus(api, 3, snapshot{ownedText: true, pasteText: true})
			} else if tc.directEditable {
				err = validateEditableElement(api, 3)
			} else {
				err = validatePasteElement(api, 3)
			}
			if !errors.Is(err, tc.wantError) {
				t.Fatalf("eligibility = %v, want %v", err, tc.wantError)
			}
			if tc.wantReason != "" {
				_, _, reason := DeliveryRejectionCodes(err)
				if reason != tc.wantReason {
					t.Fatalf("rejection reason = %q, want %q", reason, tc.wantReason)
				}
			}
			if tc.name == "direct final setter-unavailable text is a paste candidate without reading AXValue" && axValueReads != 0 {
				t.Fatalf("direct-final eligibility read AXValue %d times", axValueReads)
			}
		})
	}
}

func TestDirectFinalControlPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, role, bundleID string
		wantReject           bool
	}{
		{name: "ordinary multiline textarea", role: "AXTextArea"},
		{name: "ordinary multiline text view", role: "AXTextView"},
		{name: "single line text field", role: "AXTextField", wantReject: true},
		{name: "web content root", role: "AXWebArea", wantReject: true},
		{name: "composite content root", role: "AXGroup", wantReject: true},
		{name: "scroll container", role: "AXScrollArea", wantReject: true},
		{name: "bound window", role: "AXWindow", wantReject: true},
		{name: "static text without direct editor evidence", role: "AXStaticText", wantReject: true},
		{name: "unknown role", role: "AXUnknown", wantReject: true},
		{name: "unrecognized role", role: "AXButton", wantReject: true},
		{name: "Apple Terminal override", role: "AXTextArea", bundleID: "com.apple.Terminal", wantReject: true},
		{name: "iTerm2 override", role: "AXTextView", bundleID: "com.googlecode.iterm2", wantReject: true},
		{name: "WezTerm override", role: "AXTextArea", bundleID: "com.github.wez.wezterm", wantReject: true},
		{name: "Ghostty override", role: "AXTextArea", bundleID: "com.mitchellh.ghostty", wantReject: true},
		{name: "Alacritty override", role: "AXTextView", bundleID: "org.alacritty", wantReject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := directFinalTextNeedsControlRejection(tc.role, tc.bundleID); got != tc.wantReject {
				t.Fatalf("control policy rejection = %t, want %t", got, tc.wantReject)
			}
		})
	}

	for _, text := range []string{"a\rb", "a\nb", "a\tb", "a\x1bb", "a\u2028b", "a\u2029b", "a\x7fb"} {
		if !hasDirectFinalControl(text) {
			t.Errorf("control-bearing text %q was not recognized", text)
		}
	}
	if hasDirectFinalControl("完整的单行句子 Aa🙂") {
		t.Fatal("ordinary sentence was classified as control-bearing")
	}
}

func TestPasteAXSetterOutcomeUsesReadback(t *testing.T) {
	setterError := axErrorCannotComplete
	readbackError := errors.New("readback unavailable")
	for _, tc := range []struct {
		name string
		set  int32
		read error
	}{
		{name: "success and verified"},
		{name: "reported failure with confirmed insertion", set: setterError},
		{name: "reported success with unchanged field", read: readbackError},
		{name: "reported failure and unconfirmed write", set: setterError, read: readbackError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sets, reads := 0, 0
			api := &nativeAPI{setAttributeValue: func(uintptr, uintptr, uintptr) int32 {
				sets++
				return tc.set
			}}
			err := completeSelectedTextWrite(api, 1, 2, 3, func() error {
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
	testutil.NoError(t, err)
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
			testutil.NoError(t, err)
			field = tc.after
			if err := verify(); (err == nil) != tc.want {
				t.Fatalf("readback=%v, want confirmation=%t", err, tc.want)
			}
		})
	}
}

func TestDirectPasteFrozenSelection(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		gaps                   int
		offset, length         int64
		selected               int64
		other, retried, borrow bool
		capture                bool
		gapStarted             bool
		adopted                bool
		reads                  int
		reason                 string
	}{
		{name: "capture restores real selection", capture: true, gaps: 1, offset: 3, reads: 2},
		{name: "capture with highlighted text needs range", capture: true, gaps: 2, selected: 3, reads: 2, reason: "missing_selection"},
		{name: "capture with caret only", capture: true, gaps: 2, reads: 2},
		{name: "capture changed selection", capture: true, gaps: 1, length: 2, offset: 3, reads: 2, reason: "range_changed"},
		{name: "capture sibling same range", capture: true, other: true, gaps: 1, offset: 3, reads: 1, reason: "missing_selection"},
		{name: "capture already retried", capture: true, retried: true, gaps: 1, offset: 3, reads: 1, reason: "missing_selection"},
		{name: "fresh AX object", offset: 3, reads: 1},
		{name: "missing once", gaps: 1, offset: 3, reads: 2},
		{name: "missing twice before post", gaps: 2, reads: 2},
		{name: "missing twice before borrow", gaps: 2, borrow: true, reads: 2},
		{name: "persistent legacy gap reuses frozen range", gaps: 2, gapStarted: true, reads: 2},
		{name: "adopted range recovers", gaps: 1, offset: 3, adopted: true, reads: 2},
		{name: "adopted highlight persistent missing rejects", gaps: 2, selected: 3, adopted: true, reads: 2, reason: "missing_selection"},
		{name: "adopted caret before borrow", gaps: 2, adopted: true, borrow: true, reads: 2},
		{name: "adopted caret before post", gaps: 2, adopted: true, reads: 2},
		{name: "adopted caret now highlighted", gaps: 1, adopted: true, offset: 3, length: 1, reads: 2, reason: "range_changed"},
		{name: "adopted caret moved", gaps: 1, adopted: true, offset: 2, reads: 2, reason: "range_changed"},
		{name: "adopted caret sibling", gaps: 2, adopted: true, other: true, reads: 1, reason: "missing_selection"},
		{name: "moved on borrow reread", gaps: 1, borrow: true, offset: 2, reads: 2, reason: "range_changed"},
		{name: "different field", gaps: 1, other: true, reads: 1, reason: "missing_selection"},
		{name: "refetch already used", gaps: 1, retried: true, reads: 1, reason: "missing_selection"},
		{name: "caret moved", offset: 4, reads: 1, reason: "range_changed"},
		{name: "new highlight", offset: 3, length: 1, reads: 1, reason: "range_changed"},
		{name: "moved after gap", gaps: 1, offset: 2, reads: 2, reason: "range_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMarkedMockAX("")
			field := m.newField(t, 0)
			before := m.alloc(markedMockObject{kind: "axvalue", rangeValue: nativeRange{location: 3, length: tc.selected}})
			defer m.release(before)
			m.api.eventCounter = func(int32, uint32) uint32 { return 0 }
			m.api.cfRetain = func(v uintptr) uintptr { m.refs[v]++; return v }
			m.api.directDeadline = time.Now().Add(time.Second)
			state := snapshot{
				element: field.element, selection: before, directFinal: true, pasteText: true,
				directFinalStep: "before_post", directFinalRole: "editor", directFinalRoute: "pid_paste",
				directFinalDeadline: m.api.directDeadline,
			}
			state.directSelectionGap = tc.gapStarted
			if tc.capture {
				state.directFinalStep = "capture_check"
			}
			if tc.adopted {
				state.directPasteOnly = true
				state.directPasteOnlyReasons = pasteOnlyRangeAdopted
			}
			if tc.borrow {
				state.directFinalStep = "before_borrow"
			}
			if tc.retried {
				state.directFinalReads = 1
			}
			element := field.element
			if tc.other {
				element = m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "different"})
				defer m.release(element)
			}
			reads := 0
			m.selectedRange = nativeRange{location: tc.offset, length: tc.length}
			m.api.copyAttributeValue = func(e, a uintptr, v *uintptr) int32 {
				reads++
				if e != element || m.objects[a].text != "AXSelectedTextRange" {
					t.Fatal("unexpected lookup")
				}
				if reads <= tc.gaps {
					return axErrorNoValue
				}
				return m.copyAttributeValue(e, a, v)
			}
			fresh := state
			fresh.element, fresh.selection = element, 0
			err := firstDirectRead(m.api, &state, func() error {
				return pasteSelection(m.api, state, &fresh, element)
			})
			got := fresh.selection
			if (tc.adopted || tc.capture) && tc.gaps == 2 && tc.reason == "" && (got != before || !fresh.directSelectionGap || !fresh.directPasteOnly) {
				t.Fatalf("missing caret must pin original editor for paste only: range=%v gap=%v paste=%v", got, fresh.directSelectionGap, fresh.directPasteOnly)
			}
			if got != 0 {
				defer m.release(got)
			}
			if reads != tc.reads || (got == 0) != (tc.reason != "") || (err != nil) != (tc.reason != "") ||
				(err != nil && !errors.Is(err, ErrSelectionChanged)) || DeliveryDiagnostics(err).Reason != tc.reason {
				t.Fatalf("reads=%d selection=%v err=%v diagnostic=%+v", reads, got, err, DeliveryDiagnostics(err))
			}
		})
	}
}

func TestDirectPasteSelectionGapBoundaries(t *testing.T) {
	for _, mode := range []string{
		"both_missing", "unsupported", "null", "marker_recovers", "marker_only_gap", "marker_changed", "marker_changed_on_retry",
		"key", "click", "no_counter", "expired", "capture_check", "empty_field", "strict_ax", "non_direct",
		"opaque", "password", "other_after_gap", "prior_adoption", "invalid_element", "permission", "bad_range",
	} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("")
			m.role = "AXTextField"
			field := m.newField(t, 0)
			m.api.cfRetain = func(v uintptr) uintptr { m.refs[v]++; return v }
			m.api.directDeadline = time.Now().Add(time.Second)
			state := snapshot{
				element: field.element, directFinal: true, directFinalRoute: "pid_paste", pasteText: true,
				directFinalRole: "editor", directFinalStep: "before_post", directFinalDeadline: m.api.directDeadline,
				selection: m.alloc(markedMockObject{kind: "axvalue", rangeValue: nativeRange{location: 3}}),
				marker:    m.alloc(markedMockObject{kind: "string", text: "frozen"}),
			}
			defer releaseCFReferences(m.api, state.marker, state.selection)
			var ranges, markers int
			m.api.eventCounter = func(_ int32, kind uint32) uint32 {
				if ranges >= 2 && (mode == "key" && kind == 10 || mode == "click" && kind == 1) {
					return 1
				}
				return 0
			}
			switch mode {
			case "marker_only_gap":
				state.directFinalStep = "before_borrow"
				m.selectedRange = nativeRange{location: 3}
			case "prior_adoption":
				state.directPasteOnly = true
			case "no_counter":
				m.api.eventCounter = nil
			case "expired":
				m.api.directDeadline = time.Now().Add(-time.Second)
				state.directFinalDeadline = m.api.directDeadline
			case "capture_check":
				state.directFinalStep = mode
			case "empty_field":
				state.requireEmptyField = true
			case "strict_ax":
				state.directFinalRoute = "ax_selected_text"
			case "non_direct":
				state.directFinal = false
			case "password":
				m.secureSubrole = true
			case "opaque":
				m.role = "AXGroup"
			case "other_after_gap":
				state.directSelectionGap = true
			}
			fresh := state
			fresh.selection = 0
			key := "original-editor"
			if mode == "other_after_gap" {
				key = "other"
			}
			fresh.element = m.alloc(markedMockObject{kind: "element", pid: m.pid, key: key})
			defer m.release(fresh.element)
			m.api.copyAttributeValue = func(e, a uintptr, v *uintptr) int32 {
				switch m.objects[a].text {
				case "AXSelectedTextRange":
					ranges++
					if mode == "marker_only_gap" {
						return m.copyAttributeValue(e, a, v)
					}
					if ranges == 2 {
						switch mode {
						case "invalid_element":
							return axErrorInvalidUIElement
						case "permission":
							return axErrorAPIDisabled
						case "bad_range":
							*v = m.alloc(markedMockObject{kind: "string"})
							return 0
						}
					}
				case "AXSelectedTextMarkerRange":
					markers++
					if mode == "marker_changed" || markers == 2 && mode == "marker_changed_on_retry" {
						*v = m.alloc(markedMockObject{kind: "string", text: "different"})
						return 0
					}
					if mode == "marker_recovers" && markers == 2 {
						*v = m.api.cfRetain(state.marker)
						return 0
					}
				default:
					return m.copyAttributeValue(e, a, v)
				}
				if mode == "unsupported" {
					return axErrorAttrUnsupported
				}
				if mode == "null" {
					return axErrorSuccess
				}
				return axErrorNoValue
			}
			err := firstDirectRead(m.api, &state, func() error {
				_, role, err := classifyDirectElement(m.api, fresh.element, "revalidate", true)
				if err != nil {
					return err
				}
				fresh.directFinalRole = role
				return pasteSelection(m.api, state, &fresh, fresh.element)
			})
			defer releaseCFReferences(m.api, fresh.selection)
			switch mode {
			case "marker_only_gap":
				if err != nil || markers != 2 || ranges != 1 || !fresh.directSelectionGap {
					t.Fatal(ranges, markers, err)
				}
				return
			case "both_missing", "unsupported", "null", "marker_recovers":
				if err != nil || ranges != 2 || markers != 2 || !fresh.directSelectionGap || fresh.selection != state.selection || fresh.marker != state.marker {
					t.Fatalf("lost frozen evidence: ranges=%d markers=%d err=%v", ranges, markers, err)
				}
				return
			case "marker_changed", "marker_changed_on_retry":
				if !errors.Is(err, ErrSelectionChanged) || DeliveryDiagnostics(err).Reason != "marker_changed" {
					t.Fatal(err)
				}
			case "key", "click":
				if !errors.Is(err, errDirectInputChanged) {
					t.Fatal(err)
				}
			case "password":
				if !errors.Is(err, ErrSecureInput) || ranges != 0 {
					t.Fatal(err)
				}
			case "bad_range":
				if !errors.Is(err, ErrNotEditable) {
					t.Fatal(err)
				}
			case "invalid_element", "permission":
				if DeliveryDiagnostics(err).AXCode == 0 {
					t.Fatal(err)
				}
			}
			if err == nil {
				t.Fatal("accepted an unsafe selection gap")
			}
		})
	}
}

func TestStaticPasteChildGapRequiresStableLeafAndRoot(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sameRoot  bool
		sameLeaf  bool
		wantReads int
		wantErr   bool
	}{
		{name: "same child and active root rereads", sameRoot: true, sameLeaf: true, wantReads: 2},
		{name: "different active root rejects", sameRoot: false, sameLeaf: true, wantReads: 1, wantErr: true},
		{name: "different child rejects", sameRoot: true, sameLeaf: false, wantReads: 1, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMarkedMockAX("")
			root := m.newField(t, 0)
			m.objects[root.element] = markedMockObject{kind: "element", pid: m.pid, key: "static-root-one"}
			otherRoot := m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "static-root-two"})
			defer m.release(otherRoot)
			leaf := m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "static-leaf"})
			otherLeaf := m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "other-static-leaf"})
			defer releaseCFReferences(m.api, leaf, otherLeaf)
			frozen := m.alloc(markedMockObject{kind: "axvalue", rangeValue: nativeRange{location: 4, length: 2}})
			defer m.release(frozen)
			m.api.cfRetain = func(v uintptr) uintptr { m.refs[v]++; return v }
			m.api.eventCounter = func(int32, uint32) uint32 { return 0 }
			m.api.directDeadline = time.Now().Add(time.Second)
			state := snapshot{
				element: leaf, editableRoot: root.element, selection: frozen,
				directFinal: true, directFinalRoute: "pid_paste", directFinalStep: "before_post", directFinalRole: "editor",
				directFinalDeadline: m.api.directDeadline,
			}
			fresh := state
			fresh.selection = 0
			if !tc.sameRoot {
				fresh.editableRoot = otherRoot
			}
			if !tc.sameLeaf {
				fresh.element = otherLeaf
			}
			m.selectedRange = nativeRange{location: 4, length: 2}
			reads := 0
			m.api.copyAttributeValue = func(e, a uintptr, v *uintptr) int32 {
				if m.objects[a].text != "AXSelectedTextRange" {
					return m.copyAttributeValue(e, a, v)
				}
				reads++
				if reads == 1 {
					return axErrorNoValue
				}
				return m.copyAttributeValue(e, a, v)
			}
			err := firstDirectRead(m.api, &state, func() error {
				return pasteSelection(m.api, state, &fresh, fresh.editableRoot)
			})
			defer releaseCFReferences(m.api, fresh.selection)
			if reads != tc.wantReads || (err != nil) != tc.wantErr {
				t.Fatalf("reads=%d err=%v diagnostic=%+v", reads, err, DeliveryDiagnostics(err))
			}
			if tc.wantErr {
				if !errors.Is(err, ErrSelectionChanged) || DeliveryDiagnostics(err).Reason != "missing_selection" {
					t.Fatalf("expected missing selection rejection: %v", err)
				}
				return
			}
			if fresh.selection == 0 || fresh.selection == frozen || fresh.directRetryReadResult != "recovered" ||
				fresh.directSameLeaf != "yes" || fresh.directSameRoot != "yes" {
				t.Fatalf("fresh selection/identity not retained: state=%+v", fresh)
			}
		})
	}
}

func TestDirectPasteAdoptedRangeKeepsChangedRootHistory(t *testing.T) {
	m := newMarkedMockAX("")
	field := m.newField(t, 0)
	rootA := m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "root-a"})
	rootB := m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "root-b"})
	defer m.release(rootA)
	defer m.release(rootB)
	state := snapshot{
		element: field.element, directFinalRoot: rootA, directFinalRole: "editor", directPasteOnly: true,
		directPasteOnlyReasons: pasteOnlyRangeAdopted,
	}
	fresh := state
	fresh.directFinalRoot = rootB
	if samePasteEditor(m.api, &state, &fresh, fresh.element) {
		t.Fatal("same leaf with a changed root was accepted")
	}
	markDirectPasteOnly(&state, "control_changed")
	markDirectPasteOnly(&state, "range_adopted")
	if got := directPasteOnlyReason(state); got != "control_changed" || !samePasteEditor(m.api, &state, &state, state.element) {
		t.Fatalf("same live leaf after wrapper rebuild: reason=%q", got)
	}
	markDirectPasteOnly(&state, "root_required")
	if samePasteEditor(m.api, &state, &state, state.element) {
		t.Fatal("root_required paste-only state was accepted for gap retry")
	}
}

func TestIndependentCopyRequiresAnUntouchedLeaseAndFrozenEditor(t *testing.T) {
	pinned := snapshot{
		directFinal: true, verifyAX: true, directFinalStep: "borrow", directFinalRoute: "pid_paste",
		directFinalRole: "editor", element: 1, selection: 2, directGuard: &ClipboardGuard{},
	}
	if !canUseTextAfterCopy(pinned, errors.Join(errChangedBeforeClear, nil)) || !errors.Is(errChangedBeforeClear, ErrClipboardChanged) {
		t.Fatal("missing pre-clear evidence")
	}
	if canUseTextAfterCopy(pinned, ErrClipboardChanged) || canUseTextAfterCopy(pinned, ErrClipboardUnavailable) {
		t.Fatal("ambiguous or post-mutation failure granted another transport")
	}
	for name, mutate := range map[string]func(*snapshot){
		"external recovery": func(s *snapshot) { s.directGuard = s.directGuard.Recovery() },
		"stale ownership":   func(s *snapshot) { s.directGuard = nil },
		"old lease":         func(s *snapshot) { s.directFinalStep = "before_post" },
		"sent":              func(s *snapshot) { s.directFinalSent = true },
		"container":         func(s *snapshot) { s.directFinalRole = "container" },
		"root":              func(s *snapshot) { s.editableRoot = 5 },
		"missing selection": func(s *snapshot) { s.selection = 0 },
		"gap":               func(s *snapshot) { s.directSelectionGap = true },
		"rebase":            func(s *snapshot) { s.directInputRecheck = true },
		"empty only":        func(s *snapshot) { s.requireEmptyField = true },
	} {
		t.Run(name, func(t *testing.T) {
			s := pinned
			mutate(&s)
			if canUseTextAfterCopy(s, errChangedBeforeClear) {
				t.Fatal("unqualified fallback")
			}
		})
	}
}
