package cmd

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/riba2534/feishu-cli/internal/clierr"
)

// 本文件把本项目 `doc export`（本地 Block→Markdown 转换器）产出的"本地方言"，
// 以及旧版飞书 MCP Markdown 扩展标签（`<lark-table>`/`<lark-tr>`/`<lark-td>`、`<text ...>`）
// 转换为 docs_ai（POST/PUT /open-apis/docs_ai/v1/documents）能正确理解的写法，
// 供 `doc create`（Markdown）与 `doc content-update` 在发送前调用。
//
// 背景（实测，测试文档 overwrite 写回本地导出 Markdown）：
//   - `> [!NOTE]` 被 docs_ai 当普通引用，高亮块退化为 blockquote 且正文多出字面 "[!NOTE]"；
//   - `<image token=.../>` 不是 docs_ai 标签，图片被整块丢弃（degrade_code=5004）；
//   - `<whiteboard token=X type="blank"/>` 触发画板克隆，跨文档/部分画板克隆失败（degrade_code=2105）画板直接消失，
//     去掉 token 则按 type=blank 新建空白画板——两种结果都会丢失原画板内容；
//   - `<span style="color: #hex">` 颜色被静默丢弃；`<mention-user>`/`<mention-doc>` 不被识别；
//   - 旧 MCP `<lark-table>` 与 `<text color/bold/underline/...>` 不被 docs_ai 识别，需转为 `<table>`（含 `<colgroup>`）与 `<span>`/`<b>`/`<u>` 等标签。
//
// 能等价转换的结构就地改写；无法无损还原的结构（画板占位、多维表格、未下载的视频占位、
// 展开过的电子表格、导出时就未能表达的块）fail-closed 拒绝执行，绝不静默破坏原文档。

// dialectConversion 记录一次转换的统计，便于在 stderr 告知用户发生了哪些改写。
type dialectConversion struct {
	counts map[string]int
}

func (d *dialectConversion) add(kind string) {
	if d.counts == nil {
		d.counts = map[string]int{}
	}
	d.counts[kind]++
}

// summary 返回形如 "callout×2, image×1" 的统计；无改写时返回空串。
func (d dialectConversion) summary() string {
	if len(d.counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(d.counts))
	for k := range d.counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s×%d", k, d.counts[k]))
	}
	return strings.Join(parts, ", ")
}

// dialectIssue 是一处无法无损转换的本地方言。
type dialectIssue struct {
	line   int
	text   string
	reason string
}

// calloutDocsAIColors 把本地 callout 类型映射为 docs_ai 的 background-color / border-color，
// 与本地导入（markdown_to_block）的配色保持一致：WARNING 红、CAUTION 橙、TIP 黄、SUCCESS 绿、NOTE/INFO 蓝、IMPORTANT 紫。
var calloutDocsAIColors = map[string]string{
	"WARNING":   "red",
	"CAUTION":   "orange",
	"TIP":       "yellow",
	"SUCCESS":   "green",
	"NOTE":      "blue",
	"INFO":      "blue",
	"IMPORTANT": "purple",
}

// calloutColorByIndex 对应本地 <callout color="N">（飞书 Callout 背景色枚举：1 红 2 橙 3 黄 4 绿 5 蓝 6 紫 7 灰，8-14 为同色相深色）。
var calloutColorByIndex = map[int]string{
	1: "red", 2: "orange", 3: "yellow", 4: "green", 5: "blue", 6: "purple", 7: "gray",
	8: "red", 9: "orange", 10: "yellow", 11: "green", 12: "blue", 13: "purple", 14: "gray",
}

// textColorByHex / bgColorByHex 是本地导出 wrapHighlightSpan 所用 CSS 颜色（converter.fontColorMap /
// fontBgColorMap）到 docs_ai 颜色名的反向映射。
var textColorByHex = map[string]string{
	"#ef4444": "red", "#f97316": "orange", "#eab308": "yellow", "#22c55e": "green",
	"#3b82f6": "blue", "#a855f7": "purple", "#6b7280": "gray",
}

var bgColorByHex = map[string]string{
	"#fef2f2": "light-red", "#fff7ed": "light-orange", "#fefce8": "light-yellow", "#f0fdf4": "light-green",
	"#eff6ff": "light-blue", "#faf5ff": "light-purple", "#f9fafb": "light-gray",
	"#fecaca": "red", "#fed7aa": "orange", "#fef08a": "yellow", "#bbf7d0": "green",
	"#bfdbfe": "blue", "#e9d5ff": "purple", "#e5e7eb": "medium-gray",
}

// docsAITextColors / docsAIBgColors 是 docs_ai 接受的颜色名（含 grey → gray 规范化）。
var docsAITextColors = map[string]string{
	"red": "red", "orange": "orange", "yellow": "yellow", "green": "green",
	"blue": "blue", "purple": "purple", "gray": "gray", "grey": "gray",
}

var docsAIBgColors = map[string]string{
	"red": "red", "orange": "orange", "yellow": "yellow", "green": "green",
	"blue": "blue", "purple": "purple", "gray": "gray", "grey": "gray",
	"light-red": "light-red", "light-orange": "light-orange", "light-yellow": "light-yellow",
	"light-green": "light-green", "light-blue": "light-blue", "light-purple": "light-purple",
	"light-gray": "light-gray", "light-grey": "light-gray",
	"medium-gray": "medium-gray", "medium-grey": "medium-gray",
}

