package main

import (
	"os"
	"strings"
	"testing"
)

func TestIYUUHistoryMobileCardsContract(t *testing.T) {
	b, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{
		"td.setAttribute('data-label'",
		"valSpan.className = 'hist-val'",
		"hist-col-status",
		"@media (max-width: 640px)",
		"#hist td::before",
		"window.matchMedia('(max-width: 640px)')",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("ui/index.html 缺少运行记录手机卡片适配标记 %q", want)
		}
	}
}
