package main

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

var settlementABI = func() abi.ABI {
	a, err := abi.JSON(strings.NewReader(`[
 {"type":"function","name":"playerHistoryLatest","inputs":[{"type":"address"},{"type":"uint256"}],"outputs":[{"name":"rows","type":"tuple[]","components":[{"name":"roundId","type":"uint256"},{"name":"timestamp","type":"uint256"},{"name":"seat","type":"uint256"},{"name":"settled","type":"bool"},{"name":"won","type":"bool"},{"name":"jiaziAdvanced","type":"bool"},{"name":"champion","type":"address"},{"name":"payout","type":"uint256"}]},{"type":"uint256"}]},
 {"type":"function","name":"roundInfo","inputs":[{"type":"uint256"}],"outputs":[{"type":"tuple","components":[{"name":"state","type":"uint8"},{"name":"seatCount","type":"uint256"},{"name":"sealedBlock","type":"uint256"},{"name":"champion","type":"address"},{"name":"championSeat","type":"uint256"},{"name":"rosterHash","type":"bytes32"},{"name":"lockedEntropy","type":"bytes32"}]}]}
 ]`))
	if err != nil {
		panic(err)
	}
	return a
}()

type battleStatus struct {
	RoundId, Timestamp, Seat    *big.Int
	Settled, Won, JiaziAdvanced bool
	Champion                    common.Address
	Payout                      *big.Int
}

type roundStatus struct {
	State                     uint8
	SeatCount, SealedBlock    *big.Int
	Champion                  common.Address
	ChampionSeat              *big.Int
	RosterHash, LockedEntropy [32]byte
}

// readSettlement 在 Drama 链上没有 playerHistoryLatest / 独立裁决记录接口。
// 是否在局内已经由 isSeated 读进 ArenaProgress；Drama 的收益可以攒着一起领，
// 不会阻止继续入场，所以这里不再请求额外接口，也不把 claimable 当成等待条件。
func (s *Squad) readSettlement(ctx context.Context, arena common.Address, who []common.Address, tag string, p *ArenaProgress) error {
	p.PendingRounds = map[uint64]roundStatus{}
	return nil
}

func readyPlayers(p *ArenaProgress, who []common.Address, goals map[common.Address]uint64, single bool) (eligible []common.Address, remaining int, reason string) {
	var seated []common.Address
	var reasons []string
	for _, a := range who {
		v := p.Players[a]
		if v.Matches >= goals[a] {
			continue
		}
		remaining++
		if v.Seated {
			seated = append(seated, a)
			if r, ok := p.PendingRounds[v.LastRound]; ok {
				reasons = append(reasons, fmt.Sprintf("%s 第 %d 局等待凑满 24 席（%s/24）", short(a), v.LastRound, r.SeatCount))
			} else {
				reasons = append(reasons, fmt.Sprintf("%s 在局内，等待本局封盘结算", short(a)))
			}
			continue
		}
		if v.Pending && !single {
			r := p.PendingRounds[v.LastRound]
			mature := r.State == 2 && (r.LockedEntropy != ([32]byte{}) || (r.SealedBlock.IsUint64() && p.Block >= r.SealedBlock.Uint64() && p.Block-r.SealedBlock.Uint64() >= 2))
			if !mature {
				reasons = append(reasons, fmt.Sprintf("%s 第 %d 局等待封盘区块 %s + 2", short(a), v.LastRound, r.SealedBlock))
				continue
			}
		}
		eligible = append(eligible, a)
	}
	canAdvance := false
	if r, ok := p.PendingRounds[p.Round]; ok && r.State == 1 && r.SeatCount != nil && r.SeatCount.IsUint64() {
		seats := r.SeatCount.Uint64()
		canAdvance = seats > 0 && seats < 24 && uint64(len(eligible)) >= 24-seats
	}
	if len(eligible) > 0 && (single || canAdvance) {
		eligible = append(eligible, seated...)
	}
	if len(reasons) > 0 {
		reason = reasons[0]
		if len(reasons) > 1 {
			reason += fmt.Sprintf("；另 %d 个账号等待", len(reasons)-1)
		}
	}
	return
}

func (b *Batch) awaitArenaChange(ctx context.Context, sq *Squad, arena common.Address, who []common.Address, current *ArenaProgress, timeout time.Duration, settlement bool) (*ArenaProgress, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	waited := 0
	for {
		select {
		case <-waitCtx.Done():
			return nil, fmt.Errorf("等待入场条件结束：%w", waitCtx.Err())
		case <-ticker.C:
		}
		if b.run.ks != nil {
			b.run.ks.Touch()
		}
		waited++
		if waited%20 == 0 {
			rctx, rcancel := context.WithTimeout(waitCtx, 25*time.Second)
			_ = b.run.refresh(rctx, refreshIdle)
			rcancel()
		}
		block, err := sq.chain.BlockNumber(waitCtx)
		if err != nil {
			return nil, err
		}
		if block < current.Block {
			return nil, fmt.Errorf("节点区块落后，停止等待")
		}
		if block == current.Block {
			continue
		}
		return sq.arenaProgress(waitCtx, arena, who, settlement, block)
	}
}