var (
	ghCalloutStartRe = regexp.MustCompile(`^( {0,3})>[ \t]?\[!([A-Za-z]+)\][ \t]*(.*)$`)
	quoteLineRe      = regexp.MustCompile(`^( {0,3})>[ \t]?(.*)$`)
	gridOpenLineRe   = regexp.MustCompile(`^<grid\s+cols="(\d+)"\s*>$`)
	gridOpenInlineRe = regexp.MustCompile(`<grid\s+cols="(\d+)"\s*>`)
	htmlTagRe        = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:\s+[a-zA-Z_:][-a-zA-Z0-9_:.]*(?:\s*=\s*(?:"[^"]*"|'[^']*'))?)*)\s*(/?)>`)
	htmlAttrRe       = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	mentionDocRe     = regexp.MustCompile(`<mention-doc\b([^>]*)>(.*?)</mention-doc>`)
	unsupportedCmtRe = regexp.MustCompile(`<!--\s*(不支持的块类型|AI 模板块|递归深度超限|Grid 递归深度超限|GridColumn 递归深度超限)`)
	expandedSheetRe  = regexp.MustCompile(`^<!--\s*sheet\s+token="`)
	viewCommentRe    = regexp.MustCompile(`^<!--\s*不支持的块类型:\s*View\s*\(type=33\)\s*-->$`)
)

// convertLocalDialectForDocsAI 转换本地方言；遇到无法无损转换的结构返回 fail-closed 错误（exit 2）。
func convertLocalDialectForDocsAI(markdown string) (string, dialectConversion, error) {
	var conv dialectConversion
	var issues []dialectIssue
	lines := strings.Split(markdown, "\n")
	out := convertDialectLines(lines, 1, &conv, &issues)
	if len(issues) > 0 {
		return "", conv, dialectIssuesError(issues)
	}
	return strings.Join(out, "\n"), conv, nil
}

func dialectIssuesError(issues []dialectIssue) error {
	var b strings.Builder
	b.WriteString("检测到 doc export 本地方言中无法由 docs_ai 无损写回的结构，写回会丢失原内容，已拒绝执行：")
	const maxShow = 8
	for i, is := range issues {
		if i >= maxShow {
			fmt.Fprintf(&b, "\n  … 另有 %d 处", len(issues)-maxShow)
			break
		}
		text := is.text
		if r := []rune(text); len(r) > 80 {
			text = string(r[:80]) + "…"
		}
		fmt.Fprintf(&b, "\n  - 第 %d 行 %s：%s", is.line, text, is.reason)
	}
	b.WriteString("\n处理建议：改用 --mode replace_range / insert_* 只改写不含这些结构的章节（可配合 --block-id 精确定位，" +
		"block id 用 `feishu-cli doc read <doc> --with-ids` 获取）；或删除对应行表示明确放弃该内容；" +
		"画板可改写为 ```mermaid 代码块或 <whiteboard type=\"mermaid\">…</whiteboard> 重新生成。")
	return clierr.Usagef("%s", b.String())
}

// convertDialectLines 逐行转换；lineBase 为 lines[0] 在原文中的行号（用于报错定位）。
func convertDialectLines(lines []string, lineBase int, conv *dialectConversion, issues *[]dialectIssue) []string {
	out := make([]string, 0, len(lines))
	var fenceChar byte
	fenceLen := 0
	var gridCols []int // 嵌套 grid 的列数栈

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		lineNo := lineBase + i

		// 围栏代码块内原样保留
		if ch, n, ok := dialectFence(line); ok {
			if fenceChar == 0 {
				fenceChar, fenceLen = ch, n
				out = append(out, line)
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), string(ch))) == "" {
				fenceChar, fenceLen = 0, 0
			}
			out = append(out, line)
			continue
		}
		if fenceChar != 0 {
			out = append(out, line)
			continue
		}

		// GitHub 风格 callout：> [!TYPE] + 后续 > 行
		if m := ghCalloutStartRe.FindStringSubmatch(line); m != nil {
			typ := strings.ToUpper(m[2])
			inner := []string{}
			if strings.TrimSpace(m[3]) != "" {
				inner = append(inner, m[3])
			}
			j := i + 1
			for ; j < len(lines); j++ {
				qm := quoteLineRe.FindStringSubmatch(lines[j])
				if qm == nil {
					break
				}
				inner = append(inner, qm[2])
			}
			if typ == "WARNING" && strings.Contains(strings.Join(inner, "\n"), "同步块内容未展开") {
				*issues = append(*issues, dialectIssue{line: lineNo, text: strings.TrimSpace(line),
					reason: "同步块在导出时未能展开（只有警告占位），写回会用一段警告文字替换原同步块"})
				i = j - 1
				continue
			}
			color := calloutDocsAIColors[typ]
			if color == "" {
				color = "blue" // 与本地导入一致：未知类型按 NOTE 蓝色处理
			}
			if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
				out = append(out, "")
			}
			out = append(out, fmt.Sprintf(`<callout background-color="light-%s" border-color="%s">`, color, color), "")
			out = append(out, convertDialectLines(inner, lineNo+1, conv, issues)...)
			out = append(out, "", "</callout>")
			conv.add("callout")
			i = j - 1
			continue
		}

		trimmed := strings.TrimSpace(line)

		// 本地导出的 grid 多行形态：<grid cols="N"> / <column> / </column> / </grid>
		if m := gridOpenLineRe.FindStringSubmatch(trimmed); m != nil {
			n, _ := strconv.Atoi(m[1])
			gridCols = append(gridCols, n)
			out = append(out, "<grid>")
			conv.add("grid")
			continue
		}
		if len(gridCols) > 0 {
			switch trimmed {
			case "<column>":
				out = append(out, fmt.Sprintf(`<column width-ratio="%s">`, gridRatio(gridCols[len(gridCols)-1])), "")
				continue
			case "</column>":
				out = append(out, "", "</column>")
				continue
			case "</grid>":
				gridCols = gridCols[:len(gridCols)-1]
				out = append(out, "</grid>")
				continue
			}
		}

		// 旧版 MCP 表格：<lark-table ...>...</lark-table>（支持跨多行与单行，跳过行内代码中的字面量）
		if start, end, attrText, ok := findLarkTableOpenOutsideInlineCode(line); ok {
			if endLineIdx, closeStart, closeEnd, found := findLarkTableClose(lines, i, end); found {
				var innerRaw string
				if endLineIdx == i {
					innerRaw = line[end:closeStart]
				} else {
					var sb strings.Builder
					sb.WriteString(line[end:])
					for k := i + 1; k < endLineIdx; k++ {
						sb.WriteByte('\n')
						sb.WriteString(lines[k])
					}
					sb.WriteByte('\n')
					sb.WriteString(lines[endLineIdx][:closeStart])
					innerRaw = sb.String()
				}
				if tableHTML, converted := convertLarkTable(attrText, innerRaw, lineNo, conv, issues); converted {
					prefix := line[:start]
					suffix := lines[endLineIdx][closeEnd:]
					if strings.TrimSpace(prefix) != "" {
						out = append(out, convertDialectLineInline(prefix, lineNo, conv, issues))
					}
					if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
						out = append(out, "")
					}
					out = append(out, strings.Split(tableHTML, "\n")...)
					if strings.TrimSpace(suffix) != "" {
						out = append(out, "")
						out = append(out, convertDialectLines([]string{strings.TrimLeft(suffix, " \t")}, lineBase+endLineIdx, conv, issues)...)
					} else if endLineIdx+1 < len(lines) && strings.TrimSpace(lines[endLineIdx+1]) != "" {
						out = append(out, "")
					}
					i = endLineIdx
					continue
				}
			}
		}

		// 整行级 fail-closed 标记
		if expandedSheetRe.MatchString(trimmed) {
			*issues = append(*issues, dialectIssue{line: lineNo, text: trimmed,
				reason: "这是导出时展开的内嵌电子表格，写回会把电子表格替换成普通表格"})
			out = append(out, line)
			continue
		}
		if viewCommentRe.MatchString(trimmed) {
			// 旧版导出把附件外层的视图块写成"不支持"注释，附件本身已单独导出：丢弃注释即可
			conv.add("view-comment")
			continue
		}
		if unsupportedCmtRe.MatchString(trimmed) {
			*issues = append(*issues, dialectIssue{line: lineNo, text: trimmed,
				reason: "导出时未能表达的块（只有注释占位），写回会删除原块"})
			out = append(out, line)
			continue
		}

		out = append(out, convertDialectLineInline(line, lineNo, conv, issues))
	}
	return out
}

