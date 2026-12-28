package main

import (
	"runtime"
	"time"
	"unsafe"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

const iconExt = ".ico"

var user32 = windows.NewLazySystemDLL("user32.dll")

func findWindow(class string) uintptr {
	name, err := windows.UTF16PtrFromString(class)
	if err != nil {
		return 0
	}
	h, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(name)), 0)
	return h
}

// startTray 显示托盘图标，返回的函数把它拿掉。
func (u *ui) startTray() (stop func()) {
	done, quit := make(chan struct{}), make(chan struct{})
	systray.SetOnTapped(func() { go u.show() })
	go func() {
		defer close(done)
		runtime.LockOSThread() // 窗口和它的消息循环要在同一个线程
		// 刚登录时任务栏可能还没出来，那时加图标会失败，库不会再试
		for range 120 {
			if findWindow("Shell_TrayWnd") != 0 {
				break
			}
			select {
			case <-quit:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
		systray.Run(u.trayReady, nil)
	}()
	return func() {
		close(quit)
		systray.Quit()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}
