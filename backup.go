package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// backupRoot 返回备份目录：优先桌面，取不到就用用户主目录。
func backupRoot() string {
	if d := os.Getenv("DREAMBOT_BACKUP_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "."
	}
	desk := filepath.Join(home, "Desktop")
	if st, err := os.Stat(desk); err == nil && st.IsDir() {
		return desk
	}
	return home
}

// handleBackup 把加密后的密钥文件复制一份到桌面，文件名带时间戳。
func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	src := s.ks.Path()
	if _, err := os.Stat(src); err != nil {
		s.fail(w, 400, fmt.Errorf("还没有密钥文件，先导入账号"))
		return
	}
	dir := filepath.Join(backupRoot(), "DreamBot备份-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0700); err != nil {
		// 桌面可能被安全软件/受控文件夹拦住，退回到程序目录旁的「备份」文件夹
		altRoot := filepath.Join(filepath.Dir(s.groupRoot()), "备份")
		dir = filepath.Join(altRoot, "DreamBot备份-"+time.Now().Format("20060102-150405"))
		if err2 := os.MkdirAll(dir, 0700); err2 != nil {
			s.fail(w, 400, fmt.Errorf("建备份目录失败（桌面和程序目录都不可写）：%w", err))
			return
		}
		s.st.Logf("warn", "桌面不可写，备份已改存到 %s", altRoot)
	}
	copied := 0
	for _, suffix := range []string{"", ".settings.json"} {
		body, err := os.ReadFile(src + suffix)
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)+suffix), body, 0600); err != nil {
			s.fail(w, 400, fmt.Errorf("写备份失败：%w", err))
			return
		}
		copied++
	}
	if copied == 0 {
		s.fail(w, 400, fmt.Errorf("没有可备份的文件"))
		return
	}
	s.st.Logf("ok", "已备份到 %s（加密文件，需要密码才能打开）", dir)
	s.writeJSON(w, 200, map[string]any{"dir": dir, "files": copied})
}
