package main

// 服务器版操作面板：远端布局探测与通用远程工具。
//
// 目前线上存在两套服务器目录布局，面板必须都兼容：
//   - 新布局（面板部署的机器）：/opt/dreambot/DreamBot、/var/lib/dreambot/data/<组>/、
//     /opt/dreambot/password、/var/lib/dreambot/.token、服务用户 dreambot、端口 8910。
//   - 旧布局（现有生产 VPS）：/opt/dreambot/dreambot、/opt/dreambot/data/<组>/、
//     /etc/dreambot-secret/<组>/password、/opt/dreambot/data/<第一组>/.token、
//     服务用户 funbot、端口 8911、报表在 /opt/dreambot/。
//
// 探测顺序按约定：先看 /var/lib/dreambot/.token（新布局）；否则看
// /opt/dreambot/data/*/.token（旧布局）；两者都没有时再根据目录/二进制痕迹判断。

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

type panelLayout struct {
	Mode         string // "new" | "legacy" | "none"
	Port         int
	DataDir      string
	ReportDir    string
	TokenPath    string
	Token        string
	PasswordPath string
	AppDir       string
	Owner        string
	ServiceGroup string
	HasNewToken  bool
	HasOldTraces bool
}

func (l panelLayout) label() string {
	switch l.Mode {
	case "new":
		return "新布局（/var/lib/dreambot/.token 存在）"
	case "legacy":
		return "旧布局（/opt/dreambot/data/*/.token 存在）"
	default:
		return "未检测到 DreamBot 布局"
	}
}

// panelProbeScript 只输出带前缀的标记行，不在 stderr/日志里回显 token。
// 注意：token 会被读到 Go 内存里用于调用服务器本地接口，但不会进入响应或日志。
const panelProbeScript = `set +e
UNIT="$(systemctl cat dreambot 2>/dev/null || true)"
unitval() { printf '%s\n' "$UNIT" | grep -o -- "$1 [^ ]*" | head -n 1 | awk '{print $2}'; }
KEYS="$(unitval '-keys')"
TOKFILE="$(unitval '-token-file')"
PWFILE="$(unitval '-password-file')"
ADDR="$(unitval '-addr')"
HAS_NEW=0
NEW_TOK=""
if [ -f /var/lib/dreambot/.token ]; then
  HAS_NEW=1
  NEW_TOK="$(tr -d '\r\n' < /var/lib/dreambot/.token 2>/dev/null)"
fi
OLD_TOK=""
OLD_TOK_PATH=""
if [ -n "$TOKFILE" ] && [ -f "$TOKFILE" ]; then
  OLD_TOK_PATH="$TOKFILE"
  OLD_TOK="$(tr -d '\r\n' < "$TOKFILE" 2>/dev/null)"
fi
if [ -z "$OLD_TOK_PATH" ]; then
  for f in /opt/dreambot/data/*/.token; do
    [ -f "$f" ] || continue
    OLD_TOK_PATH="$f"
    OLD_TOK="$(tr -d '\r\n' < "$f" 2>/dev/null)"
    break
  done
fi
if [ -z "$PWFILE" ] && [ -n "$OLD_TOK_PATH" ]; then
  grp="$(basename "$(dirname "$OLD_TOK_PATH")")"
  if [ -f "/etc/dreambot-secret/$grp/password" ]; then
    PWFILE="/etc/dreambot-secret/$grp/password"
  fi
fi
if [ -z "$PWFILE" ]; then
  for f in /etc/dreambot-secret/*/password; do
    [ -f "$f" ] || continue
    PWFILE="$f"
    break
  done
fi
if [ -z "$PWFILE" ] && [ -f /opt/dreambot/password ]; then
  PWFILE="/opt/dreambot/password"
fi
echo "__PANEL_HAS_NEW_TOKEN__=$HAS_NEW"
echo "__PANEL_NEW_TOKEN__=$NEW_TOK"
echo "__PANEL_UNIT_KEYS__=$KEYS"
echo "__PANEL_UNIT_TOKEN__=$TOKFILE"
echo "__PANEL_UNIT_ADDR__=$ADDR"
echo "__PANEL_OLD_TOKEN_PATH__=$OLD_TOK_PATH"
echo "__PANEL_OLD_TOKEN__=$OLD_TOK"
echo "__PANEL_PW_FILE__=$PWFILE"
echo "__PANEL_HAS_OLD_DATA__=$( [ -d /opt/dreambot/data ] && echo 1 || echo 0 )"
echo "__PANEL_HAS_OLD_SECRET__=$( [ -d /etc/dreambot-secret ] && echo 1 || echo 0 )"
echo "__PANEL_HAS_OLD_BIN__=$( [ -f /opt/dreambot/dreambot ] && echo 1 || echo 0 )"
echo "__PANEL_HAS_NEW_DIR__=$( [ -d /var/lib/dreambot ] && echo 1 || echo 0 )"
echo "__PANEL_HAS_NEW_BIN__=$( [ -f /opt/dreambot/DreamBot ] && echo 1 || echo 0 )"
`

