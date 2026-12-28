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
	pmRemove  = 1
)

var user32 = windows.NewLazySystemDLL("user32.dll")

// trayTakesIcons 加一个看不见的图标再拿掉，试试系统现在收不收。
func trayTakesIcons() bool {
	runtime.LockOSThread() // 窗口只能由建它的线程销毁
	defer runtime.UnlockOSThread()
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
		// 刚登录时系统还不收图标，或者收了一个又不收了；加失败库不会再试，这里清掉重来
		for !trayTakesIcons() || !u.addTray() {
			select {
			case <-quit:
				return
			case <-time.After(time.Second):
			}
		}
		select {
		case <-quit: // 拿掉图标的消息可能发给了上一次没加成的窗口
			dropTrayWindow()
		default:
			pumpMessages()
		}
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

// addTray 加上图标和菜单；没加成就把库建了一半的窗口清掉，好再来一次。
func (u *ui) addTray() bool {
	ready := make(chan struct{})
	systray.Register(func() {
		close(ready)
		u.trayReady()
	}, nil)
	select {
	case <-ready: // 加成了马上就会调用，没加成永远不会
		return true
	case <-time.After(3 * time.Second):
		dropTrayWindow()
		return false
	}
}

const trayClass = "SystrayClass" // 库里写死的

// dropTrayWindow 只找当前线程的窗口：别的程序也可能用同一个库。
func dropTrayWindow() {
	var found windows.HWND
	for {
		found = 0
		_, _, _ = user32.NewProc("EnumThreadWindows").Call(uintptr(windows.GetCurrentThreadId()), enumTray, uintptr(unsafe.Pointer(&found)))
		if found == 0 {
			break
		}
		if ok, _, _ := user32.NewProc("DestroyWindow").Call(uintptr(found)); ok == 0 {
			break
		}
	}
	if class, err := windows.UTF16PtrFromString(trayClass); err == nil {
		var self windows.Handle
		_ = windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &self)
		_, _, _ = user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(class)), uintptr(self))
	}
	// 销毁窗口时库发了退出消息，留着会让下一次的消息循环马上结束
	var m message
	for {
		if got, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove); got == 0 {
			return
		}
	}
}

var enumTray = windows.NewCallback(func(h windows.HWND, out *windows.HWND) uintptr {
	name := make([]uint16, 64)
	if n, err := windows.GetClassName(h, &name[0], int32(len(name))); err == nil && windows.UTF16ToString(name[:n]) == trayClass {
		*out = h
		return 0
	}
	return 1
})

// message 是 MSG。
type message struct {
	Wnd            uintptr
	Message        uint32
	Wparam, Lparam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

func pumpMessages() {
	get, translate, dispatch := user32.NewProc("GetMessageW"), user32.NewProc("TranslateMessage"), user32.NewProc("DispatchMessageW")
	var m message
	for {
		if got, _, _ := get.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(got) <= 0 {
			return
		}
		_, _, _ = translate.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = dispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
}
