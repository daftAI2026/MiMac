// [INPUT] Container and active editor evidence.
// [OUTPUT] Root-bound paste policy.
// [POS] Direct paste preflight.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import "errors"

// Only a direct PID paste may bridge an explicitly editable wrapper with
// missing protection metadata. The independently focused editor must be on
// the actual parent chain, not just another live control in the same window.
func constrainContainerPaste(api *nativeAPI, s *snapshot, prior uintptr, stage string) (err error) {
	leaf, root := s.element, s.directFinalRoot
	missing := rejectDelivery(ErrProtectionUnknown, stage, "container", "protection_missing")
	if !s.directFinal || !s.verifyAX || s.window == 0 || s.processID <= 0 || s.marker != 0 || s.unicodeText {
		return missing
	}
	defer func() {
		// A failed proof must never turn into ordinary lost-focus recovery.
		if err != nil && !errors.Is(err, ErrSecureInput) && !errors.Is(err, ErrProtectionUnknown) {
			err = errors.Join(err, missing)
		}
	}()
	if root == 0 || api.cfEqual(leaf, root) != 0 || prior != 0 && api.cfEqual(prior, root) == 0 {
		return missing
	}
	editor, err := editorRole(api, leaf)
	if err != nil {
		return err
	}
	if editor {
		return missing
	}
	editable, _, err := api.deliveryBooleanAttribute(leaf, "AXIsEditable")
	if err != nil {
		return err
	}
	if !editable {
		return missing
	}
	v, source, err := api.attributeSource(leaf, "AXContainsProtectedContent")
	if err != nil {
		return err
	}
	if v != 0 {
		defer api.cfRelease(v)
		if api.cfGetTypeID(v) != api.cfBooleanGetTypeID() {
			return rejectDelivery(ErrProtectionUnknown, stage, "container", "protection_invalid")
		}
		if api.cfBooleanGetValue(v) != 0 {
			return rejectDelivery(ErrSecureInput, stage, "container", "protected_content")
		}
	} else if source != axErrorAttrUnsupported && source != axErrorNoValue {
		return missing
	}
	if _, _, err = classifyDirectElement(api, leaf, stage, true); err != nil {
		return err
	}
	if err = checkResponderWindow(api, leaf, s.window); err != nil {
		return err
	}
	if err = verifyWindowAncestor(api, leaf, root); err != nil {
		return err
	}
	if err = checkResponderWindow(api, root, s.window); err != nil {
		return err
	}
	var pid int32
	if code := api.getPID(root, &pid); code != 0 {
		return nativeAXError("get editor PID", code)
	}
	if pid != s.processID {
		return missing
	}
	_, kind, err := classifyDirectElement(api, root, stage, true)
	if err != nil {
		return err
	}
	if kind != "editor" {
		return missing
	}
	for _, name := range []string{"AXFocused", "AXIsEditable", "AXContainsProtectedContent"} {
		value, known, err := api.deliveryBooleanAttribute(root, name)
		if err != nil {
			return err
		}
		if !known || value != (name != "AXContainsProtectedContent") {
			return missing
		}
	}
	s.directRequiresRoot = true
	markDirectPasteOnly(s, "root_required")
	s.pasteText = true
	s.directFinalRole = "container"
	s.directFinalReason = "protection_missing"
	return nil
}

// Recheck on every responder observation, including a newly editable wrapper
// that was opaque at capture. A prior constraint can only become stricter.
func validateContainerPaste(api *nativeAPI, state, fresh *snapshot) error {
	if state.directRequiresRoot {
		if fresh.directFinalRole != "container" || state.directFinalRoot == 0 {
			return rejectDelivery(ErrProtectionUnknown, "revalidate", "container", "protection_missing")
		}
		return constrainContainerPaste(api, fresh, state.directFinalRoot, "revalidate")
	}
	if fresh.directFinalRole != "container" {
		return nil
	}
	editable, _, err := api.deliveryBooleanAttribute(fresh.element, "AXIsEditable")
	if err != nil || !editable {
		return err
	}
	_, known, err := api.deliveryBooleanAttribute(fresh.element, "AXContainsProtectedContent")
	if err != nil || known {
		return err
	}
	if state.pasteEditor() == 0 {
		return rejectDelivery(ErrProtectionUnknown, "revalidate", "container", "protection_missing")
	}
	return constrainContainerPaste(api, fresh, state.pasteEditor(), "revalidate")
}
