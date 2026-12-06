package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"os"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

type PendingTransaction struct {
	Raw      hexutil.Bytes  `json:"raw,omitempty"`
	Resolved bool           `json:"resolved"`
	Outcome  string         `json:"outcome,omitempty"`
	ChainID  int64          `json:"chainId"`
	Hash     common.Hash    `json:"hash"`
	From     common.Address `json:"from"`
	Nonce    uint64         `json:"nonce"`
	Create   bool           `json:"create,omitempty"`
	Created  time.Time      `json:"created"`
}

// IsCreate 判断这笔待确认交易是不是“创建合约”（to 为空）。
// 兼容没有 Create 字段的旧记录：直接解码原始交易判断。
func (p *PendingTransaction) IsCreate() bool {
	if p == nil {
		return false
	}
	if p.Create {
		return true
	}
	if len(p.Raw) == 0 {
		return false
	}
	var tx types.Transaction
	if err := tx.UnmarshalBinary(p.Raw); err != nil {
		return false
	}
	return tx.To() == nil
}

func (c *Chain) recordPending(ctx context.Context, tx *types.Transaction) (func(), error) {
	if c.journalPath == "" {
		return func() {}, nil
	}
	release, err := lockVault(c.journalPath)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (func(), error) { release(); return nil, err }
	if err := c.checkPending(ctx); err != nil {
		return fail(err)
	}
	from, err := types.Sender(types.LatestSignerForChainID(tx.ChainId()), tx)
	if err != nil {
		return fail(err)
	}
	raw, err := tx.MarshalBinary()
	if err != nil {
		return fail(err)
	}
	p := PendingTransaction{Raw: raw, ChainID: c.chainID, Hash: tx.Hash(), From: from, Nonce: tx.Nonce(), Create: tx.To() == nil, Created: time.Now()}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := atomicPrivateWrite(c.journalPath, data); err != nil {
		return fail(err)
	}
	return release, nil
}
func (c *Chain) pending() (*PendingTransaction, error) {
	if c.journalPath == "" {
		return nil, nil
	}
	b, err := readPrivateFile(c.journalPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p PendingTransaction
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("待确认交易记录损坏，禁止发送新交易：%w", err)
	}
	if p.ChainID != c.chainID || p.Hash == (common.Hash{}) {
		return nil, fmt.Errorf("待确认交易记录链或哈希无效")
	}
	return &p, nil
}
func (c *Chain) checkPending(ctx context.Context) error {
	p, err := c.pending()
	if err != nil {
		return err
	}
	if p == nil || p.Resolved {
		return nil
	}
	if c.healInvalidPending(ctx, p) {
		return nil
	}
	var rec *types.Receipt
	err = c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var err error
		rec, err = checkedReceipt(ctx, cl, p.Hash)
		if err == ethereum.NotFound {
			return nil
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("无法核对上一笔交易 %s：%w", p.Hash, err)
	}
	if rec == nil {
		return fmt.Errorf("上一笔交易尚未确认：%s（nonce %d）。已阻止重复发送；请先在浏览器核查，确认上链后重试", p.Hash, p.Nonce)
	}
	return nil
}

func (c *Chain) resolvePending(h common.Hash, outcome string) error {
	if c.journalPath == "" {
		return nil
	}
	release, err := lockVault(c.journalPath)
	if err != nil {
		return err
	}
	defer release()
	p, err := c.pending()
	if err != nil {
		return err
	}
	if p == nil || p.Hash != h {
		return nil
	}
	p.Resolved = true
	p.Outcome = outcome
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return atomicPrivateWrite(c.journalPath, data)
}

// markPendingFailed 把当前待确认记录标记为“已失败/已放弃”，解除对新交易的拦截。
// 调用方必须已经持有 journal 锁（Send/checkPending/RecoverPending 都持锁）。
func (c *Chain) markPendingFailed(outcome string) error {
	if c.journalPath == "" {
		return nil
	}
	p, err := c.pending()
	if err != nil || p == nil || p.Resolved {
		return err
	}
	p.Resolved = true
	p.Outcome = outcome
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return atomicPrivateWrite(c.journalPath, data)
}

