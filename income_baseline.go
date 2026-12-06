package main

import (
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// 每日收益基线：当天第一次开跑前的 settled/lineage/jiazi，
// 用来计算「今天新增的彩头/师徒/影帝片酬」，避免把往天未领的收益算进今天。
type incomeBaseAccount struct {
	Settled string `json:"settled"`
	Lineage string `json:"lineage"`
	Jiazi   string `json:"jiazi"`
}
type incomeBaseFile struct {
	Date     string                       `json:"date"`
	Accounts map[string]incomeBaseAccount `json:"accounts"`
}
type incomeBase struct {
	Settled, Lineage, Jiazi *big.Int
}

func incomeBasePath(groupDir string) string { return filepath.Join(groupDir, "收益基线.json") }

func loadIncomeBase(groupDir, day string) map[common.Address]*incomeBase {
	b, err := os.ReadFile(incomeBasePath(groupDir))
	if err != nil {
		return nil
	}
	var f incomeBaseFile
	if json.Unmarshal(b, &f) != nil || f.Date != day {
		return nil
	}
	out := map[common.Address]*incomeBase{}
	for k, v := range f.Accounts {
		s, ok1 := new(big.Int).SetString(v.Settled, 10)
		l, ok2 := new(big.Int).SetString(v.Lineage, 10)
		j, ok3 := new(big.Int).SetString(v.Jiazi, 10)
		if !ok1 || !ok2 || !ok3 {
			continue
		}
		out[common.HexToAddress(k)] = &incomeBase{Settled: s, Lineage: l, Jiazi: j}
	}
	return out
}

func saveIncomeBase(groupDir, day string, rows []*Pulse) error {
	f := incomeBaseFile{Date: day, Accounts: map[string]incomeBaseAccount{}}
	for _, r := range rows {
		if r == nil {
			continue
		}
		f.Accounts[common.HexToAddress(r.Who.Hex()).Hex()] = incomeBaseAccount{
			Settled: bigStr(r.Settled),
			Lineage: bigStr(r.Lineage),
			Jiazi:   bigStr(r.Jiazi),
		}
	}
	b, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(incomeBasePath(groupDir), b, 0o600)
}

func bigStr(v *big.Int) string {
	if v == nil {
		return "0"
	}
	return v.String()
}

func deltaPositive(cur, base *big.Int) *big.Int {
	out := new(big.Int)
	if cur != nil {
		out.Set(cur)
	}
	if base != nil {
		out.Sub(out, base)
	}
	if out.Sign() < 0 {
		out.SetInt64(0)
	}
	return out
}

func todayCST() string { return time.Now().In(cstZone).Format("2006-01-02") }

var cstZone = time.FixedZone("CST", 8*3600)
