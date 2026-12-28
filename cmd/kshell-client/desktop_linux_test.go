package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type watcher chan dbus.Sender

func (w watcher) RegisterStatusNotifierItem(_ string, from dbus.Sender) *dbus.Error {
	w <- from
	return nil
}

// 在单独的会话总线上假装是桌面的托盘，点菜单，看窗口、自启和退出。
func TestTray(t *testing.T) {
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("没有 dbus-daemon")
	}
	exe, home := build(t), t.TempDir()
	bus := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	out, err := bus.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	run(t, bus)
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	addr = strings.TrimSpace(addr)
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	seen := make(watcher, 5)
	if err := conn.Export(seen, "/StatusNotifierWatcher", "org.kde.StatusNotifierWatcher"); err != nil {
		t.Fatal(err)
	}

	// 只有一个假的 xdg-open，把地址记下来
	bin, opened := t.TempDir(), filepath.Join(home, "opened")
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), fmt.Appendf(nil, "#!/bin/sh\necho \"$1\" >> '%s'\n", opened), 0o755); err != nil {
		t.Fatal(err)
	}
	windows := func() int {
		b, _ := os.ReadFile(opened)
		return strings.Count(string(b), "/?k=")
	}
	cmd := exec.Command(exe, "-background")
	cmd.Env = []string{"PATH=" + bin, "HOME=" + home, "XDG_CONFIG_HOME=" + home, "DISPLAY=:99", "DBUS_SESSION_BUS_ADDRESS=" + addr}
	run(t, cmd)
	time.Sleep(time.Second)
	// 桌面的托盘后来才启动，也要能出现
	if _, err := conn.RequestName("org.kde.StatusNotifierWatcher", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	var from dbus.Sender
	select {
	case from = <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("没有托盘图标")
	}
	if windows() != 0 {
		t.Error("后台启动却打开了窗口")
	}
	menu := conn.Object(string(from), "/StatusNotifierItem/menu")
	item := conn.Object(string(from), "/StatusNotifierItem")
	click := func(label string) {
		t.Helper()
		eventually(t, "菜单里的 "+label, func() bool {
			var rev uint32
			var root struct {
				ID    int32
				Props map[string]dbus.Variant
				Kids  []dbus.Variant
			}
			if err := menu.Call("com.canonical.dbusmenu.GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &root); err != nil {
				t.Fatal(err)
			}
			for _, k := range root.Kids {
				f := k.Value().([]any)
				if p := f[1].(map[string]dbus.Variant); p["label"].Value() == label {
					return menu.Call("com.canonical.dbusmenu.Event", 0, f[0], "clicked", dbus.MakeVariant(""), uint32(0)).Err == nil
				}
			}
			return false
		})
	}
	if v, err := item.GetProperty("org.kde.StatusNotifierItem.ToolTip"); err != nil || !strings.Contains(v.String(), "没有连接") {
		t.Errorf("提示不对: %v %v", v, err)
	}

	click("打开窗口")
	eventually(t, "点菜单打开窗口", func() bool { return windows() == 1 })
	if err := item.Call("org.kde.StatusNotifierItem.Activate", 0, int32(0), int32(0)).Err; err != nil {
		t.Error(err)
	}
	eventually(t, "点图标打开窗口", func() bool { return windows() == 2 })
	click("连接") // 还没填设置，打开窗口让用户填
	eventually(t, "没设置时打开窗口", func() bool { return windows() == 3 })

	auto := filepath.Join(home, "autostart", "kshell-client.desktop")
	click("开机自动启动")
	eventually(t, "写好自启项", func() bool {
		b, _ := os.ReadFile(auto)
		return strings.Contains(string(b), "Exec=\""+exe+"\" -background\n")
	})
	time.Sleep(200 * time.Millisecond)
	click("开机自动启动")
	eventually(t, "删掉自启项", func() bool {
		_, err := os.Stat(auto)
		return os.IsNotExist(err)
	})
	click("退出程序")
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("点了退出还在跑")
	}
}
