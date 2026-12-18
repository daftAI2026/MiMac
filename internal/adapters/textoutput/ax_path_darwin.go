package textoutput

import "time"

// Readback, IME and retention have no send deadline. Bound both the retained
// references and the number of native reads even for an endless parent chain.
const maxUntimedAXNodes = 256

type verifiedAXPath struct {
	nodes []uintptr // retained by the enclosing metadata observation
	paste bool
}

func (api *nativeAPI) axIndex(nodes []uintptr, node uintptr) int {
	for i, n := range nodes {
		if n == node || api.cfEqual(n, node) != 0 {
			return i
		}
	}
	return -1
}

// Only successful protection walks are reusable. Retention has a stateful
// evidence collector and must visit every node. Window-only walks prove
// membership and never populate this cache.
func (api *nativeAPI) verifiedTail(node uintptr, paste, ancestor bool) []uintptr {
	if api.metadata == nil {
		return nil
	}
	for _, path := range api.metadata.paths {
		if paste && !path.paste {
			continue
		}
		i := api.axIndex(path.nodes, node)
		// A previous leaf was not checked as an actionable ancestor.
		if i >= 0 && !(paste && ancestor && i == 0) {
			return path.nodes[i:]
		}
	}
	return nil
}

func verifyWindowAncestor(api *nativeAPI, element, window uintptr) error {
	if window == 0 {
		return ErrFocusedWindowChanged
	}
	return api.walkAXParents(element, window, false, nil)
}

func (api *nativeAPI) validateProtectionPath(element uintptr, paste bool, evidence protectionEvidence) error {
	if secureEventInputEnabled(api) {
		return rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	return api.walkAXParents(element, 0, paste, evidence)
}

func (api *nativeAPI) walkAXParents(element, window uintptr, paste bool, evidence protectionEvidence) error {
	defer api.observeDirectMetadata()()
	if element == 0 {
		return rejectDelivery(ErrProtectionUnknown, "", "", "path_invalid")
	}
	nodes := []uintptr{element}
	defer func() { releaseCFReferences(api, nodes[1:]...) }()
	for {
		if err := checkDirectFinalBudget(api); err != nil {
			return err
		}
		depth := len(nodes)
		if api.directDeadline.IsZero() && depth > maxUntimedAXNodes {
			return rejectDelivery(ErrProtectionUnknown, "", "", "path_limit")
		}
		node := nodes[depth-1]
		if api.axIndex(nodes[:depth-1], node) >= 0 {
			return rejectDelivery(ErrProtectionUnknown, "", "", "path_cycle")
		}
		api.observeAXDepth(depth)
		if window != 0 && api.cfEqual(node, window) != 0 {
			return checkDirectFinalBudget(api)
		}
		if evidence == nil {
			if tail := api.verifiedTail(node, paste, depth > 1); len(tail) > 0 {
				if api.directDeadline.IsZero() && depth-1+len(tail) > maxUntimedAXNodes {
					return rejectDelivery(ErrProtectionUnknown, "", "", "path_limit")
				}
				for _, prev := range nodes[:depth-1] {
					if api.axIndex(tail, prev) >= 0 {
						return rejectDelivery(ErrProtectionUnknown, "", "", "path_cycle")
					}
				}
				if node != tail[0] && !api.directDeadline.IsZero() {
					if code := api.setMessagingTimeout(node, float32(time.Until(api.directDeadline).Seconds())); code != 0 {
						return nativeAXError("set ancestor timeout", code)
					}
				}
				api.observeAXDepth(depth - 1 + len(tail))
				matrixAXEvent(axTailHit, 1)
				if window != 0 && api.axIndex(tail, window) < 0 {
					return ErrFocusedWindowChanged
				}
				return checkDirectFinalBudget(api)
			}
		}
		if window == 0 {
			protected, err := api.readNodeProtection(node, evidence)
			if err != nil {
				return err
			}
			if protected {
				return rejectDelivery(ErrProtectionUnknown, "", "", "protection_missing")
			}
			if paste && depth > 1 {
				if err := checkPasteAncestor(api, node); err != nil {
					return err
				}
			}
		}
		parent, err := api.optionalAttribute(node, "AXParent")
		if err != nil {
			return err
		}
		if parent == 0 {
			if err := checkDirectFinalBudget(api); err != nil {
				return err
			}
			if window != 0 {
				return ErrFocusedWindowChanged
			}
			if evidence == nil && api.metadata != nil {
				api.metadata.paths = append(api.metadata.paths, verifiedAXPath{nodes, paste})
			}
			return nil
		}
		nodes = append(nodes, parent)
		if api.axElementGetTypeID != nil && api.cfGetTypeID(parent) != api.axElementGetTypeID() {
			return rejectDelivery(ErrProtectionUnknown, "", "", "path_invalid")
		}
	}
}
