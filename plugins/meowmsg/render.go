package main

import (
	"html"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 以下预算常量与 MeoW 2.13.0（notice.py）保持一致：
// 消息包按 UTF-16 代码单元估算，计入 JSON 转义与重复出现的正文；服务端 413 仍是最终判断。
const (
	packageUnits     = 4096
	envelopeReserve  = 384
	compactUnits     = 560
	summarySuffix    = "\n（此通知为摘要）"
	viewportEstimate = 360.0 // 高度估算假设的视口宽度（CSS px）
	lineHeightFactor = 1.55
)

// CardAction 是卡片底部的外链按钮（MeoW 仅支持 URL 按钮，不支持回调按钮）。
type CardAction struct {
	Text string
	URL  string
}

// RenderInput 是一次通知渲染的输入，可由宿主通知、业务事件、手动发送或测试构造。
type RenderInput struct {
	Title       string
	Text        string
	RichMessage string
	RichFormat  string // html | markdown（空按 markdown）
	Image       string // 仅接受 HTTPS
	Link        string
	Category    string
	Actions     []CardAction
	RenderMode  string // 可选覆盖：auto | rich | html | text
	LayoutMode  string // 可选覆盖：auto | portrait | landscape
}

// Card 是完成排版后的通知，可按档位生成 MeoW 推送载荷。
type Card struct {
	Title      string
	Text       string // 纯文本回退内容（锁屏、纯文本模式、摘要降级）
	HTML       string // 完整 HTML 卡片；纯文本模式为空
	HTMLHeight int
	URL        string
	Category   string
	IconURL    string
	Layout     string // portrait | landscape | rich | html | text
	MiniHTML   string // 极简保图 HTML（短摘要 + 同一主图）
	MiniHeight int
	MiniLayout string
	Preview    string

	// noImage 是 full 收到 413 时的「先去图、保留完整模板重发」候选（上游 _deliver 的 plain 分支）。
	// 仅当原卡片有 mini_html 且去图后仍能生成更短的 HTML 正文时才非 nil。
	noImage *Card
	// templateHTML 对应上游 build_notice 中去图后 use_html 仍为真的条件：
	// mode == html，或存在富文本/字段模板、URL 按钮。
	templateHTML bool
}

// ModeLabel 返回历史记录中展示的版式名称。
func (c *Card) ModeLabel() string {
	switch c.Layout {
	case "portrait":
		return "左图右文"
	case "landscape":
		return "上图下文"
	case "rich":
		return "通知富文本"
	case "html":
		return "富文本卡片"
	default:
		return "纯文本"
	}
}

// PlainText 返回纯文本回退内容。
func (c *Card) PlainText() string {
	if t := strings.TrimSpace(c.Text); t != "" {
		return t
	}
	return c.Title
}

// tierModeLabel 返回某一档位最终使用的版式名称与高度（用于历史统计）。
func tierModeLabel(card *Card, tier string) (string, int) {
	switch tier {
	case "mini_html":
		label := "极简保图 · 上图下文"
		if card.MiniLayout == "portrait" {
			label = "极简保图 · 左图右文"
		}
		return label, card.MiniHeight
	case "summary", "compact":
		return "摘要纯文本", 0
	default:
		if card.Layout == "text" {
			return "纯文本", 0
		}
		return card.ModeLabel(), card.HTMLHeight
	}
}

func cleanText(v string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\r", "\n"))
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clipRunes 按 Unicode 字符数截断并追加省略号。
func clipRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return strings.TrimRight(string(runes[:limit]), " ") + "…"
}

// normalizePicture 仅接受 HTTPS 图片地址。
func normalizePicture(raw string) string {
	u, ok := safeURL(strings.TrimSpace(raw), true)
	if !ok {
		return ""
	}
	return u
}

func normalizeActions(in []CardAction) []CardAction {
	out := make([]CardAction, 0, len(in))
	for _, a := range in {
		u, ok := safeURL(a.URL, false)
		if !ok {
			continue
		}
		label := clipRunes(cleanText(a.Text), 16)
		if label == "" {
			label = "打开链接"
		}
		out = append(out, CardAction{Text: label, URL: u})
		if len(out) >= 6 {
			break
		}
	}
	return out
}

// renderPlainTextHTML 把纯文本按 pre-wrap 段落嵌入 HTML 卡片。
func renderPlainTextHTML(text string) string {
	t := cleanText(text)
	if t == "" {
		return ""
	}
	return `<div class="s">` + html.EscapeString(t) + `</div>`
}

// buildCard 根据输入与配置决定排版模式、生成完整 HTML 卡片与极简保图卡片。
// 纯文本模式不生成 HTML；返回的 Card 始终非 nil。
func buildCard(cfg Config, in RenderInput) *Card {
	card := buildCardWithImages(cfg, in, true)
	if card.HTML != "" && card.MiniHTML != "" {
		plain := buildCardWithImages(cfg, in, false)
		if plain != nil && plain.templateHTML && plain.HTML != "" && len(plain.HTML) < len(card.HTML) {
			card.noImage = plain
		}
	}
	return card
}

func buildCardWithImages(cfg Config, in RenderInput, withImages bool) *Card {
	title := cleanText(in.Title)
	if title == "" {
		title = "MoviePilot"
	}
	title = clipRunes(title, 120)
	// 统一按宿主 v1.0.17 分类归一化：手动发送的 "下载"/"Agent"/"cloudguangya" 等别名
	// 先落到规范分类，再按 10 字上限清洗；"其它" 归入「系统」，未识别的自定义分类保持原样。
	category := normalizeCategory(in.Category)
	if category == "" {
		category = "系统"
	}
	category = cleanCategory(category)
	if category == "" {
		category = "系统"
	}
	text := cleanText(in.Text)
	link, _ := safeURL(in.Link, false)
	picture := ""
	if withImages {
		picture = normalizePicture(in.Image)
	}
	actions := normalizeActions(in.Actions)

	mode := cfg.RenderMode
	if !isRenderMode(mode) {
		mode = "auto"
	}
	if isRenderMode(in.RenderMode) {
		mode = in.RenderMode
	}
	layoutMode := cfg.LayoutMode
	if !isLayoutMode(layoutMode) {
		layoutMode = "auto"
	}
	if isLayoutMode(in.LayoutMode) {
		layoutMode = in.LayoutMode
	}

	icon := strings.TrimSpace(cfg.IconURL)
	if _, ok := safeURL(icon, false); !ok {
		icon = MPIcon
	}

	// ---- 富文本 ----
	markup := ""
	fromTemplate := false
	if src := strings.TrimSpace(in.RichMessage); src != "" {
		if strings.EqualFold(strings.TrimSpace(in.RichFormat), "html") {
			markup = strings.TrimSpace(sanitizeHTML(src))
		} else {
			markup = strings.TrimSpace(sanitizeHTML(markdownToHTML(src)))
		}
		if markup != "" {
			fromTemplate = true
		}
	}
	hasMarkup := markup != ""
	if !hasMarkup && (mode == "rich" || mode == "html") {
		if pairs, ok := splitFieldLines(text); ok {
			markup = renderFieldTable(pairs)
			hasMarkup = true
			fromTemplate = true
		}
	}

	plainCard := func() *Card {
		plain := text
		if plain == "" {
			plain = title
		}
		return &Card{Title: title, Text: plain, Layout: "text", URL: link, Category: category, IconURL: icon, Preview: collapseWhitespace(plain)}
	}

	if mode == "text" {
		return plainCard()
	}

	useHTML := false
	switch mode {
	case "rich", "html":
		useHTML = true
	default: // auto
		useHTML = hasMarkup || picture != "" || len(actions) > 0
	}
	if !useHTML {
		return plainCard()
	}

	if !hasMarkup {
		markup = renderPlainTextHTML(text)
		if markup == "" {
			markup = renderPlainTextHTML(title)
		}
	}

	// ---- 版式 ----
	layout := "html"
	if picture != "" {
		if layoutMode == "landscape" {
			layout = "landscape"
		} else {
			layout = "portrait"
		}
	} else if fromTemplate {
		layout = "rich"
	}

	previewSource := text
	if previewSource == "" {
		previewSource = htmlToPlain(markup)
	}
	if previewSource == "" {
		previewSource = title
	}

	height := cfg.HTMLHeight
	if height <= 0 {
		height = estimateCardHeight(cfg, layout, markup, actions)
	}

	card := &Card{
		Title:        title,
		Text:         previewSource,
		HTML:         renderCardDocument(cfg, layout, picture, markup, actions, previewSource, false),
		HTMLHeight:   height,
		URL:          link,
		Category:     category,
		IconURL:      icon,
		Layout:       layout,
		Preview:      collapseWhitespace(previewSource),
		templateHTML: mode == "html" || fromTemplate || len(actions) > 0,
	}

	// ---- 极简保图档位（413 时的第一降级档）：保留同一主图与 90 单元摘要 ----
	miniText := clipUnits(collapseWhitespace(previewSource), 90)
	if miniText == "" {
		miniText = clipUnits(title, 90)
	}
	miniMarkup := `<div class="s">` + html.EscapeString(miniText) + `</div>`
	if layout == "portrait" || layout == "landscape" {
		card.MiniLayout = layout
		card.MiniHeight = estimateCardHeight(cfg, layout, miniMarkup, nil)
		card.MiniHTML = renderCardDocument(cfg, layout, picture, miniMarkup, nil, miniText, true)
	}
	// 其余情况（无图富文本卡片）不生成 mini_html：降级直接进入纯文本摘要档。
	return card
}

func lockScreenPreview(text string, hasPicture bool) string {
	// 卡片正文前不再嵌入额外锁屏摘要小字，避免手机上出现标题下方的重复小字行。
	_ = text
	_ = hasPicture
	return ""
}

// renderCardDocument 生成一档完整的 HTML 消息文档（锁屏摘要 + 卡片样式 + 内容）。
func renderCardDocument(cfg Config, layout, picture, bodyHTML string, actions []CardAction, previewText string, compact bool) string {
	hasPicture := picture != "" && (layout == "portrait" || layout == "landscape")
	preview := lockScreenPreview(previewText, hasPicture)

	var content strings.Builder
	switch {
	case hasPicture && layout == "portrait":
		content.WriteString(`<div class="r"><img class="p" src="` + escapeAttr(picture) + `" alt=""><div class="t">` + bodyHTML + `</div></div>`)
	case hasPicture && layout == "landscape":
		content.WriteString(`<img class="p" src="` + escapeAttr(picture) + `" alt="">` + bodyHTML)
	default:
		content.WriteString(bodyHTML)
	}
	if !compact && len(actions) > 0 {
		content.WriteString(`<div class="g">`)
		for _, a := range actions {
			content.WriteString(`<a class="k" href="` + escapeAttr(a.URL) + `">` + escapeHTML(a.Text) + `</a>`)
		}
		content.WriteString(`</div>`)
	}
	return preview + `<meta name="viewport" content="width=device-width,initial-scale=1"><base target="_blank"><style>` + cardCSS(cfg, layout, hasPicture, bodyHTML, actions, compact) + `</style><div class="c"><div class="cw">` + content.String() + `</div></div>`
}

// cardCSS 只下发本条消息实际用到的规则（与 MeoW 2.13.0 相同的「按需精简 CSS」思路），
// 避免样式挤占 MeoW 单条消息 4096 UTF-16 单元的消息包预算。
func cardCSS(cfg Config, layout string, hasPicture bool, markup string, actions []CardAction, compact bool) string {
	// 按配置校准宽度计算字号：在 card_width 校准视口下，正文应为 body_font_size px。
	contentW := strconv.Itoa(cfg.RichWidth) + "%"
	// 对齐上游 2.13.0：富文本直接按视口百分比排布，根字号固定 1vw，
	// 字号 = body_font_size / card_width * 100 * rich_width / 100。
	fontVW := float64(cfg.BodyFontSize) * 100.0 / float64(cfg.CardWidth) * float64(cfg.RichWidth) / 100.0
	var b strings.Builder
	b.WriteString("html{font-size:1vw;overflow-x:hidden}")
	b.WriteString("body{margin:0;font-size:0;line-height:0;color:transparent}")
	b.WriteString(".c{width:" + contentW + ";max-width:100%;margin:0 auto;font:" + fmtFloat(fontVW) + "vw/" + fmtFloat(lineHeightFactor) + " -apple-system,'PingFang SC','Microsoft YaHei',sans-serif;color:#222;overflow-wrap:anywhere;word-break:break-word;-webkit-text-size-adjust:100%;font-size-adjust:none;padding:" + fmtFloat(fontVW) + "vw 0}")
	b.WriteString(".cw{width:100%;margin:0 auto}")
	b.WriteString(".s{white-space:" + map[bool]string{true: "normal", false: "pre-wrap"}[compact] + "}")
	if hasPicture {
		if layout == "portrait" {
			b.WriteString(".r{display:flex;align-items:flex-start;gap:.75em}.r .p{width:7.9em;aspect-ratio:2/3;object-fit:cover;height:auto;border-radius:.5em;flex:none}.r .t{flex:1;min-width:0}")
		} else if layout == "landscape" {
			b.WriteString(".p{display:block;width:100%;max-height:15em;object-fit:cover;border-radius:.5em;margin:0 0 .6em}")
		}
	}
	hasTable := strings.Contains(markup, "<table")
	hasCode := strings.Contains(markup, "<code") || strings.Contains(markup, "<pre")
	hasQuote := strings.Contains(markup, "<blockquote")
	hasDetails := strings.Contains(markup, "<details")
	hasAnchor := strings.Contains(markup, "<a ")
	if hasTable {
		b.WriteString("table{font:inherit;color:inherit;width:100%;table-layout:fixed;border-collapse:collapse}td,th{border:1px solid #8494ad70;text-align:left;padding:.22em .45em;vertical-align:top}th{background:#7496c424;font-weight:500}tr:nth-child(even){background:#8494ad12}th{width:34%}td{line-height:1.45}")
	}
	if containsAny(markup, "<p", "<ul", "<ol", "<pre", "<h1", "<h2", "<h3", "<h4", "<details", "<li") {
		b.WriteString("p,ul,ol,pre,h1,h2,h3,h4,details{margin:.3em 0}ul,ol{padding-left:1.3em}h1,h2,h3,h4{font-size:1.05em}")
	}
	if hasCode {
		b.WriteString("code,pre{font-family:ui-monospace,Menlo,Consolas,monospace;background:#f2f3f5;border-radius:.25em}code{padding:.05em .3em;font-size:.92em}pre{padding:.5em;white-space:pre-wrap;word-break:break-all}")
	}
	if hasQuote {
		b.WriteString("blockquote{padding-left:.6em;border-left:.2em solid #d0d7de;color:#555}")
	}
	if hasAnchor || hasDetails {
		b.WriteString("a,summary{color:#3b6fd8;text-decoration:none}")
	}
	if hasDetails && !compact {
		b.WriteString("summary{cursor:pointer}")
	}
	if len(actions) > 0 && !compact {
		b.WriteString(".g{display:flex;flex-wrap:wrap;gap:.4em;margin-top:.6em}.k{display:inline-block;padding:.25em .7em;border-radius:.4em;background:#f2effd;color:#6c47ff;text-decoration:none;font-weight:500}")
	}
	dark := ".c{color:#e6e6e6}"
	if hasTable {
		dark += "th{background:#1f2328}th,td{border-color:#3d444d}"
	}
	if hasCode {
		dark += "code,pre{background:#161b22}"
	}
	if hasQuote {
		dark += "blockquote{border-color:#3d444d;color:#a0a8b0}"
	}
	if len(actions) > 0 && !compact {
		dark += ".k{background:#32285a;color:#d6ccff}"
	}
	if hasAnchor || hasDetails {
		dark += "a,summary{color:#8ab4f8}"
	}
	b.WriteString("@media(prefers-color-scheme:dark){" + dark + "}")
	return b.String()
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func fmtFloat(v float64) string {
	s := strconv.FormatFloat(v, 'f', 3, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" {
		return "0"
	}
	return s
}

// ---- 高度估算（近似值，见 README「与 MeoW 2.13.0 的差异」）----

func emPX(cfg Config) float64 {
	return viewportEstimate * float64(cfg.BodyFontSize) / float64(cfg.CardWidth)
}

func textWidthEm(line string) float64 {
	w := 0.0
	for _, r := range line {
		switch {
		case r >= 0x2E80: // CJK、全角符号、emoji
			w += 1.0
		case r >= 'A' && r <= 'Z':
			w += 0.65
		default:
			w += 0.55
		}
	}
	return w
}

func estimateCardHeight(cfg Config, layout, markup string, actions []CardAction) int {
	// 以与上游 2.13.0 相同的方式按"校准宽度（rem 单位）"估算，再缩放为固定像素高度。
	// 之前直接混用了 em/viewportEstimate，导致 portrait 的 posterH 被放大成数百 px，
	// 手机上出现大片底部空白。
	rem := float64(cfg.BodyFontSize) * 100.0 / float64(cfg.CardWidth)
	cw := float64(cfg.CardWidth)
	lineH := rem * lineHeightFactor
	contentW := float64(cfg.RichWidth) // width units: 100 = card width

	// text height, in rem
	textLines := 0.0
	for _, line := range strings.Split(htmlToPlain(markup), "\n") {
		textLines += math.Ceil(textWidthEm(line) / math.Max(1, contentW/rem))
		if textLines < 1 {
			textLines = 1
		}
	}
	textH := textLines * lineH
	if strings.Contains(markup, "<table") {
		rows := strings.Count(markup, "<tr")
		textH += float64(rows) * lineH
	}
	if strings.Contains(markup, "<details") {
		textH += 1.45 * rem
	}
	var bodyH, posterH float64
	switch layout {
	case "portrait":
		posterH = 30.0
		gap := 3.0
		sideW := 100.0 - 30.0*(2.0/3.0) - gap
		cols := math.Max(1, sideW/rem)
		textLines = 0
		for _, line := range strings.Split(htmlToPlain(markup), "\n") {
			textLines += math.Ceil(textWidthEm(line) / cols)
			if textLines < 1 {
				textLines = 1
			}
		}
		textH = textLines * lineH
		posterH = math.Min(posterH, math.Max(16.0, textH))
		bodyH = math.Max(posterH, textH)
	case "landscape":
		posterH = 55.0
		bodyH = posterH + 2.4 + textH
	default:
		bodyH = textH
	}
	total := 2.0 + bodyH
	if len(actions) > 0 {
		rows := int(math.Ceil(float64(len(actions)) / 2.0))
		if rows < 1 {
			rows = 1
		}
		total += 2.4 + float64(rows)*(4.4*lineHeightFactor+2.8)
	}
	if layout == "portrait" && posterH > 0 {
		total = math.Max(total, posterH+2.0)
	}
	// width/height are calibrated to card_width; rich_width scales the visible content.
	px := (total + rem*.8) * float64(cfg.RichWidth) / 100.0 * cw / 100.0
	if px < 48 {
		px = 48
	}
	if px > 1200 {
		px = 1200
	}
	return int(math.Ceil(px))
}

// ---- HTML → 纯文本 ----

var (
	reHTMLTHTD  = regexp.MustCompile(`(?i)</th>\s*<td[^>]*>`)
	reHTMLTDEnd = regexp.MustCompile(`(?i)</t[dh]>`)
	reHTMLBreak = regexp.MustCompile(`(?i)<br\s*/?>|</(?:p|div|li|tr|h1|h2|h3|h4|blockquote|pre|table|ul|ol|details|summary)>`)
	reHTMLAny   = regexp.MustCompile(`<[^>]*>`)
)

// htmlToPlain 将 HTML 卡片正文还原为可读纯文本（用于锁屏摘要、纯文本模式与摘要降级）。
func htmlToPlain(h string) string {
	s := reHTMLTHTD.ReplaceAllString(h, "：")
	s = reHTMLTDEnd.ReplaceAllString(s, "")
	s = reHTMLBreak.ReplaceAllString(s, "\n")
	s = reHTMLAny.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\u00a0", " ")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(collapseWhitespace(ln))
		if ln != "" {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// ---- 消息包大小（UTF-16 代码单元）与预算 ----

func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// jsonUnits 估算字符串经 JSON 编码后在 UTF-16 包内的长度（不含外侧引号），与 MeoW 2.13.0 的 _json_units 一致。
func jsonUnits(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n += 2
		default:
			switch {
			case r < 0x20:
				n += 6
			case r > 0xFFFF:
				n += 2
			default:
				n++
			}
		}
	}
	return n
}

// clipUnits 按 UTF-16 代码单元裁剪并追加省略号，不截断代理对。
func clipUnits(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf16Units(text) <= limit {
		return text
	}
	var b strings.Builder
	n := 0
	for _, r := range text {
		u := 1
		if r > 0xFFFF {
			u = 2
		}
		if n+u > limit-1 {
			break
		}
		b.WriteRune(r)
		n += u
	}
	return strings.TrimRight(b.String(), " ") + "…"
}

// clipByRunes 取前 n 个 Unicode 字符（对应 Python 切片语义）。
func clipByRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// fitText 按 JSON 包长度二分裁剪文本并追加省略号。
func fitText(text string, limit int, size func(string) int) string {
	if limit <= 0 {
		return "…"
	}
	if utf8.RuneCountInString(text) <= limit && size(text) <= limit {
		return text
	}
	runes := []rune(text)
	lo, hi := 0, len(runes)
	if hi > limit {
		hi = limit
	}
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := strings.TrimRight(string(runes[:mid]), " ") + "…"
		if size(cand) <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return strings.TrimRight(string(runes[:lo]), " ") + "…"
}

// bodyBudget 估算正文可用的 UTF-16 单元数（正文、标题各出现两份）。
func bodyBudget(title, url, icon, category string) int {
	extra := jsonUnits(url) + jsonUnits(icon) + jsonUnits(category)
	if title == "" {
		title = "MoviePilot"
	}
	return (packageUnits-envelopeReserve-extra)/2 - jsonUnits(title)
}

// meowPayload 是 MeoW 推送接口的 JSON 请求体。
type meowPayload struct {
	Title    string `json:"title"`
	Msg      string `json:"msg"`
	ImgURL   string `json:"imgUrl"`
	Category string `json:"category,omitempty"`
	URL      string `json:"url,omitempty"`
	TaskID   string `json:"taskId,omitempty"`
}

func (c *Card) titleFor(tier string) string {
	t := c.Title
	if t == "" {
		t = "MoviePilot"
	}
	if tier == "" || tier == "full" {
		return t
	}
	// 上游 Notice.title_for 使用 _fit_text(title, 72)，按 JSON 转义后的长度裁剪。
	return fitText(t, 72, jsonUnits)
}

// Payload 返回指定档位的请求体与查询参数（msgType/htmlHeight 仅用于 HTML 档位）。
func (c *Card) Payload(tier string) (meowPayload, map[string]string) {
	title := c.titleFor(tier)
	url := c.URL
	icon := c.IconURL
	if icon == "" {
		icon = MPIcon
	}
	category := cleanCategory(c.Category)

	shortLinks := tier == "mini_html" || tier == "compact"
	if tier == "summary" {
		if bodyBudget(title, url, icon, category)-jsonUnits(summarySuffix) < compactUnits {
			shortLinks = true
		}
	}
	if shortLinks {
		// 精简档位不截断链接（会破坏签名或跳转目标），过长时整条省略。
		if jsonUnits(url) > 350 {
			url = ""
		}
		if jsonUnits(icon) > 350 {
			icon = MPIcon
		}
	}

	body := ""
	params := map[string]string{}
	switch {
	case tier == "mini_html" && c.MiniHTML != "":
		body = c.MiniHTML
		params["msgType"] = "html"
		params["htmlHeight"] = strconv.Itoa(c.MiniHeight)
	case tier == "summary" || tier == "compact":
		limit := compactUnits
		if tier == "summary" {
			limit = bodyBudget(title, url, icon, category) - jsonUnits(summarySuffix)
		}
		src := c.Text
		if strings.TrimSpace(src) == "" {
			src = title
		}
		body = fitText(src, limit, jsonUnits) + summarySuffix
	default:
		if c.HTML != "" {
			body = c.HTML
			params["msgType"] = "html"
			params["htmlHeight"] = strconv.Itoa(c.HTMLHeight)
		} else {
			body = c.Text
			if body == "" {
				body = title
			}
		}
	}

	p := meowPayload{Title: title, Msg: body, ImgURL: icon}
	if category != "" {
		p.Category = category
	}
	if url != "" {
		p.URL = url
	}
	return p, params
}

// DeliveryTiers 返回预计可发送的档位顺序：full → mini_html → (summary) → compact。
// 预计超限的档位会被跳过；summary 仅在任何图文档位都未进入尝试时才会出现。
func (c *Card) DeliveryTiers() []string {
	out := make([]string, 0, 4)
	attempted := false
	fits := func(tier string) bool {
		p, _ := c.Payload(tier)
		b := bodyBudget(p.Title, p.URL, p.ImgURL, p.Category)
		return utf8.RuneCountInString(p.Msg) <= b && jsonUnits(p.Msg) <= b
	}
	if c.HTML != "" || c.Layout == "text" {
		if fits("full") {
			out = append(out, "full")
			attempted = true
		}
	}
	if c.MiniHTML != "" {
		if fits("mini_html") {
			out = append(out, "mini_html")
			attempted = true
		}
	}
	if !attempted {
		if jsonUnits(clipByRunes(c.Text, compactUnits+1)) > compactUnits {
			out = append(out, "summary")
		}
	}
	out = append(out, "compact")
	return out
}
