//go:build !windows

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// 开机自启是桌面登录时运行的 autostart/kshell-client.desktop。

func autostartFile() (string, error) {
	base, err := os.UserConfigDir()
	return filepath.Join(base, "autostart", "kshell-client.desktop"), err
}

func autostartEntry() (string, error) {
	exe, err := os.Executable()
	// 先按 Exec 的规则加引号，% 要写两个，再按字符串的规则转义反斜杠
	exe = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`, `%`, `%%`).Replace(exe)
	exe = strings.ReplaceAll(exe, `\`, `\\`)
	return "[Desktop Entry]\nType=Application\nName=kshell 客户端\nExec=\"" + exe + "\" -background\nTerminal=false\n", err
}

func autostartOn() bool {
	file, err := autostartFile()
	if err != nil {
		return false
	}
	b, err := os.ReadFile(file)
	return err == nil && !strings.Contains(string(b), "Hidden=true") && !strings.Contains(string(b), "X-GNOME-Autostart-enabled=false")
}

func setAutostart(on bool) error {
	file, err := autostartFile()
	if err != nil {
		return err
	}
	if !on {
		if err := os.Remove(file); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	entry, err := autostartEntry()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(entry), 0o644)
}

// fixAutostart：程序换了地方，让自启跟过来。
func fixAutostart() error {
	if !autostartOn() {
		return nil
	}
	return setAutostart(true)
}
