package main

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strings"

	"github.com/ethereum/go-ethereum/common"
)

func parseFundingAmount(input string) (*big.Int, error) {
	s := strings.TrimSpace(input)
	bad := fmt.Errorf("转入数量须为正数，最多 18 位小数")
	if len(s) == 0 || len(s) > 80 {
		return nil, bad
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 || parts[0] == "" {
		return nil, bad
	}
	frac := ""
	if len(parts) == 2 {
		frac = parts[1]
		if len(frac) == 0 || len(frac) > 18 {
			return nil, bad
		}
	}
	for _, c := range parts[0] + frac {
		if c < '0' || c > '9' {
			return nil, bad
		}
	}
	n, ok := new(big.Int).SetString(parts[0]+frac+strings.Repeat("0", 18-len(frac)), 10)
	if !ok || n.Sign() <= 0 || n.BitLen() > 256 {
		return nil, bad
	}
	return n, nil
}

func (s *Server) handleFund(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Who        []string `json:"who"`
		AmountEach string   `json:"amountEach"`
		Password   string   `json:"password"`
	}
	if err := s.body(r, &req); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(req.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	amount, err := parseFundingAmount(req.AmountEach)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(req.Who) == 0 || len(req.Who) > 500 {
		s.fail(w, 400, fmt.Errorf("请选择 1–500 个钱包"))
		return
	}
	var who []common.Address
	seen := map[common.Address]bool{}
	for _, value := range req.Who {
		a, err := parseAddr(value)
		if err != nil || a == (common.Address{}) {
			s.fail(w, 400, fmt.Errorf("充值地址无效"))
			return
		}
		if !seen[a] {
			who = append(who, a)
			seen[a] = true
		}
	}
	if err := s.busy("批量转入 DLGNS", func(ctx context.Context) error {
		return s.run.Fund(ctx, who, amount)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.recordInvested(req.Who, amount)
	s.ok(w)
}

func (r *Runner) Fund(ctx context.Context, who []common.Address, amount *big.Int) error {
	if err := r.ks.requireLocalAccounts(who); err != nil {
		return err
	}
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	var members []common.Address
	seen := map[common.Address]bool{}
	for _, a := range who {
		if a != master.Address && !seen[a] {
			members = append(members, a)
			seen[a] = true
		}
	}
	if len(members) == 0 || len(members) > 500 || amount == nil || amount.Sign() <= 0 || amount.BitLen() > 256 {
		return fmt.Errorf("请选择队员并填写有效转入数量；主号不向自己转账")
	}
	total := new(big.Int).Mul(amount, big.NewInt(int64(len(members))))
	if total.BitLen() > 256 {
		return fmt.Errorf("转入总数量过大")
	}
	r.st.Logf("", "向 %d 个队员各转入 %s DLGNS，合计 %s", len(members), fmtUnits(amount), fmtUnits(total))
	rec, err := sq.send(ctx, master, 0, "fundSome", members, amount)
	if err != nil {
		return err
	}
	r.st.Logf("ok", "批量转入完成：%d 个队员，共 %s DLGNS（交易 %s）", len(members), fmtUnits(total), rec.TxHash.Hex())
	return nil
}

// FundGas 一键分配 gas：主号把 GAS_TOKEN 平均发给选中队员（走合约 fundGasSome）。
func (r *Runner) FundGas(ctx context.Context, who []common.Address, amount *big.Int) error {
	if err := r.ks.requireLocalAccounts(who); err != nil {
		return err
	}
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	var members []common.Address
	seen := map[common.Address]bool{}
	for _, a := range who {
		if a != master.Address && !seen[a] {
			members = append(members, a)
			seen[a] = true
		}
	}
	if len(members) == 0 || len(members) > 500 || amount == nil || amount.Sign() <= 0 || amount.BitLen() > 256 {
		return fmt.Errorf("请选择队员并填写有效的 gas 分配数量；主号不给自己分配")
	}
	total := new(big.Int).Mul(amount, big.NewInt(int64(len(members))))
	if total.BitLen() > 256 {
		return fmt.Errorf("分配总数量过大")
	}
	r.st.Logf("", "向 %d 个队员各分配 %s gas，合计 %s", len(members), fmtUnits(amount), fmtUnits(total))
	rec, err := sq.send(ctx, master, 0, "fundGasSome", members, amount)
	if err != nil {
		return err
	}
	r.st.Logf("ok", "gas 分配完成：%d 个队员，共 %s（交易 %s）", len(members), fmtUnits(total), rec.TxHash.Hex())
	return nil
}

func (s *Server) handleFundGas(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Who        []string `json:"who"`
		AmountEach string   `json:"amountEach"`
		Password   string   `json:"password"`
	}
	if err := s.body(r, &req); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(req.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	amount, err := parseFundingAmount(req.AmountEach)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(req.Who) == 0 || len(req.Who) > 500 {
		s.fail(w, 400, fmt.Errorf("请选择 1-500 个钱包"))
		return
	}
	var who []common.Address
	seen := map[common.Address]bool{}
	for _, value := range req.Who {
		a, err := parseAddr(value)
		if err != nil || a == (common.Address{}) {
			s.fail(w, 400, fmt.Errorf("分配地址无效"))
			return
		}
		if !seen[a] {
			who = append(who, a)
			seen[a] = true
		}
	}
	if err := s.busy("批量分配 gas", func(ctx context.Context) error {
		return s.run.FundGas(ctx, who, amount)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}
