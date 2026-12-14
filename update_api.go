package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// UpdateInfo 是“检查更新”接口返回给界面的信息，三端统一格式。
type UpdateInfo struct {
	Current     string `json:"current"`
	Latest      string `json:"latest"`
	Available   bool   `json:"available"`
	Notes       string `json:"notes,omitempty"`
	Changes     []updateChange `json:"changes,omitempty"`
	DownloadURL string `json:"downloadUrl,omitempty"`
	CanApply    bool   `json:"canApply"`
	Error       string `json:"error,omitempty"`
}

// versionNewer 粗略比较 vX.Y.Z：latest 比 current 新则返回 true。
func versionNewer(latest, current string) bool {
	strip := func(s string) []int {
		s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "v"), "V")
		if i := strings.IndexAny(s, "-+ "); i >= 0 {
			s = s[:i]
		}
		parts := strings.Split(s, ".")
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			n, _ := strconv.Atoi(p)
			out = append(out, n)
		}
		return out
	}
	a, b := strip(latest), strip(current)
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// handleUpdateCheck 真的去 GitHub 查最新版本（所有平台都可用）。
func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := checkPCUpdate(ctx)
	if err != nil {
		s.writeJSON(w, 200, UpdateInfo{Current: appVersion, Error: "检查失败：" + err.Error()})
		return
	}
	if info.Current == "" {
		info.Current = appVersion
	}
	s.writeJSON(w, 200, info)
}

// handleUpdateApply 桌面端下载并安装更新；安装过程中程序会退出并重启。
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	info, err := checkPCUpdate(ctx)
	if err != nil {
		s.fail(w, 400, fmt.Errorf("检查更新失败：%w", err))
		return
	}
	if !info.Available {
		s.fail(w, 400, fmt.Errorf("已经是最新版本 %s", info.Current))
		return
	}
	if !info.CanApply {
		s.fail(w, 400, fmt.Errorf("这个平台不能自动安装，请手动下载：%s", info.DownloadURL))
		return
	}
	if err := applyPCUpdate(ctx); err != nil {
		s.fail(w, 400, fmt.Errorf("安装更新失败：%w", err))
		return
	}
	s.ok(w)
	// 留出时间把响应发回页面，然后退出让更新脚本替换程序。
	go func() {
		time.Sleep(1500 * time.Millisecond)
		os.Exit(0)
	}()
}

// handleChampions 返回本地全部账号的累计影帝次数（jiaziCount），不依赖合约/名册是否已连上。
func (s *Server) handleChampions(w http.ResponseWriter, r *http.Request) {
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("先解锁"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	addrs := s.run.localAddresses()
	counts, err := s.chain.championCounts(ctx, addrs)
	if err != nil {
		s.fail(w, 400, fmt.Errorf("读取影帝次数失败：%w", err))
		return
	}
	out := make(map[string]uint64, len(counts))
	qualified, raw, target := 0, 0, 24
	enabled := false
	master := s.ks.Master()
	if master != nil {
		if st := s.run.settings.Get(); st.ChampionRotate {
			enabled = true
			if st.ChampionTarget > 0 {
				target = st.ChampionTarget
			}
		}
		bounds, _ := s.chain.arenaMasterOfBatch(ctx, addrs)
		for a, c := range counts {
			out[strings.ToLower(a.Hex())] = c
			if c == 0 {
				continue
			}
			raw++
			if a == master.Address {
				qualified++
				continue
			}
			if bounds[a] == master.Address {
				qualified++
			}
		}
	}
	phase := ""
	if enabled {
		if qualified >= target {
			phase = "winners"
		} else {
			phase = "accumulate"
		}
	}
	s.writeJSON(w, 200, map[string]any{
		"counts": out, "checked": len(addrs),
		"enabled": enabled, "qualified": qualified, "raw": raw, "target": target, "phase": phase,
	})
}
