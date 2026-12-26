package webui

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAsStringArrayJoinsLines(t *testing.T) {
	m := map[string]any{"nopaths": []any{"/a", "/b"}}
	if got := AsString(m, "nopaths", ""); got != "/a\n/b" {
		t.Errorf("got %q", got)
	}
	if lines := SplitLines(AsString(m, "nopaths", "")); len(lines) != 2 {
		t.Errorf("SplitLines got %v", lines)
	}
	// 数值不使用科学计数法
	num := map[string]any{"token": float64(123456789)}
	if got := AsString(num, "token", ""); got != "123456789" {
		t.Errorf("number got %q", got)
	}
	jn := map[string]any{"n": json.Number("9007199254740993")}
	if got := AsString(jn, "n", ""); got != "9007199254740993" {
		t.Errorf("json.Number got %q", got)
	}
}

func TestAsBoolAndAsIntGuardNaN(t *testing.T) {
	m := map[string]any{"b": "false", "n": math.NaN(), "i": 1e30}
	if AsBool(m, "b", true) {
		t.Error("string false should be false")
	}
	if AsInt(m, "i", 7) != 7 {
		t.Error("overflow float should fall back to default")
	}
	if got := AsFloat(map[string]any{"x": math.Inf(1)}, "x", 1.5); got != 1.5 {
		t.Errorf("Inf should fall back, got %v", got)
	}
	if !AsBool(map[string]any{"b": json.Number("1")}, "b", false) {
		t.Error("json.Number 1 should be true")
	}
}

func TestDecodeBodyRejectsEmptyAndTrailing(t *testing.T) {
	// 空 body / null 必须报错
	for _, body := range []string{"", "null", "{} extra"} {
		req := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(body))
		var m map[string]any
		if err := DecodeBody(req, &m); err == nil {
			t.Errorf("body %q should fail", body)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`{"a":1}`))
	var m map[string]any
	if err := DecodeBody(req, &m); err != nil {
		t.Fatalf("valid body failed: %v", err)
	}
	if m["a"].(float64) != 1 {
		t.Errorf("unexpected map: %v", m)
	}
}

func TestMDCellEscapesMarkdown(t *testing.T) {
	got := MDCell("[点我](https://evil) *bold* _x_ <b>", 100)
	if !strings.Contains(got, `\[`) {
		t.Errorf("brackets not escaped: %q", got)
	}
	if !strings.Contains(got, `\*`) || !strings.Contains(got, `\*`) {
		t.Errorf("emphasis not escaped: %q", got)
	}
	if strings.Contains(got, "<b>") {
		t.Errorf("html tag not escaped: %q", got)
	}
}