// gridRatio 返回 N 列均分时的 width-ratio（docs_ai 要求各列之和为 1）。
func gridRatio(n int) string {
	if n <= 0 {
		n = 2
	}
	return strconv.FormatFloat(1/float64(n), 'f', 4, 64)
}

// dialectFence 判断是否为围栏代码块行（``` 或 ~~~，长度 ≥ 3，至多 3 空格缩进）。
func dialectFence(line string) (byte, int, bool) {
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent > 3 {
		return 0, 0, false
	}
	s := line[indent:]
	if len(s) < 3 || (s[0] != '`' && s[0] != '~') {
		return 0, 0, false
	}
	ch := s[0]
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.Contains(s[n:], "`") {
		return 0, 0, false // 反引号围栏的信息串不能含反引号（那是行内代码）
	}
	return ch, n, true
}

// inlineCodeSpanEnd 从 s[pos]（必须是反引号）起查找同长度的闭合反引号串。
// 找到返回闭合串之后的下标与 true；未闭合返回起点反引号串之后的下标与 false。
func inlineCodeSpanEnd(s string, pos int) (int, bool) {
	run := 0
	for pos+run < len(s) && s[pos+run] == '`' {
		run++
	}
	for k := pos + run; k < len(s); {
		if s[k] != '`' {
			k++
			continue
		}
		r := 0
		for k+r < len(s) && s[k+r] == '`' {
			r++
		}
		if r == run {
			return k + r, true
		}
		k += r
	}
	return pos + run, false
}

