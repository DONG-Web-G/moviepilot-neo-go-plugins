package main

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestMessageUnits(t *testing.T) {
	if got := utf16Units("😀a"); got != 3 {
		t.Fatalf("utf16Units emoji = %d, want 3", got)
	}
	if got := jsonUnits("a"); got != 1 {
		t.Errorf("jsonUnits(a) = %d", got)
	}
	if got := jsonUnits(`a"b`); got != 4 {
		t.Errorf("jsonUnits(a\\\"b) = %d, want 4", got)
	}
	if got := jsonUnits("a\nb"); got != 4 {
		t.Errorf("jsonUnits(newline) = %d, want 4", got)
	}
	if got := jsonUnits("😀"); got != 2 {
		t.Errorf("jsonUnits(emoji) = %d, want 2", got)
	}
	if got := jsonUnits("\x01"); got != 6 {
		t.Errorf("jsonUnits(control) = %d, want 6", got)
	}
	if got := clipUnits("abcdef", 4); got != "abc…" {
		t.Errorf("clipUnits = %q", got)
	}
	if got := clipUnits("😀😀😀", 5); got != "😀😀…" {
		t.Errorf("clipUnits emoji = %q", got)
	}
	if got := clipUnits("short", 10); got != "short" {
		t.Errorf("clipUnits 未超限不应改写: %q", got)
	}
	if got := clipByRunes("汉字abc", 3); got != "汉字a" {
		t.Errorf("clipByRunes = %q", got)
	}
	long := strings.Repeat("字", 100)
	fitted := fitText(long, 20, jsonUnits)
	if jsonUnits(fitted) > 20 || !strings.HasSuffix(fitted, "…") || utf8.RuneCountInString(fitted) != 20 {
		t.Errorf("fitText 异常: units=%d runes=%d", jsonUnits(fitted), utf8.RuneCountInString(fitted))
	}
	wantBudget := (packageUnits-envelopeReserve-jsonUnits(MPIcon)-jsonUnits("插件"))/2 - jsonUnits("标题")
	if got := bodyBudget("标题", "", MPIcon, "插件"); got != wantBudget {
		t.Errorf("bodyBudget = %d, want %d", got, wantBudget)
	}
}

func TestHTMLToPlain(t *testing.T) {
	table := `<table><tr><th>类别</th><td>电视剧</td></tr><tr><th>体量</th><td>2.8 GB &amp; 1 个文件</td></tr></table>`
	want := "类别：电视剧\n体量：2.8 GB & 1 个文件"
	if got := htmlToPlain(table); got != want {
		t.Fatalf("htmlToPlain(table)\n got: %q\nwant: %q", got, want)
	}
	if got := htmlToPlain("<p><b>粗体</b> &lt;x&gt;</p><p>第二段</p>"); got != "粗体 <x>\n第二段" {
		t.Errorf("htmlToPlain = %q", got)
	}
}

