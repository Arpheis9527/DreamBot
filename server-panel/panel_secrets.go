package main

// 服务器版操作面板：敏感字段落盘加密 + 本次会话内存里的服务器密码。
//
// 设计说明（安全边界）：
//   - server_panel.json 里的服务器密码、解锁口令（如以后加）、DeBox/TG token
//     一律使用 AES-256-GCM 加密，格式为 "enc:v1:" + base64(nonce|ciphertext)。
//     密钥由机器相关的 os.UserConfigDir() 派生，换机器/换用户后解不开，需要重填。
//   - 目前 /api/server/state 为了兼容现有面板仍会把已记住的服务器密码和
//     bot 凭证回传给本机页面（仍只监听本机、有 X-Token 保护）。后续如果要做到
//     "接口永不回传明文"，需要 state 改成 hasPassword/hasDeboxKey/hasTgToken
//     并由 UI 配合改为占位符输入，这一项已在缺口清单里列为 P1，待 UI 一起改。
//   - rememberPassword=false 时密码只保存在本进程内存（panelSessionPasswords），
//     不写盘，重启后丢失；但本次进程内的 deploy/action 仍可兜底使用。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"strings"
	"sync"
)

const panelSecretPrefix = "enc:v1:"

// panelSecretKey 从本机用户配置目录派生固定密钥（32 字节）。
// 常量前缀用于区分用途，避免和别的功能共用同一把密钥。
func panelSecretKey() []byte {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir = panelUserConfigRoot()
	}
	sum := sha256.Sum256([]byte("DreamBot-ServerPanel-v1|" + dir))
	return sum[:]
}

// encryptSecret 加密一个敏感字段；空串原样返回，已带 enc:v1: 前缀的视为已加密。
func encryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if strings.HasPrefix(plain, panelSecretPrefix) {
		return plain, nil
	}
	block, err := aes.NewCipher(panelSecretKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return panelSecretPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// decryptSecret 解密敏感字段；失败返回空串（不把坏数据/报错带进界面），
// 兼容旧版本留下的明文值。
func decryptSecret(stored string) string {
	if stored == "" {
		return ""
	}
	if !strings.HasPrefix(stored, panelSecretPrefix) {
		return stored
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, panelSecretPrefix))
	if err != nil {
		return ""
	}
	block, err := aes.NewCipher(panelSecretKey())
	if err != nil {
		return ""
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return ""
	}
	if len(raw) < gcm.NonceSize() {
		return ""
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return ""
	}
	return string(plain)
}

// panelEncryptConfig 返回一份敏感字段已加密的配置副本（不改调用方数据）。
func panelEncryptConfig(cfg PanelConfig) (PanelConfig, error) {
	out := cfg
	out.Servers = append([]PanelServer(nil), cfg.Servers...)
	for i := range out.Servers {
		enc, err := encryptSecret(out.Servers[i].Password)
		if err != nil {
			return cfg, err
		}
		out.Servers[i].Password = enc
	}
	var err error
	if out.Bot.DeBoxKey, err = encryptSecret(out.Bot.DeBoxKey); err != nil {
		return cfg, err
	}
	if out.Bot.TGToken, err = encryptSecret(out.Bot.TGToken); err != nil {
		return cfg, err
	}
	return out, nil
}

// panelDecryptConfig 返回一份敏感字段已解密的配置副本；解不开的字段按空处理。
func panelDecryptConfig(cfg PanelConfig) PanelConfig {
	out := cfg
	out.Servers = append([]PanelServer(nil), cfg.Servers...)
	for i := range out.Servers {
		out.Servers[i].Password = decryptSecret(out.Servers[i].Password)
	}
	out.Bot.DeBoxKey = decryptSecret(out.Bot.DeBoxKey)
	out.Bot.TGToken = decryptSecret(out.Bot.TGToken)
	return out
}

// ---------- 本次会话内存里的服务器密码 ----------

var (
	panelSessionMu        sync.Mutex
	panelSessionPasswords = map[string]string{}
)

