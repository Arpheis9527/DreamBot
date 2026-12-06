package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// serverCheck 打印服务器模式的就绪状态，用于部署后自检：
// 密钥文件是否存在、口令文件是否存在且能解开、定时时间与下次运行时间。
func serverCheck(keyfile, passwordFile, dailyAt string) int {
	fmt.Println("DreamBot 服务器模式自检")
	fmt.Println("  密钥文件：", keyfile)
	ready := true
	if st, err := os.Stat(keyfile); err != nil {
		fmt.Println("    状态：不存在（等待导入主号密文）")
		ready = false
	} else {
		fmt.Printf("    状态：存在（%d 字节，修改时间 %s）\n", st.Size(), st.ModTime().Format("2006-01-02 15:04"))
	}

	if passwordFile == "" {
		fmt.Println("  解锁口令：未配置 -password-file")
		ready = false
	} else if _, err := os.Stat(passwordFile); err != nil {
		fmt.Println("  解锁口令：", passwordFile, "（不存在）")
		ready = false
	} else {
		fmt.Println("  解锁口令：", passwordFile, "（存在）")
	}

	if ready {
		ks := NewKeystore(keyfile, 0)
		if err := ks.Load(); err != nil {
			fmt.Println("  解锁测试：读文件失败：", err)
			ready = false
		} else {
			pw, err := os.ReadFile(passwordFile)
			if err != nil {
				fmt.Println("  解锁测试：读口令文件失败：", err)
				ready = false
			} else if err := ks.Unlock(strings.TrimSpace(string(pw))); err != nil {
				fmt.Println("  解锁测试：失败（口令不对或文件损坏）：", err)
				ready = false
			} else {
				fmt.Printf("  解锁测试：通过（%d 个账号）\n", len(ks.Seats()))
				ks.Lock()
			}
		}
	}

	at := strings.TrimSpace(dailyAt)
	if at == "" {
		at = "01:00"
	}
	fmt.Println("  每日定时：", at, "（UTC+8）")
	if next, err := nextDailyRun(at, time.Now()); err == nil {
		fmt.Println("  下次运行：", next.Format("2006-01-02 15:04"), "（UTC+8）")
	} else {
		fmt.Println("  下次运行：无法解析 -daily-at：", err)
		ready = false
	}

	if ready {
		fmt.Println("结论：就绪，可以自动运行")
		return 0
	}
	fmt.Println("结论：未就绪 —— 用部署工具上传主号密文和口令，或执行 dreambot -add master 导入")
	return 2
}

// nextDailyRun 计算下一次 HH:MM（按 UTC+8）。
func nextDailyRun(at string, now time.Time) (time.Time, error) {
	var h, m int
	if _, err := fmt.Sscanf(at, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return time.Time{}, fmt.Errorf("时间格式应为 HH:MM")
	}
	cst := time.FixedZone("UTC+8", 8*3600)
	n := now.In(cst)
	next := time.Date(n.Year(), n.Month(), n.Day(), h, m, 0, 0, cst)
	if !next.After(n) {
		next = next.AddDate(0, 0, 1)
	}
	return next, nil
}

// serverReadinessLine 用于服务器模式启动日志的一行摘要。
func serverReadinessLine(keyfile, passwordFile string) string {
	if _, err := os.Stat(keyfile); err != nil {
		return "密钥未导入（等待 " + filepath.Base(keyfile) + "）"
	}
	if passwordFile == "" {
		return "未配置解锁口令文件"
	}
	if _, err := os.Stat(passwordFile); err != nil {
		return "解锁口令文件不存在"
	}
	return "密钥与口令已就位"
}
