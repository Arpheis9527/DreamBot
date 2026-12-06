package main

import (
	"archive/zip"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestAppendRunStats(t *testing.T) {
	dir := t.TempDir()
	rows := []*Pulse{
		{
			Who:       common.HexToAddress("0x00000000000000000000000000000000000000AA"),
			Wallet:    big.NewInt(1234),
			WalletStr: "1234.5",
		},
	}
	rewards := map[common.Address]*rewardInfo{
		rows[0].Who: {Total: mustBig("10000000000000000000"), Champ: 7},
	}
	master := common.HexToAddress("0x00000000000000000000000000000000000000AA")
	if err := appendRunStats(dir, "g", rows, rewards, master, big.NewInt(9)); err != nil {
		t.Fatalf("first write: %v", err)
	}
	// 第二次奖励没变：同一天同一地址只更新，不新增行，当日产出应为 0
	if err := appendRunStats(dir, "g", rows, rewards, master, big.NewInt(9)); err != nil {
		t.Fatalf("second write: %v", err)
	}
	path := filepath.Join(dir, "收益记录-g.xlsx")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file missing: %v", err)
	}

	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	var sheet string
	for _, f := range zr.File {
		if f.Name == "xl/worksheets/sheet1.xml" {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			sheet = string(b)
		}
	}
	if sheet == "" {
		t.Fatal("sheet1.xml missing")
	}
	rowsFound := regexp.MustCompile(`<row r="`).FindAllString(sheet, -1)
	if len(rowsFound) != 4 { // 标题 + 表头 + 1 个账号 + 合计
		t.Fatalf("rows = %d, want 4", len(rowsFound))
	}
	for _, want := range []string{"日期", "账户地址", "中影帝次数", "当日收入"} {
		if !regexp.MustCompile(want).MatchString(sheet) {
			t.Fatalf("sheet missing %q", want)
		}
	}
	got, err := readBookRows(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[2][2] != "7" || got[2][3] != "10" {
		t.Fatalf("bad data row: %v", got)
	}
	if got[3][0] != "合计" || got[3][2] != "7" || got[3][3] != "10" {
		t.Fatalf("bad total row: %v", got)
	}
}


func TestSharedStringsParse(t *testing.T) {
    sharedXML := []byte(`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>日期</t></si><si><t>账户地址</t></si><si><t>2026-11-27</t></si><si><t>0xabc</t></si></sst>`)
    sheet := []byte(`<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2" t="s"><v>3</v></c><c r="C2"><v>4</v></c><c r="D2"><v>9.6</v></c></row></sheetData></worksheet>`)
    rows := parseSheetRows(sheet, parseSharedStrings(sharedXML))
    if len(rows) != 2 || rows[0][0] != "日期" || rows[1][1] != "0xabc" || rows[1][3] != "9.6" {
        t.Fatalf("bad parse: %v", rows)
    }
}


func mustBig(s string) *big.Int {
	v, _ := new(big.Int).SetString(s, 10)
	return v
}
