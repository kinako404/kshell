package main

import (
	"runtime"
	"time"
	"unsafe"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

const iconExt = ".ico"

const (
	nimAdd    = 0
	nimDelete = 2
	nifState  = 8
	nisHidden = 1
)

var user32 = windows.NewLazySystemDLL("user32.dll")

// trayTakesIcons 加一个看不见的图标再拿掉，试试系统现在收不收。
func trayTakesIcons() bool {
	class, err := windows.UTF16PtrFromString("STATIC")
	if err != nil {
		return false
	}
	h, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	if h == 0 {
		return false
	}
	defer func() { _, _, _ = user32.NewProc("DestroyWindow").Call(h) }()
	// NOTIFYICONDATAW
	icon := struct {
		Size                       uint32
		Wnd                        uintptr
		ID, Flags, CallbackMessage uint32
		Icon                       uintptr
		Tip                        [128]uint16
		State, StateMask           uint32
		Info                       [256]uint16
		Version                    uint32
		InfoTitle                  [64]uint16
		InfoFlags                  uint32
		GUID                       windows.GUID
		BalloonIcon                uintptr
	}{Wnd: h, ID: 1, Flags: nifState, State: nisHidden, StateMask: nisHidden}
	icon.Size = uint32(unsafe.Sizeof(icon))
	notify := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
	if ok, _, _ := notify.Call(nimAdd, uintptr(unsafe.Pointer(&icon))); ok == 0 {
		return false
	}
	_, _, _ = notify.Call(nimDelete, uintptr(unsafe.Pointer(&icon)))
	return true
}

// startTray 显示托盘图标，返回的函数把它拿掉。
func (u *ui) startTray() (stop func()) {
	done, quit := make(chan struct{}), make(chan struct{})
	systray.SetOnTapped(func() { go u.show() })
	go func() {
		defer close(done)
		runtime.LockOSThread() // 窗口和它的消息循环要在同一个线程
		// 刚登录时系统还不收图标，那时加会失败，库不会再试
		for !trayTakesIcons() {
			select {
			case <-quit:
				return
			case <-time.After(time.Second):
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
