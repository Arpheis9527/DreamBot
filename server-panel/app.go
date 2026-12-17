package main

// DreamBot 服务器操作面板（独立程序）。
// 本程序不修改、不依赖本地 DreamBot 的任何界面；只负责：
//   1) 首次引导：服务器 IP、服务器密码、本机公钥、账户组、解锁密码、推送配置、开跑时间
//   2) 通过 SSH 把 DreamBot 服务器版部署到 Linux 服务器（服务器上运行完整版 DreamBot UI，全部本地功能都有）
//   3) 服务器列表管理：状态/启停/每日任务/归集/拉取结果/同步推送/在面板内嵌打开完整功能
// 配置默认保存在本机：%APPDATA%\DreamBotServerPanel\server_panel.json（敏感字段加密）。

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

//go:embed all:ui
var uiFS embed.FS

const panelVersion = "1.0.1"
const panelWindowTitle = "DreamBot 服务器操作面板"

var panelDataRootOverride string
var panelLogPath string

// panelInitLog 把日志同时写到控制台和 %APPDATA%\DreamBotServerPanel\panel.log，
// 这样即使没有控制台（windowsgui）也能排查启动问题。
func panelInitLog() func() {
	dir := panelUserConfigRoot()
	if dir == "" {
		return func() {}
	}
	_ = os.MkdirAll(dir, 0700)
	p := filepath.Join(dir, "panel.log")
	panelLogPath = p
	if st, err := os.Stat(p); err == nil && st.Size() > 2<<20 {
		_ = os.Remove(p + ".1")
		_ = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return func() {}
	}
	// 文件放前面：无控制台启动时 stderr 可能写入失败，不能因此丢掉日志文件。
	log.SetOutput(io.MultiWriter(f, os.Stderr))
	return func() { _ = f.Close() }
}

func panelWebviewDataDir() string {
	return filepath.Join(panelUserConfigRoot(), "webview2")
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("PANIC: %v\n%s", r, debug.Stack())
			panelMessageBox(panelWindowTitle, "DreamBot 服务器操作面板启动失败：\n"+fmt.Sprint(r)+"\n\n日志文件：\n"+panelLogPath)
		}
	}()
	closeLog := panelInitLog()
	defer closeLog()
	log.SetFlags(log.Ltime)

	addr := flag.String("addr", "127.0.0.1:8919", "本地界面监听地址")
	browser := flag.Bool("browser", false, "用系统浏览器打开（不创建桌面窗口）")
	noOpen := flag.Bool("no-open", false, "不打开界面（测试/调试用）")
	dataRoot := flag.String("data-root", "", "本地 DreamBot 账户组根目录（默认自动探测 exe 同目录 data）")
	versionFlag := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()
	if *versionFlag {
		fmt.Println("DreamBot ServerPanel " + panelVersion)
		return
	}
	if strings.TrimSpace(*dataRoot) != "" {
		panelDataRootOverride = filepath.Clean(*dataRoot)
	}
	// 已经有一个面板实例在跑：把它的窗口拉到前台，避免重复开进程/看起来像“双击没反应”。
	if panelFocusExisting(panelWindowTitle) {
		return
	}

	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		log.Printf("生成令牌失败：%v", err)
		panelMessageBox(panelWindowTitle, "启动失败：无法生成访问令牌。\n"+err.Error())
		return
	}
	token := hex.EncodeToString(buf)
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Printf("监听端口失败：%v", err)
			panelMessageBox(panelWindowTitle, "启动失败：无法监听本地端口。\n"+err.Error()+"\n\n日志："+panelLogPath)
			return
		}
	}
	url := "http://" + ln.Addr().String() + "/?t=" + token
	app := newPanelApp(token)
	srv := &http.Server{Handler: app.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Println(err)
		}
	}()
	log.Printf("  DreamBot 服务器操作面板 v%s 已启动", panelVersion)
	log.Printf("  本地组目录：%s", panelDataRoot())
	log.Printf("  本机配置：%s", panelConfigPath())
	log.Printf("  分享启动日志或截图前，请遮住完整登录链接（含访问令牌）：")
	log.Printf("    %s", url)

	if !*noOpen && !*browser && desktopSupported() {
		wvDir := panelWebviewDataDir()
		_ = os.MkdirAll(wvDir, 0700)
		if err := runWindow(url, panelWindowTitle, wvDir); err == nil {
			return
		} else {
			log.Printf("  原生窗口启动失败（%v），改用默认浏览器", err)
			openBrowser(url)
			panelMessageBox(panelWindowTitle, "原生窗口启动失败，已尝试用默认浏览器打开。\n\n如果浏览器没有自动打开，请手动复制下面链接到浏览器：\n"+url+"\n\n日志文件：\n"+panelLogPath)
			select {}
		}
	}
	if !*noOpen {
		openBrowser(url)
	}
	select {}
}

// ---------- 应用对象与 HTTP 基础设施 ----------

type panelApp struct {
	token string
	mux   *http.ServeMux
}

func newPanelApp(token string) *panelApp {
	a := &panelApp{token: token, mux: http.NewServeMux()}
	a.registerRoutes()
	return a
}

