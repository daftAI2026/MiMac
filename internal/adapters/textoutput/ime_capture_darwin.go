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

func (systemNative) sameIMEFocus(a, b snapshot) bool {
	api, err := loadNativeAPI()
	return err == nil && a.processID == b.processID && a.processStart != 0 &&
		a.processStart == b.processStart && a.window != 0 && b.window != 0 &&
		api.cfEqual(a.window, b.window) != 0 && a.element != 0 && b.element != 0 &&
		api.cfEqual(a.element, b.element) != 0 && ((a.selection == 0 && b.selection == 0 && b.pasteText) ||
		(a.selection != 0 && b.selection != 0 && api.cfEqual(a.selection, b.selection) != 0))
}
