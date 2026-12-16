package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// currentGroup 返回当前密钥文件所属的账号组（data 下的子目录名）。
func (s *Server) currentGroup() string {
	if s.ks == nil || s.ks.Path() == "" {
		return defaultGroupName
	}
	return filepath.Base(filepath.Dir(s.ks.Path()))
}

// switchGroup 在锁定状态下切换到另一个账号组（目录不存在则会在导入时创建）。
// groupRoot 账号组所在目录：以当前密钥文件位置为准。
// 安卓上程序目录是 /system/bin（只读），不能用 dataRoot()。
func (s *Server) groupRoot() string {
	if s.ks != nil && s.ks.Path() != "" {
		// keys.json 在 <root>/<组名>/keys.json，组根目录要再往上一层
		return filepath.Dir(filepath.Dir(s.ks.Path()))
	}
	return dataRoot()
}

func (s *Server) switchGroup(name string) error {
	name = sanitizeGroup(name)
	root := s.groupRoot()
	path := groupVaultPath(root, name)
	if s.ks != nil && filepath.Clean(path) == filepath.Clean(s.ks.Path()) {
		return nil
	}
	oldDir := ""
	if s.ks != nil && s.ks.Path() != "" {
		oldDir = filepath.Dir(s.ks.Path())
	}
	if !s.ks.Locked() {
		return fmt.Errorf("请先上锁再切换账号组")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := protectDirectory(dir, true); err != nil {
		return fmt.Errorf("账号组目录权限无法收紧：%w", err)
	}
	ks := NewKeystore(path, s.ks.IdleLimit())
	if err := ks.Load(); err != nil {
		return err
	}
	settings, err := LoadSettings(path+".settings.json", s.chain.chainID)
	if err != nil {
		return err
	}
	s.ks = ks
	s.settings = settings
	s.chain.journalPath = path + ".pending.json"
	s.run.ks = ks
	s.run.settings = settings
	s.run.Detach()
	s.startContract = ""
	// 旧组的内存态全部清掉
	s.st.Set(func(v *View) {
		v.Seats, v.Master, v.Contract, v.Config, v.Rows, v.Overview = nil, "", "", nil, nil, nil
		v.Delegations, v.DelegationError, v.MasterReady = nil, "", false
	})
	// 旧组如果是空的（没有密钥文件），顺手删掉，别让用户看到空文件夹。
	if oldDir != "" && oldDir != filepath.Dir(path) {
		if _, err := os.Stat(filepath.Join(oldDir, "keys.json")); os.IsNotExist(err) {
			_ = os.Remove(oldDir)
		}
	}
	// 记住上次用的组，下次启动直接进入它
	rememberGroup(root, name)
	return nil
}

func (s *Server) handleGroups(w http.ResponseWriter, r *http.Request) {
	root := s.groupRoot()
	groups := listGroups(root)
	s.writeJSON(w, 200, map[string]any{
		"groups":  groups,
		"current": s.currentGroup(),
		"root":    root,
	})
}

func (s *Server) handleGroupSwitch(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if b.Name == "" {
		s.fail(w, 400, fmt.Errorf("账号组名称不能为空"))
		return
	}
	if !s.st.TryBusy("切换账号组") {
		s.fail(w, 400, fmt.Errorf("请等待当前操作结束"))
		return
	}
	defer s.st.Idle()
	if err := s.switchGroup(b.Name); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleGroupCreate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	name := sanitizeGroup(b.Name)
	root := s.groupRoot()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := protectDirectory(dir, true); err != nil {
		s.fail(w, 400, fmt.Errorf("收紧目录权限失败：%w", err))
		return
	}
	s.writeJSON(w, 200, map[string]any{"group": name})
}

func (s *Server) handleGroupRename(w http.ResponseWriter, r *http.Request) {
	var b struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	from := sanitizeGroup(b.From)
	to := sanitizeGroup(b.To)
	if from == to {
		s.fail(w, 400, fmt.Errorf("新名字和旧名字一样"))
		return
	}
	if !s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("改名会移动密钥目录，请先上锁"))
		return
	}
	root := s.groupRoot()
	src := filepath.Join(root, from)
	dst := filepath.Join(root, to)
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		s.fail(w, 400, fmt.Errorf("账号组「%s」不存在", from))
		return
	}
	if _, err := os.Stat(dst); err == nil {
		s.fail(w, 400, fmt.Errorf("已经有叫「%s」的账号组了", to))
		return
	}
	if err := os.Rename(src, dst); err != nil {
		s.fail(w, 400, fmt.Errorf("改名失败：%w", err))
		return
	}
	if s.currentGroup() == from {
		if err := s.switchGroup(to); err != nil {
			s.fail(w, 400, err)
			return
		}
	}
	s.st.Logf("ok", "账号组「%s」已改名为「%s」", from, to)
	s.writeJSON(w, 200, map[string]any{"from": from, "to": to})
}