// mapOutsideInlineCode 只对行内代码（反引号串）以外的片段应用 fn。
func mapOutsideInlineCode(line string, fn func(string) string) string {
	if !strings.Contains(line, "`") {
		return fn(line)
	}
	var b strings.Builder
	start := 0 // 当前非代码片段起点
	i := 0
	for i < len(line) {
		if line[i] != '`' {
			i++
			continue
		}
		end, closed := inlineCodeSpanEnd(line, i)
		if !closed {
			i = end // 无闭合：按字面文本处理
			continue
		}
		b.WriteString(fn(line[start:i]))
		b.WriteString(line[i:end])
		i = end
		start = i
	}
	b.WriteString(fn(line[start:]))
	return b.String()
}

// convertDialectLineInline 对整行执行行内方言转换（均跳过行内代码）。
func convertDialectLineInline(line string, lineNo int, conv *dialectConversion, issues *[]dialectIssue) string {
	line = mapOutsideInlineCode(line, func(seg string) string {
		return convertDialectInline(seg, lineNo, conv, issues)
	})
	return convertLarkTextTags(line, conv)
}

// convertDialectInline 转换行内（非代码）片段中的本地 HTML 扩展标签。
func convertDialectInline(seg string, lineNo int, conv *dialectConversion, issues *[]dialectIssue) string {
	if !strings.Contains(seg, "<") {
		return seg
	}
	// <mention-doc token=".." type="..">标题</mention-doc> → <cite type="doc" doc-id=".."/>
	seg = mentionDocRe.ReplaceAllStringFunc(seg, func(raw string) string {
		m := mentionDocRe.FindStringSubmatch(raw)
		attrs := parseDialectAttrs(m[1])
		if attrs["token"] == "" {
			return raw
		}
		conv.add("mention-doc")
		return fmt.Sprintf(`<cite type="doc" doc-id="%s"/>`, escapeDialectAttr(attrs["token"]))
	})

	// 单行 grid：<grid cols="N"><column>..</column>..</grid>
	if gridOpenInlineRe.MatchString(seg) {
		seg = convertInlineGrid(seg, conv)
	}

	return htmlTagRe.ReplaceAllStringFunc(seg, func(raw string) string {
		m := htmlTagRe.FindStringSubmatch(raw)
		closing, name, attrText := m[1] == "/", strings.ToLower(m[2]), m[3]
		if closing {
			return raw
		}
		attrs := parseDialectAttrs(attrText)
		switch name {
		case "image":
			token := attrs["token"]
			if token == "" {
				return raw
			}
			conv.add("image")
			out := fmt.Sprintf(`<img src="%s"`, escapeDialectAttr(token))
			for _, k := range []string{"width", "height", "caption"} {
				if v := attrs[k]; v != "" {
					out += fmt.Sprintf(` %s="%s"`, k, escapeDialectAttr(v))
				}
			}
			return out + "/>"
		case "file":
			token := attrs["token"]
			if token == "" {
				return raw
			}
			conv.add("file")
			out := fmt.Sprintf(`<source token="%s"`, escapeDialectAttr(token))
			if v := attrs["name"]; v != "" {
				out += fmt.Sprintf(` name="%s"`, escapeDialectAttr(v))
			}
			return out + "/>"
		case "mention-user":
			id := attrs["id"]
			if id == "" {
				return raw
			}
			conv.add("mention-user")
			return fmt.Sprintf(`<cite type="user" user-id="%s"/>`, escapeDialectAttr(id))
		case "span":
			style, ok := attrs["style"]
			if !ok {
				return raw
			}
			textColor, bgColor, known := parseDialectSpanStyle(style)
			if !known {
				return raw // 非本地导出产生的 style（用户自写），原样交给服务端
			}
			conv.add("span")
			out := "<span"
			if textColor != "" {
				out += fmt.Sprintf(` text-color="%s"`, textColor)
			}
			if bgColor != "" {
				out += fmt.Sprintf(` background-color="%s"`, bgColor)
			}
			return out + ">"
		case "callout":
			// 本地导入语法 <callout type="NOTE" color="6">：docs_ai 不认 type/color（degrade 5002，颜色丢失）
			_, hasType := attrs["type"]
			_, hasColor := attrs["color"]
			if !hasType && !hasColor {
				return raw
			}
			color := ""
			if v, err := strconv.Atoi(attrs["color"]); err == nil {
				color = calloutColorByIndex[v]
			}
			if color == "" {
				color = calloutDocsAIColors[strings.ToUpper(attrs["type"])]
			}
			if color == "" {
				color = "blue"
			}
			conv.add("callout")
			out := fmt.Sprintf(`<callout background-color="light-%s" border-color="%s"`, color, color)
			if v := attrs["emoji"]; v != "" {
				out += fmt.Sprintf(` emoji="%s"`, escapeDialectAttr(v))
			}
			if m[4] == "/" {
				return out + "/>"
			}
			return out + ">"
		case "whiteboard":
			_, hasToken := attrs["token"]
			if hasToken && strings.EqualFold(attrs["type"], "blank") {
				*issues = append(*issues, dialectIssue{line: lineNo, text: raw,
					reason: "本地导出的画板占位（token + type=\"blank\"）：docs_ai 会新建空白画板，或按 token 克隆（跨文档等场景实测 degrade_code=2105 失败），原画板内容无法还原"})
			}
			return raw
		case "bitable":
			*issues = append(*issues, dialectIssue{line: lineNo, text: raw,
				reason: "内嵌多维表格无法通过 Markdown 重新引用或复制"})
			return raw
		case "sheet":
			if _, hasToken := attrs["token"]; hasToken {
				*issues = append(*issues, dialectIssue{line: lineNo, text: raw,
					reason: "本地导出的内嵌电子表格占位：写回只会新建空白表格或复制出一份新表格，原表格引用无法保留"})
			}
			return raw
		case "video":
			if strings.HasPrefix(attrs["src"], "feishu://") {
				*issues = append(*issues, dialectIssue{line: lineNo, text: raw,
					reason: "未下载的视频占位（feishu:// 引用），写回会丢失视频"})
			}
			return raw
		}
		return raw
	})
}

