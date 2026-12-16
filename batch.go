package main

import (
	"context"
	"fmt"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

const gatherGroupSize = 48

// harvestGroupSize 是归集/领取时每笔交易最多放的账号数。
// 每个号 collect 约 1~2M gas，24 个号一起会超过 Polygon 单块 gas 上限（33.5M）。
const harvestGroupSize = 8

type Plan struct {
	EntryMode string
	Rounds    int

	Who []common.Address
}

type Progress struct {
	Reason    string `json:"reason,omitempty"`
	Running   bool   `json:"running"`
	Round     int    `json:"round"`
	Rounds    int    `json:"rounds"`
	Step      string `json:"step"`
	Harvested string `json:"harvested"`
	Skipped   int    `json:"skipped"`
	Entered   int    `json:"entered"`
}

type Batch struct {
	mu         sync.Mutex
	run        *Runner
	st         *State
	cancel     context.CancelFunc
	prog       Progress
	harvestReq bool
}

// takeHarvestReq 取出"批量进行中有人点了归集"的排队请求。
func (b *Batch) takeHarvestReq() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	req := b.harvestReq
	b.harvestReq = false
	return req
}

func NewBatch(r *Runner, st *State) *Batch {
	return &Batch{run: r, st: st}
}

func (b *Batch) Running() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.prog.Running
}

func (b *Batch) set(fn func(p *Progress)) {
	b.mu.Lock()
	fn(&b.prog)
	p := b.prog
	b.mu.Unlock()
	b.st.Set(func(v *View) { v.Batch = p })
}

func (b *Batch) Stop() {
	b.mu.Lock()
	c := b.cancel
	b.mu.Unlock()
	if c != nil {
		b.st.Logf("warn", "收到停止，等当前这一步做完")
		c()
	}
}

