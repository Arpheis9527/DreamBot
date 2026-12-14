package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"

	"github.com/ethereum/go-ethereum/common"
)

type Settings struct {
	EntryMode   string   `json:"entryMode"`
	ChainID     int64    `json:"chainId"`
	Arena       string   `json:"arena"`
	Master      string   `json:"master"`
	Contract    string   `json:"contract"`
	Shifu       string   `json:"shifu"`
	MasterPlays bool     `json:"masterPlays"`
	Rounds      int      `json:"rounds"`
	All         bool     `json:"all"`
	Selected    []string `json:"selected"`

	PreparedDay string `json:"preparedDay,omitempty"`
	PreparedSig string `json:"preparedSig,omitempty"`

	// 冠军轮换模式：中奖（影帝 jiaziCount>0）的号退休，用主号助记词派生新号补位；
	// 攒够 ChampionTarget 个中奖号后，只让这些中奖号参赛。
	ChampionRotate bool     `json:"championRotate,omitempty"`
	ChampionTarget int      `json:"championTarget,omitempty"`
	ChampionDone   bool     `json:"championDone,omitempty"`
	ChampionKeepAlive int   `json:"championKeepAlive,omitempty"`
	SkipSimulation    bool  `json:"skipSimulation,omitempty"`
	Paused            bool  `json:"paused,omitempty"` // 只监控、不参赛；一键全组/每日任务会跳过
	AutoBindToMaster  bool  `json:"autoBindToMaster,omitempty"` // 显式授权：未绑定推荐人的号自动绑到主号（默认关闭）
	Rotated        []string `json:"rotated,omitempty"`
}

type SettingsStore struct {
	mu    sync.Mutex
	path  string
	value Settings
}

func LoadSettings(path string, chainID int64) (*SettingsStore, error) {
	s := &SettingsStore{path: path, value: Settings{ChainID: chainID, Arena: Mainnet.Arena.Hex(), MasterPlays: true, Rounds: 12, All: true}}
	b, err := readPrivateFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var v Settings
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("设置文件损坏：%w", err)
	}

	if v.ChainID != chainID || v.Arena != Mainnet.Arena.Hex() {
		return s, nil
	}
	if err := validateSettings(v); err != nil {
		return nil, err
	}
	s.value = v
	return s, nil
}

func validateSettings(v Settings) error {
	if v.EntryMode != "" && v.EntryMode != "flexible" && v.EntryMode != "together" {
		return fmt.Errorf("入场方式无效")
	}
	if v.Rounds < 1 || v.Rounds > MaxMatchesPerDay {
		return fmt.Errorf("局数要在 1 到 12 之间")
	}
	for _, a := range append(append([]string{}, v.Selected...), v.Contract, v.Master, v.Shifu) {
		if a != "" && (!common.IsHexAddress(a) || common.HexToAddress(a) == (common.Address{})) {
			return fmt.Errorf("设置里有无效地址")
		}
	}
	for _, a := range v.Rotated {
		if !common.IsHexAddress(a) || common.HexToAddress(a) == (common.Address{}) {
			return fmt.Errorf("冠军轮换记录里有无效地址")
		}
	}
	if v.ChampionTarget < 0 || v.ChampionTarget > 100 {
		return fmt.Errorf("冠军轮换目标数量要在 0 到 100 之间")
	}
	return nil
}

func (s *SettingsStore) Get() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.value
	v.Selected = append([]string{}, v.Selected...)
	return v
}

func (s *SettingsStore) Update(fn func(*Settings)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.value
	v.Selected = append([]string{}, v.Selected...)
	fn(&v)
	if err := validateSettings(v); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicPrivateWrite(s.path, b); err != nil {
		return err
	}
	s.value = v
	return nil
}
