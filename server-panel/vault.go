package main

// 独立校验 DreamBot 密钥库（keys.json）的口令：支持当前 v3（keystore V3 / scrypt）
// 与旧版 v1/v2（argon2id + AES-256-GCM）。只做解密校验，不保存任何密码。

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	gethkeystore "github.com/ethereum/go-ethereum/accounts/keystore"
	"golang.org/x/crypto/argon2"
)

const currentVaultVersion = 3
const vaultFormat = "fun-game-bot-keystore"
const maxVaultBytes = 16 << 20

const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
)

type VaultMeta struct {
	Index   int    `json:"index"`
	Kind    string `json:"kind"`
	Source  string `json:"source"`
	Label   string `json:"label"`
	Address string `json:"address"`
}

type Vault struct {
	Format  string                   `json:"format,omitempty"`
	Crypto  *gethkeystore.CryptoJSON `json:"crypto,omitempty"`
	Version int                      `json:"version"`
	Salt    []byte                   `json:"salt,omitempty"`
	Nonce   []byte                   `json:"nonce,omitempty"`
	Cipher  []byte                   `json:"cipher,omitempty"`
	Public  []VaultMeta              `json:"public"`
}

type keystorePayload struct {
	Format  string      `json:"format"`
	Version int         `json:"version"`
	Public  []VaultMeta `json:"public"`
	Data    []byte      `json:"data"`
}

// encryptKeystoreV3 仅用于测试生成密钥库夹具（面板自身不写入任何密钥文件）。
func encryptKeystoreV3(plain []byte, password string, public []VaultMeta) (*Vault, error) {
	if len(password) < 8 {
		return nil, fmt.Errorf("密码至少 8 位")
	}
	payload, err := json.Marshal(keystorePayload{vaultFormat, currentVaultVersion, public, plain})
	if err != nil {
		return nil, err
	}
	defer wipe(payload)
	pw := []byte(password)
	defer wipe(pw)
	c, err := gethkeystore.EncryptDataV3(payload, pw, gethkeystore.StandardScryptN, gethkeystore.StandardScryptP)
	if err != nil {
		return nil, err
	}
	return &Vault{Format: vaultFormat, Version: currentVaultVersion, Crypto: &c, Public: public}, nil
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func deriveKey(password string, salt []byte) []byte {
	pw := []byte(password)
	defer wipe(pw)
	return argon2.IDKey(pw, salt, argonTime, argonMemory, argonThreads, argonKeyLen)
}

func exactKDFInt(value any, want int) bool {
	switch n := value.(type) {
	case int:
		return n == want
	case float64:
		return n == float64(want)
	default:
		return false
	}
}

func validHex(s string, size int) bool {
	if len(s) != size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func validateKeystoreV3(v *Vault) error {
	bad := fmt.Errorf("keystore 加密格式或参数损坏")
	if v.Format != vaultFormat || v.Crypto == nil || len(v.Salt) != 0 || len(v.Nonce) != 0 || len(v.Cipher) != 0 {
		return bad
	}
	c := v.Crypto
	if c.Cipher != "aes-128-ctr" || c.KDF != "scrypt" || !validHex(c.CipherParams.IV, 16) || !validHex(c.MAC, 32) {
		return bad
	}
	if len(c.KDFParams) != 5 || !exactKDFInt(c.KDFParams["n"], gethkeystore.StandardScryptN) ||
		!exactKDFInt(c.KDFParams["r"], 8) || !exactKDFInt(c.KDFParams["p"], gethkeystore.StandardScryptP) ||
		!exactKDFInt(c.KDFParams["dklen"], 32) {
		return bad
	}
	salt, ok := c.KDFParams["salt"].(string)
	if !ok || !validHex(salt, 32) || len(c.CipherText) < 2 || len(c.CipherText) > maxVaultBytes || len(c.CipherText)%2 != 0 {
		return bad
	}
	if _, err := hex.DecodeString(c.CipherText); err != nil {
		return bad
	}
	return nil
}

func decryptKeystoreV3(v *Vault, password string) ([]byte, error) {
	bad := fmt.Errorf("密码不对，或者文件被改动过")
	plain, err := gethkeystore.DecryptDataV3(*v.Crypto, password)
	if err != nil {
		return nil, bad
	}
	defer wipe(plain)
	var payload keystorePayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		wipe(payload.Data)
		return nil, bad
	}
	outer, _ := json.Marshal(v.Public)
	inner, _ := json.Marshal(payload.Public)
	if payload.Format != vaultFormat || payload.Version != currentVaultVersion || !bytes.Equal(outer, inner) || payload.Data == nil {
		wipe(payload.Data)
		return nil, bad
	}
	return payload.Data, nil
}

func (v *Vault) aad() []byte {
	if v.Version == 1 {
		return nil
	}
	b, _ := json.Marshal(struct {
		Version int         `json:"version"`
		Public  []VaultMeta `json:"public"`
	}{v.Version, v.Public})
	return b
}

func validateVault(v *Vault) error {
	if v == nil || (v.Version != 1 && v.Version != 2 && v.Version != currentVaultVersion) {
		return fmt.Errorf("不支持的密钥文件版本")
	}
	if v.Version == currentVaultVersion {
		if err := validateKeystoreV3(v); err != nil {
			return err
		}
	} else if v.Format != "" || v.Crypto != nil || len(v.Salt) != 16 || len(v.Nonce) != 12 || len(v.Cipher) < 16 || len(v.Cipher) > maxVaultBytes {
		return fmt.Errorf("密钥文件加密参数损坏")
	}
	return nil
}

func decryptVault(v *Vault, password string) ([]byte, error) {
	if err := validateVault(v); err != nil {
		return nil, err
	}
	if v.Version == currentVaultVersion {
		return decryptKeystoreV3(v, password)
	}
	key := deriveKey(password, v.Salt)
	defer wipe(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, v.Nonce, v.Cipher, v.aad())
	if err != nil {
		return nil, fmt.Errorf("密码不对，或者文件被改动过")
	}
	return plain, nil
}

// panelVerifyVaultPassword 校验解锁密码能否解开 keys.json。
func panelVerifyVaultPassword(keysPath, password string) error {
	raw, err := os.ReadFile(keysPath)
	if err != nil {
		return fmt.Errorf("读取密钥文件失败：%w", err)
	}
	var v Vault
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("密钥文件格式不对")
	}
	plain, err := decryptVault(&v, password)
	if err != nil {
		return err
	}
	wipe(plain)
	return nil
}
