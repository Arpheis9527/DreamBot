package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPanelSecretEncryptRoundTrip(t *testing.T) {
	plain := "服务器密码-abc-123"
	enc, err := encryptSecret(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, panelSecretPrefix) {
		t.Fatalf("加密结果缺少前缀: %q", enc)
	}
	if strings.Contains(enc, plain) {
		t.Fatalf("密文里出现了明文: %q", enc)
	}
	if got := decryptSecret(enc); got != plain {
		t.Fatalf("解密结果不对: got %q want %q", got, plain)
	}
	// 已加密值再次加密应保持不变（便于 load → save 不重复套娃）。
	enc2, err := encryptSecret(enc)
	if err != nil || enc2 != enc {
		t.Fatalf("重复加密应保持不变: err=%v enc2=%q", err, enc2)
	}
	// 空串/旧版明文保持兼容。
	if got := decryptSecret(""); got != "" {
		t.Fatalf("空串解密应为空: %q", got)
	}
	if got := decryptSecret("legacy-plain-password"); got != "legacy-plain-password" {
		t.Fatalf("旧版明文应原样读出: %q", got)
	}
	// 篡改密文不能解出内容。
	bad := enc[:len(enc)-2] + "AA"
	if bad == enc {
		bad = enc[:len(enc)-2] + "BB"
	}
	if got := decryptSecret(bad); got != "" {
		t.Fatalf("篡改后的密文不应解出内容: %q", got)
	}
}

func TestPanelEncryptDecryptConfig(t *testing.T) {
	cfg := PanelConfig{
		RememberPassword: true,
		Servers: []PanelServer{
			{ID: "s-1", Host: "1.2.3.4", Port: 22, User: "root", Password: "pw-server"},
			{ID: "s-2", Host: "5.6.7.8", Port: 22, User: "root"},
		},
		Bot: PanelBot{DeBoxKey: "debox-key-secret", DeBoxGroup: "group-1", TGToken: "tg-token-secret", TGChat: "-100"},
	}
	enc, err := panelEncryptConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if enc.Servers[0].Password == "pw-server" || enc.Bot.DeBoxKey == "debox-key-secret" || enc.Bot.TGToken == "tg-token-secret" {
		t.Fatalf("配置里仍有明文敏感字段: %+v", enc)
	}
	if enc.Servers[1].Password != "" {
		t.Fatalf("空密码不应被加密成非空: %q", enc.Servers[1].Password)
	}
	if enc.Bot.DeBoxGroup != "group-1" || enc.Bot.TGChat != "-100" {
		t.Fatalf("非敏感字段不应被改动: %+v", enc.Bot)
	}
	raw, _ := json.Marshal(enc)
	if strings.Contains(string(raw), "pw-server") || strings.Contains(string(raw), "debox-key-secret") || strings.Contains(string(raw), "tg-token-secret") {
		t.Fatalf("序列化后的配置包含明文: %s", raw)
	}
	dec := panelDecryptConfig(enc)
	if dec.Servers[0].Password != "pw-server" || dec.Bot.DeBoxKey != "debox-key-secret" || dec.Bot.TGToken != "tg-token-secret" {
		t.Fatalf("解密配置失败: %+v", dec)
	}
}

