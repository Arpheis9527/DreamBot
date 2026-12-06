package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runReencrypt 对拖进来的一个或多个密钥文件/组目录：用新密码生成**新文件**，源文件保持不动。
func runReencrypt(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("把 keys.json 或账号组文件夹拖到脚本上")
	}
	oldPw := os.Getenv("DREAMBOT_OLD_PW")
	if oldPw == "" {
		pw, err := promptPassword("这些文件的当前密码：")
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

	var files []string
	for _, a := range args {
		a = strings.TrimSpace(strings.Trim(a, `"`))
		if a == "" {
			continue
		}
		st, err := os.Stat(a)
		if err != nil {
			fmt.Println("跳过（找不到）：", a)
			continue
		}
		if st.IsDir() {
			p := filepath.Join(a, "keys.json")
			if _, err := os.Stat(p); err == nil {
				files = append(files, p)
			} else {
				fmt.Println("跳过（目录里没有 keys.json）：", a)
			}
			continue
		}
		files = append(files, a)
	}
	if len(files) == 0 {
		return fmt.Errorf("没有可处理的密钥文件")
	}

	ok, skipped := 0, 0
	var outputs []string
	for _, src := range files {
		fmt.Printf("\n[%s]\n", filepath.Base(filepath.Dir(src))+"/"+filepath.Base(src))
		// 只读源文件，不校验源目录 ACL（文件可能是用户从别处拷来的）
		body, rerr := os.ReadFile(src)
		if rerr != nil {
			fmt.Println("  跳过：读文件失败：", rerr)
			skipped++
			continue
		}
		var vault Vault
		if uerr := json.Unmarshal(body, &vault); uerr != nil {
			fmt.Println("  跳过：不是 DreamBot 密钥文件")
			skipped++
			continue
		}
		plain, err := decrypt(&vault, oldPw)
		if err != nil {
			fmt.Println("  跳过：当前密码不对或文件损坏")
			skipped++
			continue
		}
		var sec vaultSecret
		uerr := json.Unmarshal(plain, &sec)
		wipe(plain)
		if uerr != nil {
			fmt.Println("  跳过：内容损坏")
			skipped++
			continue
		}

		dir := filepath.Dir(src)
		base := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
		stamp := time.Now().Format("20060102-150405")
		// 输出到单独的私有目录，避免源目录权限不满足
		outDir := filepath.Join(dir, "改密输出-"+stamp)
		if err := os.MkdirAll(outDir, 0o700); err != nil {
			return fmt.Errorf("建输出目录失败：%w", err)
		}
		if err := protectDirectory(outDir, true); err != nil {
			return fmt.Errorf("输出目录权限失败：%w", err)
		}
		out := filepath.Join(outDir, base+"-新密码.json")
		for i := 2; ; i++ {
			if _, err := os.Stat(out); os.IsNotExist(err) {
				break
			}
			out = filepath.Join(outDir, fmt.Sprintf("%s-新密码-%d.json", base, i))
		}
		newKs := NewKeystore(out, 0)
		if err := newKs.persist(&sec, newPw); err != nil {
			return fmt.Errorf("写新文件失败：%w", err)
		}
		check := NewKeystore(out, 0)
		if err := check.Load(); err != nil {
			return fmt.Errorf("新文件读回失败：%w", err)
		}
		if err := check.Unlock(newPw); err != nil {
			return fmt.Errorf("新密码验证失败：%w", err)
		}
		// settings 一起复制一份，方便直接当新组使用
		if body, rerr := os.ReadFile(src + ".settings.json"); rerr == nil {
			_ = atomicPrivateWrite(out+".settings.json", body)
		}
		fmt.Printf("  已生成：%s（账号数 %d，源文件未改动）\n", out, len(check.Seats()))
		outputs = append(outputs, out)
		ok++
	}
	fmt.Printf("\n完成：生成 %d 个新文件，跳过 %d 个\n", ok, skipped)
	for _, o := range outputs {
		fmt.Println("  ", o)
	}
	if ok == 0 {
		return fmt.Errorf("没有生成新文件")
	}
	return nil
}
