package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	bip39 "github.com/tyler-smith/go-bip39"
)

// handleGroupCreateMnemonic 用一条助记词新建一个账号组（不往当前组里加号）。
// masterIndex < 0 表示用第一个派生号当主号。
func (s *Server) handleGroupCreateMnemonic(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name        string `json:"name"`
		Mnemonic    string `json:"mnemonic"`
		Start       int    `json:"start"`
		Count       int    `json:"count"`
		MasterIndex int    `json:"masterIndex"`
		Password    string `json:"password"`
	}
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("请先解锁（要用同一个密码建新组）"))
		return
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		s.fail(w, 400, fmt.Errorf("组名不能为空"))
		return
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || name == "." || name == ".." {
		s.fail(w, 400, fmt.Errorf("组名不能包含特殊字符"))
		return
	}
	if strings.TrimSpace(b.Password) == "" {
		s.fail(w, 400, fmt.Errorf("需要密钥库密码"))
		return
	}
	if b.Count <= 0 {
		b.Count = 24
	}
	if err := validateDerivation(b.Start, b.Count); err != nil {
		s.fail(w, 400, err)
		return
	}
	mnemonic := strings.Join(strings.Fields(b.Mnemonic), " ")
	if !bip39.IsMnemonicValid(mnemonic) {
		s.fail(w, 400, fmt.Errorf("助记词校验不过：有单词拼错或顺序不对"))
		return
	}

	root := s.groupRoot()
	for _, g := range listGroups(root) {
		if g == name {
			s.fail(w, 400, fmt.Errorf("已经有同名的组「%s」", name))
			return
		}
	}
	dir := filepath.Join(root, name)
	keyfile := filepath.Join(dir, "keys.json")
	if _, err := os.Stat(keyfile); err == nil {
		s.fail(w, 400, fmt.Errorf("已经有同名的组「%s」", name))
		return
	}

	var added int
	var masterAddr string
	err := s.busy("新建账号组", func(context.Context) error {
		nk := NewKeystore(keyfile, 0)
		if err := nk.Load(); err != nil {
			return err
		}
		n, err := nk.AddDerived(b.Password, mnemonic, b.Start, b.Count, "队员", b.MasterIndex < 0)
		if err != nil {
			return err
		}
		added = n
		if b.MasterIndex >= 0 {
			idx := b.MasterIndex
			if idx < b.Start || idx >= b.Start+b.Count {
				return fmt.Errorf("主号序号 %d 不在 %d~%d 范围内", idx, b.Start, b.Start+b.Count-1)
			}
			key, addr, derr := derive(mnemonic, fmt.Sprintf("m/44'/60'/0'/0/%d", idx))
			wipeKey(key)
			if derr != nil {
				return derr
			}
			if err := nk.SetMaster(b.Password, addr); err != nil {
				return err
			}
			masterAddr = addr.Hex()
		}
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "已用一条助记词新建账号组「%s」：派生 %d 个号，主号 %s", name, added, masterAddr)
	s.writeJSON(w, 200, map[string]any{"group": name, "added": added, "master": masterAddr})
}
