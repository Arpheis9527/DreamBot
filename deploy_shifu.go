package main

import (
	"context"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// 部署时默认星探 = 当前组主号（团队业绩进主号）。
// 如果主号自己还没有绑定上级（未激活），先把主号绑到 GENESIS，这样主号才能作为别人的星探。
var (
	masterOfSel = crypto.Keccak256([]byte("masterOf(address)"))[:4]
	bindSel     = crypto.Keccak256([]byte("bind(address)"))[:4]
)

func (c *Chain) arenaMasterOf(ctx context.Context, who common.Address) (common.Address, error) {
	data := append(append([]byte{}, masterOfSel...), common.LeftPadBytes(who.Bytes(), 32)...)
	out, err := c.Call(ctx, Mainnet.Arena, data)
	if err != nil {
		return common.Address{}, err
	}
	if len(out) < 32 {
		return common.Address{}, fmt.Errorf("masterOf 返回为空")
	}
	return common.BytesToAddress(out[:32]), nil
}

// EnsureMasterActivated 保证主号已经绑定过上级（激活），可以直接当星探用。
func (r *Runner) EnsureMasterActivated(ctx context.Context) error {
	master := r.ks.Master()
	if master == nil {
		return fmt.Errorf("密钥库里没有主号，先导入主号")
	}
	parent, err := r.chain.arenaMasterOf(ctx, master.Address)
	if err != nil {
		return fmt.Errorf("读取主号绑定状态失败：%w", err)
	}
	if parent != (common.Address{}) {
		return nil
	}
	// 没有明确授权时不自动绑定主号（不默认绑 GENESIS），只提示。
	if !r.settings.Get().AutoBindToMaster {
		return fmt.Errorf("主号 %s 还没有绑定推荐关系（星探/上级）。未授权自动绑定：请先在“设置→参赛设置”勾选“允许自动绑定主号”，或先手动绑定主号后再部署/开跑",
			short(master.Address))
	}
	r.st.Logf("", "主号还没有绑定上级，先绑定到 GENESIS 激活（否则不能当星探）")
	data := append(append([]byte{}, bindSel...), common.LeftPadBytes(genesisShifu.Bytes(), 32)...)
	rec, err := r.chain.SendCall(ctx, master, Mainnet.Arena, data, 80_000)
	if err != nil {
		return fmt.Errorf("主号绑定 GENESIS 失败：%w", err)
	}
	if rec.Status == 0 {
		return fmt.Errorf("主号绑定 GENESIS 的交易被回滚：%s", rec.TxHash.Hex())
	}
	r.st.Logf("ok", "主号已绑定 GENESIS（gas %d），现在可以当星探了", rec.GasUsed)
	return nil
}

type BindingMismatch struct {
	Address string `json:"address"`
	Bound   string `json:"bound,omitempty"`
	Label   string `json:"label,omitempty"`
}

// arenaMasterOfBatch 批量读取 masterOf。
func (c *Chain) arenaMasterOfBatch(ctx context.Context, who []common.Address) (map[common.Address]common.Address, error) {
	out := make(map[common.Address]common.Address, len(who))
	datas := make([][]byte, len(who))
	for i, a := range who {
		datas[i] = append(append([]byte{}, masterOfSel...), common.LeftPadBytes(a.Bytes(), 32)...)
	}
	raws, errs := c.CallBatchAt(ctx, Mainnet.Arena, datas, "latest")
	for i, a := range who {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if len(raws[i]) < 32 {
			out[a] = common.Address{}
			continue
		}
		out[a] = common.BytesToAddress(raws[i][:32])
	}
	return out, nil
}

// VerifyMasterBindings 检查本组所有成员是否都绑定到当前组主号。
func (r *Runner) VerifyMasterBindings(ctx context.Context) (string, []BindingMismatch, error) {
	cfg := r.Config()
	if cfg == nil {
		return "", nil, fmt.Errorf("还没连上合约")
	}
	master := r.ks.Master()
	if master == nil {
		return "", nil, fmt.Errorf("密钥库里没有主号")
	}
	var addrs []common.Address
	labels := map[common.Address]string{}
	for _, s := range r.ks.Seats() {
		if s.Address == master.Address {
			continue
		}
		addrs = append(addrs, s.Address)
		labels[s.Address] = s.Label
	}
	bounds, err := r.chain.arenaMasterOfBatch(ctx, addrs)
	if err != nil {
		return master.Address.Hex(), nil, fmt.Errorf("读取绑定关系失败：%w", err)
	}
	var mism []BindingMismatch
	for _, a := range addrs {
		b := bounds[a]
		if b == master.Address {
			continue
		}
		bound := ""
		if b != (common.Address{}) {
			bound = b.Hex()
		}
		mism = append(mism, BindingMismatch{Address: a.Hex(), Bound: bound, Label: labels[a]})
	}
	return master.Address.Hex(), mism, nil
}
