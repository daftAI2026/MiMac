// [INPUT] Platform-independent logical trigger names.
// [OUTPUT] Strict trigger validation and localized shortcut labels.
// [POS] The stored names do not contain native key codes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import (
	"strconv"
	"strings"
)

type keyClass uint8

const (
	keyModifier keyClass = iota + 1
	keyMain
)

var logicalKeys = func() map[string]keyClass {
	keys := map[string]keyClass{
		"alt": keyModifier, "left_alt": keyModifier, "right_alt": keyModifier,
		"ctrl": keyModifier, "left_ctrl": keyModifier, "right_ctrl": keyModifier,
		"shift": keyModifier, "left_shift": keyModifier, "right_shift": keyModifier,
		"meta": keyModifier, "left_meta": keyModifier, "right_meta": keyModifier,
		"fn":    keyModifier,
		"space": keyMain, "tab": keyMain, "enter": keyMain, "escape": keyMain,
		"backspace": keyMain, "delete": keyMain, "caps_lock": keyMain,
		"home": keyMain, "end": keyMain, "page_up": keyMain, "page_down": keyMain,
		"left": keyMain, "right": keyMain, "up": keyMain, "down": keyMain,
		"insert": keyMain, "print_screen": keyMain, "pause": keyMain,
		"keypad_enter": keyMain, "keypad_decimal": keyMain, "keypad_add": keyMain,
		"keypad_subtract": keyMain, "keypad_multiply": keyMain, "keypad_divide": keyMain,
	}
	for c := 'a'; c <= 'z'; c++ {
		keys[string(c)] = keyMain
	}
	for c := '0'; c <= '9'; c++ {
		keys[string(c)] = keyMain
	}
	for n := 1; n <= 24; n++ {
		keys["f"+strconv.Itoa(n)] = keyMain
	}
	return keys
}()

// ValidTrigger reports whether trigger is a canonical logical key or a chord
// of distinct modifiers followed by at most one ordinary key. A modifier-only
// chord is valid. USB HID usage names may be stored as hid:PPPP:UUUU.
func ValidTrigger(trigger string) bool {
	parts, ok := parseTrigger(trigger)
	return ok && len(parts) != 0
}

func parseTrigger(trigger string) ([]string, bool) {
	parts := strings.Split(trigger, "+")
	seen := make(map[string]bool)
	for i, key := range parts {
		switch logicalKeys[key] {
		case keyModifier:
			family := modifierFamily(key)
			if seen[key] || seen[family] || key == family && (seen["left_"+key] || seen["right_"+key]) {
				return nil, false
			}
			seen[key] = true
		case keyMain:
			if i != len(parts)-1 {
				return nil, false
			}
		default:
			if !validHIDUsage(key) || i != len(parts)-1 {
				return nil, false
			}
		}
	}
	return parts, true
}

func modifierFamily(key string) string {
	return strings.TrimPrefix(strings.TrimPrefix(key, "left_"), "right_")
}

func validHIDUsage(value string) bool {
	if len(value) != len("hid:0000:0000") || !strings.HasPrefix(value, "hid:") || value[8] != ':' {
		return false
	}
	for _, i := range []int{4, 5, 6, 7, 9, 10, 11, 12} {
		c := value[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Label formats a logical trigger without plus signs. The goos value is
// normally runtime.GOOS; it is an argument so every platform's wording can be
// tested without running that platform.
func Label(trigger, goos string) string {
	parts, ok := parseTrigger(trigger)
	if !ok {
		return trigger
	}
	var label strings.Builder
	for i, key := range parts {
		if i > 0 && (key == "space" || key == "enter" || key == "keypad_enter") {
			label.WriteByte(' ')
		}
		label.WriteString(keyLabel(key, goos))
	}
	return label.String()
}

var namedKeys = map[string]string{
	"fn": "fn", "space": "空格", "enter": "回车", "keypad_enter": "回车", "tab": "Tab", "escape": "esc",
	"backspace": "⌫", "delete": "⌦", "caps_lock": "⇪", "left": "←", "right": "→", "up": "↑", "down": "↓",
	"home": "Home", "end": "End", "page_up": "Page Up", "page_down": "Page Down", "insert": "Insert",
	"print_screen": "Print Screen", "pause": "Pause", "keypad_decimal": "Num .", "keypad_add": "Num ＋",
	"keypad_subtract": "Num −", "keypad_multiply": "Num ×", "keypad_divide": "Num ÷",
}
var macModifiers = map[string]string{"alt": "⌥", "meta": "⌘", "shift": "⇧", "ctrl": "⌃"}
var pcModifiers = map[string]string{"alt": "Alt", "meta": "Win", "shift": "Shift", "ctrl": "Ctrl"}

func keyLabel(key, goos string) string {
	if label, ok := namedKeys[key]; ok {
		return label
	}
	if logicalKeys[key] != keyModifier {
		if validHIDUsage(key) {
			return "HID " + strings.ToUpper(strings.TrimPrefix(key, "hid:"))
		}
		return strings.ToUpper(key)
	}
	family := modifierFamily(key)
	glyph := pcModifiers[family]
	left, right := "Left ", "Right "
	if goos == "darwin" {
		glyph = macModifiers[family]
		left, right = "左", "右"
	} else if goos == "linux" && family == "meta" {
		glyph = "Super"
	}
	switch key {
	case "left_" + family:
		return left + glyph
	case "right_" + family:
		return right + glyph
	}
	return glyph
}
