package main

import (
	"net/http"
	"sync"
)

// updateChange 更新公告里的一条：kind = 新增 / 优化 / 修复 / 调整
type updateChange struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// updateProgress 应用内更新的实时进度，页面轮询 /api/update/status 显示进度条。
type updateProgress struct {
	Running bool   `json:"running"`
	Stage   string `json:"stage"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Percent int    `json:"percent"`
	Error   string `json:"error"`
}

type updateTracker struct {
	mu sync.Mutex
	v  updateProgress
}

var updateState = &updateTracker{}

func (u *updateTracker) recalc() {
	if u.v.Total > 0 {
		p := int(u.v.Done * 100 / u.v.Total)
		if p > 100 {
			p = 100
		}
		u.v.Percent = p
	}
}

func updateProgressBegin(stage string, total int64) {
	updateState.mu.Lock()
	defer updateState.mu.Unlock()
	updateState.v = updateProgress{Running: true, Stage: stage, Total: total}
}

func updateProgressSetTotal(total int64) {
	updateState.mu.Lock()
	defer updateState.mu.Unlock()
	if total > 0 {
		updateState.v.Total = total
	}
	updateState.recalc()
}

func updateProgressAdd(n int64) {
	updateState.mu.Lock()
	defer updateState.mu.Unlock()
	updateState.v.Done += n
	updateState.recalc()
}

func updateProgressStage(stage string) {
	updateState.mu.Lock()
	defer updateState.mu.Unlock()
	updateState.v.Stage = stage
}

func updateProgressEnd(err error) {
	updateState.mu.Lock()
	defer updateState.mu.Unlock()
	updateState.v.Running = false
	if err != nil {
		updateState.v.Error = err.Error()
		updateState.v.Stage = "失败"
		return
	}
	updateState.v.Percent = 100
	updateState.v.Stage = "完成"
}

// handleUpdateStatus 给页面轮询：当前是否在下载、已下多少、百分比。
func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	updateState.mu.Lock()
	v := updateState.v
	updateState.mu.Unlock()
	s.writeJSON(w, 200, map[string]any{
		"progress": v,
		"current":  appVersion,
	})
}