func TestPanelSaveConfigMergedPasswordSemantics(t *testing.T) {
	panelSessionMu.Lock()
	panelSessionPasswords = map[string]string{}
	panelSessionMu.Unlock()

	old := PanelConfig{Servers: []PanelServer{{ID: "s-merge", Host: "1.2.3.4", Port: 22, User: "root", Password: "old-pw"}}}

	// remember=true + 空密码 → 保留已保存密码
	in := PanelConfig{Servers: []PanelServer{{ID: "s-merge", Host: "1.2.3.4", Port: 22, User: "root", Password: ""}}}
	merged := panelSaveConfigMerged(old, in, true)
	if merged.Servers[0].Password != "old-pw" {
		t.Fatalf("remember=true 且空密码时应保留旧密码，got %q", merged.Servers[0].Password)
	}
	if got := panelSessionPassword("s-merge"); got != "old-pw" {
		t.Fatalf("会话内存应同步旧密码: %q", got)
	}

	// remember=false → 配置不保留明文，但本次会话内存仍可用
	in2 := PanelConfig{Servers: []PanelServer{{ID: "s-merge", Host: "1.2.3.4", Port: 22, User: "root", Password: ""}}}
	merged2 := panelSaveConfigMerged(old, in2, false)
	if merged2.Servers[0].Password != "" {
		t.Fatalf("remember=false 时配置里不应保留密码: %q", merged2.Servers[0].Password)
	}
	if got := panelSessionPassword("s-merge"); got != "old-pw" {
		t.Fatalf("remember=false 时应把旧密码搬到会话内存: %q", got)
	}
	if got := panelServerPasswordFor(PanelServer{ID: "s-merge"}); got != "old-pw" {
		t.Fatalf("action/deploy 应能从会话内存兜底取到密码: %q", got)
	}

	// 用户输入了新密码：remember=false 只进内存，不进配置
	in3 := PanelConfig{Servers: []PanelServer{{ID: "s-merge", Host: "1.2.3.4", Port: 22, User: "root", Password: "new-pw"}}}
	merged3 := panelSaveConfigMerged(old, in3, false)
	if merged3.Servers[0].Password != "" {
		t.Fatalf("remember=false 新密码不应落盘: %q", merged3.Servers[0].Password)
	}
	if got := panelSessionPassword("s-merge"); got != "new-pw" {
		t.Fatalf("新密码应更新会话内存: %q", got)
	}

	// 删除服务器后清理会话密码
	merged4 := panelSaveConfigMerged(old, PanelConfig{}, false)
	_ = merged4
	if got := panelSessionPassword("s-merge"); got != "" {
		t.Fatalf("删除服务器后应清理会话密码: %q", got)
	}
}

func TestPanelMergeEnv(t *testing.T) {
	existing := "# comment\r\nWEB_DIR=/var/www\r\nDEBOX_APP_KEY=old-key\r\nBASE_URL=https://example.com\r\n"
	updates := map[string]string{
		"DEBOX_APP_KEY":  "new-key",
		"DEBOX_GROUP_ID": "cc0onr82",
		"TG_BOT_TOKEN":   "",
	}
	got, changed := panelMergeEnv(existing, updates)
	if !changed {
		t.Fatal("应判定为有变化")
	}
	for _, want := range []string{"# comment\n", "WEB_DIR=/var/www\n", "DEBOX_APP_KEY=new-key\n", "BASE_URL=https://example.com\n", "DEBOX_GROUP_ID=cc0onr82\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("合并结果缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "old-key") {
		t.Fatalf("旧值应被替换:\n%s", got)
	}
	if strings.Contains(got, "\r") {
		t.Fatalf("结果不应包含 CR:\n%s", got)
	}
	if strings.Contains(got, "TG_BOT_TOKEN") {
		t.Fatalf("空更新不应写入/清空键:\n%s", got)
	}

	// 空文件 + 多个新增键：按 key 排序追加，末尾带换行
	got2, changed2 := panelMergeEnv("", map[string]string{"B": "2", "A": "1"})
	if !changed2 || got2 != "A=1\nB=2\n" {
		t.Fatalf("空文件合并结果不对: changed=%v got=%q", changed2, got2)
	}

	// 值不变时不改动原文
	same := "A=1\n"
	if got3, changed3 := panelMergeEnv(same, map[string]string{"A": "1"}); changed3 || got3 != same {
		t.Fatalf("无变化时不应改写: changed=%v got=%q", changed3, got3)
	}
	// 重复键：全部更新，避免最后一行旧值覆盖新值
	if gotDup, _ := panelMergeEnv("A=old\nB=2\nA=old2\n", map[string]string{"A": "new"}); strings.Contains(gotDup, "old") || strings.Count(gotDup, "A=new") != 2 {
		t.Fatalf("重复键更新不对: %q", gotDup)
	}

	if _, err := panelCleanEnvUpdates(map[string]string{"TG_BOT_TOKEN": "bad value"}); err == nil {
		t.Fatal("含空白的值应报错")
	}
}