func TestBuildCardModes(t *testing.T) {
	base := defaultConfig()

	t.Run("auto plain text stays native text", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "标题", Text: "一行普通文本"})
		if card.Layout != "text" || card.HTML != "" || card.MiniHTML != "" {
			t.Fatalf("期望纯文本卡片, 得到 layout=%q html=%d mini=%d", card.Layout, len(card.HTML), len(card.MiniHTML))
		}
		if card.Text != "一行普通文本" || card.Title != "标题" {
			t.Fatalf("文本字段不符: %+v", card)
		}
		if got, _ := tierModeLabel(card, "full"); got != "纯文本" {
			t.Errorf("版式标签 = %q", got)
		}
	})

	t.Run("auto rich html becomes rich card", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "纯文本回退", RichMessage: "<p><b>富文本</b></p><script>x</script>", RichFormat: "html"})
		if card.Layout != "rich" || !strings.Contains(card.HTML, "<p><b>富文本</b></p>") || strings.Contains(card.HTML, "script") {
			t.Fatalf("富文本卡片异常: layout=%q html=%s", card.Layout, card.HTML)
		}
		if card.HTMLHeight <= 0 {
			t.Errorf("应估算高度, got %d", card.HTMLHeight)
		}
		if card.MiniHTML != "" {
			t.Errorf("无图富文本卡片不生成极简保图档位")
		}
		if card.Text != "纯文本回退" {
			t.Errorf("纯文本回退应保留输入正文: %q", card.Text)
		}
	})

	t.Run("auto https image uses portrait layout", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/poster.jpg"})
		if card.Layout != "portrait" || !strings.Contains(card.HTML, "width:7.9em") || !strings.Contains(card.HTML, "width:89%") {
			t.Fatalf("主图排版异常: layout=%q", card.Layout)
		}
		if card.MiniHTML == "" || card.MiniLayout != "portrait" || card.MiniHeight <= 0 {
			t.Fatalf("期望生成极简保图档位: mini=%d layout=%q height=%d", len(card.MiniHTML), card.MiniLayout, card.MiniHeight)
		}
		if !strings.Contains(card.MiniHTML, "https://cdn.example.com/poster.jpg") {
			t.Errorf("极简保图档位应保留主图")
		}
	})

	t.Run("auto http image is dropped and falls back to text", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "说明", Image: "http://cdn.example.com/poster.jpg"})
		if card.Layout != "text" || card.HTML != "" {
			t.Fatalf("非 HTTPS 图片必须丢弃: layout=%q", card.Layout)
		}
	})

	t.Run("landscape override with image", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/still.jpg", LayoutMode: "landscape"})
		if card.Layout != "landscape" || !strings.Contains(card.HTML, `<img class="p" src="https://cdn.example.com/still.jpg"`) {
			t.Fatalf("landscape 排版异常: %q", card.Layout)
		}
		if card.MiniLayout != "landscape" {
			t.Errorf("mini 布局应跟随主布局: %q", card.MiniLayout)
		}
	})

	t.Run("rich mode converts field lines to table", func(t *testing.T) {
		cfg := base
		cfg.RenderMode = "rich"
		card := buildCard(cfg, RenderInput{Title: "入库", Text: "类别：电视剧 · 国漫\n体量：2.8 GB\n状态：已整理"})
		if card.Layout != "rich" || !strings.Contains(card.HTML, "<table>") || !strings.Contains(card.HTML, "<th>类别</th><td>电视剧 · 国漫</td>") {
			t.Fatalf("字段表格未生成: layout=%q html=%s", card.Layout, card.HTML)
		}
	})

	t.Run("auto mode does not convert field lines", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "入库", Text: "类别：电视剧\n体量：2.8 GB"})
		if card.Layout != "text" || strings.Contains(card.HTML, "<table>") {
			t.Fatalf("auto 模式不应自动转表格: layout=%q", card.Layout)
		}
	})

	t.Run("html mode forces card without image or rich", func(t *testing.T) {
		cfg := base
		cfg.RenderMode = "html"
		card := buildCard(cfg, RenderInput{Title: "T", Text: "纯文本 <b>不是标签</b>"})
		if card.Layout != "html" || !strings.Contains(card.HTML, "&lt;b&gt;不是标签&lt;/b&gt;") {
			t.Fatalf("强制卡片异常: layout=%q html=%s", card.Layout, card.HTML)
		}
	})

	t.Run("text mode ignores rich and image", func(t *testing.T) {
		cfg := base
		cfg.RenderMode = "text"
		card := buildCard(cfg, RenderInput{Title: "T", Text: "正文", RichMessage: "<p>富文本</p>", RichFormat: "html", Image: "https://cdn.example.com/a.jpg"})
		if card.Layout != "text" || card.HTML != "" || card.MiniHTML != "" {
			t.Fatalf("纯文本模式不应生成 HTML: %+v", card)
		}
	})

	t.Run("layout parameters affect rendered css and height", func(t *testing.T) {
		baseCfg := defaultConfig()
		baseCard := buildCard(baseCfg, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/a.jpg"})

		cfg := baseCfg
		cfg.CardWidth = 320
		cfg.RichWidth = 80
		cfg.BodyFontSize = 16
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/a.jpg"})

		if !strings.Contains(card.HTML, `class="cw"`) || !strings.Contains(card.HTML, "html{font-size:1vw") || !strings.Contains(card.HTML, ".c{width:80%;max-width:100%") {
			t.Fatalf("卡片宽度与富文本宽度参数未分别渲染: %s", card.HTML)
		}
		if !strings.Contains(card.HTML, "font:4vw/1.55") {
			t.Fatalf("字号换算不符合预期: %s", card.HTML)
		}
		if card.HTMLHeight <= baseCard.HTMLHeight {
			t.Fatalf("增大字号与卡片宽度后高度应变化: base=%d new=%d", baseCard.HTMLHeight, card.HTMLHeight)
		}
		cardSmall := buildCard(baseCfg, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/a.jpg"})
		cfgSmall := baseCfg
		cfgSmall.CardWidth = 220
		cardWidthChanged := buildCard(cfgSmall, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/a.jpg"})
		if cardWidthChanged.HTMLHeight == cardSmall.HTMLHeight {
			t.Fatalf("仅改 card_width 时高度估算应变化: %d", cardWidthChanged.HTMLHeight)
		}
		cfgHeight := baseCfg
		cfgHeight.HTMLHeight = 420
		cardHeight := buildCard(cfgHeight, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/a.jpg"})
		if cardHeight.HTMLHeight != 420 {
			t.Fatalf("HTMLHeight = %d, want 420", cardHeight.HTMLHeight)
		}
	})

	t.Run("fixed html height is honored", func(t *testing.T) {
		cfg := base
		cfg.HTMLHeight = 300
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/a.jpg"})
		if card.HTMLHeight != 300 {
			t.Fatalf("HTMLHeight = %d, want 300", card.HTMLHeight)
		}
		p, params := card.Payload("full")
		if params["htmlHeight"] != "300" || params["msgType"] != "html" || !strings.Contains(p.Msg, "<style>") {
			t.Fatalf("payload 约定异常: params=%v msgLen=%d", params, len(p.Msg))
		}
	})

	t.Run("tmdb image origin is kept as-is", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "说明", Image: "https://image.tmdb.org/t/p/w500/abc.jpg"})
		if card.Layout != "portrait" || !strings.Contains(card.HTML, "https://image.tmdb.org/t/p/w500/abc.jpg") {
			t.Fatalf("TMDB 海报地址应原样使用: %s", card.HTML)
		}
	})

	t.Run("buttons require http links and appear in card", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "说明", Actions: []CardAction{{Text: "打开详情", URL: "https://www.themoviedb.org/movie/1"}, {Text: "坏链接", URL: "javascript:alert(1)"}}})
		if card.Layout != "html" && card.Layout != "rich" {
			t.Fatalf("外链按钮应触发 HTML 卡片: %q", card.Layout)
		}
		if !strings.Contains(card.HTML, `class="k" href="https://www.themoviedb.org/movie/1">打开详情</a>`) || strings.Contains(card.HTML, "javascript:") {
			t.Fatalf("按钮渲染异常: %s", card.HTML)
		}
		// 按钮不进入降级档位
		mini := card.MiniHTML
		if strings.Contains(mini, "打开详情") {
			t.Errorf("极简保图档位不应包含按钮")
		}
	})

	t.Run("markdown rich message is converted and sanitized", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "回退", RichMessage: "**粗体** 与 [链接](https://example.com/x)", RichFormat: "markdown"})
		if card.Layout != "rich" || !strings.Contains(card.HTML, "<strong>粗体</strong>") || !strings.Contains(card.HTML, `href="https://example.com/x"`) {
			t.Fatalf("Markdown 渲染异常: %s", card.HTML)
		}
	})

	t.Run("lockscreen preview line is removed", func(t *testing.T) {
		card := buildCard(base, RenderInput{Title: "T", Text: "第一行\n第二行 <b>x</b>", RichMessage: "<p>富文本正文</p>", RichFormat: "html"})
		head := card.HTML[:strings.Index(card.HTML, "<meta")]
		if head != "" {
			t.Fatalf("卡片正文前不应再输出锁屏摘要小字: %q", head)
		}
	})
}

