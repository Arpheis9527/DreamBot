package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// 每批跑完把结果追加到「收益记录.xlsx」：第一次创建，之后只在末尾追加，
// 不重新生成表格。字体黑体 12，全部居中。
const statsFileName = "收益记录.xlsx"

var statsHeaders = []string{"日期", "账户地址", "中影帝次数", "当日收入"}

type statsMeta struct {
	Master        string `json:"master"`
	MasterBalance string `json:"masterBalance"`
	Date          string `json:"date"`
}

func statsMetaPath(groupDir string) string { return filepath.Join(groupDir, "统计元数据.json") }

func saveStatsMeta(groupDir string, m statsMeta) {
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = atomicPrivateWrite(statsMetaPath(groupDir), body)
}

func loadStatsMeta(groupDir string) statsMeta {
	var m statsMeta
	body, err := os.ReadFile(statsMetaPath(groupDir))
	if err == nil {
		_ = json.Unmarshal(body, &m)
	}
	return m
}

// appendRunStats 写入当天记录：日期、地址、影帝次数、每日产出（奖励增量）。
func appendRunStats(rootDir, group string, rows []*Pulse, rewards map[common.Address]*rewardInfo, master common.Address, masterBal *big.Int) error {
	if len(rows) == 0 {
		return nil
	}
	name := statsFileName
	if group != "" {
		name = "收益记录-" + group + ".xlsx"
	}
	path := filepath.Join(rootDir, name)
	date := time.Now().Format("2006-01-02")
	groupDir := filepath.Join(rootDir, "data", group)

	var records [][]string
	var sumChamp int64
	var sumDaily float64
	for _, r := range rows {
		if r == nil {
			continue
		}
		addr := strings.ToLower(r.Who.Hex())
		champ := uint64(0)
		if info := rewards[r.Who]; info != nil {
			champ = info.Champ
		}
		daily := 0.0
		if info := rewards[r.Who]; info != nil && info.Total != nil {
			daily = unitsFloat(info.Total)
		}
		records = append(records, []string{
			date, addr, strconv.FormatUint(champ, 10), trimFloat(daily),
		})
		sumChamp += int64(champ)
		sumDaily += daily
	}
	if len(records) == 0 {
		return nil
	}
	saveStatsMeta(groupDir, statsMeta{Master: strings.ToLower(master.Hex()), MasterBalance: masterBal.String(), Date: date})
	if err := createStatsBook(path, statsHeaders); err != nil {
		return err
	}
	out := append([][]string{append([]string(nil), statsHeaders...)}, records...)
	out = append(out, []string{"合计", "", strconv.FormatInt(sumChamp, 10), trimFloat(sumDaily)})
	title := group
	if title == "" {
		title = "默认"
	}
	return writeBookRowsTitle(path, title, out)
}

func commonAddressZero() (z [20]byte) { return }

