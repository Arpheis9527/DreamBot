package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

// 本地 fork 测试时单个节点会慢一些，-rpc-only 会把这两个超时调大。
var (
	chainDialTimeout = 12 * time.Second
	chainCallTimeout = 10 * time.Second
)

type Chain struct {
	mu            sync.Mutex
	dialMu        sync.Mutex
	sendMu        sync.Mutex
	journalPath   string
	rpcs          []string
	cur           int
	c             *ethclient.Client
	chainID       int64
	gasPrice      *big.Int
	gasPriceFloor *big.Int
}

const (
	defaultGasPrice = 30_000_000_000
	txWait          = 3 * time.Minute
)

func NewChain(rpcs []string, chainID int64) *Chain {
	price := big.NewInt(defaultGasPrice)
	return &Chain{rpcs: rpcs, chainID: chainID, gasPrice: price, gasPriceFloor: new(big.Int).Set(price)}
}

func (c *Chain) SetGasPrice(wei *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gasPrice = new(big.Int).Set(wei)
	c.gasPriceFloor = new(big.Int).Set(wei)
}

func (c *Chain) GasPrice() *big.Int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return new(big.Int).Set(c.gasPrice)
}

// RefreshGasPrice 让发交易用的 gas 价跟上网关当前水平：
// 取 max(用户设定下限, 节点建议价 × 1.3)，并设一个上限防止异常天价。
// Polygon 的 base fee 会突然从几十 gwei 涨到几百 gwei，固定 30 gwei 会卡在内存池。
func (c *Chain) RefreshGasPrice(ctx context.Context) {
	var suggested *big.Int
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, e := cl.SuggestGasPrice(ctx)
		if e == nil {
			suggested = v
		}
		return e
	})
	if err != nil || suggested == nil || suggested.Sign() <= 0 {
		return
	}
	bump := new(big.Int).Mul(suggested, big.NewInt(13))
	bump.Div(bump, big.NewInt(10))
	capWei := new(big.Int).Mul(big.NewInt(5000), big.NewInt(1e9))
	if bump.Cmp(capWei) > 0 {
		bump = capWei
	}
	c.mu.Lock()
	if c.gasPriceFloor != nil && c.gasPriceFloor.Cmp(bump) > 0 {
		bump = new(big.Int).Set(c.gasPriceFloor)
	}
	c.gasPrice = bump
	c.mu.Unlock()
}

func (c *Chain) client(ctx context.Context) (*ethclient.Client, error) {
	c.dialMu.Lock()
	defer c.dialMu.Unlock()

	c.mu.Lock()
	if cl := c.c; cl != nil {
		c.mu.Unlock()
		return cl, nil
	}
	c.mu.Unlock()

	// 节点之间网络质量差异很大（有的会被墙），并发拨号、谁先通用谁。
	type dialResult struct {
		cl  *ethclient.Client
		idx int
		err error
	}
	results := make(chan dialResult, len(c.rpcs))
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	for i, endpoint := range c.rpcs {
		go func(i int, url string) {
			attemptCtx, attemptCancel := context.WithTimeout(dialCtx, chainDialTimeout)
			defer attemptCancel()
			cl, err := ethclient.DialContext(attemptCtx, url)
			if err != nil {
				results <- dialResult{err: err}
				return
			}
			id, err := cl.ChainID(attemptCtx)
			if err != nil {
				cl.Close()
				results <- dialResult{err: err}
				return
			}
			if id.Cmp(big.NewInt(c.chainID)) != 0 {
				cl.Close()
				results <- dialResult{err: fmt.Errorf("%s 的 chainId 是 %s，应该是 %d", url, id, c.chainID)}
				return
			}
			results <- dialResult{cl: cl, idx: i}
		}(i, endpoint)
	}

	var last error
	remaining := len(c.rpcs)
	for remaining > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-results:
			remaining--
			if r.cl == nil {
				last = r.err
				continue
			}
			// 关掉晚到的其它连接，避免泄漏
			go func(left int) {
				for j := 0; j < left; j++ {
					if late := <-results; late.cl != nil {
						late.cl.Close()
					}
				}
			}(remaining)
			cancel()
			c.mu.Lock()
			c.c, c.cur = r.cl, r.idx
			c.mu.Unlock()
			return r.cl, nil
		}
	}
	return nil, fmt.Errorf("所有节点都连不上或链不对：%w", last)
}

