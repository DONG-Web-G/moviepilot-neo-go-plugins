package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	coverhistory "github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/media-cover-generator/history"
)

type apiEnvelope struct {
	Success bool           `json:"success"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func callProxy(t *testing.T, p *Plugin, method, path string, body any) (*httptest.ResponseRecorder, apiEnvelope) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	var env apiEnvelope
	contentType := rec.Header().Get("Content-Type")
	if strings.HasPrefix(contentType, "application/json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode envelope for %s %s: %v body=%s", method, path, err, rec.Body.String())
		}
	}
	return rec, env
}

func TestProxyTargetsLibrariesAndConfig(t *testing.T) {
	host := newFakeHost()
	host.servers = fixtureServers()
	host.libraries["s1"] = libraryFixture("s1")
	host.libraries["s2"] = libraryFixture("s2")
	p := initTestPlugin(t, host, map[string]any{"selected_servers": []any{"s1"}})

	rec, env := callProxy(t, p, http.MethodGet, "/ping", nil)
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("ping: status=%d env=%+v", rec.Code, env)
	}

	rec, env = callProxy(t, p, http.MethodGet, "/targets?servers="+url.QueryEscape(`["s1"]`), nil)
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("targets: status=%d body=%s", rec.Code, rec.Body.String())
	}
	servers, _ := env.Data["servers"].([]any)
	if len(servers) != 2 {
		t.Fatalf("targets servers = %#v", servers)
	}
	libs, _ := env.Data["libraries"].([]any)
	if len(libs) != 2 {
		t.Fatalf("targets libraries = %#v", libs)
	}
	for _, raw := range libs {
		item, _ := raw.(map[string]any)
		value, _ := item["value"].(string)
		var pair []string
		if err := json.Unmarshal([]byte(value), &pair); err != nil || len(pair) != 2 || pair[0] != "s1" {
			t.Fatalf("invalid library target value: %q", value)
		}
		if title, _ := item["title"].(string); !strings.HasPrefix(title, "家里 Emby：") {
			t.Fatalf("unexpected library title: %q", title)
		}
	}
	// s2 未请求，不应读取其库。
	if len(host.libraries["s2"]) != 2 {
		t.Fatalf("fixture mutated")
	}
	rec, env = callProxy(t, p, http.MethodGet, "/targets?servers="+url.QueryEscape(`not-json`), nil)
	if rec.Code != http.StatusBadRequest || env.Success {
		t.Fatalf("invalid servers query should fail: %d %+v", rec.Code, env)
	}
	rec, env = callProxy(t, p, http.MethodGet, "/libraries?server_id=s1", nil)
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("libraries: %d %s", rec.Code, rec.Body.String())
	}
	if items, _ := env.Data["items"].([]any); len(items) != 2 {
		t.Fatalf("libraries items = %#v", env.Data["items"])
	}

	// 保存合法配置。
	newCfg := map[string]any{
		"enabled": true, "cron": "*/30 * * * *", "selected_servers": []any{"s1"},
		"library_targets": []any{`["s1","s1-movies"]`}, "delay": 5,
	}
	rec, env = callProxy(t, p, http.MethodPost, "/config", newCfg)
	if rec.Code != http.StatusOK || !env.Success || env.Message == "" {
		t.Fatalf("save config: %d %s", rec.Code, rec.Body.String())
	}
	if host.configSaved == nil || host.configSaved["cron"] != "*/30 * * * *" || host.configSaved["enabled"] != true {
		t.Fatalf("host did not receive config: %#v", host.configSaved)
	}
	if p.currentConfig().Enabled != true || p.currentConfig().Cron != "*/30 * * * *" {
		t.Fatalf("plugin config not updated: %+v", p.currentConfig())
	}
	_, _, crons := p.RuntimeStatus(context.Background())
	if len(crons) != 1 || crons[0].Expr != "*/30 * * * *" {
		t.Fatalf("cron not updated: %+v", crons)
	}

	// 非法 cron（启用时）应拒绝且不落库。
	before := host.configSaved["cron"]
	rec, env = callProxy(t, p, http.MethodPost, "/config", map[string]any{
		"enabled": true, "cron": "bad cron", "selected_servers": []any{"s1"},
		"library_targets": []any{`["s1","s1-movies"]`},
	})
	if rec.Code != http.StatusBadRequest || env.Success || host.configSaved["cron"] != before {
		t.Fatalf("invalid cron should be rejected: %d %s saved=%v", rec.Code, rec.Body.String(), host.configSaved["cron"])
	}

	rec, env = callProxy(t, p, http.MethodGet, "/state", nil)
	if rec.Code != http.StatusOK || !env.Success || env.Data["config"] == nil {
		t.Fatalf("state: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = callProxy(t, p, http.MethodGet, "/unknown", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path status=%d", rec.Code)
	}
	rec, _ = callProxy(t, p, http.MethodPost, "/targets", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method status=%d", rec.Code)
	}
}

func TestProxySamples(t *testing.T) {
	host := newFakeHost()
	host.servers = fixtureServers()
	p := initTestPlugin(t, host, map[string]any{})
	cases := []struct {
		path        string
		contentType string
	}{
		{"/sample?style=single", "image/jpeg"},
		{"/sample?style=multi&variant=1", "image/jpeg"},
		{"/sample?style=multi&variant=4", "image/jpeg"},
		{"/sample?style=cinema", "image/jpeg"},
		{"/sample?style=animated", "image/webp"},
		{"/sample?style=animated_diagonal", "image/webp"},
	}
	for _, tc := range cases {
		rec, _ := callProxy(t, p, http.MethodGet, tc.path, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.contentType {
			t.Errorf("%s: status=%d content-type=%q", tc.path, rec.Code, rec.Header().Get("Content-Type"))
			continue
		}
		if rec.Body.Len() < 1000 {
			t.Errorf("%s: sample too small (%d bytes)", tc.path, rec.Body.Len())
		}
	}
	rec, env := callProxy(t, p, http.MethodGet, "/sample?style=unknown", nil)
	if rec.Code != http.StatusBadRequest || env.Success {
		t.Fatalf("unknown sample should fail: %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyHistoryAndApply(t *testing.T) {
	host := newFakeHost()
	host.servers = fixtureServers()
	host.libraries["s1"] = libraryFixture("s1")
	p := initTestPlugin(t, host, map[string]any{})
	hist, err := p.openHistory()
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	img := testJPEG(t, color.RGBA{R: 80, G: 120, B: 220, A: 255}, 80, 60)
	added, err := hist.Add(coverhistory.Row{
		ServerID: "s1", Suffix: "jpg", Status: "preview", Style: "single", Format: "jpeg",
		LibraryID: "s1-movies", Name: "电影", SourceImages: 2, ItemCount: 3,
	}, img, true, 10)
	if err != nil {
		t.Fatalf("seed history: %v", err)
	}
	if added.ID == "" {
		t.Fatalf("history row missing ID")
	}

	rec, env := callProxy(t, p, http.MethodGet, "/history", nil)
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("history: %d %s", rec.Code, rec.Body.String())
	}
	items, _ := env.Data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("history items: %#v", env.Data)
	}
	row, _ := items[0].(map[string]any)
	if row["server_name"] != "家里 Emby" || row["id"] != added.ID {
		t.Fatalf("history row: %#v", row)
	}
	counts, _ := env.Data["counts"].(map[string]any)
	if counts["preview"].(float64) != 1 {
		t.Fatalf("history counts: %#v", counts)
	}

	rec, _ = callProxy(t, p, http.MethodGet, "/history_image?id="+url.QueryEscape(added.ID)+"&thumbnail=1", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Body.Len() == 0 {
		t.Fatalf("history thumbnail: %d %q bytes=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}
	rec, _ = callProxy(t, p, http.MethodGet, "/history_image?id="+url.QueryEscape(added.ID), nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), img) {
		t.Fatalf("history original image mismatch: %d bytes=%d want=%d", rec.Code, rec.Body.Len(), len(img))
	}
	rec, env = callProxy(t, p, http.MethodGet, "/history_image?id=0123456789abcdef0123456789abcdef", nil)
	if rec.Code != http.StatusNotFound || env.Success {
		t.Fatalf("missing history image should 404: %d %s", rec.Code, rec.Body.String())
	}

	rec, env = callProxy(t, p, http.MethodPost, "/history_apply", map[string]any{"id": added.ID})
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("history apply: %d %s", rec.Code, rec.Body.String())
	}
	if uploads := host.uploads(); len(uploads) != 1 || uploads[0].contentType != "image/jpeg" {
		t.Fatalf("history apply uploads: %+v", uploads)
	}
	listing, err := hist.Listing(50, 10)
	if err != nil || listing.Counts.Uploaded != 1 || listing.Counts.Preview != 0 || listing.Items[0].Status != "updated" {
		t.Fatalf("history after apply: err=%v listing=%+v", err, listing)
	}

	rec, env = callProxy(t, p, http.MethodPost, "/history_delete", map[string]any{"ids": []string{added.ID}})
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("history delete: %d %s", rec.Code, rec.Body.String())
	}
	listing, _ = hist.Listing(50, 10)
	if len(listing.Items) != 0 {
		t.Fatalf("history not empty after delete: %+v", listing)
	}
	rec, _ = callProxy(t, p, http.MethodGet, "/history_image?id="+url.QueryEscape(added.ID), nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("deleted history image should 404, got %d", rec.Code)
	}
}

func TestProxyGenerateAndHandleAction(t *testing.T) {
	host, p := setupGenerationFixture(t, nil)
	rec, env := callProxy(t, p, http.MethodPost, "/generate", map[string]any{})
	if rec.Code != http.StatusOK || !env.Success || env.Message == "" {
		t.Fatalf("generate: %d %s", rec.Code, rec.Body.String())
	}
	if len(host.uploads()) != 1 {
		t.Fatalf("generate uploads=%d", len(host.uploads()))
	}
	if got, _ := env.Data["updated_count"].(float64); got != 1 {
		t.Fatalf("generate summary: %#v", env.Data)
	}

	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/ping"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), `"success":true`) {
		t.Fatalf("action ping: %d %s", resp.StatusCode, string(resp.Body))
	}
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/config"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), `"data"`) {
		t.Fatalf("action config: %d %s", resp.StatusCode, string(resp.Body))
	}
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/nope"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), `"success":false`) {
		t.Fatalf("action unknown: %d %s", resp.StatusCode, string(resp.Body))
	}
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodGet, Action: "/targets", Query: map[string]string{"servers": `["s1"]`},
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), "s1-movies") {
		t.Fatalf("action targets: %d %s", resp.StatusCode, string(resp.Body))
	}
	// 生成中/第二次立即 generate 走 action 也应返回 summary 结构。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/generate"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), `"unchanged_count":1`) {
		t.Fatalf("action generate: %d %s", resp.StatusCode, string(resp.Body))
	}
}