type panelProbeInfo struct {
	HasNewToken  bool
	NewToken     string
	UnitKeys     string
	UnitToken    string
	UnitAddr     string
	OldTokenPath string
	OldToken     string
	PasswordFile string
	HasOldData   bool
	HasOldSecret bool
	HasOldBin    bool
	HasNewDir    bool
	HasNewBin    bool
}

func panelProbeBool(v string) bool { return strings.TrimSpace(v) == "1" }

// panelParseProbe 解析探测脚本输出，纯函数便于单测。
func panelParseProbe(out string) panelProbeInfo {
	vals := map[string]string{}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if !strings.HasPrefix(line, "__PANEL_") {
			continue
		}
		rest := strings.TrimPrefix(line, "__PANEL_")
		i := strings.Index(rest, "__=")
		if i < 0 {
			continue
		}
		// "__=" 是 3 个字符：两个下划线 + 等号，值从 i+3 开始。
		vals[rest[:i]] = strings.TrimSpace(rest[i+3:])
	}
	return panelProbeInfo{
		HasNewToken:  panelProbeBool(vals["HAS_NEW_TOKEN"]),
		NewToken:     vals["NEW_TOKEN"],
		UnitKeys:     vals["UNIT_KEYS"],
		UnitToken:    vals["UNIT_TOKEN"],
		UnitAddr:     vals["UNIT_ADDR"],
		OldTokenPath: vals["OLD_TOKEN_PATH"],
		OldToken:     vals["OLD_TOKEN"],
		PasswordFile: vals["PW_FILE"],
		HasOldData:   panelProbeBool(vals["HAS_OLD_DATA"]),
		HasOldSecret: panelProbeBool(vals["HAS_OLD_SECRET"]),
		HasOldBin:    panelProbeBool(vals["HAS_OLD_BIN"]),
		HasNewDir:    panelProbeBool(vals["HAS_NEW_DIR"]),
		HasNewBin:    panelProbeBool(vals["HAS_NEW_BIN"]),
	}
}

func panelPortFromAddr(addr string) int {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return 0
	}
	i := strings.LastIndex(addr, ":")
	if i < 0 || i+1 >= len(addr) {
		return 0
	}
	n, err := strconv.Atoi(addr[i+1:])
	if err != nil || n <= 0 || n > 65535 {
		return 0
	}
	return n
}

// panelLayoutFromProbe 把原始探测结果映射成可用的布局。纯函数。
func panelLayoutFromProbe(p panelProbeInfo) panelLayout {
	l := panelLayout{
		HasNewToken:  p.HasNewToken,
		HasOldTraces: p.HasOldData || p.HasOldSecret,
		AppDir:       "/opt/dreambot",
	}
	switch {
	case p.HasNewToken:
		l.Mode = "new"
	case p.OldTokenPath != "" || p.OldToken != "":
		l.Mode = "legacy"
	case l.HasOldTraces || p.HasOldBin:
		l.Mode = "legacy"
	case p.HasNewDir || p.HasNewBin:
		l.Mode = "new"
	default:
		l.Mode = "none"
	}

	unitPort := panelPortFromAddr(p.UnitAddr)
	switch l.Mode {
	case "new":
		l.Owner = "dreambot"
		l.DataDir = "/var/lib/dreambot/data"
		if p.UnitKeys != "" {
			l.DataDir = path.Dir(path.Dir(p.UnitKeys))
			l.ServiceGroup = path.Base(path.Dir(p.UnitKeys))
		}
		l.ReportDir = path.Dir(l.DataDir)
		l.TokenPath = "/var/lib/dreambot/.token"
		if strings.HasPrefix(p.UnitToken, "/var/lib/dreambot/") {
			l.TokenPath = p.UnitToken
		}
		l.Token = p.NewToken
		l.PasswordPath = p.PasswordFile
		if l.PasswordPath == "" {
			l.PasswordPath = "/opt/dreambot/password"
		}
		l.Port = unitPort
		if l.Port == 0 {
			l.Port = 8910
		}
	case "legacy":
		l.Owner = "funbot"
		l.DataDir = "/opt/dreambot/data"
		if p.UnitKeys != "" {
			l.DataDir = path.Dir(path.Dir(p.UnitKeys))
			l.ServiceGroup = path.Base(path.Dir(p.UnitKeys))
		}
		if l.ServiceGroup == "" && p.OldTokenPath != "" {
			l.ServiceGroup = path.Base(path.Dir(p.OldTokenPath))
		}
		l.ReportDir = path.Dir(l.DataDir)
		l.TokenPath = p.OldTokenPath
		l.Token = p.OldToken
		l.PasswordPath = p.PasswordFile
		if l.PasswordPath == "" && l.TokenPath != "" {
			grp := path.Base(path.Dir(l.TokenPath))
			l.PasswordPath = "/etc/dreambot-secret/" + grp + "/password"
		}
		l.Port = unitPort
		if l.Port == 0 {
			l.Port = 8911
		}
	default:
		l.Port = unitPort
	}
	return l
}