func (c *Chain) retry(ctx context.Context, fn func(context.Context, *ethclient.Client) error) error {
	var last error
	for attempt := 0; attempt < len(c.rpcs)*2; attempt++ {
		cl, err := c.client(ctx)
		if err != nil {
			return err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, chainCallTimeout)
		err = fn(attemptCtx, cl)
		cancel()
		if err == nil {
			return nil
		} else {
			last = err

			var unavailable *playUnavailable
			if errors.As(err, &unavailable) || isRevert(err) {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.mu.Lock()
		if c.c == cl {
			c.c.Close()
			c.c = nil
			c.cur = (c.cur + 1) % len(c.rpcs)
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return last
}

func (c *Chain) BlockNumber(ctx context.Context) (uint64, error) {
	var n uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.BlockNumber(ctx)
		n = v
		return err
	})
	return n, err
}

func (c *Chain) CodeAt(ctx context.Context, a common.Address) ([]byte, error) {
	var out []byte
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.CodeAt(ctx, a, nil)
		out = v
		return err
	})
	return out, err
}

func (c *Chain) PendingNonce(ctx context.Context, a common.Address) (uint64, error) {
	var n uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.PendingNonceAt(ctx, a)
		n = v
		return err
	})
	return n, err
}

// LatestNonce 返回链上已确认的 nonce（不含内存池）。
// 强制重新部署时用它：如果内存池里还有同 nonce 的旧交易，新交易会把它替换掉。
func (c *Chain) LatestNonce(ctx context.Context, a common.Address) (uint64, error) {
	var n uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.NonceAt(ctx, a, nil)
		n = v
		return err
	})
	return n, err
}

func (c *Chain) CallBatch(ctx context.Context, to common.Address, datas [][]byte) ([][]byte, []error) {
	return c.CallBatchAt(ctx, to, datas, "latest")
}

func (c *Chain) CallBatchAt(ctx context.Context, to common.Address, datas [][]byte, block string) ([][]byte, []error) {
	out := make([][]byte, len(datas))
	errs := make([]error, len(datas))
	reqs := make([]rpc.BatchElem, len(datas))
	results := make([]hexutil.Bytes, len(datas))
	for i, d := range datas {
		reqs[i] = rpc.BatchElem{
			Method: "eth_call",
			Args: []any{map[string]any{
				"to":   to,
				"data": hexutil.Bytes(d),
			}, block},
			Result: &results[i],
		}
	}
	c.readBatch(ctx, reqs)
	for i := range reqs {
		if reqs[i].Error != nil {
			errs[i] = reqs[i].Error
			continue
		}
		out[i] = results[i]
	}
	return out, errs
}

func (c *Chain) readBatch(ctx context.Context, reqs []rpc.BatchElem) {
	// 每批最多 10 个请求：drpc 等免费节点对批量大小有限制（超过 10 会直接 400），
	// 分批小一点在公共节点上更稳。
	for batch := range slices.Chunk(reqs, 10) {
		err := ctx.Err()
		if err == nil {
			err = c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
				return cl.Client().BatchCallContext(ctx, batch)
			})
		}
		if err != nil {
			for i := range batch {
				batch[i].Error = err
			}
		}
	}
}

func (c *Chain) Call(ctx context.Context, to common.Address, data []byte) ([]byte, error) {
	var out []byte
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.CallContract(ctx, ethereum.CallMsg{To: &to, Data: data}, nil)
		out = v
		return err
	})
	return out, err
}

