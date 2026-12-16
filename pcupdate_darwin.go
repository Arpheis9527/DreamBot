//go:build darwin

package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	macUpdateManifest = "https://raterbot.site/dreambot/mac-version.json"
	macUpdateCode = 220
)

type macAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type macManifest struct {
	VersionCode int      `json:"versionCode"`
	VersionName string   `json:"versionName"`
	Notes       string   `json:"notes"`
	Changes     []updateChange `json:"changes"`
	Intel       macAsset `json:"intel"`
	Arm         macAsset `json:"arm"`
}

// maybeCheckPCUpdate 在 macOS 上同样检查更新：下载 → 校验 → 询问 → 替换并重启。
func maybeCheckPCUpdate() {
	time.Sleep(6 * time.Second)
	m, err := fetchMacManifest()
	if err != nil || m.VersionCode <= macUpdateCode {
		return
	}
	asset := m.Intel
	if runtime.GOARCH == "arm64" {
		asset = m.Arm
	}
	if asset.URL == "" || asset.SHA256 == "" {
		return
	}
	// 先问再下，避免启动时悄悄拉 10MB 卡住（网络慢时尤其明显）。
	if !macConfirm(fmt.Sprintf("发现新版本 %s（当前 %s）\n\nmacOS 版更新 · %s/%s\n\n%s\n\n是否下载并安装？\n下载量约 6 MB，安装时程序会自动重启。",
		m.VersionName, appVersion, runtime.GOOS, runtime.GOARCH, m.Notes)) {
		return
	}
	log.Printf("开始下载 macOS 更新 %s…", m.VersionName)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("dreambot-mac-%d-%d.zip", m.VersionCode, time.Now().UnixNano()))
	if err := downloadMac(asset.URL, asset.SHA256, tmpZip); err != nil {
		log.Printf("macOS 更新下载失败：%v", err)
		macAlert("下载失败", fmt.Sprintf("下载更新失败：%v\n\n可以打开 https://raterbot.site/dreambot/ 手动下载最新 macOS 包。", err))
		return
	}
	tmp, err := extractMacBinary(tmpZip)
	_ = os.Remove(tmpZip)
	if err != nil {
		log.Printf("macOS 更新解压失败：%v", err)
		macAlert("更新失败", fmt.Sprintf("解压更新失败：%v", err))
		return
	}
	// 下载已完成，直接替换并重启。
	exe, err := os.Executable()
	if err != nil {
		log.Printf("macOS 更新失败：%v", err)
		return
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		log.Printf("macOS 更新替换失败：%v", err)
		return
	}
	if err := copyFile(tmp, exe); err != nil {
		_ = os.Rename(old, exe)
		log.Printf("macOS 更新写入失败：%v", err)
		return
	}
	_ = os.Chmod(exe, 0o755)
	_ = os.Remove(tmp)
	_ = os.Remove(old)

	// 替换二进制会让 App 包的签名失效，macOS 会提示“已损坏/无法验证”。
	// 这里清隔离属性并重新做 ad-hoc 签名（本机自签，不需要证书）。
	if bundle := macBundleRoot(exe); bundle != "" {
		_ = exec.Command("/usr/bin/xattr", "-cr", bundle).Run()
		if err := exec.Command("/usr/bin/codesign", "--force", "--deep", "--sign", "-", bundle).Run(); err != nil {
			log.Printf("macOS 重新签名失败（仍会尝试启动）：%v", err)
		}
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Start()
	os.Exit(0)
}


func macAlert(title, msg string) {
	script := fmt.Sprintf("display dialog %q with title %q buttons {\"确定\"} default button 1", msg, title)
	_ = exec.Command("/usr/bin/osascript", "-e", script).Run()
}

