//go:build darwin

package runningapp

import (
	"runtime"
	"sync"

	"github.com/ebitengine/purego/objc"
)

// WatchDeparture observes NSWorkspace activation notifications for the
// interval owned by the caller. Call it, and the returned stop function, on
// the host main thread. It never reads a window or text value.
//
// The returned function unregisters the observer and reports whether a
// positive PID other than originPID was observed. Unsupported or incomplete
// setup fails closed and reports false.
func WatchDeparture(originPID int32) func() bool {
	return watchDeparture(originPID, workspaceActivationObserver, FrontmostPID)
}

type activationObserver func(func(int32)) (func(), bool)
type frontmostPIDQuery func() (int32, error)

type departureWatch struct {
	mu            sync.Mutex
	originPID     int32
	seenDeparture bool
	installed     bool
	stopped       bool
	stopResult    bool
	remove        func()
}

func watchDeparture(originPID int32, observe activationObserver, frontmost frontmostPIDQuery) func() bool {
	if originPID <= 0 || observe == nil || frontmost == nil {
		return func() bool { return false }
	}

	watch := &departureWatch{originPID: originPID}
	remove, installed := observe(watch.record)
	if !installed || remove == nil {
		if remove != nil {
			remove()
		}
		return func() bool { return false }
	}
	watch.mu.Lock()
	watch.installed = true
	watch.remove = remove
	watch.mu.Unlock()

	// Subscribe first, then sample frontmost state so a focus change during
	// installation is covered by either the notification or this read.
	if pid, err := frontmost(); err == nil {
		watch.record(pid)
	}
	return watch.stop
}

func (w *departureWatch) record(pid int32) {
	if pid <= 0 || pid == w.originPID {
		return
	}
	w.mu.Lock()
	if !w.stopped {
		w.seenDeparture = true
	}
	w.mu.Unlock()
}

func (w *departureWatch) stop() bool {
	w.mu.Lock()
	if w.stopped {
		result := w.stopResult
		w.mu.Unlock()
		return result
	}
	w.stopped = true
	w.stopResult = w.installed && w.seenDeparture
	result := w.stopResult
	remove := w.remove
	w.remove = nil
	w.mu.Unlock()

	if remove != nil {
		remove()
	}
	return result
}

func workspaceActivationObserver(onPID func(int32)) (func(), bool) {
	if onPID == nil {
		return nil, false
	}
	// NSWorkspace and its notification center are host-main-thread services.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := loadRunningApplicationAPI(); err != nil {
		return nil, false
	}
	pool, ok := newDepartureAutoreleasePool()
	if !ok {
		return nil, false
	}
	defer pool.Send(runningApplicationSelector("drain"))

	workspaceClass := objc.GetClass("NSWorkspace")
	appClass := objc.GetClass("NSRunningApplication")
	if workspaceClass == 0 || appClass == 0 || objc.GetClass("NSString") == 0 {
		return nil, false
	}
	workspaceClassID := objc.ID(workspaceClass)
	workspace := objc.Send[objc.ID](workspaceClassID, runningApplicationSelector("sharedWorkspace"))
	if workspace == 0 {
		return nil, false
	}
	center := objc.Send[objc.ID](workspace, runningApplicationSelector("notificationCenter"))
	if center == 0 || !runningApplicationResponds(center, "addObserverForName:object:queue:usingBlock:") ||
		!runningApplicationResponds(center, "removeObserver:") {
		return nil, false
	}
	name := runningApplicationString("NSWorkspaceDidActivateApplicationNotification")
	if name == 0 {
		return nil, false
	}
	name.Send(runningApplicationSelector("retain"))

	block := objc.NewBlock(func(_ objc.Block, notification objc.ID) {
		callbackPool, hasPool := newDepartureAutoreleasePool()
		if !hasPool {
			return
		}
		defer callbackPool.Send(runningApplicationSelector("drain"))
		applicationKey := runningApplicationString("NSWorkspaceApplicationKey")
		if pid := workspaceNotificationPID(notification, applicationKey, objc.Class(appClass)); pid > 0 {
			onPID(pid)
		}
	})
	token := objc.Send[objc.ID](center, runningApplicationSelector("addObserverForName:object:queue:usingBlock:"), name, workspace, objc.ID(0), block)
	if token == 0 {
		block.Release()
		name.Send(runningApplicationSelector("release"))
		return nil, false
	}
	objc.Send[objc.ID](token, runningApplicationSelector("retain"))
	// NSNotificationCenter copies the block and owns that copy until removal.
	block.Release()

	var removeOnce sync.Once
	return func() {
		removeOnce.Do(func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			removePool, hasRemovePool := newDepartureAutoreleasePool()
			if hasRemovePool {
				defer removePool.Send(runningApplicationSelector("drain"))
			}
			center.Send(runningApplicationSelector("removeObserver:"), token)
			token.Send(runningApplicationSelector("release"))
			name.Send(runningApplicationSelector("release"))
		})
	}, true
}

func workspaceNotificationPID(notification, applicationKey objc.ID, applicationClass objc.Class) int32 {
	if notification == 0 || applicationKey == 0 || applicationClass == 0 {
		return 0
	}
	userInfo := objc.Send[objc.ID](notification, runningApplicationSelector("userInfo"))
	application := objc.Send[objc.ID](userInfo, runningApplicationSelector("objectForKey:"), applicationKey)
	if application == 0 || !objc.Send[bool](application, runningApplicationSelector("isKindOfClass:"), applicationClass) {
		return 0
	}
	pid := objc.Send[int32](application, runningApplicationSelector("processIdentifier"))
	if pid <= 0 {
		return 0
	}
	return pid
}

func newDepartureAutoreleasePool() (objc.ID, bool) {
	poolClass := objc.GetClass("NSAutoreleasePool")
	if poolClass == 0 {
		return 0, false
	}
	pool := objc.Send[objc.ID](objc.ID(poolClass), runningApplicationSelector("new"))
	return pool, pool != 0
}
