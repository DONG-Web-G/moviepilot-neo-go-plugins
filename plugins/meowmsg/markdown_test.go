package main

import (
	"strings"
	"testing"
)

func TestMarkdownToHTML(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"heading", "# 标题", `<h1>标题</h1>`},
		{"bold italic strike", `**粗** 与 *斜* 与 ~~删~~`, `<p><strong>粗</strong> 与 <em>斜</em> 与 <del>删</del></p>`},
		{"underscore emphasis", `__b__ _i_`, `<p><strong>b</strong> <em>i</em></p>`},
		{"code span protected", "运行 `a*b*c` 完成", `<p>运行 <code>a*b*c</code> 完成</p>`},
		{"link", `[MP](https://example.com/a?b=1&c=2)`, `<p><a href="https://example.com/a?b=1&amp;c=2">MP</a></p>`},
		{"image", `![海报](https://cdn.example.com/p.jpg)`, `<p><img src="https://cdn.example.com/p.jpg" alt="海报"></p>`},
		{"autolink", `详见 https://example.com/x 说明`, `<p>详见 <a href="https://example.com/x">https://example.com/x</a> 说明</p>`},
		{"unordered list", "- 甲\n- 乙", `<ul><li>甲</li><li>乙</li></ul>`},
		{"ordered list", "1. 一\n2. 二", `<ol><li>一</li><li>二</li></ol>`},
		{"blockquote", "> 第一行\n> 第二行", `<blockquote>第一行<br>第二行</blockquote>`},
		{"fenced code", "```\n<b>x</b>\n```", `<pre><code>&lt;b&gt;x&lt;/b&gt;</code></pre>`},
		{"paragraph line break", "第一行\n第二行", `<p>第一行<br>第二行</p>`},
		{"escapes raw html", `<script>alert(1)</script>`, `<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>`},
		{"hr", "---", `<hr>`},
		{"multiple blocks", "# T\n\n正文\n\n- a", `<h1>T</h1><p>正文</p><ul><li>a</li></ul>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := markdownToHTML(tc.in); got != tc.want {
				t.Fatalf("markdownToHTML(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMarkdownThenSanitizeBlocksDangerousURLs(t *testing.T) {
	md := "[x](javascript:alert(1)) ![p](http://insecure.example.com/a.png) [ok](https://safe.example.com/path)"
	got := sanitizeHTML(markdownToHTML(md))
	if strings.Contains(got, "javascript:") || strings.Contains(got, "href=\"javascript") {
		t.Fatalf("危险链接未被清除: %s", got)
	}
	if strings.Contains(got, "http://insecure") {
		t.Fatalf("非 HTTPS 图片地址未被清除: %s", got)
	}
	if !strings.Contains(got, `href="https://safe.example.com/path"`) {
		t.Fatalf("合法 HTTPS 链接应保留: %s", got)
	}
}

func TestSplitFieldLines(t *testing.T) {
	okCases := []struct {
		name string
		in   string
		want int
	}{
		{"two fullwidth lines", "名称：影视库\n大小：1.2 GB", 2},
		{"halfwidth colon and blank lines", "站点: PT\n\n  种子: 测试  ", 2},
		{"mixed key chars", "TMDB ID：12345\n评分：8.6/10\n链接：https://example.com/a", 3},
	}
	for _, tc := range okCases {
		pairs, ok := splitFieldLines(tc.in)
		if !ok || len(pairs) != tc.want {
			t.Errorf("%s: 期望 %d 对，得到 ok=%v pairs=%v", tc.name, tc.want, ok, pairs)
		}
	}
	if pairs, ok := splitFieldLines("名称：影视库\n大小：1.2 GB"); ok {
		if pairs[0][0] != "名称" || pairs[0][1] != "影视库" || pairs[1][0] != "大小" || pairs[1][1] != "1.2 GB" {
			t.Errorf("字段拆分错误: %v", pairs)
		}
	}
	badCases := []string{
		"只有一行：值",
		"名称：影视库\n这不是字段行",
		"https://example.com/a\n第二行：值",
		"",
		"：缺少标签\n另一行：值",
		"标签很长很长很长很长很长很长很长很长很长很长很长很长很长很长很长：值\n第二行：值",
	}
	for _, in := range badCases {
		if pairs, ok := splitFieldLines(in); ok {
			t.Errorf("不应识别为字段表: %q → %v", in, pairs)
		}
	}
}

func TestRenderFieldTableEscapes(t *testing.T) {
	got := renderFieldTable([][2]string{{"标题", "<b>A&B</b>"}, {"多行", "一\n二"}})
	want := `<table><tbody><tr><th>标题</th><td>&lt;b&gt;A&amp;B&lt;/b&gt;</td></tr><tr><th>多行</th><td>一<br>二</td></tr></tbody></table>`
	if got != want {
		t.Fatalf("renderFieldTable 输出不符\n got: %s\nwant: %s", got, want)
	}
}
