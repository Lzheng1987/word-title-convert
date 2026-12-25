package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	_ "embed"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
)

//go:embed static/index.html
var indexHTML []byte

// ===================== 编号样式预设 =====================

type LvlSpec struct {
	NumFmt  string
	LvlText string
}

// 生成 9 级编号规格（ilvl 0..8）
func presetLevels(preset string) []LvlSpec {
	specs := make([]LvlSpec, 9)
	for i := 0; i < 9; i++ {
		parts := make([]string, i+1)
		for j := range parts {
			parts[j] = fmt.Sprintf("%%%d", j+1)
		}
		specs[i] = LvlSpec{"decimal", strings.Join(parts, ".")}
	}
	switch preset {
	case "chapter": // 第1章 / 1.1 / 1.1.1
		specs[0] = LvlSpec{"decimal", "第%1章"}
	case "chinese": // 第一章 / 一、 / （一） / 1.1.1.1 ...
		specs[0] = LvlSpec{"chineseCounting", "第%1章"}
		specs[1] = LvlSpec{"chineseCounting", "%1、"}
		specs[2] = LvlSpec{"chineseCounting", "（%1）"}
		specs[3] = LvlSpec{"decimal", "%4"}
	}
	return specs
}

// ===================== numbering.xml 构建 =====================

var numberingTemplate = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:numbering xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">%s</w:numbering>`

func abstractNumXML(abstractID int, preset string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, `<w:abstractNum w:abstractNumId="%d"><w:multiLevelType w:val="multilevel"/>`, abstractID)
	for i, sp := range presetLevels(preset) {
		fmt.Fprintf(&sb,
			`<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="%s"/><w:suff w:val="space"/><w:lvlText w:val="%s"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="0" w:firstLine="0"/></w:pPr></w:lvl>`,
			i, sp.NumFmt, sp.LvlText)
	}
	sb.WriteString(`</w:abstractNum>`)
	return sb.String()
}

func numXML(numID, abstractID int) string {
	return fmt.Sprintf(`<w:num w:numId="%d"><w:abstractNumId w:val="%d"/></w:num>`, numID, abstractID)
}

// 向已有 numbering.xml 合并新的 abstractNum + num，返回新 XML 与新 numId
func mergeNumbering(existing, preset string) (string, int) {
	maxID := func(re *regexp.Regexp) int {
		m := 0
		for _, loc := range re.FindAllStringSubmatch(existing, -1) {
			if v, err := strconv.Atoi(loc[1]); err == nil && v > m {
				m = v
			}
		}
		return m
	}
	reAttr := regexp.MustCompile(`w:abstractNumId="([0-9]+)"`)
	reVal := regexp.MustCompile(`<w:abstractNumId w:val="([0-9]+)"/>`)
	reNum := regexp.MustCompile(`<w:num w:numId="([0-9]+)"`)

	abstractID := maxID(reAttr)
	if v := maxID(reVal); v > abstractID {
		abstractID = v
	}
	abstractID++
	numID := maxID(reNum) + 1

	abstract := abstractNumXML(abstractID, preset)
	num := numXML(numID, abstractID)

	out := existing
	if idx := strings.Index(out, "<w:num "); idx >= 0 {
		out = out[:idx] + abstract + out[idx:]
	} else if idx := strings.Index(out, "</w:numbering>"); idx >= 0 {
		out = out[:idx] + abstract + out[idx:]
	}
	if idx := strings.Index(out, "</w:numbering>"); idx >= 0 {
		out = out[:idx] + num + out[idx:]
	}
	return out, numID
}

// ===================== document.xml 处理 =====================

var (
	paraRe   = regexp.MustCompile(`(?s)<w:p(?:\s[^>]*)?(?:/>|>.*?</w:p>)`)
	pStyleRe = regexp.MustCompile(`<w:pStyle w:val="([^"]+)"`)
	outlRe   = regexp.MustCompile(`<w:outlineLvl w:val="([0-9])"`)
	styleRe  = regexp.MustCompile(`(?s)<w:style\b[^>]*w:styleId="([^"]+)"[^>]*>(.*?)</w:style>`)
	nameRe   = regexp.MustCompile(`<w:name w:val="([^"]+)"`)
	wtRe     = regexp.MustCompile(`(?s)<w:t(\s[^>]*)?>(.*?)</w:t>`)
)