// convertInlineGrid 处理单行 grid：<grid cols="N"> → <grid>，其后的 <column> 补 width-ratio。
func convertInlineGrid(seg string, conv *dialectConversion) string {
	var b strings.Builder
	rest := seg
	for {
		loc := gridOpenInlineRe.FindStringSubmatchIndex(rest)
		if loc == nil {
			b.WriteString(rest)
			break
		}
		n, _ := strconv.Atoi(rest[loc[2]:loc[3]])
		b.WriteString(rest[:loc[0]])
		b.WriteString("<grid>")
		conv.add("grid")
		rest = rest[loc[1]:]
		end := strings.Index(rest, "</grid>")
		body := rest
		if end >= 0 {
			body = rest[:end]
		}
		body = strings.ReplaceAll(body, "<column>", fmt.Sprintf(`<column width-ratio="%s">`, gridRatio(n)))
		b.WriteString(body)
		if end < 0 {
			break
		}
		rest = rest[end:]
	}
	return b.String()
}

// parseDialectSpanStyle 解析本地导出的 style="color: #x; background-color: #y"。
// 只有所有声明都能映射到 docs_ai 颜色名时 known=true。
func parseDialectSpanStyle(style string) (textColor, bgColor string, known bool) {
	decls := strings.Split(style, ";")
	seen := false
	for _, d := range decls {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		kv := strings.SplitN(d, ":", 2)
		if len(kv) != 2 {
			return "", "", false
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		val := strings.ToLower(strings.TrimSpace(kv[1]))
		switch key {
		case "color":
			c, ok := textColorByHex[val]
			if !ok {
				return "", "", false
			}
			textColor = c
		case "background-color":
			c, ok := bgColorByHex[val]
			if !ok {
				return "", "", false
			}
			bgColor = c
		default:
			return "", "", false
		}
		seen = true
	}
	return textColor, bgColor, seen
}

func parseDialectAttrs(s string) map[string]string {
	attrs := map[string]string{}
	for _, m := range htmlAttrRe.FindAllStringSubmatch(s, -1) {
		v := m[2]
		if v == "" {
			v = m[3]
		}
		attrs[strings.ToLower(m[1])] = v
	}
	return attrs
}

func escapeDialectAttr(s string) string {
	return strings.NewReplacer(`&`, "&amp;", `"`, "&quot;", `<`, "&lt;", `>`, "&gt;").Replace(s)
}

func normalizeDocsAITextColor(v string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(v))
	if c, ok := docsAITextColors[s]; ok {
		return c, true
	}
	if c, ok := textColorByHex[s]; ok {
		return c, true
	}
	return "", false
}

func normalizeDocsAIBgColor(v string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(v))
	if c, ok := docsAIBgColors[s]; ok {
		return c, true
	}
	if c, ok := bgColorByHex[s]; ok {
		return c, true
	}
	return "", false
}

func parseDialectBoolAttr(v string) (val bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return true, true
	case "false", "0":
		return false, true
	default:
		return false, false
	}
}

func isBackslashEscaped(s string, idx int) bool {
	bs := 0
	for k := idx - 1; k >= 0 && s[k] == '\\'; k-- {
		bs++
	}
	return bs%2 == 1
}

// findTagClose 从 '<' 位置向后查找匹配的 '>'，跳过单双引号内的字符。
func findTagClose(s string, openPos int) int {
	var quote byte
	for i := openPos + 1; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

// matchOpenTag 在 s[pos:] 处匹配指定标签名的开标签（大小写不敏感，非自闭合）。
// 返回 '>' 之后的下标与属性文本。
func matchOpenTag(s string, pos int, tagName string) (end int, attrText string, ok bool) {
	if pos >= len(s) || s[pos] != '<' || isBackslashEscaped(s, pos) {
		return 0, "", false
	}
	n := len(tagName)
	if pos+1+n >= len(s) || !strings.EqualFold(s[pos+1:pos+1+n], tagName) {
		return 0, "", false
	}
	next := s[pos+1+n]
	if next != '>' && next != ' ' && next != '\t' && next != '\r' && next != '\n' {
		return 0, "", false
	}
	gt := findTagClose(s, pos)
	if gt < 0 {
		return 0, "", false
	}
	rawAttr := s[pos+1+n : gt]
	if strings.HasSuffix(strings.TrimSpace(rawAttr), "/") {
		return 0, "", false // 自闭合标签
	}
	return gt + 1, rawAttr, true
}

// matchCloseTag 在 s[pos:] 处匹配 </tagName>（大小写不敏感，允许闭合符前空白）。
func matchCloseTag(s string, pos int, tagName string) (end int, ok bool) {
	if pos+2 >= len(s) || s[pos] != '<' || s[pos+1] != '/' || isBackslashEscaped(s, pos) {
		return 0, false
	}
	n := len(tagName)
	if pos+2+n >= len(s) || !strings.EqualFold(s[pos+2:pos+2+n], tagName) {
		return 0, false
	}
	k := pos + 2 + n
	for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\r' || s[k] == '\n') {
		k++
	}
	if k < len(s) && s[k] == '>' {
		return k + 1, true
	}
	return 0, false
}

