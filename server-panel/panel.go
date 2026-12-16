package main

// 服务器版操作面板：本地保存配置、读取本机组/指定路径组、校验解锁密码、
// 生成本机 SSH 部署公钥，以及（panel_deploy.go）SSH 部署/状态/拉取结果/打开服务器界面。

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

type PanelServer struct {
	ID         string   `json:"id"`
	Host       string   `json:"host"`
	Port       int      `json:"port,omitempty"`
	User       string   `json:"user,omitempty"`
	Password   string   `json:"password,omitempty"`
	Groups     []string `json:"groups,omitempty"`
	DailyAt    string   `json:"dailyAt,omitempty"`
	LastDeploy string   `json:"lastDeploy,omitempty"`
}

type PanelBot struct {
	DeBoxKey   string `json:"deboxKey,omitempty"`
	DeBoxGroup string `json:"deboxGroup,omitempty"`
	TGToken    string `json:"tgToken,omitempty"`
	TGChat     string `json:"tgChat,omitempty"`
}

type PanelGroupRef struct {
	Name string `json:"name"`
	Path string `json:"path"` // keys.json 的路径
}

type PanelConfig struct {
	Onboarded        bool            `json:"onboarded"`
	Servers          []PanelServer   `json:"servers"`
	SelectedID       string          `json:"selectedId,omitempty"`
	GroupSelection   []PanelGroupRef `json:"selectedGroups,omitempty"`
	ExtraGroups      []PanelGroupRef `json:"extraGroups,omitempty"`
	RememberPassword bool            `json:"rememberPassword,omitempty"`
	Bot              PanelBot        `json:"bot,omitempty"`
	DailyAt          string          `json:"dailyAt,omitempty"`
	LastDownloadDir  string          `json:"lastDownloadDir,omitempty"`
}

type PanelGroupView struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Local  bool   `json:"local"`
	Count  int    `json:"count"`
	Master string `json:"master,omitempty"`
	Empty  bool   `json:"empty,omitempty"`
	Error  string `json:"error,omitempty"`
}

func panelConfigPath() string {
	root := panelUserConfigRoot()
	if root == "" {
		root = panelDataRoot()
	}
	return filepath.Join(root, "server_panel.json")
}

func panelDefaultConfig() PanelConfig {
	return PanelConfig{DailyAt: "01:00"}
}

func loadPanelConfig() PanelConfig {
	cfg := panelDefaultConfig()
	raw, err := os.ReadFile(panelConfigPath())
	if err == nil {
		if uerr := json.Unmarshal(raw, &cfg); uerr == nil {
			// 落盘字段（服务器密码、bot token）是 AES-256-GCM 加密的；
			// 旧版本留下的明文也能读（decryptSecret 遇到无前缀的值原样返回）。
			cfg = panelDecryptConfig(cfg)
		}
	}
	if strings.TrimSpace(cfg.DailyAt) == "" {
		cfg.DailyAt = "01:00"
	}
	return cfg
}

func savePanelConfig(cfg PanelConfig) error {
	p := panelConfigPath()
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	if cfg.DailyAt == "" {
		cfg.DailyAt = "01:00"
	}
	enc, err := panelEncryptConfig(cfg)
	if err != nil {
		return fmt.Errorf("加密本机配置失败：%w", err)
	}
	raw, err := json.MarshalIndent(enc, "", "  ")
	if err != nil {
		return err
	}
	// 先写临时文件再改名，避免写一半留下坏配置；权限保持 0600。
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---------- 本机 SSH 部署密钥 ----------

func panelKeyDir() string {
	root := panelUserConfigRoot()
	if root == "" {
		root = panelDataRoot()
	}
	return filepath.Join(root, "panel")
}

func panelKeyPath() string { return filepath.Join(panelKeyDir(), "id_ed25519") }

func panelEnsureKey() (string, string, error) {
	path := panelKeyPath()
	if raw, err := os.ReadFile(path); err == nil {
		signer, perr := ssh.ParsePrivateKey(raw)
		if perr == nil {
			return path, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", "", err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "dreambot-panel")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0600); err != nil {
		return "", "", err
	}
	signer, err := ssh.ParsePrivateKey(pem.EncodeToMemory(block))
	if err != nil {
		return "", "", err
	}
	return path, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}

// ---------- 账户组 ----------

var panelGroupNameRe = regexp.MustCompile(`^[\p{L}\p{N}_\-.]{1,60}$`)

func panelValidGroupName(name string) bool {
	return panelGroupNameRe.MatchString(name) && !strings.HasPrefix(name, ".") && name != "." && name != ".."
}

func panelExpandPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, `"`)
	return p
}