func panelSessionSetPassword(id, pw string) {
	if id == "" {
		return
	}
	panelSessionMu.Lock()
	defer panelSessionMu.Unlock()
	if pw == "" {
		delete(panelSessionPasswords, id)
		return
	}
	panelSessionPasswords[id] = pw
}

func panelSessionPassword(id string) string {
	if id == "" {
		return ""
	}
	panelSessionMu.Lock()
	defer panelSessionMu.Unlock()
	return panelSessionPasswords[id]
}

func panelSessionDeletePassword(id string) {
	panelSessionSetPassword(id, "")
}

// panelSessionPrune 删除不在当前服务器列表里的内存密码。
func panelSessionPrune(ids map[string]bool) {
	panelSessionMu.Lock()
	defer panelSessionMu.Unlock()
	for id := range panelSessionPasswords {
		if !ids[id] {
			delete(panelSessionPasswords, id)
		}
	}
}

// panelFindServer 按 id 或 host/port/user 在配置里找服务器。
func panelFindServer(cfg PanelConfig, id, host string, port int, user string) (PanelServer, bool) {
	if id != "" {
		for _, sv := range cfg.Servers {
			if sv.ID == id {
				return sv, true
			}
		}
	}
	host = strings.ToLower(panelCleanHost(host))
	if host == "" {
		return PanelServer{}, false
	}
	if port <= 0 {
		port = 22
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "root"
	}
	for _, sv := range cfg.Servers {
		svPort := sv.Port
		if svPort <= 0 {
			svPort = 22
		}
		svUser := strings.TrimSpace(sv.User)
		if svUser == "" {
			svUser = "root"
		}
		if strings.EqualFold(panelCleanHost(sv.Host), host) && svPort == port && strings.EqualFold(svUser, user) {
			return sv, true
		}
	}
	return PanelServer{}, false
}

// panelServerPasswordFor 解析一次远端操作要用到的服务器密码：
// 请求里带了就用请求的；否则用本次会话内存；再否则用本机已保存（加密）的密码。
func panelServerPasswordFor(sv PanelServer) string {
	if pw := strings.TrimSpace(sv.Password); pw != "" {
		return pw
	}
	if pw := panelSessionPassword(sv.ID); pw != "" {
		return pw
	}
	if old, ok := panelFindServer(loadPanelConfig(), sv.ID, sv.Host, sv.Port, sv.User); ok {
		return strings.TrimSpace(old.Password)
	}
	return ""
}

// panelRememberActionPassword 把本次请求里带到的密码记到会话内存，方便同一进程内后续
// 操作（状态/拉取/打开界面等）在请求不带密码时也能继续；remember=false 也不会落盘。
func panelRememberActionPassword(sv PanelServer) {
	if sv.ID == "" {
		return
	}
	if pw := strings.TrimSpace(sv.Password); pw != "" {
		panelSessionSetPassword(sv.ID, pw)
	}
}

// panelSaveConfigMerged 合并保存时的服务器密码，并维护会话内存：
//   - 请求里 password 为空 = 不修改（保留已保存的或本次会话里的密码）；
//   - remember=true 时把合并后的密码留在配置里（savePanelConfig 负责加密落盘）；
//   - remember=false 时把密码只放进会话内存，并把配置里的密码清空（不落盘）；
//     旧版本已经落盘的密码会被搬进内存，不会因为取消勾选而丢掉本次会话的连接能力。
func panelSaveConfigMerged(old, in PanelConfig, remember bool) PanelConfig {
	ids := make(map[string]bool, len(in.Servers))
	for i := range in.Servers {
		sv := &in.Servers[i]
		oldSv, found := panelFindServer(old, sv.ID, sv.Host, sv.Port, sv.User)
		if sv.ID == "" && found {
			sv.ID = oldSv.ID
		}
		pw := strings.TrimSpace(sv.Password)
		if pw == "" && found {
			pw = strings.TrimSpace(oldSv.Password)
		}
		if pw == "" {
			pw = panelSessionPassword(sv.ID)
		}
		if sv.ID != "" {
			ids[sv.ID] = true
			panelSessionSetPassword(sv.ID, pw)
		}
		if remember {
			sv.Password = pw
		} else {
			sv.Password = ""
		}
	}
	panelSessionPrune(ids)
	return in
}
