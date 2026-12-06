// 生成测试用私钥（仅本地 fork 使用，不碰真实账户）。
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/ethereum/go-ethereum/crypto"
)

type account struct {
	Role    string `json:"role"`
	Address string `json:"address"`
	PrivKey string `json:"privkey"`
}

func main() {
	n := flag.Int("n", 24, "账号数量（1 主号 + n-1 子号）")
	out := flag.String("out", "testnet-keys.json", "输出文件")
	flag.Parse()

	var list []account
	for i := 0; i < *n; i++ {
		key, err := crypto.GenerateKey()
		if err != nil {
			panic(err)
		}
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			panic(err)
		}
		_ = buf
		role := "member"
		if i == 0 {
			role = "master"
		}
		list = append(list, account{
			Role:    role,
			Address: crypto.PubkeyToAddress(key.PublicKey).Hex(),
			PrivKey: "0x" + hex.EncodeToString(crypto.FromECDSA(key)),
		})
	}

	f, err := os.Create(*out)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{
		"password": "testpass123",
		"accounts": list,
	}); err != nil {
		panic(err)
	}
	fmt.Printf("wrote %d accounts to %s\n", len(list), *out)
}