// healInvalidPending 检查待确认交易本身是否合法；gas 超过当前区块上限的交易
// 永远不会被打包（节点在广播阶段就会拒绝），留着只会一直拦截新交易，直接清掉。
func (c *Chain) healInvalidPending(ctx context.Context, p *PendingTransaction) bool {
	if p == nil || len(p.Raw) == 0 {
		return false
	}
	var tx types.Transaction
	if err := tx.UnmarshalBinary(p.Raw); err != nil {
		return false
	}
	var head *types.Header
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var e error
		head, e = cl.HeaderByNumber(ctx, nil)
		return e
	})
	if err != nil || head == nil || head.GasLimit == 0 {
		return false
	}
	// Polygon 单笔交易 gas 有硬上限（33,554,432）；超过它的交易在广播阶段
	// 就会被节点拒绝，永远不会上链，必须先清掉，否则一直拦截新交易。
	if tx.Gas() > maxTxGasLimit {
		if c.markPendingFailed("invalid-gas") == nil {
			log.Printf("已清除一笔 gas 超过单笔上限的待确认记录（nonce %d，gas %d > %d）", tx.Nonce(), tx.Gas(), maxTxGasLimit)
		}
		return true
	}
	return false
}

func (c *Chain) RecoverPending(ctx context.Context) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	release, err := lockVault(c.journalPath)
	if err != nil {
		return err
	}
	defer release()
	p, err := c.pending()
	if err != nil {
		return err
	}
	if p == nil || p.Resolved {
		return nil
	}
	if c.healInvalidPending(ctx, p) {
		return nil
	}
	var receipt *types.Receipt
	var nonce uint64
	err = c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var err error
		receipt, err = checkedReceipt(ctx, cl, p.Hash)
		if err != nil && err != ethereum.NotFound {
			return err
		}
		nonce, err = cl.NonceAt(ctx, p.From, nil)
		return err
	})
	if err != nil {
		return err
	}
	if receipt != nil || nonce > p.Nonce {
		p.Resolved = true
		p.Outcome = "confirmed"
		if receipt == nil {
			p.Outcome = "nonce-consumed"
		} else if receipt.Status == 0 {
			p.Outcome = "reverted"
		}
		data, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return err
		}
		if err := atomicPrivateWrite(c.journalPath, data); err != nil {
			return err
		}
		if receipt == nil {
			return fmt.Errorf("原交易 nonce 已被其他交易消费。已解除等待，请核对链上状态后重新操作")
		}
		if receipt.Status == 0 {
			return fmt.Errorf("原交易已回滚，等待已解除；请检查原因后重试")
		}
		return nil
	}
	var tx types.Transaction
	if err := tx.UnmarshalBinary(p.Raw); err != nil {
		return fmt.Errorf("原交易数据损坏：%w", err)
	}
	from, err := types.Sender(types.LatestSignerForChainID(tx.ChainId()), &tx)
	if err != nil || tx.Hash() != p.Hash || from != p.From || tx.Nonce() != p.Nonce || tx.ChainId().Int64() != c.chainID {
		return fmt.Errorf("原交易数据校验失败")
	}
	if err := c.broadcast(ctx, &tx); err != nil {
		return err
	}
	return fmt.Errorf("已重发同一笔交易 %s；等待上链后再次检查", p.Hash)
}

