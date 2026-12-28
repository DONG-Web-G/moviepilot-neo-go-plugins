package main

import (
	"os"
	"strings"
	"testing"
)

// TestUIOptListVariadicAndOptionsWellFormed 回归所有设置页下拉/多选：
// 前端 optList 必须接收 (值, 标签, 值, 标签, ...) 变参，且每个调用点参数个数为偶数。
// 旧实现 function optList(pairs) 只接收第一个参数，导致所有选项标签被按字符切分。
func TestUIOptListVariadicAndOptionsWellFormed(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	html := string(raw)
	if strings.Contains(html, "function optList(pairs){") {
		t.Fatal("前端 optList 仍为单参数签名，所有下拉标签会被按字符切分")
	}
	if !strings.Contains(html, "function optList(){") || !strings.Contains(html, "arguments.length") {
		t.Fatal("前端 optList 未按变参实现")
	}

	const marker = "opts:optList("
	calls := 0
	for pos := 0; ; {
		idx := strings.Index(html[pos:], marker)
		if idx < 0 {
			break
		}
		start := pos + idx + len(marker)
		calls++

		// 扫描到匹配的右括号，统计顶层逗号数量；字符串内的逗号/括号不参与计数。
		inString := false
		escaped := false
		commas := 0
		end := -1
		for i := start; i < len(html); i++ {
			c := html[i]
			if inString {
				if escaped {
					escaped = false
				} else if c == '\\' {
					escaped = true
				} else if c == '\'' {
					inString = false
				}
				continue
			}
			switch c {
			case '\'':
				inString = true
			case ',':
				commas++
			case ')':
				end = i
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			t.Fatalf("第 %d 个 opts:optList( 调用缺少右括号", calls)
		}
		args := commas + 1
		if args < 2 || args%2 != 0 {
			t.Fatalf("第 %d 个 opts:optList(...) 参数个数异常: %d（必须为偶数个值/标签）", calls, args)
		}
		pos = end + 1
	}
	if calls < 13 {
		t.Fatalf("期望至少 13 个 optList 调用点，实际 %d 个（可能漏修或遗漏选项）", calls)
	}
}
