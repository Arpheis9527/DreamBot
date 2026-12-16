package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"log"
	"net"
	"net/http"
	"os"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

type Server struct {
	ks            *Keystore
	st            *State
	run           *Runner
	batch         *Batch
	chain         *Chain
	token         string
	settings      *SettingsStore
	startContract string
	ag            *allGroups

	// 最近一次批量计划，用于一键重试
	lastPlanMu sync.Mutex
	lastPlan   *Plan

	// 服务器模式
	dailyMu        sync.Mutex
	daily          dailyStore
	dailyOn        bool
	dailyAt        string
	serverPassword []byte
	passwordPath   string
}

func NewServer(ks *Keystore, st *State, run *Runner, b *Batch, c *Chain) (*Server, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	settings, err := LoadSettings(ks.Path()+".settings.json", c.chainID)
	if err != nil {
		return nil, err
	}
	c.journalPath = ks.Path() + ".pending.json"
	run.settings = settings
	return &Server{settings: settings, ks: ks, st: st, run: run, batch: b, chain: c, token: hex.EncodeToString(buf), ag: newAllGroups()}, nil
}

func (s *Server) Token() string { return s.token }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/transaction/recover", s.guard(s.handleRecoverTransaction, true))
	mux.HandleFunc("/api/transaction/speedup", s.guard(s.handleSpeedUpPending, true))
	mux.HandleFunc("/api/transaction/cancel", s.guard(s.handleCancelTransaction, true))
	mux.HandleFunc("/api/transaction/cancel-redeploy", s.guard(s.handleCancelRedeploy, true))
	mux.HandleFunc("/api/settings", s.guard(s.handleSettings, true))
	mux.HandleFunc("/api/derive", s.guard(s.handleDeriveSaved, true))
	mux.HandleFunc("/api/import", s.guard(s.handleImport, true))
	mux.HandleFunc("/api/groups", s.guard(s.handleGroups, false))
	mux.HandleFunc("/api/allgroups", s.guard(s.handleAllGroups, false))
	mux.HandleFunc("/api/allgroups/start", s.guard(s.handleAllGroupsStart, true))
	mux.HandleFunc("/api/allgroups/stop", s.guard(s.handleAllGroupsStop, true))
	mux.HandleFunc("/api/group/switch", s.guard(s.handleGroupSwitch, true))
	mux.HandleFunc("/api/group/create", s.guard(s.handleGroupCreate, true))
	mux.HandleFunc("/api/group/create-mnemonic", s.guard(s.handleGroupCreateMnemonic, true))
	mux.HandleFunc("/api/group/rename", s.guard(s.handleGroupRename, true))
	mux.HandleFunc("/api/group/set-master", s.guard(s.handleSetMaster, true))
	mux.HandleFunc("/api/vault/reload", s.guard(s.handleVaultReload, true))
	// 服务器版操作面板
	mux.HandleFunc("/api/server/state", s.guard(s.handlePanelState, false))
	mux.HandleFunc("/api/server/save", s.guard(s.handlePanelSave, true))
	mux.HandleFunc("/api/server/key", s.guard(s.handlePanelKey, false))
	mux.HandleFunc("/api/server/group", s.guard(s.handlePanelGroup, true))
	mux.HandleFunc("/api/server/verify", s.guard(s.handlePanelVerify, true))
	mux.HandleFunc("/api/server/deploy", s.guard(s.handlePanelDeploy, true))
	mux.HandleFunc("/api/server/action", s.guard(s.handlePanelAction, true))
	mux.HandleFunc("/api/server/open-url", s.guard(s.handlePanelOpenURL, true))
	mux.HandleFunc("/api/server/open-docs", s.guard(s.handlePanelOpenDocs, true))
	mux.HandleFunc("/api/", http.NotFound)
	mux.HandleFunc("/api/mandates/gather", s.guard(s.handleGatherMandates, true))
	mux.HandleFunc("/api/mandates/claim", s.guard(s.handleClaimMandates, true))
	mux.HandleFunc("/api/refresh", s.guard(s.handleRefresh, true))
	mux.HandleFunc("/api/state", s.guard(s.handleState, false))
	mux.HandleFunc("/api/unlock", s.guard(s.handleUnlock, true))
	mux.HandleFunc("/api/lock", s.guard(s.handleLock, true))
	mux.HandleFunc("/api/backup", s.guard(s.handleBackup, true))
	mux.HandleFunc("/api/restore", s.guard(s.handleRestore, true))
	mux.HandleFunc("/api/backups", s.guard(s.handleBackups, false))
	mux.HandleFunc("/api/stats/rebuild", s.guard(s.handleStatsRebuild, true))
	mux.HandleFunc("/api/stats/baseline", s.guard(s.handleStatsBaseline, true))
	mux.HandleFunc("/api/seat/rename", s.guard(s.handleSeatRename, true))
	mux.HandleFunc("/api/mentors", s.guard(s.handleMentors, false))
	mux.HandleFunc("/api/seat/remove", s.guard(s.handleSeatRemove, true))
	mux.HandleFunc("/api/seat/remove-batch", s.guard(s.handleSeatRemoveBatch, true))
	mux.HandleFunc("/api/seat/clean-misbound", s.guard(s.handleCleanMisbound, true))
	mux.HandleFunc("/api/bindings/check", s.guard(s.handleBindingsCheck, false))
	mux.HandleFunc("/api/bindings/autobind", s.guard(s.handleBindingsAutobind, true))
	mux.HandleFunc("/api/champions", s.guard(s.handleChampions, false))
	mux.HandleFunc("/api/champion/keepalive", s.guard(s.handleChampionKeepAlive, true))
	mux.HandleFunc("/api/seat/transfer", s.guard(s.handleSeatTransfer, true))
	mux.HandleFunc("/api/busy/reset", s.guard(s.handleBusyReset, true))
	mux.HandleFunc("/api/update/check", s.guard(s.handleUpdateCheck, false))
	mux.HandleFunc("/api/update/apply", s.guard(s.handleUpdateApply, true))
	mux.HandleFunc("/api/update/status", s.guard(s.handleUpdateStatus, false))
	mux.HandleFunc("/api/deploy", s.guard(s.handleDeploy, true))
	mux.HandleFunc("/api/deploy/force", s.guard(s.handleDeployForce, true))
	mux.HandleFunc("/api/attach", s.guard(s.handleAttach, true))
	mux.HandleFunc("/api/delegate", s.guard(s.handleDelegate, true))
	mux.HandleFunc("/api/delegate/revoke", s.guard(s.handleRevokeDelegation, true))
	mux.HandleFunc("/api/roster/add", s.guard(s.handleRosterAdd, true))
	mux.HandleFunc("/api/send", s.guard(s.handleSend, true))
	mux.HandleFunc("/api/send-value", s.guard(s.handleSendValue, true))
	mux.HandleFunc("/api/roster/remove", s.guard(s.handleRosterRemove, true))
	mux.HandleFunc("/api/prepare", s.guard(s.handlePrepare, true))
	mux.HandleFunc("/api/play", s.guard(s.handlePlay, true))
	mux.HandleFunc("/api/harvest", s.guard(s.handleHarvest, true))
	mux.HandleFunc("/api/direct/play", s.guard(s.handleDirectPlay, true))
	mux.HandleFunc("/api/qr", s.guard(s.handleQR, true))
	mux.HandleFunc("/api/direct/harvest", s.guard(s.handleDirectHarvest, true))
	mux.HandleFunc("/api/fund", s.guard(s.handleFund, true))
	mux.HandleFunc("/api/fundgas", s.guard(s.handleFundGas, true))
	mux.HandleFunc("/api/sweepgas", s.guard(s.handleSweepGas, true))
	mux.HandleFunc("/api/batch/start", s.guard(s.handleBatchStart, true))
	mux.HandleFunc("/api/batch/retry", s.guard(s.handleBatchRetry, true))
	mux.HandleFunc("/api/batch/stop", s.guard(s.handleBatchStop, true))
	mux.HandleFunc("/api/health", s.guard(s.handleHealth, false))
	mux.HandleFunc("/api/daily/status", s.guard(s.handleDailyStatus, false))
	mux.HandleFunc("/api/daily/run", s.guard(s.handleDailyRun, true))
	mux.HandleFunc("/api/harvest/all", s.guard(s.handleHarvestAll, true))
	mux.HandleFunc("/api/batch/harvest", s.guard(s.handleBatchHarvest, true))
	mux.Handle("/", uiHandler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// frame-ancestors 'self'：服务器版面板通过同源 iframe 嵌入（/server-panel.html），
		// 只放宽到同源，仍禁止第三方站点嵌套本页面。其它 CSP 保持不变。
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) guard(h http.HandlerFunc, write bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method := http.MethodGet
		if write {
			method = http.MethodPost
		}
		if r.Method != method {
			w.Header().Set("Allow", method)
			s.fail(w, 405, fmt.Errorf("只接受 %s", method))
			return
		}

		if !s.hostTrusted(r.Host) {
			s.fail(w, 403, fmt.Errorf("只接受本机访问，收到的 Host 是 %q（如通过域名反代访问，请在服务器环境变量 DREAMBOT_PUBLIC_HOSTS 里填上该域名）", r.Host))
			return
		}

		if o := r.Header.Get("Origin"); o != "" && !s.sameOrigin(o, r.Host) {
			s.fail(w, 403, fmt.Errorf("跨站请求被拒绝"))
			return
		}
		tok := r.Header.Get("X-Token")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
			s.fail(w, 401, fmt.Errorf("访问令牌不对 —— 用启动时打印的那个地址打开页面"))
			return
		}
		h(w, r)
	}
}