func (c *Chain) Send(ctx context.Context, tx *types.Transaction) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	release, err := c.recordPending(ctx, tx)
	if err != nil {
		return err
	}
	defer release()
	if err := c.broadcast(ctx, tx); err != nil {
		// 广播都失败的交易不可能上链，不能让它一直拦截后续交易；
		// 打上失败标记后 cleared，用户可以重试。
		_ = c.markPendingFailed("broadcast-failed")
		return err
	}
	return nil
}

func (c *Chain) broadcast(ctx context.Context, tx *types.Transaction) error {
	return c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		err := cl.SendTransaction(ctx, tx)
		if err != nil && alreadyInFlight(err) {

			return nil
		}
		return err
	})
}

var errGasCapacity = errors.New("整批所需 Gas 超过单笔上限，请减少选择的账号")

// maxTxGasLimit 是 Polygon 节点对单笔交易 gas 的硬上限（cap: 33554432）。
// 区块 gasLimit 虽然更大（约 160M），但单笔超过这个值会在广播阶段被直接拒绝。
const maxTxGasLimit = 33_554_432

func (c *Chain) estimateCallGas(ctx context.Context, from, to common.Address, data []byte, floors ...uint64) (uint64, error) {
	var estimated uint64
	var head *types.Header
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var err error
		head, err = cl.HeaderByNumber(ctx, nil)
		if err != nil {
			return err
		}
		estimated, err = cl.EstimateGas(ctx, ethereum.CallMsg{From: from, To: &to, Data: data, GasPrice: c.GasPrice()})
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("整批交易预估失败，未广播：%w", explainCallError(err))
	}
	if estimated == 0 {
		return 0, fmt.Errorf("节点返回零 Gas 预估")
	}
	if estimated > head.GasLimit || estimated/5 > head.GasLimit-estimated {
		return 0, errGasCapacity
	}
	gas := estimated + estimated/5

	if len(floors) > 0 && gas < floors[0] {
		gas = floors[0]
	}
	if gas > maxTxGasLimit {
		return 0, errGasCapacity
	}
	if gas > head.GasLimit {
		return 0, errGasCapacity
	}
	return gas, nil
}

func (c *Chain) SendCall(ctx context.Context, from *Seat, to common.Address, data []byte, gas uint64, floors ...uint64) (*types.Receipt, error) {
	c.RefreshGasPrice(ctx)
	if gas == 0 {
		var err error
		gas, err = c.estimateCallGas(ctx, from.Address, to, data, floors...)
		if err != nil {
			return nil, err
		}
	}
	nonce, err := c.PendingNonce(ctx, from.Address)
	if err != nil {
		return nil, err
	}
	tx := types.NewTx(&types.LegacyTx{
		Nonce:    nonce,
		To:       &to,
		Value:    big.NewInt(0),
		Gas:      gas,
		GasPrice: c.GasPrice(),
		Data:     data,
	})
	signed, err := from.signTx(tx, types.NewEIP155Signer(big.NewInt(c.chainID)))
	if err != nil {
		return nil, err
	}
	if err := c.Send(ctx, signed); err != nil {
		return nil, err
	}

	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txWait)
	defer cancel()
	return c.WaitReceipt(wctx, signed.Hash())
}


// SendValue 从 from 地址发一笔原生币（用于给新号发 bind 用的 gas）。
func (c *Chain) SendValue(ctx context.Context, from *Seat, to common.Address, value *big.Int) (*types.Receipt, error) {
	if value == nil || value.Sign() <= 0 {
		return nil, fmt.Errorf("金额必须大于 0")
	}
	c.RefreshGasPrice(ctx)
	nonce, err := c.PendingNonce(ctx, from.Address)
	if err != nil {
		return nil, err
	}
	gas := uint64(21_000)
	if coded, cerr := c.hasCode(ctx, to); cerr == nil && coded {
		// 目标已委托到合约（EIP-7702）：转 POL 会执行合约 receive()，21000 gas 不够
		gas = 120_000
	}
	tx := types.NewTx(&types.LegacyTx{
		Nonce: nonce, To: &to, Value: value, Gas: gas, GasPrice: c.GasPrice(),
	})
	signed, err := from.signTx(tx, types.NewEIP155Signer(big.NewInt(c.chainID)))
	if err != nil {
		return nil, err
	}
	if err := c.Send(ctx, signed); err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txWait)
	defer cancel()
	return c.WaitReceipt(wctx, signed.Hash())
}


