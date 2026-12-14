package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// 服务器模式的每日定时任务：01:00（Asia/Shanghai）自动开跑，
// 带运行锁、当日去重、启动补跑和开跑前对账。
var shanghaiLoc = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}()

type DailyRecord struct {
	Date       string `json:"date"`
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Status     string `json:"status"` // running | done | failed | skipped
	Reason     string `json:"reason,omitempty"`
	Error      string `json:"error,omitempty"`
	Entered    int    `json:"entered,omitempty"`
	Retries    int    `json:"retries,omitempty"`
}

// dailyStore 负责 daily.json 的读写，文件放在账号组目录里。
type dailyStore struct {
	path string
}

func (d dailyStore) load() DailyRecord {
	var rec DailyRecord
	b, err := os.ReadFile(d.path)
	if err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &rec)
	}
	return rec
}

func (d dailyStore) save(rec DailyRecord) {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	_ = atomicPrivateWrite(d.path, b)
}

// EnableServerMode 读取解锁口令、恢复当日状态并启动定时器。
func (s *Server) EnableServerMode(ctx context.Context, passwordFile, at string, enabled bool) error {
	s.dailyOn = enabled
	s.dailyAt = at
	if s.dailyAt == "" {
		s.dailyAt = "01:00"
	}
	s.daily = dailyStore{path: filepath.Join(filepath.Dir(s.ks.Path()), "daily.json")}

	s.passwordPath = passwordFile
	if passwordFile != "" {
		raw, err := os.ReadFile(passwordFile)
		switch {
		case os.IsNotExist(err):
			s.st.Logf("warn", "还没有保存解锁口令：第一次在界面导入账号后会自动写入")
		case err != nil:
			return fmt.Errorf("读口令文件失败：%w", err)
		default:
			if pw := strings.TrimRight(string(raw), "\r\n"); pw != "" {
				s.serverPassword = []byte(pw)
			} else {
				s.st.Logf("warn", "口令文件是空的：导入账号后会自动写入")
			}
		}
	}

	// 不管当前是不是"锁定"状态都试一次，日志里就能看到口令到底对不对
	if len(s.serverPassword) > 0 {
		if err := s.ks.Unlock(string(s.serverPassword)); err != nil {
			s.st.Logf("warn", "服务器模式自动解锁失败：%v", err)
		} else {
			s.st.Logf("ok", "服务器模式：已用口令文件自动解锁")
		}
	}
	if !s.ks.Locked() {
		rctx, rcancel := context.WithTimeout(ctx, 90*time.Second)
		s.restoreConnection(rctx)
		rcancel()
	}

	rec := s.daily.load()
	s.st.Logf("ok", "服务器模式：定时 %s（UTC+8），今日状态 %s", s.dailyAt, rec.Status)
	log.Printf("  服务器模式：每天 %s（UTC+8）自动开跑，今日状态 %q", s.dailyAt, rec.Status)

	if !enabled {
		return nil
	}
	go s.dailyLoop(ctx)
	return nil
}

// dailyLoop 每天到点触发；启动时若已过点且当天没跑，补跑一次。
func (s *Server) dailyLoop(ctx context.Context) {
	now := time.Now().In(shanghaiLoc)
	next := nextDailyAt(s.dailyAt, now)
	if catchUp, ok := catchUpTime(s.dailyAt, now); ok {
		rec := s.daily.load()
		if rec.Date != todayKey(now) || rec.Status == "" || rec.Status == "failed" {
			s.st.Logf("warn", "已过今日定时（%s），%s 后补跑一次", s.dailyAt, time.Until(catchUp).Round(time.Second))
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(catchUp)):
			}
			s.runDaily(ctx, "启动补跑")
			now = time.Now().In(shanghaiLoc)
			next = nextDailyAt(s.dailyAt, now)
		}
	}

	for {
		wait := time.Until(next)
		if wait < 0 {
			wait = time.Second
		}
		s.st.Logf("ok", "下次自动开跑：%s（还有 %s）", next.Format("01-02 15:04"), wait.Round(time.Minute))
		log.Printf("  下次自动开跑：%s（还有 %s）", next.Format("01-02 15:04"), wait.Round(time.Minute))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		s.runDaily(ctx, "定时")
		s.retryIfFailed(ctx)
		now = time.Now().In(shanghaiLoc)
		next = nextDailyAt(s.dailyAt, now)
	}
}