// 从样式名推断标题级别，0 表示非标题（纯数字不在此判断，见 buildStyleMap）
func headingLevelFromName(name string) int {
	name = strings.ToLower(strings.TrimSpace(name))
	m := regexp.MustCompile(`(?:标题|heading)\s*([1-9])`).FindStringSubmatch(name)
	if m != nil {
		lv, _ := strconv.Atoi(m[1])
		return lv
	}
	return 0
}

// styleId -> 标题级别
func buildStyleMap(stylesXML string) map[string]int {
	m := map[string]int{}
	if stylesXML == "" {
		return m
	}
	for _, loc := range styleRe.FindAllStringSubmatch(stylesXML, -1) {
		id, body := loc[1], loc[2]
		nm := nameRe.FindStringSubmatch(body)
		lv := 0
		if nm != nil {
			lv = headingLevelFromName(nm[1])
			if lv > 0 {
				m[id] = lv
				continue
			}
			// 样式名存在且不是纯数字（如 "Normal"）→ 明确不是标题，禁止再回退 styleId，
			// 防止 WPS 模板中 styleId="1"=Normal 被误判为标题 1
			if !regexp.MustCompile(`^[1-9]$`).MatchString(strings.TrimSpace(nm[1])) {
				continue
			}
		}
		// 无样式名，或样式名本身是纯数字时，才用 styleId 回退
		if l := headingLevelFromName(id); l > 0 {
			m[id] = l
		}
	}
	return m
}

// 段落级别：优先样式映射，其次段落 outlineLvl
func paraLevel(para string, styleMap map[string]int) int {
	if m := pStyleRe.FindStringSubmatch(para); m != nil {
		if lv, ok := styleMap[m[1]]; ok {
			return lv
		}
	}
	if m := outlRe.FindStringSubmatch(para); m != nil {
		lv, _ := strconv.Atoi(m[1])
		return lv + 1
	}
	return 0
}

// ===================== 手写编号剥离 =====================

// W = 空白字符类：ASCII 空白 + Unicode 空白（全角空格 U+3000、NBSP 等）
const W = `[\s\p{Zs}]`

var stripPatterns = []*regexp.Regexp{
	// 第1章 / 第一章 / 第 2 节 / 第一章：标题
	regexp.MustCompile(`^` + W + `*第` + W + `*[0-9０-９一二三四五六七八九十百千两]+` + W + `*[章节篇部讲回]` + W + `*[、.．,，:：]?` + W + `*`),
	// 1.1 / 1．2 / 1.2.3（多级点分，含全角点，分隔符可选）
	regexp.MustCompile(`^` + W + `*[0-9０-９]+(?:[.．][0-9０-９]+)+` + W + `*[、.．,，:：]?` + W + `*`),
	// 1-1 / 1-2-3（多级横线）
	regexp.MustCompile(`^` + W + `*[0-9]+(?:-[0-9]+)+` + W + `*[、.．,，:：]?` + W + `*`),
	// 1 / 1、 / 1. / 1) / 1） / 1, / 1　(全角空格)
	regexp.MustCompile(`^` + W + `*[0-9０-９]+(?:` + W + `*[、.．,)）]` + W + `*|` + W + `+)`),
	// （一） / (3) / （1）
	regexp.MustCompile(`^` + W + `*[（(]` + W + `*[0-9０-９一二三四五六七八九十]+` + W + `*[)）]` + W + `*`),
	// 一、 / 二. / 三：标题
	regexp.MustCompile(`^` + W + `*[一二三四五六七八九十百]+` + W + `*[、.．,，:：]` + W + `*`),
	// Chapter 1 / Section 2
	regexp.MustCompile(`(?i)^` + W + `*(?:chapter|section)` + W + `+[0-9]+` + W + `*[.:]?` + W + `*`),
}

// 返回剥离前缀后的文本与是否发生变化
func stripPrefix(s string) (string, bool) {
	changed := false
	for round := 0; round < 6; round++ {
		any := false
		for _, re := range stripPatterns {
			loc := re.FindStringIndex(s)
			if loc != nil && loc[0] == 0 && loc[1] > 0 && loc[1] < len(s) {
				s = s[loc[1]:]
				changed = true
				any = true
			}
		}
		if !any {
			break
		}
	}
	s = strings.TrimLeft(s, " \t　\u00A0\u2007\u202F")
	return s, changed
}

