package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/common"
)

// ImportRequest 是一次批量导入请求：一次解密、一次加密写盘。
type ImportRequest struct {
	Role     string
	Password string
	Entries  []string
	Labels   []string
}

type ImportResult struct {
	Added  []string `json:"added"`
	Failed []string `json:"failed"`
}

// ImportSecrets 把若干条私钥/助记词批量写入加密密钥库。
// 导入完成后密钥库保持锁定，用同一个密码解锁即可。
func (k *Keystore) ImportSecrets(req ImportRequest) (ImportResult, error) {
	var out ImportResult
	out.Added = []string{}
	out.Failed = []string{}

	if req.Role != "master" && req.Role != "member" {
		return out, fmt.Errorf("导入角色无效")
	}
	if len([]rune(req.Password)) < 8 {
		return out, fmt.Errorf("密码至少 8 位")
	}
	if len(req.Entries) == 0 {
		return out, fmt.Errorf("没有要导入的内容")
	}
	if len(req.Entries) > 200 {
		return out, fmt.Errorf("一次最多导入 200 个")
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	release, err := lockVault(k.path)
	if err != nil {
		return out, err
	}
	defer release()

	if err := k.reloadLocked(); err != nil {
		return out, err
	}

	var sec vaultSecret
	if k.vault != nil {
		plain, derr := decrypt(k.vault, req.Password)
		if derr != nil {
			return out, derr
		}
		uerr := json.Unmarshal(plain, &sec)
		wipe(plain)
		if uerr != nil {
			return out, fmt.Errorf("密钥文件内容损坏")
		}
	}

	have := map[common.Address]bool{}
	hasMaster := false
	for _, e := range sec.Seats {
		key, a, rerr := e.resolve()
		wipeKey(key)
		if rerr == nil {
			have[a] = true
		}
		if e.Kind == "master" {
			hasMaster = true
		}
	}
	if req.Role == "master" && hasMaster {
		return out, fmt.Errorf("已经有主号了，请用「子号」导入")
	}

	for i, raw := range req.Entries {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		entry, perr := parseSecret(raw, "")
		if perr != nil {
			out.Failed = append(out.Failed, fmt.Sprintf("第 %d 条：%v", i+1, perr))
			continue
		}
		key, addr, rerr := entry.resolve()
		wipeKey(key)
		if rerr != nil {
			out.Failed = append(out.Failed, fmt.Sprintf("第 %d 条：地址解析失败", i+1))
			continue
		}
		if have[addr] {
			out.Failed = append(out.Failed, fmt.Sprintf("第 %d 条：%s 已存在", i+1, short(addr)))
			continue
		}
		label := ""
		if i < len(req.Labels) {
			label = strings.TrimSpace(req.Labels[i])
		}
		if label == "" {
			label = short(addr)
		}
		entry.Index = len(sec.Seats)
		entry.Kind = req.Role
		entry.Label = label
		sec.Seats = append(sec.Seats, *entry)
		have[addr] = true
		out.Added = append(out.Added, addr.Hex())
		if req.Role == "master" {
			break
		}
	}

	if len(out.Added) == 0 {
		if len(out.Failed) > 0 {
			shown := out.Failed
			if len(shown) > 5 {
				shown = append(append([]string{}, shown[:5]...), fmt.Sprintf("…共 %d 条", len(out.Failed)))
			}
			return out, fmt.Errorf("没有导入任何新账号：%s", strings.Join(shown, "；"))
		}
		return out, fmt.Errorf("没有导入任何新账号")
	}
	if err := k.persist(&sec, req.Password); err != nil {
		return out, err
	}

	// 内存里已解锁的私钥与新的密钥文件不一致，强制回到锁定状态。
	wipeSeats(k.seats)
	k.seats = nil
	k.sources = nil
	k.locked = true
	return out, nil
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Role     string   `json:"role"`
		Group    string   `json:"group"`
		Password string   `json:"password"`
		Entries  []string `json:"entries"`
		Labels   []string `json:"labels"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if !s.st.TryBusy("导入账号") {
		s.fail(w, 400, fmt.Errorf("请等待当前操作结束"))
		return
	}
	defer s.st.Idle()

	// 组名留空、或 UI 传了中文“默认”，都归到当前组（目录名可能是 default）
	group := sanitizeGroup(b.Group)
	cur := s.currentGroup()
	if group == "" || (group == defaultGroupName && cur != "" && group != cur) {
		group = cur
	}
	target := s.ks
	foreign := false
	if group != "" && group != cur {
		// 导入到其它账号组：直接写那个组的密钥文件，不切换当前组，避免反复上锁/解锁
		foreign = true
		path := groupVaultPath(s.groupRoot(), group)
		target = NewKeystore(path, 0)
		if err := target.Load(); err != nil {
			s.fail(w, 400, err)
			return
		}
	}

	res, err := target.ImportSecrets(ImportRequest{
		Role: b.Role, Password: b.Password, Entries: b.Entries, Labels: b.Labels,
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if !foreign {
		// 导入用的密码就是解锁密码，直接解锁，省掉一次输入。
		_ = s.ks.Unlock(b.Password)
	}
	// 服务器模式：第一次导入时把口令落盘，重启后才能无人值守解锁。
	if s.passwordPath != "" {
		if _, statErr := os.Stat(s.passwordPath); os.IsNotExist(statErr) {
			if werr := atomicPrivateWrite(s.passwordPath, []byte(b.Password)); werr == nil {
				s.st.Logf("ok", "已保存解锁口令到 %s（0600）", s.passwordPath)
			}
		}
	}
	doneGroup := group
	if doneGroup == "" {
		doneGroup = s.currentGroup()
	}
	s.st.Logf("ok", "导入完成：新增 %d 个账号（账号组 %s）", len(res.Added), doneGroup)
	s.writeJSON(w, 200, map[string]any{
		"added": res.Added, "failed": res.Failed, "group": doneGroup, "current": s.currentGroup(),
	})
}
