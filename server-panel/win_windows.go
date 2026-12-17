//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	panelMutex              windows.Handle
	procFindWindowW         = windows.NewLazySystemDLL("user32.dll").NewProc("FindWindowW")
	procShowWindow          = windows.NewLazySystemDLL("user32.dll").NewProc("ShowWindow")
	procSetForegroundWindow = windows.NewLazySystemDLL("user32.dll").NewProc("SetForegroundWindow")
	procMessageBoxW         = windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")
)

// panelFocusExisting：若已有面板实例在运行，把它的窗口恢复到前台并返回 true；
// 找不到窗口时弹框提示。这样双击多次不会“像没反应”。
func panelFocusExisting(title string) bool {
	name, err := windows.UTF16PtrFromString("Local\\DreamBotServerPanel")
	if err != nil {
		return false
	}
	h, merr := windows.CreateMutex(nil, false, name)
	already := merr == windows.ERROR_ALREADY_EXISTS || windows.GetLastError() == windows.ERROR_ALREADY_EXISTS
	if h != 0 && !already {
		panelMutex = h // 持有到进程退出
		return false
	}
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
	if !already {
		return false // 创建失败但非“已存在”，继续正常启动
	}
	t, _ := windows.UTF16PtrFromString(title)
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(t)))
	if hwnd != 0 {
		procShowWindow.Call(hwnd, 9) // SW_RESTORE
		procSetForegroundWindow.Call(hwnd)
	} else {
		panelMessageBox(title, "DreamBot 服务器操作面板已经在运行。\n如果看不到窗口，请在任务栏 / Alt+Tab 里找一下，或先结束旧的 DreamBot-ServerPanel.exe 进程再启动。")
	}
	return true
}

func panelMessageBox(title, text string) {
	t, err1 := windows.UTF16PtrFromString(title)
	m, err2 := windows.UTF16PtrFromString(text)
	if err1 != nil || err2 != nil {
		return
	}
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x40)
}