func localHost(host string) bool {
	h := stripHostPort(host)
	switch h {
	case "127.0.0.1", "localhost", "::1", "":
		return true
	}
	return false
}

func stripHostPort(host string) string {
	h := strings.TrimSpace(host)
	if i := strings.LastIndex(h, ":"); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	h = strings.Trim(h, "[]")
	return strings.ToLower(h)
}

// hostTrusted：本机地址，或环境变量 DREAMBOT_PUBLIC_HOSTS 里配置的反代域名（逗号分隔）。
func (s *Server) hostTrusted(host string) bool {
	if localHost(host) {
		return true
	}
	h := stripHostPort(host)
	if h == "" {
		return false
	}
	for _, item := range strings.Split(os.Getenv("DREAMBOT_PUBLIC_HOSTS"), ",") {
		if strings.EqualFold(stripHostPort(item), h) {
			return true
		}
	}
	return false
}

func (s *Server) sameOrigin(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	schemeOK := u.Scheme == "http" || (u.Scheme == "https" && !localHost(host))
	if !schemeOK {
		return false
	}
	return strings.EqualFold(u.Host, host)
}

func (s *Server) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) fail(w http.ResponseWriter, code int, err error) {
	s.writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (s *Server) ok(w http.ResponseWriter) {
	s.writeJSON(w, 200, s.snapshot())
}

func (s *Server) snapshot() View {
	// 锁定状态只返回"要不要显示锁屏"所需的最小信息，
	// 账号地址、主号、数据目录一律不下发。
	if s.ks.Locked() {
		return View{Locked: true, HasVault: s.ks.Exists(), Version: appVersion}
	}
	v := s.st.Snapshot()
	v.Version = appVersion
	v.VaultPath = s.ks.Path()
	v.DataDir = filepath.Dir(v.VaultPath)
	v.SystemName = filepath.Base(v.DataDir)
	if v.SystemName == ".data" {
		v.SystemName = filepath.Base(filepath.Dir(v.DataDir))
	}
	var err error
	v.Pending, err = s.chain.pending()
	if err != nil {
		v.PendingError = err.Error()
	}
	if v.Pending != nil {
		if v.Pending.IsCreate() {
			v.Pending.Create = true
		}
		v.Pending.Raw = nil
		if v.Pending.Resolved {
			v.Pending = nil
		}
	}
	v.Champion = s.run.ChampionProgress()
	v.Settings = s.settings.Get()
	v.Locked = s.ks.Locked()
	v.HasVault = s.ks.Exists()
	v.Seats = s.ks.Meta()
	local := make(map[common.Address]bool, len(v.Seats))
	for _, seat := range v.Seats {
		local[common.HexToAddress(seat.Address)] = true
	}
	rows := v.Rows[:0]
	for _, row := range v.Rows {
		if local[row.Who] {
			rows = append(rows, row)
		}
	}
	v.Rows = rows
	v.MnemonicSources = s.ks.MnemonicSources()
	v.ImportCommands = terminalImportCommands(s.ks.Path())
	if lim := s.ks.IdleLimit(); lim > 0 && !s.ks.Locked() {
		if left := lim - s.ks.IdleFor(); left > 0 {
			v.LockIn = int(left.Seconds())
		}
	}
	if m := s.ks.Master(); m != nil {
		v.Master = m.Address.Hex()
	} else {
		for _, meta := range v.Seats {
			if meta.Kind == "master" {
				v.Master = meta.Address
			}
		}
	}
	return v
}

func (s *Server) body(r *http.Request, out any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("请求内容不是合法 JSON: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("请求只能包含一个 JSON 对象")
	}

	return nil
}

func (s *Server) busy(what string, fn func(ctx context.Context) error) error {
	if !s.st.TryBusy(what) {
		// 自愈：批量已结束、或“批量运行”卡住超过 3 分钟时，强制结束并解除。
		if cur := s.st.Busy(); cur == "批量运行" {
			since := s.st.BusySince()
			stuck := !s.batch.Running() || since.IsZero() || time.Since(since) > 3*time.Minute
			if stuck {
				s.st.Logf("warn", "检测到卡住的“批量运行”，已强制结束并解除忙碌")
				if s.batch.Running() {
					s.batch.Stop()
					time.Sleep(500 * time.Millisecond)
				}
				s.batch.forceIdle()
				s.st.Idle()
				if !s.st.TryBusy(what) {
					return fmt.Errorf("正在%s", s.st.Busy())
				}
			} else {
				return fmt.Errorf("正在%s", s.st.Busy())
			}
		} else {
			return fmt.Errorf("正在%s", s.st.Busy())
		}
	}
	defer s.st.Idle()

	s.ks.Touch()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := fn(ctx); err != nil {
		s.st.Logf("bad", "%s失败：%v", what, err)
		return err
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer rcancel()
	_ = s.run.Refresh(rctx)
	return nil
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, 200, s.snapshot())
}

// requirePassword 为"主号归集/转出"这类操作做二次确认。
func (s *Server) requirePassword(password string) error {
	if len(password) == 0 {
		return fmt.Errorf("此操作需要输入解锁密码确认")
	}
	if err := s.ks.VerifyPassword(password); err != nil {
		return fmt.Errorf("密码不正确")
	}
	return nil
}

// UnlockAtStartup 启动时用口令文件解锁（测试环境/无人值守用）。
func (s *Server) UnlockAtStartup(pw string) error {
	if pw == "" {
		return nil
	}
	if err := s.ks.Unlock(pw); err != nil {
		return err
	}
	s.ks.Touch()
	go func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer rcancel()
		s.restoreConnection(rctx)
	}()
	return nil
}

