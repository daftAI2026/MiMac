package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/platform/appinstall"
)

func TestQuitCancelsInstallationBeforeAllowingHostExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &shell{appInstallState: appInstallState{installing: true, installCancel: cancel}}
	prevented := 0
	if !s.deferInstallQuit(func() { prevented++ }) || prevented != 1 {
		t.Fatal("host quit was not held while installation owns a transaction")
	}
	if ctx.Err() != context.Canceled || !s.installQuitPending {
		t.Fatal("the transaction was not cancelled for rollback before quitting")
	}
	// The result callback clears this only after the worker has cleaned up.
	s.settleInstall(appinstall.Result{}, ctx.Err())
	if s.deferInstallQuit(func() { prevented++ }) || prevented != 1 {
		t.Fatal("completed transaction prevented the normal host quit")
	}
}

func TestInstalledHostQuitDoesNotEnterInstaller(t *testing.T) {
	s := &shell{}
	if s.deferInstallQuit(func() { t.Fatal("normal host quit was blocked") }) || s.installQuitPending {
		t.Fatal("ordinary app exit acquired installer state")
	}
}

func TestInstallFeedback(t *testing.T) {
	const target, backup = "/test/MiMac.app", "/test/.stage/Previous-MiMac.app"
	for _, tc := range []struct {
		name          string
		result        appinstall.Result
		err           error
		title, detail string
		retry         bool
	}{
		{"refused", appinstall.Result{Disposition: appinstall.NeedsUserToQuit}, nil, "请先退出正在运行的 MiMac", "退出后点重试，继续安装。", true},
		{"conflict", appinstall.Result{}, fmt.Errorf("verify: %w", appinstall.ErrBundleConflict), "签名不一致，未替换原应用", "", false},
		{"unknown", appinstall.Result{Disposition: appinstall.LaunchUnconfirmed, TargetPath: target, BackupPath: backup}, context.Canceled, "无法确认新应用是否已打开", backup, false},
		{"fresh", appinstall.Result{Disposition: appinstall.LaunchUnconfirmed, TargetPath: target}, context.DeadlineExceeded, "无法确认新应用是否已打开", target, false},
		{"restore", appinstall.Result{Disposition: appinstall.RestoreFailed, BackupPath: backup}, context.Canceled, "未能恢复旧版 MiMac", backup, false},
		{"cancel", appinstall.Result{}, context.Canceled, "", "", false},
		{"running", appinstall.Result{Disposition: appinstall.RunningAfterError, TargetPath: target, BackupPath: backup}, context.Canceled, "MiMac 已打开", backup, false},
		{"warning", appinstall.Result{Disposition: appinstall.Relaunch}, fmt.Errorf("cleanup denied"), "", "", false},
		{"copy", appinstall.Result{}, appinstall.ErrCopy, "未能复制 MiMac", "写入权限", true},
		{"start", appinstall.Result{}, appinstall.ErrLaunchStart, "无法启动 MiMac", "重试", true},
		{"multiple", appinstall.Result{}, appinstall.ErrMultipleCopies, "找到了多个 MiMac 副本", "文件夹", false},
		{"timeout", appinstall.Result{}, context.DeadlineExceeded, "安装超时", "重试", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := installFeedback(tc.result, tc.err)
			if got.title != tc.title || !strings.Contains(got.detail, tc.detail) || got.retry != tc.retry || !strings.Contains(got.detail, tc.result.TargetPath) || tc.result.BackupPath == "" && strings.Contains(got.detail, "旧版") {
				t.Fatalf("feedback = %+v", got)
			}
		})
	}
}

func TestInstallWindowProgressAndActions(t *testing.T) {
	for _, size := range []int{-1, 0, 1} {
		s := &shell{}
		s.preferencesState.value.TextSize = size
		ctx, cancel := context.WithCancel(context.Background())
		s.installing, s.installCancel = true, cancel
		retries, closed := 0, 0
		dismiss := func() {
			if !s.deferInstallQuit(func() {}) {
				closed++
			}
		}
		retry := func() { retries++; s.installing = true }
		view := ui.NewTester(func(c *ui.Context) { s.installView(c, dismiss, retry) }, installWindowWidth, installWindowHeight)
		button, ok := view.AccessByRole(ui.RoleButton, "取消")
		if !ok || button.Bounds.X < 340 || button.Bounds.Y < 120 || !view.HasText("正在安装 MiMac…") || view.HasText("重试") {
			t.Fatalf("size %d: unexpected progress button %+v", size, button)
		}
		view.SetDark(true)
		view.Frame()
		view.Key(0, ui.KeyEscape)
		view.Frame()
		if ctx.Err() != context.Canceled || !s.installQuitPending || !view.HasText("正在取消安装…") || closed != 0 {
			t.Fatal("escape did not wait for transaction")
		}
		cancel()
		s.settleInstall(appinstall.Result{Disposition: appinstall.LaunchUnconfirmed, TargetPath: "/test/MiMac.app"}, ctx.Err())
		view.Frame()
		if s.installing || s.installQuitPending || s.installCancel != nil || !view.HasText("关闭") || !view.HasText(s.installNotice.detail) {
			t.Fatal("cancelled launch did not release quit interception and show the retained path")
		}
		s.settleInstall(appinstall.Result{Disposition: appinstall.NeedsUserToQuit}, nil)
		view.Frame()
		left, ok := view.AccessByRole(ui.RoleButton, "取消")
		right, ok2 := view.AccessByRole(ui.RoleButton, "重试")
		if !ok || !ok2 || left.Bounds.X+left.Bounds.W >= right.Bounds.X || !view.HasText(s.installNotice.detail) {
			t.Fatalf("incorrect retry controls: %+v %+v", left, right)
		}
		view.Key(0, ui.KeyEnter)
		view.Frame()
		if retries != 1 || !view.HasText("正在安装 MiMac…") {
			t.Fatal("return did not restart progress")
		}
		s.settleInstall(appinstall.Result{}, appinstall.ErrBundleConflict)
		view.Frame()
		view.Key(0, ui.KeyEnter)
		view.Frame()
		if retries != 1 || view.HasText("重试") || !view.HasText("关闭") {
			t.Fatal("unsafe retry offered")
		}
		if err := view.Click("关闭"); err != nil {
			t.Fatal(err)
		}
		view.Frame()
		if closed != 1 {
			t.Fatalf("close count = %d", closed)
		}
	}
}
