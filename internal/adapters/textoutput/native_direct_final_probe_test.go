//go:build darwin

package textoutput

import "fmt"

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
		"AXValue:" + probeAXAttribute(api, element, "AXValue"),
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
