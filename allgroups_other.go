//go:build !windows

package main

import (
	"os"
	"os/exec"
)

// prepareChildProcess 非 Windows 平台没有黑框问题。
func prepareChildProcess(cmd *exec.Cmd) {}

// attachChildToJob 非 Windows 平台没有作业对象，退出时靠父进程主动结束。
func attachChildToJob(p *os.Process) {}
