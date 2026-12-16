package main

import (
	"context"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
)

// TestSponsorRevokeLive 由另一个主号（payer）代付 gas，撤销 target 主号的 EIP-7702 委托，
// 然后从 payer 转一笔 POL 给 target（趁 target 未委托才能收原生 POL）。
//
// 仅在设置 DREAM_LIVE_SPONSOR=1 时运行，用于解锁"已委托但 POL 烧光"的主号。
func TestSponsorRevokeLive(t *testing.T) {
	if os.Getenv("DREAM_LIVE_SPONSOR") != "1" {
		t.Skip("未设置 DREAM_LIVE_SPONSOR=1")
	}
	targetKeys := os.Getenv("DREAM_SPONSOR_TARGET_KEYS")
	payerKeys := os.Getenv("DREAM_SPONSOR_PAYER_KEYS")
	pw := os.Getenv("DREAM_SPONSOR_PW")
	implHex := os.Getenv("DREAM_SPONSOR_IMPL")
	polAmount := os.Getenv("DREAM_SPONSOR_POL")
	impl := common.HexToAddress(implHex)
	if targetKeys == "" || payerKeys == "" || pw == "" || implHex == "" {
		t.Fatal("缺少 DREAM_SPONSOR_* 环境变量")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	targetKS := NewKeystore(targetKeys, time.Hour)
	if err := targetKS.Unlock(pw); err != nil {
		t.Fatalf("解锁 target 密钥失败: %v", err)
	}
	payerKS := NewKeystore(payerKeys, time.Hour)
	if err := payerKS.Unlock(pw); err != nil {
		t.Fatalf("解锁 payer 密钥失败: %v", err)
	}
	target := targetKS.Master()
	payer := payerKS.Master()
	if target == nil || payer == nil {
		t.Fatal("没有主号")
	}
	t.Logf("target 主号=%s  payer 主号=%s", target.Address.Hex(), payer.Address.Hex())

	chain := NewChain(delegationRPCs, 137)
	chain.RefreshGasPrice(ctx)
	gp := chain.GasPrice()
	t.Logf("gasPrice = %.0f gwei", float64(gp.Int64())/1e9)

	// 1) 查 target 当前委托状态与 nonce
	plan, err := chain.PlanRevocation(ctx, target, []*Seat{target}, impl, nil)
	if err != nil {
		t.Fatalf("PlanRevocation: %v", err)
	}
	if len(plan.Accounts) != 1 {
		t.Fatalf("计划账号数=%d", len(plan.Accounts))
	}
	acc := plan.Accounts[0]
	t.Logf("target nonce=%d 已无委托=%v gasLimit=%d", acc.Nonce, acc.Already, plan.GasLimit)
	if acc.Already {
		t.Logf("target 本来就未委托，跳过撤销，直接转 POL")
	} else {
		// 2) 用 target 的 key 签撤销授权（地址 0 表示取消），由 payer 发交易付 gas
		auth, err := target.signAuthorization(types.SetCodeAuthorization{
			ChainID: *uint256.NewInt(137),
			Address: common.Address{},
			Nonce:   acc.Nonce,
		})
		if err != nil {
			t.Fatalf("签授权失败: %v", err)
		}
		txNonce, err := chain.PendingNonce(ctx, payer.Address)
		if err != nil {
			t.Fatalf("取 payer nonce: %v", err)
		}
		fee, _ := uint256.FromBig(gp)
		tx := types.NewTx(&types.SetCodeTx{
			ChainID:   uint256.NewInt(137),
			Nonce:     txNonce,
			GasTipCap: fee,
			GasFeeCap: fee,
			Gas:       plan.GasLimit,
			To:        common.Address{},
			AuthList:  []types.SetCodeAuthorization{auth},
		})
		signed, err := payer.signTx(tx, types.NewPragueSigner(big.NewInt(137)))
		if err != nil {
			t.Fatalf("签交易失败: %v", err)
		}
		if err := chain.Send(ctx, signed); err != nil {
			t.Fatalf("发送撤委托交易失败: %v", err)
		}
		t.Logf("撤委托交易已发: %s", signed.Hash().Hex())
		rec, err := chain.WaitReceipt(ctx, signed.Hash())
		if err != nil {
			t.Fatalf("等回执失败: %v", err)
		}
		t.Logf("回执 status=%d gasUsed=%d", rec.Status, rec.GasUsed)
		time.Sleep(2 * time.Second)
		code, err := chain.CodeAt(ctx, target.Address)
		if err != nil {
			t.Fatalf("读 target code: %v", err)
		}
		if len(code) != 0 {
			t.Fatalf("撤委托后 target 仍有代码: %x", code)
		}
		t.Logf("target 已无委托代码 ✅")
	}

	// 3) 从 payer 转 POL 给 target（未委托状态可以收）
	if polAmount != "" {
		amt, ok := new(big.Int).SetString(polAmount, 10)
		if !ok {
			t.Fatalf("POL 数量无效: %s", polAmount)
		}
		amt.Mul(amt, big.NewInt(1e18))
		tx, err := chain.SendValue(ctx, payer, target.Address, amt)
		if err != nil {
			t.Fatalf("转 POL 失败: %v", err)
		}
		t.Logf("转 POL 交易: %s status=%d", tx.TxHash.Hex(), tx.Status)
		if tx.Status != 1 {
			t.Fatalf("转 POL 被回滚")
		}
	}
}