func (s *panelApp) registerRoutes() {
	s.mux.HandleFunc("/api/server/state", s.guard(s.handlePanelState, false))
	s.mux.HandleFunc("/api/server/save", s.guard(s.handlePanelSave, true))
	s.mux.HandleFunc("/api/server/key", s.guard(s.handlePanelKey, false))
	s.mux.HandleFunc("/api/server/group", s.guard(s.handlePanelGroup, true))
	s.mux.HandleFunc("/api/server/verify", s.guard(s.handlePanelVerify, true))
	s.mux.HandleFunc("/api/server/deploy", s.guard(s.handlePanelDeploy, true))
	s.mux.HandleFunc("/api/server/action", s.guard(s.handlePanelAction, true))
	s.mux.HandleFunc("/api/server/open-url", s.guard(s.handlePanelOpenURL, true))
	s.mux.HandleFunc("/api/server/open-docs", s.guard(s.handlePanelOpenDocs, true))
	s.mux.HandleFunc("/api/", http.NotFound)
}

func (s *panelApp) handler() http.Handler {
	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-src http://127.0.0.1:* http://localhost:*; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.mux.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/" {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/server-panel.html"
			files.ServeHTTP(w, r2)
			return
		}
		files.ServeHTTP(w, r)
	})
}

func (s *panelApp) guard(h http.HandlerFunc, write bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method := http.MethodGet
		if write {
			method = http.MethodPost
		}
		if r.Method != method {
			w.Header().Set("Allow", method)
			s.fail(w, 405, fmt.Errorf("只接受 %s", method))
			return
		}
		if !panelLocalHost(r.Host) {
			s.fail(w, 403, fmt.Errorf("只接受本机访问，收到的 Host 是 %q", r.Host))
			return
		}
		tok := r.Header.Get("X-Token")
		if tok == "" {
			tok = r.URL.Query().Get("t")
		}
		if tok != s.token {
			s.fail(w, 401, fmt.Errorf("访问令牌不对"))
			return
		}
		h(w, r)
	}
}

func panelLocalHost(host string) bool {
	h := host
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		h = host[:i]
	}
	h = strings.Trim(h, "[]")
	switch h {
	case "127.0.0.1", "localhost", "::1", "":
		return true
	}
	return false
}

func (s *panelApp) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *panelApp) fail(w http.ResponseWriter, code int, err error) {
	s.writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (s *panelApp) body(r *http.Request, out any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("请求内容不是合法 JSON: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("请求只能包含一个 JSON 对象")
	}
	return nil
}

// ---------- 路径与公共小工具 ----------

func panelDirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".wtest-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// panelUserConfigRoot 选择本机配置/日志/WebView 缓存目录：
//   1) 环境变量 DREAMBOT_PANEL_CONFIG_DIR（测试/高级用）
//   2) 程序所在目录下的 DreamBotServerPanel（便携；和 DreamBot 一样默认放程序目录，不依赖 AppData 权限）
//   3) 系统用户配置目录（%APPDATA%\DreamBotServerPanel 等，程序目录不可写时）
//   4) 系统本地应用数据目录 / 临时目录兜底
func panelUserConfigRoot() string {
	if d := strings.TrimSpace(os.Getenv("DREAMBOT_PANEL_CONFIG_DIR")); d != "" {
		return d
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "DreamBotServerPanel")
		if panelDirWritable(cand) {
			return cand
		}
	}
	home, _ := os.UserHomeDir()
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		if d := strings.TrimSpace(os.Getenv("APPDATA")); d != "" {
			candidates = append(candidates, filepath.Join(d, "DreamBotServerPanel"))
		}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, "AppData", "Roaming", "DreamBotServerPanel"))
		}
		if d := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); d != "" {
			candidates = append(candidates, filepath.Join(d, "DreamBotServerPanel"))
		}
	case "darwin":
		if home != "" {
			candidates = append(candidates, filepath.Join(home, "Library", "Application Support", "DreamBotServerPanel"))
		}
	default:
		if d := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); d != "" {
			candidates = append(candidates, filepath.Join(d, "DreamBotServerPanel"))
		}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, ".config", "DreamBotServerPanel"))
		}
	}
	for _, c := range candidates {
		if panelDirWritable(c) {
			return c
		}
	}
	tmp := filepath.Join(os.TempDir(), "DreamBotServerPanel")
	if panelDirWritable(tmp) {
		return tmp
	}
	return ""
}

func panelHomeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

// panelDataRoot 自动探测本地 DreamBot 的账户组目录：
//   - -data-root 参数 / DREAMBOT_DATA_DIR 环境变量
//   - 本面板 exe 同目录的 data（推荐：面板与 DreamBot.exe 放在同一文件夹）
//   - 当前目录 data
//   - %APPDATA%\DreamBot\data
func panelDataRoot() string {
	if panelDataRootOverride != "" {
		return panelDataRootOverride
	}
	if d := strings.TrimSpace(os.Getenv("DREAMBOT_DATA_DIR")); d != "" {
		return d
	}
	var cands []string
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		cands = append(cands, filepath.Join(exeDir, "data"))
	}
	if cwd, err := os.Getwd(); err == nil {
		cands = append(cands, filepath.Join(cwd, "data"))
	}
	if home := panelHomeDir(); home != "" {
		cands = append(cands, filepath.Join(home, "AppData", "Roaming", "DreamBot", "data"))
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	if len(cands) > 0 {
		return cands[0]
	}
	return "data"
}

func openBrowser(url string) {
	time.Sleep(250 * time.Millisecond)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
