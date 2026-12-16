// [INPUT] Device profile and connection states across typography scales.
// [OUTPUT] Device guide layout and battery-state assertions.
// [POS] Host device settings tests.
package main

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

func TestDeviceConnectionDoesNotDependOnMappedOutput(t *testing.T) {
	s := &shell{coordinator: newDeviceCoordinator(), monitor: &testMonitor{}}
	device, err := bridge.NewDevice("test", 1)
	testutil.NoError(t, err)
	if _, err := s.coordinator.accept(xiaomi.MonitorEvent{State: xiaomi.MonitorStateConnected, Device: device}); err != nil {
		t.Fatal(err)
	}
	s.deviceStatus = "按键处理异常"
	s.deviceReadBusy = true
	if s.remoteEnabled() || s.deviceConnectionLabel() != "已连接" {
		t.Fatal("connected hardware must not require enabled mapped output")
	}
	s.deviceReadBusy = false
	if _, err := s.coordinator.accept(xiaomi.MonitorEvent{State: xiaomi.MonitorStateDisconnected, Device: device}); err != nil {
		t.Fatal(err)
	}
	s.deviceStatus = "等待支持的遥控器"
	if got := s.deviceConnectionLabel(); got != "未连接" {
		t.Fatalf("disconnected hardware: %s", got)
	}
	s.monitor = nil
	s.deviceStatus = "已停止监听"
	if got := s.deviceConnectionLabel(); got != "未连接" {
		t.Fatalf("stopping observation should use a supported connection state: %s", got)
	}
	s.deviceReadBusy = true
	if got := s.deviceConnectionLabel(); got != "正在检测" {
		t.Fatalf("pending discovery must not appear disconnected: %s", got)
	}
}

func TestDeviceSettingsBatteryAndHintShareNameRowAndTrailConnectionStatus(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	other := profile
	other.ID = profile.ID + "-other"
	other.Name = "其他遥控器"
	plugins := []devicePlugin{
		{
			Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID, Artwork: xiaomi.Artwork,
			ReadBattery: func(context.Context) (int, bool) { return 0, false },
		},
		{Profile: other},
	}

	for _, size := range []int{-1, 0, 1} {
		for _, selected := range []bool{true, false} {
			name := "unselected"
			targetProfileID, expectedStatus, expectedIndicator := other.ID, "未选择", "选择此设备后检测电量"
			if selected {
				name = "selected"
				targetProfileID, expectedStatus, expectedIndicator = profile.ID, "已连接", "遥控器电量 --%"
			}
			t.Run(fmt.Sprintf("size=%d/%s", size, name), func(t *testing.T) {
				a := appAppearance(false, size)
				s := &shell{
					deviceProfiles: plugins, selectedProfile: profile.ID, deviceStatus: "已连接",
				}
				s.preferencesState.value.TextSize = size
				s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
				view := ui.NewTester(func(c *ui.Context) {
					s.deviceSettingsForProfile(c, a, targetProfileID)
				}, int(modalWidth), 500)

				deviceName, nameOK := view.Access(func() string {
					if selected {
						return profile.Name
					}
					return other.Name
				}())
				indicator, indicatorOK := view.Access(expectedIndicator)
				status, statusOK := view.Access(expectedStatus)
				if !nameOK || !indicatorOK || !statusOK {
					t.Fatalf("missing device row content: name=%t indicator=%t status=%t texts=%v", nameOK, indicatorOK, statusOK, view.Texts())
				}
				if size == 1 {
					t.Logf("large text %s: name=%v indicator=%v connection=%v", name, deviceName.Bounds, indicator.Bounds, status.Bounds)
				}
				nameCenter := deviceName.Bounds.Y + deviceName.Bounds.H/2
				indicatorCenter := indicator.Bounds.Y + indicator.Bounds.H/2
				if delta := math.Abs(float64(nameCenter - indicatorCenter)); delta > 1 {
					t.Errorf("device name and battery/hint are not on the same row: name=%v indicator=%v center delta=%v", deviceName.Bounds, indicator.Bounds, delta)
				}
				if delta := math.Abs(float64(indicator.Bounds.X + indicator.Bounds.W - status.Bounds.X - status.Bounds.W)); delta > 1 {
					t.Errorf("battery/hint trailing edge does not align with connection status: indicator=%v status=%v edge delta=%v", indicator.Bounds, status.Bounds, delta)
				}
			})
		}
	}
}
