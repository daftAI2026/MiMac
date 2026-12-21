// [INPUT] 麦克风授权状态与用户请求
// [OUTPUT] 合并原生请求并通知完成
// [POS] 键盘适配器的系统权限入口回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestMicrophonePermissionReadAndRequestAreExplicit(t *testing.T) {
	var status atomic.Uint32
	status.Store(uint32(NotDetermined))
	var requests atomic.Int32
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	permission := newMicrophonePermission(
		func() MicrophoneAuthorization { return MicrophoneAuthorization(status.Load()) },
		func() { requests.Add(1); close(requestStarted); <-releaseRequest; status.Store(uint32(Denied)) },
	)
	if got := permission.status(); got != NotDetermined {
		t.Fatalf("initial status = %v", got)
	}
	if got := permission.request(); got != NotDetermined {
		t.Fatalf("nonblocking request status = %v", got)
	}
	<-requestStarted
	if got := permission.request(); got != NotDetermined {
		t.Fatalf("duplicate in-flight request status = %v", got)
	}
	completed := make(chan struct{})
	permission.requestWithCompletion(func() { close(completed) })
	close(releaseRequest)
	select {
	case <-completed:
	case <-time.After(time.Second):
		t.Fatal("no decision callback")
	}
	deadline := time.After(time.Second)
	for permission.status() != Denied {
		select {
		case <-deadline:
			t.Fatal("synthetic permission request did not finish")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("request count = %d, want 1", requests.Load())
	}
	if got := permission.request(); got != Denied || requests.Load() != 1 {
		t.Fatalf("denied status was requested again: status=%v requests=%d", got, requests.Load())
	}
}

func TestAuthorizedShortcutOnlyChecksStatus(t *testing.T) {
	permission := newMicrophonePermission(func() MicrophoneAuthorization { return Authorized }, func() { t.Fatal("status check requested microphone") })
	if !permission.authorized() {
		t.Fatal("authorized microphone was not reported")
	}
}
