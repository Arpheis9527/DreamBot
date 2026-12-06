package main

import (
	"context"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

var transferTopic = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

type rewardInfo struct {
	Total *big.Int
	Champ uint64
}

// readChamp 读 Arena.jiaziCount：每拿到一次影帝就有一条“片酬”记录，
// 所以条数就是累计影帝次数（取代旧链的 playerSummary）。
func (c *Chain) readChamp(ctx context.Context, arena, who common.Address) (uint64, error) {
	sel := crypto.Keccak256([]byte("jiaziCount(address)"))[:4]
	data := append(append([]byte{}, sel...), common.LeftPadBytes(who.Bytes(), 32)...)
	var out []byte
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var err error
		to := arena
		out, err = cl.CallContract(ctx, ethereum.CallMsg{To: &to, Data: data}, nil)
		return err
	})
	if err != nil {
		return 0, err
	}
	if len(out) < 32 {
		return 0, nil
	}
	return new(big.Int).SetBytes(out[:32]).Uint64(), nil
}

// tokenBalance 读 ERC20 余额。
func (c *Chain) tokenBalance(ctx context.Context, token, who common.Address) (*big.Int, error) {
	sel := crypto.Keccak256([]byte("balanceOf(address)"))[:4]
	data := append(append([]byte{}, sel...), common.LeftPadBytes(who.Bytes(), 32)...)
	var out []byte
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var err error
		to := token
		out, err = cl.CallContract(ctx, ethereum.CallMsg{To: &to, Data: data}, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(out), nil
}

var transferSig = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

// dailyArenaIncome 统计当天每个账号与游戏之间的净 DLGNS：
// 收入 = Arena/Lineage 当天转入账号的零头（扣掉 100 倍数本金，保留彩头/影帝片酬/师徒）。
// 本金/彩头/师徒/影帝片酬都在这些转账里，不再按 100 取零头。
func (c *Chain) dailyArenaIncome(ctx context.Context, token, arena, lineage common.Address, who []common.Address, fromBlock, toBlock uint64) (map[common.Address]*big.Int, error) {
	set := map[common.Address]bool{}
	for _, a := range who {
		set[a] = true
	}
	out := map[common.Address]*big.Int{}
	hundred := new(big.Int).Mul(big.NewInt(100), big.NewInt(1e18))
	const chunk = 5000
	for start := fromBlock; start <= toBlock; start += chunk {
		end := start + chunk - 1
		if end > toBlock {
			end = toBlock
		}
		var logs []types.Log
		err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
			var err error
			logs, err = cl.FilterLogs(ctx, ethereum.FilterQuery{
				FromBlock: new(big.Int).SetUint64(start), ToBlock: new(big.Int).SetUint64(end),
				Addresses: []common.Address{token},
				Topics:    [][]common.Hash{{transferSig}},
			})
			return err
		})
		if err != nil {
			return nil, err
		}
		for _, lg := range logs {
			if len(lg.Topics) < 3 || len(lg.Data) < 32 {
				continue
			}
			from := common.BytesToAddress(lg.Topics[1].Bytes())
			to := common.BytesToAddress(lg.Topics[2].Bytes())
			amt := new(big.Int).SetBytes(lg.Data[:32])
			if set[to] && (from == arena || from == lineage) {
				if amt.Cmp(hundred) >= 0 {
					amt = new(big.Int).Mod(amt, hundred)
				}
				if amt.Sign() > 0 {
					if out[to] == nil {
						out[to] = new(big.Int)
					}
					out[to].Add(out[to], amt)
				}
			}
		}
	}
	return out, nil
}

// dayStartBlock 用当前区块号和本地时间估算今天 0 点（UTC+8）的区块号（链约 1 秒一块）。
func dayStartBlock(head uint64) uint64 {
	now := time.Now()
	loc := time.FixedZone("CST", 8*3600)
	local := now.In(loc)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	secs := uint64(now.Sub(midnight).Seconds())
	if secs >= head {
		return 0
	}
	return head - secs
}

// headNumber 当前区块号。
func (c *Chain) headNumber(ctx context.Context) (uint64, error) {
	var n uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var err error
		n, err = cl.BlockNumber(ctx)
		return err
	})
	return n, err
}
