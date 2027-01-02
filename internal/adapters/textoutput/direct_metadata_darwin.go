//go:build darwin

// [INPUT] Scoped AXUIElement references within one synchronous direct-final validation.
// [OUTPUT] Single-IPC CopyMultiple batches for nodes, focused leaves, web field metadata and app anchors.
// [POS] Direct-final AX batching; never carries evidence across refetches or pasteboard writes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"slices"
	"unsafe"
)

// Only metadata shared by the safety and role checks belongs to ancestor nodes.
// Focused leaves add window, editable ancestor and one-shot selection slots;
// application anchors add window, frontmost and optional focus in one fresh IPC.
var directNodeNames = [...]string{
	"AXSubrole", "AXRole", "AXContainsProtectedContent", "AXParent",
	"AXIsEditable", "AXReadOnly", "AXEnabled", "AXFocused",
}

var directLeafNames = [...]string{
	"AXSubrole", "AXRole", "AXContainsProtectedContent", "AXParent",
	"AXIsEditable", "AXReadOnly", "AXEnabled", "AXFocused",
	"AXWindow", "AXEditableAncestor", "AXSelectedTextRange",
	"AXSelectedTextMarkerRange",
}

// A paste check without an AX marker can use the same IPC for slot metadata.
// Other operations keep the original leaf batch.
var directWebLeafNames = append(directLeafNames[:directLeafSelectedMarkerIndex:directLeafSelectedMarkerIndex],
	"AXDOMIdentifier", "AXPosition", "AXSize")

var directAppNames = [...]string{
	"AXSubrole", "AXRole", "AXContainsProtectedContent", "AXParent",
	"AXIsEditable", "AXReadOnly", "AXEnabled", "AXFocused",
	"AXFocusedWindow", "AXFrontmost", "AXFocusedUIElement",
}

const (
	directLeafRoleIndex             = 1
	directLeafParentIndex           = 3
	directLeafWindowIndex           = 8
	directLeafEditableAncestorIndex = 9
	directLeafSelectedRangeIndex    = 10
	directLeafIdentifierIndex       = 11
	directLeafPositionIndex         = 12
	directLeafSizeIndex             = 13
	directLeafSelectedMarkerIndex   = 11

	directAppFocusedWindowIndex = 8
	directAppFrontmostIndex     = 9
	directAppFocusedElemIndex   = 10
)

type directMetadata struct {
	paths      []verifiedAXPath
	names      uintptr
	leafNames  uintptr
	leafWeb    uintptr
	leafMarker uintptr
	appNames   uintptr
	appFocus   uintptr
	nodes      map[uintptr]uintptr
	leaf       uintptr
	leafValues uintptr
	leafCount  int64
	rangeUsed  bool
	markerUsed bool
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
		m.release(api)
	}
}

func (m *directMetadata) release(api *nativeAPI) {
	for node, values := range m.nodes {
		releaseCFReferences(api, node, values)
	}
	releaseCFReferences(api, m.leaf, m.leafValues, m.names, m.leafNames, m.leafWeb, m.leafMarker, m.appNames, m.appFocus)
}

// A fallback inside an observation must not inherit any earlier node, path
// or selection evidence. Keep the original scope's ownership of cleanup.
func (api *nativeAPI) resetDirectMetadata() {
	if m := api.metadata; m != nil {
		m.release(api)
		*m = directMetadata{nodes: make(map[uintptr]uintptr)}
	}
}

func makeDirectAttrArray(api *nativeAPI, names []string) (uintptr, error) {
	arr := api.cfArrayCreateMutable(0, int64(len(names)), api.arrayCallbacks)
	if arr == 0 {
		return 0, ErrNativeUnavailable
	}
	for _, name := range names {
		attr, err := api.makeString(name)
		if err != nil {
			api.cfRelease(arr)
			return 0, err
		}
		api.cfArrayAppendValue(arr, attr)
		api.cfRelease(attr)
	}
	return arr, nil
}

func (m *directMetadata) lookupNode(api *nativeAPI, element uintptr) (uintptr, bool) {
	if values, ok := m.nodes[element]; ok {
		return values, true
	}
	if api.cfEqual != nil {
		for node, values := range m.nodes {
			if api.cfEqual(node, element) != 0 {
				return values, true
			}
		}
	}
	return 0, false
}

