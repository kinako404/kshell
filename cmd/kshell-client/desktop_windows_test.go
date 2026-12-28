package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func shownWindow(title string) bool {
	found := false
	_ = windows.EnumWindows(syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		buf := make([]uint16, 300)
		_, _, _ = user32.NewProc("GetWindowTextW").Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if windows.IsWindowVisible(h) && strings.HasPrefix(windows.UTF16ToString(buf), title) {
			found = true
			return 0
		}
		return 1
	}), nil)
	return found
}

// 真的打开窗口、点托盘菜单、改注册表，所以只在一次性的机器上跑。
func TestTray(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("只在 GitHub Actions 里跑")
	}
	exe, home := build(t), t.TempDir()
	defer func() { _ = setAutostart(false) }()
	cmd := exec.Command(exe, "-background")
	cmd.Env = append(os.Environ(), "AppData="+home, "KSHELL_URL=", "KSHELL_TOKEN=")
	run(t, cmd)
	var tray uintptr
	eventually(t, "托盘图标", func() bool {
		tray = findWindow("SystrayClass")
		return tray != 0
	})
	time.Sleep(2 * time.Second)
	if shownWindow("kshell 客户端") {
		t.Error("后台启动却打开了窗口")
	}
	// 编号是 trayReady 里加菜单的顺序，分隔线也算
	const wmCommand, window, auto, quit = 0x0111, 3, 5, 7
	click := func(id uintptr) {
		_, _, _ = user32.NewProc("PostMessageW").Call(tray, wmCommand, id, 0)
	}
	click(window)
	for i := 0; !shownWindow("kshell 客户端"); i++ {
		if i == 60 {
			t.Fatal("没有弹出窗口")
		}
		time.Sleep(time.Second)
	}
	t.Log("窗口弹出来了")

	click(auto)
	eventually(t, "写好自启项", autostartOn)
	if got, want := autostartValue(), `"`+exe+`" -background`; !strings.EqualFold(got, want) {
		t.Errorf("自启命令是 %s，应为 %s", got, want)
	}
	time.Sleep(1500 * time.Millisecond)
	click(auto)
	eventually(t, "删掉自启项", func() bool { return !autostartOn() })

	click(quit)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(15 * time.Second):
		t.Error("点了退出还在跑")
	}
	if findWindow("SystrayClass") != 0 {
		t.Error("退出后托盘还在")
	}
}
