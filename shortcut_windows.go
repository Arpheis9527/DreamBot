//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	ole "github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows/registry"
)

// desktopDir 读取"桌面"的真实位置（兼容 OneDrive 重定向）。
// DREAMBOT_DESKTOP_DIR 可覆盖（便携/受限环境排查用）。
func desktopDir() string {
	if d := os.Getenv("DREAMBOT_DESKTOP_DIR"); d != "" {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		if v, _, err := k.GetStringValue("Desktop"); err == nil {
			if expanded, err := registry.ExpandString(v); err == nil && expanded != "" {
				if st, err := os.Stat(expanded); err == nil && st.IsDir() {
					return expanded
				}
			}
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Desktop")
}

// ensureDesktopShortcut 保证桌面快捷方式指向当前 exe。
// 已存在但指向旧位置（比如还在 U 盘上）时会重写，避免用户点旧快捷方式。
func ensureDesktopShortcut(exe string) error {
	if exe == "" {
		return fmt.Errorf("程序路径为空")
	}
	lnk := filepath.Join(desktopDir(), "DreamBot.lnk")
	_ = ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED)
	defer ole.CoUninitialize()

	unknown, err := oleutil.CreateObject("WScript.Shell")
	if err != nil {
		return fmt.Errorf("创建 WScript.Shell 失败: %w", err)
	}
	defer unknown.Release()
	ws, err := unknown.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return fmt.Errorf("取 IDispatch 失败: %w", err)
	}
	defer ws.Release()

	// 已有快捷方式：检查目标，指向当前 exe 就不动。
	if _, statErr := os.Stat(lnk); statErr == nil {
		if v, err := oleutil.CallMethod(ws, "CreateShortcut", lnk); err == nil {
			d := v.ToIDispatch()
			if d != nil {
				if p, err := oleutil.GetProperty(d, "TargetPath"); err == nil && p != nil {
					target := p.ToString()
					p.Clear()
					d.Release()
					if strings.EqualFold(filepath.Clean(target), filepath.Clean(exe)) {
						return nil
					}
				} else {
					d.Release()
				}
			}
		}
	}

	v, err := oleutil.CallMethod(ws, "CreateShortcut", lnk)
	if err != nil {
		return fmt.Errorf("CreateShortcut 失败: %w", err)
	}
	d := v.ToIDispatch()
	defer d.Release()

	if _, err := oleutil.PutProperty(d, "TargetPath", exe); err != nil {
		return fmt.Errorf("写 TargetPath 失败: %w", err)
	}
	oleutil.PutProperty(d, "WorkingDirectory", filepath.Dir(exe))
	oleutil.PutProperty(d, "IconLocation", exe+",0")
	oleutil.PutProperty(d, "Description", "DreamBot · 影帝评选")
	if _, err := oleutil.CallMethod(d, "Save"); err != nil {
		return fmt.Errorf("保存快捷方式失败: %w", err)
	}
	return nil
}
