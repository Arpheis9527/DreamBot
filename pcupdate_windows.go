//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	pcUpdateManifest = "https://raterbot.site/dreambot/pc-version.json"
	pcUpdateCode = 220
)

type pcManifest struct {
	VersionCode int    `json:"versionCode"`
	VersionName string `json:"versionName"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Notes       string `json:"notes"`
	Changes     []updateChange `json:"changes"`
}

var (
	user32      = syscall.NewLazyDLL("user32.dll")
	procMsgBox  = user32.NewProc("MessageBoxW")
	MB_YESNO    = uintptr(0x00000004)
	MB_ICONINFO = uintptr(0x00000040)
	MB_ICONWARN = uintptr(0x00000030)
	IDYES       = 6
)

func msgBox(title, text string, flags uintptr) int {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(text)
	r, _, _ := procMsgBox.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), flags)
	return int(r)
}

// maybeCheckPCUpdate 启动后静默检查：有新版只在页面提示，
// 更新入口在「版本与更新」里，那里能看到公告和带进度的下载条。
func maybeCheckPCUpdate() {
	if os.Getenv("DREAMBOT_NO_UPDATE") == "1" {
		return
	}
	time.Sleep(3 * time.Second)
	m, err := fetchPCManiifest()
	if err != nil || m.VersionCode <= pcUpdateCode || m.URL == "" {
		return
	}
	updateState.mu.Lock()
	updateState.v.Stage = "发现新版本 " + m.VersionName + "，可在页面点「下载更新」"
	updateState.mu.Unlock()
}

func trimV(s string) string {
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		return s[1:]
	}
	return s
}

func fetchPCManiifest() (*pcManifest, error) {
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(pcUpdateManifest)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var m pcManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}


// updateTempPath 选一个真正可写的临时文件路径。
// 之前直接用 D:\Temp\DreamBot-update-<版本>.exe：同名文件被旧版本/杀软占用时
// 会报 "open ...: Access is denied"，导致自动更新失败。
func updateTempPath(version string) string {
	part := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		}
		return '-'
	}, version)
	name := fmt.Sprintf("DreamBot-update-%s-%d-%d.exe", part, os.Getpid(), time.Now().UnixNano())
	var dirs []string
	// 优先用户目录：有些机器的 D:\Temp 被安全软件/权限限制，写 exe 会 Access denied。
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		dirs = append(dirs, filepath.Join(la, "DreamBot"))
	}
	if appdata := os.Getenv("APPDATA"); appdata != "" {
		dirs = append(dirs, filepath.Join(appdata, "DreamBot"))
	}
	dirs = append(dirs, os.TempDir())
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			continue
		}
		p := filepath.Join(d, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			continue
		}
		_ = f.Close()
		_ = os.Remove(p)
		return p
	}
	return filepath.Join(os.TempDir(), name)
}

func downloadAndVerify(url, want, dst string) error {
	c := &http.Client{Timeout: 10 * time.Minute}
	size, ranges := probeDownload(c, url)
	updateProgressBegin("下载更新", size)
	var finalErr error
	defer func() { updateProgressEnd(finalErr) }()
	if size > 4<<20 && ranges {
		if err := parallelDownload(c, url, dst, size, 8); err == nil {
			updateProgressStage("校验文件")
			finalErr = verifyDownloaded(dst, want)
			return finalErr
		}
		_ = os.Remove(dst)
		updateProgressBegin("下载更新（单连接）", size)
	}
	resp, err := c.Get(url)
	if err != nil {
		finalErr = err
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		finalErr = fmt.Errorf("HTTP %d", resp.StatusCode)
		return finalErr
	}
	if size <= 0 && resp.ContentLength > 0 {
		updateProgressSetTotal(resp.ContentLength)
	}
	f, err := os.Create(dst)
	if err != nil {
		finalErr = err
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), progressReader{r: resp.Body}); err != nil {
		f.Close()
		finalErr = err
		return err
	}
	if err := f.Close(); err != nil {
		finalErr = err
		return err
	}
	updateProgressStage("校验文件")
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && !equalFold(got, want) {
		finalErr = fmt.Errorf("sha256 不一致：got %s want %s", got, want)
		return finalErr
	}
	return nil
}
// checkPCUpdate 读版本清单，和当前 versionCode 比。
func checkPCUpdate(ctx context.Context) (*UpdateInfo, error) {
	m, err := fetchPCManiifest()
	if err != nil {
		return nil, err
	}
	info := &UpdateInfo{
		Current:     appVersion,
		Latest:      m.VersionName,
		Notes:       m.Notes,
		Changes:     m.Changes,
		DownloadURL: m.URL,
		CanApply:    true,
	}
	info.Available = m.VersionCode > pcUpdateCode
	if !info.Available {
		info.Latest = appVersion
	}
	return info, nil
}

// applyPCUpdate 下载并校验新 exe，交给替换脚本后由调用方退出进程。
func applyPCUpdate(ctx context.Context) error {
	m, err := fetchPCManiifest()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	tmp := updateTempPath(m.VersionName)
	if err := downloadAndVerify(m.URL, m.SHA256, tmp); err != nil {
		return err
	}
	return startPCUpdate(tmp, exe)
}

func verifyDownloaded(dst, want string) error {
	f, err := os.Open(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && !equalFold(got, want) {
		return fmt.Errorf("sha256 不一致：got %s want %s", got, want)
	}
	return nil
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// startPCUpdate 写一个等待退出→替换→重启的批处理，并脱离当前进程启动。
// updateScriptPath 挑一个真正可写的目录放替换脚本。
// 之前固定用 os.TempDir()，有些机器 TEMP 目录被安全软件拦住，
// 会出现 "open ...dreambot-update-xxx.cmd: Access is denied"。
func updateScriptPath(name string) (string, error) {
	candidates := make([]string, 0, 3)
	if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
		candidates = append(candidates, filepath.Join(dir, "DreamBot"))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Dir(exe))
	}
	candidates = append(candidates, os.TempDir())
	var lastErr error
	for _, dir := range candidates {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			lastErr = err
			continue
		}
		p := filepath.Join(dir, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			lastErr = err
			continue
		}
		f.Close()
		_ = os.Remove(p)
		return p, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可写目录")
	}
	return "", lastErr
}

func startPCUpdate(newExe, target string) error {
	script, err := updateScriptPath(fmt.Sprintf("dreambot-update-%d.cmd", os.Getpid()))
	if err != nil {
		return fmt.Errorf("找不到可写目录放更新脚本：%w", err)
	}
	// 不再用 tasklist | find 等进程退出：find 会开黑窗、卡在「选择」模式关不掉。
	// 直接循环 copy 覆盖，旧进程关掉后文件不再占用就能复制成功，最多等 60 秒。
	body := "@echo off\r\n" +
		"setlocal\r\n" +
		"set /a tries=0\r\n" +
		":wait\r\n" +
		"copy /y \"%~2\" \"%~3\" >nul 2>nul\r\n" +
		"if not errorlevel 1 goto ok\r\n" +
		"set /a tries+=1\r\n" +
		"if %tries% GEQ 60 exit /b 1\r\n" +
		"timeout /t 1 /nobreak >nul\r\n" +
		"goto wait\r\n" +
		":ok\r\n" +
		"start \"\" \"%~3\"\r\n" +
		"del /f /q \"%~2\" >nul 2>nul\r\n" +
		"(goto) 2>nul & del \"%~f0\"\r\n"
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("cmd.exe", "/c", script, strconv.Itoa(os.Getpid()), newExe, target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x00000008 | 0x00000200}
	return cmd.Start()
}
