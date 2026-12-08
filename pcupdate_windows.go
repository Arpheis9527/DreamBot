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
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	pcUpdateManifest = "https://raterbot.site/dreambot/pc-version.json"
	pcUpdateCode     = 96
)

type pcManifest struct {
	VersionCode int    `json:"versionCode"`
	VersionName string `json:"versionName"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Notes       string `json:"notes"`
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

// maybeCheckPCUpdate 启动后检查 PC 版更新；有新版弹窗确认，下载校验后重启安装。
func maybeCheckPCUpdate() {
	if os.Getenv("DREAMBOT_NO_UPDATE") == "1" {
		return
	}
	time.Sleep(3 * time.Second)
	m, err := fetchPCManiifest()
	if err != nil || m.VersionCode <= pcUpdateCode || m.URL == "" {
		return
	}
	msg := fmt.Sprintf("发现新版本 %s（当前 %s）\n\nWindows 桌面版更新 · %s/%s\n\n%s\n\n是否下载并安装？\n安装时程序会自动退出并完成更新。",
		m.VersionName, appVersion, runtime.GOOS, runtime.GOARCH, m.Notes)
	if msgBox("DreamBot 更新", msg, MB_YESNO|MB_ICONINFO) != IDYES {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		msgBox("更新失败", "找不到当前程序路径："+err.Error(), MB_ICONWARN)
		return
	}
	tmp := updateTempPath(m.VersionName)
	if err := downloadAndVerify(m.URL, m.SHA256, tmp); err != nil {
		msgBox("更新失败", "下载或校验失败：\n"+err.Error(), MB_ICONWARN)
		_ = os.Remove(tmp)
		return
	}
	if err := startPCUpdate(tmp, exe); err != nil {
		msgBox("更新失败", "无法启动安装进程：\n"+err.Error(), MB_ICONWARN)
		return
	}
	msgBox("DreamBot 更新", "新版本已下载，点击确定后程序将退出并自动安装重启。", MB_ICONINFO)
	os.Exit(0)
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
	// 先探测大小和是否支持 Range；支持就 8 路并发下载，单连接慢时能明显加速
	size, ranges := probeDownload(c, url)
	if size > 4<<20 && ranges {
		if err := parallelDownload(c, url, dst, size, 8); err == nil {
			return verifyDownloaded(dst, want)
		}
		// 并发失败就退回单连接
		_ = os.Remove(dst)
	}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && !equalFold(got, want) {
		return fmt.Errorf("sha256 不一致：got %s want %s", got, want)
	}
	return nil
}

func probeDownload(c *http.Client, url string) (int64, bool) {
	req, err := http.NewRequest(http.MethodHead, url, nil)
	if err != nil {
		return 0, false
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	ranges := strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes")
	return resp.ContentLength, ranges
}

func parallelDownload(c *http.Client, url, dst string, size int64, workers int) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		return err
	}
	chunk := (size + int64(workers) - 1) / int64(workers)
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		start := int64(i) * chunk
		end := start + chunk - 1
		if end >= size {
			end = size - 1
		}
		if start > end {
			continue
		}
		go func(start, end int64) {
			var lastErr error
			for attempt := 0; attempt < 3; attempt++ {
				req, err := http.NewRequest(http.MethodGet, url, nil)
				if err != nil {
					lastErr = err
					continue
				}
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
				resp, err := c.Do(req)
				if err != nil {
					lastErr = err
					continue
				}
				if resp.StatusCode != http.StatusPartialContent {
					resp.Body.Close()
					lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
					continue
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					lastErr = err
					continue
				}
				if _, err := f.WriteAt(body, start); err != nil {
					lastErr = err
					continue
				}
				errCh <- nil
				return
			}
			errCh <- lastErr
		}(start, end)
	}
	for i := 0; i < workers; i++ {
		if err := <-errCh; err != nil {
			return err
		}
	}
	return f.Sync()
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
func startPCUpdate(newExe, target string) error {
	script := filepath.Join(filepath.Dir(newExe), fmt.Sprintf("dreambot-update-%d-%d.cmd", os.Getpid(), time.Now().UnixNano()))
	body := "@echo off\r\n" +
		"setlocal\r\n" +
		":wait\r\n" +
		"tasklist /FI \"PID eq %~1\" /NH 2>nul | find \"%~1\" >nul\r\n" +
		"if not errorlevel 1 (\r\n" +
		"  timeout /t 1 /nobreak >nul\r\n" +
		"  goto wait\r\n" +
		")\r\n" +
		"copy /y \"%~2\" \"%~3\" >nul\r\n" +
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

// checkPCUpdate 查询 PC 版最新版本（供界面“检查更新”按钮用）。
func checkPCUpdate(ctx context.Context) (*UpdateInfo, error) {
	m, err := fetchPCManiifest()
	if err != nil {
		return nil, err
	}
	info := &UpdateInfo{
		Current:     appVersion,
		Latest:      m.VersionName,
		Notes:       m.Notes,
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
