package main

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// 收益规则（DramaChain 影帝评选）：
//   每日收入 = 未中奖励 + 邀请奖 + 影帝释放
//   未中奖励 =（今日入场场次 − 今日中影帝次数）× 1 DLGNS
//   邀请奖   = lineageDetail(day) 的 tribute + bonus（当日应得）
//   影帝释放 = 若今日有入场，每条未释放完的影帝记录 × 2 DLGNS（200 分 100 个有效日）
// 这些口径和面板/星工厂的“收益构成”一致，全部从链上只读接口算，不依赖日志扫描。

const (
	selCurrentDayId  = "987c53a9"
	selEntryCount    = "41dd1ef8"
	selEntryAt       = "a6d647c7"
	selRoundInfo     = "427f0b00"
	selLineageDetail = "53ab0be4"
	selJiaziCount    = "d72d7739"
	selJiaziInfo     = "293643d8"
	selJiaziGrant    = "d3f4bfd4"
)

func hexWord(v uint64) []byte {
	b := make([]byte, 32)
	for i := 7; i >= 0; i-- {
		b[31-i] = byte(v >> (8 * uint(i)))
	}
	return b
}

func addrWord(a common.Address) []byte {
	return common.LeftPadBytes(a.Bytes(), 32)
}

func callData(sel string, args ...[]byte) []byte {
	out := make([]byte, 0, 4+32*len(args))
	b := common.FromHex(sel)
	out = append(out, b...)
	for _, a := range args {
		out = append(out, a...)
	}
	return out
}

func parseWords(data []byte) []*big.Int {
	out := make([]*big.Int, 0, len(data)/32)
	for i := 0; i+32 <= len(data); i += 32 {
		out = append(out, new(big.Int).SetBytes(data[i:i+32]))
	}
	return out
}

func (c *Chain) callWords(ctx context.Context, to common.Address, data []byte) ([]*big.Int, error) {
	out, err := c.Call(ctx, to, data)
	if err != nil {
		return nil, err
	}
	return parseWords(out), nil
}

func (c *Chain) batchWords(ctx context.Context, to common.Address, datas [][]byte) ([][]*big.Int, []error, error) {
	outs, errs := c.CallBatchAt(ctx, to, datas, "latest")
	res := make([][]*big.Int, len(datas))
	for i := range datas {
		if errs[i] != nil {
			return nil, nil, errs[i]
		}
		res[i] = parseWords(outs[i])
	}
	return res, errs, nil
}

func (c *Chain) currentDayId(ctx context.Context) (uint64, error) {
	vals, err := c.callWords(ctx, Mainnet.Arena, callData(selCurrentDayId))
	if err != nil || len(vals) == 0 {
		return 0, fmt.Errorf("读取 currentDayId 失败：%w", err)
	}
	return vals[0].Uint64(), nil
}

func localMidnightUnix() uint64 {
	now := time.Now()
	loc := time.FixedZone("CST", 8*3600)
	local := now.In(loc)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	return uint64(midnight.Unix())
}

