package main

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

var (
	reMDImage            = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)\)`)
	reMDLink             = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	reMDBoldStar         = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	reMDBoldUnderscore   = regexp.MustCompile(`__([^_]+)__`)
	reMDStrike           = regexp.MustCompile(`~~([^~]+)~~`)
	reMDItalicStar       = regexp.MustCompile(`\*([^*\s][^*]*)\*`)
	reMDItalicUnderscore = regexp.MustCompile(`_([^_\s][^_]*)_`)
	reMDAutolink         = regexp.MustCompile(`(^|[^"'=>(A-Za-z0-9_/])(https?://[^\s<>"')]+)`)
	reMDOrderedList      = regexp.MustCompile(`^(\d{1,3})\.\s+(.*)$`)
)

// markdownToHTML 将业务消息常用的 Markdown 子集转换为 HTML。
// 原始 Markdown 中的 HTML 标签一律按文本转义（与 MeoW "业务消息兼容 Markdown" 的安全语义一致），
// 生成结果还会再经过 sanitizeHTML 白名单清洗。
func markdownToHTML(md string) string {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	md = strings.ReplaceAll(md, "\r", "\n")
	lines := strings.Split(md, "\n")

	var out strings.Builder
	var para []string
	var quote []string
	var code []string
	listType := ""
	inCode := false

	inlineJoin := func(parts []string) string {
		rendered := make([]string, 0, len(parts))
		for _, p := range parts {
			rendered = append(rendered, renderInline(p))
		}
		return strings.Join(rendered, "<br>")
	}
	flushPara := func() {
		if len(para) == 0 {
			return
		}
		out.WriteString("<p>" + inlineJoin(para) + "</p>")
		para = para[:0]
	}
	flushQuote := func() {
		if len(quote) == 0 {
			return
		}
		out.WriteString("<blockquote>" + inlineJoin(quote) + "</blockquote>")
		quote = quote[:0]
	}
	closeList := func() {
		if listType != "" {
			out.WriteString("</" + listType + ">")
			listType = ""
		}
	}
	flushAll := func() {
		flushPara()
		flushQuote()
		closeList()
	}

	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if inCode {
			if strings.HasPrefix(trimmed, "```") {
				inCode = false
				out.WriteString("<pre><code>" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>")
				code = code[:0]
			} else {
				code = append(code, raw)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			flushAll()
			inCode = true
			continue
		}
		if trimmed == "" {
			flushAll()
			continue
		}
		if lvl, text, ok := parseMDHeading(trimmed); ok {
			flushAll()
			fmt.Fprintf(&out, "<h%d>%s</h%d>", lvl, renderInline(text), lvl)
			continue
		}
		if isMDHr(trimmed) {
			flushAll()
			out.WriteString("<hr>")
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			flushPara()
			closeList()
			q := strings.TrimPrefix(trimmed, ">")
			q = strings.TrimPrefix(q, " ")
			quote = append(quote, strings.TrimSpace(q))
			continue
		}
		if kind, text, ok := parseMDListMarker(trimmed); ok {
			flushPara()
			flushQuote()
			if listType != kind {
				closeList()
				out.WriteString("<" + kind + ">")
				listType = kind
			}
			out.WriteString("<li>" + renderInline(text) + "</li>")
			continue
		}
		flushQuote()
		closeList()
		para = append(para, trimmed)
	}
	if inCode && len(code) > 0 {
		out.WriteString("<pre><code>" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>")
	}
	flushAll()
	return out.String()
}

func parseMDHeading(trimmed string) (int, string, bool) {
	lvl := 0
	for lvl < len(trimmed) && trimmed[lvl] == '#' {
		lvl++
	}
	if lvl < 1 || lvl > 4 || lvl >= len(trimmed) || trimmed[lvl] != ' ' {
		return 0, "", false
	}
	text := strings.TrimSpace(trimmed[lvl+1:])
	if text == "" {
		return 0, "", false
	}
	return lvl, text, true
}

func isMDHr(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case ch:
			count++
		case ' ', '\t':
		default:
			return false
		}
	}
	return count >= 3
}

func parseMDListMarker(trimmed string) (string, string, bool) {
	for _, prefix := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(trimmed, prefix) {
			text := strings.TrimSpace(trimmed[len(prefix):])
			if text != "" {
				return "ul", text, true
			}
		}
	}
	if m := reMDOrderedList.FindStringSubmatch(trimmed); m != nil {
		if _, err := strconv.Atoi(m[1]); err == nil {
			return "ol", strings.TrimSpace(m[2]), true
		}
	}
	return "", "", false
}

