package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRebuildStatsFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "收益记录-A.xlsx")
	if err := createWorkbook(path, statsHeaders); err != nil {
		t.Fatal(err)
	}
	rows := [][]string{
		{"2026-11-25", "0xaa", "3", "10"},
		{"2026-11-25", "0xaa", "4", "12"}, // 同一天重复，应覆盖
		{"2026-11-26", "0xaa", "5", "20"},
		{"2026-11-26", "0xbb", "2", "5"},
	}
	if err := writeBookRows(path, append([][]string{statsHeaders}, rows...)); err != nil {
		t.Fatal(err)
	}
	if err := rebuildStatsFiles(dir); err != nil {
		t.Fatal(err)
	}
	got, err := readBookRows(path)
	if err != nil {
		t.Fatal(err)
	}
	// 标题 + 表头 + 0xaa(11-26) + 0xbb + 合计
	if len(got) != 5 {
		t.Fatalf("rows=%d want 5: %v", len(got), got)
	}
	last := got[len(got)-1]
	if last[0] != "合计" || last[2] != "7" || last[3] != "25" {
		t.Fatalf("bad totals: %v", last)
	}
	sum := filepath.Join(dir, "收益总表.xlsx")
	srows, err := readBookRows(sum)
	if err != nil {
		t.Fatal(err)
	}
	if len(srows) != 3 { // 表头 + A组 + 合计
		t.Fatalf("summary rows=%d: %v", len(srows), srows)
	}
	if srows[1][0] != "A" || srows[1][1] != "2026-11-26" || srows[1][2] != "7" {
		t.Fatalf("bad summary: %v", srows)
	}
	if srows[0][4] != "主号余额" {
		t.Fatalf("summary headers: %v", srows[0])
	}
	if _, err := os.Stat(sum); err != nil {
		t.Fatal(err)
	}
}
