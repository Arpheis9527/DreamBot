package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
)

// handleRestore 从备份的 keys.json 恢复到一个账号组：校验能解密后落盘并切换过去。
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Group    string `json:"group"`
		Content  string `json:"content"`
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(b.Content) == 0 || len(b.Content) > 4<<20 {
		s.fail(w, 400, fmt.Errorf("备份文件内容为空或过大"))
		return
	}
	if strings.TrimSpace(b.Password) == "" {
		s.fail(w, 400, fmt.Errorf("要输入备份文件的解锁密码"))
		return
	}
	group := sanitizeGroup(b.Group)
	if group == "" {
		group = "备份恢复"
	}
	if !s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("恢复会切换账号组，请先上锁"))
		return
	}
	root := s.groupRoot()
	path := groupVaultPath(root, group)
	if err := atomicPrivateWrite(path, []byte(strings.TrimSpace(b.Content)+"\n")); err != nil {
		s.fail(w, 400, fmt.Errorf("写备份文件失败：%w", err))
		return
	}
	// 校验：能加载且密码正确才算有效备份
	probe := NewKeystore(path, 0)
	if err := probe.Load(); err != nil {
		_ = os.Remove(path)
		s.fail(w, 400, fmt.Errorf("不是有效的 DreamBot 备份文件：%w", err))
		return
	}
	if err := probe.Unlock(b.Password); err != nil {
		_ = os.Remove(path)
		s.fail(w, 400, fmt.Errorf("密码不对，或备份文件已损坏：%w", err))
		return
	}
	seats := len(probe.Seats())
	probe.Lock()
	if err := s.switchGroup(group); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "已从备份恢复账号组「%s」，共 %d 个账号", group, seats)
	s.writeJSON(w, 200, map[string]any{"group": group, "seats": seats})
}
