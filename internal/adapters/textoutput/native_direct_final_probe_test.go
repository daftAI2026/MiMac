//go:build darwin

package textoutput

import "fmt"
import (
	"errors"
	"testing"
	"time"
)

// directFinalAXEvidence reports only synthetic fixture attribute presence,
// primitive flags, AX role names, and setter capability. It never formats AXValue.
func directFinalAXEvidence(api *nativeAPI, element uintptr) string {
	parts := []string{
		"role=" + probeAXRole(api, element),
		probeAXAttribute(api, element, "AXIsEditable"),
		probeAXAttribute(api, element, "AXReadOnly"),
		probeAXAttribute(api, element, "AXEnabled"),
		probeAXAttribute(api, element, "AXFocused"),
		probeAXAttribute(api, element, "AXSelectedTextRange"),
		probeAXAttribute(api, element, "AXSelectedTextMarkerRange"),
		"AXValueSetter:" + probeAXSettable(api, element, "AXValue"),
		"AXSelectedTextSetter:" + probeAXSettable(api, element, "AXSelectedText"),
		"editableAncestor=" + probeAXEditableAncestor(api, element),
	}
	operation, err := hasTextOperation(api, element)
	parts = append(parts, fmt.Sprintf("AXTextOperation:%t(error=%v)", operation, err))
	return fmt.Sprint(parts)
}

func probeAXAttribute(api *nativeAPI, element uintptr, name string) string {
	value, err := api.optionalAttribute(element, name)
	if err != nil {
		return fmt.Sprintf("%s:error(%v)", name, err)
	}
	if value == 0 {
		return name + ":missing"
	}
	defer api.cfRelease(value)
	typeID := api.cfGetTypeID(value)
	switch {
	case typeID == api.cfBooleanGetTypeID():
		return fmt.Sprintf("%s:bool(%t)", name, api.cfBooleanGetValue(value) != 0)
	case typeID == api.cfStringGetTypeID():
		return name + ":string"
	case typeID == api.axElementGetTypeID():
		return name + ":element"
	default:
		return fmt.Sprintf("%s:present(type=%d)", name, typeID)
	}
}

func probeAXSettable(api *nativeAPI, element uintptr, name string) string {
	settable, known, err := api.attributeWritability(element, name)
	if err != nil {
		return fmt.Sprintf("error(%v)", err)
	}
	if !known {
		return "unknown"
	}
	if settable {
		return "true"
	}
	return "false"
}

func probeAXRole(api *nativeAPI, element uintptr) string {
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return "error(" + err.Error() + ")"
	}
	defer api.cfRelease(role)
	for _, name := range []string{
		"AXTextField", "AXTextArea", "AXTextView", "AXSearchField", "AXComboBox",
		"AXWebArea", "AXGroup", "AXScrollArea", "AXWindow", "AXStaticText", "AXUnknown",
	} {
		if api.stringEquals(role, name) {
			return name
		}
	}
	return "other"
}

func probeAXEditableAncestor(api *nativeAPI, element uintptr) string {
	root, err := api.optionalAttribute(element, "AXEditableAncestor")
	if err != nil {
		return "error(" + err.Error() + ")"
	}
	if root == 0 {
		return "missing"
	}
	defer api.cfRelease(root)
	return probeAXRole(api, root)
}

func TestFocusedDirectFinalElementWithRetriesTransientAXOnce(t *testing.T) {
	for _, code := range []int32{axErrorInvalidUIElement, axErrorCannotComplete} {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			calls := 0
			var limits []time.Duration
			element, pid, reads, triggerCode, err := focusedDirectFinalElementWith(300*time.Millisecond, func(remaining time.Duration) (uintptr, int32, error) {
				calls++
				limits = append(limits, remaining)
				if calls == 1 {
					return 0, 0, &axCallError{code: code, cause: ErrNativeAX}
				}
				return 41, 73, nil
			})
			if err != nil || element != 41 || pid != 73 || reads != 1 || triggerCode != code {
				t.Fatalf("retry result = (%d, %d, %d, %d, %v)", element, pid, reads, triggerCode, err)
			}
			if calls != 2 || len(limits) != 2 || limits[1] <= 0 || limits[1] > limits[0] {
				t.Fatalf("retry calls/limits = %d / %v", calls, limits)
			}
		})
	}
}

func TestFocusedDirectFinalElementWithStopsAfterOneRetry(t *testing.T) {
	const triggerCode = axErrorCannotComplete
	calls := 0
	element, pid, reads, code, err := focusedDirectFinalElementWith(300*time.Millisecond, func(time.Duration) (uintptr, int32, error) {
		calls++
		return 0, 0, &axCallError{code: triggerCode, cause: ErrNativeAX}
	})
	if err == nil || element != 0 || pid != 0 || reads != 1 || code != triggerCode || calls != 2 {
		t.Fatalf("failed retry result = (%d, %d, %d, %d, %v), calls=%d", element, pid, reads, code, err, calls)
	}
	var counted deliveryFocusRefetchCount
	if !errors.As(err, &counted) || counted.DeliveryFocusRefetches() != 1 {
		t.Fatalf("retry count missing: %v", err)
	}
	var coded interface{ DeliveryAXCode() int32 }
	if !errors.As(err, &coded) || coded.DeliveryAXCode() != triggerCode {
		t.Fatalf("trigger AX code missing: %v", err)
	}
}

func TestFocusedDirectFinalElementWithDoesNotRetryOtherAXCodes(t *testing.T) {
	calls := 0
	_, _, reads, code, err := focusedDirectFinalElementWith(300*time.Millisecond, func(time.Duration) (uintptr, int32, error) {
		calls++
		return 0, 0, &axCallError{code: axErrorAttrUnsupported, cause: ErrNativeAX}
	})
	if err == nil || calls != 1 || reads != 0 || code != 0 {
		t.Fatalf("non-retryable AX result = (%d, %d, %v), calls=%d", reads, code, err, calls)
	}
}
