package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	Rows []struct {
		Who          string `json:"who"`
		MatchesToday uint64 `json:"matchesToday"`
		Wallet       string `json:"wallet"`
		Total        string `json:"total"`
	} `json:"rows"`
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

	// 2.5) 资金不足的组排到最后：先让不缺钱的组打完、归集，再回头打它
	if len(names) > 1 {
		needSelf := new(big.Int).Mul(big.NewInt(int64(len(s.ks.Seats())*fundSharePerSeat)), big.NewInt(1e18))
		if !s.groupMasterHas(ctx, self, ready, needSelf) {
			ordered := make([]string, 0, len(names))
			for _, n := range names {
				if n != self {
					ordered = append(ordered, n)
				}
			}
			ordered = append(ordered, self)
			names = ordered
			s.st.Logf("", "[资金] 本组主号不够垫满 %d 个号，排到最后打（先让别的组打完再借）", len(s.ks.Seats()))
		}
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
			// 排到最后打：这时别的组已归集，再借一次
			if shareFunds {
				s.shareFunds(ctx, names, self, password, ready)
			}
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

	// 3) 盯到每组打满为止：一旦空闲就查还差几场，没满就补币再来一轮
	const maxRestarts = 40
	restarts := map[string]int{}
	finished := map[string]bool{}
	remainSeen := map[string]int{}
	for ctx.Err() == nil {
		allDone := true
		for _, n := range names {
			if finished[n] {
				continue
			}
			r := s.runInfo(n)
			if r == nil || r.Phase == "失败" {
				finished[n] = true
				continue
			}
			idle := false
			var child *agChild
			if n == self {
				b := s.st.Snapshot().Batch
				idle = !b.Running && s.st.Busy() == ""
				s.ag.update(n, func(x *agRun) {
					x.Round, x.Rounds, x.Step, x.Entered, x.Reason = b.Round, b.Rounds, b.Step, b.Entered, b.Reason
					if idle {
						x.idle++
					} else {
						x.idle = 0
					}
				})
			} else {
				child = s.ag.child(n)
				if child == nil {
					finished[n] = true
					continue
				}
				var st agState
				if err := child.call("/api/state", nil, &st); err != nil {
					fail(n, err)
					child.stop()
					finished[n] = true
					continue
				}
				idle = !st.Batch.Running && st.Busy == ""
				s.ag.update(n, func(x *agRun) {
					x.Round, x.Rounds, x.Step, x.Entered, x.Reason = st.Batch.Round, st.Batch.Rounds, st.Batch.Step, st.Batch.Entered, st.Batch.Reason
					if idle {
						x.idle++
					} else {
						x.idle = 0
					}
				})
			}
			if !idle {
				allDone = false
				continue
			}
			// 连续两次确认空闲再判断，避免刚开打那一瞬间误判
			if cur := s.runInfo(n); cur == nil || cur.idle < 2 {
				allDone = false
				continue
			}
			remain, zero, claimable, err := s.groupRemaining(n, self, ready)
			if err != nil {
				s.st.Logf("warn", "[全组] %s 读今日场次失败（稍后重试）：%v", n, err)
				allDone = false
				continue
			}
			if remain == 0 {
				remainSeen[n] = 0
				finished[n] = true
				phase(n, "打满")
				phase(n, "归集")
				if n == self {
					s.harvestSelf(ctx, n, password)
				} else {
					s.harvestChild(ctx, child, password)
					// 不立刻 stop：后面本组缺钱时还要从这里借
				}
				continue
			}
			allDone = false
			remainSeen[n] = remain
			if restarts[n] >= maxRestarts {
				fail(n, fmt.Errorf("补打 %d 轮还差 %d 场没打满，先停在这里（多半是席位抢不到或额度/资金问题）", restarts[n], remain))
				finished[n] = true
				continue
			}
			// 只有"一场没打"的号才需要主号先垫本金，一场 100；多备一场的余量
			need := new(big.Int).Mul(big.NewInt(int64(zero+1)), entryFeeWei)
			if !s.groupMasterHas(ctx, n, ready, need) && claimable.Sign() > 0 {
				phase(n, "归集凑钱")
				s.st.Logf("", "[全组] %s 主号不够垫本金，先把号里 %s fLGNS 归集上来", n, fmtUnits(claimable))
				if n == self {
					s.harvestSelf(ctx, n, password)
				} else {
					s.harvestChild(ctx, child, password)
				}
			}
			s.ensureGroupFunds(ctx, n, self, password, ready, need, finished)
			// 上一轮可能把今天的入场额度用完了，补打前先把授权补回 1200
			s.reauthorize(ctx, n, self, password, ready)
			restarts[n]++
			s.st.Logf("", "[全组] %s 还差 %d 场，补打第 %d 轮", n, remain, restarts[n])
			if n == self {
				who, perr := s.participants(ctx, nil)
				if perr != nil {
					fail(n, perr)
					finished[n] = true
					continue
				}
				if err := s.batch.Start(Plan{Rounds: rounds, Who: who, EntryMode: "flexible"}); err != nil {
					fail(n, err)
					finished[n] = true
					continue
				}
			} else {
				if err := s.startChildBatch(ctx, child, ready[n].addrs, rounds); err != nil {
					fail(n, err)
					finished[n] = true
					continue
				}
			}
			phase(n, "打场")
			s.ag.update(n, func(x *agRun) {
				x.idle = 0
				x.started = true
			})
		}
		if allDone {
			s.writeRunResult(names, remainSeen)
			s.checkGroupTables(names, startedAt)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// groupRemaining 数这一组今天还差多少场（按每个号 12 场算），
// 顺便数出"一场没打"的号：只有这些号才需要主号先垫一场本金。
func (s *Server) groupRemaining(name, self string, ready map[string]*agReady) (int, int, *big.Int, error) {
	rd := ready[name]
	if rd == nil || len(rd.addrs) == 0 {
		return 0, 0, nil, fmt.Errorf("没有账号信息")
	}
	matches := map[common.Address]uint64{}
	claimable := new(big.Int)
	if name == self {
		for _, row := range s.st.Snapshot().Rows {
			if row != nil {
				matches[row.Who] = row.MatchesToday
				if row.Total != nil {
					claimable.Add(claimable, row.Total)
				}
			}
		}
	} else {
		c := s.ag.child(name)
		if c == nil {
			return 0, 0, nil, fmt.Errorf("没有实例")
		}
		var st agState
		if err := c.call("/api/state", nil, &st); err != nil {
			return 0, 0, nil, err
		}
		for _, row := range st.Rows {
			matches[common.HexToAddress(row.Who)] = row.MatchesToday
			claimable.Add(claimable, unitsToWei(row.Total))
		}
	}
	// 缺场只统计限号名单内的号：名单外的号本来就不打，不能算进"没打满"。
	expect := rd.addrs
	if allow := s.playOnlyForGroup(name); len(allow) > 0 {
		set := make(map[common.Address]bool, len(allow))
		for _, a := range allow {
			set[a] = true
		}
		keep := make([]string, 0, len(expect))
		for _, a := range expect {
			if set[common.HexToAddress(a)] {
				keep = append(keep, a)
			}
		}
		if len(keep) > 0 {
			expect = keep
		}
	}
	remain, zero := 0, 0
	for _, a := range expect {
		m := matches[common.HexToAddress(a)]
		if m == 0 {
			zero++
		}
		if m < MaxMatchesPerDay {
			remain += MaxMatchesPerDay - int(m)
		}
	}
	return remain, zero, claimable, nil
}

// playOnlyForGroup 读某个组的 play-only.json（限号名单）。没有就返回 nil。
func (s *Server) playOnlyForGroup(name string) []common.Address {
	raw, err := os.ReadFile(filepath.Join(s.groupRoot(), name, "play-only.json"))
	if err != nil {
		return nil
	}
	var v struct {
		Addresses []string `json:"addresses"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	out := make([]common.Address, 0, len(v.Addresses))
	for _, a := range v.Addresses {
		if strings.TrimSpace(a) != "" {
			out = append(out, common.HexToAddress(strings.TrimSpace(a)))
		}
	}
	return out
}

// unitsToWei 把界面上那种"123.4567"的字符串换成 wei。
func unitsToWei(s string) *big.Int {
	out := new(big.Int)
	s = strings.TrimSpace(s)
	if s == "" {
		return out
	}
	f, ok := new(big.Float).SetString(s)
	if !ok {
		return out
	}
	f.Mul(f, new(big.Float).SetInt(big.NewInt(1e18)))
	if v, _ := f.Int(nil); v != nil {
		return v
	}
	return out
}

// reauthorize 补打前把入场额度补回"一天 12 场"。
// 打满 12 场后额度正好用光，不补的话下一轮模拟会全部失败（表现就是"0/17 能入场"）。
func (s *Server) reauthorize(ctx context.Context, name, self, password string, ready map[string]*agReady) {
	rd := ready[name]
	if rd == nil || len(rd.addrs) == 0 {
		return
	}
	if name == self {
		addrs := make([]common.Address, 0, len(rd.addrs))
		for _, a := range rd.addrs {
			addrs = append(addrs, common.HexToAddress(a))
		}
		if err := s.run.Prepare(ctx, addrs); err != nil {
			s.st.Logf("warn", "[全组] %s 补授权没成功：%v", name, err)
		}
		return
	}
	c := s.ag.child(name)
	if c == nil {
		return
	}
	if err := s.callRetry(ctx, c, "/api/prepare", "补授权", map[string]any{"addresses": rd.addrs}); err != nil {
		s.st.Logf("warn", "[全组] %s 补授权没成功：%v", name, err)
	}
}

// groupMasterHas 看这一组主号余额够不够 need。
func (s *Server) groupMasterHas(ctx context.Context, name string, ready map[string]*agReady, need *big.Int) bool {
	rd := ready[name]
	if rd == nil {
		return false
	}
	bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	bal, err := s.chain.tokenBalance(bctx, Mainnet.Token, rd.master)
	if err != nil || bal == nil {
		return true // 读不到就别乱归集，交给后面的借款逻辑
	}
	return bal.Cmp(need) >= 0
}

// fundIsolated 这组不参与跨组借币：孙总1组单独核算，只用自己的钱。
// 需要临时改时用环境变量 DREAMBOT_ISOLATED_GROUPS="组A,组B" 覆盖。
func fundIsolated(name string) bool {
	if v := strings.TrimSpace(os.Getenv("DREAMBOT_ISOLATED_GROUPS")); v != "" {
		for _, n := range strings.Split(v, ",") {
			if strings.TrimSpace(n) == name {
				return true
			}
		}
		return false
	}
	return name == "孙总1组"
}

// ensureGroupFunds 某个组主号余额不够就打借条：从余额最多的组调过来。
// 已经打满的组不再需要留本金，它的余额可以整笔借出去。
// 隔离组（孙总1组）既不借入也不借出。
func (s *Server) ensureGroupFunds(ctx context.Context, name, self, password string, ready map[string]*agReady, need *big.Int, finished map[string]bool) {
	target := ready[name]
	if target == nil || need.Sign() <= 0 {
		return
	}
	if fundIsolated(name) {
		s.st.Logf("", "[资金] %s 是隔离组，只用本组的钱，不向其他组借", name)
		return
	}
	bctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	bal, err := s.chain.tokenBalance(bctx, Mainnet.Token, target.master)
	cancel()
	if err != nil || bal == nil {
		s.st.Logf("warn", "[资金] 读 %s 主号余额失败：%v", name, err)
		return
	}
	if bal.Cmp(need) >= 0 {
		return
	}
	gap := new(big.Int).Sub(need, bal)
	s.st.Logf("", "[资金] %s 还差 %s fLGNS，开始向其他组借", name, fmtUnits(gap))
	type donor struct {
		name    string
		surplus *big.Int
	}
	var donors []donor
	for other, rd := range ready {
		if other == name || rd == nil || rd.master == (common.Address{}) {
			continue
		}
		if fundIsolated(other) {
			continue // 隔离组的钱不参与调配
		}
		dctx, dcancel := context.WithTimeout(ctx, 20*time.Second)
		b, derr := s.chain.tokenBalance(dctx, Mainnet.Token, rd.master)
		dcancel()
		if derr != nil || b == nil {
			continue
		}
		floor := new(big.Int).Mul(big.NewInt(int64(rd.seats*fundSharePerSeat)), big.NewInt(1e18))
		if finished[other] {
			floor = new(big.Int) // 打满的组不用再留本金
		}
		surplus := new(big.Int).Sub(b, floor)
		if surplus.Sign() > 0 {
			donors = append(donors, donor{name: other, surplus: surplus})
		}
	}
	sort.Slice(donors, func(i, j int) bool { return donors[i].surplus.Cmp(donors[j].surplus) > 0 })
	for _, d := range donors {
		if gap.Sign() <= 0 {
			break
		}
		take := new(big.Int).Set(gap)
		if take.Cmp(d.surplus) > 0 {
			take.Set(d.surplus)
		}
		if err := s.sendFrom(ctx, d.name, self, target.master, take, password); err != nil {
			s.st.Logf("warn", "[资金] %s → %s 借 %s 失败：%v", d.name, name, fmtUnits(take), err)
			continue
		}
		s.st.Logf("ok", "[资金] %s → %s 借到 %s fLGNS", d.name, name, fmtUnits(take))
		gap.Sub(gap, take)
		d.surplus.Sub(d.surplus, take)
	}
	if gap.Sign() > 0 {
		s.st.Logf("warn", "[资金] %s 还差 %s fLGNS，其他组也没余量了", name, fmtUnits(gap))
	}
}

// agGroupResult / agRunResult 是全组跑完后的自检结果，收尾脚本据此判断能不能推群。
type agGroupResult struct {
	Name      string `json:"name"`
	Missing   int    `json:"missing"`
	Harvested bool   `json:"harvested"`
	Phase     string `json:"phase"`
	Error     string `json:"error"`
}

type agRunResult struct {
	Date       string          `json:"date"`
	FinishedAt string          `json:"finishedAt"`
	OK         bool            `json:"ok"`
	Groups     []agGroupResult `json:"groups"`
}

func (s *Server) writeRunResult(names []string, remain map[string]int) {
	res := agRunResult{
		Date:       todayCST(),
		FinishedAt: time.Now().Format("2006-01-02 15:04:05"),
		OK:         true,
	}
	for _, n := range names {
		r := s.runInfo(n)
		g := agGroupResult{Name: n, Missing: remain[n]}
		if r != nil {
			g.Phase = r.Phase
			g.Error = r.Error
			g.Harvested = r.Phase == "完成" && r.Error == ""
		}
		if g.Missing > 0 || !g.Harvested || g.Error != "" {
			res.OK = false
		}
		res.Groups = append(res.Groups, g)
	}
	if body, err := json.MarshalIndent(res, "", "  "); err == nil {
		path := filepath.Join(filepath.Dir(s.groupRoot()), "全组结果.json")
		if err := atomicPrivateWrite(path, body); err == nil {
			if res.OK {
				s.st.Logf("ok", "[全组] 自检通过：全部账号打满、归集完成")
			} else {
				s.st.Logf("warn", "[全组] 自检没过：还有号没打满或没归集，详见 全组结果.json")
			}
		}
	}
	s.reportHook(res.OK)
}

// reportHook 自检通过就立刻跑配置好的收尾命令（推图表），不用等 cron。
func (s *Server) reportHook(ok bool) {
	cmd := os.Getenv("DREAMBOT_REPORT_CMD")
	if cmd == "" {
		return
	}
	tag := "失败"
	if ok {
		tag = "通过"
	}
	s.st.Logf("", "[全组] 自检%s，立刻执行收尾：%s", tag, cmd)
	go func() {
		c := exec.Command("/bin/sh", "-c", cmd)
		if out, err := c.CombinedOutput(); err != nil {
			s.st.Logf("warn", "[全组] 收尾命令失败：%v %s", err, strings.TrimSpace(string(out)))
		} else {
			s.st.Logf("ok", "[全组] 收尾命令完成")
		}
	}()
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

// callRetry 把"上一笔交易还没确认 / 超时"这类临时错误重试几次，
// 给上一笔交易留出上链时间，避免一次抖动就让整组失败。
func (s *Server) callRetry(ctx context.Context, c *agChild, path, label string, body any) error {
	const attempts = 4
	var last error
	for attempt := 1; attempt <= attempts; attempt++ {
		err := c.call(path, body, nil)
		if err == nil {
			return nil
		}
		last = err
		if !transientCallError(err) || attempt == attempts {
			break
		}
		// 上一笔交易卡住时，先让那个实例自己核查/重发一次，再等它上链
		if strings.Contains(err.Error(), "尚未确认") {
			_ = c.call("/api/transaction/recover", nil, nil)
		}
		s.st.Logf("warn", "[全组] %s %s没成功（%v），等 20 秒再试（第 %d/%d 次）", c.name, label, err, attempt, attempts-1)
		select {
		case <-time.After(20 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return last
}

// transientCallError 判断是不是"等一下再来"就能过去的错误。
func transientCallError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, key := range []string{
		"尚未确认", "context deadline exceeded", "超时", "timeout",
		"connection reset", "EOF", "502", "503", "504", "busy", "正在",
	} {
		if strings.Contains(msg, key) {
			return true
		}
	}
	return false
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
	// 没委托时这些调用等于没发，prepare 会在链上读名册时发现缺人。
	if err := s.callRetry(ctx, c, "/api/delegate", "委托", map[string]any{"addresses": addrs}); err != nil && !strings.Contains(err.Error(), "已经委托") {
		return nil, fmt.Errorf("委托失败：%w", err)
	}
	// 委托后再读一次状态，拿最新的名册人数
	_ = c.call("/api/state", nil, &st)
	if st.Overview.Total < float64(len(addrs)) {
		if err := s.callRetry(ctx, c, "/api/roster/add", "加名册", map[string]any{"addresses": addrs}); err != nil {
			return nil, fmt.Errorf("加入名册失败：%w", err)
		}
	}
	if err := s.callRetry(ctx, c, "/api/prepare", "拜师授权", map[string]any{"addresses": addrs}); err != nil {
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
		for {
			if need.Sign() <= 0 {
				break
			}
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
		if fundIsolated(n) {
			continue // 隔离组不参与整体调剂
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
	}
	// 借完还差多少，如实报出来
	left := map[string]*big.Int{}
	for _, it := range items {
		if it.bal.Cmp(it.floor) < 0 {
			left[it.name] = new(big.Int).Sub(it.floor, it.bal)
		}
	}
	for _, m := range moves {
		if v, ok := left[m.to]; ok {
			v.Sub(v, m.amount)
		}
	}
	for name, need := range left {
		if need.Sign() > 0 {
			s.st.Logf("warn", "[资金] %s 还差 %s fLGNS，其他组也没余量了", name, fmtUnits(need))
		}
	}
	// —— POL（gas）互助：钱总三组之间互相借，孙总1组隔离不参与 ——
	// 注意：主号已委托到合约时收不了原生 POL（会回滚），所以只给"未委托"的主号补。
	type polInfo struct {
		name  string
		addr  common.Address
		bal   *big.Int
		deleg bool
	}
	var pols []polInfo
	for _, n := range names {
		rd := ready[n]
		if rd == nil || rd.master == (common.Address{}) || fundIsolated(n) {
			continue
		}
		bctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		b, berr := s.chain.nativeBalance(bctx, rd.master)
		code, cerr := s.chain.CodeAt(bctx, rd.master)
		cancel()
		if berr != nil || b == nil {
			s.st.Logf("warn", "[资金] 读 %s 主号 POL 失败：%v", n, berr)
			continue
		}
		pols = append(pols, polInfo{name: n, addr: rd.master, bal: b, deleg: cerr == nil && len(code) > 0})
	}
	gp := s.chain.GasPrice()
	if gp == nil || gp.Sign() <= 0 {
		gp = big.NewInt(36_000_000_000)
	}
	// 每个主号留保底：0.3 POL 或 60 万 gas，保证以后还能撤委托/转币
	reserve := new(big.Int).Mul(gp, big.NewInt(600_000))
	if floor := big.NewInt(300_000_000_000_000_000); reserve.Cmp(floor) < 0 {
		reserve = floor
	}
	// 一个主号想继续打，至少要有 2 POL 或 300 万 gas 的周转
	want := new(big.Int).Mul(gp, big.NewInt(3_000_000))
	if floor := big.NewInt(2_000_000_000_000_000_000); want.Cmp(floor) < 0 {
		want = floor
	}
	for i := range pols {
		rec := &pols[i]
		if rec.bal.Cmp(want) >= 0 {
			continue
		}
		if rec.deleg {
			// 新版 Squad 加了 receive()：委托状态下也能直接收 POL；旧版合约没有 receive 会回滚
			if !s.chain.canReceiveNative(ctx, rec.addr) {
				s.st.Logf("warn", "[资金] %s 主号 POL 只有 %s，已委托的旧版合约收不了 POL（先部署新版/撤委托才能补）", rec.name, fmtUnits(rec.bal))
				continue
			}
		}
		gap := new(big.Int).Sub(want, rec.bal)
		// 从 POL 最富余的组借
		donor := -1
		var best *big.Int
		for j := range pols {
			if j == i {
				continue
			}
			avail := new(big.Int).Sub(pols[j].bal, reserve)
			if avail.Sign() <= 0 {
				continue
			}
			if best == nil || avail.Cmp(best) > 0 {
				best = avail
				donor = j
			}
		}
		if donor < 0 {
			s.st.Logf("warn", "[资金] %s 主号 POL 只有 %s，其他组也没有余量", rec.name, fmtUnits(rec.bal))
			continue
		}
		amt := gap
		if amt.Cmp(best) > 0 {
			amt = best
		}
		if err := s.sendPolFrom(ctx, pols[donor].name, self, rec.addr, amt, password); err != nil {
			s.st.Logf("warn", "[资金] %s → %s 借 %s POL 失败：%v", pols[donor].name, rec.name, fmtUnits(amt), err)
			continue
		}
		pols[donor].bal = new(big.Int).Sub(pols[donor].bal, amt)
		rec.bal = new(big.Int).Add(rec.bal, amt)
		s.st.Logf("ok", "[资金] %s → %s 借到 %s POL（gas 互助）", pols[donor].name, rec.name, fmtUnits(amt))
	}
}

// sendPolFrom 让某个组的主号把 POL 转给另一个组的主号（只用于还没委托的主号）。
func (s *Server) sendPolFrom(ctx context.Context, donor, self string, to common.Address, amount *big.Int, password string) error {
	if donor == self {
		return s.run.SendValue(ctx, to, amount)
	}
	c := s.ag.child(donor)
	if c == nil {
		return fmt.Errorf("没有这个组的实例")
	}
	return s.callRetry(ctx, c, "/api/send-value", "转 POL", map[string]any{
		"to": to.Hex(), "amount": fmtUnits(amount), "password": password,
	})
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
	return s.callRetry(ctx, c, "/api/send", "转账", map[string]any{
		"to": to.Hex(), "amount": fmtUnits(amount), "password": password,
	})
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

// ensureSelfContract 当前窗口这组没连合约时自动接上：
// 先等解锁后的异步载入，再用本机保存的地址，最后按主号扫链上已部署的合约。
// 全程不部署新合约，避免影响别的设备上正在用的那份。
func (s *Server) ensureSelfContract(ctx context.Context) error {
	if s.run.Config() != nil {
		return nil
	}
	// 刚解锁时合约是异步载入的，先给 20 秒，别急着报“没连接过合约”
	deadline := time.Now().Add(20 * time.Second)
	for s.run.Config() == nil && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if s.run.Config() != nil {
		return nil
	}
	if saved := strings.TrimSpace(s.settings.Get().Contract); saved != "" {
		if addr, err := parseAddr(saved); err == nil {
			if aerr := s.run.Attach(ctx, addr); aerr == nil {
				return s.saveConnection()
			}
		}
	}
	if found, derr := s.discoverContract(ctx); derr == nil && found != (common.Address{}) {
		if aerr := s.run.Attach(ctx, found); aerr == nil {
			_ = s.saveConnection()
			s.st.Logf("ok", "已自动接上主号部署过的合约 %s（没有重新部署）", short(found))
			return nil
		}
	}
	return fmt.Errorf("这个组还没有合约：在「设置」里载入或部署一次，之后就能直接一键全组")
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


// groupIsPaused 读取某组的 keys.json.settings.json，判断是否“暂停参赛（只监控）”。
func groupIsPaused(root, name string) bool {
	b, err := os.ReadFile(filepath.Join(root, name, "keys.json.settings.json"))
	if err != nil {
		return false
	}
	var v struct {
		Paused bool `json:"paused"`
	}
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	return v.Paused
}


// usableGroups 过滤出能参加「一键全组」的组：
//   - 必须已经设主号 + 连上合约（一野 1/2/3 组这种没配置的跳过，别让全组直接失败）
//   - 同一个主号只保留设置最新的那个组（避免 钱总2组 / 钱总2组新 同主号重复跑）
func usableGroups(root string, names []string) (ok []string, skipped []string) {
	type info struct {
		master string
		at     time.Time
	}
	winners := map[string]string{}
	infos := map[string]info{}
	for _, n := range names {
		raw, err := os.ReadFile(filepath.Join(root, n, "keys.json.settings.json"))
		if err != nil {
			skipped = append(skipped, n+"(没设置)")
			continue
		}
		var st struct {
			Master   string `json:"master"`
			Contract string `json:"contract"`
		}
		if json.Unmarshal(raw, &st) != nil || strings.TrimSpace(st.Master) == "" || strings.TrimSpace(st.Contract) == "" {
			skipped = append(skipped, n+"(没主号/合约)")
			continue
		}
		m := strings.ToLower(strings.TrimSpace(st.Master))
		mi := info{master: m}
		if fi, err := os.Stat(filepath.Join(root, n, "keys.json.settings.json")); err == nil {
			mi.at = fi.ModTime()
		}
		infos[n] = mi
		if prev, dup := winners[m]; dup {
			if mi.at.After(infos[prev].at) {
				winners[m] = n
			}
		} else {
			winners[m] = n
		}
	}
	for _, n := range names {
		mi, has := infos[n]
		if !has {
			continue
		}
		if winners[mi.master] == n {
			ok = append(ok, n)
		} else {
			skipped = append(skipped, n+"(与"+winners[mi.master]+"同主号)")
		}
	}
	return ok, skipped
}

func (s *Server) handleAllGroups(w http.ResponseWriter, r *http.Request) {
	root := s.groupRoot()
	names := listGroups(root)
	usable, skippedUnready := usableGroups(root, names)
	running, runs := s.ag.snapshot()
	self := s.currentGroup()
	var paused []string
	for _, n := range names {
		if groupIsPaused(root, n) {
			paused = append(paused, n)
		}
	}
	s.writeJSON(w, 200, map[string]any{
		"groups":  usable,
		"skipped": skippedUnready,
		"self":    self,
		"running": running,
		"runs":    runs,
		"paused":  paused,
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
	var skippedPaused []string
	seen := map[string]bool{}
	for _, n := range b.Groups {
		if have[n] && !seen[n] {
			seen[n] = true
			if groupIsPaused(root, n) {
				skippedPaused = append(skippedPaused, n)
				continue
			}
			names = append(names, n)
		}
	}
	if len(skippedPaused) > 0 {
		s.st.Logf("warn", "跳过已暂停参赛的组：%s", strings.Join(skippedPaused, "、"))
	}
	usable, skippedUnready := usableGroups(root, names)
	if len(skippedUnready) > 0 {
		s.st.Logf("warn", "跳过不能参加全组的组：%s", strings.Join(skippedUnready, "、"))
	}
	names = usable
	if len(names) == 0 {
		s.fail(w, 400, fmt.Errorf("选中的组都不能参加全组（没设主号/合约，或都已暂停）"))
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
