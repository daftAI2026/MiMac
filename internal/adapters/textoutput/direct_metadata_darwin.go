//go:build darwin

package textoutput

import (
	"slices"
	"unsafe"
)

// Only metadata shared by the safety and role checks belongs here. Focus identity,
// selection, window, editable ancestor and document reads stay independent.
var directNodeNames = [...]string{
	"AXSubrole", "AXRole", "AXContainsProtectedContent", "AXParent",
	"AXIsEditable", "AXReadOnly", "AXEnabled", "AXFocused",
}

type directMetadata struct {
	paths []verifiedAXPath
	names uintptr
	nodes map[uintptr]uintptr
}

// A view lives only for the synchronous validation of one focus or anchor.
// Never carry AX evidence across a refetch, a handoff or a pasteboard change.
func (api *nativeAPI) observeDirectMetadata() func() {
	if !api.directMetadataEnabled || api.metadata != nil {
		return func() {}
	}
	m := &directMetadata{nodes: make(map[uintptr]uintptr)}
	api.metadata = m
	return func() {
		api.metadata = nil
		for node, values := range m.nodes {
			releaseCFReferences(api, node, values)
		}
		releaseCFReferences(api, m.names)
	}
}

func (m *directMetadata) attribute(api *nativeAPI, element uintptr, index int) (uintptr, int32, error) {
	if m.names == 0 {
		m.names = api.cfArrayCreateMutable(0, int64(len(directNodeNames)), api.arrayCallbacks)
		if m.names == 0 {
			return 0, 0, ErrNativeUnavailable
		}
		for _, name := range directNodeNames {
			attr, err := api.makeString(name)
			if err != nil {
				api.cfRelease(m.names)
				m.names = 0
				return 0, 0, err
			}
			api.cfArrayAppendValue(m.names, attr)
			api.cfRelease(attr)
		}
	}
	values, ok := m.nodes[element]
	if !ok {
		code := api.copyMultiple(element, m.names, 0, &values)
		if code != axErrorSuccess {
			releaseCFReferences(api, values)
			if code != axErrorNotImplemented {
				return 0, code, nativeAXError("copy node metadata", code)
			}
			values = 0
		} else if values == 0 || api.cfGetTypeID(values) != api.cfArrayGetTypeID() || api.cfArrayGetCount(values) != int64(len(directNodeNames)) {
			releaseCFReferences(api, values)
			return 0, 0, ErrInvalidTarget
		}
		m.nodes[api.cfRetain(element)] = values
	}
	if values == 0 {
		return api.singleAttribute(element, directNodeNames[index])
	}
	value := api.cfArrayGetValueAtIndex(values, int64(index))
	if value == 0 {
		return 0, 0, ErrInvalidTarget
	}
	kind := api.cfGetTypeID(value)
	if kind == api.cfNullGetTypeID() {
		return 0, axNullSlot, nil
	}
	if kind == api.axValueGetTypeID() {
		const axErrorType = 5
		var code int32
		if api.axValueGetType(value) != axErrorType || api.axValueGetValue(value, axErrorType, unsafe.Pointer(&code)) == 0 || code == axErrorSuccess {
			return 0, 0, ErrInvalidTarget
		}
		if code == axErrorAttrUnsupported || code == axErrorNoValue {
			return 0, code, nil
		}
		return 0, code, nativeAXError("copy "+directNodeNames[index], code)
	}
	return api.cfRetain(value), 0, nil
}

func (api *nativeAPI) optionalAttribute(element uintptr, name string) (value uintptr, err error) {
	value, _, err = api.attributeSource(element, name)
	return value, err
}

// axNullSlot is a local sentinel, never a public native error. Neither it
// nor a successful read with a null reference proves unsupported/no-value.
const axNullSlot int32 = -5

func (api *nativeAPI) attributeSource(element uintptr, name string) (value uintptr, source int32, err error) {
	defer func() {
		err = directNodeError(element, err)
		if err == ErrInvalidTarget {
			switch name {
			case "AXParent":
				err = rejectDelivery(ErrProtectionUnknown, "", "", "path_invalid")
			case "AXRole", "AXSubrole", "AXContainsProtectedContent":
				err = rejectDelivery(ErrProtectionUnknown, "", "", "protection_invalid")
			case "AXEnabled", "AXIsEditable", "AXReadOnly", "AXFocused":
				err = rejectDelivery(ErrInvalidTarget, "", "", "invalid_attribute")
			}
		}
	}()
	if api.metadata != nil {
		if index := slices.Index(directNodeNames[:], name); index >= 0 {
			return api.metadata.attribute(api, element, index)
		}
	}
	return api.singleAttribute(element, name)
}
