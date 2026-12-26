package cookiecloud

import "testing"

func TestDomainMatches(t *testing.T) {
	cases := []struct {
		host, domain string
		want         bool
	}{
		{"example.com", "example.com", true},
		{"a.example.com", "example.com", true},
		// 反向匹配必须为 false：父域 Cookie 不能下发给无关子域
		{"example.com", "a.example.com", false},
		{"other.com", "example.com", false},
		{"", "example.com", false},
	}
	for _, c := range cases {
		if got := domainMatches(c.host, c.domain); got != c.want {
			t.Errorf("domainMatches(%q,%q)=%v want %v", c.host, c.domain, got, c.want)
		}
	}
}

func TestExtractDomainCookieString(t *testing.T) {
	payload := &Payload{CookieData: map[string][]CookieEntry{
		"example.com": {
			{Domain: ".example.com", Name: "session", Value: "parent"},
			{Domain: ".example.com", Name: "a", Value: "1"},
		},
		"sub.example.com": {
			{Domain: ".sub.example.com", Name: "session", Value: "child"},
		},
		"other.com": {
			{Domain: ".other.com", Name: "session", Value: "wrong"},
		},
	}}
	// 子域访问：更具体的子域 Cookie 覆盖父域同名 Cookie，且不包含 other.com
	got := ExtractDomainCookieString(payload, "sub.example.com")
	want := "a=1; session=child"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// 父域访问：只应拿到 example.com 的 Cookie（反向匹配已禁用）
	got2 := ExtractDomainCookieString(payload, "example.com")
	if got2 != "a=1; session=parent" {
		t.Errorf("parent got %q", got2)
	}
	// 多次调用结果稳定
	for i := 0; i < 10; i++ {
		if ExtractDomainCookieString(payload, "sub.example.com") != want {
			t.Fatalf("unstable result at iteration %d", i)
		}
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"https://A.Example.com:8443/path": "a.example.com",
		"example.com:9091":                "example.com",
		"[::1]:8080":                      "::1",
		".example.com":                    "example.com",
		"example.com.":                    "example.com",
	}
	for in, want := range cases {
		if got := normalizeHost(in); got != want {
			t.Errorf("normalizeHost(%q)=%q want %q", in, got, want)
		}
	}
}
