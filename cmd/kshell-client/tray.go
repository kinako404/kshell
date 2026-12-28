package main

import (
	"embed"
	"fmt"
	"time"

	"fyne.io/systray"
)

// 托盘图标：Windows 的通知区域，或者支持 StatusNotifierItem 的 Linux 桌面。桌面不支持时
// 就没有图标，别的照常，再打开一次程序能回到窗口。

//go:embed icons
var icons embed.FS

type trayView struct {
	icon, text string
	running    bool
}

func (u *ui) trayView() trayView {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.client == nil {
		return trayView{"off", "没有连接", false}
	}
	st := u.client.Status()
	if !st.Online {
		return trayView{"wait", "正在连接面板…", true}
	}
	return trayView{"on", fmt.Sprintf("已连上面板，打开了 %d 个端口", len(st.Ports)), true}
}

// trayReady 建好菜单，之后一直跟着状态更新。
func (u *ui) trayReady() {
	systray.SetTitle("kshell 客户端")
	state := systray.AddMenuItem("", "")
	state.Disable()
	systray.AddSeparator()
	window := systray.AddMenuItem("打开窗口", "")
	link := systray.AddMenuItem("连接", "")
	auto := systray.AddMenuItemCheckbox("开机自动启动", "", false)
	systray.AddSeparator()
	quit := systray.AddMenuItem("退出程序", "")

	var shown trayView
	paint := func(v trayView) {
		if b, err := icons.ReadFile("icons/" + v.icon + iconExt); err == nil {
			systray.SetIcon(b)
		}
		systray.SetTooltip("kshell 客户端：" + v.text)
	}
	update := func() {
		if v := u.trayView(); v != shown {
			paint(v)
			state.SetTitle(v.text)
			if v.running {
				link.SetTitle("断开")
			} else {
				link.SetTitle("连接")
			}
			shown = v
		}
		if on := autostartOn(); on != auto.Checked() {
			if on {
				auto.Check()
			} else {
				auto.Uncheck()
			}
		}
	}
	update()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for n := 0; ; {
			select {
			case <-tick.C:
				// 任务栏刚起来时换图标可能失败，库只记日志，所以头一分钟补几次
				if n++; n <= 60 && n%5 == 0 {
					paint(shown)
				}
			case <-window.ClickedCh:
				u.show()
			case <-link.ClickedCh:
				if err := u.setRunning(!shown.running); err != nil {
					u.logf("%v", err)
					u.show() // 多半是还没填设置
				}
			case <-auto.ClickedCh:
				if err := setAutostart(!autostartOn()); err != nil {
					u.logf("开机自动启动改不了：%v", err)
					u.show()
				}
			case <-quit.ClickedCh:
				u.quit()
				return
			}
			update()
		}
	}()
}

func (u *ui) show() {
	if err := u.open(u.window()); err != nil {
		u.logf("打不开窗口：%v", err)
	}
}
