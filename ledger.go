package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// 每组一份账本：记录累计投入、累计回款、初始投入基线（单位 wei，十进制字符串）
type statsLedger struct {
	Baseline string            `json:"baseline"`
	Invested map[string]string `json:"invested"`
	Returned map[string]string `json:"returned"`
	Lineage  map[string]string `json:"lineage"`
	Jiazi    map[string]string `json:"jiazi"`
	Rewards  map[string]string `json:"rewards"`
}

func ledgerPath(groupDir string) string { return filepath.Join(groupDir, "收益账本.json") }

func loadLedger(groupDir string) *statsLedger {
	l := &statsLedger{Baseline: "0", Invested: map[string]string{}, Returned: map[string]string{}, Lineage: map[string]string{}, Jiazi: map[string]string{}}
	body, err := os.ReadFile(ledgerPath(groupDir))
	if err == nil {
		_ = json.Unmarshal(body, l)
	}
	if l.Invested == nil {
		l.Invested = map[string]string{}
	}
	if l.Returned == nil {
		l.Returned = map[string]string{}
	}
	if l.Lineage == nil {
		l.Lineage = map[string]string{}
	}
	if l.Jiazi == nil {
		l.Jiazi = map[string]string{}
	}
	if l.Rewards == nil {
		l.Rewards = map[string]string{}
	}
	if strings.TrimSpace(l.Baseline) == "" {
		l.Baseline = "0"
	}
	return l
}

func saveLedger(groupDir string, l *statsLedger) error {
	body, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return atomicPrivateWrite(ledgerPath(groupDir), body)
}

func addLedgerAmount(m map[string]string, addr string, amount *big.Int) {
	if amount == nil || amount.Sign() <= 0 {
		return
	}
	key := strings.ToLower(addr)
	cur, _ := new(big.Int).SetString(m[key], 10)
	if cur == nil {
		cur = new(big.Int)
	}
	m[key] = cur.Add(cur, amount).String()
}

func ledgerAmount(m map[string]string, addr string) *big.Int {
	v, _ := new(big.Int).SetString(strings.ToLower(m[addr]), 10)
	if v == nil {
		return new(big.Int)
	}
	return v
}

// recordInvested 批量转入后记账
func (s *Server) recordInvested(who []string, amount *big.Int) {
	groupDir := filepath.Dir(s.ks.Path())
	l := loadLedger(groupDir)
	for _, a := range who {
		addLedgerAmount(l.Invested, a, amount)
	}
	if err := saveLedger(groupDir, l); err != nil {
		s.st.Logf("warn", "写投入账本失败：%v", err)
	}
}

// snapshotAssets 归集前记录每个号的资产（钱包+可收），用于记回款
func (s *Server) snapshotAssets(who []string) map[string]*big.Int {
	rows := s.st.Snapshot().Rows
	byAddr := map[string]*Pulse{}
	for _, r := range rows {
		if r != nil {
			byAddr[strings.ToLower(r.Who.Hex())] = r
		}
	}
	out := map[string]*big.Int{}
	for _, a := range who {
		p := byAddr[strings.ToLower(a)]
		if p == nil {
			continue
		}
		total := new(big.Int)
		if p.Wallet != nil {
			total.Add(total, p.Wallet)
		}
		if p.Ready != nil {
			total.Add(total, p.Ready)
		}
		out[strings.ToLower(a)] = total
	}
	return out
}

// recordLineage 记录归集前待领的师徒收益（归集后这部分会清零，需要累计）
func (s *Server) snapshotLineage(who []string) map[string]*big.Int {
	rows := s.st.Snapshot().Rows
	byAddr := map[string]*Pulse{}
	for _, r := range rows {
		if r != nil {
			byAddr[strings.ToLower(r.Who.Hex())] = r
		}
	}
	out := map[string]*big.Int{}
	for _, a := range who {
		p := byAddr[strings.ToLower(a)]
		if p == nil || p.Lineage == nil {
			continue
		}
		out[strings.ToLower(a)] = new(big.Int).Set(p.Lineage)
	}
	return out
}

func (s *Server) recordLineage(before map[string]*big.Int) {
	groupDir := filepath.Dir(s.ks.Path())
	l := loadLedger(groupDir)
	for a, v := range before {
		addLedgerAmount(l.Lineage, a, v)
	}
	if err := saveLedger(groupDir, l); err != nil {
		s.st.Logf("warn", "写师徒收益账本失败：%v", err)
	}
}

func (s *Server) snapshotJiazi(who []string) map[string]*big.Int {
	rows := s.st.Snapshot().Rows
	byAddr := map[string]*Pulse{}
	for _, r := range rows {
		if r != nil {
			byAddr[strings.ToLower(r.Who.Hex())] = r
		}
	}
	out := map[string]*big.Int{}
	for _, a := range who {
		p := byAddr[strings.ToLower(a)]
		if p == nil || p.Jiazi == nil {
			continue
		}
		out[strings.ToLower(a)] = new(big.Int).Set(p.Jiazi)
	}
	return out
}

func (s *Server) recordJiazi(before map[string]*big.Int) {
	groupDir := filepath.Dir(s.ks.Path())
	l := loadLedger(groupDir)
	for a, v := range before {
		addLedgerAmount(l.Jiazi, a, v)
	}
	if err := saveLedger(groupDir, l); err != nil {
		s.st.Logf("warn", "写影帝片酬账本失败：%v", err)
	}
}

// recordReturned 按归集前快照记账
func (s *Server) recordReturned(before map[string]*big.Int) {
	groupDir := filepath.Dir(s.ks.Path())
	l := loadLedger(groupDir)
	for a, v := range before {
		addLedgerAmount(l.Returned, a, v)
	}
	if err := saveLedger(groupDir, l); err != nil {
		s.st.Logf("warn", "写回款账本失败：%v", err)
	}
}

func (s *Server) handleStatsBaseline(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Amount string `json:"amount"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	amount, err := parseFundingAmount(b.Amount)
	if err != nil {
		s.fail(w, 400, fmt.Errorf("投入金额无效：%w", err))
		return
	}
	groupDir := filepath.Dir(s.ks.Path())
	l := loadLedger(groupDir)
	l.Baseline = amount.String()
	if err := saveLedger(groupDir, l); err != nil {
		s.fail(w, 400, err)
		return
	}
	root := filepath.Dir(s.groupRoot())
	_ = rebuildStatsFiles(root)
	s.st.Logf("ok", "已设置初始投入 %s", b.Amount)
	s.writeJSON(w, 200, map[string]any{"baseline": b.Amount})
}