func decodeXML(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">",
		"&quot;", "\"", "&apos;", "'", "&#39;", "'").Replace(s)
}

func encodeXML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// 跨 run 剥离编号前缀：计算合并文本的前缀长度，逐 run 裁剪
func stripNumberInPara(para string) (string, bool) {
	locs := wtRe.FindAllStringSubmatchIndex(para, -1)
	if len(locs) == 0 {
		return para, false
	}
	texts := make([]string, len(locs))
	for i, loc := range locs {
		texts[i] = decodeXML(para[loc[4]:loc[5]])
	}
	full := strings.Join(texts, "")
	remain, changed := stripPrefix(full)
	if !changed {
		return para, false
	}
	fullRunes := []rune(full)
	n := len(fullRunes) - len([]rune(remain))
	out := para
	// 从后往前替换，保持索引有效
	for i := len(locs) - 1; i >= 0; i-- {
		loc := locs[i]
		t := []rune(texts[i])
		var newInner string
		if n >= len(t) {
			newInner = ""
			n -= len(t)
		} else if n > 0 {
			newInner = encodeXML(string(t[n:]))
			n = 0
		} else {
			newInner = encodeXML(texts[i])
		}
		attrs := ""
		if loc[2] >= 0 && loc[3] >= 0 {
			attrs = para[loc[2]:loc[3]]
		}
		replacement := "<w:t" + attrs + ">" + newInner + "</w:t>"
		out = out[:loc[0]] + replacement + out[loc[1]:]
	}
	return out, true
}

// 在 pPr 中注入 numPr（符合 OOXML 元素顺序）
func insertNumPr(para string, ilvl, numID int) string {
	numPr := fmt.Sprintf(`<w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr>`, ilvl, numID)
	if strings.Contains(para, "<w:numPr>") {
		return para
	}
	// numPr 必须位于 pStyle/keepNext/keepLines/pageBreakBefore/framePr/widowControl 之后
	best := -1
	for _, tag := range []string{"<w:pStyle", "<w:keepNext", "<w:keepLines", "<w:pageBreakBefore", "<w:framePr", "<w:widowControl"} {
		idx := strings.Index(para, tag)
		if idx < 0 {
			continue
		}
		if end := strings.Index(para[idx:], "/>"); end >= 0 {
			pos := idx + end + 2
			if pos > best {
				best = pos
			}
		}
	}
	if best >= 0 {
		return para[:best] + numPr + para[best:]
	}
	if strings.Contains(para, "<w:pPr/>") {
		return strings.Replace(para, "<w:pPr/>", "<w:pPr>"+numPr+"</w:pPr>", 1)
	}
	if idx := strings.Index(para, "<w:pPr>"); idx >= 0 {
		pos := idx + len("<w:pPr>")
		return para[:pos] + numPr + para[pos:]
	}
	// 自闭合空段落 <w:p .../>
	if strings.HasPrefix(para, "<w:p") && strings.HasSuffix(para, "/>") {
		return para[:len(para)-2] + "><w:pPr>" + numPr + "</w:pPr></w:p>"
	}
	if m := regexp.MustCompile(`^<w:p\b[^>]*>`).FindStringIndex(para); m != nil {
		pos := m[1]
		return para[:pos] + "<w:pPr>" + numPr + "</w:pPr>" + para[pos:]
	}
	return para
}

// 转换 document.xml，返回新 XML 与统计（"1".."6" 各级标题数，"stripped" 已剥离数）
func convertDocument(docXML, stylesXML, preset string, numID int) (string, map[string]int) {
	styleMap := buildStyleMap(stylesXML)
	stats := map[string]int{"stripped": 0}
	var sb strings.Builder
	last := 0
	for _, loc := range paraRe.FindAllStringIndex(docXML, -1) {
		para := docXML[loc[0]:loc[1]]
		sb.WriteString(docXML[last:loc[0]])
		last = loc[1]
		level := paraLevel(para, styleMap)
		if level >= 1 && level <= 9 {
			// 识别为标题：一律剥离手写编号前缀
			newPara, stripped := stripNumberInPara(para)
			if stripped {
				stats["stripped"]++
			}
			// 无自动编号时注入 numPr
			if !strings.Contains(para, "<w:numPr>") {
				newPara = insertNumPr(newPara, level-1, numID)
			}
			stats[strconv.Itoa(level)]++
			para = newPara
		}
		sb.WriteString(para)
	}
	sb.WriteString(docXML[last:])
	return sb.String(), stats
}