// retryIfFailed 当天失败后按 15 分钟间隔重试，最多 3 次。
func (s *Server) retryIfFailed(ctx context.Context) {
	for i := 0; i < 3; i++ {
		rec := s.daily.load()
		if rec.Date != todayKey(time.Now().In(shanghaiLoc)) || rec.Status != "failed" {
			return
		}
		if rec.Retries >= 3 {
			s.st.Logf("warn", "今日已重试 3 次仍失败，不再自动重试")
			return
		}
		rec.Retries++
		s.daily.save(rec)
		s.st.Logf("warn", "每日任务失败，15 分钟后第 %d 次重试", rec.Retries)
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Minute):
		}
		s.runDaily(ctx, "失败重试")
	}
}

func todayKey(t time.Time) string { return t.Format("2006-01-02") }

func parseDailyAt(at string) (int, int, error) {
	var hh, mm int
	if _, err := fmt.Sscanf(at, "%d:%d", &hh, &mm); err != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, fmt.Errorf("定时格式应为 HH:MM，收到 %q", at)
	}
	return hh, mm, nil
}

func nextDailyAt(at string, now time.Time) time.Time {
	hh, mm, err := parseDailyAt(at)
	if err != nil {
		hh, mm = 1, 0
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, shanghaiLoc)
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

// catchUpTime 返回"今天已经过点且值得补跑"的时刻（过点后 90 秒）。
func catchUpTime(at string, now time.Time) (time.Time, bool) {
	hh, mm, err := parseDailyAt(at)
	if err != nil {
		hh, mm = 1, 0
	}
	scheduled := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, shanghaiLoc)
	if now.Before(scheduled.Add(90 * time.Second)) {
		return time.Time{}, false
	}
	return now.Add(2 * time.Second), true
}

// runDaily 执行一次"对账 → 打局"，带当日去重和运行锁。
func (s *Server) runDaily(ctx context.Context, reason string) {
	if !s.dailyMu.TryLock() {
		s.st.Logf("warn", "%s：已有每日任务在跑，跳过", reason)
		return
	}
	defer s.dailyMu.Unlock()

	if !s.ks.Exists() {
		s.st.Logf("warn", "每日任务跳过：还没有导入账号")
		return
	}
	now := time.Now().In(shanghaiLoc)
	key := todayKey(now)
	rec := s.daily.load()
	if rec.Date == key && (rec.Status == "running" || rec.Status == "done") {
		s.st.Logf("warn", "%s：今天（%s）已经跑过（%s），跳过", reason, key, rec.Status)
		return
	}
	if s.batch.Running() || s.st.Busy() != "" {
		s.st.Logf("warn", "%s：当前有操作在运行，跳过", reason)
		return
	}

	retries := 0
	if prev := s.daily.load(); prev.Date == key {
		retries = prev.Retries
	}
	rec = DailyRecord{Date: key, StartedAt: now.Format("15:04:05"), Status: "running", Reason: reason, Retries: retries}
	s.daily.save(rec)

	if s.ks.Locked() {
		if len(s.serverPassword) == 0 {
			s.finishDaily(&rec, "failed", "密钥处于锁定状态且没有口令文件")
			return
		}
		if err := s.ks.Unlock(string(s.serverPassword)); err != nil {
			s.finishDaily(&rec, "failed", "自动解锁失败："+err.Error())
			return
		}
	}
	{
		rctx, rcancel := context.WithTimeout(ctx, 90*time.Second)
		s.restoreConnection(rctx)
		rcancel()
	}

	// 多组模式：账号组根目录下有多个组时，一次把所有组都跑一遍（等同「一键全组」）。
	if allGroups := listGroups(s.groupRoot()); len(allGroups) > 1 && len(s.serverPassword) > 0 {
		var groups []string
		for _, g := range allGroups {
			if !groupIsPaused(s.groupRoot(), g) {
				groups = append(groups, g)
			}
		}
		if len(groups) == 0 {
			s.finishDaily(&rec, "done", "所有组都已暂停参赛（只监控），跳过")
			return
		}
		s.st.Logf("ok", "每日任务（%s）：多组模式，启动 %d 个组", reason, len(groups))
		log.Printf("  每日任务：多组模式，共 %d 个组", len(groups))
		s.notifyf("开始全组代打：%d 个组（%s）", len(groups), reason)
		runCtx, cancel := context.WithTimeout(ctx, 6*time.Hour)
		defer cancel()
		s.runAllGroups(runCtx, groups, string(s.serverPassword), MaxMatchesPerDay, true)
		if s.ag.running {
			s.finishDaily(&rec, "failed", "全组任务异常退出")
			return
		}
		s.finishDaily(&rec, "done", "")
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()

	s.st.Logf("ok", "每日任务开始（%s）：先对账，再打局", reason)
	log.Printf("  每日任务开始（%s）", reason)
	if err := s.chain.RecoverPending(ctx); err != nil {
		s.finishDaily(&rec, "failed", "开跑前对账失败："+err.Error())
		return
	}

	if s.settings.Get().Paused {
		s.finishDaily(&rec, "done", "该组已暂停参赛（只监控），跳过")
		return
	}
	who, err := s.participants(ctx, nil)
	if err != nil {
		s.finishDaily(&rec, "failed", "取参赛账号失败："+err.Error())
		return
	}
	if len(who) == 0 {
		s.finishDaily(&rec, "skipped", "没有可参赛的账号")
		return
	}

	set := s.settings.Get()
	rounds := set.Rounds
	if rounds < 1 || rounds > MaxMatchesPerDay {
		rounds = MaxMatchesPerDay
	}
	s.notifyf("开始打局：%d 个账号，每号 %d 场（%s）", len(who), rounds, reason)
	if err := s.ensureDelegated(ctx, who); err != nil {
		s.finishDaily(&rec, "failed", "自动授权失败："+err.Error())
		return
	}
	if err := s.batch.Start(Plan{Rounds: rounds, Who: who, EntryMode: set.EntryMode}); err != nil {
		s.finishDaily(&rec, "failed", "启动失败："+err.Error())
		return
	}

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.finishDaily(&rec, "failed", "超时或已取消")
			return
		case <-tick.C:
			if !s.batch.Running() {
				rec.Entered = s.st.Snapshot().Batch.Entered
				status := "done"
				if s.st.Snapshot().Batch.Round == 0 {
					status = "skipped"
				}
				s.finishDaily(&rec, status, "")
				return
			}
		}
	}
}