func (m *directMetadata) matchesLeaf(api *nativeAPI, element uintptr) bool {
	return m.leaf != 0 && m.leafValues != 0 && (m.leaf == element || (api.cfEqual != nil && api.cfEqual(m.leaf, element) != 0))
}

func extractDirectSlot(api *nativeAPI, values uintptr, index int, attrName string) (uintptr, int32, error) {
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
		if api.axValueGetType(value) == axErrorType {
			var code int32
			if api.axValueGetValue(value, axErrorType, unsafe.Pointer(&code)) == 0 || code == axErrorSuccess {
				return 0, 0, ErrInvalidTarget
			}
			if code == axErrorAttrUnsupported || code == axErrorNoValue {
				return 0, code, nil
			}
			return 0, code, nativeAXError("copy "+attrName, code)
		}
		if attrName == "AXSelectedTextRange" {
			return api.cfRetain(value), 0, nil
		}
		return 0, 0, ErrInvalidTarget
	}
	return api.cfRetain(value), 0, nil
}

// prefetchDirectLeaf fetches all focused-leaf metadata, window, editable ancestor
// and one-shot selection attributes in a single AXUIElementCopyMultipleAttributeValues
// IPC. Selection slots are consumed once so gap retries always perform a fresh read.
func (api *nativeAPI) prefetchDirectLeaf(element uintptr, includeMarker bool) error {
	return api.prefetchLeafBatch(element, includeMarker, false)
}

func (api *nativeAPI) prefetchLeafBatch(element uintptr, includeMarker, web bool) error {
	m := api.metadata
	if m == nil || !api.directMetadataEnabled || api.copyMultiple == nil || element == 0 {
		return nil
	}
	names := directLeafNames[:directLeafSelectedMarkerIndex]
	slot := &m.leafNames
	if includeMarker {
		names = directLeafNames[:]
		slot = &m.leafMarker
	} else if web {
		names = directWebLeafNames
		slot = &m.leafWeb
	}
	if *slot == 0 {
		arr, err := makeDirectAttrArray(api, names)
		if err != nil {
			return err
		}
		*slot = arr
	}
	var values uintptr
	code := api.copyMultiple(element, *slot, 0, &values)
	if code != axErrorSuccess {
		releaseCFReferences(api, values)
		if code == axErrorNotImplemented {
			return nil
		}
		return nativeAXError("copy leaf metadata", code)
	}
	if values == 0 || api.cfGetTypeID(values) != api.cfArrayGetTypeID() || api.cfArrayGetCount(values) != int64(len(names)) {
		releaseCFReferences(api, values)
		return ErrInvalidTarget
	}
	releaseCFReferences(api, m.leaf, m.leafValues)
	m.leaf = api.cfRetain(element)
	m.leafValues = values
	m.leafCount = int64(len(names))
	m.rangeUsed = false
	m.markerUsed = false
	if _, exists := m.lookupNode(api, element); !exists {
		m.nodes[api.cfRetain(element)] = api.cfRetain(values)
	}
	return nil
}

