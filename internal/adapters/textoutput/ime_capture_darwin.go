//go:build darwin

package textoutput

func validateIMECaptureElement(api *nativeAPI, element uintptr) error {
	if err := api.secureState(element); err != nil {
		return err
	}
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return err
	}
	defer api.cfRelease(role)
	switch {
	case api.stringEquals(role, "AXTextField"), api.stringEquals(role, "AXTextArea"):
		return nil
	case api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXGroup"),
		api.stringEquals(role, "AXScrollArea"), api.stringEquals(role, "AXUnknown"):
		if editable, err := api.editableAttribute(element); err != nil {
			return err
		} else if editable {
			return nil
		}
	}
	return ErrNotEditable
}

func hasIMECaptureField(api *nativeAPI, state snapshot) bool {
	textRole, err := editorRole(api, state.element)
	if err != nil {
		return false
	}
	if textRole {
		return true
	}
	if state.selection == 0 && state.marker == 0 {
		return false
	}
	editable, err := api.editableAttribute(state.element)
	return err == nil && editable
}

func (systemNative) sameIMEFocus(a, b snapshot) bool {
	api, err := loadNativeAPI()
	return err == nil && a.processID == b.processID && a.processStart != 0 &&
		a.processStart == b.processStart && a.window != 0 && b.window != 0 &&
		api.cfEqual(a.window, b.window) != 0 && a.element != 0 && b.element != 0 &&
		api.cfEqual(a.element, b.element) != 0 && ((a.selection == 0 && b.selection == 0 && b.pasteText) ||
		(a.selection != 0 && b.selection != 0 && api.cfEqual(a.selection, b.selection) != 0))
}

func (systemNative) captureIMEOriginalEditor(saved snapshot) relayEditor {
	editor, _ := captureRelayEditor(saved.processID)
	if editor == nil {
		return nil
	}
	field, ok := editor.(*axRelayEditor)
	if !ok || saved.window == 0 || saved.element == 0 || field.pid != saved.processID || field.processStart != saved.processStart ||
		field.api.cfEqual(field.window, saved.window) == 0 || field.api.cfEqual(field.element, saved.element) == 0 {
		editor.close()
		return nil
	}
	field.enableHandoff()
	return editor
}
