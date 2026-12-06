//go:build windows

package main

import "golang.org/x/sys/windows"

// initConsoleUTF8 把 Windows 控制台切到 UTF-8，避免中文提示显示成乱码。
func initConsoleUTF8() {
	_ = windows.SetConsoleOutputCP(65001)
	_ = windows.SetConsoleCP(65001)
}
