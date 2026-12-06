package main

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const mainnetChainID int64 = 137

// appVersion 显示在界面上，方便确认跑的哪一版。
const appVersion = "v1.7.0"

var Mainnet = &Network{
	Label:    "Polygon 主网",
	Arena:    common.HexToAddress("0xC735a00d4EcE5198852680B25454A65B544d7015"),
	Token:    common.HexToAddress("0xb9Bd3711CE82CD8f04fA4277d41b544db29294F0"),
	Lineage:  common.HexToAddress("0xC735a00d4EcE5198852680B25454A65B544d7015"),
	GasToken: common.HexToAddress("0x0000000000000000000000000000000000000000"),
}

// genesisShifu 是影帝评选的“系统根星探”（GENESIS）：新号先绑它即可参选。
// 想在链上拿推荐返佣，再换成自己已激活的星探地址。
var genesisShifu = common.HexToAddress("0x6C706641F90c543EeC38bD5a1A9978c841518d5e")

type Network struct {
	Label    string         `json:"label"`
	Arena    common.Address `json:"arena"`
	Token    common.Address `json:"token"`
	Lineage  common.Address `json:"lineage"`
	GasToken common.Address `json:"gasToken"`
}

type Line struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type View struct {
	Mandates            *MandateSnapshot    `json:"mandates,omitempty"`
	MandateError        string              `json:"mandateError,omitempty"`
	TodayWins           *uint64             `json:"todayWins"`
	TodayError          string              `json:"todayError,omitempty"`
	ChampionshipsError  string              `json:"championshipsError,omitempty"`
	MasterChampionships *string             `json:"masterChampionships"`
	SystemName          string              `json:"systemName"`
	DataDir             string              `json:"dataDir"`
	TestMode            bool                `json:"testMode"`
	DetailsUpdated      string              `json:"detailsUpdated,omitempty"`
	BalancesUpdated     string              `json:"balancesUpdated,omitempty"`
	BalanceError        string              `json:"balanceError,omitempty"`
	VaultPath           string              `json:"vaultPath"`
	Pending             *PendingTransaction `json:"pending,omitempty"`
	PendingError        string              `json:"pendingError,omitempty"`
	MnemonicSources     []MnemonicSource    `json:"mnemonicSources"`
	ImportCommands      map[string]string   `json:"importCommands"`
	Settings            Settings            `json:"settings"`
	Locked              bool                `json:"locked"`
	LockIn              int                 `json:"lockIn"`
	HasVault            bool                `json:"hasVault"`

	MasterReady     bool            `json:"masterReady"`
	Delegations     map[string]bool `json:"delegations"`
	DelegationError string          `json:"delegationError,omitempty"`
	Busy            string          `json:"busy"`
	Contract        string          `json:"contract"`
	Net             string          `json:"net"`
	Block           uint64          `json:"block"`
	Seats           []VaultMeta     `json:"seats"`
	Master          string          `json:"master"`
	Config          *Config         `json:"config"`
	Overview        *Overview       `json:"overview"`
	Rows            []*Pulse        `json:"rows"`
	Batch           Progress        `json:"batch"`
	Champion        *ChampionInfo   `json:"champion,omitempty"`
	Log             []Line          `json:"log"`
	GasPrice        string          `json:"gasPrice"`
	Version         string          `json:"version"`
}

type State struct {
	busyAt time.Time
	idleReadCancel context.CancelFunc
	closing        bool
	mu             sync.RWMutex
	v              View
	logs           []Line
}

func NewState() *State {
	return &State{v: View{Locked: true, Net: Mainnet.Label}}
}

func (s *State) Snapshot() View {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.v
	out.TestMode = testMode
	out.Log = make([]Line, len(s.logs))
	copy(out.Log, s.logs)
	out.Seats = append([]VaultMeta(nil), s.v.Seats...)
	out.Rows = append([]*Pulse(nil), s.v.Rows...)
	out.Delegations = maps.Clone(s.v.Delegations)
	return out
}

func (s *State) Set(fn func(v *View)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.v)
}

func (s *State) Logf(kind, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line := Line{At: time.Now().Format("15:04:05"), Kind: kind, Text: fmt.Sprintf(format, args...)}

	if len(s.logs) > 0 && s.logs[0].Text == line.Text {
		s.logs[0].At = line.At
		return
	}
	s.logs = append([]Line{line}, s.logs...)
	if len(s.logs) > 200 {
		s.logs = s.logs[:200]
	}
}

func (s *State) beginIdleRead(parent context.Context) (context.Context, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.v.Busy != "" || s.idleReadCancel != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(parent, 75*time.Second)
	s.idleReadCancel = cancel
	return ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		cancel()
		s.idleReadCancel = nil
	}
}

func (s *State) TryBusy(what string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.v.Busy != "" {
		return false
	}
	if s.idleReadCancel != nil {
		s.idleReadCancel()
	}
	s.v.Busy = what
	s.busyAt = time.Now()
	return true
}

func (s *State) Idle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.v.Busy = ""
	s.busyAt = time.Time{}
}

// BusySince 返回当前忙碌状态的开始时间。
func (s *State) BusySince() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.busyAt
}

func (s *State) Busy() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.v.Busy
}

func (s *State) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = true
	if s.idleReadCancel != nil {
		s.idleReadCancel()
	}
}