// dailyRuleIncome 按规则计算每个账号的今日收入和中奖次数。
func (c *Chain) dailyRuleIncome(ctx context.Context, accounts []common.Address) (map[common.Address]*big.Int, map[common.Address]uint64, error) {
	arena := Mainnet.Arena
	income := make(map[common.Address]*big.Int, len(accounts))
	champs := make(map[common.Address]uint64, len(accounts))
	if len(accounts) == 0 {
		return income, champs, nil
	}
	dayId, err := c.currentDayId(ctx)
	if err != nil {
		return nil, nil, err
	}
	dayStart := localMidnightUnix()
	dayEnd := dayStart + 86400

	// 1) entryCount → 每号取最后至多 24 场，筛出今天的入场（roundId, timestamp）
	counts := make([][]*big.Int, len(accounts))
	{
		datas := make([][]byte, len(accounts))
		for i, a := range accounts {
			datas[i] = callData(selEntryCount, addrWord(a))
		}
		vals, errs, err := c.batchWords(ctx, arena, datas)
		if err != nil {
			return nil, nil, fmt.Errorf("读取今日场次失败：%w", err)
		}
		_ = errs
		counts = vals
	}
	type entry struct {
		rid uint64
		ts  uint64
	}
	entries := map[common.Address][]entry{}
	var entryDatas [][]byte
	var entryOwners []common.Address
	var entryIdx []uint64
	for i, a := range accounts {
		if len(counts[i]) == 0 {
			continue
		}
		total := counts[i][0].Uint64()
		from := uint64(0)
		if total > 24 {
			from = total - 24
		}
		for k := from; k < total; k++ {
			entryDatas = append(entryDatas, callData(selEntryAt, addrWord(a), hexWord(k)))
			entryOwners = append(entryOwners, a)
			entryIdx = append(entryIdx, k)
		}
	}
	roundOwners := map[uint64]map[common.Address]bool{}
	if len(entryDatas) > 0 {
		vals, _, err := c.batchWords(ctx, arena, entryDatas)
		if err != nil {
			return nil, nil, fmt.Errorf("读取入场记录失败：%w", err)
		}
		for i, v := range vals {
			if len(v) < 2 {
				continue
			}
			rid, ts := v[0].Uint64(), v[1].Uint64()
			if ts < dayStart || ts >= dayEnd {
				continue
			}
			a := entryOwners[i]
			entries[a] = append(entries[a], entry{rid: rid, ts: ts})
			if roundOwners[rid] == nil {
				roundOwners[rid] = map[common.Address]bool{}
			}
			roundOwners[rid][a] = true
		}
	}

	// 2) roundInfo 判冠军（只认今天在该局有入场的账号）
	roundIDs := make([]uint64, 0, len(roundOwners))
	for rid := range roundOwners {
		roundIDs = append(roundIDs, rid)
	}
	if len(roundIDs) > 0 {
		datas := make([][]byte, len(roundIDs))
		for i, rid := range roundIDs {
			datas[i] = callData(selRoundInfo, hexWord(rid))
		}
		vals, _, err := c.batchWords(ctx, arena, datas)
		if err != nil {
			return nil, nil, fmt.Errorf("读取裁决记录失败：%w", err)
		}
		for i, v := range vals {
			if len(v) < 4 || v[0].Uint64() != 3 {
				continue
			}
			champ := common.BigToAddress(v[3])
			if champ == (common.Address{}) {
				continue
			}
			if roundOwners[roundIDs[i]][champ] {
				champs[champ]++
			}
		}
	}

	// 3) 邀请奖：lineageDetail(day).tribute + bonus
	invite := map[common.Address]*big.Int{}
	{
		datas := make([][]byte, len(accounts))
		for i, a := range accounts {
			datas[i] = callData(selLineageDetail, addrWord(a), hexWord(dayId))
		}
		vals, _, err := c.batchWords(ctx, arena, datas)
		if err != nil {
			return nil, nil, fmt.Errorf("读取邀请奖失败：%w", err)
		}
		for i, v := range vals {
			sum := new(big.Int)
			if len(v) > 0 {
				sum.Add(sum, v[0])
			}
			if len(v) > 1 {
				sum.Add(sum, v[1])
			}
			invite[accounts[i]] = sum
		}
	}

	// 4) 影帝释放：今天有入场时，每条未释放完的记录 +2
	grant, gerr := c.callWords(ctx, arena, callData(selJiaziGrant))
	limitGrant := new(big.Int).Mul(big.NewInt(200), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil))
	if gerr == nil && len(grant) > 0 && grant[0].Sign() > 0 {
		limitGrant = grant[0]
	}
	release := map[common.Address]*big.Int{}
	for _, a := range accounts {
		rel := new(big.Int)
		if len(entries[a]) == 0 {
			release[a] = rel
			continue
		}
		vals, err := c.callWords(ctx, arena, callData(selJiaziCount, addrWord(a)))
		if err != nil {
			return nil, nil, fmt.Errorf("读取影帝次数失败：%w", err)
		}
		count := uint64(0)
		if len(vals) > 0 {
			count = vals[0].Uint64()
		}
		for i := uint64(0); i < count; i++ {
			info, err := c.callWords(ctx, arena, callData(selJiaziInfo, addrWord(a), hexWord(i)))
			if err != nil {
				return nil, nil, fmt.Errorf("读取影帝记录失败：%w", err)
			}
			if len(info) >= 2 && info[1].Cmp(limitGrant) < 0 {
				rel.Add(rel, big.NewInt(2e18))
			}
		}
		release[a] = rel
	}

	one := big.NewInt(1e18)
	for _, a := range accounts {
		n := uint64(len(entries[a]))
		ch := champs[a]
		loser := uint64(0)
		if n > ch {
			loser = n - ch
		}
		total := new(big.Int).Mul(big.NewInt(int64(loser)), one)
		if v := invite[a]; v != nil {
			total.Add(total, v)
		}
		if v := release[a]; v != nil {
			total.Add(total, v)
		}
		income[a] = total
	}
	return income, champs, nil
}
