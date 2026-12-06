package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

type zipBook struct {
	*zip.ReadCloser
	files map[string][]byte
}

func openZip(path string) (*zipBook, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			zr.Close()
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			zr.Close()
			return nil, err
		}
		files[f.Name] = data
	}
	return &zipBook{ReadCloser: zr, files: files}, nil
}

// createWorkbook 新建一个只有表头的 xlsx（黑体 14、居中）。
func createWorkbook(path string, headers []string) error {
	var sheet bytes.Buffer
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheet.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	sheet.WriteString(`<sheetViews><sheetView workbookViewId="0"/></sheetViews>`)
	sheet.WriteString(`<sheetFormatPr defaultRowHeight="22"/>`)
	sheet.WriteString(`<cols>`)
	for i := 1; i <= len(headers); i++ {
		w := 18
		if i == 1 {
			w = 24
		}
		fmt.Fprintf(&sheet, `<col min="%d" max="%d" width="%d" customWidth="1"/>`, i, i, w)
	}
	sheet.WriteString(`</cols><sheetData>`)
	sheet.WriteString(rowXML(1, headers, true))
	sheet.WriteString(`</sheetData></worksheet>`)

	files := map[string][]byte{
		"[Content_Types].xml": []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
<Default Extension="xml" ContentType="application/xml"/>
<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>
</Types>`),
		"_rels/.rels": []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`),
		"xl/workbook.xml": []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<sheets><sheet name="收益总表" sheetId="1" r:id="rId1"/></sheets></workbook>`),
		"xl/_rels/workbook.xml.rels": []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`),
		"xl/styles.xml":            []byte(stylesXML),
		"xl/worksheets/sheet1.xml": sheet.Bytes(),
	}
	return writeZip(path, files)
}

