package main

import (
	"html"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRichHTMLBytes = 256 * 1024

// allowedHTMLTags 是富文本白名单标签（对齐 MeoW 2.13.0 README 声明的排版能力子集）。
var allowedHTMLTags = map[string]struct{}{
	"p": {}, "br": {}, "hr": {}, "div": {}, "span": {},
	"b": {}, "strong": {}, "i": {}, "em": {}, "u": {}, "s": {}, "del": {}, "ins": {}, "mark": {}, "small": {}, "sub": {}, "sup": {},
	"code": {}, "pre": {}, "blockquote": {},
	"ul": {}, "ol": {}, "li": {},
	"a": {}, "img": {},
	"h1": {}, "h2": {}, "h3": {}, "h4": {},
	"table": {}, "thead": {}, "tbody": {}, "tfoot": {}, "tr": {}, "th": {}, "td": {},
	"details": {}, "summary": {},
	"figure": {}, "figcaption": {}, "section": {},
}

// voidHTMLTags 是自闭合标签；不会进入关闭栈。
var voidHTMLTags = map[string]struct{}{"br": {}, "hr": {}, "img": {}}

// dropVoidTags 是危险的空元素标签，只丢弃标签本身。
var dropVoidTags = map[string]struct{}{
	"input": {}, "link": {}, "meta": {}, "base": {}, "embed": {}, "source": {}, "track": {}, "area": {}, "col": {}, "param": {}, "wbr": {}, "keygen": {},
}

// dropContentTags 是连同内容一起丢弃的危险容器标签。
var dropContentTags = map[string]struct{}{
	"script": {}, "style": {}, "iframe": {}, "object": {}, "template": {}, "noscript": {},
	"svg": {}, "math": {}, "textarea": {}, "title": {}, "head": {}, "select": {}, "option": {}, "optgroup": {},
	"canvas": {}, "audio": {}, "video": {}, "form": {}, "button": {}, "noframes": {}, "frameset": {}, "applet": {},
}

// escapeHTML 转义文本节点中的 HTML 特殊字符。
func escapeHTML(s string) string { return html.EscapeString(s) }

// escapeAttr 转义属性值（双引号包裹）。
func escapeAttr(s string) string { return html.EscapeString(s) }

// safeURL 校验并返回可安全放入 href/src 的 http(s) 地址。
// httpsOnly 为 true 时仅允许 https（用于图片）；拒绝 userinfo、空白、控制字符与反斜杠。
func safeURL(raw string, httpsOnly bool) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2048 {
		return "", false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", false
		}
	}
	if strings.ContainsRune(s, '\\') {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if httpsOnly && scheme != "https" {
		return "", false
	}
	return s, true
}

func isTagNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameChar(b byte, first bool) bool {
	if isTagNameStart(b) {
		return true
	}
	if first {
		return false
	}
	return (b >= '0' && b <= '9') || b == '-' || b == ':' || b == '_'
}

// sanitizeHTML 使用白名单方式清洗富文本：仅保留允许的标签与属性；
// 剥离脚本、事件属性、自定义样式/class 与非 http(s) 地址；未闭合标签自动补全关闭。
func sanitizeHTML(in string) string {
	if len(in) > maxRichHTMLBytes {
		in = trimValidUTF8(in[:maxRichHTMLBytes])
	}
	var out strings.Builder
	out.Grow(len(in) + 64)
	var stack []string
	i := 0
	for i < len(in) {
		lt := strings.IndexByte(in[i:], '<')
		if lt < 0 {
			out.WriteString(in[i:])
			break
		}
		if lt > 0 {
			out.WriteString(in[i : i+lt])
			i += lt
		}
		// in[i] == '<'
		if strings.HasPrefix(in[i:], "<!--") {
			end := strings.Index(in[i+4:], "-->")
			if end < 0 {
				i = len(in)
				break
			}
			i += 4 + end + 3
			continue
		}
		if strings.HasPrefix(in[i:], "<!") || strings.HasPrefix(in[i:], "<?") {
			end := strings.IndexByte(in[i:], '>')
			if end < 0 {
				i = len(in)
				break
			}
			i += end + 1
			continue
		}
		closing := false
		j := i + 1
		if j < len(in) && in[j] == '/' {
			closing = true
			j++
		}
		nameStart := j
		for j < len(in) && isTagNameChar(in[j], j == nameStart) {
			j++
		}
		if j == nameStart {
			out.WriteString("&lt;")
			i++
			continue
		}
		name := strings.ToLower(in[nameStart:j])
		// 查找标签结束的 '>'（跳过引号内的内容）
		k := j
		var quote byte
		for k < len(in) {
			c := in[k]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
			} else if c == '"' || c == '\'' {
				quote = c
			} else if c == '>' {
				break
			}
			k++
		}
		if k >= len(in) {
			out.WriteString("&lt;")
			i++
			continue
		}
		tagRaw := in[j:k]
		selfClosing := strings.HasSuffix(strings.TrimRight(tagRaw, " \t\r\n"), "/")
		i = k + 1

		if closing {
			if _, drop := dropContentTags[name]; drop {
				continue
			}
			if _, ok := allowedHTMLTags[name]; !ok {
				continue
			}
			idx := -1
			for s := len(stack) - 1; s >= 0; s-- {
				if stack[s] == name {
					idx = s
					break
				}
			}
			if idx < 0 {
				continue
			}
			for s := len(stack) - 1; s >= idx; s-- {
				out.WriteString("</" + stack[s] + ">")
			}
			stack = stack[:idx]
			continue
		}

		if _, drop := dropVoidTags[name]; drop {
			continue
		}
		if _, drop := dropContentTags[name]; drop {
			if !selfClosing {
				i = skipElementContent(in, i, name)
			}
			continue
		}
		if _, ok := allowedHTMLTags[name]; !ok {
			continue
		}

		attrs := sanitizeAttrs(name, tagRaw)
		out.WriteString("<" + name)
		for _, a := range attrs {
			out.WriteString(" " + a)
		}
		out.WriteString(">")
		if _, isVoid := voidHTMLTags[name]; isVoid || selfClosing {
			// 对非 void 的 XHTML 风格自闭合标签也输出闭合标签，避免生成未闭合结构。
			if selfClosing {
				out.WriteString("</" + name + ">")
			}
			continue
		}
		stack = append(stack, name)
	}
	for s := len(stack) - 1; s >= 0; s-- {
		out.WriteString("</" + stack[s] + ">")
	}
	return out.String()
}

