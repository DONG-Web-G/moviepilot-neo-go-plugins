package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type proxyEnvelope struct {
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func proxyJSON(t *testing.T, p *Plugin, method, path, body string) (int, proxyEnvelope) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	var env proxyEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON（status=%d body=%s）: %v", rec.Code, rec.Body.String(), err)
	}
	return rec.Code, env
}

func TestProxyStateReturnsConfigAndDownloaderOptions(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent"),
		snapshot("tr", "transmission"),
	}
	cfg := defaultConfig()
	cfg.Enabled = true
	cfg.CategoryMovie = "自定义电影"
	cfg.Downloaders = []string{"qb"}
	p := newTestPlugin(host, cfg)

	code, env := proxyJSON(t, p, http.MethodGet, "/state", "")
	if code != http.StatusOK || !env.Success {
		t.Fatalf("GET /state 失败: code=%d env=%+v", code, env)
	}
	var data struct {
		PluginID    string         `json:"plugin_id"`
		Version     string         `json:"version"`
		Config      map[string]any `json:"config"`
		Downloaders []string       `json:"downloaders"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("state 数据解析失败: %v", err)
	}
	if data.PluginID != pluginID || data.Version != pluginVersion {
		t.Errorf("state 标识错误: %+v", data)
	}
	if data.Config["category_movie"] != "自定义电影" {
		t.Errorf("state.config 应来自当前配置: %#v", data.Config["category_movie"])
	}
	if !reflect.DeepEqual(data.Downloaders, []string{"qb", "tr"}) {
		t.Errorf("下载器选项应来自 GetMetadataOptions（已启用下载器）: %#v", data.Downloaders)
	}

	code, env = proxyJSON(t, p, http.MethodGet, "/options", "")
	if code != http.StatusOK || !env.Success {
		t.Fatalf("GET /options 失败: %d %+v", code, env)
	}
	var opt struct {
		Downloaders []string `json:"downloaders"`
	}
	_ = json.Unmarshal(env.Data, &opt)
	if !reflect.DeepEqual(opt.Downloaders, []string{"qb", "tr"}) {
		t.Errorf("/options 下载器列表错误: %#v", opt.Downloaders)
	}

	code, env = proxyJSON(t, p, http.MethodGet, "/ping", "")
	if code != http.StatusOK || !env.Success {
		t.Fatalf("GET /ping 失败: %d %+v", code, env)
	}
}

func TestProxyConfigSaveMergesPartialBodyAndPersists(t *testing.T) {
	host := newFakeHost()
	cfg := defaultConfig()
	cfg.CategoryMovie = "自定义电影"
	p := newTestPlugin(host, cfg)

	body := `{"enabled":true,"site_prefix":"站-","downloaders":["qb","tr"]}`
	code, env := proxyJSON(t, p, http.MethodPost, "/config", body)
	if code != http.StatusOK || !env.Success {
		t.Fatalf("POST /config 失败: code=%d env=%+v", code, env)
	}
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("响应配置解析失败: %v", err)
	}
	cur := p.currentConfig()
	if !cur.Enabled || cur.SitePrefix != "站-" || !reflect.DeepEqual(cur.Downloaders, []string{"qb", "tr"}) {
		t.Errorf("保存后的配置错误: %+v", cur)
	}
	if cur.CategoryMovie != "自定义电影" {
		t.Errorf("部分提交不应清空未出现的字段，got %q", cur.CategoryMovie)
	}
	if cur.TrackerMappingsStr != trackerMappingsDefault {
		t.Errorf("部分提交不应改变 tracker 默认映射，got %q", cur.TrackerMappingsStr)
	}
	if data["category_movie"] != "自定义电影" || data["site_prefix"] != "站-" {
		t.Errorf("响应配置未反映合并结果: %#v", data)
	}
	host.mu.Lock()
	saves := len(host.configSaves)
	host.mu.Unlock()
	if saves != 1 {
		t.Errorf("应调用一次宿主 ConfigSave，got %d", saves)
	}

	// GET /config 返回同样的完整配置。
	code, env = proxyJSON(t, p, http.MethodGet, "/config", "")
	if code != http.StatusOK || !env.Success {
		t.Fatalf("GET /config 失败: %d %+v", code, env)
	}
	var got map[string]any
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatalf("GET /config 解析失败: %v", err)
	}
	for _, key := range []string{"enabled", "onlyonce", "enabled_tag", "enabled_media_tag", "enabled_media_recognize",
		"enabled_category", "enabled_del_tags", "category_movie", "category_tv", "category_anime", "downloaders",
		"interval", "interval_cron", "interval_time", "interval_unit", "tracker_mappings_str", "site_prefix", "media_prefix", "site_tag_aliases"} {
		if _, ok := got[key]; !ok {
			t.Errorf("GET /config 缺少键 %q", key)
		}
	}
}

func TestProxyConfigSaveResetsOnlyOnceAndPersistsFalse(t *testing.T) {
	host := newFakeHost()
	cfg := defaultConfig()
	cfg.Downloaders = []string{}
	p := newTestPlugin(host, cfg)
	p.onlyOnceDelay = 5 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	code, env := proxyJSON(t, p, http.MethodPost, "/config", `{"onlyonce":true}`)
	if code != http.StatusOK || !env.Success {
		t.Fatalf("POST /config 失败: %d %+v", code, env)
	}
	var data struct {
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(env.Data, &data)
	if v, _ := data.Config["onlyonce"].(bool); v {
		t.Errorf("响应配置 onlyonce 应复位为 false，got %#v", data.Config["onlyonce"])
	}
	if p.currentConfig().OnlyOnce {
		t.Error("内存 onlyonce 应复位为 false")
	}
	host.mu.Lock()
	saves := append([]map[string]any{}, host.configSaves...)
	host.mu.Unlock()
	if len(saves) == 0 {
		t.Fatal("应持久化配置")
	}
	if v, _ := saves[len(saves)-1]["onlyonce"].(bool); v {
		t.Errorf("持久化 onlyonce 应为 false，got %#v", saves[len(saves)-1]["onlyonce"])
	}
}

func TestProxyConfigErrors(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(host, defaultConfig())

	code, env := proxyJSON(t, p, http.MethodPost, "/config", `{bad json`)
	if code != http.StatusBadRequest || env.Success {
		t.Errorf("非法 JSON 应返回 400/success=false: code=%d env=%+v", code, env)
	}
	code, env = proxyJSON(t, p, http.MethodPost, "/config", `   `)
	if code != http.StatusBadRequest || env.Success {
		t.Errorf("空 body 应返回 400: code=%d env=%+v", code, env)
	}
	code, env = proxyJSON(t, p, http.MethodGet, "/unknown", "")
	if code != http.StatusNotFound || env.Success {
		t.Errorf("未知路径应返回 404: code=%d env=%+v", code, env)
	}

	// ConfigSave 失败时不应改变内存配置。
	host.configSaveErr = errFakeConfigSave
	before := p.currentConfig()
	code, env = proxyJSON(t, p, http.MethodPost, "/config", `{"enabled":true}`)
	if code != http.StatusBadRequest || env.Success {
		t.Errorf("ConfigSave 失败应返回 400: code=%d env=%+v", code, env)
	}
	after := p.currentConfig()
	if !reflect.DeepEqual(before, after) {
		t.Errorf("ConfigSave 失败后内存配置不应变更: before=%+v after=%+v", before, after)
	}
}

var errFakeConfigSave = &fakeError{"config save failed"}

type fakeError struct{ msg string }

func (e *fakeError) Error() string { return e.msg }

func TestHandleActionConfigOptionsState(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{snapshot("qb", "qbittorrent")}
	cfg := defaultConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)

	check := func(resp *pluginsdk.ActionResponse, wantSuccess bool) map[string]any {
		t.Helper()
		if resp == nil {
			t.Fatal("响应为空")
		}
		var env struct {
			Success bool           `json:"success"`
			Message string         `json:"message"`
			Data    map[string]any `json:"data"`
		}
		if err := json.Unmarshal(resp.Body, &env); err != nil {
			t.Fatalf("动作响应解析失败: %v body=%s", err, string(resp.Body))
		}
		if env.Success != wantSuccess {
			t.Fatalf("success 期望=%v 实际=%v message=%q", wantSuccess, env.Success, env.Message)
		}
		return env.Data
	}

	data := check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodGet}), true)
	if data["enabled_tag"] != true {
		t.Errorf("GET /config 返回错误: %#v", data)
	}
	data = check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Action: "/config", Method: http.MethodPost, Body: []byte(`{"enabled":true,"category_tv":"剧集"}`),
	}), true)
	if data["enabled"] != true || data["category_tv"] != "剧集" {
		t.Errorf("POST /config 返回错误: %#v", data)
	}
	if !p.currentConfig().Enabled || p.currentConfig().CategoryTV != "剧集" {
		t.Errorf("动作保存未生效: %+v", p.currentConfig())
	}
	data = check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/state", Method: http.MethodGet}), true)
	if data["plugin_id"] != pluginID {
		t.Errorf("/state 数据错误: %#v", data)
	}
	data = check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/options", Method: http.MethodGet}), true)
	if _, ok := data["downloaders"]; !ok {
		t.Errorf("/options 缺少 downloaders: %#v", data)
	}
	check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/ping", Method: http.MethodGet}), true)
	check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/unknown", Method: http.MethodPost}), false)
	check(p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: []byte(`null`)}), false)
}

func TestProxyAndActionWhenHostNil(t *testing.T) {
	// 无宿主时仍应能返回默认配置与空下载器列表（不 panic）。
	p := NewPlugin()
	code, env := proxyJSON(t, p, http.MethodGet, "/state", "")
	if code != http.StatusOK || !env.Success {
		t.Fatalf("宿主为空时 GET /state 失败: %d %+v", code, env)
	}
	var data struct {
		Config      map[string]any `json:"config"`
		Downloaders []string       `json:"downloaders"`
	}
	_ = json.Unmarshal(env.Data, &data)
	if data.Config["interval"] != defaultInterval {
		t.Errorf("无宿主时应返回默认配置: %#v", data.Config)
	}
	if len(data.Downloaders) != 0 {
		t.Errorf("无宿主时下载器选项应为空: %#v", data.Downloaders)
	}
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: []byte(`{"enabled":true}`)})
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatal("无宿主时保存配置不应崩溃")
	}
	if !p.currentConfig().Enabled {
		t.Error("无宿主时内存配置仍应更新")
	}
}
