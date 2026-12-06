//go:build !windows

package main

import "errors"

func desktopSupported() bool { return false }

func newDesktopUI(url, title string, iconID uint, dataPath string) (desktopUI, error) {
	return nil, errors.New("当前系统暂不支持原生窗口，改用浏览器")
}