func TestPanelProbeLayout(t *testing.T) {
	legacy := strings.Join([]string{
		"__PANEL_HAS_NEW_TOKEN__=0",
		"__PANEL_NEW_TOKEN__=",
		"__PANEL_UNIT_KEYS__=/opt/dreambot/data/孙总1组/keys.json",
		"__PANEL_UNIT_TOKEN__=/opt/dreambot/data/孙总1组/.token",
		"__PANEL_UNIT_ADDR__=127.0.0.1:8911",
		"__PANEL_OLD_TOKEN_PATH__=/opt/dreambot/data/孙总1组/.token",
		"__PANEL_OLD_TOKEN__=tok-legacy-1234567890",
		"__PANEL_PW_FILE__=/etc/dreambot-secret/孙总1组/password",
		"__PANEL_HAS_OLD_DATA__=1",
		"__PANEL_HAS_OLD_SECRET__=1",
		"__PANEL_HAS_OLD_BIN__=1",
		"__PANEL_HAS_NEW_DIR__=0",
		"__PANEL_HAS_NEW_BIN__=0",
	}, "\n")
	info := panelParseProbe(legacy)
	l := panelLayoutFromProbe(info)
	if l.Mode != "legacy" || l.Port != 8911 || l.DataDir != "/opt/dreambot/data" || l.ReportDir != "/opt/dreambot" {
		t.Fatalf("旧布局解析不对: %+v", l)
	}
	if l.TokenPath != "/opt/dreambot/data/孙总1组/.token" || l.Token != "tok-legacy-1234567890" {
		t.Fatalf("旧布局 token 解析不对: %+v", l)
	}
	if l.PasswordPath != "/etc/dreambot-secret/孙总1组/password" || l.Owner != "funbot" {
		t.Fatalf("旧布局口令/属主解析不对: %+v", l)
	}
	if l.ServiceGroup != "孙总1组" {
		t.Fatalf("旧布局服务组解析不对: %+v", l)
	}
	if !l.HasOldTraces || l.HasNewToken {
		t.Fatalf("旧布局痕迹标记不对: %+v", l)
	}

	newLayout := strings.Join([]string{
		"__PANEL_HAS_NEW_TOKEN__=1",
		"__PANEL_NEW_TOKEN__=tok-new-1234567890",
		"__PANEL_UNIT_KEYS__=/var/lib/dreambot/data/组1/keys.json",
		"__PANEL_UNIT_TOKEN__=/var/lib/dreambot/.token",
		"__PANEL_UNIT_ADDR__=127.0.0.1:8910",
		"__PANEL_OLD_TOKEN_PATH__=",
		"__PANEL_OLD_TOKEN__=",
		"__PANEL_PW_FILE__=/opt/dreambot/password",
		"__PANEL_HAS_OLD_DATA__=0",
		"__PANEL_HAS_OLD_SECRET__=0",
		"__PANEL_HAS_OLD_BIN__=0",
		"__PANEL_HAS_NEW_DIR__=1",
		"__PANEL_HAS_NEW_BIN__=1",
	}, "\n")
	l2 := panelLayoutFromProbe(panelParseProbe(newLayout))
	if l2.Mode != "new" || l2.Port != 8910 || l2.DataDir != "/var/lib/dreambot/data" || l2.ReportDir != "/var/lib/dreambot" {
		t.Fatalf("新布局解析不对: %+v", l2)
	}
	if l2.Token != "tok-new-1234567890" || l2.TokenPath != "/var/lib/dreambot/.token" || l2.PasswordPath != "/opt/dreambot/password" || l2.Owner != "dreambot" {
		t.Fatalf("新布局 token/口令解析不对: %+v", l2)
	}
	if l2.ServiceGroup != "组1" {
		t.Fatalf("新布局服务组解析不对: %+v", l2)
	}

	// 仅有旧布局痕迹（没有 .token）也应判为旧布局，便于状态/部署警告
	l3 := panelLayoutFromProbe(panelParseProbe("__PANEL_HAS_OLD_DATA__=1\n"))
	if l3.Mode != "legacy" || !l3.HasOldTraces {
		t.Fatalf("旧布局痕迹应判为 legacy: %+v", l3)
	}
	// 都没有
	if l4 := panelLayoutFromProbe(panelParseProbe("")); l4.Mode != "none" {
		t.Fatalf("空探测应为 none: %+v", l4)
	}
	// 端口解析
	if got := panelPortFromAddr("127.0.0.1:8911"); got != 8911 {
		t.Fatalf("端口解析失败: %d", got)
	}
	if got := panelPortFromAddr("bad"); got != 0 {
		t.Fatalf("坏端口应为 0: %d", got)
	}
}

