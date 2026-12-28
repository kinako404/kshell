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

func findWindow(class string) uintptr {
	name, err := windows.UTF16PtrFromString(class)
	if err != nil {
		return 0
	}
	h, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(name)), 0)
	return h
}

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
	// GitHub 的 ARM 机器停在首次登录的隐私设置页，那时系统不收图标；关掉它，图标应该自己出来
	if !trayTakesIcons() {
		t.Log("桌面还没准备好")
		time.Sleep(3 * time.Second)
		if findWindow("SystrayClass") != 0 {
			t.Error("系统还不收图标就加了")
		}
		out, err := exec.Command("powershell", "-NoProfile", "-Command", `
			Get-Process | Where-Object { $_.SessionId -ne 0 } | Select-Object -ExpandProperty ProcessName | Sort-Object -Unique
			New-Item -Force HKLM:\SOFTWARE\Policies\Microsoft\Windows\OOBE | Set-ItemProperty -Name DisablePrivacyExperience -Value 1
			Stop-Process -Force -ErrorAction SilentlyContinue -Name WWAHost,CloudExperienceHostBroker,UserOOBEBroker,msoobe,FirstLogonAnim
			Start-Sleep 2
			Stop-Process -Force -ErrorAction SilentlyContinue -Name explorer
			Start-Sleep 3
			if (-not (Get-Process explorer -ErrorAction SilentlyContinue)) { Start-Process explorer }`).CombinedOutput()
		t.Logf("%v %s", err, strings.Join(strings.Fields(string(out)), " "))
	}
	var tray uintptr
	for i := 0; tray == 0; i++ {
		if i == 90 {
			t.Fatal("没有托盘图标")
		}
		time.Sleep(time.Second)
		tray = findWindow("SystrayClass")
	}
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