// panelProbeLayout 在已连接的 SSH 会话上探测服务器布局。
func panelProbeLayout(c *ssh.Client) (panelLayout, error) {
	out, err := panelRunScript(c, panelProbeScript)
	if err != nil {
		// 不把原始输出带进错误，避免任何内容（包括 token）被回显。
		return panelLayout{}, fmt.Errorf("探测服务器布局失败（%v）", err)
	}
	return panelLayoutFromProbe(panelParseProbe(out)), nil
}

var panelTokenQueryRe = regexp.MustCompile(`([?&]t=)[^\s&"']+`)

// panelRedactSecrets 给要展示的日志/错误脱敏：替换已知 secret 和 URL 里的 ?t=token。
func panelRedactSecrets(text string, secrets ...string) string {
	for _, sec := range secrets {
		sec = strings.TrimSpace(sec)
		if len(sec) >= 8 {
			text = strings.ReplaceAll(text, sec, "***")
		}
	}
	return panelTokenQueryRe.ReplaceAllString(text, "${1}***")
}

// panelCleanEnvUpdates 清洗待写入 env 的键值：空值表示不修改；不允许空白字符。
func panelCleanEnvUpdates(updates map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(updates))
	for k, v := range updates {
		k = strings.TrimSpace(k)
		if k == "" || strings.ContainsAny(k, "= \t\r\n") {
			continue
		}
		v = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", ""))
		if v == "" {
			continue
		}
		if strings.ContainsAny(v, " \t") {
			return nil, fmt.Errorf("%s 的值不能包含空白字符", k)
		}
		out[k] = v
	}
	return out, nil
}

