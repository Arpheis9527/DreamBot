package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
)

type Runner struct {
	refreshMu   sync.Mutex
	lastHead    *types.Header
	lastSeats   []VaultMeta
	lastDetails time.Time
	detailsHead common.Hash
	settings    *SettingsStore
	mu          sync.Mutex
	chain       *Chain
	ks          *Keystore
	st          *State

	squad *Squad
	cfg   *Config

	champMu sync.Mutex
	champ   ChampionInfo
}

func NewRunner(c *Chain, ks *Keystore, st *State) *Runner {
	return &Runner{chain: c, ks: ks, st: st}
}

func (r *Runner) Attach(ctx context.Context, addr common.Address) error {
	return r.attach(ctx, addr, common.Address{})
}

func (r *Runner) attach(ctx context.Context, addr, expectedShifu common.Address) error {
	code, err := r.chain.CodeAt(ctx, addr)
	if err != nil {
		return err
	}
	if len(code) == 0 {
		return fmt.Errorf("%s 上没有合约", addr.Hex())
	}
	master := r.ks.Master()
	if master == nil {
		return fmt.Errorf("密钥文件里没有主号 —— 先导入主号再连合约")
	}

	sq, err := NewSquad(r.chain, addr, master.Address)
	if err != nil {
		return err
	}
	cfg, err := sq.Config(ctx)
	if err != nil {
		return fmt.Errorf("读合约配置失败 —— 这个地址可能不是本程序的合约: %w", err)
	}

	if expectedShifu != (common.Address{}) && cfg.Shifu != expectedShifu {
		return fmt.Errorf("合约星探与本次部署参数不一致")
	}
	// 防调包：同一个账号组上次连接的合约星探，如果和这次不一样，拒绝连接。
	// 确实要换星探/换合约时，用 -allow-new-shifu 启动一次。
	if expectedShifu == (common.Address{}) && !allowNewShifu && r.settings != nil {
		if saved := r.settings.Get().Shifu; saved != "" && !strings.EqualFold(saved, cfg.Shifu.Hex()) {
			return fmt.Errorf("合约星探是 %s，与上次记录的 %s 不一致，已拒绝连接。确认要换的话，加 -allow-new-shifu 重新启动", cfg.Shifu.Hex(), saved)
		}
	}
	if err := verifySquadCode(code, cfg, addr, master.Address); err != nil {
		return err
	}

	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	r.lastHead = nil
	r.detailsHead = common.Hash{}
	r.lastDetails = time.Time{}
	r.mu.Lock()
	r.squad, r.cfg = sq, cfg
	r.mu.Unlock()
	label := Mainnet.Label
	r.st.Set(func(v *View) {
		v.Mandates, v.TodayWins, v.Rows, v.Overview = nil, nil, nil, nil
		v.BalancesUpdated, v.DetailsUpdated = "", ""
		v.BalanceError, v.MandateError, v.TodayError, v.ChampionshipsError = "", "", "", ""
		v.MasterChampionships = nil
		v.Contract = addr.Hex()
		v.Config = cfg
		v.Net = label
		v.Delegations = nil
		v.DelegationError = ""
		v.MasterReady = false
	})
	r.st.Logf("ok", "已连上【%s】合约 %s", label, short(addr))
	return nil
}

func (r *Runner) Squad() *Squad {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.squad
}

// Detach 切换账号组时清掉旧合约连接，避免把上一组的合约带到新组。
func (r *Runner) Detach() {
	r.mu.Lock()
	r.squad = nil
	r.cfg = nil
	r.mu.Unlock()
}

func (r *Runner) Config() *Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

