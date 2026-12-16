package main

// 服务器版操作面板：SSH 部署、远程操作、拉取结果、SSH 隧道打开服务器界面。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type panelSSH struct {
	Host     string
	Port     int
	User     string
	Password string
	KeyPath  string
	Timeout  time.Duration
}

func (t panelSSH) address() string {
	host := panelCleanHost(t.Host)
	port := t.Port
	if port <= 0 {
		port = 22
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		if t.Port == 0 {
			if n, e := strconv.Atoi(p); e == nil {
				port = n
			}
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (t panelSSH) dial(keyOnly bool) (*ssh.Client, error) {
	var auths []ssh.AuthMethod
	if t.KeyPath != "" {
		if raw, err := os.ReadFile(t.KeyPath); err == nil {
			if signer, err := ssh.ParsePrivateKey(raw); err == nil {
				auths = append(auths, ssh.PublicKeys(signer))
			}
		}
	}
	if !keyOnly && t.Password != "" {
		auths = append(auths, ssh.Password(t.Password))
	}
	if len(auths) == 0 {
		return nil, fmt.Errorf("没有可用认证方式：请填写服务器密码，或先完成一次部署（安装本机公钥）")
	}
	user := strings.TrimSpace(t.User)
	if user == "" {
		user = "root"
	}
	timeout := t.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            auths,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         timeout,
	}
	return ssh.Dial("tcp", t.address(), cfg)
}

func (t panelSSH) dialAuto() (*ssh.Client, error) {
	var firstErr error
	if t.KeyPath != "" {
		if c, err := t.dial(true); err == nil {
			return c, nil
		} else {
			firstErr = err
		}
	}
	if strings.TrimSpace(t.Password) != "" {
		if c, err := t.dial(false); err == nil {
			return c, nil
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("没有可用认证方式（请填写服务器密码，或先完成一次部署）")
	}
	return nil, fmt.Errorf("SSH 连接失败：%w", firstErr)
}

func panelShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func panelUpload(c *ssh.Client, remote string, data []byte, mode string) error {
	sess, err := c.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	sess.Stdin = bytes.NewReader(data)
	out, err := sess.CombinedOutput("cat > " + panelShellQuote(remote))
	if err != nil {
		return fmt.Errorf("上传 %s 失败：%v %s", remote, err, strings.TrimSpace(string(out)))
	}
	if _, err := panelRun(c, "chmod "+mode+" "+panelShellQuote(remote)); err != nil {
		return fmt.Errorf("chmod %s 失败：%v", remote, err)
	}
	return nil
}

func panelRunBytes(c *ssh.Client, cmd string) ([]byte, error) {
	sess, err := c.NewSession()
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	return sess.Output(cmd)
}

// ---------- 部署 ----------

type panelDeployReq struct {
	Server           PanelServer     `json:"server"`
	Groups           []PanelGroupRef `json:"groups"`
	UnlockPassword   string          `json:"unlockPassword"`
	Bot              PanelBot        `json:"bot"`
	RememberPassword bool            `json:"rememberPassword"`
	DailyAt          string          `json:"dailyAt"`
}

type panelGroupExtra struct {
	Name string
	Data []byte
}

type panelGroupPayload struct {
	Name        string
	KeysPath    string
	Keys        []byte
	Settings    []byte
	HasSetting  bool
	Paused      bool
	Count       int
	Extras      []panelGroupExtra
	HasPlayOnly bool
}

func panelBuildPayloads(refs []PanelGroupRef, password string) ([]panelGroupPayload, error) {
	if len(refs) == 0 {
		return nil, fmt.Errorf("请至少选择一个账户组")
	}
	if strings.TrimSpace(password) == "" {
		return nil, fmt.Errorf("请填写账户解锁密码")
	}
	seen := map[string]bool{}
	var out []panelGroupPayload
	for _, ref := range refs {
		keysPath, _, _, err := panelResolveKeysPath(ref.Path)
		if err != nil {
			return nil, err
		}
		name := strings.TrimSpace(ref.Name)
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(keysPath), ".json")
		}
		if !panelValidGroupName(name) {
			return nil, fmt.Errorf("组名「%s」不符合要求（只能包含文字、数字、_、-、.）", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("组名重复：%s", name)
		}
		seen[name] = true
		count, _, err := panelParseKeys(keysPath)
		if err != nil {
			return nil, err
		}
		if count == 0 {
			return nil, fmt.Errorf("组「%s」里没有账号（keys.json 的 public 为空），不能部署", name)
		}
		// 密码必须在本地先确认能解锁该组，之后才允许上传
		if err := panelVerifyVaultPassword(keysPath, password); err != nil {
			return nil, fmt.Errorf("解锁密码无法解锁组「%s」，已停止部署（不会上传任何东西）", name)
		}
		raw, err := os.ReadFile(keysPath)
		if err != nil {
			return nil, fmt.Errorf("读取组「%s」失败：%w", name, err)
		}
		p := panelGroupPayload{Name: name, KeysPath: keysPath, Keys: raw, Count: count}
		if b, err := os.ReadFile(keysPath + ".settings.json"); err == nil {
			p.Settings = b
			p.HasSetting = true
			var st struct {
				Paused bool `json:"paused"`
			}
			if json.Unmarshal(b, &st) == nil {
				p.Paused = st.Paused
			}
		}
		// 组目录里的附加文件一并上传：限号名单、收益基线/账本、统计元数据。
		// 只复制存在的文件；没有 play-only.json 时部署流会提示“将打全部账号”。
		groupDir := filepath.Dir(keysPath)
		for _, extraName := range []string{"play-only.json", "收益基线.json", "收益账本.json", "统计元数据.json"} {
			if b, err := os.ReadFile(filepath.Join(groupDir, extraName)); err == nil {
				p.Extras = append(p.Extras, panelGroupExtra{Name: extraName, Data: b})
				if extraName == "play-only.json" {
					p.HasPlayOnly = true
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}

func panelCleanEnv(v string) string {
	v = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", ""))
	return v
}

func panelBuildEnv(bot PanelBot) (string, error) {
	var lines []string
	add := func(k, v string) error {
		v = panelCleanEnv(v)
		if v == "" {
			return nil
		}
		if strings.ContainsAny(v, " \t") {
			return fmt.Errorf("%s 里不能有空格", k)
		}
		lines = append(lines, k+"="+v)
		return nil
	}
	if err := add("DREAMBOT_DEBOX_KEY", bot.DeBoxKey); err != nil {
		return "", err
	}
	if err := add("DREAMBOT_DEBOX_GROUP", bot.DeBoxGroup); err != nil {
		return "", err
	}
	if err := add("DREAMBOT_TG_TOKEN", bot.TGToken); err != nil {
		return "", err
	}
	if err := add("DREAMBOT_TG_CHAT", bot.TGChat); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func panelFetchLinuxBinary(logf func(string)) ([]byte, error) {
	if p := strings.TrimSpace(os.Getenv("DREAMBOT_PANEL_LINUX_BIN")); p != "" {
		logf("使用本机指定的 Linux 主程序：" + p)
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("读取 DREAMBOT_PANEL_LINUX_BIN 失败：%w", err)
		}
		return b, nil
	}
	base := strings.TrimSpace(os.Getenv("DREAMBOT_PANEL_BASE"))
	if base == "" {
		base = "https://raterbot.site/dreambot"
	}
	base = strings.TrimRight(base, "/")
	cacheDir := filepath.Join(panelKeyDir(), "cache")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 6 * time.Minute}
	logf("检查最新服务器版主程序…")
	resp, err := client.Get(base + "/latest.json")
	if err != nil {
		return nil, fmt.Errorf("获取版本清单失败：%w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 {
		return nil, fmt.Errorf("获取版本清单失败（HTTP %d）：%v", resp.StatusCode, err)
	}
	var latest struct {
		Linux struct {
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"linux"`
	}
	if err := json.Unmarshal(raw, &latest); err != nil || latest.Linux.File == "" {
		return nil, fmt.Errorf("版本清单格式不对（缺少 linux.file）")
	}
	want := strings.ToLower(strings.TrimSpace(latest.Linux.SHA256))
	cachePath := filepath.Join(cacheDir, want+"-"+latest.Linux.File)
	if b, err := os.ReadFile(cachePath); err == nil && len(b) > 1024 {
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) == want || want == "" {
			logf("使用已缓存的主程序包：" + latest.Linux.File)
			return panelExtractServerBin(b)
		}
	}
	logf("下载 " + latest.Linux.File + " …")
	resp, err = client.Get(base + "/" + latest.Linux.File)
	if err != nil {
		return nil, fmt.Errorf("下载服务器版失败：%w", err)
	}
	pkg, err := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 {
		return nil, fmt.Errorf("下载服务器版失败（HTTP %d）：%v", resp.StatusCode, err)
	}
	sum := sha256.Sum256(pkg)
	got := hex.EncodeToString(sum[:])
	if want != "" && got != want {
		return nil, fmt.Errorf("服务器版 sha256 校验失败（期望 %s…，实际 %s…）", want[:12], got[:12])
	}
	_ = os.WriteFile(cachePath, pkg, 0600)
	return panelExtractServerBin(pkg)
}

func panelExtractServerBin(tgz []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, fmt.Errorf("服务器版压缩包格式不对：%w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解压服务器版失败：%w", err)
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 1<<20 {
			continue
		}
		if !strings.Contains(h.Name, "DreamBot") {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 128<<20))
		if err != nil {
			return nil, err
		}
		if len(b) <= 1<<20 {
			continue
		}
		return b, nil
	}
	return nil, fmt.Errorf("服务器版压缩包里没找到 DreamBot 主程序")
}

func panelDeploySteps(req panelDeployReq, payloads []panelGroupPayload, logf func(string)) (string, error) {
	keyPath, pub, err := panelEnsureKey()
	if err != nil {
		return "", err
	}
	host := panelCleanHost(req.Server.Host)
	if host == "" {
		return "", fmt.Errorf("服务器 IP 不能为空")
	}
	user := strings.TrimSpace(req.Server.User)
	if user == "" {
		user = "root"
	}
	port := req.Server.Port
	if port <= 0 {
		port = 22
	}
	at := strings.TrimSpace(req.DailyAt)
	if at == "" {
		at = "01:00"
	}
	if !panelValidDailyAt(at) {
		return "", fmt.Errorf("每天开跑时间格式应为 HH:MM")
	}
	envText, err := panelBuildEnv(req.Bot)
	if err != nil {
		return "", err
	}

	// 1) 连接 SSH（密码或已有公钥）
	logf(fmt.Sprintf("连接服务器 %s@%s:%d …", user, host, port))
	target := panelSSH{Host: host, Port: port, User: user, Password: req.Server.Password, KeyPath: keyPath}
	c, err := target.dial(false)
	if err != nil {
		return "", fmt.Errorf("SSH 连接失败：请检查 IP、root 密码、端口 22 和云服务器防火墙。%w", err)
	}
	defer c.Close()
	logf("SSH 已连接")

	// 目标机布局探测：发现旧版生产布局时先醒目警告再继续（不中止）。
	// 部署本身只安装新布局，不会主动删旧数据，但会替换 dreambot.service，旧服务会停。
	if pre, perr := panelProbeLayout(c); perr == nil && pre.HasOldTraces && !pre.HasNewToken {
		logf("⚠️ 检测到旧版 DreamBot 服务器布局（/opt/dreambot/data 或 /etc/dreambot-secret 已存在，且没有 /var/lib/dreambot/.token）")
		logf("⚠️ 继续部署会安装新布局：/opt/dreambot/DreamBot + /var/lib/dreambot/data + /opt/dreambot/password，并替换 dreambot.service。")
		logf("⚠️ 旧布局数据不会删除，但旧服务会停止；旧路径（/etc/dreambot-secret、/opt/dreambot/data、/opt/dreambot/收益记录-*.xlsx）之后不再被新服务使用，面板会按新布局管理。")
		logf("⚠️ 旧布局上已有的报表推送 cron（/opt/dreambot/dream_daily_report.py）仍指向旧目录，部署后请停用或迁移，避免继续按旧数据推送；新布局本轮不自动安装报表 cron。")
		logf("⚠️ 建议先备份 /opt/dreambot/data 与 /etc/dreambot-secret，并确认可以接受替换服务。")
		logf("⚠️ 5 秒后继续部署；如不想继续请立即停止本程序或断开网络。")
		time.Sleep(5 * time.Second)
	}

	uid, _ := panelRun(c, "id -u")
	if strings.TrimSpace(uid) != "0" {
		return "", fmt.Errorf("部署需要 root 用户（当前用户 %s），请在服务器信息里使用 root 登录", user)
	}
	if _, err := panelRun(c, "command -v systemctl >/dev/null 2>&1"); err != nil {
		return "", fmt.Errorf("服务器上没有 systemd，无法按服务方式安装（需要 Ubuntu/Debian 等支持 systemd 的系统）")
	}

	// 2) 安装本机部署公钥
	logf("安装本机 SSH 公钥到服务器…")
	keyCmd := "mkdir -p ~/.ssh && chmod 700 ~/.ssh && touch ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys && " +
		"(grep -qxF " + panelShellQuote(pub) + " ~/.ssh/authorized_keys || echo " + panelShellQuote(pub) + " >> ~/.ssh/authorized_keys)"
	if out, err := panelRun(c, keyCmd); err != nil {
		return "", fmt.Errorf("安装部署公钥失败：%v %s", err, strings.TrimSpace(out))
	}
	keyC, err := panelSSH{Host: host, Port: port, User: user, KeyPath: keyPath}.dial(true)
	if err != nil {
		return "", fmt.Errorf("公钥登录验证失败（请确认 sshd 允许公钥登录）：%w", err)
	}
	defer keyC.Close()
	logf("公钥登录验证通过")
	c = keyC

	// 3) 准备 Linux 主程序
	bin, err := panelFetchLinuxBinary(logf)
	if err != nil {
		return "", err
	}
	logf(fmt.Sprintf("主程序就绪（%.1f MB）", float64(len(bin))/1024/1024))

	rid := panelNewID()
	tmpBin := "/tmp/dreambot-bin-" + rid
	tmpPW := "/tmp/dreambot-pw-" + rid
	tmpEnv := "/tmp/dreambot-env-" + rid
	tmpGroupFiles := make([]string, 0, len(payloads)*2)
	tmpCleanup := []string{tmpBin, tmpPW, tmpEnv}

	// 4) 上传主程序 / 密码 / 推送配置 / 账户组
	logf("上传主程序到服务器（约 " + fmt.Sprintf("%.0f", float64(len(bin))/1024/1024) + " MB，请稍候）…")
	if err := panelUpload(c, tmpBin, bin, "0755"); err != nil {
		return "", err
	}
	// 解锁密码只放到 /opt/dreambot/password，与账户组目录 /var/lib/dreambot/data/... 分开
	if err := panelUpload(c, tmpPW, []byte(req.UnlockPassword), "0600"); err != nil {
		return "", err
	}
	haveEnv := strings.TrimSpace(envText) != ""
	if haveEnv {
		if err := panelUpload(c, tmpEnv, []byte(envText), "0600"); err != nil {
			return "", err
		}
	}

	type remoteFile struct {
		Tmp string
		Dst string
	}
	type remoteGroup struct {
		Name         string
		KeysTmp      string
		SettingsTmp  string
		KeysPath     string
		SettingsPath string
		Extras       []remoteFile
	}
	var rgs []remoteGroup
	for i, p := range payloads {
		kt := fmt.Sprintf("/tmp/dreambot-g%d-keys-%s.json", i, rid)
		if err := panelUpload(c, kt, p.Keys, "0600"); err != nil {
			return "", err
		}
		tmpCleanup = append(tmpCleanup, kt)
		tmpGroupFiles = append(tmpGroupFiles, kt)
		rg := remoteGroup{Name: p.Name, KeysTmp: kt}
		rg.KeysPath = "/var/lib/dreambot/data/" + p.Name + "/keys.json"
		rg.SettingsPath = rg.KeysPath + ".settings.json"
		if p.HasSetting {
			stp := fmt.Sprintf("/tmp/dreambot-g%d-settings-%s.json", i, rid)
			if err := panelUpload(c, stp, p.Settings, "0600"); err != nil {
				return "", err
			}
			tmpCleanup = append(tmpCleanup, stp)
			tmpGroupFiles = append(tmpGroupFiles, stp)
			rg.SettingsTmp = stp
		}
		for _, x := range p.Extras {
			xt := fmt.Sprintf("/tmp/dreambot-g%d-%s-%s", i, panelNewID(), x.Name)
			if err := panelUpload(c, xt, x.Data, "0600"); err != nil {
				return "", err
			}
			tmpCleanup = append(tmpCleanup, xt)
			rg.Extras = append(rg.Extras, remoteFile{Tmp: xt, Dst: "/var/lib/dreambot/data/" + p.Name + "/" + x.Name})
		}
		rgs = append(rgs, rg)
		if p.Paused {
			logf("提示：组「" + p.Name + "」当前设置是“暂停参赛（只监控）”，部署到服务器后也不会自动开跑；要打局请在服务器界面里取消暂停")
		}
		if !p.HasPlayOnly {
			logf("提示：组「" + p.Name + "」未带限号名单（play-only.json），部署后将打全部账号；如需限号请先在本地该组目录放好 play-only.json 再重新部署")
		}
	}
	logf(fmt.Sprintf("已上传 %d 个账户组、解锁密码和推送配置（如已填写）", len(rgs)))

	// 5) 生成并执行远端安装脚本
	var sb strings.Builder
	sb.WriteString("#!/bin/bash\nset -euo pipefail\n")
	sb.WriteString("if [ \"$(id -u)\" != \"0\" ]; then echo 'ERR_NEED_ROOT'; exit 1; fi\n")
	sb.WriteString("systemctl stop dreambot 2>/dev/null || true\n")
	sb.WriteString("id -u dreambot >/dev/null 2>&1 || useradd --system --home /var/lib/dreambot --shell /usr/sbin/nologin dreambot\n")
	sb.WriteString("mkdir -p /opt/dreambot /var/lib/dreambot\n")
	sb.WriteString("install -m 0755 " + panelShellQuote(tmpBin) + " /opt/dreambot/DreamBot\n")
	sb.WriteString("install -m 0400 -o dreambot -g dreambot " + panelShellQuote(tmpPW) + " /opt/dreambot/password\n")
	if haveEnv {
		sb.WriteString("install -m 0600 -o dreambot -g dreambot " + panelShellQuote(tmpEnv) + " /opt/dreambot/dreambot.env\n")
	} else {
		sb.WriteString("rm -f /opt/dreambot/dreambot.env\n")
	}
	sb.WriteString("rm -rf /var/lib/dreambot/data\nmkdir -p /var/lib/dreambot/data\n")
	for _, rg := range rgs {
		dir := "/var/lib/dreambot/data/" + rg.Name
		sb.WriteString("mkdir -p " + panelShellQuote(dir) + "\n")
		sb.WriteString("install -m 0600 -o dreambot -g dreambot " + panelShellQuote(rg.KeysTmp) + " " + panelShellQuote(rg.KeysPath) + "\n")
		if rg.SettingsTmp != "" {
			sb.WriteString("install -m 0600 -o dreambot -g dreambot " + panelShellQuote(rg.SettingsTmp) + " " + panelShellQuote(rg.SettingsPath) + "\n")
		}
		for _, x := range rg.Extras {
			sb.WriteString("install -m 0600 -o dreambot -g dreambot " + panelShellQuote(x.Tmp) + " " + panelShellQuote(x.Dst) + "\n")
		}
	}
	sb.WriteString("chown -R dreambot:dreambot /var/lib/dreambot\n")
	sb.WriteString("chmod 0700 /var/lib/dreambot /var/lib/dreambot/data\n")
	sb.WriteString("rm -f /var/lib/dreambot/.token\n")
	firstKeysPath := "/var/lib/dreambot/data/" + rgs[0].Name + "/keys.json"
	unit := `[Unit]
Description=DreamBot server (auto daily)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=dreambot
Group=dreambot
WorkingDirectory=/var/lib/dreambot
EnvironmentFile=-/opt/dreambot/dreambot.env
ExecStart=/opt/dreambot/DreamBot -server -keys ` + firstKeysPath + ` -password-file /opt/dreambot/password -daily-at ` + at + ` -idle-lock 0 -token-file /var/lib/dreambot/.token
Restart=always
RestartSec=10
LimitNOFILE=65535
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full
ReadWritePaths=/var/lib/dreambot

[Install]
WantedBy=multi-user.target
`
	sb.WriteString("cat > /etc/systemd/system/dreambot.service <<'PANELUNIT'\n")
	sb.WriteString(unit)
	sb.WriteString("PANELUNIT\n")
	sb.WriteString("systemctl daemon-reload\n")
	sb.WriteString("systemctl enable dreambot >/dev/null 2>&1 || true\n")
	sb.WriteString("systemctl restart dreambot\n")
	sb.WriteString("sleep 3\n")
	sb.WriteString("systemctl is-active dreambot\n")
	sb.WriteString("rm -f")
	for _, p := range tmpCleanup {
		sb.WriteString(" " + panelShellQuote(p))
	}
	sb.WriteString("\n")

	logf("安装 systemd 服务并启动…")
	out, err := panelRunScript(c, sb.String())
	out = strings.TrimSpace(out)
	if err != nil {
		// 带上最近日志帮助排查
		jl, _ := panelRun(c, "journalctl -u dreambot -n 25 --no-pager 2>/dev/null || true")
		return "", fmt.Errorf("服务器安装脚本失败：%v\n%s\n%s", err, panelRedactSecrets(out), panelRedactSecrets(strings.TrimSpace(jl)))
	}
	if !strings.Contains(out, "active") {
		jl, _ := panelRun(c, "journalctl -u dreambot -n 25 --no-pager 2>/dev/null || true")
		return "", fmt.Errorf("服务没有正常启动：%s\n%s", panelRedactSecrets(out), panelRedactSecrets(strings.TrimSpace(jl)))
	}
	logf("服务已启动")

	// 6) 读取访问令牌
	var token string
	for i := 0; i < 8; i++ {
		t, _ := panelRun(c, "cat /var/lib/dreambot/.token 2>/dev/null || true")
		token = strings.TrimSpace(t)
		if token != "" {
			break
		}
		time.Sleep(1 * time.Second)
	}
	if token == "" {
		jl, _ := panelRun(c, "journalctl -u dreambot -n 20 --no-pager 2>/dev/null || true")
		return "", fmt.Errorf("服务已启动但读不到访问令牌（/var/lib/dreambot/.token）；请查看日志：%s", panelRedactSecrets(strings.TrimSpace(jl)))
	}
	logf("提示：账户组已上传；如该组合约是旧版，请在『服务器网页版 → 设置』里重新部署一次合约，再点一键开始（会自动重新委托/入册/授权）；旧合约不允许委托。")
	logf("部署完成，服务运行中")
	return token, nil
}

func (s *panelApp) handlePanelDeploy(w http.ResponseWriter, r *http.Request) {
	var req panelDeployReq
	if err := s.body(r, &req); err != nil {
		s.fail(w, 400, err)
		return
	}
	req.Server.Host = panelCleanHost(req.Server.Host)
	req.DailyAt = strings.TrimSpace(req.DailyAt)
	if req.DailyAt == "" {
		req.DailyAt = "01:00"
	}
	if !panelValidDailyAt(req.DailyAt) {
		s.fail(w, 400, fmt.Errorf("每天开跑时间格式应为 HH:MM"))
		return
	}
	if req.Server.Host == "" {
		s.fail(w, 400, fmt.Errorf("请填写服务器 IP"))
		return
	}
	// 请求里没带密码（例如已勾选记住密码、UI 输入框留空）时，用本次会话内存或本机已保存的密码兜底。
	req.Server.Password = panelServerPasswordFor(req.Server)
	panelRememberActionPassword(req.Server)
	payloads, err := panelBuildPayloads(req.Groups, req.UnlockPassword)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	// 校验推送配置，提前报错
	if _, err := panelBuildEnv(req.Bot); err != nil {
		s.fail(w, 400, err)
		return
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	var mu sync.Mutex
	send := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(v)
		if flusher != nil {
			flusher.Flush()
		}
	}
	logf := func(line string) {
		send(map[string]any{"log": line})
		log.Printf("[服务器面板] %s", line)
	}
	logf("开始部署…")
	_, err = panelDeploySteps(req, payloads, logf)
	if err != nil {
		send(map[string]any{"done": true, "error": err.Error()})
		return
	}

	// 保存到本机配置（密码是否落盘取决于“记住密码”）
	oldCfg := loadPanelConfig()
	sv := req.Server
	sv.Host = panelCleanHost(sv.Host)
	if sv.Port <= 0 {
		sv.Port = 22
	}
	if strings.TrimSpace(sv.User) == "" {
		sv.User = "root"
	}
	// 本次部署实际用的密码：请求带来的 > 会话内存 > 本机已保存（明文只在内存里用，落盘由 savePanelConfig 加密）。
	deployPW := strings.TrimSpace(sv.Password)
	if deployPW == "" {
		deployPW = panelServerPasswordFor(sv)
	}
	if oldSv, ok := panelFindServer(oldCfg, sv.ID, sv.Host, sv.Port, sv.User); ok && sv.ID == "" {
		sv.ID = oldSv.ID
	}
	if req.RememberPassword {
		sv.Password = deployPW
	} else {
		sv.Password = ""
	}
	now := time.Now().Format("2006-01-02 15:04")
	sv.LastDeploy = now
	sv.DailyAt = req.DailyAt
	sv.Groups = make([]string, 0, len(payloads))
	for _, p := range payloads {
		sv.Groups = append(sv.Groups, p.Name)
	}
	cfg := oldCfg
	updated := false
	if sv.ID != "" {
		for i := range cfg.Servers {
			if cfg.Servers[i].ID == sv.ID {
				cfg.Servers[i] = sv
				updated = true
				break
			}
		}
	}
	if !updated {
		for i := range cfg.Servers {
			if strings.EqualFold(cfg.Servers[i].Host, sv.Host) && cfg.Servers[i].Port == sv.Port && strings.EqualFold(cfg.Servers[i].User, sv.User) {
				sv.ID = cfg.Servers[i].ID
				cfg.Servers[i] = sv
				updated = true
				break
			}
		}
	}
	if !updated {
		sv.ID = panelNewID()
		cfg.Servers = append(cfg.Servers, sv)
	}
	// 本次部署用到的密码留在会话内存里，供本次进程内后续 action 兜底。
	panelSessionSetPassword(sv.ID, deployPW)
	if !req.RememberPassword {
		// remember=false：其它服务器已经落盘的密码也搬进内存并从配置清空，避免仍然落盘。
		for i := range cfg.Servers {
			if cfg.Servers[i].ID == sv.ID {
				cfg.Servers[i].Password = ""
				continue
			}
			if pw := strings.TrimSpace(cfg.Servers[i].Password); pw != "" {
				panelSessionSetPassword(cfg.Servers[i].ID, pw)
			}
			cfg.Servers[i].Password = ""
		}
	}
	cfg.SelectedID = sv.ID
	cfg.GroupSelection = make([]PanelGroupRef, 0, len(payloads))
	for _, p := range payloads {
		cfg.GroupSelection = append(cfg.GroupSelection, PanelGroupRef{Name: p.Name, Path: p.KeysPath})
	}
	cfg.RememberPassword = req.RememberPassword
	cfg.Bot = req.Bot
	cfg.DailyAt = req.DailyAt
	cfg.Onboarded = true
	// 把自定义路径组记下来，下次打开仍可用
	extra := make([]PanelGroupRef, 0, len(cfg.ExtraGroups)+len(cfg.GroupSelection))
	seen := map[string]bool{}
	for _, g := range cfg.ExtraGroups {
		clean := strings.ToLower(filepath.Clean(g.Path))
		if !seen[clean] {
			seen[clean] = true
			extra = append(extra, g)
		}
	}
	localRoot := strings.ToLower(filepath.Clean(panelDataRoot()))
	for _, g := range payloads {
		clean := filepath.Clean(g.KeysPath)
		if strings.HasPrefix(strings.ToLower(clean), localRoot+string(filepath.Separator)) {
			continue
		}
		if !seen[strings.ToLower(clean)] {
			seen[strings.ToLower(clean)] = true
			extra = append(extra, PanelGroupRef{Name: g.Name, Path: clean})
		}
	}
	cfg.ExtraGroups = extra
	if err := savePanelConfig(cfg); err != nil {
		send(map[string]any{"done": true, "error": "部署成功，但保存本机配置失败：" + err.Error()})
		return
	}
	st, _ := s.panelState(cfg)
	// 注意：不回传服务器访问令牌；需要在浏览器打开服务器界面时走 action=open（SSH 隧道）。
	send(map[string]any{"done": true, "ok": true, "state": st})
}

// ---------- 远程操作 ----------

type panelActionReq struct {
	Server    PanelServer `json:"server"`
	KeyPath   string      `json:"keyPath"`
	Action    string      `json:"action"`
	TargetDir string      `json:"targetDir"`
	Bot       *PanelBot   `json:"bot,omitempty"`
	Embed     bool        `json:"embed,omitempty"`
}

func (s *panelApp) handlePanelAction(w http.ResponseWriter, r *http.Request) {
	var b panelActionReq
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	switch b.Action {
	case "pushconfig":
		s.handlePanelPushConfig(w, b)
		return
	case "token":
		s.fail(w, 400, fmt.Errorf("出于安全考虑，面板不再提供读取服务器访问令牌"))
		return
	}
	key := strings.TrimSpace(b.KeyPath)
	if key == "" {
		if kp, _, err := panelEnsureKey(); err == nil {
			key = kp
		}
	}
	host := panelCleanHost(b.Server.Host)
	if host == "" {
		s.fail(w, 400, fmt.Errorf("缺少服务器 IP"))
		return
	}
	// 请求没带密码时，用本次会话内存或本机已保存（加密）的密码兜底。
	if strings.TrimSpace(b.Server.Password) == "" {
		b.Server.Password = panelServerPasswordFor(b.Server)
	}
	panelRememberActionPassword(b.Server)
	target := panelSSH{Host: host, Port: b.Server.Port, User: b.Server.User, Password: b.Server.Password, KeyPath: key}
	switch b.Action {
	case "status", "logs", "start", "stop", "restart", "daily", "harvest", "test":
		out, err := panelRemoteAction(target, b.Action)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		s.writeJSON(w, 200, map[string]any{"ok": true, "out": out})
	case "results":
		out, err := panelPullResults(target, host, b.TargetDir)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		s.writeJSON(w, 200, map[string]any{"ok": true, "out": out})
	case "open":
		url, err := panelOpenServerUI(b.Server, key, b.Embed)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		s.writeJSON(w, 200, map[string]any{"ok": true, "url": url})
	default:
		s.fail(w, 400, fmt.Errorf("未知操作 %q", b.Action))
	}
}

// handlePanelPushConfig 把已保存的 PanelBot 写入服务器推送配置（不返回、不记录任何密钥值）。
//   - 新布局：/opt/dreambot/dreambot.env（DREAMBOT_DEBOX_KEY/DREAMBOT_DEBOX_GROUP/DREAMBOT_TG_TOKEN/DREAMBOT_TG_CHAT）
//   - 旧布局：/opt/dreambot/tg.env（TG_BOT_TOKEN/TG_CHAT_ID）与 /opt/dreambot/debox.env（DEBOX_APP_KEY/DEBOX_GROUP_ID），保留其它行
func (s *panelApp) handlePanelPushConfig(w http.ResponseWriter, b panelActionReq) {
	key := strings.TrimSpace(b.KeyPath)
	if key == "" {
		if kp, _, err := panelEnsureKey(); err == nil {
			key = kp
		}
	}
	host := panelCleanHost(b.Server.Host)
	if host == "" {
		s.fail(w, 400, fmt.Errorf("缺少服务器 IP"))
		return
	}
	if strings.TrimSpace(b.Server.Password) == "" {
		b.Server.Password = panelServerPasswordFor(b.Server)
	}
	panelRememberActionPassword(b.Server)
	target := panelSSH{Host: host, Port: b.Server.Port, User: b.Server.User, Password: b.Server.Password, KeyPath: key}
	c, err := target.dialAuto()
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	defer c.Close()
	layout, err := panelProbeLayout(c)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if layout.Mode == "none" {
		s.fail(w, 400, fmt.Errorf("没有检测到 DreamBot 服务器布局（既没有 /var/lib/dreambot/.token，也没有 /opt/dreambot/data/*/.token）"))
		return
	}
	bot := loadPanelConfig().Bot
	if b.Bot != nil {
		if v := strings.TrimSpace(b.Bot.DeBoxKey); v != "" {
			bot.DeBoxKey = v
		}
		if v := strings.TrimSpace(b.Bot.DeBoxGroup); v != "" {
			bot.DeBoxGroup = v
		}
		if v := strings.TrimSpace(b.Bot.TGToken); v != "" {
			bot.TGToken = v
		}
		if v := strings.TrimSpace(b.Bot.TGChat); v != "" {
			bot.TGChat = v
		}
	}
	var wrote []string
	var notes []string
	switch layout.Mode {
	case "new":
		updates := panelBotEnvNew(bot)
		if !panelHasEnvUpdates(updates) {
			s.fail(w, 400, fmt.Errorf("还没有可写入的推送配置（请先填写并保存 DeBox 或 Telegram）"))
			return
		}
		if _, err := panelUpdateEnvFile(c, "/opt/dreambot/dreambot.env", updates, layout.Owner); err != nil {
			s.fail(w, 500, err)
			return
		}
		wrote = append(wrote, "/opt/dreambot/dreambot.env")
		notes = append(notes, "新布局已写入 dreambot.env；为避免打断正在跑的任务未自动重启 dreambot 服务，重启后生效")
	case "legacy":
		tg := panelBotEnvTG(bot)
		dbx := panelBotEnvDebox(bot)
		if !panelHasEnvUpdates(tg) && !panelHasEnvUpdates(dbx) {
			s.fail(w, 400, fmt.Errorf("还没有可写入的推送配置（请先填写并保存 DeBox 或 Telegram）"))
			return
		}
		// 先校验两份配置，避免写完 tg.env 才发现 debox.env 的值不合法。
		if _, err := panelCleanEnvUpdates(tg); err != nil {
			s.fail(w, 400, err)
			return
		}
		if _, err := panelCleanEnvUpdates(dbx); err != nil {
			s.fail(w, 400, err)
			return
		}
		if panelHasEnvUpdates(tg) {
			if _, err := panelUpdateEnvFile(c, "/opt/dreambot/tg.env", tg, layout.Owner); err != nil {
				s.fail(w, 500, err)
				return
			}
			wrote = append(wrote, "/opt/dreambot/tg.env")
		}
		if panelHasEnvUpdates(dbx) {
			if _, err := panelUpdateEnvFile(c, "/opt/dreambot/debox.env", dbx, layout.Owner); err != nil {
				s.fail(w, 500, err)
				return
			}
			wrote = append(wrote, "/opt/dreambot/debox.env")
		}
		notes = append(notes, "旧布局已写入 tg.env/debox.env；报表脚本（cron 每 5 分钟）下次运行读取新配置，不会重启 dreambot 服务")
	}
	if len(wrote) == 0 {
		s.fail(w, 400, fmt.Errorf("没有写入任何推送配置"))
		return
	}
	note := strings.Join(notes, "；")
	msg := "已保存推送配置：" + strings.Join(wrote, "、")
	if note != "" {
		msg += "\n" + note
	}
	s.writeJSON(w, 200, map[string]any{"ok": true, "out": msg, "wrote": wrote, "note": note})
}

func panelRemoteAction(t panelSSH, action string) (string, error) {
	c, err := t.dialAuto()
	if err != nil {
		return "", err
	}
	defer c.Close()
	layout, perr := panelProbeLayout(c)
	if action == "test" {
		if perr != nil {
			layout = panelLayout{Mode: "none"}
		}
		return panelConnectionTestText(c, t, layout), nil
	}
	switch action {
	case "status":
		if perr != nil {
			return "", perr
		}
		return panelStatusText(c, layout), nil
	case "logs":
		out, _ := panelRun(c, "journalctl -u dreambot -n 150 --no-pager 2>/dev/null || true")
		return panelRedactSecrets(strings.TrimSpace(out), layout.Token), nil
	case "start", "stop", "restart":
		out, err := panelRun(c, "systemctl "+action+" dreambot; sleep 1; systemctl is-active dreambot 2>/dev/null || true")
		out = panelRedactSecrets(strings.TrimSpace(out), layout.Token)
		if err != nil {
			if out != "" {
				return out, fmt.Errorf("%s", out)
			}
			return "", err
		}
		return out, nil
	case "token":
		return "", fmt.Errorf("出于安全考虑，面板不再提供读取服务器访问令牌")
	case "daily", "harvest":
		if perr != nil {
			return "", perr
		}
		if layout.Mode == "none" {
			return "", fmt.Errorf("没有检测到 DreamBot 数据目录（/var/lib/dreambot/.token 或 /opt/dreambot/data/*/.token 都不存在）")
		}
		if strings.TrimSpace(layout.Token) == "" {
			return "", fmt.Errorf("读不到服务器访问令牌（%s），服务可能还没启动", layout.TokenPath)
		}
		return panelTriggerDaily(c, layout, action)
	}
	return "", fmt.Errorf("未知操作 %q", action)
}

// panelTriggerDaily 通过服务器本地接口触发每日任务或全组归集。
// 令牌/口令只在服务器端脚本里读取，不进入响应；daily 在口令文件读不到时会发送 {}
// （服务器模式启动时已用口令文件解锁，允许空密码触发，和现有生产脚本一致）。
func panelTriggerDaily(c *ssh.Client, layout panelLayout, action string) (string, error) {
	endpoint := "/api/daily/run"
	timeout := "60"
	needPW := false
	if action == "harvest" {
		endpoint = "/api/harvest/all"
		timeout = "900"
		needPW = true
	}
	pwPath := panelShellQuote(layout.PasswordPath)
	script := `TOKEN=$(tr -d '\r\n' < ` + panelShellQuote(layout.TokenPath) + ` 2>/dev/null || true)
if [ -z "$TOKEN" ]; then echo "读不到服务器访问令牌（服务可能没启动）"; exit 1; fi
PW=""
if [ -f ` + pwPath + ` ]; then
  PW=$(tr -d '\r\n' < ` + pwPath + ` 2>/dev/null || true)
fi
`
	if needPW {
		desc := layout.PasswordPath
		if desc == "" {
			desc = "（未找到口令文件）"
		}
		script += `if [ -z "$PW" ]; then echo "读不到解锁口令文件 ` + desc + `"; exit 1; fi
`
	}
	script += `if [ -n "$PW" ]; then
  ESC=${PW//\\/\\\\}
  ESC=${ESC//\"/\\\"}
  BODY="{\"password\":\"$ESC\"}"
else
  BODY="{}"
fi
curl -sS -m ` + timeout + ` -H "X-Token: $TOKEN" -H 'Content-Type: application/json' --data-binary "$BODY" http://127.0.0.1:` + strconv.Itoa(layout.Port) + endpoint + "\n"
	out, err := panelRunScript(c, script)
	out = panelRedactSecrets(strings.TrimSpace(out), layout.Token)
	if err != nil {
		if out != "" {
			return out, fmt.Errorf("%s", out)
		}
		return "", fmt.Errorf("触发服务器任务失败：%v", err)
	}
	return out, nil
}

// ---------- 拉取结果 ----------

func panelExtractTarGz(data []byte, dir string) ([]string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("结果压缩包格式不对：%w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var files []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return files, err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			continue
		}
		name := filepath.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." || name == "" || filepath.IsAbs(name) || strings.HasPrefix(name, "..") {
			continue
		}
		dst := filepath.Join(dir, name)
		if !strings.HasPrefix(dst, filepath.Clean(dir)+string(filepath.Separator)) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return files, err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			return files, err
		}
		_, cerr := io.Copy(f, io.LimitReader(tr, 64<<20))
		f.Close()
		if cerr != nil {
			return files, cerr
		}
		files = append(files, name)
	}
	return files, nil
}

func panelPullResults(t panelSSH, host, targetDir string) (string, error) {
	c, err := t.dialAuto()
	if err != nil {
		return "", err
	}
	defer c.Close()
	layout, err := panelProbeLayout(c)
	if err != nil {
		return "", err
	}
	if layout.Mode == "none" {
		return "", fmt.Errorf("没有检测到 DreamBot 数据目录（/var/lib/dreambot/.token 或 /opt/dreambot/data/*/.token 都不存在），无法拉取结果")
	}
	base := strings.TrimSpace(targetDir)
	if base == "" {
		base = panelDownloadsDir()
	}
	if err := os.MkdirAll(base, 0755); err != nil {
		return "", err
	}
	sub := "DreamBot-" + strings.ReplaceAll(panelCleanHost(host), ":", "_") + "-" + time.Now().Format("20060102-150405")
	outDir := filepath.Join(base, sub)
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return "", err
	}
	cmd := panelPullScript(layout)
	raw, err := panelRunBytes(c, cmd)
	if err != nil {
		return "", fmt.Errorf("服务器读取结果失败：%w", err)
	}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("__NONE__")) || len(raw) == 0 {
		_ = os.Remove(outDir)
		return "", fmt.Errorf("服务器上还没有可拉取的收益记录/报表（%s，目录 %s；可能还没跑过）；目标目录：%s", layout.label(), layout.ReportDir, base)
	}
	files, err := panelExtractTarGz(raw, outDir)
	if err != nil {
		return "", err
	}
	// 附上最近日志，方便排查
	if jl, e := panelRun(c, "journalctl -u dreambot -n 300 --no-pager 2>/dev/null || true"); e == nil && strings.TrimSpace(jl) != "" {
		jl = panelRedactSecrets(jl, layout.Token)
		_ = os.WriteFile(filepath.Join(outDir, "服务器日志.txt"), []byte(jl), 0644)
		files = append(files, "服务器日志.txt")
	}
	if len(files) == 0 {
		return "", fmt.Errorf("服务器上没有可拉取的记录")
	}
	sortStrings(files)
	return fmt.Sprintf("已拉取 %d 个文件到：%s\n%s", len(files), outDir, strings.Join(files, "\n")), nil
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// ---------- SSH 隧道打开服务器界面 ----------

type panelTunnel struct {
	ln     net.Listener
	client *ssh.Client
}

var panelTunnels = struct {
	mu sync.Mutex
	m  map[string]*panelTunnel
}{m: map[string]*panelTunnel{}}

func panelOpenServerUI(sv PanelServer, keyPath string, embed bool) (string, error) {
	host := panelCleanHost(sv.Host)
	port := sv.Port
	if port <= 0 {
		port = 22
	}
	t := panelSSH{Host: host, Port: port, User: sv.User, Password: sv.Password, KeyPath: keyPath}
	c, err := t.dialAuto()
	if err != nil {
		return "", err
	}
	layout, err := panelProbeLayout(c)
	if err != nil {
		c.Close()
		return "", err
	}
	if layout.Mode == "none" {
		c.Close()
		return "", fmt.Errorf("没有检测到 DreamBot 服务器布局（/var/lib/dreambot/.token 或 /opt/dreambot/data/*/.token 都不存在）")
	}
	targetPort := layout.Port
	if targetPort <= 0 {
		targetPort = 8911
	}
	token := strings.TrimSpace(layout.Token)
	if token == "" {
		c.Close()
		return "", fmt.Errorf("读不到服务器访问令牌（%s），服务可能没启动。可以先用“测试连接”或“检查状态”查看", layout.TokenPath)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.Close()
		return "", err
	}
	key := strings.ToLower(host) + ":" + strconv.Itoa(port) + ":" + strings.ToLower(strings.TrimSpace(sv.User))
	panelTunnels.mu.Lock()
	if old := panelTunnels.m[key]; old != nil {
		_ = old.ln.Close()
		_ = old.client.Close()
	}
	panelTunnels.m[key] = &panelTunnel{ln: ln, client: c}
	panelTunnels.mu.Unlock()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				rc, err := c.Dial("tcp", "127.0.0.1:"+strconv.Itoa(targetPort))
				if err != nil {
					conn.Close()
					return
				}
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(rc, conn); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, rc); done <- struct{}{} }()
				<-done
				conn.Close()
				rc.Close()
			}(conn)
		}
	}()
	url := "http://" + ln.Addr().String() + "/?t=" + token
	if !embed {
		openBrowser(url)
	}
	return url, nil
}

var _ = exec.Command