// parseStrictDialectAttrs 解析标签属性，若存在未匹配的裸属性或非法片段返回 ok=false。
func parseStrictDialectAttrs(attrText string) (map[string]string, bool) {
	if strings.TrimSpace(attrText) == "" {
		return map[string]string{}, true
	}
	stripped := htmlAttrRe.ReplaceAllString(attrText, "")
	if strings.TrimSpace(stripped) != "" {
		return nil, false
	}
	return parseDialectAttrs(attrText), true
}

type larkTextFrame struct {
	rawOpen  string
	attrText string
	buf      strings.Builder
}

// convertLarkTextTags 将旧版 MCP `<text ...>...</text>` 行内富文本转换为 docs_ai 标签。
// 采用栈式单遍扫描，支持嵌套及内部含行内代码；跳过行内代码中的字面量，
// 遇到未知属性（如 SVG `<text x="10" y="20">`）或无法映射的颜色时原样保留。
func convertLarkTextTags(seg string, conv *dialectConversion) string {
	if !strings.Contains(strings.ToLower(seg), "<text") {
		return seg
	}
	var root strings.Builder
	var stack []*larkTextFrame
	write := func(s string) {
		if len(stack) == 0 {
			root.WriteString(s)
		} else {
			stack[len(stack)-1].buf.WriteString(s)
		}
	}

	for i := 0; i < len(seg); {
		if seg[i] == '`' {
			end, _ := inlineCodeSpanEnd(seg, i)
			write(seg[i:end])
			i = end
			continue
		}
		if seg[i] == '<' {
			if end, attrText, ok := matchOpenTag(seg, i, "text"); ok {
				stack = append(stack, &larkTextFrame{
					rawOpen:  seg[i:end],
					attrText: attrText,
				})
				i = end
				continue
			}
			if end, ok := matchCloseTag(seg, i, "text"); ok && len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				inner := top.buf.String()
				if rep, ok := renderLarkText(top.attrText, inner); ok {
					write(rep)
					conv.add("text")
				} else {
					write(top.rawOpen)
					write(inner)
					write(seg[i:end])
				}
				i = end
				continue
			}
		}
		write(seg[i : i+1])
		i++
	}

	// 未闭合的 <text> 原样吐回
	for _, fr := range stack {
		root.WriteString(fr.rawOpen)
		root.WriteString(fr.buf.String())
	}
	return root.String()
}

// renderLarkText 将 `<text ...>` 属性与正文转换为 docs_ai 行内标签组合。
func renderLarkText(attrText, inner string) (string, bool) {
	attrs, ok := parseStrictDialectAttrs(attrText)
	if !ok || len(attrs) == 0 {
		return "", false
	}
	var (
		bold, italic, underline, strike, code bool
		textColor, bgColor                    string
	)
	for k, v := range attrs {
		switch k {
		case "bold":
			b, valid := parseDialectBoolAttr(v)
			if !valid {
				return "", false
			}
			bold = b
		case "italic":
			b, valid := parseDialectBoolAttr(v)
			if !valid {
				return "", false
			}
			italic = b
		case "underline":
			b, valid := parseDialectBoolAttr(v)
			if !valid {
				return "", false
			}
			underline = b
		case "strikethrough", "line-through":
			b, valid := parseDialectBoolAttr(v)
			if !valid {
				return "", false
			}
			strike = b
		case "code":
			b, valid := parseDialectBoolAttr(v)
			if !valid {
				return "", false
			}
			code = b
		case "color", "text-color":
			c, valid := normalizeDocsAITextColor(v)
			if !valid {
				return "", false
			}
			textColor = c
		case "background-color", "bg-color":
			c, valid := normalizeDocsAIBgColor(v)
			if !valid {
				return "", false
			}
			bgColor = c
		default:
			// 遇到未知属性（例如 SVG 的 x/y/font-size）时原样保留，绝不误改
			return "", false
		}
	}
	if !bold && !italic && !underline && !strike && !code && textColor == "" && bgColor == "" {
		return "", false
	}

	out := inner
	if code {
		out = "<code>" + out + "</code>"
	}
	if underline {
		out = "<u>" + out + "</u>"
	}
	if strike {
		out = "<del>" + out + "</del>"
	}
	if italic {
		out = "<em>" + out + "</em>"
	}
	if bold {
		out = "<b>" + out + "</b>"
	}
	if textColor != "" || bgColor != "" {
		span := "<span"
		if textColor != "" {
			span += fmt.Sprintf(` text-color="%s"`, textColor)
		}
		if bgColor != "" {
			span += fmt.Sprintf(` background-color="%s"`, bgColor)
		}
		out = span + ">" + out + "</span>"
	}
	return out, true
}

