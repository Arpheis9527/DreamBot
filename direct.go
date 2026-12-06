package main

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

// Direct mode: no Squad contract / no EIP-7702. Each account signs its own
// approve + enterArena / claim / transfer transactions and pays its own gas.

const directArenaABIJSON = `[
{"inputs":[],"name":"enterArena","outputs":[],"stateMutability":"nonpayable","type":"function"},
{"inputs":[],"name":"claimRewards","outputs":[],"stateMutability":"nonpayable","type":"function"},
{"inputs":[],"name":"claimLineage","outputs":[],"stateMutability":"nonpayable","type":"function"},
{"inputs":[{"internalType":"uint256","name":"from","type":"uint256"},{"internalType":"uint256","name":"count","type":"uint256"}],"name":"claimJiazi","outputs":[],"stateMutability":"nonpayable","type":"function"},
{"inputs":[{"internalType":"address","name":"owner","type":"address"}],"name":"jiaziCount","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"}
]`

const directTokenABIJSON = `[
{"inputs":[{"internalType":"address","name":"spender","type":"address"},{"internalType":"uint256","name":"amount","type":"uint256"}],"name":"approve","outputs":[{"internalType":"bool","name":"","type":"bool"}],"stateMutability":"nonpayable","type":"function"},
{"inputs":[{"internalType":"address","name":"owner","type":"address"},{"internalType":"address","name":"spender","type":"address"}],"name":"allowance","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"},
{"inputs":[{"internalType":"address","name":"who","type":"address"}],"name":"balanceOf","outputs":[{"internalType":"uint256","name":"","type":"uint256"}],"stateMutability":"view","type":"function"},
{"inputs":[{"internalType":"address","name":"to","type":"address"},{"internalType":"uint256","name":"amount","type":"uint256"}],"name":"transfer","outputs":[{"internalType":"bool","name":"","type":"bool"}],"stateMutability":"nonpayable","type":"function"}
]`

var (
	directArenaABI = parseDirectABI(directArenaABIJSON)
	directTokenABI = parseDirectABI(directTokenABIJSON)
)

func parseDirectABI(s string) abi.ABI {
	a, err := abi.JSON(strings.NewReader(s))
	if err != nil {
		panic(err)
	}
	return a
}

func (s *Server) directAddrs() (common.Address, common.Address) {
	if cfg := s.run.Config(); cfg != nil && cfg.Arena != (common.Address{}) {
		return cfg.Arena, cfg.Token
	}
	return Mainnet.Arena, Mainnet.Token
}

func (s *Server) seatByAddress(a common.Address) *Seat {
	for _, seat := range s.ks.Seats() {
		if seat.Address == a {
			return seat
		}
	}
	return nil
}

type directTargets struct {
	Addresses []string `json:"addresses"`
	To        string   `json:"to"`
	WithGas   bool     `json:"withGas"`
}

// handleDirectPlay: each account approves Arena and calls enterArena itself.
func (s *Server) handleDirectPlay(w http.ResponseWriter, r *http.Request) {
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("please unlock first"))
		return
	}
	var req directTargets
	if err := s.body(r, &req); err != nil {
		s.fail(w, 400, err)
		return
	}
	arena, token := s.directAddrs()
	var ok, failed []map[string]any
	need := new(big.Int).Mul(entryFeeWei, big.NewInt(12))
	for _, raw := range req.Addresses {
		addr, err := parseAddr(raw)
		if err != nil {
			continue
		}
		seat := s.seatByAddress(addr)
		if seat == nil {
			failed = append(failed, map[string]any{"address": addr.Hex(), "error": "not in local vault"})
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		allowData, _ := directTokenABI.Pack("allowance", addr, arena)
		out, cerr := s.chain.Call(ctx, token, allowData)
		allowance := big.NewInt(0)
		if cerr == nil && len(out) >= 32 {
			allowance = new(big.Int).SetBytes(out[:32])
		}
		if allowance.Cmp(need) < 0 {
			apData, _ := directTokenABI.Pack("approve", arena, need)
			if _, err := s.chain.SendCall(ctx, seat, token, apData, 0); err != nil {
				cancel()
				failed = append(failed, map[string]any{"address": addr.Hex(), "error": "approve failed: " + explainCallError(err).Error()})
				continue
			}
		}
		enterData, _ := directArenaABI.Pack("enterArena")
		rec, err := s.chain.SendCall(ctx, seat, arena, enterData, 0)
		cancel()
		if err != nil {
			failed = append(failed, map[string]any{"address": addr.Hex(), "error": explainCallError(err).Error()})
			continue
		}
		ok = append(ok, map[string]any{"address": addr.Hex(), "tx": rec.TxHash.Hex()})
	}
	s.writeJSON(w, 200, map[string]any{"played": len(ok), "failed": len(failed), "ok": ok, "errors": failed})
}

