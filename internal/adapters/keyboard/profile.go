// [INPUT] Logical keyboard bindings.
// [OUTPUT] Stable identity shared by all physical keyboards.
// [POS] Device profile for the host, independent of hardware inventory.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import "mimac.local/mimac/internal/devices"

const (
	ProfileID      = "keyboard"
	Name           = "键盘"
	DefaultTrigger = "right_alt"
	DefaultStyle   = "lowprofile"
)

func DeviceProfile() devices.Profile {
	return devices.Profile{ID: ProfileID, Name: Name,
		Model:   devices.Model{Width: 1, Height: 1, DefaultSelectedButtonID: "voice"},
		Buttons: []devices.Button{{ID: "voice", Label: "语音输入", Bounds: devices.Rect{Max: devices.Point{X: 1, Y: 1}}}}}
}
