package main

import (
	"strings"
	"testing"
)

func TestSanitizeHTML(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"keeps allowed markup", `<p>Hi <b>there</b> <em>x</em></p>`, `<p>Hi <b>there</b> <em>x</em></p>`},
		{"drops script with content", `<p>a</p><script>alert(1)</script><p>b</p>`, `<p>a</p><p>b</p>`},
		{"drops nested script content", `<script>a<script>b</script>c</script>ok`, `ok`},
		{"drops event handler", `<img src="https://cdn.example.com/a.png" onerror="alert(1)">`, `<img src="https://cdn.example.com/a.png">`},
		{"drops http image src", `<img src="http://cdn.example.com/a.png" alt="x">`, `<img alt="x">`},
		{"keeps https image", `<img src="https://image.tmdb.org/t/p/w500/a.jpg">`, `<img src="https://image.tmdb.org/t/p/w500/a.jpg">`},
		{"rejects javascript href", `<a href="javascript:alert(1)">x</a>`, `<a>x</a>`},
		{"rejects entity obfuscated scheme", `<a href="jav&#x61;script:alert(1)">x</a>`, `<a>x</a>`},
		{"rejects data uri image", `<img src="data:image/png;base64,AAAA">`, `<img>`},
		{"strips style and class", `<p class="x" style="color:red">t</p>`, `<p>t</p>`},
		{"table attrs allowlist", `<table bordered compact><tr><th colspan="2">A</th><td style="x" rowspan="0">B</td></tr></table>`, `<table><tr><th colspan="2">A</th><td>B</td></tr></table>`},
		{"details open", `<details open><summary>S</summary><p>P</p></details>`, `<details open><summary>S</summary><p>P</p></details>`},
		{"closes unclosed tags", `<p><b>bold`, `<p><b>bold</b></p>`},
		{"repairs misnested tags", `<b><i>x</b></i>`, `<b><i>x</i></b>`},
		{"ignores stray closing tag", `a</p>b`, `ab`},
		{"removes comments", `<!-- <script>x</script> -->hi`, `hi`},
		{"escapes stray lt", `a < b`, `a &lt; b`},
		{"drops unknown tag keeps text", `<marquee>hi</marquee>`, `hi`},
		{"drops svg with content", `<svg><path d="M0"></path></svg>ok`, `ok`},
		{"drops void link tag", `<link rel="stylesheet" href="x.css">ok`, `ok`},
		{"drops iframe", `a<iframe src="https://evil.example">fallback</iframe>b`, `ab`},
		{"uppercase normalized", `<P><STRONG>X</STRONG></P>`, `<p><strong>X</strong></p>`},
		{"ol start digits", `<ol start="3"><li>x</li></ol>`, `<ol start="3"><li>x</li></ol>`},
		{"ol start rejects junk", `<ol start="3x"><li>x</li></ol>`, `<ol><li>x</li></ol>`},
		{"keeps relative text and entities", `A &amp; B`, `A &amp; B`},
		{"unicode lowercase does not panic", `<script>Ⱥ</script>ok`, `ok`},
		{"self closing allowed tag is balanced", `<div/>x`, `<div></div>x`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeHTML(tc.in); got != tc.want {
				t.Fatalf("sanitizeHTML(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeHTMLTruncatesHugeInput(t *testing.T) {
	in := "<p>" + strings.Repeat("字", 200000) + "</p>"
	out := sanitizeHTML(in)
	if len(out) > maxRichHTMLBytes+64 {
		t.Fatalf("输出过大: %d", len(out))
	}
	if !strings.HasPrefix(out, "<p>") || !strings.HasSuffix(out, "</p>") {
		t.Fatalf("截断后应仍为合法闭合片段: %q", out[:20])
	}
}

func TestSafeURL(t *testing.T) {
	cases := []struct {
		in        string
		httpsOnly bool
		wantOK    bool
	}{
		{"https://example.com/a.png?x=1", true, true},
		{"http://example.com/a.png", true, false},
		{"http://example.com/a.png", false, true},
		{"HTTPS://Example.com/x", true, true},
		{"ftp://example.com/x", false, false},
		{"javascript:alert(1)", false, false},
		{"//example.com/x", false, false},
		{"https://user:pass@example.com/x", false, false},
		{"https://example.com/a b", false, false},
		{`https://example.com/a\b`, false, false},
		{"https://", false, false},
		{"", false, false},
		{"https://example.com/路径?q=中文", false, true},
	}
	for _, tc := range cases {
		got, ok := safeURL(tc.in, tc.httpsOnly)
		if ok != tc.wantOK {
			t.Errorf("safeURL(%q, %v) ok=%v want %v (got=%q)", tc.in, tc.httpsOnly, ok, tc.wantOK, got)
		}
		if ok && got != strings.TrimSpace(tc.in) {
			t.Errorf("safeURL(%q) 不应改写合法地址，得到 %q", tc.in, got)
		}
	}
}
