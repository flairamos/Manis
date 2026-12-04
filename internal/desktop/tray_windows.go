//go:build windows

package desktop

import (
	"sync"
	"time"

	"github.com/getlantern/systray"
)

var (
	trayReady     chan struct{}
	trayReadyOnce sync.Once
	trayQuitOnce  sync.Once
)

func (a *App) runTray() {
	trayReady = make(chan struct{})
	systray.Run(func() {
		systray.SetIcon(trayIcon)
		systray.SetTitle("Manis")
		systray.SetTooltip("Manis 远程桌面")
		mShow := systray.AddMenuItem("显示主窗口", "打开 Manis")
		mViewer := systray.AddMenuItem("连接别人", "远程控制另一台电脑")
		mAgent := systray.AddMenuItem("我的设备", "本机 ID 和密码")
		mSettings := systray.AddMenuItem("设置", "信令服务器与画质")
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("退出", "退出 Manis")
		trayReadyOnce.Do(func() { close(trayReady) })
		go func() {
			for {
				select {
				case <-mShow.ClickedCh:
					a.showWindow()
				case <-mViewer.ClickedCh:
					a.showTab("viewer")
				case <-mAgent.ClickedCh:
					a.showTab("agent")
				case <-mSettings.ClickedCh:
					a.showTab("settings")
				case <-mQuit.ClickedCh:
					a.Quit()
					systray.Quit()
					return
				case <-a.quitting:
					return
				}
			}
		}()
	}, func() {})
}

func stopTray() {
	if trayReady == nil {
		return
	}
	select {
	case <-trayReady:
		trayQuitOnce.Do(func() { systray.Quit() })
	case <-time.After(500 * time.Millisecond):
	}
}