func panelHasEnvUpdates(updates map[string]string) bool {
	for _, v := range updates {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// panelMergeEnv 按“只更新非空项、保留其它行/注释/顺序”的规则合并 env 文本。
// 返回合并后的文本和是否有变化；纯函数便于单测。
func panelMergeEnv(existing string, updates map[string]string) (string, bool) {
	clean, err := panelCleanEnvUpdates(updates)
	if err != nil || len(clean) == 0 {
		return existing, false
	}
	text := strings.ReplaceAll(existing, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	seen := map[string]bool{}
	changed := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val, ok := clean[key]
		if !ok {
			continue
		}
		newLine := key + "=" + val
		if line != newLine {
			lines[i] = newLine
			changed = true
		}
		seen[key] = true
	}
	var missing []string
	for k := range clean {
		if !seen[k] {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		for _, k := range missing {
			lines = append(lines, k+"="+clean[k])
		}
		lines = append(lines, "")
		changed = true
	}
	if !changed {
		return existing, false
	}
	return strings.Join(lines, "\n"), true
}

// panelEnsureOwner 尽量把远端文件 chown 给服务用户；用户不存在时静默跳过（权限仍为 600）。
func panelEnsureOwner(c *ssh.Client, remotePath, owner string) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return
	}
	q := panelShellQuote(owner)
	_, _ = panelRun(c, "id -u "+q+" >/dev/null 2>&1 && chown "+q+":"+q+" "+panelShellQuote(remotePath)+" 2>/dev/null || true")
}

// panelUpdateEnvFile 读取远端 env → 合并 → 覆盖写入（0600）→ 尽量 chown。
// 只要 updates 里有非空值就一定会写文件（保证权限/属主），不返回任何值内容。
func panelUpdateEnvFile(c *ssh.Client, remotePath string, updates map[string]string, owner string) (bool, error) {
	clean, err := panelCleanEnvUpdates(updates)
	if err != nil {
		return false, err
	}
	if len(clean) == 0 {
		return false, nil
	}
	existing, _ := panelRun(c, "cat "+panelShellQuote(remotePath)+" 2>/dev/null || true")
	merged, _ := panelMergeEnv(existing, clean)
	if err := panelUpload(c, remotePath, []byte(merged), "0600"); err != nil {
		return false, fmt.Errorf("写入 %s 失败：%v", remotePath, err)
	}
	panelEnsureOwner(c, remotePath, owner)
	return true, nil
}

func panelBotEnvNew(bot PanelBot) map[string]string {
	return map[string]string{
		"DREAMBOT_DEBOX_KEY":   bot.DeBoxKey,
		"DREAMBOT_DEBOX_GROUP": bot.DeBoxGroup,
		"DREAMBOT_TG_TOKEN":    bot.TGToken,
		"DREAMBOT_TG_CHAT":     bot.TGChat,
	}
}

func panelBotEnvTG(bot PanelBot) map[string]string {
	return map[string]string{"TG_BOT_TOKEN": bot.TGToken, "TG_CHAT_ID": bot.TGChat}
}

func panelBotEnvDebox(bot PanelBot) map[string]string {
	return map[string]string{"DEBOX_APP_KEY": bot.DeBoxKey, "DEBOX_GROUP_ID": bot.DeBoxGroup}
}

// panelPullScript 生成拉取结果的远端脚本：旧布局按生产路径收集报表/截图，
// 新布局保持原来的 xlsx/log 收集方式。
func panelPullScript(layout panelLayout) string {
	dir := panelShellQuote(layout.ReportDir)
	if layout.Mode == "legacy" {
		return `cd ` + dir + ` 2>/dev/null || { echo __NONE__; exit 0; }
LIST=""
addf() { [ -f "$1" ] && LIST="$LIST $1"; }
for f in 收益记录-*.xlsx 收益总表.xlsx 全组结果.json report.log; do addf "$f"; done
for f in 报表截图/*.png; do addf "$f"; done
if [ -z "$LIST" ]; then echo __NONE__; else tar -czf - $LIST; fi
`
	}
	return `cd ` + dir + ` 2>/dev/null || exit 0
FILES=$(find . -maxdepth 2 -type f \( -name '*.xlsx' -o -name '*.log' \) 2>/dev/null | head -300)
if [ -z "$FILES" ]; then echo __NONE__; else tar -czf - $FILES; fi
`
}

// panelStatusText 生成给 UI 看的文本状态（不包含访问令牌；日志做脱敏）。
func panelStatusText(c *ssh.Client, layout panelLayout) string {
	var b strings.Builder
	activeOut, _ := panelRun(c, "systemctl is-active dreambot 2>/dev/null || true")
	active := strings.TrimSpace(activeOut)
	if active == "" {
		active = "未知（没有 systemd 服务或未安装）"
	}
	b.WriteString("== 服务状态 ==\n" + active + "\n")
	b.WriteString("== 布局 ==\n" + layout.label() + "\n")
	if layout.DataDir != "" {
		b.WriteString("数据目录：" + layout.DataDir + "；报表目录：" + layout.ReportDir + "；接口端口：" + strconv.Itoa(layout.Port) + "\n")
	}
	b.WriteString("== 每日任务 ==\n")
	if layout.DataDir != "" {
		dailyScript := `DATA=` + panelShellQuote(layout.DataDir) + `
GROUP=` + panelShellQuote(layout.ServiceGroup) + `
F=""
if [ -n "$GROUP" ] && [ -f "$DATA/$GROUP/daily.json" ]; then
  F="$DATA/$GROUP/daily.json"
fi
if [ -z "$F" ]; then
  for f in "$DATA"/*/daily.json; do
    [ -f "$f" ] || continue
    F="$f"
    break
  done
fi
if [ -n "$F" ]; then
  echo "文件: $F"
  cat "$F" 2>/dev/null || true
  echo
fi
`
		if out, _ := panelRunScript(c, dailyScript); strings.TrimSpace(out) != "" {
			b.WriteString(strings.TrimSpace(out) + "\n")
		} else {
			b.WriteString("（还没有 daily.json）\n")
		}
		b.WriteString("== 账户组 ==\n")
		if g, _ := panelRun(c, "ls -1 "+panelShellQuote(layout.DataDir)+" 2>/dev/null || true"); strings.TrimSpace(g) != "" {
			b.WriteString(strings.TrimSpace(g) + "\n")
		} else {
			b.WriteString("（空）\n")
		}
		b.WriteString("== 最近报表 ==\n")
		reportScript := `cd ` + panelShellQuote(layout.ReportDir) + ` 2>/dev/null || exit 0
for f in 收益记录-*.xlsx 收益总表.xlsx 全组结果.json; do [ -e "$f" ] && ls -ld --time-style=+%m-%d_%H:%M "$f"; done 2>/dev/null | tail -n 8
ls -1 报表截图/*.png 2>/dev/null | tail -n 3
`
		if out, _ := panelRunScript(c, reportScript); strings.TrimSpace(out) != "" {
			b.WriteString(strings.TrimSpace(out) + "\n")
		} else {
			b.WriteString("（还没有报表文件）\n")
		}
	} else {
		b.WriteString("（未检测到数据目录）\n")
	}
	b.WriteString("== 最近日志（已脱敏） ==\n")
	if logs, _ := panelRun(c, "journalctl -u dreambot -n 12 --no-pager 2>/dev/null || true"); strings.TrimSpace(logs) != "" {
		b.WriteString(panelRedactSecrets(strings.TrimSpace(logs), layout.Token) + "\n")
	} else {
		b.WriteString("（没有日志）\n")
	}
	return b.String()
}

// panelConnectionTestText 生成“测试连接”文本：主机、systemd、服务、布局、文件、公钥。
// 不读取/输出访问令牌和密码，也不依赖 DreamBot 服务是否在运行。
func panelConnectionTestText(c *ssh.Client, t panelSSH, layout panelLayout) string {
	var b strings.Builder
	host, _ := panelRun(c, "hostname 2>/dev/null || true")
	kernel, _ := panelRun(c, "uname -r 2>/dev/null || true")
	sys, _ := panelRun(c, "command -v systemctl >/dev/null 2>&1 && echo 有 || echo 无")
	active, _ := panelRun(c, "systemctl is-active dreambot 2>/dev/null || true")
	enabled, _ := panelRun(c, "systemctl is-enabled dreambot 2>/dev/null || true")
	b.WriteString("== SSH ==\n连接成功：" + t.address() + "\n")
	b.WriteString("== 主机 ==\n")
	b.WriteString("hostname：" + strings.TrimSpace(host) + "\n")
	b.WriteString("kernel：" + strings.TrimSpace(kernel) + "\n")
	b.WriteString("systemctl：" + strings.TrimSpace(sys) + "\n")
	b.WriteString("== DreamBot 服务 ==\n")
	svc := strings.TrimSpace(active)
	if svc == "" {
		svc = "未安装或未运行"
	}
	en := strings.TrimSpace(enabled)
	if en != "" {
		svc += "（" + en + "）"
	}
	b.WriteString("dreambot：" + svc + "\n")
	b.WriteString("== 布局 ==\n" + layout.label() + "\n")
	if layout.Mode != "none" {
		b.WriteString("数据目录：" + layout.DataDir + "\n")
		b.WriteString("报表目录：" + layout.ReportDir + "\n")
		b.WriteString("接口端口：" + strconv.Itoa(layout.Port) + "\n")
		if layout.Token != "" {
			b.WriteString("访问令牌：有（" + layout.TokenPath + "）\n")
		} else if layout.TokenPath != "" {
			b.WriteString("访问令牌：读不到（" + layout.TokenPath + "，服务可能还没启动过）\n")
		} else {
			b.WriteString("访问令牌：未找到\n")
		}
		if layout.PasswordPath != "" {
			b.WriteString("解锁口令文件：" + layout.PasswordPath + "\n")
		}
	} else {
		b.WriteString("没有找到 /var/lib/dreambot/.token 或 /opt/dreambot/data/*/.token；\n新服务器可以点“开始部署到服务器”。\n")
	}
	b.WriteString("== DreamBot 文件 ==\n")
	if bins, _ := panelRun(c, "ls -l /opt/dreambot/dreambot /opt/dreambot/DreamBot 2>/dev/null || true"); strings.TrimSpace(bins) != "" {
		b.WriteString(strings.TrimSpace(bins) + "\n")
	} else {
		b.WriteString("（/opt/dreambot 下没有 dreambot / DreamBot 可执行文件）\n")
	}
	b.WriteString("== 本机公钥 ==\n")
	if _, pub, err := panelEnsureKey(); err == nil {
		if out, _ := panelRun(c, "grep -qxF "+panelShellQuote(pub)+" ~/.ssh/authorized_keys 2>/dev/null && echo yes || echo no"); strings.TrimSpace(out) == "yes" {
			b.WriteString("部署公钥：已安装到服务器 ~/.ssh/authorized_keys\n")
		} else {
			b.WriteString("部署公钥：尚未安装（部署时会自动安装；需要提供服务器密码）\n")
		}
	}
	return b.String()
}