func (s *Server) handleUnlock(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("解锁", func(ctx context.Context) error {
		return s.ks.Unlock(b.Password)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ks.Touch()
	// 连链上节点放到后台：解锁请求立即返回，不再让界面干等 RPC
	go func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer rcancel()
		s.restoreConnection(rctx)
		_ = rebuildStatsFiles(filepath.Dir(s.groupRoot()))
	}()
	if d := s.ks.IdleLimit(); d > 0 {
		s.st.Logf("ok", "已解锁，%d 个号 —— 空闲 %s 后自动上锁", len(s.ks.Seats()), d)
	} else {
		s.st.Logf("ok", "已解锁，%d 个号", len(s.ks.Seats()))
	}
	s.ok(w)
}

func (s *Server) handleLock(w http.ResponseWriter, r *http.Request) {
	if !s.st.TryBusy("上锁") {
		s.fail(w, 400, fmt.Errorf("请先停止运行并等待当前交易完成"))
		return
	}
	defer s.st.Idle()
	// 上锁前先取消全部授权，避免私钥离开内存后链上还留着代操作权限
	if !s.ks.Locked() {
		var addrs []common.Address
		for _, row := range s.st.Snapshot().Rows {
			if row != nil && row.Delegated {
				addrs = append(addrs, row.Who)
			}
		}
		if len(addrs) > 0 {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
			if err := s.run.RevokeDelegation(ctx, addrs); err != nil {
				s.st.Logf("warn", "取消授权失败（仍然上锁）：%v", err)
			} else {
				s.st.Logf("ok", "已取消全部授权")
			}
			cancel()
		}
	}
	s.ks.Lock()
	s.st.Logf("", "已上锁")
	s.ok(w)
}


// sweepOneBeforeDelete 删除账号前检查资产。
// 注意：主号是 7702 委托账户，原生 POL 转给主号会回滚（白烧 gas），
// 所以这里不再尝试“收 gas”；只剩小额 POL 的号直接放行删除。
func (s *Server) sweepOneBeforeDelete(ctx context.Context, a common.Address) (token, claimable, native *big.Int, err error) {
	return s.chain.accountAssets(ctx, a)
}

func (s *Server) handleSeatRemove(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Address  string `json:"address"`
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	pw := b.Password
	if pw == "" {
		s.fail(w, 400, fmt.Errorf("要输密码 —— 删号需要重新加密整个文件"))
		return
	}
	addr, err := parseAddr(b.Address)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("删除账号", func(ctx context.Context) error {
		// 删除前自检链上资产：只剩 gas(POL) 的，先自动转回主号；其余资产仍拒绝删除。
		token, claimable, native, aerr := s.sweepOneBeforeDelete(ctx, addr)
		if aerr != nil {
			return fmt.Errorf("删除前检查链上资产失败，已拒绝删除：%w", aerr)
		}
		if token.Sign() > 0 || claimable.Sign() > 0 || native.Cmp(big.NewInt(100_000_000_000_000_000)) > 0 {
			return fmt.Errorf("这个账号里还有资产，先领取并转出再删：DLGNS %s，可领取 %s，POL %s",
				formatUnits(token, 4), formatUnits(claimable, 4), formatUnits(native, 6))
		}
		if err := s.ks.RemoveSeat(pw, addr); err != nil {
			return err
		}
		if err := s.settings.Update(func(v *Settings) {
			kept := v.Selected[:0]
			for _, a := range v.Selected {
				if common.HexToAddress(a) != addr {
					kept = append(kept, a)
				}
			}
			v.Selected = kept
		}); err != nil {
			s.st.Logf("warn", "账号已删除，但保存选择状态失败：%v", err)
		}
		return nil
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("", "移除 %s", short(addr))
	s.ok(w)
}

// handleSeatRemoveBatch 批量删除账号：先逐个检查链上资产，有资产的整个请求拒绝删除。

// misboundCandidates 找出“上级不是当前主号、且从未中奖”的本地账号（不含主号）。
func (s *Server) misboundCandidates(ctx context.Context) ([]common.Address, map[common.Address]uint64, error) {
	master := s.ks.Master()
	if master == nil {
		return nil, nil, fmt.Errorf("密钥库里没有主号")
	}
	var addrs []common.Address
	for _, st := range s.ks.Seats() {
		if st.Address != master.Address {
			addrs = append(addrs, st.Address)
		}
	}
	if len(addrs) == 0 {
		return nil, nil, nil
	}
	bounds, err := s.chain.arenaMasterOfBatch(ctx, addrs)
	if err != nil {
		return nil, nil, fmt.Errorf("读取绑定关系失败：%w", err)
	}
	counts, err := s.chain.championCounts(ctx, addrs)
	if err != nil {
		return nil, nil, fmt.Errorf("读取影帝次数失败：%w", err)
	}
	var out []common.Address
	for _, a := range addrs {
		b := bounds[a]
		if b == (common.Address{}) || b == master.Address {
			continue // 没绑定或绑对了，不动
		}
		if counts[a] > 0 {
			continue // 已中奖：无论绑没绑错都保留
		}
		out = append(out, a)
	}
	return out, counts, nil
}

// handleCleanMisbound 清理绑定错误且从未中奖的账号。
// DryRun=true 只预览；正式清理需要密码，会先尽量把资产归集到主号再删号。
func (s *Server) handleCleanMisbound(w http.ResponseWriter, r *http.Request) {
	var b struct {
		DryRun   bool   `json:"dryRun"`
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("先解锁"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	candidates, counts, err := s.misboundCandidates(ctx)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if b.DryRun {
		keptWinners := 0
		master := s.ks.Master()
		var addrs []common.Address
		for _, st := range s.ks.Seats() {
			if master != nil && st.Address == master.Address {
				continue
			}
			addrs = append(addrs, st.Address)
		}
		if bounds, berr := s.chain.arenaMasterOfBatch(ctx, addrs); berr == nil {
			for _, a := range addrs {
				if counts[a] > 0 && bounds[a] != (common.Address{}) && bounds[a] != master.Address {
					keptWinners++
				}
			}
		}
		sample := make([]string, 0, 10)
		for i, a := range candidates {
			if i >= 10 {
				break
			}
			sample = append(sample, short(a))
		}
		s.writeJSON(w, 200, map[string]any{
			"dryRun":       true,
			"count":        len(candidates),
			"sample":       sample,
			"keptWinners":  keptWinners,
			"totalSeats":   len(s.ks.Seats()),
		})
		return
	}
	if len(candidates) == 0 {
		s.fail(w, 400, fmt.Errorf("没有需要清理的账号（绑错但未中奖的号）"))
		return
	}
	if b.Password == "" {
		s.fail(w, 400, fmt.Errorf("删除账号需要输入密钥库密码"))
		return
	}
	var cleaned, skipped []string
	err = s.busy("清理绑定错误账号", func(ctx context.Context) error {
		sq, master, err := s.run.ready()
		if err != nil {
			return err
		}
		// 1) 先把资产尽量归集到主号
		for start := 0; start < len(candidates); start += 8 {
			end := min(start+8, len(candidates))
			chunk := candidates[start:end]
			if _, err := sq.HarvestSome(ctx, master, chunk); err != nil {
				s.st.Logf("warn", "清理前归集 %d~%d 个号失败：%v", start+1, end, err)
			}
		}
		// 2) 逐个确认：还有资产 / 在局内 / 有未结算的都跳过
		var removable []common.Address
		for _, a := range candidates {
			pulse, perr := sq.Pulse(ctx, a)
			if perr != nil {
				skipped = append(skipped, short(a)+"（状态读取失败）")
				continue
			}
			if pulse.Seated || (pulse.Locked != nil && pulse.Locked.Sign() > 0) {
				skipped = append(skipped, short(a)+"（在局内/有未结算）")
				continue
			}
			token, claimable, native, aerr := s.sweepOneBeforeDelete(ctx, a)
			if aerr != nil {
				skipped = append(skipped, short(a)+"（资产检查失败）")
				continue
			}
			if token.Sign() > 0 || claimable.Sign() > 0 || native.Cmp(big.NewInt(100_000_000_000_000_000)) > 0 {
				skipped = append(skipped, fmt.Sprintf("%s（还有资产 DLGNS %s / 可领 %s / POL %s）",
					short(a), formatUnits(token, 4), formatUnits(claimable, 4), formatUnits(native, 6)))
				continue
			}
			removable = append(removable, a)
		}
		if len(removable) == 0 {
			return fmt.Errorf("没有可以安全删除的账号，全部被跳过：%s", strings.Join(skipped, "；"))
		}
		removed, err := s.ks.RemoveSeats(b.Password, removable)
		if err != nil {
			return err
		}
		drop := map[common.Address]bool{}
		for _, a := range removable {
			drop[a] = true
			cleaned = append(cleaned, short(a))
		}
		if err := s.settings.Update(func(v *Settings) {
			kept := v.Selected[:0]
			for _, a := range v.Selected {
				if !drop[common.HexToAddress(a)] {
					kept = append(kept, a)
				}
			}
			v.Selected = kept
		}); err != nil {
			s.st.Logf("warn", "账号已清理，但保存选择状态失败：%v", err)
		}
		s.st.Logf("ok", "清理绑定错误账号：删除 %d 个，跳过 %d 个", removed, len(skipped))
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.writeJSON(w, 200, map[string]any{"cleaned": cleaned, "skipped": skipped})
}

func (s *Server) handleSeatRemoveBatch(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Addresses []string `json:"addresses"`
		Password  string   `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if b.Password == "" {
		s.fail(w, 400, fmt.Errorf("要输密码 —— 删号需要重新加密整个文件"))
		return
	}
	if len(b.Addresses) == 0 {
		s.fail(w, 400, fmt.Errorf("没有选择要删除的账号"))
		return
	}
	addrs := make([]common.Address, 0, len(b.Addresses))
	for _, raw := range b.Addresses {
		a, err := parseAddr(raw)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		addrs = append(addrs, a)
	}
	var removed int
	err := s.busy("批量删除账号", func(ctx context.Context) error {
		var blocked []string
		for _, a := range addrs {
			token, claimable, native, aerr := s.sweepOneBeforeDelete(ctx, a)
			if aerr != nil {
				return fmt.Errorf("检查 %s 的链上资产失败，已取消删除：%w", short(a), aerr)
			}
			if token.Sign() > 0 || claimable.Sign() > 0 || native.Cmp(big.NewInt(100_000_000_000_000_000)) > 0 {
				blocked = append(blocked, fmt.Sprintf("%s（DLGNS %s，可领取 %s，POL %s）",
					short(a), formatUnits(token, 4), formatUnits(claimable, 4), formatUnits(native, 6)))
			}
		}
		if len(blocked) > 0 {
			return fmt.Errorf("以下账号还有资产，已取消删除（先领取并转出再删）：%s", strings.Join(blocked, "；"))
		}
		n, err := s.ks.RemoveSeats(b.Password, addrs)
		if err != nil {
			return err
		}
		removed = n
		drop := map[common.Address]bool{}
		for _, a := range addrs {
			drop[a] = true
		}
		if err := s.settings.Update(func(v *Settings) {
			kept := v.Selected[:0]
			for _, a := range v.Selected {
				if !drop[common.HexToAddress(a)] {
					kept = append(kept, a)
				}
			}
			v.Selected = kept
		}); err != nil {
			s.st.Logf("warn", "账号已删除，但保存选择状态失败：%v", err)
		}
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("", "批量删除 %d 个账号", removed)
	s.writeJSON(w, 200, map[string]any{"removed": removed})
}


// handleDeployForce 强制重新部署：忽略“上一笔交易待确认”的拦截，用链上已确认 nonce 直接部署。
func (s *Server) handleDeployForce(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Shifu             string `json:"shifu"`
		ConfirmNonMaster  bool   `json:"confirmNonMaster"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	master := s.ks.Master()
	if master == nil {
		s.fail(w, 400, fmt.Errorf("当前组没有主号，先导入主号"))
		return
	}
	shifu := master.Address
	if strings.TrimSpace(b.Shifu) != "" {
		a, err := parseAddr(b.Shifu)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		if a != master.Address && !b.ConfirmNonMaster {
			s.fail(w, 400, fmt.Errorf("星探不是当前组主号，需要二次确认"))
			return
		}
		shifu = a
	}
	err := s.busy("强制重新部署", func(ctx context.Context) error {
		// 把旧的待确认记录挪走，绕过“上一笔交易尚未确认”的拦截。
		journal := s.ks.Path() + ".pending.json"
		if _, serr := os.Stat(journal); serr == nil {
			bak := journal + ".bak-" + time.Now().Format("20060102-150405")
			if err := os.Rename(journal, bak); err != nil {
				return fmt.Errorf("无法移走旧的待确认记录：%w", err)
			}
			s.st.Logf("", "已把旧的待确认记录移到 %s", filepath.Base(bak))
		}
		nonce, err := s.chain.LatestNonce(ctx, master.Address)
		if err != nil {
			return fmt.Errorf("读取链上 nonce 失败：%w", err)
		}
		if err := validateShifu(ctx, s.chain, shifu); err != nil {
			return err
		}
		s.st.Logf("warn", "强制重新部署：nonce %d，星探 %s", nonce, shifu.Hex())
		addr, err := DeploySquadAt(ctx, s.chain, master, Mainnet, shifu, nonce)
		if err != nil {
			return err
		}
		if err := s.run.attach(ctx, addr, shifu); err != nil {
			return err
		}
		if err := s.saveConnection(); err != nil {
			return err
		}
		s.st.Logf("ok", "新合约已部署并连接：%s", addr.Hex())
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Shifu            string `json:"shifu"`
		ConfirmNonMaster bool   `json:"confirmNonMaster"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	shifu := common.Address{}
	if strings.TrimSpace(b.Shifu) != "" {
		var err error
		if shifu, err = parseAddr(b.Shifu); err != nil {
			s.fail(w, 400, err)
			return
		}
		if master := s.ks.Master(); master != nil && shifu != master.Address && !b.ConfirmNonMaster {
			s.fail(w, 400, fmt.Errorf("星探不是当前组主号（主号 %s）：成员会永久绑到这个地址、不进团队业绩。确认要用 %s 请重新确认",
				master.Address.Hex(), shifu.Hex()))
			return
		}
	}
	if shifu == (common.Address{}) {
		// 默认星探 = 当前组主号（团队业绩进主号）。主号没绑定过上级时先帮它绑到 GENESIS 激活。
		master := s.ks.Master()
		if master == nil {
			s.fail(w, 400, fmt.Errorf("当前组没有主号，先导入主号"))
			return
		}
		shifu = master.Address
	}
	err := s.busy("部署", func(ctx context.Context) error {
		if b.Shifu == "" && s.ks.Master() != nil {
			master := s.ks.Master()
			if err := s.run.EnsureMasterActivated(ctx); err != nil {
				return err
			}
			shifu = master.Address
			s.st.Logf("", "星探使用当前组主号 %s（成员将绑到主号）", short(shifu))
		}
		_, err := s.run.Deploy(ctx, shifu)
		if err != nil {
			return err
		}
		return s.saveConnection()
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleAttach(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Address string `json:"address"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	addr, err := parseAddr(b.Address)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("载入合约", func(ctx context.Context) error {
		if err := s.run.Attach(ctx, addr); err != nil {
			return err
		}
		return s.saveConnection()
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleDelegate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Addresses []string `json:"addresses"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(b.Addresses)
	if err != nil {
		s.fail(w, 400, err)
		return
	}

	if err := s.busy("委托", func(ctx context.Context) error {
		return s.run.Delegate(ctx, who)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleRosterAdd(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Addresses []string `json:"addresses"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(b.Addresses)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("加入名册", func(ctx context.Context) error {
		return s.run.AddMembers(ctx, who)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleRosterRemove(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Address string `json:"address"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	addr, err := parseAddr(b.Address)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("移出名册", func(ctx context.Context) error {
		return s.run.RemoveMember(ctx, addr)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handlePrepare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Addresses []string `json:"addresses"`
	}
	if err := s.body(r, &req); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(req.Addresses)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(who) == 0 {
		s.fail(w, 400, fmt.Errorf("请选择要绑定星探授权的账号"))
		return
	}
	cfg := s.run.Config()
	if cfg == nil {
		s.fail(w, 400, fmt.Errorf("还没连接合约"))
		return
	}
	today := time.Now().In(shanghaiLoc).Format("2006-01-02")
	sig := preparedSignature(cfg.Impl, who, today)
	if cur := s.settings.Get(); cur.PreparedDay == today && cur.PreparedSig == sig {
		s.writeJSON(w, 200, map[string]any{"ok": true, "skipped": true})
		return
	}
	if err := s.busy("绑定星探授权", func(ctx context.Context) error {
		return s.run.Prepare(ctx, who)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	_ = s.settings.Update(func(st *Settings) {
		st.PreparedDay = today
		st.PreparedSig = sig
	})
	s.writeJSON(w, 200, map[string]any{"ok": true, "skipped": false})
}

// preparedSignature 用于缓存当天的绑定星探授权状态：合约/选中账号/游戏日变化就重查。
func preparedSignature(contract common.Address, who []common.Address, day string) string {
	parts := make([]string, 0, len(who))
	for _, a := range who {
		parts = append(parts, strings.ToLower(a.Hex()))
	}
	sort.Strings(parts)
	return strings.ToLower(contract.Hex()) + "|" + day + "|" + strings.Join(parts, ",")
}

func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Address string `json:"address"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddr(b.Address)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.busy("打一局", func(ctx context.Context) error {
		return s.run.PlayOne(ctx, who)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleHarvest(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Address  string `json:"address"`
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	addr, err := parseAddr(b.Address)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	before := s.snapshotAssets([]string{addr.Hex()})
	beforeLineage := s.snapshotLineage([]string{addr.Hex()})
	beforeJiazi := s.snapshotJiazi([]string{addr.Hex()})
	if err := s.busy("收", func(ctx context.Context) error {
		return s.run.HarvestOne(ctx, addr)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.recordReturned(before)
	s.recordLineage(beforeLineage)
	s.recordJiazi(beforeJiazi)
	s.ok(w)
}

func (s *Server) handleBatchStart(w http.ResponseWriter, r *http.Request) {
	var b struct {
		EntryMode string   `json:"entryMode"`
		Rounds    int      `json:"rounds"`
		Who       []string `json:"who"`
		Force     bool     `json:"force"`
		AllowMismatch bool `json:"allowMismatch"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(b.Who)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(who) == 0 {
		s.fail(w, 400, fmt.Errorf("请明确选择至少一个账号"))
		return
	}
	if s.settings.Get().Paused {
		s.fail(w, 400, fmt.Errorf("该组已暂停参赛（只监控）；要开打请先在设置里取消“暂停参赛”"))
		return
	}
	if s.dailyDoneToday() && !b.Force {
		s.fail(w, 400, fmt.Errorf("今天已经自动跑过，避免重复消耗；如确需再跑请带 force 标记"))
		return
	}
	if s.st.Busy() == "批量运行" && !s.batch.Running() {
		s.st.Logf("warn", "检测到卡住的“批量运行”状态，已自动解除")
		s.st.Idle()
	}
	if s.batch.Running() || s.st.Busy() != "" {
		s.fail(w, 400, fmt.Errorf("已有操作在运行"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	who, err = s.participants(ctx, who)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	// 开跑前核对绑定：只拦“未中奖的绑错号”；已中奖号不可改绑，保留即可，不再拦开跑。
	if expected, mism, merr := s.run.VerifyMasterBindings(ctx); merr == nil && len(mism) > 0 {
		var nonWinnerMism []BindingMismatch
		winnerMism := 0
		var maddrs []common.Address
		for _, m := range mism {
			maddrs = append(maddrs, common.HexToAddress(m.Address))
		}
		if counts, cerr := s.chain.championCounts(ctx, maddrs); cerr == nil {
			for _, m := range mism {
				if counts[common.HexToAddress(m.Address)] > 0 {
					winnerMism++
				} else {
					nonWinnerMism = append(nonWinnerMism, m)
				}
			}
		} else {
			nonWinnerMism = mism
		}
		if len(nonWinnerMism) > 0 && !b.AllowMismatch {
			sample := ""
			for i, m := range nonWinnerMism {
				if i >= 5 {
					break
				}
				if sample != "" {
					sample += "、"
				}
				bound := "未绑定"
				if m.Bound != "" {
					bound = short(common.HexToAddress(m.Bound))
				}
				sample += short(common.HexToAddress(m.Address)) + "→" + bound
			}
			s.fail(w, 400, fmt.Errorf("有 %d 个未中奖号没有绑定到主号 %s（例如 %s）；继续跑会损失团队返佣。确认要继续请带 allowMismatch 标记",
				len(nonWinnerMism), short(common.HexToAddress(expected)), sample))
			return
		}
		if winnerMism > 0 {
			s.st.Logf("warn", "有 %d 个已中奖号绑定异常：保留、不计入目标、最后打/保活，不拦开跑", winnerMism)
		}
		if len(nonWinnerMism) > 0 {
			s.st.Logf("warn", "有 %d 个未中奖号绑定异常，已按确认继续开跑（建议先清理）", len(nonWinnerMism))
		}
	}
	if err := s.settings.Update(func(v *Settings) { v.Rounds = b.Rounds; v.EntryMode = b.EntryMode }); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ks.Touch()
	// 当天第一次开跑前记录收益基线（彩头/师徒/影帝片酬）
	day := todayCST()
	groupDir := filepath.Dir(s.run.ks.Path())
	if loadIncomeBase(groupDir, day) == nil {
		rctx, rcancel := context.WithTimeout(context.Background(), 60*time.Second)
		if err := s.run.Refresh(rctx); err != nil {
			s.st.Logf("warn", "开跑前刷新余额失败，收益基线可能不准：%v", err)
		}
		rcancel()
		if rows := s.st.Snapshot().Rows; len(rows) > 0 {
			_ = saveIncomeBase(groupDir, day, rows)
		}
	}

	plan := Plan{Rounds: b.Rounds, Who: who, EntryMode: b.EntryMode}
	if err := s.batch.Start(plan); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.lastPlanMu.Lock()
	p := plan
	p.Who = append([]common.Address(nil), plan.Who...)
	s.lastPlan = &p
	s.lastPlanMu.Unlock()
	s.ok(w)
}

func (s *Server) handleBatchRetry(w http.ResponseWriter, r *http.Request) {
	s.lastPlanMu.Lock()
	p := s.lastPlan
	if p != nil {
		cp := *p
		cp.Who = append([]common.Address(nil), p.Who...)
		p = &cp
	}
	s.lastPlanMu.Unlock()
	if p == nil {
		s.fail(w, 400, fmt.Errorf("没有可重试的批次"))
		return
	}
	if s.batch.Running() || s.st.Busy() != "" {
		s.fail(w, 400, fmt.Errorf("已有操作在运行"))
		return
	}
	if err := s.batch.Start(*p); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleBatchHarvest(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Who      []string `json:"who"`
		Password string   `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(b.Who)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(who) == 0 {
		s.fail(w, 400, fmt.Errorf("请明确选择至少一个账号"))
		return
	}
	s.ks.Touch()
	// 刚跑完时收尾（刷新余额/写表）可能还占着 busy，先等它结束再归集
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if !s.batch.Running() && s.st.Busy() == "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	addrs := make([]string, 0, len(who))
	for _, a := range who {
		addrs = append(addrs, a.Hex())
	}
	before := s.snapshotAssets(addrs)
	beforeLineage := s.snapshotLineage(addrs)
	beforeJiazi := s.snapshotJiazi(addrs)
	var herr error
	for attempt := 1; attempt <= 4; attempt++ {
		herr = s.batch.HarvestNow(who)
		if herr == nil {
			break
		}
		msg := herr.Error()
		if attempt < 4 && (strings.Contains(msg, "未结算") || strings.Contains(msg, "正在") || strings.Contains(msg, "尚未确认")) {
			time.Sleep(4 * time.Second)
			continue
		}
		break
	}
	if herr != nil {
		s.fail(w, 400, herr)
		return
	}
	s.recordReturned(before)
	s.recordLineage(beforeLineage)
	s.recordJiazi(beforeJiazi)
	// 归集后立刻按链上刷新主号余额并重建总表，避免表里余额还是旧值
	root := filepath.Dir(s.groupRoot())
	refreshMasterBalances(r.Context(), s.chain, root)
	if err := rebuildStatsFiles(root); err != nil {
		s.st.Logf("warn", "归集后重建总表失败：%v", err)
	}
	s.ok(w)
}

func (s *Server) handleBatchStop(w http.ResponseWriter, r *http.Request) {
	s.batch.Stop()
	s.ok(w)
}

func (s *Server) handleSweepGas(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Who      []string `json:"who"`
		Password string   `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(b.Who)
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if len(who) == 0 {
		for _, st := range s.ks.Seats() {
			who = append(who, st.Address)
		}
	}
	if len(who) == 0 {
		s.fail(w, 400, fmt.Errorf("没有账号"))
		return
	}
	if err := s.busy("收 gas 币", func(ctx context.Context) error {
		return s.run.SweepGas(ctx, who)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func parseAddr(s string) (common.Address, error) {
	s = strings.TrimSpace(s)
	if !common.IsHexAddress(s) {
		return common.Address{}, fmt.Errorf("%q 不是合法地址", s)
	}
	a := common.HexToAddress(s)
	if a == (common.Address{}) {
		return common.Address{}, fmt.Errorf("地址不能是零地址")
	}
	return a, nil
}

func parseAddrs(in []string) ([]common.Address, error) {
	seen := map[common.Address]bool{}
	var out []common.Address
	for _, value := range in {
		a, err := parseAddr(value)
		if err != nil {
			return nil, err
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out, nil
}

func Listen(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("监听地址 %q 格式不对（要像 127.0.0.1:8910）", addr)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {

		return nil, fmt.Errorf("为了安全只允许绑 127.0.0.1，你写的是 %q", host)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	log.Printf("  监听 %s", ln.Addr())
	return ln, nil
}

func ListenAuto(addr string) (net.Listener, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("监听地址 %q 格式不对（要像 127.0.0.1:8910）", addr)
	}
	base, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("端口 %q 不是数字", portStr)
	}
	var last error
	for i := 0; i < 20; i++ {
		port := base + i
		ln, err := Listen(net.JoinHostPort(host, strconv.Itoa(port)))
		if err == nil {
			if i > 0 {
				log.Printf("  （%d 被别的程序占着，换到 %d）", base, port)
			}
			return ln, nil
		}
		last = err
		// 不能只靠英文错误文本判断“端口被占用”：中文 Windows 的报错是
		// “Only one usage of each socket address ...”，所以这里统一向后试。
	}
	// 固定段都被占了：交给系统分配一个空闲端口，保证程序仍能打开界面。
	if ln, err := Listen(net.JoinHostPort(host, "0")); err == nil {
		log.Printf("  （%d 往后 20 个端口都被占着，改用系统分配的 %s）", base, ln.Addr())
		return ln, nil
	}
	return nil, fmt.Errorf("%d 往后 20 个端口都被占着：%w", base, last)
}

func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || containsFold(err.Error(), "address already in use")
}

func (s *Server) handleRecoverTransaction(w http.ResponseWriter, r *http.Request) {
	if err := s.busy("核查原交易", func(ctx context.Context) error { return s.chain.RecoverPending(ctx) }); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "原交易已确认，请核对状态后继续")
	s.ok(w)
}

// handleSpeedUpPending 用同一 nonce、更高 gas 重发卡住的交易（替换）。
func (s *Server) handleSpeedUpPending(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Hash     string `json:"hash"`
		Contract string `json:"contract,omitempty"`
		GasPrice string `json:"gasPrice"`
	}
	err := s.busy("加速交易", func(ctx context.Context) error {
		h, contract, price, err := s.run.SpeedUpPending(ctx)
		if err != nil {
			return err
		}
		out.Hash = h.Hex()
		if contract != (common.Address{}) {
			out.Contract = contract.Hex()
		}
		out.GasPrice = formatUnits(price, 9)
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	if out.Contract != "" {
		s.st.Logf("ok", "已用 %s gwei 重发；部署完成后的合约地址是 %s，请到设置里载入", out.GasPrice, out.Contract)
	} else {
		s.st.Logf("ok", "已用 %s gwei 重发卡住的交易，等待上链", out.GasPrice)
	}
	s.writeJSON(w, 200, out)
}

// handleCancelTransaction 撤回（取消）卡住的交易。
func (s *Server) handleCancelTransaction(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Hash     string `json:"hash"`
		GasPrice string `json:"gasPrice"`
	}
	err := s.busy("撤回交易", func(ctx context.Context) error {
		h, price, err := s.run.CancelPending(ctx)
		if err != nil {
			return err
		}
		out.Hash = h.Hex()
		out.GasPrice = formatUnits(price, 9)
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "已用 %s gwei 发出撤回交易，等上链后原交易作废", out.GasPrice)
	s.writeJSON(w, 200, out)
}

// handleCancelRedeploy 撤回卡住的部署交易，并重新部署一份新合约。
func (s *Server) handleCancelRedeploy(w http.ResponseWriter, r *http.Request) {
	var out struct {
		CancelHash string `json:"cancelHash"`
		GasPrice   string `json:"gasPrice"`
		Contract   string `json:"contract"`
	}
	err := s.busy("撤回并重新部署", func(ctx context.Context) error {
		h, price, addr, err := s.run.CancelAndRedeploy(ctx)
		if err != nil {
			return err
		}
		out.CancelHash = h.Hex()
		out.GasPrice = formatUnits(price, 9)
		if addr != (common.Address{}) {
			out.Contract = addr.Hex()
		}
		return s.saveConnection()
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "已撤回原交易，并部署新合约 %s", out.Contract)
	s.writeJSON(w, 200, out)
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if s.ks.Locked() || !s.st.TryBusy("刷新链上数据") {
		s.fail(w, 400, fmt.Errorf("请先解锁并等待当前操作结束"))
		return
	}
	defer s.st.Idle()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	if err := s.run.Refresh(ctx); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleGatherMandates(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Who      []string    `json:"who"`
		Revision common.Hash `json:"revision"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	who, err := parseAddrs(b.Who)
	if err == nil {
		err = s.batch.startMandates(who, false, b.Revision)
	}
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

func (s *Server) handleClaimMandates(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Revision common.Hash `json:"revision"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.batch.startMandates(nil, true, b.Revision); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

// handleHarvestAll 把所有本地账号的收益归集回主号（部署工具的"归集"按钮用）。
func (s *Server) handleHarvestAll(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	if err := s.requirePassword(b.Password); err != nil {
		s.fail(w, 400, err)
		return
	}
	if s.batch.Running() || s.st.Busy() != "" {
		s.fail(w, 400, fmt.Errorf("已有操作在运行"))
		return
	}
	seats := s.ks.Seats()
	who := make([]common.Address, 0, len(seats))
	for _, seat := range seats {
		who = append(who, seat.Address)
	}
	if err := s.batch.HarvestNow(who); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "归集完成：%d 个账号", len(who))
	s.ok(w)
}


// handleBindingsAutobind 把未绑定上级的本地账号自动绑定到当前主号。
func (s *Server) handleBindingsAutobind(w http.ResponseWriter, r *http.Request) {
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("先解锁"))
		return
	}
	var bound []common.Address
	var failed []string
	err := s.busy("自动绑定推荐人", func(ctx context.Context) error {
		var addrs []common.Address
		for _, st := range s.ks.Seats() {
			addrs = append(addrs, st.Address)
		}
		var err error
		bound, failed, err = s.run.BindUnboundToMaster(ctx, addrs)
		return err
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	out := make([]string, 0, len(bound))
	for _, a := range bound {
		out = append(out, short(a))
	}
	s.writeJSON(w, 200, map[string]any{"bound": out, "failed": failed})
}

// handleBindingsCheck 检查成员是否都绑定到当前组主号（部署/开跑前核对用）。
func (s *Server) handleBindingsCheck(w http.ResponseWriter, r *http.Request) {
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("先解锁"))
		return
	}
	if _, _, err := s.run.ready(); err != nil {
		s.fail(w, 400, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	master := s.ks.Master()
	if master == nil {
		s.fail(w, 400, fmt.Errorf("密钥库里没有主号"))
		return
	}
	var addrs []common.Address
	for _, st := range s.ks.Seats() {
		if st.Address != master.Address {
			addrs = append(addrs, st.Address)
		}
	}
	bounds, err := s.chain.arenaMasterOfBatch(ctx, addrs)
	if err != nil {
		s.fail(w, 400, fmt.Errorf("读取绑定关系失败：%w", err))
		return
	}
	counts, _ := s.chain.championCounts(ctx, addrs)
	var unbound []string
	var wrong []BindingMismatch
	wrongWinners := 0
	for _, a := range addrs {
		b := bounds[a]
		if b == (common.Address{}) {
			unbound = append(unbound, a.Hex())
			continue
		}
		if b == master.Address {
			continue
		}
		m := BindingMismatch{Address: a.Hex(), Bound: b.Hex()}
		if counts != nil && counts[a] > 0 {
			m.Label = "winner"
			wrongWinners++
		}
		wrong = append(wrong, m)
	}
	masterBound := true
	masterBoundTo := ""
	if mb, merr := s.chain.arenaMasterOfBatch(ctx, []common.Address{master.Address}); merr == nil {
		if mb[master.Address] == (common.Address{}) {
			masterBound = false
		} else {
			masterBoundTo = mb[master.Address].Hex()
		}
	}
	s.writeJSON(w, 200, map[string]any{
		"ok":            len(unbound) == 0 && len(wrong) == 0,
		"expected":      master.Address.Hex(),
		"checked":       len(addrs),
		"unbound":       unbound,
		"mismatches":    wrong,
		"wrongWinners":  wrongWinners,
		"masterBound":   masterBound,
		"masterBoundTo": masterBoundTo,
	})
}

// handleChampionKeepAlive 给中奖号补当天的保活场次（推进片酬释放）。
func (s *Server) handleChampionKeepAlive(w http.ResponseWriter, r *http.Request) {
	if err := s.busy("中奖号保活", func(ctx context.Context) error {
		return s.run.KeepAliveWinners(ctx)
	}); err != nil {
		s.fail(w, 400, err)
		return
	}
	s.ok(w)
}

// handleSeatTransfer 把当前组选中的账号（不含主号）转移到另一个账号组。
// 只移动本机密钥文件；链上名册、7702 委托、资产都留在原地址，不随组转移。
func (s *Server) handleSeatTransfer(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Addresses  []string `json:"addresses"`
		ToGroup    string   `json:"toGroup"`
		Password   string   `json:"password"`
		ToPassword string   `json:"toPassword"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	to := sanitizeGroup(b.ToGroup)
	if to == "" {
		s.fail(w, 400, fmt.Errorf("目标组名不能为空"))
		return
	}
	if to == sanitizeGroup(s.currentGroup()) {
		s.fail(w, 400, fmt.Errorf("目标组不能是当前组"))
		return
	}
	if b.Password == "" || b.ToPassword == "" {
		s.fail(w, 400, fmt.Errorf("要输入当前组密码和目标组密码"))
		return
	}
	if len(b.Addresses) == 0 {
		s.fail(w, 400, fmt.Errorf("没有选择要转移的账号"))
		return
	}
	master := s.ks.Master()
	var addrs []common.Address
	for _, raw := range b.Addresses {
		a, err := parseAddr(raw)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		if master != nil && a == master.Address {
			continue
		}
		addrs = append(addrs, a)
	}
	if len(addrs) == 0 {
		s.fail(w, 400, fmt.Errorf("不能转移主号，请选择队员账号"))
		return
	}
	var added []string
	err := s.busy("转移账号", func(ctx context.Context) error {
		entries, err := s.ks.ExportSeatEntries(b.Password, addrs)
		if err != nil {
			return err
		}
		path := groupVaultPath(s.groupRoot(), to)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("创建目标组目录失败：%w", err)
		}
		target := NewKeystore(path, 0)
		if err := target.Load(); err != nil {
			return err
		}
		added, err = target.AddSeatEntries(b.ToPassword, entries)
		if err != nil {
			return err
		}
		if _, err := s.ks.RemoveSeats(b.Password, addrs); err != nil {
			return fmt.Errorf("已写入目标组，但从当前组移除失败（两边都有，请手动处理）：%w", err)
		}
		drop := map[common.Address]bool{}
		for _, a := range addrs {
			drop[a] = true
		}
		if err := s.settings.Update(func(v *Settings) {
			kept := v.Selected[:0]
			for _, a := range v.Selected {
				if !drop[common.HexToAddress(a)] {
					kept = append(kept, a)
				}
			}
			v.Selected = kept
		}); err != nil {
			s.st.Logf("warn", "账号已转移，但保存选择状态失败：%v", err)
		}
		return nil
	})
	if err != nil {
		s.fail(w, 400, err)
		return
	}
	s.st.Logf("ok", "已转移 %d 个账号到组「%s」（链上名册/委托/资产不随组移动）", len(added), to)
	s.writeJSON(w, 200, map[string]any{"added": added, "group": to})
}

// handleBusyReset 解除“批量已结束但仍显示忙碌”的卡死状态。
func (s *Server) handleBusyReset(w http.ResponseWriter, r *http.Request) {
	if s.batch.Running() {
		if since := s.st.BusySince(); since.IsZero() || time.Since(since) > 2*time.Minute {
			s.st.Logf("warn", "手动强制结束卡住的批量")
			s.batch.Stop()
			time.Sleep(500 * time.Millisecond)
		} else {
			s.fail(w, 400, fmt.Errorf("批量还在正常运行，先点停止"))
			return
		}
	}
	s.batch.forceIdle()
	if busy := s.st.Busy(); busy != "" {
		s.st.Logf("warn", "手动解除忙碌状态：%s", busy)
		s.st.Idle()
	}
	s.ok(w)
}

// WatchStuckBusy 兜底：某个操作超过 12 分钟没结束（RPC 卡住等）时自动解除忙碌，
// 避免界面一直显示“忙碌”导致归集/开跑都被拒绝。
func (s *Server) WatchStuckBusy(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			busy := s.st.Busy()
			if busy == "" {
				continue
			}
			since := s.st.BusySince()
			if since.IsZero() || time.Since(since) < 12*time.Minute {
				continue
			}
			if busy == "批量运行" && s.batch.Running() {
				s.st.Logf("warn", "批量运行超过 12 分钟没有结束，强制停止并复位（可重新操作）")
				s.batch.Stop()
				s.batch.forceIdle()
				s.st.Idle()
				continue
			}
			s.st.Logf("warn", "「%s」超过 12 分钟没有结束，自动解除忙碌状态（可重新操作）", busy)
			s.st.Idle()
		}
	}
}