func TestPanelRedactSecrets(t *testing.T) {
	text := "startup http://127.0.0.1:8911/?t=abcdef1234567890&x=1 token=abcdef1234567890"
	got := panelRedactSecrets(text, "abcdef1234567890")
	if strings.Contains(got, "abcdef1234567890") {
		t.Fatalf("已知 token 未被脱敏: %s", got)
	}
	if !strings.Contains(got, "?t=***") {
		t.Fatalf("URL t 参数未被脱敏: %s", got)
	}
}

func TestPanelScanGroups(t *testing.T) {
	root := t.TempDir()
	validA := `{"public":[{"index":0,"kind":"member","address":"0x1111111111111111111111111111111111111111"},{"index":1,"kind":"master","address":"0x2222222222222222222222222222222222222222"}]}`
	writeTestFile(t, filepath.Join(root, "A组", "keys.json"), validA)
	writeTestFile(t, filepath.Join(root, "B组", "keys.json"), "{bad json")
	writeTestFile(t, filepath.Join(root, "C组", "play-only.json"), `{"addresses":[]}`)
	writeTestFile(t, filepath.Join(root, ".hidden", "keys.json"), validA)
	writeTestFile(t, filepath.Join(root, "loose.json"), "{}")

	groups, err := panelScanGroups(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("应只扫到 2 个含 keys.json 的一级子目录，got %d: %+v", len(groups), groups)
	}
	if groups[0].Name != "A组" || groups[0].Count != 2 || groups[0].Master != "0x2222222222222222222222222222222222222222" || groups[0].Error != "" {
		t.Fatalf("A组解析不对: %+v", groups[0])
	}
	if groups[1].Name != "B组" || groups[1].Error == "" {
		t.Fatalf("B组应带解析错误且不崩: %+v", groups[1])
	}

	// 直接传组目录 / keys.json
	one, err := panelScanGroups(filepath.Join(root, "A组"))
	if err != nil || len(one) != 1 || one[0].Count != 2 {
		t.Fatalf("扫描单个组目录失败: err=%v groups=%+v", err, one)
	}
	two, err := panelScanGroups(filepath.Join(root, "A组", "keys.json"))
	if err != nil || len(two) != 1 || two[0].Count != 2 {
		t.Fatalf("扫描单个 keys.json 失败: err=%v groups=%+v", err, two)
	}
	if _, err := panelScanGroups(filepath.Join(root, "missing")); err == nil {
		t.Fatal("不存在的路径应报错")
	}
}