// SpeedUpPending 用同一个 nonce 重签一笔 gas 更高的“替换交易”，
// 把卡在内存池里的部署/调用交易顶上去。
// 返回：新交易哈希、会部署到的合约地址（普通调用时为零地址）、新 gas price。
func (c *Chain) SpeedUpPending(ctx context.Context, seat *Seat) (common.Hash, common.Address, *big.Int, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.journalPath == "" {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("没有待确认交易记录")
	}
	release, err := lockVault(c.journalPath)
	if err != nil {
		return common.Hash{}, common.Address{}, nil, err
	}
	defer release()

	p, err := c.pending()
	if err != nil {
		return common.Hash{}, common.Address{}, nil, err
	}
	if p == nil || p.Resolved {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("当前没有卡住的待确认交易")
	}
	var old types.Transaction
	if err := old.UnmarshalBinary(p.Raw); err != nil {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("原交易数据损坏：%w", err)
	}
	from, err := types.Sender(types.LatestSignerForChainID(old.ChainId()), &old)
	if err != nil || from != p.From || old.Nonce() != p.Nonce {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("原交易数据校验失败")
	}
	if seat == nil || seat.Address != from {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("只能用原交易的主号来加速")
	}

	c.RefreshGasPrice(ctx)
	price := c.GasPrice()
	oldPrice := old.GasPrice()
	if oldPrice == nil {
		oldPrice = big.NewInt(0)
	}
	double := new(big.Int).Mul(oldPrice, big.NewInt(2))
	if double.Cmp(price) > 0 {
		price = double
	}
	if oldPrice.Sign() > 0 && price.Cmp(oldPrice) <= 0 {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("网络建议 gas 价没有高于原交易，暂时不用加速；稍后重试")
	}

	newTx := types.NewTx(&types.LegacyTx{
		Nonce:    old.Nonce(),
		To:       old.To(),
		Value:    old.Value(),
		Gas:      old.Gas(),
		GasPrice: price,
		Data:     old.Data(),
	})
	signed, err := seat.signTx(newTx, types.NewEIP155Signer(big.NewInt(c.chainID)))
	if err != nil {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("重签交易失败：%w", err)
	}
	if err := c.broadcast(ctx, signed); err != nil {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("替换交易广播失败：%w", err)
	}

	raw, err := signed.MarshalBinary()
	if err != nil {
		return common.Hash{}, common.Address{}, nil, err
	}
	p.Raw = raw
	p.Hash = signed.Hash()
	p.Created = time.Now()
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return common.Hash{}, common.Address{}, nil, err
	}
	if err := atomicPrivateWrite(c.journalPath, data); err != nil {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("替换交易已广播，但记录保存失败：%w", err)
	}

	var contract common.Address
	if old.To() == nil {
		contract = crypto.CreateAddress(from, old.Nonce())
	}
	return signed.Hash(), contract, price, nil
}

// CancelPending 用同一 nonce 发一笔 0 值转账（到黑洞地址）来“撤回”卡住的交易：
// 这笔替换交易上链后，原交易被丢弃、nonce 被消耗，后续交易可以继续。
func (c *Chain) CancelPending(ctx context.Context, seat *Seat) (common.Hash, *big.Int, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.journalPath == "" {
		return common.Hash{}, nil, fmt.Errorf("没有待确认交易记录")
	}
	release, err := lockVault(c.journalPath)
	if err != nil {
		return common.Hash{}, nil, err
	}
	defer release()
	p, err := c.pending()
	if err != nil {
		return common.Hash{}, nil, err
	}
	if p == nil || p.Resolved {
		return common.Hash{}, nil, fmt.Errorf("当前没有卡住的待确认交易")
	}
	var old types.Transaction
	if err := old.UnmarshalBinary(p.Raw); err != nil {
		return common.Hash{}, nil, fmt.Errorf("原交易数据损坏：%w", err)
	}
	from, err := types.Sender(types.LatestSignerForChainID(old.ChainId()), &old)
	if err != nil || from != p.From || old.Nonce() != p.Nonce {
		return common.Hash{}, nil, fmt.Errorf("原交易数据校验失败")
	}
	if seat == nil || seat.Address != from {
		return common.Hash{}, nil, fmt.Errorf("只能用原交易的主号来撤回")
	}

	c.RefreshGasPrice(ctx)
	price := c.GasPrice()
	oldPrice := old.GasPrice()
	if oldPrice == nil {
		oldPrice = big.NewInt(0)
	}
	double := new(big.Int).Mul(oldPrice, big.NewInt(2))
	if double.Cmp(price) > 0 {
		price = double
	}

	dead := common.HexToAddress("0x000000000000000000000000000000000000dEaD")
	cancel := types.NewTx(&types.LegacyTx{
		Nonce:    old.Nonce(),
		To:       &dead,
		Value:    big.NewInt(0),
		Gas:      21000,
		GasPrice: price,
	})
	signed, err := seat.signTx(cancel, types.NewEIP155Signer(big.NewInt(c.chainID)))
	if err != nil {
		return common.Hash{}, nil, fmt.Errorf("重签撤回交易失败：%w", err)
	}
	if err := c.broadcast(ctx, signed); err != nil {
		return common.Hash{}, nil, fmt.Errorf("撤回交易广播失败：%w", err)
	}
	raw, err := signed.MarshalBinary()
	if err != nil {
		return common.Hash{}, nil, err
	}
	p.Raw = raw
	p.Hash = signed.Hash()
	p.Create = false
	p.Created = time.Now()
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return common.Hash{}, nil, err
	}
	if err := atomicPrivateWrite(c.journalPath, data); err != nil {
		return common.Hash{}, nil, fmt.Errorf("撤回交易已广播，但记录保存失败：%w", err)
	}
	return signed.Hash(), price, nil
}