// ===================== docx 整体转换 =====================

func convertDocx(data []byte, preset string) ([]byte, map[string]int, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, fmt.Errorf("无法解析 docx 文件: %v", err)
	}

	files := map[string][]byte{}
	var order []string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, nil, err
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, nil, err
		}
		files[f.Name] = b
		order = append(order, f.Name)
	}

	docXML, ok := files["word/document.xml"]
	if !ok {
		return nil, nil, fmt.Errorf("不是有效的 .docx 文件（缺少 word/document.xml）")
	}

	// 确定新编号的 numId
	var numberingXML []byte
	var numID int
	hasNumbering := false
	if b, ok := files["word/numbering.xml"]; ok {
		hasNumbering = true
		var merged string
		merged, numID = mergeNumbering(string(b), preset)
		numberingXML = []byte(merged)
	} else {
		numberingXML = []byte(fmt.Sprintf(numberingTemplate,
			abstractNumXML(0, preset)+numXML(1, 0)))
		numID = 1
	}

	newDoc, stats := convertDocument(string(docXML), string(files["word/styles.xml"]), preset, numID)

	// 修改 [Content_Types].xml 与 rels（仅当原本没有 numbering.xml 时）
	if !hasNumbering {
		if ct, ok := files["[Content_Types].xml"]; ok && !strings.Contains(string(ct), "numbering+xml") {
			s := string(ct)
			ov := `<Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/>`
			if idx := strings.Index(s, "</Types>"); idx >= 0 {
				files["[Content_Types].xml"] = []byte(s[:idx] + ov + s[idx:])
			}
		}
		relsName := "word/_rels/document.xml.rels"
		if rl, ok := files[relsName]; ok {
			s := string(rl)
			if !strings.Contains(s, `Target="numbering.xml"`) {
				relID := "rIdAutoNum900"
				for strings.Contains(s, `Id="`+relID+`"`) {
					relID += "0"
				}
				rel := fmt.Sprintf(`<Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>`, relID)
				if idx := strings.Index(s, "</Relationships>"); idx >= 0 {
					files[relsName] = []byte(s[:idx] + rel + s[idx:])
				}
			}
		}
	}
	files["word/document.xml"] = []byte(newDoc)
	files["word/numbering.xml"] = numberingXML
	if !hasNumbering {
		order = append(order, "word/numbering.xml")
	}

	// 重新打包
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range order {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return nil, nil, err
		}
		if _, err := fw.Write(files[name]); err != nil {
			return nil, nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), stats, nil
}

// ===================== HTTP =====================

type convertResp struct {
	OK       bool           `json:"ok"`
	Error    string         `json:"error,omitempty"`
	Filename string         `json:"filename,omitempty"`
	Data     string         `json:"data,omitempty"`
	Stats    map[string]int `json:"stats,omitempty"`
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}

func convertHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, convertResp{Error: "仅支持 POST"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, convertResp{Error: "请选择要转换的 .docx 文件"})
		return
	}
	defer file.Close()

	name := header.Filename
	if !strings.HasSuffix(strings.ToLower(name), ".docx") {
		writeJSON(w, convertResp{Error: "仅支持 .docx 格式（旧版 .doc 请先在 Word 中另存为 .docx）"})
		return
	}

	preset := r.FormValue("preset")
	switch preset {
	case "decimal", "chapter", "chinese":
	default:
		preset = "decimal"
	}

	data, err := io.ReadAll(file)
	if err != nil {
		writeJSON(w, convertResp{Error: "读取上传文件失败: " + err.Error()})
		return
	}

	out, stats, err := convertDocx(data, preset)
	if err != nil {
		writeJSON(w, convertResp{Error: err.Error()})
		return
	}

	base := name
	if idx := strings.LastIndex(base, "."); idx > 0 {
		base = base[:idx]
	}
	outName := base + "_自动编号.docx"

	writeJSON(w, convertResp{
		OK:       true,
		Filename: outName,
		Data:     base64.StdEncoding.EncodeToString(out),
		Stats:    stats,
	})
}

func main() {
	port := "10021"
	if len(os.Args) > 1 {
		port = os.Args[1]
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	http.HandleFunc("/api/convert", convertHandler)
	log.Printf("Word 标题自动编号转换工具已启动: http://localhost:%s", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatal(err)
	}
}
