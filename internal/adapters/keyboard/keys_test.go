package keyboard

import "testing"

func TestValidTrigger(t *testing.T) {
	valid := []string{
		"right_alt", "left_alt", "right_meta", "fn", "a", "f12", "space",
		"left_alt+space", "meta+c", "left_meta+right_meta", "hid:0007:00e6",
	}
	for _, trigger := range valid {
		if !ValidTrigger(trigger) {
			t.Errorf("ValidTrigger(%q) = false", trigger)
		}
	}
	invalid := []string{
		"", " right_alt", "right_alt ", "right_alt+", "+space", "right_alt++space",
		"right_alt+right_alt", "alt+left_alt", "meta+left_meta", "a+left_alt",
		"a+b", "volume_up", "hid:0007:0E6", "hid:000g:00e6", "hid:0007:00e6+space",
	}
	for _, trigger := range invalid {
		if ValidTrigger(trigger) {
			t.Errorf("ValidTrigger(%q) = true", trigger)
		}
	}
}

func TestLabelUsesPlatformNamesAndNoPlus(t *testing.T) {
	cases := []struct {
		trigger string
		goos    string
		want    string
	}{
		{"right_alt", "darwin", "右⌥"},
		{"right_meta", "darwin", "右⌘"},
		{"fn", "darwin", "fn"},
		{"left_alt+space", "darwin", "左⌥ 空格"},
		{"meta+c", "darwin", "⌘C"},
		{"right_meta", "windows", "Right Win"},
		{"meta+c", "linux", "SuperC"},
		{"right_alt", "linux", "Right Alt"},
	}
	for _, tc := range cases {
		if got := Label(tc.trigger, tc.goos); got != tc.want {
			t.Errorf("Label(%q, %q) = %q, want %q", tc.trigger, tc.goos, got, tc.want)
		}
	}
}
