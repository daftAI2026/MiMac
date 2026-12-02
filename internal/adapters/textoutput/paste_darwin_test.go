//go:build darwin

package textoutput

import (
	"errors"
	"testing"
)

func TestPasteEligibilityRequiresPositiveEditabilityAndUnsupportedSetter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		role      string
		editable  uintptr
		selected  int32
		value     int32
		secure    bool
		wantError error
	}{
		{name: "editable field and unsupported selector", role: "AXTextField", editable: 1, selected: axErrorAttrUnsupported},
		{name: "explicit editable area and unknown value", role: "AXTextArea", editable: 1, selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported},
		{name: "read only", role: "AXTextArea", editable: 2, selected: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "uncertain editability", role: "AXTextArea", selected: axErrorAttrUnsupported, value: axErrorAttrUnsupported, wantError: ErrNotEditable},
		{name: "other control", role: "AXButton", editable: 1, selected: axErrorAttrUnsupported, wantError: ErrNotEditable},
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
					if strings[a] == strings[b] {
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
				copyAttributeValue: func(_, attribute uintptr, value *uintptr) int32 {
					switch strings[attribute] {
					case "AXRole":
						*value = str(tc.role)
					case "AXIsEditable":
						*value = tc.editable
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