// renderInline 渲染行内 Markdown 语法；反引号代码段先占位，避免其中的 * _ 等被继续解析。
func renderInline(s string) string {
	parts := strings.Split(s, "`")
	var b strings.Builder
	for idx, p := range parts {
		if idx%2 == 1 {
			if len(parts) > 1 && idx < len(parts)-1 {
				b.WriteString("<code>" + html.EscapeString(p) + "</code>")
			} else {
				b.WriteString(inlineText(p))
			}
			continue
		}
		b.WriteString(inlineText(p))
	}
	return b.String()
}

func inlineText(s string) string {
	if s == "" {
		return ""
	}
	esc := html.EscapeString(s)

	esc = reMDImage.ReplaceAllStringFunc(esc, func(m string) string {
		sub := reMDImage.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		return `<img src="` + sub[2] + `" alt="` + sub[1] + `">`
	})
	esc = reMDLink.ReplaceAllStringFunc(esc, func(m string) string {
		sub := reMDLink.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		return `<a href="` + sub[2] + `">` + sub[1] + `</a>`
	})
	esc = reMDBoldStar.ReplaceAllString(esc, "<strong>$1</strong>")
	esc = reMDBoldUnderscore.ReplaceAllString(esc, "<strong>$1</strong>")
	esc = reMDStrike.ReplaceAllString(esc, "<del>$1</del>")
	esc = reMDItalicStar.ReplaceAllString(esc, "<em>$1</em>")
	esc = reMDItalicUnderscore.ReplaceAllString(esc, "<em>$1</em>")
	esc = reMDAutolink.ReplaceAllString(esc, `$1<a href="$2">$2</a>`)
	return esc
}

// splitFieldLines 识别「每行都是 字段：值」的普通正文，用于「富文本优先」模式排成表格。
// 至少需要两行非空字段行；标签限 24 个字符且不能像 URL 协议头。
func splitFieldLines(text string) ([][2]string, bool) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var pairs [][2]string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		idx, sepLen := -1, 0
		for i, r := range line {
			if r == '：' || r == ':' {
				idx = i
				sepLen = len(string(r))
				break
			}
		}
		if idx <= 0 {
			return nil, false
		}
		label := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+sepLen:])
		if label == "" || value == "" || !isFieldLabel(label) {
			return nil, false
		}
		pairs = append(pairs, [2]string{label, value})
	}
	if len(pairs) < 2 {
		return nil, false
	}
	return pairs, true
}

func isFieldLabel(label string) bool {
	n := 0
	for _, r := range label {
		n++
		if n > 24 {
			return false
		}
		switch {
		case r >= 0x4e00 && r <= 0x9fff: // CJK
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ' ' || r == '_' || r == '-' || r == '(' || r == ')' || r == '（' || r == '）' || r == '/' || r == '#' || r == '·':
		default:
			return false
		}
	}
	lower := strings.ToLower(label)
	if lower == "http" || lower == "https" || lower == "ftp" || strings.Contains(label, "://") {
		return false
	}
	return n > 0
}

// renderFieldTable 把成对的字段渲染为两列表格（<tr><th>字段</th><td>值</td></tr>）。
func renderFieldTable(pairs [][2]string) string {
	var b strings.Builder
	b.WriteString("<table><tbody>")
	for _, p := range pairs {
		b.WriteString("<tr><th>" + escapeHTML(p[0]) + "</th><td>" + strings.ReplaceAll(escapeHTML(p[1]), "\n", "<br>") + "</td></tr>")
	}
	b.WriteString("</tbody></table>")
	return b.String()
}