// findLarkTableOpenOutsideInlineCode 在行内代码之外查找首个 `<lark-table...>` 开标签。
func findLarkTableOpenOutsideInlineCode(line string) (start, end int, attrText string, ok bool) {
	if !strings.Contains(strings.ToLower(line), "<lark-table") {
		return 0, 0, "", false
	}
	scanSeg := func(segStart, segEnd int) (int, int, string, bool) {
		seg := line[segStart:segEnd]
		for p := 0; p < len(seg); p++ {
			if seg[p] == '<' {
				if e, attr, matched := matchOpenTag(seg, p, "lark-table"); matched {
					return segStart + p, segStart + e, attr, true
				}
			}
		}
		return 0, 0, "", false
	}

	if !strings.Contains(line, "`") {
		return scanSeg(0, len(line))
	}
	segStart := 0
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		end, closed := inlineCodeSpanEnd(line, i)
		if !closed {
			i = end
			continue
		}
		if s, e, attr, matched := scanSeg(segStart, i); matched {
			return s, e, attr, true
		}
		i = end
		segStart = i
	}
	return scanSeg(segStart, len(line))
}

// findLarkTableClose 从指定行和列起向后查找匹配的 `</lark-table>`，跳过围栏代码块与行内代码。
func findLarkTableClose(lines []string, startLine, startCol int) (lineIdx, closeStart, closeEnd int, found bool) {
	var fenceChar byte
	fenceLen := 0
	depth := 1
	for li := startLine; li < len(lines); li++ {
		line := lines[li]
		col := 0
		if li == startLine {
			col = startCol
		} else {
			if ch, n, ok := dialectFence(line); ok {
				if fenceChar == 0 {
					fenceChar, fenceLen = ch, n
					continue
				}
				if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), string(ch))) == "" {
					fenceChar, fenceLen = 0, 0
				}
				continue
			}
			if fenceChar != 0 {
				continue
			}
		}

		// 在该行 [col:] 中跳过行内代码扫描 <lark-table> / </lark-table>
		for p := col; p < len(line); {
			if line[p] == '`' {
				p, _ = inlineCodeSpanEnd(line, p)
				continue
			}
			if line[p] == '<' {
				if e, _, matched := matchOpenTag(line, p, "lark-table"); matched {
					depth++
					p = e
					continue
				}
				if e, matched := matchCloseTag(line, p, "lark-table"); matched {
					depth--
					if depth == 0 {
						return li, p, e, true
					}
					p = e
					continue
				}
			}
			p++
		}
	}
	return 0, 0, 0, false
}

type larkTagBlock struct {
	tagName    string
	attrText   string
	inner      string
	innerStart int // inner 在输入串中的起始字节偏移（用于精确计算行号）
}

// extractLarkTagBlocks 按文档顺序提取同级命名标签块（如 lark-tr 或 lark-td/lark-th）。
func extractLarkTagBlocks(s string, names ...string) []larkTagBlock {
	var blocks []larkTagBlock
	for i := 0; i < len(s); {
		if s[i] != '<' {
			i++
			continue
		}
		matchedName := ""
		openEnd := 0
		attrText := ""
		for _, name := range names {
			if e, attr, ok := matchOpenTag(s, i, name); ok {
				matchedName = name
				openEnd = e
				attrText = attr
				break
			}
		}
		if matchedName == "" {
			i++
			continue
		}
		// 查找匹配的闭合标签（跳过行内代码与同名嵌套）
		depth := 1
		foundClose := -1
		closeEnd := -1
		for p := openEnd; p < len(s); {
			if s[p] == '`' {
				p, _ = inlineCodeSpanEnd(s, p)
				continue
			}
			if s[p] == '<' {
				if e, _, ok := matchOpenTag(s, p, matchedName); ok {
					depth++
					p = e
					continue
				}
				if e, ok := matchCloseTag(s, p, matchedName); ok {
					depth--
					if depth == 0 {
						foundClose = p
						closeEnd = e
						break
					}
					p = e
					continue
				}
			}
			p++
		}
		if foundClose < 0 {
			return nil // 存在未闭合子标签：整体放弃改写，避免静默截断
		}
		blocks = append(blocks, larkTagBlock{
			tagName:    matchedName,
			attrText:   attrText,
			inner:      s[openEnd:foundClose],
			innerStart: openEnd,
		})
		i = closeEnd
	}
	return blocks
}