// SendValueFixed 用指定的 gasPrice 发原生币，保证 value = 余额 - 21000*price 时刚好清空。
func (c *Chain) SendValueFixed(ctx context.Context, from *Seat, to common.Address, value, price *big.Int) (*types.Receipt, error) {
	nonce, err := c.PendingNonce(ctx, from.Address)
	if err != nil {
		return nil, err
	}
	gas := uint64(21_000)
	if coded, cerr := c.hasCode(ctx, to); cerr == nil && coded {
		gas = 120_000
	}
	tx := types.NewTx(&types.LegacyTx{
		Nonce: nonce, To: &to, Value: value, Gas: gas, GasPrice: price,
	})
	signed, err := from.signTx(tx, types.NewEIP155Signer(big.NewInt(c.chainID)))
	if err != nil {
		return nil, err
	}
	if err := c.Send(ctx, signed); err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txWait)
	defer cancel()
	return c.WaitReceipt(wctx, signed.Hash())
}


// hasCode 判断地址上是否有代码（7702 委托的 EOA 也会有 0xef0100... 代码）。
// canReceiveNative 探测某个地址当前代码是否接受原生 POL 转入。
// 新 Squad 合约加了 receive()，委托状态下主号也能正常收 POL；旧合约没有 receive 会回滚。
func (c *Chain) canReceiveNative(ctx context.Context, to common.Address) bool {
	cl, err := c.client(ctx)
	if err != nil {
		return false
	}
	_, err = cl.CallContract(ctx, ethereum.CallMsg{From: common.Address{}, To: &to, Value: big.NewInt(1)}, nil)
	return err == nil
}

func (c *Chain) hasCode(ctx context.Context, who common.Address) (bool, error) {
	var out []byte
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		var e error
		out, e = cl.CodeAt(ctx, who, nil)
		return e
	})
	return len(out) > 0, err
}

func checkedReceipt(ctx context.Context, cl *ethclient.Client, hash common.Hash) (*types.Receipt, error) {
	rec, err := cl.TransactionReceipt(ctx, hash)
	if err == nil && (rec == nil || rec.TxHash != hash) {
		return nil, fmt.Errorf("节点回执与请求的交易 %s 不一致", hash)
	}
	return rec, err
}

func (c *Chain) WaitReceipt(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	deadline := time.Now().Add(txWait)
	for {
		var rec *types.Receipt
		err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
			r, err := checkedReceipt(ctx, cl, h)
			if err == ethereum.NotFound {
				return nil
			}
			if err != nil {
				return err
			}
			rec = r
			return nil
		})
		if err == nil && rec != nil {
			outcome := "confirmed"
			if rec.Status == 0 {
				outcome = "reverted"
			}
			if err := c.resolvePending(h, outcome); err != nil {
				return rec, fmt.Errorf("交易已上链，但保存回执状态失败：%w", err)
			}
			return rec, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("等回执超时（%s），交易可能还在队列里：%s", txWait, h.Hex())
		}
		wait := 500 * time.Millisecond
		if fastPlay != nil && *fastPlay {
			wait = 200 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func isRevert(err error) bool {
	m := err.Error()
	for _, k := range []string{
		"execution reverted", "revert", "gas required exceeds",
		"insufficient funds", "nonce too low", "already known",
		"invalid opcode", "out of gas",
	} {
		if containsFold(m, k) {
			return true
		}
	}
	return false
}

func alreadyInFlight(err error) bool {
	m := strings.ToLower(strings.TrimSpace(err.Error()))
	if m == "known transaction" || strings.HasPrefix(m, "known transaction:") {
		return true
	}
	for _, k := range []string{"already known", "already imported"} {
		if containsFold(m, k) {
			return true
		}
	}
	return false
}

func containsFold(s, sub string) bool {
	return sub != "" && strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}