// handleDirectHarvest: each account claims its own rewards and sends the token
// balance to `to` (defaults to the master in the vault).
func (s *Server) handleDirectHarvest(w http.ResponseWriter, r *http.Request) {
	if s.ks.Locked() {
		s.fail(w, 400, fmt.Errorf("please unlock first"))
		return
	}
	var req directTargets
	if err := s.body(r, &req); err != nil {
		s.fail(w, 400, err)
		return
	}
	arena, token := s.directAddrs()
	to := common.Address{}
	if strings.TrimSpace(req.To) != "" {
		a, err := parseAddr(req.To)
		if err != nil {
			s.fail(w, 400, err)
			return
		}
		to = a
	} else if m := s.ks.Master(); m != nil {
		to = m.Address
	}
	var done, failed []map[string]any
	for _, raw := range req.Addresses {
		addr, err := parseAddr(raw)
		if err != nil {
			continue
		}
		seat := s.seatByAddress(addr)
		if seat == nil {
			failed = append(failed, map[string]any{"address": addr.Hex(), "error": "not in local vault"})
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		for _, name := range []string{"claimRewards", "claimLineage"} {
			data, _ := directArenaABI.Pack(name)
			_, _ = s.chain.SendCall(ctx, seat, arena, data, 0)
		}
		countData, _ := directArenaABI.Pack("jiaziCount", addr)
		if out, e := s.chain.Call(ctx, arena, countData); e == nil && len(out) >= 32 {
			n := new(big.Int).SetBytes(out[:32]).Uint64()
			for from := uint64(0); from < n && from < 240; from += 24 {
				data, _ := directArenaABI.Pack("claimJiazi", big.NewInt(int64(from)), big.NewInt(24))
				if _, e := s.chain.SendCall(ctx, seat, arena, data, 0); e != nil {
					break
				}
			}
		}
		if to != (common.Address{}) && to != addr {
			balData, _ := directTokenABI.Pack("balanceOf", addr)
			if out, e := s.chain.Call(ctx, token, balData); e == nil && len(out) >= 32 {
				bal := new(big.Int).SetBytes(out[:32])
				if bal.Sign() > 0 {
					trData, _ := directTokenABI.Pack("transfer", to, bal)
					_, _ = s.chain.SendCall(ctx, seat, token, trData, 0)
				}
			}
			if req.WithGas {
				gasData, _ := directTokenABI.Pack("balanceOf", addr)
				if out, e := s.chain.Call(ctx, Mainnet.GasToken, gasData); e == nil && len(out) >= 32 {
					bal := new(big.Int).SetBytes(out[:32])
					reserve := new(big.Int).Mul(big.NewInt(5), big.NewInt(1e15)) // 留 0.005 付最后一笔 gas
					if bal.Cmp(reserve) > 0 {
						trData, _ := directTokenABI.Pack("transfer", to, new(big.Int).Sub(bal, reserve))
						_, _ = s.chain.SendCall(ctx, seat, Mainnet.GasToken, trData, 0)
					}
				}
			}
		}
		cancel()
		done = append(done, map[string]any{"address": addr.Hex()})
	}
	s.writeJSON(w, 200, map[string]any{"harvested": len(done), "failed": len(failed), "ok": done, "errors": failed})
}
