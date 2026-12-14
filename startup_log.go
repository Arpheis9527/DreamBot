package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// 没有控制台窗口时（-H=windowsgui 构建），启动日志写到这里，
// 方便排查问题；控制台构建仍然同时输出到终端。
var startupLogFile *os.File
var startupLogOnce sync.Once

func setupStartupLog(appName string) {
	startupLogOnce.Do(func() {
		dir, err := os.UserCacheDir()
		if err != nil || dir == "" {
			dir = os.TempDir()
		}
		dir = filepath.Join(dir, appName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return
		}
		p := filepath.Join(dir, "启动日志.txt")
		// 超过 2MB 就滚一份，避免无限增长
		if st, err := os.Stat(p); err == nil && st.Size() > 2<<20 {
			_ = os.Remove(p + ".old")
			_ = os.Rename(p, p+".old")
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		startupLogFile = f
		log.SetOutput(io.MultiWriter(os.Stderr, f))
	})
}
