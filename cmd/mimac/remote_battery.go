package main

import (
	"context"
	"path/filepath"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
)

// The settings window owns a single read. All state transitions run on the
// main thread, including completion of a background Bluetooth query.
type remoteBatteryState struct {
	generation uint64
	cancel     context.CancelFunc
	percent    int
	available  bool
}

func readXiaomiBattery(ctx context.Context) (int, bool) {
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return 0, false
	}
	return atvv.ReadBatteryLevel(ctx, filepath.Join(resources, "libMiMacATVV.dylib"))
}

func (b *remoteBatteryState) clear() {
	if b.cancel != nil {
		b.cancel()
	}
	*b = remoteBatteryState{}
}

func (s *shell) showsRemoteBattery() bool {
	return s.page == "" || s.page == pageDevice || s.page == pageMappings
}

func (s *shell) refreshBatteryForVisiblePage() {
	if s.closing || s.window == nil || !s.showsRemoteBattery() {
		s.battery.clear()
		return
	}
	s.battery.read(s.activeDevicePlugin().ReadBattery, s.postRemoteMain, func() {
		if s.window != nil && !s.window.IsDestroyed() {
			s.window.Invalidate()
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
			available := ok && level >= 0 && level <= 100
			changed := available != b.available || (available && level != b.percent)
			b.percent, b.available = level, available
			if changed {
				invalidate()
			}
		})
	}()
}
