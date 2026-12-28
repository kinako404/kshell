//go:build !windows

package main

import "fyne.io/systray"

const iconExt = ".png"

// startTray 显示托盘图标。程序退出时会话总线会断开，图标跟着消失，所以不用收尾；
// 库自己的收尾在没有会话总线时会崩。
func (u *ui) startTray() (stop func()) {
	systray.SetOnTapped(func() { go u.show() })
	start, _ := systray.RunWithExternalLoop(u.trayReady, nil)
	go start()
	return func() {}
}