func TestPanelBuildPayloadsCarriesExtras(t *testing.T) {
	root := t.TempDir()
	pub := []VaultMeta{{Index: 0, Kind: "member", Source: "mnemonic", Address: "0x1111111111111111111111111111111111111111"}}
	vault, err := encryptKeystoreV3([]byte(`{"seats":[]}`), "test-pass-123", pub)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(vault)
	if err != nil {
		t.Fatal(err)
	}
	groupNoPlay := filepath.Join(root, "无名单组")
	writeTestFile(t, filepath.Join(groupNoPlay, "keys.json"), string(raw))
	writeTestFile(t, filepath.Join(groupNoPlay, "keys.json.settings.json"), `{"master":"0x1111111111111111111111111111111111111111","paused":false}`)
	writeTestFile(t, filepath.Join(groupNoPlay, "收益基线.json"), `{"date":"2026-01-01"}`)

	groupWithPlay := filepath.Join(root, "有钱总组")
	writeTestFile(t, filepath.Join(groupWithPlay, "keys.json"), string(raw))
	writeTestFile(t, filepath.Join(groupWithPlay, "keys.json.settings.json"), `{"master":"0x1111111111111111111111111111111111111111"}`)
	writeTestFile(t, filepath.Join(groupWithPlay, "play-only.json"), `{"addresses":["0x1111111111111111111111111111111111111111"]}`)
	writeTestFile(t, filepath.Join(groupWithPlay, "收益基线.json"), `{"date":"2026-01-01"}`)
	writeTestFile(t, filepath.Join(groupWithPlay, "收益账本.json"), `{"rows":[]}`)
	writeTestFile(t, filepath.Join(groupWithPlay, "统计元数据.json"), `{"master":"0x1111111111111111111111111111111111111111"}`)

	refs := []PanelGroupRef{
		{Name: "无名单组", Path: filepath.Join(groupNoPlay, "keys.json")},
		{Name: "有钱总组", Path: filepath.Join(groupWithPlay, "keys.json")},
	}
	payloads, err := panelBuildPayloads(refs, "test-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 2 {
		t.Fatalf("payload 数量不对: %d", len(payloads))
	}
	if payloads[0].HasPlayOnly {
		t.Fatal("无名单组不应标记 HasPlayOnly")
	}
	if len(payloads[0].Extras) != 1 || payloads[0].Extras[0].Name != "收益基线.json" {
		t.Fatalf("无名单组 extras 不对: %+v", payloads[0].Extras)
	}
	if !payloads[1].HasPlayOnly {
		t.Fatal("有钱总组应标记 HasPlayOnly")
	}
	names := map[string]bool{}
	for _, x := range payloads[1].Extras {
		names[x.Name] = true
		if len(x.Data) == 0 {
			t.Fatalf("附加文件 %s 内容为空", x.Name)
		}
	}
	for _, want := range []string{"play-only.json", "收益基线.json", "收益账本.json", "统计元数据.json"} {
		if !names[want] {
			t.Fatalf("payload 缺少附加文件 %s: %+v", want, payloads[1].Extras)
		}
	}

	// 错误密码必须在本地验证阶段被拒绝（不会上传）
	if _, err := panelBuildPayloads(refs[:1], "wrong-pass-123"); err == nil {
		t.Fatal("错误解锁密码应被拒绝")
	}
}

func TestPanelCopyGroupFilesCarriesExtras(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	writeTestFile(t, filepath.Join(src, "keys.json"), `{"public":[]}`)
	writeTestFile(t, filepath.Join(src, "keys.json.settings.json"), `{}`)
	writeTestFile(t, filepath.Join(src, "play-only.json"), `{"addresses":[]}`)
	writeTestFile(t, filepath.Join(src, "收益基线.json"), `{}`)
	writeTestFile(t, filepath.Join(src, "收益账本.json"), `{}`)
	writeTestFile(t, filepath.Join(src, "统计元数据.json"), `{}`)
	if err := os.MkdirAll(dst, 0700); err != nil {
		t.Fatal(err)
	}
	if err := panelCopyGroupFiles(filepath.Join(src, "keys.json"), filepath.Join(dst, "keys.json")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"keys.json", "keys.json.settings.json", "play-only.json", "收益基线.json", "收益账本.json", "统计元数据.json"} {
		if _, err := os.Stat(filepath.Join(dst, name)); err != nil {
			t.Fatalf("导入组缺少 %s: %v", name, err)
		}
	}
}

