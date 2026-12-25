// [INPUT] 依赖 appinstall 的只读镜像自安装事务与 design.go 的窗口主题令牌。
// [OUTPUT] 提供磁盘镜像启动时的安装进度、取消等待和失败重试弹窗。
// [POS] 宿主安装门 UI，在主窗与权限流程前独立运行，布局对齐紧凑双段样式。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/platform/appinstall"
)

type appInstallState struct {
	installing         bool
	installCancel      context.CancelFunc
	installQuitPending bool
	installWindow      *mygo.Window
	installNotice      installNotice
}

type installNotice struct {
	title, detail string
	retry         bool
}

// Keep inspection, copying and process waits off the event loop. Only a
// confirmed image launch opens a progress window before the host starts.
func (s *shell) installFromDiskImage(ctx context.Context, continueStartup func()) {
	if s.installing || s.closing || s.installQuitPending {
		return
	}
	if s.development || !mygo.App.IsPackaged() {
		continueStartup()
		return
	}
	installContext, cancel := context.WithCancel(ctx)
	s.installing, s.installCancel = true, cancel
	s.installNotice = installNotice{}
	if s.installWindow != nil {
		s.installWindow.Invalidate()
	}
	retry := func() { s.installFromDiskImage(ctx, continueStartup) }
	go func() {
		result, err := appinstall.MaybeInstall(installContext, func() {
			mygo.RunOnMain(func() {
				if !s.installQuitPending {
					s.showInstallWindow(retry)
				}
			})
		})
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "installation:", err)
		}
		mygo.RunOnMain(func() {
			s.settleInstall(result, err)
			switch {
			case s.installQuitPending || result.Disposition == appinstall.Relaunch:
				mygo.App.Quit()
			case s.installNotice.title != "":
				s.showInstallWindow(retry)
			case err == nil && result.Disposition == appinstall.Continue:
				if w := s.installWindow; w != nil {
					s.installWindow = nil
					w.Destroy()
				}
				continueStartup()
			default:
				mygo.App.Quit()
			}
		})
	}()
}

func (s *shell) settleInstall(result appinstall.Result, err error) {
	s.installing, s.installCancel = false, nil
	s.installNotice = installFeedback(result, err)
	// Even a cancelled transaction may need to show retained paths. Its
	// window must now be closable without cancelling the worker again.
	switch result.Disposition {
	case appinstall.LaunchUnconfirmed, appinstall.RunningAfterError, appinstall.RestoreFailed:
		s.installQuitPending = false
	}
}

func installFeedback(result appinstall.Result, err error) installNotice {
	backup := ""
	if result.BackupPath != "" {
		backup = "\n旧版保留在 " + result.BackupPath
	}
	switch result.Disposition {
	case appinstall.Relaunch:
		return installNotice{}
	case appinstall.NeedsUserToQuit:
		return installNotice{"请先退出正在运行的 MiMac", "退出后点重试，继续安装。", true}
	case appinstall.LaunchUnconfirmed:
		return installNotice{"无法确认新应用是否已打开", "请检查目标位置 " + result.TargetPath + backup, false}
	case appinstall.RunningAfterError:
		return installNotice{"MiMac 已打开", "启动过程出现异常，已确认应用正在运行。\n" + result.TargetPath + backup, false}
	case appinstall.RestoreFailed:
		return installNotice{"未能恢复旧版 MiMac", "请检查安装位置 " + result.TargetPath + backup, false}
	}
	switch {
	case err == nil || errors.Is(err, context.Canceled):
		return installNotice{}
	case errors.Is(err, appinstall.ErrBundleConflict):
		return installNotice{"签名不一致，未替换原应用", "请核对安装包和已有应用的身份。", false}
	case errors.Is(err, context.DeadlineExceeded):
		return installNotice{"安装超时", "请检查安装镜像是否仍可用，然后重试。", true}
	case errors.Is(err, appinstall.ErrInstallAccess), errors.Is(err, os.ErrPermission):
		return installNotice{"无法写入应用程序文件夹", "请检查文件夹的写入权限，然后重试。", true}
	case errors.Is(err, appinstall.ErrMultipleCopies):
		return installNotice{"找到了多个 MiMac 副本", "请核对系统和个人应用程序文件夹中的副本。", false}
	case errors.Is(err, appinstall.ErrLaunchStart):
		return installNotice{"无法启动 MiMac", "请检查系统能否打开应用，然后重试。", true}
	case errors.Is(err, appinstall.ErrCopy):
		return installNotice{"未能复制 MiMac", "请检查安装镜像、可用空间和写入权限，然后重试。", true}
	case errors.Is(err, syscall.ENOSPC):
		return installNotice{"磁盘空间不足", "请腾出一些空间，然后重试。", true}
	default:
		return installNotice{"未能完成安装", "请检查以下错误后重试。\n" + err.Error(), true}
	}
}

