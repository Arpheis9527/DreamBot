//go:build !windows

package main

import "errors"

func desktopSupported() bool { return false }

func runWindow(url, title, dataPath string) error {
	return errors.New("当前系统没有原生窗口")
}