func readBookRows(path string) ([][]string, error) {
	zr, err := openZip(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	sheet, ok := zr.files["xl/worksheets/sheet1.xml"]
	if !ok {
		return nil, fmt.Errorf("缺少 sheet1.xml")
	}
	return parseSheetRows(sheet, parseSharedStrings(zr.files["xl/sharedStrings.xml"])), nil
}

func writeBookRows(path string, rows [][]string) error {
	return writeBookRowsTitle(path, "", rows)
}

// writeBookRowsTitle 写表：可选在 A1 插入组名标题行（合并整行），列宽按内容自适应。
func writeBookRowsTitle(path, title string, rows [][]string) error {
	zr, err := openZip(path)
	if err != nil {
		return err
	}
	files := zr.files
	zr.Close()
	sheet := files["xl/worksheets/sheet1.xml"]
	n := colsOf(rows)
	titleOffset := 0
	if title != "" {
		titleOffset = 1
	}
	var body strings.Builder
	if title != "" {
		body.WriteString(rowXML(1, []string{title}, true))
	}
	for i, row := range rows {
		body.WriteString(rowXML(i+1+titleOffset, row, i == 0))
	}
	start := bytes.Index(sheet, []byte("<sheetData>"))
	end := bytes.Index(sheet, []byte("</sheetData>"))
	if start < 0 || end < 0 {
		return fmt.Errorf("缺少 sheetData")
	}
	out := append([]byte{}, sheet[:start+len("<sheetData>")]...)
	out = append(out, []byte(body.String())...)
	out = append(out, sheet[end:]...)
	// 列宽自适应
	all := rows
	if title != "" {
		all = append([][]string{{title}}, rows...)
	}
	widths := autoColWidths(all, n)
	var cols strings.Builder
	cols.WriteString("<cols>")
	for i, w := range widths {
		fmt.Fprintf(&cols, `<col min="%d" max="%d" width="%d" customWidth="1"/>`, i+1, i+1, w)
	}
	cols.WriteString("</cols>")
	if cstart := bytes.Index(out, []byte("<cols>")); cstart >= 0 {
		if cend := bytes.Index(out[cstart:], []byte("</cols>")); cend >= 0 {
			tail := cstart + cend + len("</cols>")
			out = append(append(append([]byte{}, out[:cstart]...), []byte(cols.String())...), out[tail:]...)
		}
	}
	// 标题合并单元格
	out = removeMergeCells(out)
	if title != "" {
		merge := fmt.Sprintf(`<mergeCells count="1"><mergeCell ref="A1:%s1"/></mergeCells>`, columnNameStr(n))
		if e := bytes.Index(out, []byte("</sheetData>")); e >= 0 {
			at := e + len("</sheetData>")
			out = append(append(append([]byte{}, out[:at]...), []byte(merge)...), out[at:]...)
		}
	}
	dim := fmt.Sprintf(`<dimension ref="A1:%s%d"/>`, columnNameStr(n), len(rows)+titleOffset)
	if dimRE.Match(out) {
		out = dimRE.ReplaceAll(out, []byte(dim))
	}
	files["xl/worksheets/sheet1.xml"] = out
	return writeZip(path, files)
}

func removeMergeCells(sheet []byte) []byte {
	for {
		i := bytes.Index(sheet, []byte("<mergeCells"))
		if i < 0 {
			return sheet
		}
		j := bytes.Index(sheet[i:], []byte("</mergeCells>"))
		if j < 0 {
			return sheet
		}
		sheet = append(append([]byte{}, sheet[:i]...), sheet[i+j+len("</mergeCells>"):]...)
	}
}

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 127 {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func autoColWidths(rows [][]string, n int) []int {
	widths := make([]int, n)
	for i := range widths {
		widths[i] = 8
	}
	for _, row := range rows {
		for i := 0; i < n && i < len(row); i++ {
			if w := displayWidth(strings.TrimSpace(row[i])) + 3; w > widths[i] {
				widths[i] = w
			}
		}
	}
	for i := range widths {
		if widths[i] < 10 {
			widths[i] = 10
		}
		if i == 1 && widths[i] < 50 {
			widths[i] = 50
		}
		if widths[i] > 52 {
			widths[i] = 52
		}
	}
	return widths
}

func colsOf(rows [][]string) int {
	n := len(statsHeaders)
	for _, r := range rows {
		if len(r) > n {
			n = len(r)
		}
	}
	return n
}

// compactGroupSheet 去重（同一天同一地址保留最新一次），并更新"合计"行为最新一天的总计。
func compactGroupSheet(path string) (latest string, champSum int64, productSum float64, err error) {
	rows, err := readBookRows(path)
	if err != nil {
		return
	}
	if len(rows) == 0 {
		return
	}
	headerIdx := -1
	for i, row := range rows {
		for _, c := range row {
			if strings.TrimSpace(c) == "日期" {
				headerIdx = i
				break
			}
		}
		if headerIdx >= 0 {
			break
		}
	}
	if headerIdx < 0 {
		return "", 0, 0, fmt.Errorf("表格缺少表头，已保留原文件")
	}
	valid := 0
	for _, row := range rows[headerIdx+1:] {
		if len(row) >= 2 {
			a := strings.ToLower(strings.TrimSpace(row[1]))
			if strings.HasPrefix(a, "0x") && len(a) >= 4 {
				valid++
			}
		}
	}
	if valid == 0 {
		return "", 0, 0, fmt.Errorf("表格没有可解析的账号行，已保留原文件")
	}
	header := rows[headerIdx]
	// 兼容旧版 6 列表格：日期/地址/影帝/余额/每日产出/收入 -> 只留前四列，每日产出取旧第 5 列
	if len(header) > 4 && strings.Contains(strings.Join(header, "|"), "账户余额") {
		conv := [][]string{append([]string(nil), statsHeaders...)}
		for _, row := range rows[headerIdx+1:] {
			if len(row) < 5 {
				continue
			}
			conv = append(conv, []string{row[0], row[1], row[2], row[4]})
		}
		rows = conv
		header = rows[0]
	}
	var data [][]string
	idx := map[string]int{}
	for _, row := range rows[headerIdx+1:] {
		if len(row) > 0 && strings.TrimSpace(row[0]) == "合计" {
			continue
		}
		if len(row) < 2 {
			continue
		}
		key := strings.TrimSpace(row[0]) + "|" + strings.ToLower(strings.TrimSpace(row[1]))
		if key == "|" {
			continue
		}
		if j, ok := idx[key]; ok {
			data[j] = padRow(row)
			continue
		}
		idx[key] = len(data)
		data = append(data, padRow(row))
	}
	for _, row := range data {
		if row[0] > latest {
			latest = row[0]
		}
	}
	// 只保留最新一天：不累计历史
	var kept [][]string
	for _, row := range data {
		if row[0] != latest {
			continue
		}
		kept = append(kept, row)
		if v, e := strconv.ParseInt(strings.TrimSpace(row[2]), 10, 64); e == nil {
			champSum += v
		}
		if v, e := strconv.ParseFloat(strings.TrimSpace(row[3]), 64); e == nil {
			productSum += v
		}
	}
	out := [][]string{header}
	out = append(out, kept...)
	out = append(out, []string{"合计", latest, strconv.FormatInt(champSum, 10), trimFloat(productSum)})
	title := ""
	if headerIdx > 0 {
		title = strings.TrimSpace(rows[0][0])
	}
	if title == "" {
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		title = strings.TrimPrefix(base, "收益记录-")
	}
	return latest, champSum, productSum, writeBookRowsTitle(path, title, out)
}

func padRow(row []string) []string {
	out := make([]string, len(statsHeaders))
	copy(out, row)
	return out
}

func trimFloat(v float64) string {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" {
		return "0"
	}
	return s
}

// rebuildStatsFiles 扫描所有组表格：去重 + 合计，并生成总表 收益总表.xlsx。
// refreshMasterBalances 把每个组主号的最新链上 DLGNS 余额写进统计元数据。
func refreshMasterBalances(ctx context.Context, chain *Chain, rootDir string) {
	if chain == nil {
		return
	}
	entries, err := os.ReadDir(filepath.Join(rootDir, "data"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(rootDir, "data", e.Name())
		body, err := os.ReadFile(filepath.Join(dir, "keys.json.settings.json"))
		if err != nil {
			continue
		}
		var cfg struct {
			Master string `json:"master"`
		}
		if json.Unmarshal(body, &cfg) != nil || cfg.Master == "" {
			continue
		}
		addr := common.HexToAddress(cfg.Master)
		bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		bal, berr := chain.tokenBalance(bctx, Mainnet.Token, addr)
		cancel()
		if berr != nil || bal == nil {
			continue
		}
		meta := loadStatsMeta(dir)
		meta.Master = strings.ToLower(addr.Hex())
		meta.MasterBalance = bal.String()
		if meta.Date == "" {
			meta.Date = time.Now().In(cstZone).Format("2006-01-02")
		}
		saveStatsMeta(dir, meta)
	}
}

func rebuildStatsFiles(rootDir string) error {
	// 兼容旧位置：data/<组>/收益记录.xlsx -> 根目录 收益记录-<组>.xlsx
	if dataDir := filepath.Join(rootDir, "data"); true {
		if groups, e := os.ReadDir(dataDir); e == nil {
			for _, g := range groups {
				if !g.IsDir() {
					continue
				}
				oldPath := filepath.Join(dataDir, g.Name(), "收益记录.xlsx")
				if _, e := os.Stat(oldPath); e != nil {
					continue
				}
				merged := filepath.Join(rootDir, "收益记录-"+g.Name()+".xlsx")
				if _, e := os.Stat(merged); e != nil {
					_ = createWorkbook(merged, statsHeaders)
				}
				if rows, e := readBookRows(oldPath); e == nil && len(rows) > 1 {
					_ = writeBookRows(merged, rows)
				}
			}
		}
	}
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return err
	}
	type groupStat struct {
		name    string
		date    string
		champ   int64
		product float64
		balance string
	}
	var stats []groupStat
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "收益记录-") || !strings.HasSuffix(name, ".xlsx") || strings.Contains(name, "-修正") {
			continue
		}
		group := strings.TrimSuffix(strings.TrimPrefix(name, "收益记录-"), ".xlsx")
		latest, c, pr, err := compactGroupSheet(filepath.Join(rootDir, name))
		if err != nil {
			continue
		}
		meta := loadStatsMeta(filepath.Join(rootDir, "data", group))
		bal := "0"
		if v, e := new(big.Int).SetString(meta.MasterBalance, 10); e {
			bal = trimFloat(unitsFloat(v))
		}
		stats = append(stats, groupStat{name: group, date: latest, champ: c, product: pr, balance: bal})
	}
	if len(stats) == 0 {
		return nil
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].name < stats[j].name })
	rows := [][]string{{"账号组", "日期", "影帝次数", "当日收入", "主号余额"}}
	var tc int64
	var tp, tb float64
	for _, st := range stats {
		rows = append(rows, []string{st.name, st.date, strconv.FormatInt(st.champ, 10), trimFloat(st.product), st.balance})
		tc += st.champ
		tp += st.product
		if v, e := strconv.ParseFloat(st.balance, 64); e == nil {
			tb += v
		}
	}
	rows = append(rows, []string{"合计", "", strconv.FormatInt(tc, 10), trimFloat(tp), trimFloat(tb)})
	path := filepath.Join(rootDir, "收益总表.xlsx")
	if _, err := os.Stat(path); err != nil {
		if err := createWorkbook(path, rows[0]); err != nil {
			return err
		}
	}
	return writeBookRows(path, rows)
}

func unitsFloat(v *big.Int) float64 {
	if v == nil {
		return 0
	}
	f := new(big.Float).SetInt(v)
	f.Quo(f, new(big.Float).SetInt(big.NewInt(1_000_000_000_000_000_000)))
	out, _ := f.Float64()
	return out
}

// handleStatsRebuild 手动刷新：去重所有组表并重建总表。
func (s *Server) handleStatsRebuild(w http.ResponseWriter, r *http.Request) {
	root := filepath.Dir(s.groupRoot())
	refreshMasterBalances(r.Context(), s.chain, root)
	if err := rebuildStatsFiles(root); err != nil {
		s.fail(w, 400, err)
		return
	}
	entries, _ := os.ReadDir(root)
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "收益记录-") && strings.HasSuffix(e.Name(), ".xlsx") {
			n++
		}
	}
	s.st.Logf("ok", "已刷新收益总表，共 %d 个组", n)
	s.writeJSON(w, 200, map[string]any{"groups": n})
}