// panelResolveKeysPath 接受目录（含 keys.json）或直接 keys.json 路径。
func panelResolveKeysPath(p string) (keysPath, dir, name string, err error) {
	p = panelExpandPath(p)
	if p == "" {
		return "", "", "", fmt.Errorf("路径为空")
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", "", "", fmt.Errorf("路径不存在：%s", p)
	}
	if st.IsDir() {
		dir = p
		keysPath = filepath.Join(p, "keys.json")
	} else {
		keysPath = p
		dir = filepath.Dir(p)
	}
	if _, err := os.Stat(keysPath); err != nil {
		return "", "", "", fmt.Errorf("目录里没有 keys.json：%s", dir)
	}
	name = filepath.Base(dir)
	return keysPath, dir, name, nil
}

func panelParseKeys(keysPath string) (count int, master string, err error) {
	raw, err := os.ReadFile(keysPath)
	if err != nil {
		return 0, "", fmt.Errorf("读取 keys.json 失败：%w", err)
	}
	var v struct {
		Public []struct {
			Address string `json:"address"`
			Kind    string `json:"kind"`
		} `json:"public"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, "", fmt.Errorf("keys.json 格式不对：%w", err)
	}
	count = len(v.Public)
	for _, s := range v.Public {
		if strings.EqualFold(s.Kind, "master") && master == "" {
			master = s.Address
		}
	}
	if master == "" {
		// 兼容：settings 里的 master（例如外部主号）
		sp := keysPath + ".settings.json"
		if b, e := os.ReadFile(sp); e == nil {
			var st struct {
				Master string `json:"master"`
			}
			if json.Unmarshal(b, &st) == nil {
				master = strings.TrimSpace(st.Master)
			}
		}
	}
	return count, master, nil
}

func panelGroupViewFromFile(name, keysPath string, local bool) PanelGroupView {
	v := PanelGroupView{Name: name, Path: keysPath, Local: local}
	c, m, err := panelParseKeys(keysPath)
	if err != nil {
		v.Error = err.Error()
		v.Empty = true
		return v
	}
	v.Count, v.Master = c, m
	if c == 0 {
		v.Empty = true
	}
	return v
}

func panelLocalGroupViews() []PanelGroupView {
	root := panelDataRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []PanelGroupView
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		keysPath := filepath.Join(root, name, "keys.json")
		if _, err := os.Stat(keysPath); err != nil {
			// 没有 keys.json 的空组也列出来，提示需要导入
			out = append(out, PanelGroupView{Name: name, Path: keysPath, Local: true, Empty: true})
			continue
		}
		out = append(out, panelGroupViewFromFile(name, keysPath, true))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// panelScanGroups 扫描一个父目录下所有含 keys.json 的一级子目录；也支持直接传某个
// 组目录或 keys.json 文件。只读取 keys.json 的 public 摘要（账号数/主号），
// 不解密密钥，也不输出私钥/助记词。
func panelScanGroups(root string) ([]PanelGroupView, error) {
	root = panelExpandPath(root)
	if root == "" {
		return nil, fmt.Errorf("路径为空")
	}
	st, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("路径不存在：%s", root)
	}
	out := make([]PanelGroupView, 0)
	if !st.IsDir() {
		keysPath, _, name, err := panelResolveKeysPath(root)
		if err != nil {
			return nil, err
		}
		out = append(out, panelGroupViewFromFile(name, keysPath, false))
		return out, nil
	}
	// 目录本身就是组目录：直接返回它自己。
	kp := filepath.Join(root, "keys.json")
	if _, err := os.Stat(kp); err == nil {
		out = append(out, panelGroupViewFromFile(filepath.Base(filepath.Clean(root)), kp, false))
		return out, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("读取目录失败：%w", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		keysPath := filepath.Join(root, name, "keys.json")
		if fi, serr := os.Stat(keysPath); serr != nil || fi.IsDir() {
			continue
		}
		out = append(out, panelGroupViewFromFile(name, keysPath, false))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func panelAllGroupViews(cfg PanelConfig) []PanelGroupView {
	out := panelLocalGroupViews()
	seen := map[string]bool{}
	seenPath := map[string]bool{}
	for _, g := range out {
		seen[g.Name] = true
		seenPath[strings.ToLower(filepath.Clean(g.Path))] = true
	}
	for _, eg := range cfg.ExtraGroups {
		keysPath := panelExpandPath(eg.Path)
		if keysPath == "" {
			continue
		}
		if kp, _, _, err := panelResolveKeysPath(keysPath); err == nil {
			keysPath = kp
		}
		clean := strings.ToLower(filepath.Clean(keysPath))
		if seenPath[clean] {
			continue
		}
		name := eg.Name
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(keysPath), ".json")
		}
		if _, err := os.Stat(keysPath); err != nil {
			out = append(out, PanelGroupView{Name: name, Path: keysPath, Local: false, Error: "路径不存在", Empty: true})
			continue
		}
		v := panelGroupViewFromFile(name, keysPath, false)
		out = append(out, v)
		seen[name] = true
		seenPath[clean] = true
	}
	return out
}

func panelUniqueGroupName(base string, existing []PanelGroupView) string {
	if !panelValidGroupName(base) {
		base = "组"
	}
	used := map[string]bool{}
	for _, g := range existing {
		used[g.Name] = true
	}
	if !used[base] {
		return base
	}
	for i := 2; i < 1000; i++ {
		n := fmt.Sprintf("%s-%d", base, i)
		if !used[n] {
			return n
		}
	}
	return base + "-" + hex.EncodeToString([]byte(time.Now().Format("150405")))
}

// ---------- HTTP：state / save / key / group / verify / open-url ----------

type panelStateResp struct {
	Onboarded        bool             `json:"onboarded"`
	Servers          []PanelServer    `json:"servers"`
	SelectedID       string           `json:"selectedId,omitempty"`
	RememberPassword bool             `json:"rememberPassword"`
	Bot              PanelBot         `json:"bot"`
	DailyAt          string           `json:"dailyAt"`
	KeyPath          string           `json:"keyPath"`
	PublicKey        string           `json:"publicKey"`
	Groups           []PanelGroupView `json:"groups"`
	SelectedGroups   []PanelGroupRef  `json:"selectedGroups"`
	ExtraGroups      []PanelGroupRef  `json:"extraGroups"`
	DownloadsDir     string           `json:"downloadsDir"`
	DataRoot         string           `json:"dataRoot"`
	Version          string           `json:"version"`
}

func (s *panelApp) panelState(cfg PanelConfig) (panelStateResp, error) {
	keyPath, pub, err := panelEnsureKey()
	if err != nil {
		return panelStateResp{}, err
	}
	servers := make([]PanelServer, 0, len(cfg.Servers))
	for _, sv := range cfg.Servers {
		if !cfg.RememberPassword {
			sv.Password = ""
		}
		servers = append(servers, sv)
	}
	sel := cfg.GroupSelection
	if sel == nil {
		sel = []PanelGroupRef{}
	}
	extra := cfg.ExtraGroups
	if extra == nil {
		extra = []PanelGroupRef{}
	}
	return panelStateResp{
		Onboarded:        cfg.Onboarded,
		Servers:          servers,
		SelectedID:       cfg.SelectedID,
		RememberPassword: cfg.RememberPassword,
		Bot:              cfg.Bot,
		DailyAt:          cfg.DailyAt,
		KeyPath:          keyPath,
		PublicKey:        pub,
		Groups:           panelAllGroupViews(cfg),
		SelectedGroups:   sel,
		ExtraGroups:      extra,
		DownloadsDir:     panelDownloadsDir(),
		DataRoot:         panelDataRoot(),
		Version:          panelVersion,
	}, nil
}

func (s *panelApp) handlePanelState(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, 200, mustPanelState(s))
}

func mustPanelState(s *panelApp) panelStateResp {
	st, err := s.panelState(loadPanelConfig())
	if err != nil {
		return panelStateResp{Version: panelVersion, DownloadsDir: panelDownloadsDir(), DataRoot: panelDataRoot()}
	}
	return st
}

type panelSaveReq struct {
	Config PanelConfig `json:"config"`
}

func (s *panelApp) handlePanelSave(w http.ResponseWriter, r *http.Request) {
	var b panelSaveReq
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	cfg := b.Config
	cfg.DailyAt = strings.TrimSpace(cfg.DailyAt)
	if cfg.DailyAt == "" {
		cfg.DailyAt = "01:00"
	}
	if !panelValidDailyAt(cfg.DailyAt) {
		s.fail(w, 400, fmt.Errorf("每天开跑时间格式应为 HH:MM（例如 01:00）"))
		return
	}
	oldCfg := loadPanelConfig()
	for i := range cfg.Servers {
		sv := &cfg.Servers[i]
		sv.Host = panelCleanHost(sv.Host)
		sv.User = strings.TrimSpace(sv.User)
		if sv.User == "" {
			sv.User = "root"
		}
		if sv.Port == 0 {
			sv.Port = 22
		}
		if sv.Host == "" {
			s.fail(w, 400, fmt.Errorf("服务器 IP 不能为空"))
			return
		}
		if sv.ID == "" {
			sv.ID = panelNewID()
		}
		sv.DailyAt = cfg.DailyAt
	}
	// 密码语义：空 password = 保留已存/本次会话里的密码；remember=false 时只放内存、
	// 不落盘（并把旧版本已落盘的密码搬进内存，避免本次会话立刻连不上）。
	cfg = panelSaveConfigMerged(oldCfg, cfg, cfg.RememberPassword)
	if err := savePanelConfig(cfg); err != nil {
		s.fail(w, 500, err)
		return
	}
	st, err := s.panelState(cfg)
	if err != nil {
		s.fail(w, 500, err)
		return
	}
	s.writeJSON(w, 200, st)
}

func (s *panelApp) handlePanelKey(w http.ResponseWriter, r *http.Request) {
	path, pub, err := panelEnsureKey()
	if err != nil {
		s.fail(w, 500, err)
		return
	}
	s.writeJSON(w, 200, map[string]any{"keyPath": path, "publicKey": pub})
}

type panelGroupReq struct {
	Action    string `json:"action"` // info | scan | import | new
	Path      string `json:"path"`
	Name      string `json:"name"`
	Overwrite bool   `json:"overwrite"`
}

func (s *panelApp) handlePanelGroup(w http.ResponseWriter, r *http.Request) {
	var b panelGroupReq
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	cfg := loadPanelConfig()
	switch b.Action {
	case "scan":
		root := panelExpandPath(b.Path)
		if root == "" {
			root = panelDataRoot()
		}
		groups, err := panelScanGroups(root)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		s.writeJSON(w, 200, map[string]any{"path": root, "groups": groups})
	case "info":
		keysPath, _, name, err := panelResolveKeysPath(b.Path)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		v := panelGroupViewFromFile(name, keysPath, false)
		existing := panelAllGroupViews(cfg)
		v.Name = panelUniqueGroupName(name, existing)
		s.writeJSON(w, 200, map[string]any{"group": v})
	case "new":
		name := strings.TrimSpace(b.Name)
		if !panelValidGroupName(name) {
			s.fail(w, 400, fmt.Errorf("组名只能包含文字、数字、_、-、.，且长度 1~60"))
			return
		}
		targetDir := filepath.Join(panelDataRoot(), name)
		if _, err := os.Stat(targetDir); err == nil && !b.Overwrite {
			s.fail(w, 400, fmt.Errorf("本地已存在同名组：%s（勾选覆盖或换个名字）", name))
			return
		}
		if err := os.MkdirAll(targetDir, 0700); err != nil {
			s.fail(w, 500, err)
			return
		}
		keysPath := filepath.Join(targetDir, "keys.json")
		if strings.TrimSpace(b.Path) != "" {
			src, _, _, err := panelResolveKeysPath(b.Path)
			if err != nil {
				s.fail(w, 400, err)
				return
			}
			if err := panelCopyGroupFiles(src, keysPath); err != nil {
				s.fail(w, 500, err)
				return
			}
		}
		var v PanelGroupView
		if _, err := os.Stat(keysPath); err != nil {
			v = PanelGroupView{Name: name, Path: keysPath, Local: true, Empty: true}
		} else {
			v = panelGroupViewFromFile(name, keysPath, true)
		}
		s.writeJSON(w, 200, map[string]any{"group": v})
	case "import":
		name := strings.TrimSpace(b.Name)
		if name == "" {
			s.fail(w, 400, fmt.Errorf("请填写组名"))
			return
		}
		if !panelValidGroupName(name) {
			s.fail(w, 400, fmt.Errorf("组名只能包含文字、数字、_、-、.，且长度 1~60"))
			return
		}
		src, _, _, err := panelResolveKeysPath(b.Path)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		targetDir := filepath.Join(panelDataRoot(), name)
		keysPath := filepath.Join(targetDir, "keys.json")
		if filepath.Clean(src) != filepath.Clean(keysPath) {
			if _, err := os.Stat(targetDir); err == nil && !b.Overwrite {
				s.fail(w, 400, fmt.Errorf("本地已存在同名组「%s」，勾选覆盖后重试", name))
				return
			}
			if err := os.MkdirAll(targetDir, 0700); err != nil {
				s.fail(w, 500, err)
				return
			}
			if err := panelCopyGroupFiles(src, keysPath); err != nil {
				s.fail(w, 500, err)
				return
			}
		}
		v := panelGroupViewFromFile(name, keysPath, true)
		s.writeJSON(w, 200, map[string]any{"group": v})
	default:
		s.fail(w, 400, fmt.Errorf("未知操作"))
	}
}

func panelCopyGroupFiles(srcKeys, dstKeys string) error {
	raw, err := os.ReadFile(srcKeys)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dstKeys, raw, 0600); err != nil {
		return err
	}
	for _, suf := range []string{".settings.json", ".bak"} {
		if b, err := os.ReadFile(srcKeys + suf); err == nil {
			_ = os.WriteFile(dstKeys+suf, b, 0600)
		}
	}
	// 组目录里的附加文件（限号名单、收益基线/账本、统计元数据）也一起复制。
	srcDir := filepath.Dir(srcKeys)
	dstDir := filepath.Dir(dstKeys)
	for _, name := range []string{"play-only.json", "收益基线.json", "收益账本.json", "统计元数据.json"} {
		if b, err := os.ReadFile(filepath.Join(srcDir, name)); err == nil {
			_ = os.WriteFile(filepath.Join(dstDir, name), b, 0600)
		}
	}
	return nil
}

type panelVerifyReq struct {
	Path     string `json:"path"`
	Password string `json:"password"`
}

func (s *panelApp) handlePanelVerify(w http.ResponseWriter, r *http.Request) {
	var b panelVerifyReq
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if strings.TrimSpace(b.Password) == "" {
		s.fail(w, 400, fmt.Errorf("请输入账户解锁密码"))
		return
	}
	keysPath, _, _, err := panelResolveKeysPath(b.Path)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := panelVerifyVaultPassword(keysPath, b.Password); err != nil {
		s.fail(w, 400, fmt.Errorf("密码不正确，无法解锁该账户组"))
		return
	}
	s.writeJSON(w, 200, map[string]any{"ok": true})
}

type panelOpenURLReq struct {
	URL string `json:"url"`
}

var panelAllowedURLs = []string{
	"https://www.aliyun.com/product/swas",
	"https://www.namecheap.com/",
	"https://docs.debox.pro/",
	"https://core.telegram.org/",
	"https://raterbot.site/",
}

func (s *panelApp) handlePanelOpenURL(w http.ResponseWriter, r *http.Request) {
	var b panelOpenURLReq
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	u := strings.TrimSpace(b.URL)
	ok := false
	for _, p := range panelAllowedURLs {
		if strings.HasPrefix(u, p) {
			ok = true
			break
		}
	}
	if !ok {
		s.fail(w, 400, fmt.Errorf("链接不在允许列表中"))
		return
	}
	openBrowser(u)
	s.writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- 小工具 ----------

type panelOpenDocsReq struct {
	Page string `json:"page"`
}

// handlePanelOpenDocs 用默认浏览器打开随包附带的本地教程页面。
func (s *panelApp) handlePanelOpenDocs(w http.ResponseWriter, r *http.Request) {
	var b panelOpenDocsReq
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	page := strings.TrimSpace(b.Page)
	if page != "bot" && page != "domain" {
		s.fail(w, 400, fmt.Errorf("未知教程页面"))
		return
	}
	openBrowser("http://" + r.Host + "/docs/" + page + ".html")
	s.writeJSON(w, 200, map[string]any{"ok": true})
}

func panelNewID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func panelCleanHost(h string) string {
	h = strings.TrimSpace(h)
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimPrefix(h, "https://")
	if i := strings.IndexAny(h, "/ \t"); i >= 0 {
		h = h[:i]
	}
	return strings.TrimSuffix(h, "/")
}

var panelDailyRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

func panelValidDailyAt(v string) bool { return panelDailyRe.MatchString(strings.TrimSpace(v)) }

func panelDownloadsDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		d := filepath.Join(home, "Downloads")
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
		return d
	}
	return panelDataRoot()
}

func panelRun(c *ssh.Client, cmd string) (string, error) {
	sess, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	out, err := sess.CombinedOutput(cmd)
	return string(out), err
}

func panelRunScript(c *ssh.Client, script string) (string, error) {
	sess, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	sess.Stdin = strings.NewReader(script)
	out, err := sess.CombinedOutput("bash -s")
	return string(out), err
}
