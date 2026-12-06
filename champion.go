package main

import (
	"context"
	"sort"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// 冠军轮换模式：
//   - 用 Arena.jiaziCount(address) 判断“中奖”（拿到过影帝）。
//   - 攒够目标数量之前：中奖号退休，不再参赛；用主号助记词派生新号补位，
//     中奖号里的 DLGNS 先归集到主号，再由主号转给新号。
//   - 攒够之后：只让这些中奖号参赛；未中奖号退出，资产收拢到主号。
//   - 删号前会检查链上资产，有资产就拒绝删除。

var (
	jiaziCountSelector = crypto.Keccak256([]byte("jiaziCount(address)"))[:4]
	claimableSelector  = crypto.Keccak256([]byte("claimable(address)"))[:4]
)

type ChampionInfo struct {
	Enabled    bool `json:"enabled"`
	Target     int  `json:"target"`
	Winners    int  `json:"winners"`    // 绑定主号的合规中奖号
	WinnersAll int  `json:"winnersAll"` // 含绑定错误的全部中奖号（用于停止轮换的判断）
	Rotated int    `json:"rotated"`
	Phase   string `json:"phase"`
	Done    bool   `json:"done"`
	Error   string `json:"error,omitempty"`
}

// readWordBatch 批量调用返回单个 uint256 的只读方法。
func (c *Chain) readWordBatch(ctx context.Context, to common.Address, selector []byte, who []common.Address) ([]*big.Int, error) {
	datas := make([][]byte, len(who))
	for i, a := range who {
		datas[i] = append(append([]byte{}, selector...), common.LeftPadBytes(a.Bytes(), 32)...)
	}
	out, errs := c.CallBatchAt(ctx, to, datas, "latest")
	res := make([]*big.Int, len(who))
	for i := range who {
		if errs[i] != nil {
			return nil, fmt.Errorf("读取 %s 失败：%w", short(who[i]), errs[i])
		}
		res[i] = new(big.Int).SetBytes(out[i])
	}
	return res, nil
}

func (c *Chain) championCounts(ctx context.Context, who []common.Address) (map[common.Address]uint64, error) {
	vals, err := c.readWordBatch(ctx, Mainnet.Arena, jiaziCountSelector, who)
	if err != nil {
		return nil, err
	}
	out := make(map[common.Address]uint64, len(who))
	for i, a := range who {
		out[a] = vals[i].Uint64()
	}
	return out, nil
}

func (c *Chain) claimableMap(ctx context.Context, who []common.Address) (map[common.Address]*big.Int, error) {
	vals, err := c.readWordBatch(ctx, Mainnet.Arena, claimableSelector, who)
	if err != nil {
		return nil, err
	}
	out := make(map[common.Address]*big.Int, len(who))
	for i, a := range who {
		out[a] = vals[i]
	}
	return out, nil
}

func (c *Chain) nativeBalance(ctx context.Context, who common.Address) (*big.Int, error) {
	var out *big.Int
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var e error
		out, e = cl.BalanceAt(ctx, who, nil)
		return e
	})
	return out, err
}

// accountAssets 删除账号前检查：DLGNS 余额、可领取、POL 余额。
func (c *Chain) accountAssets(ctx context.Context, who common.Address) (token, claimable, native *big.Int, err error) {
	token, err = c.tokenBalance(ctx, Mainnet.Token, who)
	if err != nil {
		return
	}
	claimable = big.NewInt(0)
	if m, e := c.claimableMap(ctx, []common.Address{who}); e == nil {
		claimable = m[who]
	}
	native, _ = c.nativeBalance(ctx, who)
	if native == nil {
		native = big.NewInt(0)
	}
	return
}

func (r *Runner) championEnabled() bool {
	return r.settings != nil && r.settings.Get().ChampionRotate
}

func (r *Runner) cacheChampion(info ChampionInfo) {
	r.champMu.Lock()
	r.champ = info
	r.champMu.Unlock()
}

// ChampionProgress 返回缓存的轮换进度（界面展示用，不触发链上查询）。
func (r *Runner) ChampionProgress() *ChampionInfo {
	r.champMu.Lock()
	defer r.champMu.Unlock()
	if !r.champ.Enabled {
		return nil
	}
	v := r.champ
	return &v
}

func (r *Runner) localAddresses() []common.Address {
	seats := r.ks.Seats()
	out := make([]common.Address, 0, len(seats))
	for _, s := range seats {
		out = append(out, s.Address)
	}
	return out
}

