//go:build darwin

package textoutput

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

const finalTargetLifetime = 5 * time.Second

var errContainerOnly = fmt.Errorf("%w: focused AX container has no editor evidence", ErrNotEditable)

func editorRole(api *nativeAPI, element uintptr) (textRole bool, err error) {
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return false, err
	}
	defer api.cfRelease(role)
	switch {
	case api.cfGetTypeID(role) != api.cfStringGetTypeID():
		return false, ErrNotEditable
	case api.stringEquals(role, "AXTextField"), api.stringEquals(role, "AXTextArea"),
		api.stringEquals(role, "AXTextView"), api.stringEquals(role, "AXSearchField"),
		api.stringEquals(role, "AXComboBox"):
		return true, nil
	case api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXGroup"),
		api.stringEquals(role, "AXScrollArea"), api.stringEquals(role, "AXUnknown"):
		return false, nil
	case api.stringEquals(role, "AXWindow"), api.stringEquals(role, "AXApplication"):
		return false, errContainerOnly
	default:
		return false, ErrNotEditable
	}
}

func focusIsContainer(api *nativeAPI, element uintptr) bool {
	textRole, err := editorRole(api, element)
	if errors.Is(err, errContainerOnly) {
		return true
	}
	if err != nil || textRole {
		return false
	}
	editable, err := api.editableAttribute(element)
	return err == nil && !editable
}

func runningApplicationStart(pid int32) float64 {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return 0
	}
	defer pool.Send(objc.RegisterName("drain"))
	app := runningApplication(pid)
	if app == 0 {
		return 0
	}
	date := app.Send(objc.RegisterName("launchDate"))
	if date == 0 {
		return 0
	}
	return objc.Send[float64](date, objc.RegisterName("timeIntervalSinceReferenceDate"))
}

func runningApplication(pid int32) objc.ID {
	return objc.ID(objc.GetClass("NSRunningApplication")).Send(objc.RegisterName("runningApplicationWithProcessIdentifier:"), pid)
}

// Limit a renderer request to a runtime that implements its meaning.
func rendererSwitchForProcess(pid int32) string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return ""
	}
	defer pool.Send(objc.RegisterName("drain"))
	app := runningApplication(pid)
	if app == 0 {
		return ""
	}
	bundle := app.Send(objc.RegisterName("bundleURL"))
	if bundle != 0 {
		path := cstrings.NSStringToString(bundle.Send(objc.RegisterName("path")))
		if path != "" {
			if _, err := os.Stat(filepath.Join(path, "Contents", "Frameworks", "Electron Framework.framework")); err == nil {
				return "AXManualAccessibility"
			}
		}
	}
	id := cstrings.NSStringToString(app.Send(objc.RegisterName("bundleIdentifier")))
	if id == "org.chromium.Chromium" || id == "com.google.Chrome" || strings.HasPrefix(id, "com.google.Chrome.") {
		return "AXEnhancedUserInterface"
	}
	return ""
}

func enableRendererAX(api *nativeAPI, root uintptr, name string, stillOriginal func() error) error {
	if name == "" {
		return ErrNoFocusedElement
	}
	enabled, _, err := api.boolAttribute(root, name)
	if err != nil || enabled {
		return err
	}
	// Electron's setter is its supported entry point even when the AX
	// settable query says the attribute is unsupported.
	if name == "AXEnhancedUserInterface" {
		writable, _, err := api.attributeWritability(root, name)
		if err != nil {
			return err
		}
		if !writable {
			return ErrNoFocusedElement
		}
	}
	attribute, err := api.makeString(name)
	if err != nil {
		return err
	}
	defer api.cfRelease(attribute)
	if err := stillOriginal(); err != nil {
		return err
	}
	if code := api.setAttributeValue(root, attribute, api.cfBooleanTrue); code != axErrorSuccess {
		return nativeAXError("enable renderer accessibility", code)
	}
	return nil
}

// Chromium handles the activation request before forwarding it to AppKit.
// The forwarded call can report notImplemented while the renderer's delayed
// activation is pending. Only a later focused-element read proves success.
func rendererRequestMayHaveApplied(name string, err error) bool {
	var ax *axCallError
	return name == "AXEnhancedUserInterface" && errors.As(err, &ax) && ax.code == axErrorNotImplemented
}
