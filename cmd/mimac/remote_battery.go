package main

import (
	"context"
	"path/filepath"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
)

// The selected device owns a single read and the last valid value. All state
// transitions run on the main thread, including completion of a Bluetooth query.
type remoteBatteryState struct {
	generation  uint64
	interfaceID uint64
	cancel      context.CancelFunc
	percent     int
	available   bool
}

func readXiaomiBattery(ctx context.Context) (int, bool) {
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return 0, false
	}
	return atvv.ReadBatteryLevel(ctx, filepath.Join(resources, "libMiMacATVV.dylib"))
}

func (b *remoteBatteryState) cancelRead() {
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
}

func (b *remoteBatteryState) clear() {
	b.cancelRead()
	*b = remoteBatteryState{}
}

// Discovery identifies an interface for the period when no monitor owns
// connection generations. Its numeric IDs are a separate namespace.
func (b *remoteBatteryState) observeDiscovery(result deviceDiscovery) {
	if result.Count != 1 || !result.Supported {
		b.clear()
		return
	}
	if result.InterfaceID == 0 {
		return
	}
	if b.interfaceID != 0 && b.interfaceID != result.InterfaceID {
		b.clear()
	}
	b.interfaceID = result.InterfaceID
}

func (s *shell) showsRemoteBattery() bool {
	return s.page == pageMappings || s.settingsModalID == deviceConnectionModalID
}

func (s *shell) refreshBatteryForVisiblePage() {
	if s.isolatedDevelopment || s.closing || s.window == nil || !s.showsRemoteBattery() {
		return
	}
	s.battery.read(s.activeDevicePlugin().ReadBattery, s.postRemoteMain, func() {
		if s.showsRemoteBattery() && s.window != nil && !s.window.IsDestroyed() {
			s.invalidateSettingsModal()
		}
	})
}

func (b *remoteBatteryState) read(reader func(context.Context) (int, bool), post func(func()), invalidate func()) {
	if reader == nil || b.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	go func() {
		level, ok := reader(ctx)
		if ctx.Err() != nil {
			return
		}
		post(func() {
			if ctx.Err() != nil {
				return
			}
			cancel()
			b.cancel = nil
			if ok && level >= 0 && level <= 100 && (!b.available || level != b.percent) {
				b.percent, b.available = level, true
				invalidate()
			}
		})
	}()
}