// championSnapshot 读取本地全部账号的中奖状态。
func (r *Runner) championSnapshot(ctx context.Context) (ChampionInfo, map[common.Address]uint64, error) {
	st := r.settings.Get()
	info := ChampionInfo{Enabled: st.ChampionRotate, Target: st.ChampionTarget, Done: st.ChampionDone, Rotated: len(st.Rotated)}
	if !info.Enabled {
		info.Phase = "off"
		r.cacheChampion(info)
		return info, nil, nil
	}
	if info.Target <= 0 {
		info.Target = 24
	}
	addrs := r.localAddresses()
	counts, err := r.chain.championCounts(ctx, addrs)
	if err != nil {
		info.Error = err.Error()
		r.cacheChampion(info)
		return info, nil, err
	}
	rawCounts := make(map[common.Address]uint64, len(counts))
	for a, n := range counts {
		rawCounts[a] = n
	}
	// 统计口径：只算“绑定到当前主号”的账号（主号自己始终算 1 个候选）。
	// 绑到 GENESIS / 别处的小号即使中过奖，也不计入团队的中奖号数量。
	master := r.ks.Master()
	if master != nil {
		bounds, berr := r.chain.arenaMasterOfBatch(ctx, addrs)
		if berr == nil {
			for _, a := range addrs {
				if a == master.Address {
					continue
				}
				if bounds[a] != master.Address {
					counts[a] = 0
				}
			}
		}
	}
	winners := 0
	for _, c := range counts {
		if c > 0 {
			winners++
		}
	}
	rawWinners := 0
	for _, c := range rawCounts {
		if c > 0 {
			rawWinners++
		}
	}
	info.Winners = winners
	info.WinnersAll = rawWinners
	// 约定：只有“绑定当前主号的小号”才计入目标数量（目标含主号）。
	// 绑错的中奖号保留、可保活，但不占目标名额；数够了就停止轮换。
	if winners >= info.Target {
		info.Phase = "winners"
		info.Done = true
	} else {
		if info.Done {
			info.Done = false
			_ = r.settings.Update(func(v *Settings) { v.ChampionDone = false })
		}
		info.Phase = "accumulate"
	}
	r.cacheChampion(info)
	return info, counts, nil
}

// RotateStep 检查并执行一次轮换：退休一个中奖号（非主号）并补新号；
// 凑够目标数量时把未中奖号的资产收拢到主号。
// 没有需要做的事时返回 nil，调用方可以忽略。
func (r *Runner) RotateStep(ctx context.Context) (*ChampionInfo, error) {
	if !r.championEnabled() {
		return nil, nil
	}
	info, counts, err := r.championSnapshot(ctx)
	if err != nil {
		return &info, err
	}
	master := r.ks.Master()
	if master == nil {
		return &info, fmt.Errorf("密钥库里没有主号")
	}
	if info.Phase == "winners" {
		st := r.settings.Get()
		if !st.ChampionDone {
			r.st.Logf("ok", "中奖号已凑齐 %d/%d：未中奖号退出，开始把它们的 DLGNS 收拢到主号", info.Winners, info.Target)
			if err := r.harvestNonWinners(ctx, counts, master.Address); err != nil {
				r.st.Logf("warn", "收拢未中奖号资产部分失败：%v（可稍后手动归集）", err)
			}
			_ = r.settings.Update(func(v *Settings) { v.ChampionDone = true })
			r.st.Logf("ok", "未中奖号资产已尽量收回；之后只有中奖号参赛。要删未中奖号请自行操作，删除前会检查资产")
		}
		return &info, nil
	}
	rotated := map[common.Address]bool{}
	for _, a := range r.settings.Get().Rotated {
		if common.IsHexAddress(a) {
			rotated[common.HexToAddress(a)] = true
		}
	}
	for _, seat := range r.ks.Seats() {
		a := seat.Address
		if a == master.Address || counts[a] == 0 || rotated[a] {
			continue
		}
		newAddr, err := r.rotateWinner(ctx, a)
		if err != nil {
			return &info, err
		}
		_ = r.settings.Update(func(v *Settings) {
			v.Rotated = append(v.Rotated, a.Hex())
		})
		r.st.Logf("ok", "中奖号 %s 已退休；新号 %s 已补位（资产已转给新号）", short(a), short(newAddr))
		return &info, nil
	}
	return &info, nil
}

