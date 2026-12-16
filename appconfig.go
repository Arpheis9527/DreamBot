package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const defaultGroupName = "默认"

// dataRoot 返回数据根目录：优先 exe 同级的 data，不可写时退回用户配置目录。
func dataRoot() string {
	if dir := filepath.Join(programDir(), "data"); ensureDir(dir) == nil {
		return dir
	}
	if dir := userConfigRoot(); dir != "" && ensureDir(dir) == nil {
		return dir
	}
	return filepath.Join(programDir(), "data")
}

func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s 不是目录", dir)
	}
	return nil
}

// userConfigRoot 是旧版的用户目录位置，仅作为 data 不可写时的兜底和迁移来源。
func userConfigRoot() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if d := strings.TrimSpace(os.Getenv("APPDATA")); d != "" {
			return filepath.Join(d, "DreamBot")
		}
		if home != "" {
			return filepath.Join(home, "AppData", "Roaming", "DreamBot")
		}
	case "darwin":
		if home != "" {
			return filepath.Join(home, "Library", "Application Support", "DreamBot")
		}
	default:
		if d := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); d != "" {
			return filepath.Join(d, "DreamBot")
		}
		if home != "" {
			return filepath.Join(home, ".config", "DreamBot")
		}
	}
	return ""
}

// programDir 返回程序真正所在的目录（go run 时退回当前目录）。
func programDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	exe, err := os.Executable()
	if err != nil {
		return cwd
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return systemRoot(exe, cwd)
}

func sanitizeGroup(name string) string {
	name = strings.TrimSpace(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f { // 控制字符（含 Tab/换行/NUL）一律换成下划线
			return '_'
		}
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		return defaultGroupName
	}
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	return name
}

// groupVaultPath 是某个账号组下密钥文件的路径。
func groupVaultPath(root, group string) string {
	return filepath.Join(root, sanitizeGroup(group), "keys.json")
}

// listGroups 列出 data 下所有已经导入过账号的组（含 keys.json 的目录）。
func listGroups(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), "keys.json")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i] == defaultGroupName {
			return true
		}
		if out[j] == defaultGroupName {
			return false
		}
		return out[i] < out[j]
	})
	return out
}

// firstGroup 返回启动时默认进入的组：优先"默认"，否则排序后的第一个。
func firstGroup(root string) string {
	if groups := listGroups(root); len(groups) > 0 {
		return groups[0]
	}
	return defaultGroupName
}

// lastGroupFile 记录上次使用的账号组，下次启动优先进入它。
const lastGroupFile = ".last-group"

func lastGroupPath(root string) string { return filepath.Join(root, lastGroupFile) }

// rememberGroup 记住上次使用的账号组（切换组成功后调用）。
func rememberGroup(root, name string) {
	name = sanitizeGroup(name)
	if root == "" || name == "" {
		return
	}
	_ = os.WriteFile(lastGroupPath(root), []byte(name+"\n"), 0o600)
}

// startupGroup 启动时默认进入的组：
//  1. 上次用过的组（如果还在）
//  2. 第一个已经设了主号并且连过合约的组（跳过一野这种没配置的组，别一开界面就"未连接合约"）
//  3. 退回排序后的第一个
func startupGroup(root string) string {
	groups := listGroups(root)
	if len(groups) == 0 {
		return defaultGroupName
	}
	if b, err := os.ReadFile(lastGroupPath(root)); err == nil {
		last := sanitizeGroup(strings.TrimSpace(string(b)))
		for _, g := range groups {
			if g == last {
				return g
			}
		}
	}
	for _, g := range groups {
		raw, err := os.ReadFile(filepath.Join(root, g, "keys.json.settings.json"))
		if err != nil {
			continue
		}
		var st Settings
		if json.Unmarshal(raw, &st) != nil {
			continue
		}
		if strings.TrimSpace(st.Master) != "" && strings.TrimSpace(st.Contract) != "" {
			return g
		}
	}
	return groups[0]
}

// defaultKeyfile 返回启动时使用的密钥路径。
func defaultKeyfile() string {
	root := dataRoot()
	return groupVaultPath(root, startupGroup(root))
}

// webviewDataDir 给 WebView2 的缓存单独开目录，跟组放在一起。
func webviewDataDir(vault string) string {
	return filepath.Join(filepath.Dir(vault), "webview2")
}

// autoLoginPath 是"记住密码"文件的位置，和密钥同目录。
func autoLoginPath(vault string) string {
	return filepath.Join(filepath.Dir(vault), ".autologin")
}

// migrateLegacy 把旧位置（程序目录 .data / %APPDATA%\DreamBot）里已有的账号
// 复制到新的 data\默认 下。只复制、不删除。
func migrateLegacy(root string) error {
	target := groupVaultPath(root, defaultGroupName)
	if _, err := os.Stat(target); err == nil {
		return nil
	}
	candidates := []string{
		filepath.Join(programDir(), ".data", "keys.json"),
	}
	if u := userConfigRoot(); u != "" {
		candidates = append(candidates,
			filepath.Join(u, "default", "keys.json"),
			filepath.Join(u, sanitizeGroup(filepath.Base(programDir())), "keys.json"),
		)
	}
	var src string
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			src = c
			break
		}
	}
	if src == "" {
		return nil
	}
	if err := privateParent(target); err != nil {
		return err
	}
	moved := 0
	for _, suffix := range []string{"", ".settings.json", ".pending.json"} {
		b, err := os.ReadFile(src + suffix)
		if err != nil {
			continue
		}
		if err := atomicPrivateWrite(target+suffix, b); err != nil {
			return err
		}
		moved++
	}
	if moved > 0 {
		fmt.Printf("  已把旧账号迁移到 %s（原文件保留）\n", filepath.Dir(target))
	}
	return nil
}
