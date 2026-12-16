package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// TestDelegateLive 在本机网络下给某个主号重新做 EIP-7702 委托。
// 仅在 DREAM_LIVE_DELEGATE=1 时运行。
func TestDelegateLive(t *testing.T) {
	if os.Getenv("DREAM_LIVE_DELEGATE") != "1" {
		t.Skip("未设置 DREAM_LIVE_DELEGATE=1")
	}
	keys := os.Getenv("DREAM_DELEGATE_KEYS")
	pw := os.Getenv("DREAM_DELEGATE_PW")
	implHex := os.Getenv("DREAM_DELEGATE_IMPL")
	if keys == "" || pw == "" || implHex == "" {
		t.Fatal("缺少 DREAM_DELEGATE_* 环境变量")
	}
	impl := common.HexToAddress(implHex)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	ks := NewKeystore(keys, time.Hour)
	if err := ks.Unlock(pw); err != nil {
		t.Fatalf("解锁失败: %v", err)
	}
	master := ks.Master()
	if master == nil {
		t.Fatal("没有主号")
	}
	t.Logf("主号=%s impl=%s", master.Address.Hex(), impl.Hex())

	chain := NewChain(delegationRPCs, 137)
	chain.RefreshGasPrice(ctx)
	t.Logf("gasPrice = %.0f gwei", float64(chain.GasPrice().Int64())/1e9)

	seats := []*Seat{master}
	if os.Getenv("DREAM_DELEGATE_ALL") == "1" {
		for _, s := range ks.Seats() {
			if s.Address != master.Address {
				seats = append(seats, s)
			}
		}
	}
	plan, err := chain.PlanDelegation(ctx, master, seats, impl, nil)
	if err != nil {
		t.Fatalf("PlanDelegation: %v", err)
	}
	t.Logf("计划：%d 个账号，gasLimit=%d", len(plan.Accounts), plan.GasLimit)
	todo := 0
	for _, a := range plan.Accounts {
		t.Logf("  %s already=%v nonce=%d", a.Address.Hex(), a.Already, a.Nonce)
		if !a.Already {
			todo++
		}
	}
	if todo == 0 {
		t.Log("主号已经委托过了，无需再发")
		return
	}
	hash, err := chain.Delegate(ctx, master, seats, plan)
	if err != nil {
		t.Fatalf("Delegate: %v", err)
	}
	t.Logf("委托交易已发: %s", hash.Hex())
	rec, err := chain.WaitReceipt(ctx, hash)
	if err != nil {
		t.Fatalf("等回执: %v", err)
	}
	t.Logf("回执 status=%d gasUsed=%d", rec.Status, rec.GasUsed)
	time.Sleep(2 * time.Second)
	code, err := chain.CodeAt(ctx, master.Address)
	if err != nil {
		t.Fatalf("读 code: %v", err)
	}
	t.Logf("委托后主号代码: %x（长度 %d）", code, len(code))
	if len(code) == 0 {
		t.Fatalf("委托后主号仍无代码")
	}
}