func TestDeliveryTiersAndPayload(t *testing.T) {
	cfg := defaultConfig()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.Local)

	t.Run("default test card fits full and mini tiers", func(t *testing.T) {
		card := buildCard(cfg, testInput(cfg, now))
		// 无图富文本卡片不生成 mini_html 档位（与 MeoW 2.13.0 一致）
		tiers := card.DeliveryTiers()
		want := []string{"full", "compact"}
		if len(tiers) != len(want) || strings.Join(tiers, ",") != strings.Join(want, ",") {
			t.Fatalf("tiers = %v, want %v（html=%d 单元, 预算=%d）", tiers, want, jsonUnits(card.HTML), bodyBudget(card.Title, card.URL, card.IconURL, card.Category))
		}
		p, params := card.Payload("full")
		if params["msgType"] != "html" || params["htmlHeight"] != strconv.Itoa(card.HTMLHeight) {
			t.Fatalf("full 参数异常: %v", params)
		}
		if p.Title != card.Title || p.Category != "插件" || p.ImgURL != MPIcon || p.Msg != card.HTML {
			t.Fatalf("full 载荷异常: %+v", p)
		}
		cp, cparams := card.Payload("compact")
		if len(cparams) != 0 {
			t.Fatalf("compact 档位不应携带 HTML 参数: %v", cparams)
		}
		if !strings.HasSuffix(cp.Msg, summarySuffix) || jsonUnits(cp.Msg) > compactUnits+jsonUnits(summarySuffix) {
			t.Fatalf("compact 摘要异常: %q", cp.Msg)
		}
	})

	t.Run("image card exposes mini_html tier", func(t *testing.T) {
		card := buildCard(cfg, RenderInput{Title: "有图通知", Text: "说明文字", Image: "https://cdn.example.com/poster.jpg"})
		if got := strings.Join(card.DeliveryTiers(), ","); got != "full,mini_html,compact" {
			t.Fatalf("tiers = %s, want full,mini_html,compact", got)
		}
		mp, mparams := card.Payload("mini_html")
		if mparams["msgType"] != "html" || mparams["htmlHeight"] != strconv.Itoa(card.MiniHeight) || !strings.Contains(mp.Msg, `class="c"`) {
			t.Fatalf("mini 载荷异常: %v", mparams)
		}
		if mp.Title != card.Title || mp.Title == "" {
			t.Fatalf("短标题在 non-full 档位保持不变: %q", mp.Title)
		}
		// 超长标题在 non-full 档位裁剪到 72 单元
		long := buildCard(cfg, RenderInput{Title: strings.Repeat("标题", 60), Text: "说明", Image: "https://cdn.example.com/poster.jpg"})
		lp, _ := long.Payload("mini_html")
		if utf16Units(lp.Title) > 72 || !strings.HasSuffix(lp.Title, "…") {
			t.Fatalf("non-full 档位标题裁剪异常: units=%d", utf16Units(lp.Title))
		}
	})

	t.Run("huge plain text skips full and yields summary then compact", func(t *testing.T) {
		c := cfg
		c.RenderMode = "text"
		card := buildCard(c, RenderInput{Title: "很长的通知", Text: strings.Repeat("内容", 1500)})
		tiers := card.DeliveryTiers()
		if strings.Join(tiers, ",") != "summary,compact" {
			t.Fatalf("tiers = %v, want [summary compact]", tiers)
		}
		sp, _ := card.Payload("summary")
		if !strings.HasSuffix(sp.Msg, summarySuffix) {
			t.Fatalf("summary 应以摘要后缀结尾")
		}
		budget := bodyBudget(sp.Title, sp.URL, sp.ImgURL, sp.Category)
		if jsonUnits(sp.Msg) > budget {
			t.Fatalf("summary 超出预算: %d > %d", jsonUnits(sp.Msg), budget)
		}
		if utf8.RuneCountInString(sp.Title) > 72 {
			t.Fatalf("非 full 档位标题应裁剪到 72 单元")
		}
		cp, _ := card.Payload("compact")
		if jsonUnits(cp.Msg) > compactUnits+jsonUnits(summarySuffix) {
			t.Fatalf("compact 超出上限: %d", jsonUnits(cp.Msg))
		}
	})

	t.Run("huge html card degrades to mini then compact", func(t *testing.T) {
		card := buildCard(cfg, RenderInput{Title: "长文卡片", Text: "短文本", RichMessage: "<p>" + strings.Repeat("汉字内容", 1500) + "</p>", RichFormat: "html", Image: "https://cdn.example.com/a.jpg"})
		tiers := card.DeliveryTiers()
		if strings.Join(tiers, ",") != "mini_html,compact" {
			t.Fatalf("tiers = %v, want [mini_html compact]（html=%d 单元）", tiers, jsonUnits(card.HTML))
		}
		mp, mparams := card.Payload("mini_html")
		if mparams["msgType"] != "html" || jsonUnits(mp.Msg) > bodyBudget(mp.Title, mp.URL, mp.ImgURL, mp.Category) {
			t.Fatalf("mini 档位应可发送: units=%d budget=%d params=%v", jsonUnits(mp.Msg), bodyBudget(mp.Title, mp.URL, mp.ImgURL, mp.Category), mparams)
		}
		if !strings.Contains(mp.Msg, "https://cdn.example.com/a.jpg") {
			t.Fatalf("mini 档位应保留主图")
		}
		mode, h := tierModeLabel(card, "mini_html")
		if mode != "极简保图 · 左图右文" || h != card.MiniHeight || h <= 0 {
			t.Fatalf("mini 标签异常: %s %d", mode, h)
		}
	})

	t.Run("short text mode tiers", func(t *testing.T) {
		c := cfg
		c.RenderMode = "text"
		card := buildCard(c, RenderInput{Title: "T", Text: "hello"})
		if got := strings.Join(card.DeliveryTiers(), ","); got != "full,compact" {
			t.Fatalf("tiers = %s", got)
		}
		p, params := card.Payload("full")
		if len(params) != 0 || p.Msg != "hello" {
			t.Fatalf("纯文本 full 载荷异常: %+v %v", p, params)
		}
	})

	t.Run("summary takes short-link mode when budget is tight", func(t *testing.T) {
		c := cfg
		c.RenderMode = "text"
		// 超长图标与长链接同时挤占预算，使摘要档位进入短链接模式
		c.IconURL = "https://icons.example.com/" + strings.Repeat("i", 1500)
		longURL := "https://example.com/" + strings.Repeat("a", 1900)
		card := buildCard(c, RenderInput{Title: "T", Text: strings.Repeat("长文本", 800), Link: longURL})
		if utf16Units(card.Title) > 10 {
			t.Fatalf("标题异常")
		}
		sp, _ := card.Payload("summary")
		if sp.URL != "" {
			t.Fatalf("紧凑摘要应省略过长链接，得到 %q", sp.URL)
		}
		if sp.ImgURL != MPIcon {
			t.Fatalf("超长图标应回退默认图标")
		}
		if !strings.HasSuffix(sp.Msg, summarySuffix) {
			t.Fatalf("summary 缺少摘要后缀")
		}
		cp, _ := card.Payload("compact")
		if cp.URL != "" {
			t.Fatalf("compact 档位应省略过长链接")
		}
		// 完整档位保留完整链接
		fp, _ := card.Payload("full")
		if fp.URL != longURL {
			t.Fatalf("摘要裁剪不应影响原始 card.URL")
		}
	})
}