func createStatsBook(path string, headers []string) error {
	var sheet bytes.Buffer
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheet.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	sheet.WriteString(`<sheetViews><sheetView workbookViewId="0"/></sheetViews>`)
	sheet.WriteString(`<sheetFormatPr defaultRowHeight="22"/>`)
	sheet.WriteString(`<cols>`)
	总表宽度 := []int{12, 12, 12, 14, 16}
	for i := 1; i <= len(headers); i++ {
		w := 14
		if i <= len(总表宽度) {
			w = 总表宽度[i-1]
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
<sheets><sheet name="收益记录" sheetId="1" r:id="rId1"/></sheets></workbook>`),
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

const stylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<fonts count="2">
<font><sz val="12"/><name val="黑体"/></font>
<font><b/><sz val="12"/><name val="黑体"/></font>
</fonts>
<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>
<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>
<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
<cellXfs count="3">
<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>
<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>
<xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center"/></xf>
</cellXfs>
<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>
</styleSheet>`

func rowXML(rowNum int, values []string, header bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<row r="%d" ht="22" customHeight="1">`, rowNum)
	for i, v := range values {
		ref := columnNameStr(i+1) + strconv.Itoa(rowNum)
		style := "0"
		if header {
			style = "2"
		}
		if v != "" && !header && isNumeric(v) {
			fmt.Fprintf(&b, `<c r="%s" s="%s"><v>%s</v></c>`, ref, style, v)
			continue
		}
		fmt.Fprintf(&b, `<c r="%s" s="%s" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`,
			ref, style, escapeXML(v))
	}
	b.WriteString(`</row>`)
	return b.String()
}

func isNumeric(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

func escapeXML(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func columnNameStr(n int) string {
	name := ""
	for n > 0 {
		n--
		name = string(rune('A'+n%26)) + name
		n /= 26
	}
	return name
}

func columnName(n int) (string, int) { return columnNameStr(n), n }

var rowNumRE = regexp.MustCompile(`<row r="(\d+)"`)

// appendStatsRows 把本批记录并入表格：同一天同一账户只保留一行，重复批次覆盖更新。
func appendStatsRows(path string, records [][]string) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			zr.Close()
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			zr.Close()
			return err
		}
		files[f.Name] = data
	}
	zr.Close() // 先关文件，Windows 才允许覆盖重命名
	sheet, ok := files["xl/worksheets/sheet1.xml"]
	if !ok {
		return fmt.Errorf("表格结构损坏：缺少 sheet1.xml")
	}
	merged, err := mergeSheet(sheet, parseSharedStrings(files["xl/sharedStrings.xml"]), records)
	if err != nil {
		return err
	}
	files["xl/worksheets/sheet1.xml"] = merged
	return writeZip(path, files)
}

var (
	cellRE = regexp.MustCompile(`(?s)<c\b[^>]*r="([A-Z]+)(\d+)"[^>]*>(.*?)</c>`)
	valRE  = regexp.MustCompile(`(?s)<(?:v|t)[^>]*>(.*?)</(?:v|t)>`)
	dimRE  = regexp.MustCompile(`<dimension ref="[^"]*"/>`)
)

func colIndex(letters string) int {
	n := 0
	for _, c := range letters {
		n = n*26 + int(c-'A'+1)
	}
	return n - 1
}

func xmlUnescape(s string) string {
	// 先解数字实体（openpyxl/WPS 会把中文写成 &#38472; 这种形式）
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '&' && i+1 < len(s) && s[i+1] == '#' {
			end := strings.IndexByte(s[i:], ';')
			if end > 2 {
				num := s[i+2 : i+end]
				base := 10
				if len(num) > 0 && (num[0] == 'x' || num[0] == 'X') {
					base = 16
					num = num[1:]
				}
				if v, err := strconv.ParseInt(num, base, 32); err == nil && v > 0 && v <= 0x10FFFF {
					b.WriteRune(rune(v))
					i += end + 1
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	r := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&amp;", "&")
	return r.Replace(b.String())
}

func parseSharedStrings(sheet []byte) []string {
	if len(sheet) == 0 {
		return nil
	}
	var out []string
	for _, si := range sharedSIRE.FindAllSubmatch(sheet, -1) {
		var b strings.Builder
		for _, t := range sharedTRE.FindAllSubmatch(si[1], -1) {
			b.WriteString(xmlUnescape(string(t[1])))
		}
		out = append(out, b.String())
	}
	return out
}

var (
	cellFullRE   = regexp.MustCompile(`(?s)<c\b([^>]*?)(/>|>(.*?)</c>)`)
	cellRefRE    = regexp.MustCompile(`r="([A-Z]+)(\d+)"`)
	cellTypeRE   = regexp.MustCompile(`t="([a-zA-Z]+)"`)
	inlineTRE    = regexp.MustCompile(`(?s)<t[^>]*>(.*?)</t>`)
	valueVRE     = regexp.MustCompile(`(?s)<v>(.*?)</v>`)
	sharedSIRE   = regexp.MustCompile(`(?s)<si>(.*?)</si>`)
	sharedTRE    = regexp.MustCompile(`(?s)<t[^>]*>(.*?)</t>`)
	dateSerialRE = regexp.MustCompile(`^\d{5}(\.0+)?$`)
)

func excelDate(serial int) string {
	return time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, serial).Format("2006-01-02")
}

// parseSheetRows 解析工作表：兼容 inlineStr、共享字符串（WPS/Excel 保存后常见）和日期序列号。
func parseSheetRows(sheet []byte, shared []string) [][]string {
	rows := map[int][]string{}
	last := 0
	for _, m := range cellFullRE.FindAllSubmatch(sheet, -1) {
		attrs := string(m[1])
		ref := cellRefRE.FindStringSubmatch(attrs)
		if ref == nil {
			continue
		}
		col := colIndex(ref[1])
		num, err := strconv.Atoi(ref[2])
		if err != nil || num < 1 || col < 0 {
			continue
		}
		inner := string(m[3])
		typ := ""
		if tm := cellTypeRE.FindStringSubmatch(attrs); tm != nil {
			typ = tm[1]
		}
		val := ""
		switch typ {
		case "s":
			if vm := valueVRE.FindStringSubmatch(inner); vm != nil {
				if idx, e := strconv.Atoi(strings.TrimSpace(vm[1])); e == nil && idx >= 0 && idx < len(shared) {
					val = shared[idx]
				}
			}
		case "inlineStr":
			if tm := inlineTRE.FindStringSubmatch(inner); tm != nil {
				val = xmlUnescape(tm[1])
			}
		default:
			if vm := valueVRE.FindStringSubmatch(inner); vm != nil {
				val = xmlUnescape(vm[1])
			} else if tm := inlineTRE.FindStringSubmatch(inner); tm != nil {
				val = xmlUnescape(tm[1])
			}
		}
		for len(rows[num]) <= col {
			rows[num] = append(rows[num], "")
		}
		rows[num][col] = val
		if num > last {
			last = num
		}
	}
	maxCol := 0
	for _, row := range rows {
		if len(row) > maxCol {
			maxCol = len(row)
		}
	}
	out := make([][]string, 0, last)
	for i := 1; i <= last; i++ {
		row := rows[i]
		for len(row) < maxCol {
			row = append(row, "")
		}
		if len(row) > 0 && dateSerialRE.MatchString(strings.TrimSpace(row[0])) {
			if n, e := strconv.Atoi(strings.Split(strings.TrimSpace(row[0]), ".")[0]); e == nil && n > 20000 && n < 80000 {
				row[0] = excelDate(n)
			}
		}
		out = append(out, row)
	}
	return out
}

func mergeSheet(sheet []byte, shared []string, records [][]string) ([]byte, error) {
	rows := parseSheetRows(sheet, shared)
	// 找到真正的表头行（可能上面有“组名”标题行），没有就从空表开始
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
	headers := append([]string(nil), statsHeaders...)
	if headerIdx >= 0 && len(rows[headerIdx]) >= 2 {
		headers = append([]string(nil), rows[headerIdx]...)
	}
	// 去重：同一天同一地址只留一行（后面的值覆盖前面的值，位置保持首次出现）
	uniq := [][]string{headers}
	idx := map[string]int{}
	startRow := 0
	if headerIdx >= 0 {
		startRow = headerIdx + 1
	}
	for _, row := range rows[startRow:] {
		if len(row) < 2 {
			continue
		}
		addr := strings.ToLower(strings.TrimSpace(row[1]))
		if !strings.HasPrefix(addr, "0x") || len(addr) < 4 {
			continue
		}
		key := strings.TrimSpace(row[0]) + "|" + addr
		if j, ok := idx[key]; ok {
			uniq[j] = row
			continue
		}
		idx[key] = len(uniq)
		uniq = append(uniq, row)
	}
	for _, rec := range records {
		if len(rec) < 2 {
			continue
		}
		key := strings.TrimSpace(rec[0]) + "|" + strings.ToLower(strings.TrimSpace(rec[1]))
		if j, ok := idx[key]; ok {
			uniq[j] = rec
			continue
		}
		idx[key] = len(uniq)
		uniq = append(uniq, rec)
	}

	var body strings.Builder
	for i, row := range uniq {
		body.WriteString(rowXML(i+1, row, i == 0))
	}
	start := bytes.Index(sheet, []byte("<sheetData>"))
	end := bytes.Index(sheet, []byte("</sheetData>"))
	if start < 0 || end < 0 || end < start {
		return nil, fmt.Errorf("表格结构损坏：缺少 sheetData")
	}
	out := append([]byte{}, sheet[:start+len("<sheetData>")]...)
	out = append(out, []byte(body.String())...)
	out = append(out, sheet[end:]...)
	dim := fmt.Sprintf(`<dimension ref="A1:%s%d"/>`, columnNameStr(len(statsHeaders)), len(uniq))
	if dimRE.Match(out) {
		out = dimRE.ReplaceAll(out, []byte(dim))
	}
	return out, nil
}

func writeZip(path string, files map[string][]byte) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
		if _, err := w.Write(data); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
