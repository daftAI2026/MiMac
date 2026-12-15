//go:build !darwin

package permissionguide

func MainBundleIdentifier() (string, bool)                      { return "", false }
func ReadBluetoothAccess() BluetoothAccess                      { return BluetoothAccessUnknown }
func RequestBluetoothAccess() BluetoothAccess                   { return BluetoothAccessUnknown }
func RequestBluetoothAccessWithCallback(func()) BluetoothAccess { return BluetoothAccessUnknown }
func CancelBluetoothRequest()                                   {}
func SystemSettingsWindowBounds() (Rect, bool)                  { return Rect{}, false }

func PrimaryMouseButtonDown() bool { return false }

func SystemSettingsWindowSnapshot() (WindowSnapshot, bool) { return WindowSnapshot{}, false }

func SystemSettingsRunning() bool { return false }

func VisibleSystemSettingsWindow(id uint32) (WindowSnapshot, bool) { return WindowSnapshot{}, false }

func SettingsReadyForPermissionDrag(input, routed bool) bool       { return false }
func SettingsPageReadyForPermissionRepair(uint32, bool) bool       { return false }
func SettingsPageReadyForPermissionRepairRouted(uint32, bool) bool { return false }
