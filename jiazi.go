package main

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

// entryFeeWei 是一次入场费（100 DLGNS），与合约里的 ENTRY_FEE 保持一致。
var entryFeeWei = new(big.Int).Mul(big.NewInt(100), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil))

var extraReadABI = func() abi.ABI {
	a, err := abi.JSON(strings.NewReader(`[
 {"type":"function","name":"jiaziCount","inputs":[{"type":"address"}],"outputs":[{"type":"uint256"}]},
 {"type":"function","name":"masterOf","inputs":[{"type":"address"}],"outputs":[{"type":"address"}]},
 {"type":"function","name":"allowance","inputs":[{"type":"address"},{"type":"address"}],"outputs":[{"type":"uint256"}]},
 {"type":"function","name":"jiaziPage","inputs":[{"type":"address"},{"type":"uint256"},{"type":"uint256"}],"outputs":[{"type":"tuple[]","components":[{"name":"index","type":"uint256"},{"name":"roundId","type":"uint256"},{"name":"validDays","type":"uint256"},{"name":"released","type":"uint256"},{"name":"claimedDays","type":"uint256"},{"name":"claimableAmount","type":"uint256"}]},{"type":"uint256"}]}
 ]`))
	if err != nil {
		panic(err)
	}
	return a
}()

type JiaziRow struct {
	Index           *big.Int
	RoundID         *big.Int `abi:"roundId"`
	ValidDays       *big.Int
	Released        *big.Int
	ClaimedDays     *big.Int
	ClaimableAmount *big.Int
}

func (s *Squad) readExtra(ctx context.Context, to common.Address, method string, args ...any) ([]any, error) {
	data, err := extraReadABI.Pack(method, args...)
	if err != nil {
		return nil, err
	}
	out, err := s.chain.Call(ctx, to, data)
	if err != nil {
		return nil, err
	}
	return extraReadABI.Unpack(method, out)
}
func (s *Squad) HarvestJiaziPages(ctx context.Context, master *Seat, who []common.Address) error {
	if len(who) == 0 {
		var err error
		who, err = s.Members(ctx)
		if err != nil {
			return err
		}
	}
	// 目标 Arena 只提供 jiaziCount + claimJiazi(from,count)，没有逐条明细分页。
	// 这里按 64 条一页依次领取；最多 8 页（512 条），足够日常归集。
	for from := uint64(0); from < 64*8; from += 64 {
		if err := ctx.Err(); err != nil {
			return err
		}
		var payable []common.Address
		for _, a := range who {
			out, err := s.readExtra(ctx, Mainnet.Arena, "jiaziCount", a)
			if err != nil {
				return fmt.Errorf("读取 %s 影帝片酬数量失败：%w", short(a), err)
			}
			total, _ := out[0].(*big.Int)
			if total != nil && total.Uint64() > from {
				payable = append(payable, a)
			}
		}
		if len(payable) == 0 {
			return nil
		}
		if _, err := s.send(ctx, master, 0, "harvestJiaziPage", payable, new(big.Int).SetUint64(from)); err != nil {
			return err
		}
	}
	return nil
}
// 一个号一天的入场额度：每场从余额里划 100，一天最多 12 场。
// 合约里 prepareAll 也是按这个数授权，检测时口径必须一致，
// 否则额度只剩一点点时会被判定"准备完成"，打到一半就进不去了。
var arenaDailyAllowanceWei = new(big.Int).Mul(entryFeeWei, big.NewInt(MaxMatchesPerDay))

func (s *Squad) VerifyPrepared(ctx context.Context, who ...common.Address) error {
	for _, a := range who {
		if err := s.requireDelegated(ctx, a); err != nil {
			return err
		}
		bound, err := s.readExtra(ctx, Mainnet.Lineage, "masterOf", a)
		if err != nil {
			return err
		}
		allowance, err := s.readExtra(ctx, Mainnet.Token, "allowance", a, Mainnet.Arena)
		if err != nil {
			return err
		}
		if bound[0].(common.Address) == (common.Address{}) || allowance[0].(*big.Int).Cmp(arenaDailyAllowanceWei) < 0 {
			return fmt.Errorf("%s 准备未完成（今日入场额度不足 12 场），请重新授权后重试", short(a))
		}
	}
	return nil
}

func validateShifu(ctx context.Context, c *Chain, shifu common.Address) error {
	sq := &Squad{chain: c}
	out, err := sq.readExtra(ctx, Mainnet.Lineage, "masterOf", shifu)
	if err != nil {
		return fmt.Errorf("核验星探资格失败：%w", err)
	}
	if out[0].(common.Address) == (common.Address{}) {
		return fmt.Errorf("星探 %s 尚未激活，不能接受绑定。影帝评选要求星探自己先绑定过 GENESIS；第一次用可以直接填 GENESIS（0x6C706641F90c543EeC38bD5a1A9978c841518d5e）", short(shifu))
	}
	return nil
}
