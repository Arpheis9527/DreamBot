package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"math/big"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// 一键打所有组：当前窗口当总控，给选中的其它组各起一个后台实例，
// 当前组直接在本进程里跑，统一解锁、委托、准备、开打、监视、归集。

type agChild struct {
	name    string
	dir     string
	port    int
	token   string
	cmd     *exec.Cmd
	logFile *os.File
}

type agRun struct {
	Name    string `json:"name"`
	Self    bool   `json:"self"`
	Phase   string `json:"phase"`
	Round   int    `json:"round"`
	Rounds  int    `json:"rounds"`
	Step    string `json:"step"`
	Entered int    `json:"entered"`
	Reason  string `json:"reason"`
	Error   string `json:"error"`
	started bool
	done    bool
	idle    int
}

type allGroups struct {
	mu       sync.Mutex
	running  bool
	runs     []*agRun
	children map[string]*agChild
	cancel   context.CancelFunc
	who      map[string][]common.Address
}

func newAllGroups() *allGroups {
	return &allGroups{children: map[string]*agChild{}, who: map[string][]common.Address{}}
}

func (a *allGroups) snapshot() (bool, []agRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]agRun, 0, len(a.runs))
	for _, r := range a.runs {
		out = append(out, *r)
	}
	return a.running, out
}

func (a *allGroups) update(name string, fn func(r *agRun)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.runs {
		if r.Name == name {
			fn(r)
			return
		}
	}
}

func (a *allGroups) child(name string) *agChild {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.children[name]
}

// ---- 子进程 ----

type agState struct {
	Locked  bool            `json:"locked"`
	Busy    string          `json:"busy"`
	Version string          `json:"version"`
	Master  string          `json:"master"`
	Config  json.RawMessage `json:"config"`
	Seats   []struct {
		Address string `json:"address"`
	} `json:"seats"`
	Settings struct {
		Contract string `json:"contract"`
	} `json:"settings"`
	Overview struct {
		Total float64 `json:"total"`
	} `json:"overview"`
	Batch struct {
		Running   bool   `json:"running"`
		Round     int    `json:"round"`
		Rounds    int    `json:"rounds"`
		Step      string `json:"step"`
		Entered   int    `json:"entered"`
		Reason    string `json:"reason"`
		Harvested string `json:"harvested"`
	} `json:"batch"`
}

func (st *agState) hasConfig() bool {
	c := strings.TrimSpace(string(st.Config))
	return c != "" && c != "null"
}

func freePort() (int, error) {
	for p := 19300; p < 19400; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			_ = ln.Close()
			return p, nil
		}
	}
	return 0, fmt.Errorf("本机 19300-19399 没有空闲端口")
}

func (s *Server) spawnGroup(name, root string) (*agChild, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, name)
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	tokBytes := make([]byte, 24)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, err
	}
	tok := hex.EncodeToString(tokBytes)
	cmd := exec.Command(exe,
		"-keys", filepath.Join(dir, "keys.json"),
		"-addr", fmt.Sprintf("127.0.0.1:%d", port),
		"-no-open", "-no-update-check", "-idle-lock", "0s",
		"-token", tok)
	cmd.Dir = dir
	prepareChildProcess(cmd)
	logPath := filepath.Join(dir, ".allgroups.log")
	logFile, _ := os.Create(logPath)
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, fmt.Errorf("起进程失败：%w", err)
	}
	c := &agChild{name: name, dir: dir, port: port, cmd: cmd, logFile: logFile, token: tok}
	attachChildToJob(cmd.Process)
	// 用带 token 的 /api/state 确认子进程真的可用（最多 25 秒）。
	for i := 0; i < 125; i++ {
		var st agState
		if err := c.call("/api/state", nil, &st); err == nil {
			return c, nil
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	tail := ""
	if b, err := os.ReadFile(logPath); err == nil {
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) > 6 {
			lines = lines[len(lines)-6:]
		}
		tail = strings.Join(lines, " | ")
	}
	if tail != "" {
		return nil, fmt.Errorf("子进程没有启动起来（端口 %d）：%s", port, tail)
	}
	return nil, fmt.Errorf("子进程没有启动起来（端口 %d）", port)
}