// readDirectAppBatch executes one fresh AXUIElementCopyMultipleAttributeValues IPC
// on an AXApplication root. It never serves stale window/focus/frontmost values
// from cache, while sharing the root's protection metadata with the active observation.
func (api *nativeAPI) readDirectAppBatch(root uintptr, includeFocus bool) (window uintptr, frontmost bool, frontKnown bool, focused uintptr, usedBatch bool, err error) {
	if !api.directMetadataEnabled || api.copyMultiple == nil || root == 0 {
		return 0, false, false, 0, false, nil
	}
	names := directAppNames[:directAppFocusedElemIndex]
	if includeFocus {
		names = directAppNames[:]
	}
	var arr uintptr
	var releaseArr bool
	if m := api.metadata; m != nil {
		slot := &m.appNames
		if includeFocus {
			slot = &m.appFocus
		}
		if *slot == 0 {
			built, buildErr := makeDirectAttrArray(api, names)
			if buildErr != nil {
				return 0, false, false, 0, false, buildErr
			}
			*slot = built
		}
		arr = *slot
	} else {
		built, buildErr := makeDirectAttrArray(api, names)
		if buildErr != nil {
			return 0, false, false, 0, false, buildErr
		}
		arr = built
		releaseArr = true
	}
	if releaseArr {
		defer api.cfRelease(arr)
	}

	var values uintptr
	code := api.copyMultiple(root, arr, 0, &values)
	if code != axErrorSuccess {
		releaseCFReferences(api, values)
		if code == axErrorNotImplemented {
			return 0, false, false, 0, false, nil
		}
		return 0, false, false, 0, true, nativeAXError("copy application metadata", code)
	}
	if values == 0 || api.cfGetTypeID(values) != api.cfArrayGetTypeID() || api.cfArrayGetCount(values) != int64(len(names)) {
		releaseCFReferences(api, values)
		return 0, false, false, 0, true, ErrInvalidTarget
	}
	defer api.cfRelease(values)

	// Share root's fresh protection metadata with the active observation so
	// secureState(root) and ancestor walks do not re-query the application root.
	if m := api.metadata; m != nil {
		if old, ok := m.nodes[root]; ok {
			api.cfRelease(old)
			m.nodes[root] = api.cfRetain(values)
		} else {
			m.nodes[api.cfRetain(root)] = api.cfRetain(values)
		}
	}

	winVal, winCode, winErr := extractDirectSlot(api, values, directAppFocusedWindowIndex, "AXFocusedWindow")
	if winErr != nil {
		return 0, false, false, 0, true, winErr
	}
	if winVal == 0 {
		if winCode == axErrorAttrUnsupported || winCode == axErrorNoValue {
			return 0, false, false, 0, true, &axCallError{code: winCode, cause: ErrNoFocusedElement}
		}
		return 0, false, false, 0, true, ErrNoFocusedElement
	}

	frontVal, _, frontErr := extractDirectSlot(api, values, directAppFrontmostIndex, "AXFrontmost")
	if frontErr != nil {
		api.cfRelease(winVal)
		return 0, false, false, 0, true, frontErr
	}
	if frontVal != 0 {
		if api.cfGetTypeID(frontVal) != api.cfBooleanGetTypeID() {
			releaseCFReferences(api, winVal, frontVal)
			return 0, false, false, 0, true, rejectDelivery(ErrInvalidTarget, "", "", "invalid_attribute")
		}
		frontmost = api.cfBooleanGetValue(frontVal) != 0
		frontKnown = true
		api.cfRelease(frontVal)
	}

	if includeFocus {
		focVal, focCode, focErr := extractDirectSlot(api, values, directAppFocusedElemIndex, "AXFocusedUIElement")
		if focErr != nil && !IsTransientFocusError(focErr) {
			// HIServices returns internal redirect errors (such as -25238 for
			// out-of-process WebContent elements) inside CopyMultiple slots instead
			// of chasing the remote token. Fall back to a single-attribute read for
			// focus while keeping the batch's window, frontmost and root metadata.
			focVal, focCode, focErr = api.singleAttribute(root, "AXFocusedUIElement")
		}
		if focErr != nil {
			api.cfRelease(winVal)
			return 0, false, false, 0, true, focErr
		}
		if focVal == 0 {
			api.cfRelease(winVal)
			return 0, false, false, 0, true, &axCallError{code: focCode, cause: ErrNoFocusedElement}
		}
		focused = focVal
	}
	return winVal, frontmost, frontKnown, focused, true, nil
}

func (m *directMetadata) attribute(api *nativeAPI, element uintptr, index int) (uintptr, int32, error) {
	if m.names == 0 {
		arr, err := makeDirectAttrArray(api, directNodeNames[:])
		if err != nil {
			return 0, 0, err
		}
		m.names = arr
	}
	values, ok := m.lookupNode(api, element)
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
	return extractDirectSlot(api, values, index, directNodeNames[index])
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
	if m := api.metadata; m != nil {
		if index := slices.Index(directNodeNames[:], name); index >= 0 {
			return m.attribute(api, element, index)
		}
		if m.matchesLeaf(api, element) {
			switch name {
			case "AXWindow":
				return extractDirectSlot(api, m.leafValues, directLeafWindowIndex, name)
			case "AXEditableAncestor":
				return extractDirectSlot(api, m.leafValues, directLeafEditableAncestorIndex, name)
			case "AXSelectedTextRange":
				if !m.rangeUsed {
					m.rangeUsed = true
					return extractDirectSlot(api, m.leafValues, directLeafSelectedRangeIndex, name)
				}
			case "AXSelectedTextMarkerRange":
				if !m.markerUsed && m.leafCount == int64(len(directLeafNames)) {
					m.markerUsed = true
					return extractDirectSlot(api, m.leafValues, directLeafSelectedMarkerIndex, name)
				}
			}
		}
	}
	return api.singleAttribute(element, name)
}