// asciiLower 仅转换 ASCII 字母，保持字符串字节布局不变，避免 strings.ToLower
// 对非 ASCII/Unicode 字符改变长度后导致切片下标与原串错位。
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// skipElementContent 跳过危险容器标签（含嵌套同名标签）的全部内容，返回结束标签之后的位置。
func skipElementContent(in string, from int, name string) int {
	// 使用等长 ASCII 小写副本进行标签探测，保证 lower 的下标可安全切回原串。
	lower := asciiLower(in)
	openNeedle := "<" + name
	closeNeedle := "</" + name
	depth := 1
	pos := from
	for pos < len(lower) {
		nextOpen := strings.Index(lower[pos:], openNeedle)
		nextClose := strings.Index(lower[pos:], closeNeedle)
		if nextClose < 0 {
			return len(in)
		}
		if nextOpen >= 0 && nextOpen < nextClose {
			after := pos + nextOpen + len(openNeedle)
			if after < len(lower) && isTagBoundary(lower[after]) {
				// 仅统计非自闭合标签
				gt := strings.IndexByte(in[after:], '>')
				if gt >= 0 {
					tagEnd := after + gt
					if !strings.HasSuffix(strings.TrimRight(in[after:tagEnd], " \t\r\n"), "/") {
						depth++
					}
					pos = tagEnd + 1
					continue
				}
			}
			pos = after
			continue
		}
		after := pos + nextClose + len(closeNeedle)
		boundary := after >= len(lower) || isTagBoundary(lower[after])
		gt := strings.IndexByte(in[after:], '>')
		if !boundary || gt < 0 {
			pos = after
			continue
		}
		pos = after + gt + 1
		depth--
		if depth == 0 {
			return pos
		}
	}
	return len(in)
}

func isTagBoundary(b byte) bool {
	return b == '>' || b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '/'
}

// parseTagAttrs 解析标签内的属性键值（支持单/双引号与无引号值），返回已做实体解码的值。
func parseTagAttrs(raw string) [][2]string {
	var out [][2]string
	i := 0
	n := len(raw)
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r' || raw[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && raw[i] != '=' && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' && raw[i] != '/' {
			i++
		}
		name := strings.ToLower(raw[start:i])
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		val := ""
		if i < n && raw[i] == '=' {
			i++
			for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
				i++
			}
			if i < n && (raw[i] == '"' || raw[i] == '\'') {
				q := raw[i]
				i++
				vs := i
				for i < n && raw[i] != q {
					i++
				}
				val = raw[vs:i]
				if i < n {
					i++
				}
			} else {
				vs := i
				for i < n && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' && raw[i] != '>' {
					i++
				}
				val = raw[vs:i]
			}
		}
		if name != "" {
			out = append(out, [2]string{name, html.UnescapeString(val)})
		}
	}
	return out
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// sanitizeAttrs 仅保留各标签允许的属性，并校验属性值安全性。
func sanitizeAttrs(tag, tagRaw string) []string {
	parsed := parseTagAttrs(tagRaw)
	if len(parsed) == 0 {
		return nil
	}
	var out []string
	for _, kv := range parsed {
		name, val := kv[0], kv[1]
		switch tag {
		case "a":
			switch name {
			case "href":
				if u, ok := safeURL(val, false); ok {
					out = append(out, `href="`+escapeAttr(u)+`"`)
				}
			case "title":
				if v := clipRunes(val, 200); strings.TrimSpace(v) != "" {
					out = append(out, `title="`+escapeAttr(v)+`"`)
				}
			}
		case "img":
			switch name {
			case "src":
				if u, ok := safeURL(val, true); ok {
					out = append(out, `src="`+escapeAttr(u)+`"`)
				}
			case "alt":
				out = append(out, `alt="`+escapeAttr(clipRunes(val, 200))+`"`)
			case "title":
				out = append(out, `title="`+escapeAttr(clipRunes(val, 200))+`"`)
			}
		case "th", "td":
			switch name {
			case "colspan", "rowspan":
				v := strings.TrimSpace(val)
				if isDigitsOnly(v) && len(v) <= 3 && v != "0" && v != "000" {
					out = append(out, name+`="`+v+`"`)
				}
			}
		case "details":
			if name == "open" {
				out = append(out, "open")
			}
		case "ol":
			if name == "start" {
				v := strings.TrimSpace(val)
				if isDigitsOnly(v) && len(v) <= 6 {
					out = append(out, `start="`+v+`"`)
				}
			}
		}
	}
	return out
}

// trimValidUTF8 截断到完整 UTF-8 字符边界。
func trimValidUTF8(s string) string {
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