func (c *agChild) call(path string, body any, out any) error {
	var rdr io.Reader
	method := http.MethodGet
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
		method = http.MethodPost
	}
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", c.port, path), rdr)
	if err != nil {
		return err
	}
	req.Header.Set("X-Token", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cl := &http.Client{Timeout: 6 * time.Minute}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("%s", e.Error)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *agChild) stop() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	if c.logFile != nil {
		_ = c.logFile.Close()
		c.logFile = nil
	}
}

// ---- 编排 ----

func (s *Server) runAllGroups(ctx context.Context, names []string, password string, rounds int, shareFunds bool) {
	root := s.groupRoot()
	self := s.currentGroup()
	startedAt := time.Now()

	s.ag.mu.Lock()
	s.ag.runs = nil
	for _, n := range names {
		s.ag.runs = append(s.ag.runs, &agRun{Name: n, Self: n == self, Phase: "排队", Rounds: rounds})
	}
	s.ag.mu.Unlock()

	fail := func(name string, err error) {
		s.ag.update(name, func(r *agRun) { r.Phase = "失败"; r.Error = err.Error() })
		s.st.Logf("bad", "[全组] %s 失败：%v", name, err)
	}
	phase := func(name, p string) {
		s.ag.update(name, func(r *agRun) { r.Phase = p })
	}

	defer func() {
		s.ag.mu.Lock()
		for _, c := range s.ag.children {
			c.stop()
		}
		s.ag.children = map[string]*agChild{}
		s.ag.running = false
		s.ag.cancel = nil
		s.ag.mu.Unlock()
		s.st.Logf("ok", "[全组] 全部结束")
	}()

	// 1) 给其它组起后台进程
	s.ag.mu.Lock()
	s.ag.children = map[string]*agChild{}
	s.ag.mu.Unlock()
	for _, n := range names {
		if n == self || ctx.Err() != nil {
			continue
		}
		phase(n, "启动")
		c, err := s.spawnGroup(n, root)
		if err != nil {
			fail(n, err)
			continue
		}
		s.ag.mu.Lock()
		s.ag.children[n] = c
		s.ag.mu.Unlock()
		s.st.Logf("", "[全组] %s 已启动（端口 %d）", n, c.port)
	}

	// 2) 先把每组准备好（解锁 / 载合约 / 委托 / 名册 / 拜师），先不开打
	ready := map[string]*agReady{}
	for _, n := range names {
		if ctx.Err() != nil {
			break
		}
		r := s.runInfo(n)
		if r == nil || r.Phase == "失败" {
			continue
		}
		if n == self {
			phase(n, "准备")
			if err := s.ensureSelfContract(ctx); err != nil {
				fail(n, err)
				continue
			}
			// 上锁时会自动取消全部授权，解锁后第一次跑要先把授权补回来，
			// 否则读名册（allMembers）会拿到空数据，报 unmarshal 错误。
			if err := s.ensureSelfDelegated(ctx); err != nil {
				fail(n, err)
				continue
			}
			if err := s.ensureSelfRoster(ctx); err != nil {
				fail(n, err)
				continue
			}
			seats := s.ks.Seats()
			master := common.Address{}
			if m := s.ks.Master(); m != nil {
				master = m.Address
			}
			addrs := make([]string, 0, len(seats))
			for _, seat := range seats {
				addrs = append(addrs, seat.Address.Hex())
			}
			ready[n] = &agReady{master: master, seats: len(seats), addrs: addrs}
			continue
		}
		c := s.ag.child(n)
		if c == nil {
			continue
		}
		rd, err := s.prepareChildReady(ctx, c, password)
		if err != nil {
			fail(n, err)
			continue
		}
		ready[n] = rd
	}

	// 3) 资金互助：主号不够下一场本金的，从别的组主号借过来
	if shareFunds {
		s.shareFunds(ctx, names, self, password, ready)
	}

	// 4) 开打
	for _, n := range names {
		if ctx.Err() != nil {
			break
		}
		r := s.runInfo(n)
		if r == nil || r.Phase == "失败" {
			continue
		}
		rd := ready[n]
		if rd == nil {
			continue
		}
		if n == self {
			who, err := s.participants(ctx, nil)
			if err != nil {
				fail(n, fmt.Errorf("当前组准备失败：%w", err))
				continue
			}
			if err := s.batch.Start(Plan{Rounds: rounds, Who: who, EntryMode: "flexible"}); err != nil {
				fail(n, err)
				continue
			}
			s.ag.mu.Lock()
			s.ag.who[n] = who
			s.ag.mu.Unlock()
			phase(n, "打场")
			continue
		}
		c := s.ag.child(n)
		if c == nil {
			continue
		}
		if err := s.startChildBatch(ctx, c, rd.addrs, rounds); err != nil {
			fail(n, err)
			continue
		}
		phase(n, "打场")
	}

	// 3) 监视 + 归集（连续两次确认空闲才归集，避免刚开打那一瞬间误判）
	for ctx.Err() == nil {
		allDone := true
		for _, n := range names {
			r := s.runInfo(n)
			if r == nil || r.done || r.Phase == "失败" {
				continue
			}
			if n == self {
				b := s.st.Snapshot().Batch
				busy := s.st.Busy() != ""
				s.ag.update(n, func(x *agRun) {
					x.Round, x.Rounds, x.Step, x.Entered, x.Reason = b.Round, b.Rounds, b.Step, b.Entered, b.Reason
					if b.Running || busy {
						x.started = true
						x.idle = 0
					} else {
						x.idle++
					}
				})
				cur := s.runInfo(n)
				if cur == nil || cur.idle < 2 {
					allDone = false
					continue
				}
				phase(n, "归集")
				s.harvestSelf(ctx, n, password)
				continue
			}
			c := s.ag.child(n)
			if c == nil {
				continue
			}
			var st agState
			if err := c.call("/api/state", nil, &st); err != nil {
				fail(n, err)
				c.stop()
				continue
			}
			s.ag.update(n, func(x *agRun) {
				x.Round, x.Rounds, x.Step, x.Entered, x.Reason = st.Batch.Round, st.Batch.Rounds, st.Batch.Step, st.Batch.Entered, st.Batch.Reason
				if st.Batch.Running || st.Busy != "" {
					x.started = true
					x.idle = 0
				} else {
					x.idle++
				}
			})
			cur := s.runInfo(n)
			if cur == nil || cur.idle < 2 {
				allDone = false
				continue
			}
			phase(n, "归集")
			s.harvestChild(ctx, c, password)
			c.stop()
		}
		if allDone {
			s.checkGroupTables(names, startedAt)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// checkGroupTables 全组跑完后核对每组的收益表有没有今天这次写入，没有就在日志里点名。
func (s *Server) checkGroupTables(names []string, since time.Time) {
	root := s.groupRoot()
	dir := filepath.Dir(root)
	var stale []string
	for _, n := range names {
		st, err := os.Stat(filepath.Join(dir, "收益记录-"+n+".xlsx"))
		if err != nil || st.ModTime().Before(since.Add(-3*time.Second)) {
			stale = append(stale, n)
		}
	}
	if len(stale) == 0 {
		s.st.Logf("ok", "[全组] 收益表都已更新")
		return
	}
	s.st.Logf("warn", "[全组] 这些组的收益表没更新：%s（原因在各组 data\\<组>\\.allgroups.log）", strings.Join(stale, "、"))
}

func (s *Server) runInfo(name string) *agRun {
	s.ag.mu.Lock()
	defer s.ag.mu.Unlock()
	for _, r := range s.ag.runs {
		if r.Name == name {
			cp := *r
			return &cp
		}
	}
	return nil
}

// agReady 是一组"准备就绪、还没开打"的状态，用于资金互助后再统一开打。
type agReady struct {
	master common.Address
	seats  int
	addrs  []string
}

func (s *Server) prepareChildReady(ctx context.Context, c *agChild, password string) (*agReady, error) {
	var st agState
	if err := c.call("/api/state", nil, &st); err != nil {
		return nil, fmt.Errorf("读不到状态：%w", err)
	}
	if st.Locked {
		if err := c.call("/api/unlock", map[string]string{"password": password}, nil); err != nil {
			return nil, fmt.Errorf("解锁失败：%w", err)
		}
		if err := c.call("/api/state", nil, &st); err != nil {
			return nil, err
		}
	}
	// 子进程解锁后是异步载入合约的，这里主动等/载入，避免"还没连接合约"
	if err := s.ensureChildContract(ctx, c, &st); err != nil {
		return nil, err
	}
	if len(st.Seats) == 0 {
		return nil, fmt.Errorf("没有账号")
	}
	addrs := make([]string, 0, len(st.Seats))
	for _, seat := range st.Seats {
		addrs = append(addrs, seat.Address)
	}
	// 先委托：后面「加名册 / 拜师授权」都是走主号地址的代理调用，
	// 没委托时这些调用等于没发，prepare 读链上名册时会发现缺人。
	if err := c.call("/api/delegate", map[string]any{"addresses": addrs}, nil); err != nil && !strings.Contains(err.Error(), "已经委托") {
		return nil, fmt.Errorf("委托失败：%w", err)
	}
	_ = c.call("/api/state", nil, &st)
	if st.Overview.Total < float64(len(addrs)) {
		if err := c.call("/api/roster/add", map[string]any{"addresses": addrs}, nil); err != nil {
			return nil, fmt.Errorf("加入名册失败：%w", err)
		}
	}
	if err := c.call("/api/prepare", map[string]any{"addresses": addrs}, nil); err != nil {
		return nil, fmt.Errorf("拜师/授权失败：%w", err)
	}
	master := common.HexToAddress(st.Master)
	return &agReady{master: master, seats: len(addrs), addrs: addrs}, nil
}

func (s *Server) startChildBatch(ctx context.Context, c *agChild, addrs []string, rounds int) error {
	startBody := map[string]any{"who": addrs, "rounds": rounds, "entryMode": "flexible", "force": true}
	if err := c.call("/api/batch/start", startBody, nil); err != nil {
		// 单组界面会弹窗确认“绑定异常继续”，全组模式没有人工确认，
		// 按既定规则处理：绑错的已中奖号保留、其他号最后打，直接带 allowMismatch 继续。
		if strings.Contains(err.Error(), "没有绑定到主号") || strings.Contains(err.Error(), "allowMismatch") {
			s.st.Logf("warn", "[全组] %s 有账号绑定错误，按“保留已中奖、其余最后打”继续开跑", c.name)
			startBody["allowMismatch"] = true
			if err2 := c.call("/api/batch/start", startBody, nil); err2 != nil {
				return fmt.Errorf("开打失败：%w", err2)
			}
			return nil
		}
		return fmt.Errorf("开打失败：%w", err)
	}
	return nil
}

// ensureChildContract 等子进程把已保存的合约载入好；还没载入就主动调 /api/attach。
func (s *Server) ensureChildContract(ctx context.Context, c *agChild, st *agState) error {
	deadline := time.Now().Add(40 * time.Second)
	for {
		if st.hasConfig() {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if saved := strings.TrimSpace(st.Settings.Contract); saved != "" {
			err := c.call("/api/attach", map[string]string{"address": saved}, nil)
			if err == nil || strings.Contains(err.Error(), "已经") {
				// 载入成功，重新读一次状态
			}
		}
		time.Sleep(1 * time.Second)
		var next agState
		if err := c.call("/api/state", nil, &next); err != nil {
			if time.Now().After(deadline) {
				return fmt.Errorf("读不到状态：%w", err)
			}
			continue
		}
		*st = next
		if st.hasConfig() {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("合约没载入：这个组还没连接过合约")
		}
	}
}

// fundSharePerSeat 资金互助时每个号至少留的本金（一场 100 fLGNS）。
const fundSharePerSeat = 100

// fundItem / fundMove 是"资金互助"的输入和输出，单独抽出来便于测试。
type fundItem struct {
	name  string
	bal   *big.Int
	floor *big.Int
}

type fundMove struct {
	from, to string
	amount   *big.Int
}

// planFundShare 算出从谁借给谁多少：只借"留够自己底线之后的富余"，
// 先紧着余额最多的一组借，缺多少借多少。
func planFundShare(items []fundItem) []fundMove {
	type slot struct {
		item   fundItem
		bal    *big.Int
		borrow bool
	}
	slots := make([]*slot, 0, len(items))
	for _, it := range items {
		slots = append(slots, &slot{item: it, bal: new(big.Int).Set(it.bal), borrow: it.bal.Cmp(it.floor) < 0})
	}
	var moves []fundMove
	for _, b := range slots {
		if !b.borrow {
			continue
		}
		need := new(big.Int).Sub(b.item.floor, b.bal)
		for need.Sign() > 0 {
			var best *slot
			var bestSurplus *big.Int
			for _, d := range slots {
				if d.borrow {
					continue
				}
				surplus := new(big.Int).Sub(d.bal, d.item.floor)
				if surplus.Sign() <= 0 {
					continue
				}
				if bestSurplus == nil || surplus.Cmp(bestSurplus) > 0 {
					best, bestSurplus = d, surplus
				}
			}
			if best == nil {
				break
			}
			take := new(big.Int).Set(need)
			if take.Cmp(bestSurplus) > 0 {
				take.Set(bestSurplus)
			}
			moves = append(moves, fundMove{from: best.item.name, to: b.item.name, amount: take})
			best.bal.Sub(best.bal, take)
			b.bal.Add(b.bal, take)
			need.Sub(need, take)
		}
	}
	return moves
}

// shareFunds 主号余额不够"每号一场本金"的组，从有余量的组借过来。
func (s *Server) shareFunds(ctx context.Context, names []string, self, password string, ready map[string]*agReady) {
	var items []fundItem
	masters := map[string]common.Address{}
	for _, n := range names {
		rd := ready[n]
		if rd == nil || rd.master == (common.Address{}) {
			continue
		}
		bctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		bal, err := s.chain.tokenBalance(bctx, Mainnet.Token, rd.master)
		cancel()
		if err != nil || bal == nil {
			s.st.Logf("warn", "[资金] 读 %s 主号余额失败：%v", n, err)
			continue
		}
		floor := new(big.Int).Mul(big.NewInt(int64(rd.seats*fundSharePerSeat)), big.NewInt(1e18))
		items = append(items, fundItem{name: n, bal: bal, floor: floor})
		masters[n] = rd.master
	}
	moves := planFundShare(items)
	borrowed := map[string]*big.Int{}
	for _, m := range moves {
		to, ok := masters[m.to]
		if !ok {
			continue
		}
		if err := s.sendFrom(ctx, m.from, self, to, m.amount, password); err != nil {
			s.st.Logf("warn", "[资金] %s → %s 借 %s 失败：%v", m.from, m.to, fmtUnits(m.amount), err)
			continue
		}
		s.st.Logf("ok", "[资金] %s → %s 借到 %s fLGNS", m.from, m.to, fmtUnits(m.amount))
		if borrowed[m.to] == nil {
			borrowed[m.to] = new(big.Int)
		}
		borrowed[m.to].Add(borrowed[m.to], m.amount)
	}
	for _, it := range items {
		if it.bal.Cmp(it.floor) >= 0 {
			continue
		}
		need := new(big.Int).Sub(it.floor, it.bal)
		if v := borrowed[it.name]; v != nil {
			need.Sub(need, v)
		}
		if need.Sign() > 0 {
			s.st.Logf("warn", "[资金] %s 还差 %s fLGNS，其他组也没余量了", it.name, fmtUnits(need))
		}
	}
}

// sendFrom 让某个组的主号把 fLGNS 转给另一个组的主号。
func (s *Server) sendFrom(ctx context.Context, donor, self string, to common.Address, amount *big.Int, password string) error {
	if donor == self {
		return s.run.SendToken(ctx, to, amount)
	}
	c := s.ag.child(donor)
	if c == nil {
		return fmt.Errorf("没有这个组的实例")
	}
	return c.call("/api/send", map[string]any{
		"to": to.Hex(), "amount": fmtUnits(amount), "password": password,
	}, nil)
}

// ensureSelfRoster 当前窗口这组的账号如果没进名册，先补进去（已齐就跳过）。
func (s *Server) ensureSelfRoster(ctx context.Context) error {
	sq, _, err := s.run.ready()
	if err != nil {
		return err
	}
	members, err := sq.Members(ctx)
	if err != nil {
		return err
	}
	have := map[common.Address]bool{}
	for _, a := range members {
		have[a] = true
	}
	var missing []common.Address
	for _, seat := range s.ks.Seats() {
		if !have[seat.Address] {
			missing = append(missing, seat.Address)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if err := s.run.AddMembers(ctx, missing); err != nil {
		return fmt.Errorf("加入名册失败：%w", err)
	}
	return nil
}

// ensureSelfDelegated 当前窗口这组的授权补齐（已授权时什么也不做）。
func (s *Server) ensureSelfDelegated(ctx context.Context) error {
	seats := s.ks.Seats()
	if len(seats) == 0 {
		return fmt.Errorf("当前组没有账号")
	}
	addrs := make([]common.Address, 0, len(seats))
	for _, seat := range seats {
		addrs = append(addrs, seat.Address)
	}
	err := s.run.Delegate(ctx, addrs)
	if err != nil && !strings.Contains(err.Error(), "已经委托好了") {
		return fmt.Errorf("授权失败：%w", err)
	}
	return nil
}

// ensureSelfContract 当前窗口这组没连合约时，自动载入它自己保存的合约。
func (s *Server) ensureSelfContract(ctx context.Context) error {
	if s.run.Config() != nil {
		return nil
	}
	saved := strings.TrimSpace(s.settings.Get().Contract)
	if saved == "" {
		return fmt.Errorf("当前组还没连接过合约：先在设置里载入或部署一次")
	}
	addr, err := parseAddr(saved)
	if err != nil {
		return err
	}
	if err := s.run.Attach(ctx, addr); err != nil {
		return fmt.Errorf("载入合约失败：%w", err)
	}
	return s.saveConnection()
}

func (s *Server) harvestSelf(ctx context.Context, name, password string) {
	s.ag.mu.Lock()
	who := s.ag.who[name]
	s.ag.mu.Unlock()
	var err error
	for i := 0; i < 12; i++ {
		err = s.batch.HarvestNow(who)
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "正在") && !strings.Contains(err.Error(), "忙碌") {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(4 * time.Second):
		}
	}
	if err != nil {
		s.ag.update(name, func(r *agRun) { r.Phase = "完成"; r.Error = "归集失败：" + err.Error() })
		s.st.Logf("warn", "[全组] %s 归集失败：%v", name, err)
		return
	}
	// HarvestNow 是异步的：等它真的收完再标完成，别让界面提前说收好了
	s.st.Logf("", "[全组] %s 开始归集…", name)
	s.waitSelfHarvest(ctx, 5*time.Minute)
	if len(who) > 0 {
		if gerr := s.run.SweepGas(ctx, who); gerr != nil {
			s.st.Logf("warn", "[全组] %s gas 归集失败：%v", name, gerr)
		} else {
			s.st.Logf("ok", "[全组] %s gas 币已收回主号", name)
		}
	}
	s.st.Logf("ok", "[全组] %s 已归集", name)
	s.ag.update(name, func(r *agRun) { r.Phase = "完成"; r.done = true; r.Error = "" })
}

// waitSelfHarvest 等本进程这边的归集跑完（归集期间 Busy 非空）。
func (s *Server) waitSelfHarvest(ctx context.Context, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	seen := false
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return
		}
		b := s.st.Snapshot().Batch
		busy := s.st.Busy() != ""
		if b.Running || busy {
			seen = true
		} else if seen {
			return
		} else if b.Harvested != "" {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// waitChildHarvest 等子进程把归集跑完，再关进程；否则会把归集中途杀掉。
func (s *Server) waitChildHarvest(ctx context.Context, c *agChild, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	seen := false
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return
		}
		var st agState
		if err := c.call("/api/state", nil, &st); err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		if st.Batch.Running || st.Busy != "" {
			seen = true
		} else if seen || st.Batch.Harvested != "" {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func (s *Server) harvestChild(ctx context.Context, c *agChild, password string) {
	var err error
	for i := 0; i < 12; i++ {
		err = c.call("/api/batch/harvest", map[string]any{"who": s.childSeats(c), "password": password}, nil)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(4 * time.Second):
		}
	}
	if err != nil {
		s.ag.update(c.name, func(r *agRun) { r.Phase = "完成"; r.Error = "归集失败：" + err.Error() })
		s.st.Logf("warn", "[全组] %s 归集失败：%v", c.name, err)
		return
	}
	// 归集接口是异步的：等子进程真的收完，再关它
	s.st.Logf("", "[全组] %s 开始归集…", c.name)
	s.waitChildHarvest(ctx, c, 5*time.Minute)
	if seats := s.childSeats(c); len(seats) > 0 {
		if gerr := c.call("/api/sweepgas", map[string]any{"who": seats, "password": password}, nil); gerr != nil {
			s.st.Logf("warn", "[全组] %s gas 归集失败：%v", c.name, gerr)
		} else {
			s.st.Logf("ok", "[全组] %s gas 币已收回主号", c.name)
		}
	}
	s.st.Logf("ok", "[全组] %s 已归集", c.name)
	s.ag.update(c.name, func(r *agRun) { r.Phase = "完成"; r.done = true; r.Error = "" })
}

func (s *Server) childSeats(c *agChild) []string {
	var st agState
	if err := c.call("/api/state", nil, &st); err != nil {
		return nil
	}
	out := make([]string, 0, len(st.Seats))
	for _, x := range st.Seats {
		out = append(out, x.Address)
	}
	return out
}

// ---- 接口 ----

func (s *Server) handleAllGroups(w http.ResponseWriter, r *http.Request) {
	root := s.groupRoot()
	names := listGroups(root)
	running, runs := s.ag.snapshot()
	self := s.currentGroup()
	s.writeJSON(w, 200, map[string]any{
		"groups":  names,
		"self":    self,
		"running": running,
		"runs":    runs,
	})
}

func (s *Server) handleAllGroupsStart(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Groups     []string `json:"groups"`
		Password   string   `json:"password"`
		Rounds     int      `json:"rounds"`
		ShareFunds bool     `json:"shareFunds"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	if b.Rounds <= 0 || b.Rounds > MaxMatchesPerDay {
		b.Rounds = MaxMatchesPerDay
	}
	root := s.groupRoot()
	have := map[string]bool{}
	for _, n := range listGroups(root) {
		have[n] = true
	}
	var names []string
	seen := map[string]bool{}
	for _, n := range b.Groups {
		if have[n] && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		s.fail(w, 400, fmt.Errorf("至少选一个组"))
		return
	}
	s.ag.mu.Lock()
	if s.ag.running {
		s.ag.mu.Unlock()
		s.fail(w, 400, fmt.Errorf("全组任务正在跑"))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ag.running = true
	s.ag.cancel = cancel
	s.ag.mu.Unlock()

	s.st.Logf("ok", "[全组] 开始：%s（每号 %d 场）", strings.Join(names, "、"), b.Rounds)
	go s.runAllGroups(ctx, names, b.Password, b.Rounds, b.ShareFunds)
	s.ok(w)
}

func (s *Server) handleAllGroupsStop(w http.ResponseWriter, r *http.Request) {
	s.ag.mu.Lock()
	c := s.ag.cancel
	for _, ch := range s.ag.children {
		ch.stop()
	}
	s.ag.mu.Unlock()
	if c != nil {
		c()
	}
	s.batch.Stop()
	s.ok(w)
}