func (s *Server) finishDaily(rec *DailyRecord, status, msg string) {
	rec.Status = status
	rec.Error = msg
	rec.FinishedAt = time.Now().In(shanghaiLoc).Format("15:04:05")
	s.daily.save(*rec)
	log.Printf("  每日任务结束：%s %s", status, msg)
	if msg != "" {
		s.st.Logf("warn", "每日任务结束（%s）：%s", status, msg)
		s.notifyf("任务异常（%s）：%s", status, msg)
	} else {
		s.notifyf("任务完成（%s），入场 %d 个", status, rec.Entered)
		s.st.Logf("ok", "每日任务结束（%s），入场 %d 个", status, rec.Entered)
	}
}

// dailyStatus 给接口/部署工具查看。
func (s *Server) dailyStatus() map[string]any {
	rec := s.daily.load()
	return map[string]any{
		"enabled": s.dailyOn,
		"at":      s.dailyAt,
		"today":   todayKey(time.Now().In(shanghaiLoc)),
		"record":  rec,
		"running": s.batch.Running(),
	}
}

// 便于测试的辅助：今日是否已跑。
func (s *Server) dailyDoneToday() bool {
	rec := s.daily.load()
	return rec.Date == todayKey(time.Now().In(shanghaiLoc)) && (rec.Status == "done" || rec.Status == "running")
}

var _ = common.Address{}

func (s *Server) handleDailyStatus(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, 200, s.dailyStatus())
}

// ensureDelegated 无人值守开跑前补齐授权（上一轮结束会自动取消）。
func (s *Server) ensureDelegated(ctx context.Context, who []common.Address) error {
	delegated := map[common.Address]bool{}
	for _, row := range s.st.Snapshot().Rows {
		if row != nil && row.Delegated {
			delegated[row.Who] = true
		}
	}
	var need []common.Address
	for _, a := range who {
		if !delegated[a] {
			need = append(need, a)
		}
	}
	if len(need) == 0 {
		return nil
	}
	s.st.Logf("warn", "开跑前自动授权 %d 个账号", len(need))
	return s.run.Delegate(ctx, need)
}

func (s *Server) handleDailyRun(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Password string `json:"password"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	// 服务器模式下本来就用口令文件解锁过了，允许不带密码从本机触发
	//（只监听 127.0.0.1，而且必须带访问令牌）。界面里手动触发仍带密码，按原规则校验。
	if b.Password != "" {
		if err := s.requirePassword(b.Password); err != nil {
			s.fail(w, 400, err)
			return
		}
	} else if len(s.serverPassword) == 0 {
		s.fail(w, 400, fmt.Errorf("此操作需要输入解锁密码确认"))
		return
	}
	go s.runDaily(context.Background(), "按顺序触发")
	s.ok(w)
}