func TestPanelPullScriptLayouts(t *testing.T) {
	legacy := panelPullScript(panelLayout{Mode: "legacy", ReportDir: "/opt/dreambot"})
	for _, want := range []string{"收益记录-*.xlsx", "收益总表.xlsx", "全组结果.json", "report.log", "报表截图/*.png", "/opt/dreambot"} {
		if !strings.Contains(legacy, want) {
			t.Fatalf("旧布局拉取脚本缺少 %q:\n%s", want, legacy)
		}
	}
	newer := panelPullScript(panelLayout{Mode: "new", ReportDir: "/var/lib/dreambot"})
	if !strings.Contains(newer, "/var/lib/dreambot") || !strings.Contains(newer, "find .") {
		t.Fatalf("新布局拉取脚本不对:\n%s", newer)
	}
}

// TestPanelAPISmoke 用 httptest 直接跑 Handler（不启动真实服务/不连 SSH），
// 验证 CSP、同源 iframe 放行、state/save/scan 契约以及落盘加密。
func TestPanelAPISmoke(t *testing.T) {
	tmp := t.TempDir()
	// 让面板的配置/密钥写到临时目录，不碰真实用户目录。
	t.Setenv("APPDATA", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("HOME", tmp)
	t.Setenv("DREAMBOT_PANEL_CONFIG_DIR", filepath.Join(tmp, "DreamBotServerPanel"))

	s := newPanelApp("panel-smoke-token")
	h := s.handler()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = bytes.NewBufferString(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:8910"+path, rdr)
		req.Host = "127.0.0.1:8910"
		req.Header.Set("X-Token", "panel-smoke-token")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1) CSP 允许同源 iframe；服务器面板脚本已外置为 server-panel.js。
	rec := do("GET", "/server-panel.html", "")
	if rec.Code != 200 {
		t.Fatalf("server-panel.html 状态码 %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("CSP 应允许同源 iframe: %s", csp)
	}
	if !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("CSP 不应放宽 script-src: %s", csp)
	}
	panelBody := rec.Body.String()
	if !strings.Contains(panelBody, `src="server-panel.js"`) || strings.Contains(panelBody, "<script>") {
		t.Fatalf("server-panel.html 应使用外置脚本且不含内联脚本")
	}

	// 2) 无 token 拒绝；带 token 的 state 正常（锁定状态也可用）。
	req := httptest.NewRequest("GET", "http://127.0.0.1:8910/api/server/state", nil)
	req.Host = "127.0.0.1:8910"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req)
	if rec2.Code != 401 {
		t.Fatalf("无 X-Token 应返回 401，got %d", rec2.Code)
	}
	rec3 := do("GET", "/api/server/state", "")
	if rec3.Code != 200 {
		t.Fatalf("state 状态码 %d: %s", rec3.Code, rec3.Body.String())
	}
	var state struct {
		PublicKey    string `json:"publicKey"`
		KeyPath      string `json:"keyPath"`
		RememberPass bool   `json:"rememberPassword"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &state); err != nil {
		t.Fatalf("state JSON 解析失败: %v", err)
	}
	if !strings.HasPrefix(state.PublicKey, "ssh-ed25519 ") || state.KeyPath == "" {
		t.Fatalf("state 应返回本机部署公钥: %+v", state)
	}

	// 3) 保存 remember=true：密码/token 必须加密落盘。
	saveBody := `{"config":{"onboarded":false,"servers":[{"id":"","host":"1.2.3.4","port":22,"user":"root","password":"smoke-secret-pw","groups":[],"dailyAt":"01:00"}],"selectedId":"","selectedGroups":[],"extraGroups":[],"rememberPassword":true,"bot":{"deboxKey":"smoke-debox-key","deboxGroup":"g1","tgToken":"smoke-tg-token","tgChat":"-100"},"dailyAt":"01:00","lastDownloadDir":""}}`
	rec4 := do("POST", "/api/server/save", saveBody)
	if rec4.Code != 200 {
		t.Fatalf("save 状态码 %d: %s", rec4.Code, rec4.Body.String())
	}
	cfgPath := filepath.Join(tmp, "DreamBotServerPanel", "server_panel.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("读取本机配置失败: %v", err)
	}
	text := string(raw)
	for _, secret := range []string{"smoke-secret-pw", "smoke-debox-key", "smoke-tg-token"} {
		if strings.Contains(text, secret) {
			t.Fatalf("落盘配置里出现了明文 %q", secret)
		}
	}
	if !strings.Contains(text, panelSecretPrefix) {
		t.Fatalf("落盘配置里缺少加密前缀")
	}
	// 读取 state 仍兼容现有 UI：remember=true 时返回已记住的密码（风险已在 panel_secrets.go 说明）。
	rec5 := do("GET", "/api/server/state", "")
	var state2 struct {
		Servers []PanelServer `json:"servers"`
		Bot     PanelBot      `json:"bot"`
	}
	if err := json.Unmarshal(rec5.Body.Bytes(), &state2); err != nil {
		t.Fatalf("state2 JSON 解析失败: %v", err)
	}
	if len(state2.Servers) != 1 || state2.Servers[0].Password != "smoke-secret-pw" || state2.Bot.DeBoxKey != "smoke-debox-key" {
		t.Fatalf("state 应能读回加密保存的值: %+v", state2)
	}

	// 4) 取消记住密码 + 空 password：不落盘，但本次会话内存保留；下次 action 可兜底。
	saveBody2 := `{"config":{"onboarded":false,"servers":[{"id":"` + state2.Servers[0].ID + `","host":"1.2.3.4","port":22,"user":"root","password":"","groups":[],"dailyAt":"01:00"}],"selectedId":"","selectedGroups":[],"extraGroups":[],"rememberPassword":false,"bot":{"deboxKey":"smoke-debox-key","deboxGroup":"g1","tgToken":"smoke-tg-token","tgChat":"-100"},"dailyAt":"01:00","lastDownloadDir":""}}`
	rec6 := do("POST", "/api/server/save", saveBody2)
	if rec6.Code != 200 {
		t.Fatalf("save2 状态码 %d: %s", rec6.Code, rec6.Body.String())
	}
	raw2, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw2), "smoke-secret-pw") {
		t.Fatal("remember=false 后配置里仍出现密码明文")
	}
	if got := panelSessionPassword(state2.Servers[0].ID); got != "smoke-secret-pw" {
		t.Fatalf("remember=false 时应把密码保留在会话内存，got %q", got)
	}
	if got := panelServerPasswordFor(PanelServer{ID: state2.Servers[0].ID}); got != "smoke-secret-pw" {
		t.Fatalf("action 应能从会话内存兜底取密码，got %q", got)
	}
	rec7 := do("GET", "/api/server/state", "")
	var state3 struct {
		Servers []PanelServer `json:"servers"`
	}
	_ = json.Unmarshal(rec7.Body.Bytes(), &state3)
	if len(state3.Servers) != 1 || state3.Servers[0].Password != "" {
		t.Fatalf("remember=false 时 state 不应返回密码: %+v", state3.Servers)
	}

	// 5) 指定目录扫描。
	dataDir := filepath.Join(tmp, "scan-data")
	writeTestFile(t, filepath.Join(dataDir, "扫描组", "keys.json"), `{"public":[{"index":0,"kind":"member","address":"0x1111111111111111111111111111111111111111"}]}`)
	scanBody, _ := json.Marshal(map[string]any{"action": "scan", "path": dataDir})
	rec8 := do("POST", "/api/server/group", string(scanBody))
	if rec8.Code != 200 {
		t.Fatalf("scan 状态码 %d: %s", rec8.Code, rec8.Body.String())
	}
	var scanResp struct {
		Path   string           `json:"path"`
		Groups []PanelGroupView `json:"groups"`
	}
	if err := json.Unmarshal(rec8.Body.Bytes(), &scanResp); err != nil {
		t.Fatalf("scan JSON 解析失败: %v", err)
	}
	if scanResp.Path != dataDir || len(scanResp.Groups) != 1 || scanResp.Groups[0].Name != "扫描组" || scanResp.Groups[0].Count != 1 {
		t.Fatalf("scan 返回不对: %+v", scanResp)
	}
}
