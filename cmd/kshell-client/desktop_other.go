//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
)

func hasDesktop() bool { return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" }

func leaveConsole() {}

func showError(string) {}

func openWindow(url string) error {
	fmt.Fprintln(os.Stderr, "界面地址（只能打开一次）:", url)
	for _, app := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"} {
		if exe, err := exec.LookPath(app); err == nil && os.Getuid() != 0 && launch(exe, appArgs(url)...) == nil {
			return nil
		}
	}
	if launch("xdg-open", url) != nil {
		fmt.Fprintln(os.Stderr, "没找到浏览器，把上面的地址复制到浏览器里打开")
	}
	return nil
}

func launch(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
