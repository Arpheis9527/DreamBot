package main

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type backupItem struct {
	Name    string `json:"name"`
	Dir     string `json:"dir"`
	ModTime int64  `json:"mtime"`
	Content string `json:"content"`
}

// backupRoots 备份目录：优先桌面，其次是程序目录旁的「备份」（桌面被安全软件拦住时用）。
func (s *Server) backupRoots() []string {
	roots := []string{backupRoot()}
	alt := filepath.Join(filepath.Dir(s.groupRoot()), "备份")
	if filepath.Clean(alt) != filepath.Clean(roots[0]) {
		roots = append(roots, alt)
	}
	return roots
}

// handleBackups 自动扫描备份目录，把可用的 keys.json 列出来。
func (s *Server) handleBackups(w http.ResponseWriter, r *http.Request) {
	roots := s.backupRoots()
	seen := map[string]bool{}
	var items []backupItem
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "DreamBot备份") {
				continue
			}
			dir := filepath.Join(root, e.Name())
			if seen[dir] {
				continue
			}
			path := filepath.Join(dir, "keys.json")
			body, err := os.ReadFile(path)
			if err != nil || len(body) == 0 {
				continue
			}
			seen[dir] = true
			info, _ := e.Info()
			var mod int64
			if info != nil {
				mod = info.ModTime().Unix()
			}
			items = append(items, backupItem{Name: e.Name(), Dir: dir, ModTime: mod, Content: string(body)})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ModTime > items[j].ModTime })
	s.writeJSON(w, 200, map[string]any{"items": items, "root": roots[0], "roots": roots})
}