// championParticipants 按轮换阶段过滤可参赛账号。
func (r *Runner) championParticipants(ctx context.Context, who []common.Address) ([]common.Address, error) {
	if !r.championEnabled() || len(who) == 0 {
		return who, nil
	}
	info, counts, err := r.championSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	master := r.ks.Master()
	masterAddr := common.Address{}
	if master != nil {
		masterAddr = master.Address
	}
	out := make([]common.Address, 0, len(who))
	if info.Phase == "winners" {
		// 已达标：按新规则“组内全部账号都上场补满”，不再只放中奖号。
		return who, nil
	}
	for _, a := range who {
		if counts[a] > 0 && a != masterAddr {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// harvestNonWinners 把未中奖账号的 DLGNS 收拢到主号（8 个一批，避免 gas 超限）。
func (r *Runner) harvestNonWinners(ctx context.Context, counts map[common.Address]uint64, masterAddr common.Address) error {
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	var list []common.Address
	for a, c := range counts {
		if c == 0 && a != masterAddr {
			list = append(list, a)
		}
	}
	r.st.Logf("", "未中奖号共 %d 个，准备分批归集", len(list))
	for start := 0; start < len(list); start += 8 {
		end := min(start+8, len(list))
		chunk := list[start:end]
		if _, err := sq.HarvestSome(ctx, master, chunk); err != nil {
			r.st.Logf("warn", "归集未中奖号 %d~%d 失败：%v", start+1, end, err)
			continue
		}
		r.st.Logf("ok", "归集未中奖号 %d~%d 完成", start+1, end)
	}
	return nil
}

// rotateWinner 中奖号退休：资产归集到主号 → 从主号助记词派生新号 →
// 委托/入册/绑定授权 → 把资产转给新号。
func (r *Runner) rotateWinner(ctx context.Context, winner common.Address) (common.Address, error) {
	sq, master, err := r.ready()
	if err != nil {
		return common.Address{}, err
	}
	if winner == master.Address {
		return common.Address{}, fmt.Errorf("主号不参与轮换")
	}
	pw := r.ks.SessionPassword()
	if pw == "" {
		return common.Address{}, fmt.Errorf("没有解锁口令，无法自动派生；请重新解锁一次再跑")
	}
	before, err := r.chain.tokenBalance(ctx, Mainnet.Token, winner)
	if err != nil {
		return common.Address{}, fmt.Errorf("读取中奖号余额失败：%w", err)
	}
	r.st.Logf("", "中奖号 %s 退休：先归集它账户里的 %s DLGNS", short(winner), formatUnits(before, 4))
	if _, err := sq.send(ctx, master, 0, "harvestOne", winner); err != nil {
		return common.Address{}, fmt.Errorf("归集中奖号资产失败：%w", err)
	}
	newAddr, err := r.ks.DeriveNextFromSeat(pw, winner)
	if err != nil {
		return common.Address{}, fmt.Errorf("派生新账号失败：%w", err)
	}
	r.st.Logf("", "已派生新号 %s，开始委托/入册/绑定授权", short(newAddr))
	if err := r.Delegate(ctx, []common.Address{newAddr}); err != nil {
		return common.Address{}, fmt.Errorf("新号委托失败：%w", err)
	}
	if err := r.AddMembers(ctx, []common.Address{newAddr}); err != nil {
		return common.Address{}, fmt.Errorf("新号加入名册失败：%w", err)
	}
	if err := r.Prepare(ctx, []common.Address{newAddr}); err != nil {
		return common.Address{}, fmt.Errorf("新号绑定授权失败：%w", err)
	}
	if before.Sign() > 0 {
		if _, err := sq.send(ctx, master, 0, "fundSome", []common.Address{newAddr}, before); err != nil {
			return common.Address{}, fmt.Errorf("给新号转资产失败：%w", err)
		}
	}
	return newAddr, nil
}


// championRoster 从链上名册取本地账号，并按当前轮换阶段过滤。
func (r *Runner) championRoster(ctx context.Context) ([]common.Address, error) {
	sq := r.Squad()
	if sq == nil {
		return nil, fmt.Errorf("还没连上合约")
	}
	members, err := sq.Members(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取名册失败：%w", err)
	}
	members = r.ks.localRoster(members)
	master := r.ks.Master()
	masterAddr := common.Address{}
	if master != nil {
		masterAddr = master.Address
	}
	if r.settings != nil && !r.settings.Get().MasterPlays {
		filtered := members[:0]
		for _, a := range members {
			if a != masterAddr {
				filtered = append(filtered, a)
			}
		}
		members = filtered
	}
	if !r.championEnabled() {
		return members, nil
	}
	info, counts, err := r.championSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	bounds, _ := r.chain.arenaMasterOfBatch(ctx, members)
	bound := func(a common.Address) bool {
		if a == masterAddr {
			return true // 主号永远算本组
		}
		return bounds[a] == masterAddr
	}
	var boundWinners, boundOthers, loose []common.Address
	for _, a := range members {
		switch {
		case counts[a] > 0 && bound(a):
			boundWinners = append(boundWinners, a)
		case bound(a):
			boundOthers = append(boundOthers, a)
		default:
			// 没绑主号/绑错的：也让他们打满 12 场，但排在最后（只补空位）。
			loose = append(loose, a)
		}
	}
	if info.Phase == "winners" {
		// 已达标：默认“组内全部账号都上场补满 12 场”，
		// 顺序按今天已打场次从少到多，让落后的号优先补。
		// 注：每天只有 24 席 × 12 局 = 288 人次，多于 24 个号时不可能人人 12 场。
		all := append([]common.Address{}, members...)
		matches, merr := r.chain.readWordBatch(ctx, Mainnet.Arena, matchesTodaySel, all)
		if merr == nil && len(matches) == len(all) {
			sort.SliceStable(all, func(i, j int) bool {
				mi := uint64(0)
				mj := uint64(0)
				if matches[i] != nil {
					mi = matches[i].Uint64()
				}
				if matches[j] != nil {
					mj = matches[j].Uint64()
				}
				return mi < mj
			})
		}
		return all, nil
	}
	// 未达标：绑定主号的未中奖号优先打；绑错号最后打。
	out := append([]common.Address{}, boundOthers...)
	usable := false
	if len(boundOthers) > 0 {
		matches, merr := r.chain.readWordBatch(ctx, Mainnet.Arena, matchesTodaySel, boundOthers)
		if merr == nil {
			for _, m := range matches {
				if m.Uint64() < MaxMatchesPerDay {
					usable = true
					break
				}
			}
		}
	}
	// 规则5：没有可替换的未中奖号时，允许绑定主号的中奖号继续补打。
	if !usable && len(boundWinners) > 0 {
		matches, merr := r.chain.readWordBatch(ctx, Mainnet.Arena, matchesTodaySel, boundWinners)
		if merr == nil {
			added := 0
			for i, a := range boundWinners {
				if matches[i].Uint64() < MaxMatchesPerDay {
					out = append(out, a)
					added++
				}
			}
			if added > 0 {
				r.st.Logf("", "没有可替换的未中奖号了：让 %d 个中奖号继续补打今天剩余场次", added)
			}
		}
	}
	out = append(out, loose...)
	// 上场的号不足 24 席时，先用绑定主号的中奖号把空位补满，
	// 否则整桌凑不齐 24 人会一直卡着，其他号也打不完 12 场。
	if len(out) < 24 && len(boundWinners) > 0 {
		have := map[common.Address]bool{}
		for _, a := range out {
			have[a] = true
		}
		added := 0
		for _, a := range boundWinners {
			if len(out) >= 24 {
				break
			}
			if have[a] {
				continue
			}
			out = append(out, a)
			have[a] = true
			added++
		}
		if added > 0 {
			r.st.Logf("", "可打账号不足 24 席：用 %d 个中奖号补位，保证每桌能开", added)
		}
	}
	return out, nil
}

var matchesTodaySel = crypto.Keccak256([]byte("matchesToday(address)"))[:4]

// KeepAliveWinners 给已中奖的号补“保活场次”：每天至少打 N 场，片酬记录才会推进。
// 官方规则：1–9 场推进对应笔数，10 场满勤推进全部未完成记录；不参赛不推进（但不过期）。
func (r *Runner) KeepAliveWinners(ctx context.Context) error {
	if !r.championEnabled() {
		return nil
	}
	keep := r.settings.Get().ChampionKeepAlive
	if keep <= 0 {
		keep = 10 // 默认满勤 10 场：一次推进全部未完成片酬记录
	}
	if keep > 10 {
		keep = 10
	}
	_, counts, err := r.championSnapshot(ctx)
	if err != nil {
		return err
	}
	master := r.ks.Master()
	if master == nil {
		return fmt.Errorf("密钥库里没有主号")
	}
	var winners []common.Address
	for _, s := range r.ks.Seats() {
		if s.Address == master.Address {
			continue
		}
		if counts[s.Address] > 0 {
			winners = append(winners, s.Address)
		}
	}
	if len(winners) == 0 {
		return nil
	}
	matches, err := r.chain.readWordBatch(ctx, Mainnet.Arena, matchesTodaySel, winners)
	if err != nil {
		return fmt.Errorf("读取中奖号今日场次失败：%w", err)
	}
	var need []common.Address
	for i, a := range winners {
		if matches[i].Uint64() < uint64(keep) {
			need = append(need, a)
		}
	}
	if len(need) == 0 {
		r.st.Logf("", "中奖号今日已保活（每号 %d 场）", keep)
		return nil
	}
	sq, masterSeat, err := r.ready()
	if err != nil {
		return err
	}
	r.st.Logf("", "中奖号保活：%d 个号今天还没打够 %d 场，开始补打（推进片酬释放）", len(need), keep)
	for start := 0; start < len(need); start += 6 {
		end := min(start+6, len(need))
		chunk := need[start:end]
		if _, err := sq.send(ctx, masterSeat, 0, "playSome", chunk); err != nil {
			r.st.Logf("warn", "中奖号保活第 %d~%d 个失败：%v", start+1, end, err)
			continue
		}
		r.st.Logf("ok", "中奖号保活 %d~%d 个已提交", start+1, end)
	}
	return nil
}
