//go:build darwin

// [INPUT] One direct paste and two independent, protected AX leaf observations.
// [OUTPUT] Eligibility to follow one invalidated, named web field in place.
// [POS] Direct paste responder validation before the only send.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"math"
	"strings"
	"unsafe"
)

func webFieldLeaf(api *nativeAPI, s *snapshot) bool {
	return s.directFinalRole == "editor" && s.element != 0 && s.editableRoot == 0 && !s.directRequiresRoot &&
		(s.directFinalRoot == 0 || api.cfEqual(s.directFinalRoot, s.element) != 0)
}

// Only use the leaf batch that was already fetched for this observation.
// A missing optional attribute must not start another IPC or reject an
// otherwise valid same-element paste.
func webFieldObservation(api *nativeAPI, s *snapshot) (webPasteSlot, uintptr) {
	m := api.metadata
	if m == nil || !m.matchesLeaf(api, s.element) || m.leafCount <= directLeafSizeIndex || !webFieldLeaf(api, s) {
		return webPasteSlot{}, 0
	}
	get := func(index int) uintptr { return api.cfArrayGetValueAtIndex(m.leafValues, int64(index)) }
	id, ok := nativeStringValue(api, get(directLeafIdentifierIndex))
	if !ok || strings.TrimSpace(id) == "" {
		return webPasteSlot{}, 0
	}
	role, ok := nativeStringValue(api, get(directLeafRoleIndex))
	if !ok || (role != "AXTextField" && role != "AXTextArea") {
		return webPasteSlot{}, 0
	}
	parent := get(directLeafParentIndex)
	if parent == 0 || api.cfGetTypeID(parent) != api.axElementGetTypeID() {
		return webPasteSlot{}, 0
	}
	slot := webPasteSlot{id: id, role: role}
	read := func(v uintptr, kind uint32, pair *[2]float64) bool {
		if v == 0 || api.cfGetTypeID(v) != api.axValueGetTypeID() || api.axValueGetType(v) != kind ||
			api.axValueGetValue(v, kind, unsafe.Pointer(pair)) == 0 {
			return false
		}
		for _, n := range pair {
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return false
			}
		}
		return true
	}
	const point, size = 1, 2 // kAXValueCGPointType and kAXValueCGSizeType
	if !read(get(directLeafPositionIndex), point, &slot.position) || !read(get(directLeafSizeIndex), size, &slot.size) ||
		slot.size[0] <= 0 || slot.size[1] <= 0 {
		return webPasteSlot{}, 0
	}
	return slot, parent
}

func bindWebPasteSlot(api *nativeAPI, s *snapshot) {
	if s.selection == 0 || s.marker != 0 || s.requireEmptyField || s.directSelectionGap || s.directPasteOnlyReasons&^pasteOnlyRangeAdopted != 0 {
		return
	}
	slot, parent := webFieldObservation(api, s)
	if parent == 0 {
		return
	}
	if s.directParentHint == 0 {
		s.directParentHint = api.cfRetain(parent)
	}
	if api.cfEqual(parent, s.directParentHint) != 0 {
		s.directWebSlot = &slot
	}
}

func matchesWebPasteSlot(api *nativeAPI, original, current *snapshot) bool {
	if original.directWebSlot == nil || original.directParentHint == 0 || !original.directFinal || original.directFinalRoute != "pid_paste" ||
		(original.directFinalStep != "before_borrow" && original.directFinalStep != "before_post") ||
		original.selection == 0 || original.marker != 0 || original.requireEmptyField || original.directInputRecheck ||
		original.directClicked || original.directFinalSent || original.directGuard != nil && original.directGuard.strict ||
		api.eventCounter == nil || original.directInput != api.directInput || (original.directFinalRoot == 0) != (current.directFinalRoot == 0) {
		return false
	}
	// AX can still report the old leaf at the clipboard boundary. If its
	// caret was missing then, only a live range on the replacement can
	// complete this transaction. Never infer the extent of a highlight.
	if original.directSelectionGap {
		before, ok := readNativeRange(api, original.selection)
		if original.directFinalStep != "before_post" || !ok || before.location < 0 || before.length != 0 {
			return false
		}
	}
	slot, parent := webFieldObservation(api, current)
	if parent == 0 || slot != *original.directWebSlot || api.cfEqual(parent, original.directParentHint) == 0 {
		return false
	}
	// Require a surviving field group. A window, document or unrelated new
	// wrapper cannot vouch for the field, even if it reuses the same HTML ID.
	node, ok := api.metadata.lookupNode(api, parent)
	if !ok || node == 0 {
		return false
	}
	role := api.cfArrayGetValueAtIndex(node, directLeafRoleIndex)
	return role != 0 && api.cfGetTypeID(role) == api.cfStringGetTypeID() && api.stringEquals(role, "AXGroup")
}
