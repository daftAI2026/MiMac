//go:build darwin

// [INPUT] libSystem dispatch memory-pressure source events.
// [OUTPUT] NORMAL/WARN/CRITICAL callbacks and synchronous watcher shutdown.
// [POS] Darwin implementation of the host memory-pressure bridge. Update CLAUDE.md when this changes.
package memorypressure

import (
	"errors"
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

const (
	libSystemPath                  = "/usr/lib/libSystem.B.dylib"
	dispatchMemoryPressureNormal   = uintptr(0x01)
	dispatchMemoryPressureWarn     = uintptr(0x02)
	dispatchMemoryPressureCritical = uintptr(0x04)
)

var ErrAlreadyWatching = errors.New("memory pressure watcher is already active")

type dispatchAPI struct {
	sourceCreate          func(uintptr, uintptr, uintptr, uintptr) uintptr
	globalQueue           func(int, uintptr) uintptr
	sourceSetEventHandler func(uintptr, uintptr)
	sourceSetCancel       func(uintptr, uintptr)
	sourceGetData         func(uintptr) uintptr
	sourceCancel          func(uintptr)
	sourceResume          func(uintptr)
	release               func(uintptr)
}

var shared struct {
	once sync.Once
	api  *dispatchAPI
	err  error
}

var callbacks struct {
	once   sync.Once
	event  uintptr
	cancel uintptr
}

var watcher struct {
	sync.Mutex
	active    bool
	source    uintptr
	on        func(Level)
	cancelled chan struct{}
}

func Watch(onPressure func(Level)) (func(), error) {
	if onPressure == nil {
		return func() {}, errors.New("memory pressure callback is nil")
	}
	api, err := loadDispatchAPI()
	if err != nil {
		return func() {}, err
	}
	watcher.Lock()
	if watcher.active {
		watcher.Unlock()
		return func() {}, ErrAlreadyWatching
	}
	watcher.active = true
	watcher.on = onPressure
	watcher.cancelled = make(chan struct{})
	cancelled := watcher.cancelled
	watcher.Unlock()

	sourceType, err := purego.Dlsym(sharedLibrary, "_dispatch_source_type_memorypressure")
	if err != nil {
		clearWatcher()
		return func() {}, fmt.Errorf("memory pressure: resolve source type: %w", err)
	}
	queue := api.globalQueue(0, 0)
	if queue == 0 {
		clearWatcher()
		return func() {}, errors.New("memory pressure: default dispatch queue unavailable")
	}
	source := api.sourceCreate(sourceType, 0, dispatchMemoryPressureNormal|dispatchMemoryPressureWarn|dispatchMemoryPressureCritical, queue)
	if source == 0 {
		clearWatcher()
		return func() {}, errors.New("memory pressure: dispatch source unavailable")
	}
	watcher.Lock()
	watcher.source = source
	watcher.Unlock()
	callbacks.once.Do(func() {
		callbacks.event = purego.NewCallback(memoryPressureEvent)
		callbacks.cancel = purego.NewCallback(memoryPressureCancelled)
	})
	api.sourceSetEventHandler(source, callbacks.event)
	api.sourceSetCancel(source, callbacks.cancel)
	api.sourceResume(source)

	var once sync.Once
	stop := func() {
		once.Do(func() {
			api.sourceCancel(source)
			<-cancelled
			api.release(source)
			clearWatcher()
		})
	}
	return stop, nil
}

var sharedLibrary uintptr

func loadDispatchAPI() (*dispatchAPI, error) {
	shared.once.Do(func() {
		library, err := purego.Dlopen(libSystemPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			shared.err = fmt.Errorf("memory pressure: load libSystem: %w", err)
			return
		}
		api := &dispatchAPI{}
		for _, binding := range []struct {
			destination any
			symbol      string
		}{
			{&api.sourceCreate, "dispatch_source_create"},
			{&api.globalQueue, "dispatch_get_global_queue"},
			{&api.sourceSetEventHandler, "dispatch_source_set_event_handler_f"},
			{&api.sourceSetCancel, "dispatch_source_set_cancel_handler_f"},
			{&api.sourceGetData, "dispatch_source_get_data"},
			{&api.sourceCancel, "dispatch_source_cancel"},
			{&api.sourceResume, "dispatch_resume"},
			{&api.release, "dispatch_release"},
		} {
			address, err := purego.Dlsym(library, binding.symbol)
			if err != nil {
				shared.err = fmt.Errorf("memory pressure: resolve %s: %w", binding.symbol, err)
				return
			}
			purego.RegisterFunc(binding.destination, address)
		}
		sharedLibrary = library
		shared.api = api
	})
	return shared.api, shared.err
}

func memoryPressureEvent(uintptr) {
	watcher.Lock()
	source, onPressure := watcher.source, watcher.on
	watcher.Unlock()
	if source == 0 || onPressure == nil || shared.api == nil {
		return
	}
	level, ok := levelForDispatchFlags(shared.api.sourceGetData(source))
	if ok {
		onPressure(level)
	}
}

func memoryPressureCancelled(uintptr) {
	watcher.Lock()
	cancelled := watcher.cancelled
	watcher.Unlock()
	if cancelled != nil {
		close(cancelled)
	}
}

func clearWatcher() {
	watcher.Lock()
	watcher.active = false
	watcher.source = 0
	watcher.on = nil
	watcher.cancelled = nil
	watcher.Unlock()
}

func levelForDispatchFlags(flags uintptr) (Level, bool) {
	if flags&dispatchMemoryPressureCritical != 0 {
		return Critical, true
	}
	if flags&dispatchMemoryPressureWarn != 0 {
		return Warning, true
	}
	if flags&dispatchMemoryPressureNormal != 0 {
		return Normal, true
	}
	return 0, false
}