func (r *Runner) Deploy(ctx context.Context, shifu common.Address) (common.Address, error) {
	master := r.ks.Master()
	if master == nil {
		return common.Address{}, fmt.Errorf("还没有导入主号")
	}
	net := Mainnet
	if shifu == (common.Address{}) {
		return common.Address{}, fmt.Errorf("星探地址不能为空")
	}
	if err := validateShifu(ctx, r.chain, shifu); err != nil {
		return common.Address{}, err
	}
	r.st.Logf("warn", "在【%s】部署，星探 %s —— 绑定星探永久不可改", net.Label, shifu.Hex())
	addr, err := DeploySquad(ctx, r.chain, master, net, shifu)
	if err != nil {
		return common.Address{}, err
	}
	r.st.Logf("ok", "合约部署在 %s", addr.Hex())
	if err := r.attach(ctx, addr, shifu); err != nil {
		return addr, err
	}
	return addr, nil
}

type refreshMode int

const (
	refreshFull refreshMode = iota
	refreshIdle
	refreshBalancesOnly
)

func (r *Runner) Refresh(ctx context.Context) error { return r.refresh(ctx, refreshFull) }

func (r *Runner) refresh(ctx context.Context, mode refreshMode) (err error) {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	balancesPublished := false
	defer func() {
		if err != nil && !balancesPublished && !errors.Is(err, context.Canceled) {
			r.st.Set(func(v *View) { v.BalanceError = err.Error() })
		}
	}()
	sq, cfg, master := r.Squad(), r.Config(), r.ks.Master()
	if sq == nil || cfg == nil || master == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	head, err := r.chain.header(ctx, nil)
	if err != nil {
		return err
	}
	prev := r.st.Snapshot()
	seats := r.ks.Meta()
	seatsChanged := !slices.Equal(seats, r.lastSeats)
	resetDaily := r.lastHead == nil || beijingDay(r.lastHead.Time) != beijingDay(head.Time)
	full := mode == refreshFull || (mode == refreshIdle && (seatsChanged || resetDaily || time.Since(r.lastDetails) >= 3*time.Minute))
	if !seatsChanged && !resetDaily && prev.BalanceError == "" && r.lastHead.Hash() == head.Hash() && (!full || r.detailsHead == head.Hash()) {
		return nil
	}
	tag := hexutil.EncodeBig(head.Number)
	var wallets []common.Address
	var extra []rpc.BatchElem
	var canonical *types.Header
	if full {
		for _, seat := range seats {
			wallets = append(wallets, common.HexToAddress(seat.Address))
		}
		if first := sq.daily.first; first != nil && beijingDay(first.Time) == beijingDay(head.Time) {
			extra = append(extra, rpc.BatchElem{Method: "eth_getBlockByNumber", Args: []any{hexutil.EncodeBig(first.Number), false}, Result: &canonical})
		}
	}
	live, err := sq.dashboardAt(ctx, tag, seats, prev, full, extra)
	if err != nil {
		if ctx.Err() == context.Canceled {
			return ctx.Err()
		}
		if live.delegations == nil {
			r.st.Set(func(v *View) {
				v.Delegations = nil
				v.DelegationError = err.Error()
				v.MasterReady = false
			})
			r.lastDetails = time.Time{}
			r.detailsHead = common.Hash{}
		}
		return err
	}
	old := make(map[common.Address]*Pulse, len(prev.Rows))
	for _, row := range prev.Rows {
		old[row.Who] = row
	}
	for _, row := range live.rows {
		if previous := old[row.Who]; previous != nil {
			row.Championships = previous.Championships
			if !resetDaily {
				row.TodayWins = previous.TodayWins
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.st.Set(func(v *View) {
		v.Block = head.Number.Uint64()
		v.MasterReady = live.masterReady
		v.Delegations = live.delegations
		v.DelegationError = ""
		v.Overview = live.overview
		v.Rows = live.rows
		v.BalancesUpdated = time.Now().Format("15:04:05")
		v.BalanceError = ""
		v.GasPrice = r.chain.GasPrice().String()
		if resetDaily {
			v.TodayWins = nil
		}
	})
	r.lastHead = head
	r.lastSeats = seats
	if seatsChanged {
		r.detailsHead = common.Hash{}
		r.lastDetails = time.Time{}
	}
	balancesPublished = true
	if !full {
		return nil
	}
	// DreamBot（Polygon 影帝评选）：没有影帝称号/影帝分红。
	// 直接读 Arena.jiaziCount 作为“累计影帝次数”，再算今日新增。
	counts := make(map[common.Address]uint64, len(wallets))
	var countsErr error
	for _, a := range wallets {
		out, err := sq.readExtra(ctx, Mainnet.Arena, "jiaziCount", a)
		if err != nil {
			countsErr = err
			continue
		}
		if v, ok := out[0].(*big.Int); ok {
			counts[a] = v.Uint64()
		}
	}
	results, dailyErr := sq.dailyWins(ctx, head, cfg.Arena, wallets, counts, canonical)
	var today *uint64
	if dailyErr == nil {
		var total uint64
		for _, addr := range wallets {
			total += results[addr]
		}
		today = &total
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.lastDetails = time.Now()
	r.detailsHead = common.Hash{}
	if countsErr == nil && dailyErr == nil {
		r.detailsHead = head.Hash()
	}
	// Snapshots already served to the frontend may still reference live.rows.
	rows := make([]*Pulse, len(live.rows))
	for i, base := range live.rows {
		row := *base
		row.Championships = nil
		row.TodayWins = nil
		if wins, ok := counts[row.Who]; ok {
			n := strconv.FormatUint(wins, 10)
			row.Championships = &n
		}
		if n, ok := results[row.Who]; ok {
			row.TodayWins = &n
		}
		rows[i] = &row
	}
	r.st.Set(func(v *View) {
		v.DetailsUpdated = r.lastDetails.Format("15:04:05")
		v.TodayWins = today
		v.TodayError = ""
		if dailyErr != nil {
			v.TodayError = dailyErr.Error()
		}
		v.Mandates = nil
		v.MandateError = ""
		v.MasterChampionships = nil
		if wins, ok := counts[master.Address]; ok {
			n := strconv.FormatUint(wins, 10)
			v.MasterChampionships = &n
		}
		v.ChampionshipsError = ""
		if countsErr != nil {
			v.ChampionshipsError = countsErr.Error()
		}
		v.Rows = rows
	})
	return nil
}

func (r *Runner) PlayOne(ctx context.Context, who common.Address) error {
	if err := r.ks.requireLocalAccounts([]common.Address{who}); err != nil {
		return err
	}
	if r.settings != nil && !r.settings.Get().MasterPlays {
		if master := r.ks.Master(); master != nil && master.Address == who {
			return fmt.Errorf("设置已关闭主号参赛")
		}
	}
	sq, master, err := r.ready()
	if err != nil {
		return err
	}

	rec, err := sq.PlayOne(ctx, master, who)
	if err != nil {
		return err
	}
	r.st.Logf("ok", "%s 打了一局（gas %d）", short(who), rec.GasUsed)
	return nil
}

func (r *Runner) HarvestOne(ctx context.Context, who common.Address) error {
	if err := r.ks.requireLocalAccounts([]common.Address{who}); err != nil {
		return err
	}
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	p, err := sq.Pulse(ctx, who)
	if err != nil {
		return err
	}
	if !p.Delegated {
		return fmt.Errorf("%s 还没升级", short(who))
	}

	if !p.CanHarvest && !p.Truncated {
		if p.Locked.Sign() > 0 {
			return fmt.Errorf("%s 现在没有能收的；还有 %s 压在未结算的局里，等 %d 个区块",
				short(who), p.LockedStr, p.BlocksToWait)
		}
		return fmt.Errorf("%s 身上没有可收的", short(who))
	}

	r.st.Logf("", "%s 收 %s：钱包 %s · 影帝评选 %s · 星探关系 %s · 甲子 %s",
		label(p), p.ReadyStr, p.WalletStr, p.SettledStr, p.LineageStr, p.JiaziStr)
	rec, err := sq.HarvestOne(ctx, master, who)
	if err != nil {
		return err
	}

	if err := sq.HarvestJiaziPages(ctx, master, []common.Address{who}); err != nil {
		return err
	}

	after, err := sq.Pulse(ctx, who)
	switch {
	case err != nil:
		r.st.Logf("ok", "%s 已收（gas %d，交易 %s）", label(p), rec.GasUsed, short2(rec.TxHash))
	case after.Ready.Sign() > 0:

		r.st.Logf("warn", "%s 收完又出来 %s（收集顺带推了结算）—— 再点一次", label(p), after.ReadyStr)
	case after.Locked.Sign() > 0:
		r.st.Logf("ok", "%s 已收干净；还有 %s 压在局里，结算后可收（gas %d）", label(p), after.LockedStr, rec.GasUsed)
	default:
		r.st.Logf("ok", "%s 已收干净，全部进主号（gas %d）", label(p), rec.GasUsed)
	}
	return nil
}

func (r *Runner) Delegate(ctx context.Context, who []common.Address) error {
	if len(who) == 0 {
		return fmt.Errorf("请选择要委托的账号")
	}
	_, master, err := r.ready()
	if err != nil {
		return err
	}
	// 委托交易按当前 gasPrice 动态估算（gas 高时一笔能到好几个 POL）；不够别硬发，免得发到一半报 insufficient funds
	if bal, berr := r.chain.nativeBalance(ctx, master.Address); berr == nil && bal != nil {
		gp := r.chain.GasPrice()
		if gp == nil || gp.Sign() <= 0 {
			gp = big.NewInt(36_000_000_000)
		}
		need := new(big.Int).Mul(gp, big.NewInt(15_000_000)) // 整组委托约 1500 万 gas
		if floor := big.NewInt(600_000_000_000_000_000); need.Cmp(floor) < 0 {
			need = floor
		}
		// 再留一份保底，保证委托后还够撤委托/转币
		need.Add(need, new(big.Int).Mul(gp, big.NewInt(600_000)))
		if bal.Cmp(need) < 0 {
			return fmt.Errorf("主号 POL 不足：只剩 %s POL，按当前 gas（%.0f gwei）委托大约需要 %s POL，请先补 POL 或从别的钱总组借 gas 再委托", fmtUnits(bal), float64(gp.Int64())/1e9, fmtUnits(need))
		}
	}
	cfg := r.Config()

	seats := []*Seat{master}
	seen := map[common.Address]bool{master.Address: true}
	for _, a := range who {
		s := r.ks.Find(a)
		if s == nil {
			return fmt.Errorf("%s 不在密钥文件里，没有私钥就签不出授权", short(a))
		}
		if !seen[a] {
			seats = append(seats, s)
			seen[a] = true
		}
	}

	r.st.Logf("", "开始检查 %d 个账号的委托状态", len(seats))
	plan, err := r.chain.PlanDelegation(ctx, master, seats, cfg.Impl, func(done, total int) {
		r.st.Logf("", "委托检查 %d/%d", done, total)
	})
	if err != nil {
		return err
	}
	todo := 0
	for _, a := range plan.Accounts {
		if !a.Already {
			todo++
		}
	}
	if todo == 0 {
		r.st.Logf("ok", "这些号都已经委托好了，无需再发交易")
		return nil
	}

	r.st.Logf("", "委托 %d 个未完成账号到 %s（主号未委托时会一并处理）",
		todo, short(cfg.Impl))

	endpoints := delegationRPCs
	if len(verifyRPCsOverride) > 0 {
		endpoints = verifyRPCsOverride
	}
	if err := verifyDelegationTarget(ctx, endpoints, r.chain.chainID, cfg, plan.Target, master.Address); err != nil {
		return fmt.Errorf("委托目标未通过双节点核验，本次未签名：%w", err)
	}
	hash, err := r.chain.Delegate(ctx, master, seats, plan)
	if err != nil {
		return err
	}
	r.st.Logf("", "委托交易已提交，等待确认：%s", hash.Hex())
	rec, err := r.chain.WaitReceipt(ctx, hash)
	if err != nil {
		return err
	}

	got, err := r.chain.VerifyDelegation(ctx, seats, cfg.Impl, func(done, total int) {
		r.st.Logf("", "委托确认 %d/%d", done, total)
	})
	if err != nil {
		return err
	}
	if rec.Status == 0 {
		r.st.Logf("warn", "委托交易回执是回滚（gas %d），但授权在执行前就应用了 —— 以回读为准", rec.GasUsed)
	}
	ok, bad := 0, []string{}
	for _, s := range seats {
		if got[s.Address] {
			ok++
		} else {
			bad = append(bad, short(s.Address))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("交易上链了但有 %d 个号没生效：%v —— 授权被丢弃，多半是 nonce 对不上", len(bad), bad)
	}
	r.st.Logf("ok", "%d 个号委托生效（gas %d）", ok, rec.GasUsed)
	return nil
}

func (r *Runner) AddMembers(ctx context.Context, who []common.Address) error {
	if err := r.ks.requireLocalAccounts(who); err != nil {
		return err
	}
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	rec, err := sq.AddMembers(ctx, master, who)
	if err != nil {
		return err
	}
	r.st.Logf("ok", "%d 个号加入名册（gas %d）", len(who), rec.GasUsed)
	return nil
}

func (r *Runner) RemoveMember(ctx context.Context, who common.Address) error {
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	if _, err := sq.RemoveMember(ctx, master, who); err != nil {
		return err
	}
	r.st.Logf("ok", "%s 已移出名册", short(who))
	return nil
}


// bindMembersToMaster 在“合约星探 != 当前主号”时，
// 让还没绑定上级的账号直接用自己的私钥 bind(主号)，避免走合约 bindShifu 被绑到 GENESIS。

// BindUnboundToMaster 把“还没有绑定上级”的账号直接 bind 到主号。
// 主号给每个号发 0.02 POL 作为 bind 交易 gas；已绑定的号跳过。
func (r *Runner) BindUnboundToMaster(ctx context.Context, who []common.Address) ([]common.Address, []string, error) {
	master := r.ks.Master()
	if master == nil {
		return nil, nil, fmt.Errorf("密钥库里没有主号")
	}
	var bound []common.Address
	var failed []string
	for _, a := range who {
		if a == master.Address {
			continue
		}
		cur, err := r.chain.arenaMasterOf(ctx, a)
		if err != nil {
			failed = append(failed, short(a)+" 读取绑定失败")
			continue
		}
		if cur != (common.Address{}) {
			continue
		}
		seat := r.ks.Find(a)
		if seat == nil {
			continue
		}
		if _, err := r.chain.SendValue(ctx, master, a, big.NewInt(20_000_000_000_000_000)); err != nil {
			failed = append(failed, short(a)+" 发 gas 失败")
			continue
		}
		data := append(append([]byte{}, bindSel...), common.LeftPadBytes(master.Address.Bytes(), 32)...)
		rec, err := r.chain.SendCall(ctx, seat, Mainnet.Arena, data, 150_000)
		if err != nil || (rec != nil && rec.Status == 0) {
			failed = append(failed, short(a)+" bind 失败")
			continue
		}
		r.st.Logf("ok", "%s 未绑定，已自动绑定到主号 %s", short(a), short(master.Address))
		bound = append(bound, a)
	}
	return bound, failed, nil
}

func (r *Runner) bindMembersToMaster(ctx context.Context, who []common.Address) error {
	cfg := r.Config()
	master := r.ks.Master()
	if cfg == nil || master == nil || len(who) == 0 {
		return nil
	}
	if !r.settings.Get().AutoBindToMaster {
		return nil // 未显式授权：不自动绑定
	}
	if cfg.Shifu == master.Address {
		return nil
	}
	for _, a := range who {
		bound, err := r.chain.arenaMasterOf(ctx, a)
		if err != nil {
			r.st.Logf("warn", "读取 %s 绑定状态失败：%v", short(a), err)
			continue
		}
		if bound != (common.Address{}) {
			continue
		}
		seat := r.ks.Find(a)
		if seat == nil {
			continue
		}
		// 先给新号发一点 POL 作为 bind 交易的 gas（由主号出）。
		if _, err := r.chain.SendValue(ctx, master, a, big.NewInt(20_000_000_000_000_000)); err != nil {
			r.st.Logf("warn", "%s 绑定主号失败（发 gas 失败）：%v", short(a), err)
			continue
		}
		data := append(append([]byte{}, bindSel...), common.LeftPadBytes(master.Address.Bytes(), 32)...)
		rec, err := r.chain.SendCall(ctx, seat, Mainnet.Arena, data, 150_000)
		if err != nil {
			r.st.Logf("warn", "%s 绑定主号失败：%v", short(a), err)
			continue
		}
		if rec.Status == 0 {
			r.st.Logf("warn", "%s 绑定主号交易被回滚", short(a))
			continue
		}
		r.st.Logf("ok", "%s 已直接绑定到主号 %s（合约星探是 %s，已绕过）",
			short(a), short(master.Address), short(cfg.Shifu))
	}
	return nil
}


// unboundMembers 找出 who 里还没有绑定任何推荐人（masterOf==0）的账号（不含主号）。
func (r *Runner) unboundMembers(ctx context.Context, who []common.Address) ([]common.Address, error) {
	master := r.ks.Master()
	if master == nil {
		return nil, fmt.Errorf("密钥库里没有主号")
	}
	var addrs []common.Address
	for _, a := range who {
		if a != master.Address {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return nil, nil
	}
	bounds, err := r.chain.arenaMasterOfBatch(ctx, addrs)
	if err != nil {
		return nil, err
	}
	var out []common.Address
	for _, a := range addrs {
		if bounds[a] == (common.Address{}) {
			out = append(out, a)
		}
	}
	return out, nil
}

func (r *Runner) Prepare(ctx context.Context, who []common.Address) error {
	if err := r.ks.requireLocalAccounts(who); err != nil {
		return err
	}
	sq, master, err := r.ready()
	if err != nil {
		return err
	}
	// 主号自己没绑定推荐关系：提示（不阻止）
	if mb, merr := r.chain.arenaMasterOfBatch(ctx, []common.Address{master.Address}); merr == nil && mb[master.Address] == (common.Address{}) {
		r.st.Logf("warn", "主号 %s 还没有绑定推荐关系（星探/上级），请先在链上绑定", short(master.Address))
	}
	// 默认不绑定任何东西：只有显式勾选“允许自动绑定主号”才自动绑未绑定的号；
	// 否则遇到未绑定的号就停下并提示，避免默认把号绑到主号/主合约。
	if unbound, uerr := r.unboundMembers(ctx, who); uerr == nil && len(unbound) > 0 {
		if !r.settings.Get().AutoBindToMaster {
			return fmt.Errorf("有 %d 个号还没有绑定推荐人/星探（例如 %s）。未授权自动绑定：请先在“设置→参赛设置”勾选“允许自动绑定主号”，或手动点“选中账号绑定星探+授权”后再开跑",
				len(unbound), short(unbound[0]))
		}
	}
	if err := r.bindMembersToMaster(ctx, who); err != nil {
		r.st.Logf("warn", "绑定主号失败：%v", err)
	}
	if err := validateShifu(ctx, r.chain, r.Config().Shifu); err != nil {
		return err
	}
	members, err := sq.Members(ctx)
	if err != nil {
		return err
	}
	selected := map[common.Address]bool{}
	for _, a := range who {
		selected[a] = true
	}
	for _, a := range members {
		if selected[a] {
			delete(selected, a)
		}
	}
	if len(selected) > 0 {
		return fmt.Errorf("所选账号尚未全部加入名册")
	}
	if err := sq.VerifyPrepared(ctx, who...); err == nil {
		r.st.Logf("ok", "绑定星探授权状态已就绪，跳过链上交易")
		return nil
	}
	for _, a := range who {
		selected[a] = true
	}
	for i := 0; i < len(members); {
		if !selected[members[i]] {
			i++
			continue
		}
		start := i
		for i < len(members) && selected[members[i]] {
			i++
		}
		rec, err := sq.send(ctx, master, 0, "prepareAll", big.NewInt(int64(start)), big.NewInt(int64(i-start)))
		if err != nil {
			return err
		}
		r.st.Logf("ok", "选中账号绑定星探授权 %d 个（gas %d）", i-start, rec.GasUsed)
	}
	return sq.VerifyPrepared(ctx, who...)
}

func (r *Runner) SweepGas(ctx context.Context, who []common.Address) error {
	if len(who) == 0 {
		return fmt.Errorf("没有选账号")
	}
	if _, _, err := r.ready(); err != nil {
		return err
	}
	master := r.ks.Master()
	if master == nil {
		return fmt.Errorf("密钥库里没有主号")
	}
	// 主号已经 EIP-7702 委托到合约：原生 POL 转到主号会触发合约代码，
	// 合约没有 receive/fallback，交易会回滚（白烧 gas、钱不动）。
	// 这种情况直接放弃并说明原因；删号时允许小额 POL 直接删。
	if code, err := r.chain.hasCode(ctx, master.Address); err == nil && code {
		if !r.chain.canReceiveNative(ctx, master.Address) {
			return fmt.Errorf("主号已委托到旧版合约，收不了原生 POL（会回滚）；新版合约已加 receive()，部署新版并重新委托后就能正常收；POL 会留在小号里，删号时按小额灰尘放行")
		}
	}
	// 本链合约的 sweepGas/sweepGasSome 是空实现：Polygon 的 gas 是原生 POL，
	// 所以这里逐个账号把“余额 - 21000*gasPrice”直接转给主号，转完余额刚好为 0。
	r.chain.RefreshGasPrice(ctx)
	price := r.chain.GasPrice()
	fee := new(big.Int).Mul(big.NewInt(21_000), price)
	dust := big.NewInt(2_000_000_000_000_000) // 0.002 POL 以下不值得单独发交易
	total := new(big.Int)
	var moved int
	var fails []string
	for _, a := range who {
		if a == master.Address {
			continue
		}
		seat := r.ks.Find(a)
		if seat == nil {
			continue
		}
		bal, err := r.chain.nativeBalance(ctx, a)
		if err != nil || bal == nil {
			fails = append(fails, short(a)+" 读余额失败")
			continue
		}
		if bal.Cmp(new(big.Int).Add(fee, dust)) <= 0 {
			continue // 余额太少，转了也不剩什么
		}
		value := new(big.Int).Sub(bal, fee)
		if _, err := r.chain.SendValueFixed(ctx, seat, master.Address, value, price); err != nil {
			fails = append(fails, short(a)+" "+err.Error())
			continue
		}
		total.Add(total, value)
		moved++
	}
	if moved > 0 {
		r.st.Logf("ok", "gas 币（POL）收回主号：%d 个号，共 %s POL（gas %d 笔）",
			moved, formatUnits(total, 6), moved)
	}
	if len(fails) > 0 {
		r.st.Logf("warn", "部分账号 gas 归集失败（%d 个）：%s", len(fails), strings.Join(fails, "；"))
	}
	if moved == 0 {
		if len(fails) > 0 {
			return fmt.Errorf("gas 归集失败：%s", strings.Join(fails, "；"))
		}
		return fmt.Errorf("没有可归集的 gas（余额都低于 0.002 POL）")
	}
	return nil
}

// CancelPending 撤回（取消）卡住的待确认交易：用同一 nonce 发一笔 0 值转账。
func (r *Runner) CancelPending(ctx context.Context) (common.Hash, *big.Int, error) {
	if r.ks.Locked() {
		return common.Hash{}, nil, fmt.Errorf("先解锁密钥文件")
	}
	master := r.ks.Master()
	if master == nil {
		return common.Hash{}, nil, fmt.Errorf("密钥文件里没有主号")
	}
	return r.chain.CancelPending(ctx, master)
}

// CancelAndRedeploy 撤回卡住的“部署合约”交易，然后重新部署一份新合约。
func (r *Runner) CancelAndRedeploy(ctx context.Context) (common.Hash, *big.Int, common.Address, error) {
	empty := common.Hash{}
	if r.ks.Locked() {
		return empty, nil, common.Address{}, fmt.Errorf("先解锁密钥文件")
	}
	master := r.ks.Master()
	if master == nil {
		return empty, nil, common.Address{}, fmt.Errorf("密钥文件里没有主号")
	}
	p, err := r.chain.pending()
	if err != nil {
		return empty, nil, common.Address{}, err
	}
	if p == nil || p.Resolved || !p.IsCreate() {
		return empty, nil, common.Address{}, fmt.Errorf("当前卡住的不是部署交易；如果要取消普通交易，用“撤回原交易”，然后重新点一次操作")
	}
	cancelHash, price, err := r.chain.CancelPending(ctx, master)
	if err != nil {
		return empty, nil, common.Address{}, err
	}
	if _, err := r.chain.WaitReceipt(ctx, cancelHash); err != nil {
		return cancelHash, price, common.Address{}, fmt.Errorf("撤回交易已发出，但还没确认：%w；等 1~2 分钟后再点“撤回并重新部署”", err)
	}
	shifu := genesisShifu
	if saved := strings.TrimSpace(r.settings.Get().Shifu); saved != "" {
		if a, err := parseAddr(saved); err == nil {
			shifu = a
		}
	}
	addr, err := r.Deploy(ctx, shifu)
	if err != nil {
		return cancelHash, price, common.Address{}, fmt.Errorf("撤回成功，但重新部署失败：%w", err)
	}
	if cfg := r.Config(); cfg != nil && r.settings != nil {
		_ = r.settings.Update(func(v *Settings) {
			v.Master, v.Contract = cfg.Master.Hex(), cfg.Impl.Hex()
			v.Shifu = cfg.Shifu.Hex()
		})
	}
	return cancelHash, price, addr, nil
}

// SpeedUpPending 把卡住的待确认交易用同一 nonce、更高 gas 重发（替换）。
func (r *Runner) SpeedUpPending(ctx context.Context) (common.Hash, common.Address, *big.Int, error) {
	if r.ks.Locked() {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("先解锁密钥文件")
	}
	master := r.ks.Master()
	if master == nil {
		return common.Hash{}, common.Address{}, nil, fmt.Errorf("密钥文件里没有主号")
	}
	return r.chain.SpeedUpPending(ctx, master)
}

func (r *Runner) ready() (*Squad, *Seat, error) {
	if r.ks.Locked() {
		return nil, nil, fmt.Errorf("先解锁密钥文件")
	}
	sq := r.Squad()
	if sq == nil {
		return nil, nil, fmt.Errorf("还没连上合约")
	}
	master := r.ks.Master()
	if master == nil {
		return nil, nil, fmt.Errorf("密钥文件里没有主号")
	}
	if cfg := r.Config(); cfg == nil || cfg.Master != master.Address {
		return nil, nil, fmt.Errorf("当前主号与合约不一致，请重新载入合约")
	}
	return sq, master, nil
}

func label(p *Pulse) string {
	if p.Label != "" {
		return p.Label
	}
	return short(p.Who)
}

func short2(h common.Hash) string {
	s := h.Hex()
	return s[:10] + "…"
}

func (r *Runner) pollEvery(ctx context.Context, d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	var lastConnWarn time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if r.ks.Locked() {
				continue
			}
			if r.Squad() == nil {
				if time.Since(lastConnWarn) >= time.Minute {
					lastConnWarn = time.Now()
					r.st.Logf("warn", "刷新跳过：还没连上合约（主号可能未委托，或合约地址不对）")
				}
				continue
			}
			rctx, finish := r.st.beginIdleRead(ctx)
			if finish == nil {
				continue
			}
			err := r.refresh(rctx, refreshIdle)
			finish()
			if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
				r.st.Logf("bad", "刷新失败: %v", err)
			}
		}
	}
}
