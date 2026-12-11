//go:build darwin

package runningapp

import (
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/ebitengine/purego/objc"
)

// These tests inject the same PID notifications the native observer extracts.
// They do not activate apps, change focus, or inspect any app UI.
func TestWatchDepartureDetectsSwitchAwayAndBackAndStopsOnce(t *testing.T) {
	const originPID = int32(101)
	var notify func(int32)
	removeCalls := 0
	stop := watchDeparture(originPID, func(onPID func(int32)) (func(), bool) {
		notify = onPID
		return func() { removeCalls++ }, true
	}, func() (int32, error) {
		return originPID, nil
	})

	if notify == nil {
		t.Fatal("observer callback was not installed")
	}
	notify(0)
	notify(originPID + 1)
	notify(originPID) // Returning to the original app does not erase departure.
	if !stop() {
		t.Fatal("stop() = false after observing another app and returning")
	}
	notify(originPID + 2) // Notifications after stop must not change its result.
	if !stop() {
		t.Fatal("repeated stop() changed the recorded result")
	}
	if removeCalls != 1 {
		t.Fatalf("observer removals = %d, want 1", removeCalls)
	}
}

func TestWatchDepartureFrontmostReadClosesSubscriptionRace(t *testing.T) {
	const originPID = int32(101)
	frontmostCalls := 0
	stop := watchDeparture(originPID, func(onPID func(int32)) (func(), bool) {
		// A notification may arrive while setup is completing.
		onPID(originPID + 1)
		return func() {}, true
	}, func() (int32, error) {
		frontmostCalls++
		return originPID, nil
	})

	if frontmostCalls != 1 {
		t.Fatalf("frontmost checks = %d, want one post-install check", frontmostCalls)
	}
	if !stop() {
		t.Fatal("stop() = false after a post-install activation event")
	}
}

func TestWatchDepartureCountsDifferentPostInstallFrontmostPID(t *testing.T) {
	const originPID = int32(101)
	stop := watchDeparture(originPID, func(func(int32)) (func(), bool) {
		return func() {}, true
	}, func() (int32, error) {
		return originPID + 3, nil
	})
	if !stop() {
		t.Fatal("stop() = false after post-install frontmost PID changed")
	}
}

func TestWatchDepartureFailsClosedWhenUnsupportedOrUnverified(t *testing.T) {
	const originPID = int32(101)
	frontmostCalls := 0
	removed := 0
	unsupported := watchDeparture(originPID, func(func(int32)) (func(), bool) {
		return func() { removed++ }, false
	}, func() (int32, error) {
		frontmostCalls++
		return originPID + 1, nil
	})
	unsupportedResult := unsupported()
	if unsupportedResult || frontmostCalls != 0 || removed != 1 {
		t.Fatalf("unsupported observer: result/calls/removals = %t/%d/%d", unsupportedResult, frontmostCalls, removed)
	}

	queryErr := errors.New("frontmost unavailable")
	unverified := watchDeparture(originPID, func(func(int32)) (func(), bool) {
		return func() {}, true
	}, func() (int32, error) {
		return 0, queryErr
	})
	if unverified() {
		t.Fatal("stop() = true without any confirmed departure")
	}
}

func TestWatchDepartureRejectsInvalidOrigin(t *testing.T) {
	called := false
	stop := watchDeparture(0, func(func(int32)) (func(), bool) {
		called = true
		return func() {}, true
	}, func() (int32, error) { return 2, nil })
	result := stop()
	if result || called {
		t.Fatalf("invalid origin started an observer: result=%t called=%t", result, called)
	}
}

func TestWorkspaceActivationObserverReceivesSyntheticLocalRunningApplication(t *testing.T) {
	// Post a synthetic notification only to this test process's NSWorkspace
	// notification center. Finder is only a real NSRunningApplication payload;
	// it is not activated and receives no notification.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := loadRunningApplicationAPI(); err != nil {
		t.Fatal(err)
	}
	pool, ok := newDepartureAutoreleasePool()
	if !ok {
		t.Fatal("could not create autorelease pool")
	}
	defer pool.Send(runningApplicationSelector("drain"))

	workspaceClass := objc.GetClass("NSWorkspace")
	appClass := objc.GetClass("NSRunningApplication")
	dictionaryClass := objc.GetClass("NSDictionary")
	if workspaceClass == 0 || appClass == 0 || dictionaryClass == 0 {
		t.Fatal("required AppKit classes are unavailable")
	}
	workspace := objc.Send[objc.ID](objc.ID(workspaceClass), runningApplicationSelector("sharedWorkspace"))
	center := objc.Send[objc.ID](workspace, runningApplicationSelector("notificationCenter"))
	if workspace == 0 || center == 0 {
		t.Fatal("could not get the test process's NSWorkspace notification center")
	}
	finderBundleID := runningApplicationString("com.apple.finder")
	if finderBundleID == 0 {
		t.Fatal("could not create Finder bundle identifier")
	}
	applications := objc.Send[objc.ID](objc.ID(appClass), runningApplicationSelector("runningApplicationsWithBundleIdentifier:"), finderBundleID)
	finder := objc.Send[objc.ID](applications, runningApplicationSelector("firstObject"))
	if finder == 0 || !objc.Send[bool](finder, runningApplicationSelector("isKindOfClass:"), appClass) {
		t.Skip("Finder has no registered NSRunningApplication in this test environment")
	}
	finderPID := objc.Send[int32](finder, runningApplicationSelector("processIdentifier"))
	if finderPID <= 0 || finderPID == int32(os.Getpid()) {
		t.Skip("Finder did not provide a distinct positive application PID")
	}
	name := runningApplicationString("NSWorkspaceDidActivateApplicationNotification")
	applicationKey := runningApplicationString("NSWorkspaceApplicationKey")
	if name == 0 || applicationKey == 0 {
		t.Fatal("could not create local notification identifiers")
	}
	userInfo := objc.Send[objc.ID](objc.ID(dictionaryClass), runningApplicationSelector("dictionaryWithObject:forKey:"), finder, applicationKey)
	if userInfo == 0 {
		t.Fatal("could not create a local notification payload")
	}

	seen := make(chan int32, 2)
	remove, installed := workspaceActivationObserver(func(pid int32) {
		if pid == finderPID {
			select {
			case seen <- pid:
			default:
			}
		}
	})
	if !installed || remove == nil {
		t.Fatal("workspace activation observer was not installed")
	}
	defer remove()
	center.Send(runningApplicationSelector("postNotificationName:object:userInfo:"), name, workspace, userInfo)
	select {
	case pid := <-seen:
		if pid != finderPID {
			t.Fatalf("observed PID = %d, want local payload PID %d", pid, finderPID)
		}
	default:
		t.Fatal("local workspace notification did not reach the native observer")
	}
	remove()
	remove() // Native unregistration is idempotent.
	center.Send(runningApplicationSelector("postNotificationName:object:userInfo:"), name, workspace, userInfo)
	select {
	case pid := <-seen:
		t.Fatalf("observer received PID %d after removal", pid)
	default:
	}
}
