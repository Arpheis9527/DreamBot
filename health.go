package main

import (
	"context"
	"net/http"
	"time"
)

// handleHealth 给部署工具/运维用的自检：版本、锁、账号数、每日记录、链上连通性。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"version":  appVersion,
		"locked":   s.ks.Locked(),
		"hasVault": s.ks.Exists(),
		"daily":    s.dailyStatus(),
	}
	if !s.ks.Locked() {
		out["seats"] = len(s.ks.Seats())
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if block, err := s.chain.BlockNumber(ctx); err != nil {
		out["chain"] = "error"
		out["chainError"] = err.Error()
	} else {
		out["chain"] = "ok"
		out["block"] = block
	}
	s.writeJSON(w, 200, out)
}