func fetchMacManifest() (*macManifest, error) {
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Get(macUpdateManifest)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var m macManifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

func downloadMac(url, want, dst string) error {
	c := &http.Client{Timeout: 40 * time.Minute}
	var total int64
	if req, err := http.NewRequest(http.MethodHead, url, nil); err == nil {
		if resp, err := c.Do(req); err == nil {
			total = resp.ContentLength
			resp.Body.Close()
		}
	}
	updateProgressBegin("下载更新", total)
	var finalErr error
	defer func() { updateProgressEnd(finalErr) }()

	// 支持 Range 且文件够大就走 8 路并发，速度明显快于单连接
	if size, ranges := probeDownload(c, url); size > 4<<20 && ranges {
		if perr := parallelDownload(c, url, dst, size, 8); perr == nil {
			updateProgressStage("校验文件")
			b, rerr := os.ReadFile(dst)
			if rerr != nil {
				finalErr = rerr
				return rerr
			}
			sum := sha256.Sum256(b)
			got := hex.EncodeToString(sum[:])
			if !strings.EqualFold(got, want) {
				finalErr = fmt.Errorf("sha256 不一致：got %s want %s", got, want)
				return finalErr
			}
			return nil
		}
		_ = os.Remove(dst)
		updateProgressBegin("下载更新（单连接）", total)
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
	if total <= 0 && resp.ContentLength > 0 {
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
	if want != "" && !strings.EqualFold(got, want) {
		finalErr = fmt.Errorf("sha256 不一致：got %s want %s", got, want)
		return finalErr
	}
	return nil
}



// extractMacBinary 从下载的 macOS zip 里解出 DreamBot 可执行文件。
func extractMacBinary(zipPath string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, "Contents/MacOS/DreamBot") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		dst := filepath.Join(os.TempDir(), fmt.Sprintf("dreambot-mac-bin-%d", time.Now().UnixNano()))
		out, err := os.Create(dst)
		if err != nil {
			rc.Close()
			return "", err
		}
		_, cerr := io.Copy(out, rc)
		rc.Close()
		out.Close()
		if cerr != nil {
			_ = os.Remove(dst)
			return "", cerr
		}
		return dst, nil
	}
	return "", fmt.Errorf("压缩包里没有找到 DreamBot 程序")
}

// macBundleRoot 从可执行文件路径往上找 .app 目录。
func macBundleRoot(exe string) string {
	dir := filepath.Dir(exe)
	for i := 0; i < 4; i++ {
		if strings.HasSuffix(dir, ".app") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func macConfirm(text string) bool {
	script := fmt.Sprintf(`display dialog %q buttons {"稍后", "现在更新"} default button "现在更新" with title "DreamBot 更新"`, text)
	out, err := exec.Command("osascript", "-e", script).Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "现在更新")
}

// checkPCUpdate 查询 macOS 最新版本（按 Intel/Apple 芯片选对应包）。
func checkPCUpdate(ctx context.Context) (*UpdateInfo, error) {
	m, err := fetchMacManifest()
	if err != nil {
		return nil, err
	}
	asset := m.Intel
	if runtime.GOARCH == "arm64" {
		asset = m.Arm
	}
	info := &UpdateInfo{
		Current:     appVersion,
		Latest:      m.VersionName,
		Notes:       m.Notes,
		Changes:     m.Changes,
		DownloadURL: asset.URL,
		CanApply:    true,
	}
	info.Available = m.VersionCode > macUpdateCode && asset.URL != ""
	if !info.Available {
		info.Latest = appVersion
	}
	return info, nil
}

// applyPCUpdate 下载新二进制，替换当前 .app 内的可执行文件；调用方随后退出。
func applyPCUpdate(ctx context.Context) error {
	m, err := fetchMacManifest()
	if err != nil {
		return err
	}
	asset := m.Intel
	if runtime.GOARCH == "arm64" {
		asset = m.Arm
	}
	if asset.URL == "" || asset.SHA256 == "" {
		return fmt.Errorf("更新清单里没有当前芯片的安装包")
	}
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("dreambot-mac-%d", m.VersionCode))
	if err := downloadMac(asset.URL, asset.SHA256, tmp); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := copyFile(tmp, exe); err != nil {
		_ = os.Rename(old, exe)
		return err
	}
	_ = os.Chmod(exe, 0o755)
	_ = os.Remove(tmp)
	_ = os.Remove(old)
	return nil
}