// convertLarkTable 将 `<lark-table>` 转为 docs_ai HTML `<table>`（含 `<colgroup>` 与 `<thead>`/`<tbody>`）。
// 表格内部不输出空行，确保 Markdown 模式下整个 `<table>` 不会被空行截断。
func convertLarkTable(tableAttrText, innerRaw string, baseLine int, conv *dialectConversion, issues *[]dialectIssue) (string, bool) {
	rows := extractLarkTagBlocks(innerRaw, "lark-tr")
	if len(rows) == 0 {
		return "", false
	}
	// 先校验所有行的单元格结构完整，再执行内部转换，避免结构失败时对 conv/issues 产生半边副作用
	rowCells := make([][]larkTagBlock, len(rows))
	for rIdx, row := range rows {
		cells := extractLarkTagBlocks(row.inner, "lark-td", "lark-th")
		if len(cells) == 0 {
			return "", false
		}
		rowCells[rIdx] = cells
	}

	tableAttrs := parseDialectAttrs(tableAttrText)
	headerRow, _ := parseDialectBoolAttr(tableAttrs["header-row"])
	colWidths := parseLarkTableColumnWidths(tableAttrs["column-widths"])

	renderedRows := make([]string, 0, len(rows))
	for rIdx, row := range rows {
		var rb strings.Builder
		rb.WriteString("<tr>")
		for _, cell := range rowCells[rIdx] {
			tag := "td"
			if (headerRow && rIdx == 0) || cell.tagName == "lark-th" {
				tag = "th"
			}
			cellAttrs := formatLarkTableCellAttrs(parseDialectAttrs(cell.attrText))
			cellLineNo := baseLine + strings.Count(innerRaw[:row.innerStart+cell.innerStart], "\n")
			cellLines := convertDialectLines(strings.Split(cell.inner, "\n"), cellLineNo, conv, issues)
			rb.WriteString("<" + tag + cellAttrs + ">")
			rb.WriteString(formatLarkTableCellHTML(cellLines))
			rb.WriteString("</" + tag + ">")
		}
		rb.WriteString("</tr>")
		renderedRows = append(renderedRows, rb.String())
	}

	var b strings.Builder
	b.WriteString("<table>")
	if len(colWidths) > 0 {
		b.WriteString("\n<colgroup>")
		for _, w := range colWidths {
			fmt.Fprintf(&b, `<col width="%d"/>`, w)
		}
		b.WriteString("</colgroup>")
	}
	if headerRow {
		b.WriteString("\n<thead>")
		b.WriteString(renderedRows[0])
		b.WriteString("</thead>")
		if len(renderedRows) > 1 {
			b.WriteString("\n<tbody>")
			for _, r := range renderedRows[1:] {
				b.WriteByte('\n')
				b.WriteString(r)
			}
			b.WriteString("\n</tbody>")
		}
	} else {
		b.WriteString("\n<tbody>")
		for _, r := range renderedRows {
			b.WriteByte('\n')
			b.WriteString(r)
		}
		b.WriteString("\n</tbody>")
	}
	b.WriteString("\n</table>")
	conv.add("lark-table")
	return b.String(), true
}

func parseLarkTableColumnWidths(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	widths := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n <= 0 {
			return nil
		}
		widths = append(widths, n)
	}
	return widths
}

func formatLarkTableCellAttrs(attrs map[string]string) string {
	var b strings.Builder
	for _, k := range []string{"colspan", "rowspan"} {
		if n, err := strconv.Atoi(strings.TrimSpace(attrs[k])); err == nil && n > 1 {
			fmt.Fprintf(&b, ` %s="%d"`, k, n)
		}
	}
	bgRaw := attrs["background-color"]
	if bgRaw == "" {
		bgRaw = attrs["bg-color"]
	}
	if bgRaw != "" {
		if c, ok := normalizeDocsAIBgColor(bgRaw); ok {
			fmt.Fprintf(&b, ` background-color="%s"`, c)
		}
	}
	switch strings.ToLower(strings.TrimSpace(attrs["vertical-align"])) {
	case "top", "middle", "bottom":
		fmt.Fprintf(&b, ` vertical-align="%s"`, strings.ToLower(strings.TrimSpace(attrs["vertical-align"])))
	}
	return b.String()
}

// formatLarkTableCellHTML 把单元格内各行压缩为无空行的 DocxXML 块，空行分段，段内单换行转 `<br/>`。
func formatLarkTableCellHTML(lines []string) string {
	var blocks []string
	var curPara []string
	flushPara := func() {
		if len(curPara) == 0 {
			return
		}
		blocks = append(blocks, "<p>"+strings.Join(curPara, "<br/>")+"</p>")
		curPara = nil
	}

	// 容器标签（如内部 callout/grid/table）保持整体，不拆段也不套 <p>
	var containerTag string
	var containerBuf []string
	containerDepth := 0

	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if containerTag != "" {
			if t != "" {
				containerBuf = append(containerBuf, t)
			}
			lower := strings.ToLower(t)
			if strings.HasPrefix(lower, "<"+containerTag) && !strings.HasSuffix(lower, "/>") && !strings.Contains(lower, "</"+containerTag+">") {
				containerDepth++
			}
			if strings.Contains(lower, "</"+containerTag+">") {
				containerDepth--
				if containerDepth <= 0 {
					blocks = append(blocks, strings.Join(containerBuf, ""))
					containerTag = ""
					containerBuf = nil
					containerDepth = 0
				}
			}
			continue
		}

		if t == "" {
			flushPara()
			continue
		}
		lower := strings.ToLower(t)
		matchedContainer := ""
		for _, ct := range []string{"p", "ul", "ol", "callout", "grid", "table"} {
			if strings.HasPrefix(lower, "<"+ct) && (len(lower) == len(ct)+1 || lower[len(ct)+1] == '>' || lower[len(ct)+1] == ' ') {
				matchedContainer = ct
				break
			}
		}
		if matchedContainer != "" {
			flushPara()
			if strings.Contains(lower, "</"+matchedContainer+">") || strings.HasSuffix(lower, "/>") {
				blocks = append(blocks, t)
			} else {
				containerTag = matchedContainer
				containerBuf = []string{t}
				containerDepth = 1
			}
			continue
		}
		curPara = append(curPara, t)
	}
	flushPara()
	if len(containerBuf) > 0 {
		blocks = append(blocks, strings.Join(containerBuf, ""))
	}
	if len(blocks) == 0 {
		return "<p></p>"
	}
	return strings.Join(blocks, "")
}
