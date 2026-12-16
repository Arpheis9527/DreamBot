package main

import (
	"context"
	"fmt"
	"math/big"
	"net/http"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

var erc20TransferSelector = crypto.Keccak256([]byte("transfer(address,uint256)"))[:4]

// SendToken 从主号转出 fLGNS 到指定地址。
// 一键全组里用来"资金互助"：某个组主号不够下一场的本金时，从别的组主号调过来。
func (r *Runner) SendToken(ctx context.Context, to common.Address, amount *big.Int) error {
	if amount == nil || amount.Sign() <= 0 {
		return fmt.Errorf("转入数量无效")
	}
	if r.ks.Locked() {
		return fmt.Errorf("请先解锁密钥文件")
	}
	master := r.ks.Master()
	if master == nil {
		return fmt.Errorf("还没有主号")
	}
	cfg := r.Config()
	if cfg == nil {
		return fmt.Errorf("还没连接合约")
	}
	if to == (common.Address{}) || to == master.Address {
		return fmt.Errorf("收币地址无效")
	}
	bal, err := r.chain.tokenBalance(ctx, cfg.Token, master.Address)
	if err != nil {
		return fmt.Errorf("读主号余额失败：%w", err)
	}
	if bal.Cmp(amount) < 0 {
		return fmt.Errorf("主号余额不足：%s < %s", fmtUnits(bal), fmtUnits(amount))
	}
	data := append([]byte{}, erc20TransferSelector...)
	data = append(data, common.LeftPadBytes(to.Bytes(), 32)...)
	data = append(data, common.LeftPadBytes(amount.Bytes(), 32)...)
		// 目标主号可能带 EIP-7702 委托代码，代币转账回调会多烧 gas；80k 会被回滚，给足 250k
	rec, err := r.chain.SendCall(ctx, master, cfg.Token, data, 250_000)
	if err != nil {
		return err
	}
	if rec.Status != 1 {
		return fmt.Errorf("转账被链上回滚（%s）", rec.TxHash.Hex())
	}
	r.st.Logf("ok", "已转出 %s fLGNS → %s（%s）", fmtUnits(amount), short(to), rec.TxHash.Hex())
	return nil
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	var b struct {
		To       string `json:"to"`
		Amount   string `json:"amount"`
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	to, err := parseAddr(b.To)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	amount, err := parseFundingAmount(b.Amount)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("转账", func(ctx context.Context) error {
		return s.run.SendToken(ctx, to, amount)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

// SendValue 从主号转出原生 POL（给别组主号补 gas 用）。
func (r *Runner) SendValue(ctx context.Context, to common.Address, amount *big.Int) error {
	if amount == nil || amount.Sign() <= 0 {
		return fmt.Errorf("转入数量无效")
	}
	if r.ks.Locked() {
		return fmt.Errorf("请先解锁密钥文件")
	}
	master := r.ks.Master()
	if master == nil {
		return fmt.Errorf("还没有主号")
	}
	if to == (common.Address{}) || to == master.Address {
		return fmt.Errorf("收币地址无效")
	}
	bal, err := r.chain.nativeBalance(ctx, master.Address)
	if err != nil {
		return fmt.Errorf("读主号 POL 余额失败：%w", err)
	}
	if bal.Cmp(amount) < 0 {
		return fmt.Errorf("主号 POL 不足：%s < %s", fmtUnits(bal), fmtUnits(amount))
	}
	rec, err := r.chain.SendValue(ctx, master, to, amount)
	if err != nil {
		return err
	}
	if rec.Status != 1 {
		return fmt.Errorf("转 POL 被链上回滚（%s）", rec.TxHash.Hex())
	}
	r.st.Logf("ok", "已转出 %s POL → %s（%s）", fmtUnits(amount), short(to), rec.TxHash.Hex())
	return nil
}

func (s *Server) handleSendValue(w http.ResponseWriter, r *http.Request) {
	var b struct {
		To       string `json:"to"`
		Amount   string `json:"amount"`
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	to, err := parseAddr(b.To)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	amount, err := parseFundingAmount(b.Amount)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("转 POL", func(ctx context.Context) error {
		return s.run.SendValue(ctx, to, amount)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}