func (b *Batch) Start(p Plan) error {
	if p.EntryMode != "" && p.EntryMode != "flexible" && p.EntryMode != "together" {
		return fmt.Errorf("入场方式无效")
	}
	if p.Rounds <= 0 || p.Rounds > MaxMatchesPerDay {
		return fmt.Errorf("局数要在 1 到 %d 之间", MaxMatchesPerDay)
	}
	if _, _, err := b.run.ready(); err != nil {
		return err
	}
	b.mu.Lock()
	if b.prog.Running {
		b.mu.Unlock()
		return fmt.Errorf("已经在跑了")
	}
	if !b.st.TryBusy("批量运行") {
		b.mu.Unlock()
		return fmt.Errorf("有其他操作正在进行")
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.prog = Progress{Running: true, Rounds: p.Rounds, Step: "准备"}
	b.mu.Unlock()

	go func() {
		defer cancel()
		b.loop(ctx, p)
		b.set(func(pr *Progress) { pr.Step = "收尾中：刷新余额、写收益表" })
		b.finish()
		b.set(func(pr *Progress) {
			pr.Running = false
			pr.Step = "结束"
		})
		b.mu.Lock()
		b.cancel = nil
		b.mu.Unlock()
	}()
	return nil
}


// forceIdle 强制解除卡死时调用：把进度标记为结束，允许重新操作。
func (b *Batch) forceIdle() {
	b.mu.Lock()
	b.cancel = nil
	b.mu.Unlock()
	b.set(func(pr *Progress) {
		pr.Running = false
		if pr.Step == "" {
			pr.Step = "已结束"
		}
	})
}

const MaxMatchesPerDay = 12

func (b *Batch) loop(ctx context.Context, p Plan) {
	sq, master, err := b.run.ready()
	if err != nil {
		b.st.Logf("bad", "%v", err)
		return
	}
	arena := b.run.Config().Arena
	if b.run.championEnabled() {
		if info, cerr := b.run.RotateStep(ctx); cerr != nil {
			b.st.Logf("warn", "冠军轮换检查：%v", cerr)
		} else if info != nil && info.Enabled {
			b.st.Logf("", "冠军轮换：已中奖 %d/%d 个账号", info.Winners, info.Target)
		}
	}
	if b.run.championEnabled() {
		if kerr := b.run.KeepAliveWinners(ctx); kerr != nil {
			b.st.Logf("warn", "中奖号保活失败：%v", kerr)
		}
	}
	// 轮换可能刚改过密钥库（派生新号），重新取一次主号，避免拿到旧 Seat
	if m := b.run.ks.Master(); m != nil {
		master = m
	}
	who, err := sq.Members(ctx)
	if err != nil {
		b.st.Logf("bad", "读取名册失败：%v", err)
		return
	}
	who = b.run.ks.localRoster(who)
	if len(p.Who) > 0 {
		roster := map[common.Address]bool{}
		for _, a := range who {
			roster[a] = true
		}
		who = nil
		for _, a := range p.Who {
			if !roster[a] {
				b.st.Logf("bad", "%s 不在本地账号或链上名册，已停止", short(a))
				return
			}
			who = append(who, a)
		}
	}
	if b.run.settings != nil && !b.run.settings.Get().MasterPlays {
		filtered := make([]common.Address, 0, len(who))
		for _, a := range who {
			if a != master.Address {
				filtered = append(filtered, a)
			}
		}
		who = filtered
	}
	unique := make([]common.Address, 0, len(who))
	seen := map[common.Address]bool{}
	for _, a := range who {
		if !seen[a] {
			unique = append(unique, a)
			seen[a] = true
		}
	}
	who = unique
	if len(who) == 0 {
		b.st.Logf("bad", "没有参赛账号")
		return
	}
	if b.run.championEnabled() {
		active, cerr := b.run.championRoster(ctx)
		if cerr != nil {
			b.st.Logf("bad", "冠军轮换：%v", cerr)
			return
		}
		fallbackActive := active
		if len(p.Who) > 0 {
			allow := map[common.Address]bool{}
			for _, a := range active {
				allow[a] = true
			}
			picked := make([]common.Address, 0, len(p.Who))
			for _, a := range p.Who {
				if allow[a] {
					picked = append(picked, a)
				}
			}
			active = picked
			if len(active) == 0 && len(fallbackActive) > 0 {
				// 勾选的号都已打满/不可用：自动让未打满的中奖号继续补打。
				b.st.Logf("", "所选账号当前都不能进场：改为让未打满 12 场的中奖号继续补打")
				active = fallbackActive
			}
		}
		if len(active) == 0 {
			b.st.Logf("bad", "冠军轮换：当前阶段没有可参赛账号（中奖号在攒够目标前不参赛）")
			return
		}
		who = active
	}

	together := p.EntryMode == "together"
	checks := make([]*Seat, 0, len(who))
	for _, a := range who {
		checks = append(checks, &Seat{Address: a})
	}
	verified, err := b.run.chain.VerifyDelegation(ctx, checks, sq.Impl(), nil)
	if err != nil {
		b.st.Logf("bad", "读取委托状态失败：%v", err)
		return
	}
	usable := make([]common.Address, 0, len(who))
	for _, a := range who {
		if !verified[a] {
			if together {
				b.st.Logf("bad", "%s 委托未确认，等齐模式未发送交易", short(a))
				return
			}
			b.st.Logf("warn", "%s 委托未确认，跳过", short(a))
			continue
		}
		usable = append(usable, a)
	}
	who = usable
	if len(who) == 0 {
		b.st.Logf("bad", "没有已确认委托的参赛账号")
		return
	}
	if err := sq.requireDelegated(ctx, master.Address); err != nil {
		b.st.Logf("bad", "%v", err)
		return
	}
	// 主号 POL 保底：别把 gas 烧到 0，否则以后连"撤委托/转币"都做不了（今天钱总3组新就是这么锁死的）
	if pbal, perr := b.run.chain.nativeBalance(ctx, master.Address); perr == nil && pbal != nil {
		gp := b.run.chain.GasPrice()
		if gp == nil || gp.Sign() <= 0 {
			gp = big.NewInt(36_000_000_000)
		}
		reserve := new(big.Int).Mul(gp, big.NewInt(600_000))
		if floor := big.NewInt(300_000_000_000_000_000); reserve.Cmp(floor) < 0 {
			reserve = floor
		}
		if pbal.Cmp(reserve) < 0 {
			b.st.Logf("warn", "主号 POL 只剩 %s，低于保底 %s（留给撤委托/转币用），本批停止；等归集或互借 POL 后再打", fmtUnits(pbal), fmtUnits(reserve))
			b.set(func(pr *Progress) {
				pr.Reason = "主号 POL 低于保底，先停着"
			})
			return
		}
	}
	current, err := sq.arenaProgress(ctx, arena, who, true)
	if err != nil {
		b.st.Logf("bad", "读取场次失败：%v", err)
		return
	}
	day := current.Day
	goals := map[common.Address]uint64{}
	for _, a := range who {
		goals[a] = min(current.Players[a].Matches+uint64(p.Rounds), uint64(MaxMatchesPerDay))
	}
	mode := "能打就打"
	if together {
		mode = "等齐再打"
	}
	b.st.Logf("ok", "开跑：%d 个号，每号再打最多 %d 场，%s；跨组账号按实际 Gas 合并处理", len(who), p.Rounds, mode)
	txs := 0
	simFails := 0
	var waitSince time.Time
	lastWait := ""
	for ctx.Err() == nil {
		if b.run.championEnabled() {
			if _, rerr := b.run.RotateStep(ctx); rerr != nil {
				b.st.Logf("warn", "冠军轮换检查：%v", rerr)
			}
			if nwho, ferr := b.run.championRoster(ctx); ferr == nil && len(nwho) > 0 {
				changed := len(nwho) != len(who)
				if !changed {
					for i := range who {
						if who[i] != nwho[i] {
							changed = true
							break
						}
					}
				}
				if changed {
					who = nwho
					for _, a := range who {
						if _, ok := goals[a]; !ok {
							goals[a] = min(current.Players[a].Matches+uint64(p.Rounds), uint64(MaxMatchesPerDay))
						}
					}
					b.st.Logf("", "冠军轮换：本阶段参赛账号更新为 %d 个", len(who))
				}
			}
			// 轮换可能改过密钥库，重新取一次主号 Seat
			if m := b.run.ks.Master(); m != nil {
				master = m
			}
		}
		b.run.ks.Touch()
		if current.Day != day {
			b.st.Logf("warn", "已跨游戏日，请按新一天场次重新开跑")
			return
		}
		// 批量中点了"一键归集"：立即把已打满的号收上来
		if b.takeHarvestReq() {
			done := make([]common.Address, 0, len(who))
			for _, a := range who {
				if current.Players[a].Matches >= uint64(MaxMatchesPerDay) {
					done = append(done, a)
				}
			}
			if len(done) > 0 {
				if herr := b.harvest(ctx, done); herr == nil {
					b.st.Logf("", "已按排队请求归集打满的 %d 个号（钱留给没打满的号）", len(done))
				}
			} else {
				b.st.Logf("", "归集排队：目前还没有打满的号可收")
			}
		}
		eligible, remaining, reason := readyPlayers(current, who, goals, p.Rounds == 1 && !together)
		completed := p.Rounds
		for _, a := range who {
			left := max(0, int(goals[a])-int(current.Players[a].Matches))
			completed = min(completed, p.Rounds-left)
		}
		b.set(func(pr *Progress) { pr.Round = completed })
		if remaining == 0 {
			b.st.Logf("ok", "本次完成：确认 %d 笔入场交易；收益保留，需收款时手动归集", txs)
			return
		}
		// 币不够就少打：主号余额只够垫几个号，就把本批缩到能垫的个数（最少 1 个，逐个打），
		// 避免"整批 16 个号要 1600"直接模拟失败、整组卡死。
		if len(eligible) > 1 {
			if cfg := b.run.Config(); cfg != nil {
				bctx, bcancel := context.WithTimeout(ctx, 15*time.Second)
				bal, berr := b.run.chain.tokenBalance(bctx, cfg.Token, master.Address)
				bcancel()
				switch {
				case berr != nil:
					b.st.Logf("warn", "读主号余额失败（按原批量继续）：%v", berr)
				case bal != nil:
					// 号里自己有钱（钱包+已结算 ≥ 入场费）的号自己入场，不占主号的钱；
					// 只有"自己不够、要找主号补差额"的号才按主号余额算能打几个。
					ownFmt := func(row *Pulse) *big.Int {
						own := new(big.Int)
						if row.Wallet != nil { own.Add(own, row.Wallet) }
						if row.Settled != nil { own.Add(own, row.Settled) }
						if row.Total != nil && row.Total.Cmp(own) > 0 { own.Set(row.Total) }
						return own
					}
					selfOK := map[common.Address]bool{}
					for _, row := range b.run.st.Snapshot().Rows {
						if row != nil && ownFmt(row).Cmp(entryFeeWei) >= 0 { selfOK[row.Who] = true }
					}
					needMaster := make([]common.Address, 0, len(eligible))
					for _, a := range eligible { if !selfOK[a] { needMaster = append(needMaster, a) } }
					affordable := int(new(big.Int).Div(bal, entryFeeWei).Int64())
					if affordable < 1 { affordable = 1 }
					if affordable < len(needMaster) {
						// 主号只够垫 affordable 个，其余先放一边；自己有钱的号照打
						keep := make(map[common.Address]bool, len(needMaster))
						for _, a := range needMaster[:affordable] { keep[a] = true }
						filtered := make([]common.Address, 0, len(eligible))
						for _, a := range eligible { if selfOK[a] || keep[a] { filtered = append(filtered, a) } }
						b.st.Logf("warn", "主号余额 %s，只够垫 %d 个没钱的号；自己有钱的 %d 个照打（本批原 %d 个）", fmtUnits(bal), affordable, len(eligible)-len(needMaster), len(eligible))
						eligible = filtered
					} else if affordable < len(eligible) {
						// 钱不够时先把"已打满"的号归集上来，钱留给还没打满的号用，别让打满的号占着钱空闲
						done := make([]common.Address, 0, len(who))
						for _, a := range who {
							if current.Players[a].Matches >= uint64(MaxMatchesPerDay) {
								done = append(done, a)
							}
						}
						if len(done) > 0 {
							if herr := b.harvest(ctx, done); herr == nil {
								b.st.Logf("", "已归集打满的 %d 个号，钱留给没打满的号", len(done))
								bctx2, bcancel2 := context.WithTimeout(ctx, 15*time.Second)
								if bal2, berr2 := b.run.chain.tokenBalance(bctx2, cfg.Token, master.Address); berr2 == nil && bal2 != nil {
									bal = bal2
									affordable = int(new(big.Int).Div(bal, entryFeeWei).Int64())
								}
								bcancel2()
							}
						}
					}
					if affordable < 1 {
						affordable = 1
					}
					if affordable < len(eligible) {
						b.st.Logf("warn", "主号余额 %s，只够垫 %d 个号（本批原 %d 个），改为先打这几个", fmtUnits(bal), affordable, len(eligible))
						eligible = eligible[:affordable]
					}
				}
			}
		}
		if len(eligible) == 0 || (together && len(eligible) < remaining) {
			// 剩下不足 24 人时照样把人送进场坐着（占住剩余座位），
			// 等散户/其它玩家把人凑满 24 就开局；超过 20 分钟没人补位才结束。
			if p.Rounds == 1 && !together {
				b.set(func(pr *Progress) {
					pr.Round = 1
					pr.Skipped = remaining
					pr.Reason = fmt.Sprintf("本次处理结束，%d 个账号仍在局内或等待条件，不等待补打", remaining)
				})
				b.st.Logf("ok", "本次结束：%d 笔交易，%d 个账号跳过，不等待补打", txs, remaining)
				return
			}
			if waitSince.IsZero() {
				waitSince = time.Now()
			}
			if time.Since(waitSince) >= 20*time.Minute {
				b.set(func(pr *Progress) { pr.Reason = "等待入场条件超过 20 分钟，本次结束：" + reason })
				b.st.Logf("warn", "%s", b.st.Snapshot().Batch.Reason)
				return
			}
			status := fmt.Sprintf("%s：%d/%d 已就绪；%s", mode, len(eligible), remaining, reason)
			if status != lastWait {
				b.set(func(pr *Progress) { pr.Step = status })
				b.st.Logf("", "%s", status)
				lastWait = status
			}
			next, err := b.awaitArenaChange(ctx, sq, arena, who, current, time.Until(waitSince.Add(20*time.Minute)), !*fastPlay)
			if err != nil {
				msg := err.Error()
				// 公共 RPC 限流（429 / rate limit）不是真的打不动：歇一会儿接着等，别整组提前收工
				if strings.Contains(msg, "429") || strings.Contains(strings.ToLower(msg), "rate limit") || strings.Contains(strings.ToLower(msg), "too many requests") {
					b.set(func(pr *Progress) { pr.Reason = "RPC 限流，稍后自动重试" })
					b.st.Logf("warn", "RPC 限流（429），30 秒后继续等待：%v", err)
					select {
					case <-ctx.Done():
						return
					case <-time.After(30 * time.Second):
					}
					continue
				}
				b.set(func(pr *Progress) { pr.Reason = fmt.Sprintf("等待结束：%v", err) })
				b.st.Logf("warn", "%v", err)
				return
			}
			current = next
			continue
		}
		waitSince = time.Time{}
		lastWait = ""
		b.set(func(pr *Progress) {
			pr.Step = fmt.Sprintf("整批模拟 %d 个账号及 Gas", len(eligible))
			pr.Reason = ""
		})
		var preview *playPreview
		var err error
		skipSim := b.run.settings.Get().SkipSimulation
		if skipSim {
			gas := uint64(400_000) + uint64(len(eligible))*600_000
			if gas > 30_000_000 {
				gas = 30_000_000
			}
			data, derr := sq.abi.Pack("playSome", eligible)
			if derr != nil {
				b.st.Logf("bad", "构造入场数据失败：%v", derr)
				return
			}
			preview = &playPreview{Who: eligible, Data: data, Gas: gas, Block: current.Block, Funded: new(big.Int)}
			b.st.Logf("warn", "已跳过模拟，直接发送 %d 个号（失败会烧 gas），gas 上限 %d", len(eligible), gas)
		} else {
			preview, err = b.preparePlay(ctx, sq, eligible, current.Block, together)
		if err != nil {
			// 人数不足 24 时，模拟失败多半是“已在局内等散户补位/本局未结算”，
			// 不能当致命错误退出；耐心等下一局/等结算后重试。
			if len(eligible) < 24 {
				if waitSince.IsZero() {
					waitSince = time.Now()
				}
				b.set(func(pr *Progress) {
					pr.Reason = fmt.Sprintf("只剩 %d 个号可尝试（可能在局内等散户补位），等待下一局重试", len(eligible))
				})
				b.st.Logf("warn", "只剩 %d 个号可尝试，未通过模拟（可能在局内等散户补位），继续等待：%v", len(eligible), err)
				if time.Since(waitSince) >= 20*time.Minute {
					b.set(func(pr *Progress) {
						pr.Reason = "等待散户补位超过 20 分钟，本次结束：" + err.Error()
					})
					b.st.Logf("warn", "%s", b.st.Snapshot().Batch.Reason)
					return
				}
				next, werr := b.awaitArenaChange(ctx, sq, arena, who, current, time.Until(waitSince.Add(20*time.Minute)), !*fastPlay)
				if werr != nil {
					b.st.Logf("warn", "等待下一局失败：%v", werr)
					time.Sleep(10 * time.Second)
				} else {
					current = next
				}
				continue
			}
			simFails++
			b.set(func(pr *Progress) {
				pr.Reason = fmt.Sprintf("第 %d 次模拟未通过，自动重试中：%v", simFails, err)
			})
			b.st.Logf("warn", "模拟未通过（第 %d 次），不发送交易，等下一局自动重试：%v", simFails, err)
			if simFails >= 6 {
				b.set(func(pr *Progress) { pr.Reason = "连续 6 次模拟未通过，已停止：" + err.Error() })
				b.st.Logf("bad", "连续 6 次模拟未通过，停止：%v", err)
				return
			}
			time.Sleep(time.Duration(min(simFails, 3)) * 5 * time.Second)
			if next, werr := b.awaitArenaChange(ctx, sq, arena, who, current, 10*time.Minute, !*fastPlay); werr == nil {
				current = next
			} else {
				b.st.Logf("warn", "等待下一局失败：%v", werr)
				time.Sleep(10 * time.Second)
			}
			continue
		}
		}
		simFails = 0
		if !skipSim {
			b.st.Logf("", "整批模拟（区块 %d）：%d/%d 个可入场，主号实际补币 %s DLGNS，Gas 上限 %d", preview.Block, len(preview.Who), len(eligible), fmtUnits(preview.Funded), preview.Gas)
		}
		b.set(func(pr *Progress) { pr.Step = fmt.Sprintf("第 %d 笔 · %d 个号入场", txs+1, len(preview.Who)) })
		var rec *types.Receipt
		gas := preview.Gas
		for attempt := 1; attempt <= 4; attempt++ {
			preview.Gas = gas
			rec, err = sq.sendPlay(ctx, master, preview)
			if err != nil {
				b.st.Logf("warn", "入场交易第 %d 次发送失败：%v（自动对账后重试）", attempt, err)
				if attempt == 4 {
					break
				}
				time.Sleep(time.Duration(attempt) * 3 * time.Second)
				_ = b.run.chain.RecoverPending(ctx)
				if p2, perr := b.preparePlay(ctx, sq, eligible, current.Block, together); perr == nil {
					preview = p2
					if p2.Gas > gas {
						gas = p2.Gas
					}
				}
				continue
			}
			if rec.Status == types.ReceiptStatusSuccessful {
				break
			}
			// 回滚：如果 gas 基本用满，判定为 gas 不足，翻倍后重发
			if rec.GasUsed+rec.GasUsed/50 >= gas && gas < 60_000_000 {
				next := gas * 2
				if next > 60_000_000 {
					next = 60_000_000
				}
				b.st.Logf("warn", "入场交易回滚（疑似 gas 不足：used %d / limit %d），提高到 %d 重试", rec.GasUsed, gas, next)
				gas = next
				err = nil
				time.Sleep(2 * time.Second)
				_ = b.run.chain.RecoverPending(ctx)
				continue
			}
			err = fmt.Errorf("入场交易被回滚：%s", rec.TxHash.Hex())
			break
		}
		if err == nil && rec != nil && rec.Status != types.ReceiptStatusSuccessful {
			err = fmt.Errorf("入场交易被回滚：%s", rec.TxHash.Hex())
		}
		if err != nil {
			b.set(func(pr *Progress) { pr.Reason = "入场交易失败：" + err.Error() })
			b.st.Logf("bad", "入场未完成，已停止：%v", err)
			return
		}
		txs++
		got, err := enteredPlayers(rec, arena, preview.Who)
		if err != nil {
			b.st.Logf("bad", "%v", err)
			return
		}
		b.set(func(pr *Progress) { pr.Entered += len(got) })
		b.st.Logf("ok", "第 %d 笔：确认 %d/%d 个号入场（gas %d）", txs, len(got), len(preview.Who), rec.GasUsed)
		if len(got) != len(preview.Who) {
			b.set(func(pr *Progress) {
				pr.Reason = fmt.Sprintf("本笔上链 %d/%d 入场，剩余账号下一轮继续", len(got), len(preview.Who))
			})
			b.st.Logf("warn", "%s", b.st.Snapshot().Batch.Reason)
		}
		var confirmed []uint64
		if rec.BlockNumber != nil {
			confirmed = []uint64{rec.BlockNumber.Uint64()}
		}
		current, err = sq.arenaProgress(ctx, arena, who, !*fastPlay, confirmed...)
		if err != nil {
			b.st.Logf("bad", "交易已确认，但读取最新场次失败：%v", err)
			return
		}
		// 批量运行期间后台会暂停自动刷新，这里每笔交易后补一次界面数据刷新，
		// 包括场次/余额，以及每分钟一次的影帝次数和今日新增。
		if rctx, cancel := context.WithTimeout(ctx, 30*time.Second); true {
			if rerr := b.run.refresh(rctx, refreshIdle); rerr != nil && ctx.Err() == nil {
				b.st.Logf("warn", "界面数据刷新失败（不影响打局）：%v", rerr)
			}
			cancel()
		}
	}
	b.st.Logf("warn", "已停止，已发送交易已等待回执")
}

func (b *Batch) HarvestNow(who []common.Address) error {
	if err := b.run.ks.requireLocalAccounts(who); err != nil {
		return err
	}
	if _, _, err := b.run.ready(); err != nil {
		return err
	}
	b.mu.Lock()
	if b.prog.Running {
		// 批量进行中不能另起归集交易（会抢 nonce），改为排队：
		// 当前批量下一步会自动把「已打满」的号归集上来，钱留给没打满的号。
		b.harvestReq = true
		b.mu.Unlock()
		b.st.Logf("", "已排队归集：当前批量会在下一步收走已打满的号")
		return nil
	}
	if !b.st.TryBusy("批量运行") {
		b.mu.Unlock()
		return fmt.Errorf("有其他操作正在进行")
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.prog = Progress{Running: true, Step: "收集"}
	b.mu.Unlock()

	go func() {
		defer cancel()
		var herr error
		for attempt := 1; attempt <= 4; attempt++ {
			herr = b.harvest(ctx, who)
			if herr == nil {
				break
			}
			msg := strings.ToLower(herr.Error())
			if !(strings.Contains(msg, "429") || strings.Contains(msg, "rate limit") || strings.Contains(msg, "too many requests")) {
				break
			}
			b.st.Logf("warn", "归集遇到 RPC 限流（429），30 秒后重试（第 %d 次）", attempt)
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			if ctx.Err() != nil {
				break
			}
		}
		if err := herr; err != nil {
			b.st.Logf("bad", "收集未完成：%v", err)
			b.set(func(pr *Progress) { pr.Step = "收尾中：刷新余额、写收益表" })
			b.finish()
			b.set(func(pr *Progress) { pr.Running = false; pr.Step = "收集未完成" })
			return
		}
		b.set(func(pr *Progress) { pr.Step = "收尾中：刷新余额、写收益表" })
		b.finish()
		b.set(func(pr *Progress) {
			pr.Running = false
			pr.Step = "收完"
		})
		b.mu.Lock()
		b.cancel = nil
		b.mu.Unlock()
	}()
	return nil
}

func (b *Batch) harvest(ctx context.Context, who []common.Address) error {
	if err := b.run.ks.requireLocalAccounts(who); err != nil {
		return err
	}
	sq, master, err := b.run.ready()
	if err != nil {
		b.st.Logf("bad", "%v", err)
		return err
	}
	total := new(big.Int)
	defer func() {
		b.set(func(pr *Progress) { pr.Harvested = fmtUnits(total) })
	}()
	pending := who
	for pass := 1; pass <= 5; pass++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.run.ks.Touch()
		before, berr := sq.Overview(ctx)
		var groupErr error
		batchNo := 0
		for group := range slices.Chunk(pending, harvestGroupSize) {
			batchNo++
			if groupErr = ctx.Err(); groupErr != nil {
				break
			}
			if err := b.harvestChunk(ctx, sq, master, group); err != nil {
				groupErr = err
				break
			}
			if jerr := sq.HarvestJiaziPages(ctx, master, group); jerr != nil && ctx.Err() == nil {
				b.st.Logf("warn", "本批影帝片酬补领失败（继续收其它号）：%v", jerr)
			}
		}
		after, aerr := sq.Overview(ctx)
		if berr == nil && aerr == nil && after.MasterWei.Cmp(before.MasterWei) > 0 {
			total.Add(total, new(big.Int).Sub(after.MasterWei, before.MasterWei))
		}
		if groupErr != nil {
			return fmt.Errorf("收集第 %d 趟第 %d 批失败：%w", pass, batchNo, groupErr)
		}
		b.st.Logf("ok", "收集第 %d 趟完成：累计进主号 %s", pass, fmtUnits(total))

		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		refreshErr := b.run.refresh(rctx, refreshBalancesOnly)
		cancel()
		if refreshErr != nil {
			return fmt.Errorf("交易已上链，但无法确认是否收干净：%w", refreshErr)
		}
		var left *big.Int
		pending, left, err = remainingHarvest(who, b.st.Snapshot().Rows)
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			b.st.Logf("ok", "收干净了，全部进主号")
			b.sweepGasAfterHarvest(ctx, who)
			return nil
		}
		if pass == 5 {
			break
		}
		b.st.Logf("", "还剩 %d 个账号可收 %s，下一趟只补收这些账号", len(pending), fmtUnits(left))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	b.sweepGasAfterHarvest(ctx, who)
	return fmt.Errorf("收了 5 趟还有剩，请等结算后继续收集")
}


// harvestChunk 归集一批地址；遇到 gas 超上限或链上回滚时自动二分重试（8→4→2→1）。
// 单个地址仍然失败时跳过并记日志，不影响其它账号归集。
func (b *Batch) harvestChunk(ctx context.Context, sq *Squad, master *Seat, group []common.Address) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rec, err := sq.HarvestSome(ctx, master, group)
	if err == nil {
		b.st.Logf("ok", "归集 %d 个地址（gas %d）", len(group), rec.GasUsed)
		return nil
	}
	if len(group) <= 1 {
		b.st.Logf("warn", "归集 %s 失败，已跳过（稍后可单独处理）：%v", short(group[0]), err)
		return nil
	}
	mid := len(group) / 2
	if gasTooHighErr(err) {
		b.st.Logf("", "本批 %d 个地址 gas 超过节点上限，自动拆成 %d + %d 重试", len(group), mid, len(group)-mid)
	} else {
		b.st.Logf("warn", "本批 %d 个地址归集被回滚，自动拆成 %d + %d 逐个排查", len(group), mid, len(group)-mid)
	}
	if e := b.harvestChunk(ctx, sq, master, group[:mid]); e != nil {
		return e
	}
	return b.harvestChunk(ctx, sq, master, group[mid:])
}

func gasTooHighErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, k := range []string{"gas required exceeds", "exceeds allowance", "gas limit too high", "gas limit", "too high", "cap"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}


// sweepGasAfterHarvest 归集完 DLGNS 后，把各号剩余的原生 POL 也转回主号。
// 内置在归集流程里，避免前端“第二步收 gas”在批量还没结束时被拒绝。
func (b *Batch) sweepGasAfterHarvest(ctx context.Context, _ []common.Address) {
	// 不只看本次参赛/勾选的号：整组所有本地账号都扫一遍，
	// 避免“没选中/不在参赛名单”的号把 gas 留在钱包里导致删不掉。
	seats := b.run.ks.Seats()
	addrs := make([]common.Address, 0, len(seats))
	for _, st := range seats {
		addrs = append(addrs, st.Address)
	}
	if err := b.run.SweepGas(ctx, addrs); err != nil {
		b.st.Logf("warn", "gas(POL) 归集失败（可稍后单独收）：%v", err)
	}
}

func remainingHarvest(selected []common.Address, rows []*Pulse) ([]common.Address, *big.Int, error) {
	ready := make(map[common.Address]*big.Int, len(rows))
	for _, row := range rows {
		ready[row.Who] = row.Ready
	}
	var pending []common.Address
	total := new(big.Int)
	for _, addr := range selected {
		amount := ready[addr]
		if amount == nil {
			return nil, nil, fmt.Errorf("缺少 %s 的刷新余额，无法确认是否收干净", short(addr))
		}
		if amount.Sign() > 0 {
			pending = append(pending, addr)
			total.Add(total, amount)
		}
	}
	return pending, total, nil
}