const (
	installWindowWidth  = 460
	installWindowHeight = 180
	installSpinnerSize  = 16
)

func (s *shell) showInstallWindow(retry func()) {
	if s.installWindow != nil {
		s.installWindow.Invalidate()
		return
	}
	w := mygo.NewWindow(mygo.WindowOptions{
		Title: "安装 MiMac", Width: installWindowWidth, Height: installWindowHeight, UseContentSize: true,
		DisableResize: true, DisableMaximize: true, DisableMinimize: true,
		Content: ui.View(func(c *ui.Context) {
			s.installView(c, mygo.App.Quit, retry)
		}),
	})
	s.installWindow = w
	w.OnClose(func(event *mygo.CloseEvent) {
		s.deferInstallQuit(event.PreventDefault)
	})
	w.OnClosed(func() {
		if s.installWindow == w && !s.closing {
			s.installWindow = nil
			mygo.App.Quit()
		}
	})
}

func installPrimaryButton(c *ui.Context, a appearance, label string, disabled bool) ui.Element {
	t := a.theme
	b := ui.ButtonBase(c).Disabled(disabled).FocusRing(false).
		Padding(controlInset, spaceMD).MinHeight(controlHeight).Radius(t.Radius).
		Background(t.Accent).Border(lineWidth, t.Accent).TextColor(t.AccentText)
	if !disabled {
		if b.Pressed() {
			b.Background(t.AccentPressed).BorderColor(t.AccentPressed)
		} else if b.Hovered() {
			b.Background(t.AccentHover).BorderColor(t.AccentHover)
		}
		if b.FocusVisible() {
			b.BorderColor(t.Focus)
		}
	}
	b.Children(func() {
		ui.Text(c, label).SingleLine().FontSize(a.fonts.body).FontWeight(500).TextColor(t.AccentText)
	})
	return b
}

func (s *shell) installView(c *ui.Context, dismiss, retry func()) {
	a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
	c.SetTheme(&a.theme)
	n := s.installNotice
	c.OnWindowShortcut(0, ui.KeyEscape, dismiss)
	c.OnWindowShortcut(ui.Cmd, ui.KeyW, dismiss)
	ui.Column(c).Fill().Background(a.theme.Background).Children(func() {
		label := "取消"
		if s.installing {
			title := "正在安装 MiMac…"
			if s.installQuitPending {
				title = "正在取消安装…"
			}
			ui.Column(c).Grow(1).FillWidth().Padding(settingsSectionGap).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Justify(ui.Center).Gap(spaceSM).Children(func() {
					ui.Spinner(c).Width(installSpinnerSize).Height(installSpinnerSize).TextColor(a.theme.Text).Label(title)
					ui.Text(c, title).FontSize(a.fonts.title).FontWeight(600).Role(ui.RoleStatus)
				})
			})
		} else {
			ui.Column(c).Grow(1).MinHeight(0).FillWidth().Padding(windowInset, settingsSectionGap).AlignItems(ui.Center).Justify(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, n.title).FillWidth().TextAlign(ui.Center).FontSize(a.fonts.title).FontWeight(600).Role(ui.RoleHeading)
				ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
					ui.Text(c, n.detail).Selectable().FillWidth().MinWidth(0).TextAlign(ui.Center).FontSize(a.fonts.body).TextColor(a.theme.TextMuted)
				})
			})
			if !n.retry {
				label = "关闭"
			}
		}
		sectionLine(c, a)
		ui.Row(c).FillWidth().Padding(spaceLG, settingsSectionGap).Justify(ui.End).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			if appButton(c, a, label, s.installQuitPending).Label(label).Clicked() {
				dismiss()
			}
			if !s.installing && n.retry {
				c.OnWindowShortcut(0, ui.KeyEnter, retry)
				if installPrimaryButton(c, a, "重试", false).Label("重试").Clicked() {
					retry()
				}
			}
		})
	})
}

// Give the transaction a chance to restore a moved bundle before exiting.
func (s *shell) deferInstallQuit(preventDefault func()) bool {
	if !s.installing {
		return false
	}
	preventDefault()
	s.installQuitPending = true
	if s.installCancel != nil {
		s.installCancel()
	}
	if s.installWindow != nil {
		s.installWindow.Invalidate()
	}
	return true
}
