//go:build windows

package main

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	childJobMu sync.Mutex
	childJob   windows.Handle
)

// prepareChildProcess 让后台子进程不弹黑框。
func prepareChildProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008}
}

// ensureChildJob 建一个「本进程退出就一起结束」的作业对象。
func ensureChildJob() windows.Handle {
	childJobMu.Lock()
	defer childJobMu.Unlock()
	if childJob != 0 {
		return childJob
	}
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(h)
		return 0
	}
	childJob = h
	return h
}

// attachChildToJob 把子进程放进作业对象：本进程一退出（正常关窗或被杀），
// 子进程也会跟着结束，不会留下占着端口和 exe 的僵尸进程。
func attachChildToJob(p *os.Process) {
	if p == nil {
		return
	}
	h := ensureChildJob()
	if h == 0 {
		return
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(p.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(ph)
	_ = windows.AssignProcessToJobObject(h, ph)
}