func (b *Batch) finish() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := b.run.Refresh(ctx); err != nil {
		b.st.Logf("warn", "余额刷新失败，页面保留上次快照：%v", err)
	}
	if rows := b.st.Snapshot().Rows; len(rows) > 0 {
		groupDir := filepath.Dir(b.run.ks.Path())
		if groupDir != "" {
			// 表格放在 data 同级目录（程序根目录），一组一份
			rootDir := filepath.Dir(filepath.Dir(groupDir))
			group := filepath.Base(groupDir)
			// 当日收入 = 未中奖励 + 邀请奖 + 影帝释放（规则口径，全部读链上接口）
			var accounts []common.Address
			for _, r := range rows {
				if r != nil {
					accounts = append(accounts, r.Who)
				}
			}
			ictx, icancel := context.WithTimeout(context.Background(), 180*time.Second)
			income, champs, ierr := b.run.chain.dailyRuleIncome(ictx, accounts)
			icancel()
			if ierr != nil {
				b.st.Logf("bad", "计算当日收入失败，本次不写收益表：%v", ierr)
				b.st.Idle()
				return
			}
			rewards := map[common.Address]*rewardInfo{}
			for _, a := range accounts {
				info := &rewardInfo{Total: new(big.Int), Champ: champs[a]}
				if v, ok := income[a]; ok && v != nil {
					info.Total.Set(v)
				}
				rewards[a] = info
			}
			cfg := b.run.Config()
			master := common.Address{}
			masterBal := new(big.Int)
			if m := b.run.ks.Master(); m != nil {
				master = m.Address
				bctx, bcancel := context.WithTimeout(context.Background(), 20*time.Second)
				if v, berr := b.run.chain.tokenBalance(bctx, cfg.Token, master); berr == nil && v != nil {
					masterBal = v
				} else if berr != nil {
					b.st.Logf("warn", "读取主号余额失败：%v", berr)
				}
				bcancel()
			}
			var werr error
			for attempt := 1; attempt <= 3; attempt++ {
				werr = appendRunStats(rootDir, group, rows, rewards, master, masterBal)
				if werr == nil {
					break
				}
				b.st.Logf("warn", "写收益表第 %d 次失败：%v", attempt, werr)
				time.Sleep(800 * time.Millisecond)
			}
			if werr != nil {
				b.st.Logf("warn", "写收益表失败：%v", werr)
			} else {
				b.st.Logf("ok", "已追加到 %s", filepath.Join(rootDir, "收益记录-"+group+".xlsx"))
				mctx, mcancel := context.WithTimeout(context.Background(), 20*time.Second)
				refreshMasterBalances(mctx, b.run.chain, rootDir)
				mcancel()
				if err := rebuildStatsFiles(rootDir); err != nil {
					b.st.Logf("warn", "重建总表失败：%v", err)
				}
			}
		}
	}
	b.st.Idle()
}
