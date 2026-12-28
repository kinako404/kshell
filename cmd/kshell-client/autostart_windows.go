package main

import (
	"errors"
	"os"

	"golang.org/x/sys/windows/registry"
)

// 开机自启记在当前用户的注册表里。在任务管理器里禁用时，系统另记在 approvedKey 下。
const (
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	approvedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
	runName     = "kshell-client"
)

func autostartCommand() (string, error) {
	exe, err := os.Executable()
	return `"` + exe + `" -background`, err
}

func autostartValue() string {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(runName)
	return v
}

func autostartOn() bool {
	if autostartValue() == "" {
		return false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, approvedKey, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer k.Close()
	b, _, err := k.GetBinaryValue(runName)
	return err != nil || len(b) == 0 || b[0]&1 == 0
}

func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(runName); !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	if a, err := registry.OpenKey(registry.CURRENT_USER, approvedKey, registry.SET_VALUE); err == nil {
		_ = a.DeleteValue(runName)
		a.Close()
	}
	cmd, err := autostartCommand()
	if err != nil {
		return err
	}
	return k.SetStringValue(runName, cmd)
}

// fixAutostart：程序换了地方，让自启跟过来。
func fixAutostart() error {
	if cmd, err := autostartCommand(); err != nil || !autostartOn() || autostartValue() == cmd {
		return err
	}
	return setAutostart(true)
}
