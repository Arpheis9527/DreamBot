package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTitledTableRoundTrip(t *testing.T) {
	src := `D:\DreamBot\收益记录-陈总1组.xlsx`
	if _, err := os.Stat(src); err != nil {
		t.Skip("no sample")
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "收益记录-测试组.xlsx")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
	rows, _ := readBookRows(dst)
	t.Logf("initial rows=%d", len(rows))
	for i := 0; i < 3 && i < len(rows); i++ {
		t.Logf("row%d=%q", i, rows[i])
	}
	if len(rows) < 20 {
		t.Fatalf("readBookRows 读不到明细：%d", len(rows))
	}
	if _, _, _, err := compactGroupSheet(dst); err != nil {
		t.Fatalf("compact: %v", err)
	}
	rows, _ = readBookRows(dst)
	t.Logf("after compact rows=%d", len(rows))
	if len(rows) < 20 {
		t.Fatalf("compact 后丢行：%d", len(rows))
	}
	date := rows[2][0]
	addr := rows[2][1]
	rec := [][]string{{date, addr, "3", "9.99"}}
	if err := appendStatsRows(dst, rec); err != nil {
		t.Fatalf("append: %v", err)
	}
	rows, _ = readBookRows(dst)
	t.Logf("after append rows=%d", len(rows))
	if len(rows) < 20 {
		t.Fatalf("append 后丢行：%d", len(rows))
	}
	if _, _, _, err := compactGroupSheet(dst); err != nil {
		t.Fatalf("compact2: %v", err)
	}
	rows, _ = readBookRows(dst)
	t.Logf("after append+compact rows=%d", len(rows))
	if len(rows) < 26 {
		t.Fatalf("append+compact 后丢行：%d", len(rows))
	}
}
