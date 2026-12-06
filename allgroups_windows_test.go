//go:build windows

package main

import (
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 验证「子进程放进 job 后，job 一关就被结束」这条机制真的成立。
func TestJobObjectKillsChild(t *testing.T) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Skipf("建不出 job：%v", err)
	}
	defer windows.CloseHandle(h)
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		t.Skipf("设置 job 失败：%v", err)
	}

	cmd := exec.Command("cmd", "/c", "timeout", "/t", "30", "/nobreak")
	prepareChildProcess(cmd)
	if err := cmd.Start(); err != nil {
		t.Skipf("起子进程失败：%v", err)
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatalf("OpenProcess: %v", err)
	}
	if err := windows.AssignProcessToJobObject(h, ph); err != nil {
		windows.CloseHandle(ph)
		t.Fatalf("放进 job 失败：%v", err)
	}
	windows.CloseHandle(ph)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err := windows.TerminateJobObject(h, 1); err != nil {
		t.Fatalf("TerminateJobObject: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("job 关掉后子进程还活着")
	}
}
