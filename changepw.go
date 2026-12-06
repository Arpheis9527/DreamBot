package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"
)

// runChangePassword 备份每个组的密钥文件，并用新口令重新加密。
func runChangePassword(root string) error {
	oldPw := os.Getenv("DREAMBOT_OLD_PW")
	if oldPw == "" {
		pw, err := promptPassword("当前密码：")
		if err != nil {
			return err
		}
		oldPw = pw
	}
	newPw := os.Getenv("DREAMBOT_NEW_PW")
	if newPw == "" {
		p1, err := promptPassword("新密码（至少 8 位）：")
		if err != nil {
			return err
		}
		p2, err := promptPassword("再输一次新密码：")
		if err != nil {
			return err
		}
		if p1 != p2 {
			return fmt.Errorf("两次输入的新密码不一致")
		}
		newPw = p1
	}
	if len([]rune(newPw)) < 8 {
		return fmt.Errorf("新密码至少 8 位")
	}
	if newPw == oldPw {
		return fmt.Errorf("新密码和旧密码一样")
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("读数据目录失败：%w", err)
	}
	changed, skipped := 0, 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		vaultPath := filepath.Join(dir, "keys.json")
		if _, err := os.Stat(vaultPath); err != nil {
			continue
		}
		fmt.Printf("\n[%s]\n", e.Name())
		ks := NewKeystore(vaultPath, 0)
		if err := ks.Load(); err != nil {
			fmt.Println("  跳过：读密钥文件失败：", err)
			skipped++
			continue
		}
		plain, err := decrypt(ks.vault, oldPw)
		if err != nil {
			fmt.Println("  跳过：当前密码不对或文件损坏")
			skipped++
			continue
		}
		var sec vaultSecret
		uerr := json.Unmarshal(plain, &sec)
		wipe(plain)
		if uerr != nil {
			fmt.Println("  跳过：密钥内容损坏")
			skipped++
			continue
		}

		// 1) 先备份原始文件
		stamp := time.Now().Format("20060102-150405")
		backupDir := filepath.Join(dir, "备份-"+stamp)
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			return fmt.Errorf("建备份目录失败：%w", err)
		}
		if err := protectDirectory(backupDir, true); err != nil {
			return fmt.Errorf("备份目录权限失败：%w", err)
		}
		for _, suffix := range []string{"", ".settings.json"} {
			body, rerr := os.ReadFile(vaultPath + suffix)
			if rerr != nil {
				continue
			}
			if werr := atomicPrivateWrite(filepath.Join(backupDir, filepath.Base(vaultPath)+suffix), body); werr != nil {
				return fmt.Errorf("写备份失败：%w", werr)
			}
		}
		fmt.Println("  已备份到：", backupDir)

		// 2) 用新口令重新加密
		if err := ks.persist(&sec, newPw); err != nil {
			return fmt.Errorf("重新加密失败：%w", err)
		}
		// 3) 立刻用新口令验证
		check := NewKeystore(vaultPath, 0)
		if err := check.Load(); err != nil {
			return fmt.Errorf("写入后读回失败：%w", err)
		}
		if err := check.Unlock(newPw); err != nil {
			return fmt.Errorf("新密码验证失败：%w", err)
		}
		fmt.Printf("  已换密码，账号数：%d\n", len(check.Seats()))

		// 4) 服务器模式：同步更新 .secret 口令文件
		secretPath := filepath.Join(dir, ".secret")
		if body, rerr := os.ReadFile(secretPath); rerr == nil {
			if strings.TrimSpace(string(body)) == oldPw {
				if werr := atomicPrivateWrite(secretPath, []byte(newPw)); werr == nil {
					fmt.Println("  已更新解锁口令文件 .secret")
				}
			}
		}
		changed++
	}
	fmt.Printf("\n完成：%d 个组已换密码，%d 个组跳过\n", changed, skipped)
	if changed == 0 {
		return fmt.Errorf("没有任何组被修改")
	}
	return nil
}

func promptPassword(label string) (string, error) {
	fmt.Print(label)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func pause() {
	fmt.Print("\n按回车退出…")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
