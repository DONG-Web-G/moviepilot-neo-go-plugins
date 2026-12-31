package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type refreshCall struct {
	req pluginsdk.MediaServerRefreshRequest
	err error
}

type fakeRefreshHost struct {
	mu           sync.Mutex
	servers      []pluginsdk.AnnualMediaServerOverview
	listErr      error
	listCalls    int
	listStarted  chan struct{}
	listRelease  chan struct{}
	refreshErrs  map[string]error
	calls        []refreshCall
	savedConfigs []map[string]any
	saveErr      error

	// 配置 CAS（ConfigGetWithRevision / ConfigSaveIfMatch）测试替身状态。
	config              map[string]any
	configRev           string
	configRevMissing    bool
	configConflictsLeft int    // >0 时前 N 次保存返回 412 冲突
	configConflictHook  func() // 冲突发生时在 fake 锁内执行，模拟其它入口并发写入
	saveCalls           int
	ifMatches           []string
}

func newFakeRefreshHost(servers ...pluginsdk.AnnualMediaServerOverview) *fakeRefreshHost {
	return &fakeRefreshHost{servers: servers, refreshErrs: map[string]error{}}
}

// seedConfig 把配置写入假宿主持久化存储（测试里模拟“插件当前配置即宿主已存配置”）。
func (f *fakeRefreshHost) seedConfig(cfg map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.config == nil {
		f.config = map[string]any{}
	}
	for k, v := range cfg {
		f.config[k] = v
	}
	if f.configRev == "" {
		f.configRev = "1"
	}
}

// ConfigGetWithRevision 模拟宿主 GET /host/v1/config：返回持久化配置与当前修订版本（X-Config-Revision）。
func (f *fakeRefreshHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rev := ""
	if !f.configRevMissing {
		rev = f.configRev
		if rev == "" {
			rev = "1"
		}
	}
	out := map[string]any{}
	for k, v := range f.config {
		out[k] = v
	}
	return out, rev, nil
}

// ConfigSaveIfMatch 模拟宿主 PUT /host/v1/config 的 If-Match CAS：修订版本不匹配时返回 412 冲突，
// 与真实宿主一样绝不退化为无条件覆盖；成功时推进修订版本并持久化整表。
func (f *fakeRefreshHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalls++
	f.ifMatches = append(f.ifMatches, ifMatch)
	if f.saveErr != nil {
		return "", f.saveErr
	}
	rev := f.configRev
	if rev == "" {
		rev = "1"
	}
	if f.configConflictsLeft > 0 {
		f.configConflictsLeft--
		if f.configConflictHook != nil {
			f.configConflictHook()
		}
		return "", &pluginsdk.ConfigConflictError{
			StatusCode: http.StatusPreconditionFailed, CurrentRevision: "moved", Message: "插件配置版本冲突，请重新读取最新配置后再保存",
		}
	}
	if strings.TrimSpace(ifMatch) != rev {
		return "", &pluginsdk.ConfigConflictError{
			StatusCode: http.StatusPreconditionFailed, CurrentRevision: rev, Message: "插件配置版本冲突，请重新读取最新配置后再保存",
		}
	}
	copied := map[string]any{}
	for k, v := range cfg {
		copied[k] = v
	}
	f.savedConfigs = append(f.savedConfigs, copied)
	f.config = copied
	f.configRev = rev + ".next"
	return f.configRev, nil
}

func (f *fakeRefreshHost) RefreshMediaServer(_ context.Context, req pluginsdk.MediaServerRefreshRequest) (*pluginsdk.MediaServerRefreshResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, refreshCall{req: req, err: f.refreshErrs[req.Server]})
	if err := f.refreshErrs[req.Server]; err != nil {
		return nil, err
	}
	return &pluginsdk.MediaServerRefreshResponse{Success: true, Server: req.Server, Mode: req.Mode, Message: "ok"}, nil
}

func (f *fakeRefreshHost) ListAnnualMediaServers(ctx context.Context) ([]pluginsdk.AnnualMediaServerOverview, error) {
	f.mu.Lock()
	f.listCalls++
	started := f.listStarted
	release := f.listRelease
	listErr := f.listErr
	servers := append([]pluginsdk.AnnualMediaServerOverview(nil), f.servers...)
	f.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if listErr != nil {
		return nil, listErr
	}
	return servers, nil
}

func (f *fakeRefreshHost) callsSnapshot() []refreshCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]refreshCall(nil), f.calls...)
}

func (f *fakeRefreshHost) listCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeRefreshHost) savedSnapshot() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, 0, len(f.savedConfigs))
	for _, c := range f.savedConfigs {
		out = append(out, c)
	}
	return out
}

// newTestPlugin 直接注入宿主与配置，避免依赖 *pluginsdk.HostClient。
func newTestPlugin(host hostAPI, cfg Config) *Plugin {
	p := NewPlugin()
	// 上游 1.3.3 仅刷新 mediaservers 中选中的服务器；旧测试未显式指定时默认选中三个常用测试实例，
	// 传非 nil 空切片 []string{} 则测试“空选择不刷新任何服务器”。
	if cfg.MediaServers == nil {
		cfg.MediaServers = []string{"Emby-A", "Jellyfin-B", "Plex-C"}
	}
	// 真实宿主下插件运行态配置即宿主持久化配置：同步到假宿主，作为配置 CAS 保存的读取基线。
	if seeder, ok := host.(interface{ seedConfig(map[string]any) }); ok {
		seeder.seedConfig(cfg.ToMap())
	}
	p.host = host
	p.cfg = cfg
	return p
}

// waitRefreshIdle 等待由 OnEvent / 配置变更 / Stop 派发的异步刷新任务全部结束（测试确定性用）。
func waitRefreshIdle(t *testing.T, p *Plugin) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.refreshWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("等待异步刷新任务超时")
	}
}

// fireEvent 投递事件并等待异步刷新任务结束：宿主 /_internal/event 投递本身 2s 即返回，
// 刷新工作在插件进程内异步完成（见 TestOnEventDoesNotBlockOnSlowRefresh）。
func fireEvent(t *testing.T, p *Plugin, ev pluginsdk.PluginEvent) {
	t.Helper()
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitRefreshIdle(t, p)
}

func transferEvent(payload map[string]any) pluginsdk.PluginEvent {
	return pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}
}

func basePayload() map[string]any {
	return map[string]any{
		"transfer_id": 108,
		"title":       "星际穿越",
		"year":        "2014",
		"media_type":  "电影",
		"success":     true,
		"src_path":    "/downloads/Interstellar.mkv",
		"dest_path":   "/media/电影/星际穿越 (2014)/星际穿越.mkv",
		"cloud_path":  "/115/电影/星际穿越 (2014)/星际穿越.mkv",
		"strm_path":   "/strm/电影/星际穿越 (2014)/星际穿越.strm",
	}
}

func TestInitParsesConfigAndFallsBackOnInvalid(t *testing.T) {
	p := NewPlugin()
	resp, err := p.Init(context.Background(), nil, pluginsdk.InitRequest{Config: map[string]any{"enabled": true, "delay": "3.5"}})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if resp == nil || !resp.OK || !resp.Enabled {
		t.Fatalf("InitResponse 错误: %+v", resp)
	}
	if got := p.configMap(); got["enabled"] != true || got["delay"] != 3.5 {
		t.Fatalf("配置未生效: %+v", got)
	}
	enabled, nav, crons := p.RuntimeStatus(context.Background())
	if !enabled || len(nav) != 0 || len(crons) != 0 {
		t.Fatalf("RuntimeStatus 错误: %v %v %v", enabled, nav, crons)
	}

	p2 := NewPlugin()
	resp2, err := p2.Init(context.Background(), nil, pluginsdk.InitRequest{Config: map[string]any{"enabled": "bad"}})
	if err != nil {
		t.Fatalf("Init 非法配置应回退默认值: %v", err)
	}
	if resp2.Enabled {
		t.Fatalf("非法配置不应启用插件: %+v", resp2)
	}
	if got := p2.configMap(); got["enabled"] != false || got["delay"] != float64(0) {
		t.Fatalf("非法配置回退错误: %+v", got)
	}
}

func TestOnEventRefreshesEmbyPlexByPathAndJellyfinRoot(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-Disabled", Type: "emby", Enabled: false},
		pluginsdk.AnnualMediaServerOverview{Name: "Ugreen", Type: "ugreen", Enabled: true},
	)
	p := newTestPlugin(host, Config{Enabled: true})
	fireEvent(t, p, transferEvent(basePayload()))
	calls := host.callsSnapshot()
	if len(calls) != 3 {
		t.Fatalf("应刷新 3 个已启用且受支持的媒体服，实际 %d: %+v", len(calls), calls)
	}
	if call := calls[0]; call.req.Server != "Emby-A" || call.req.Mode != pluginsdk.RefreshModeByPath ||
		call.req.Path != "/strm/电影/星际穿越 (2014)/星际穿越.strm" || call.req.MediaType != "电影" {
		t.Fatalf("Emby 刷新调用错误: %+v", call.req)
	}
	if call := calls[1]; call.req.Server != "Jellyfin-B" || call.req.Mode != pluginsdk.RefreshModeLibrary || call.req.Path != "" {
		t.Fatalf("Jellyfin 应触发根库刷新: %+v", call.req)
	}
	if call := calls[2]; call.req.Server != "Plex-C" || call.req.Mode != pluginsdk.RefreshModeByPath ||
		call.req.Path != "/strm/电影/星际穿越 (2014)/星际穿越.strm" {
		t.Fatalf("Plex 刷新调用错误: %+v", call.req)
	}
}

func TestOnEventTargetPathFallsBackFromStrmToDestToCloud(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{name: "dest when strm empty", mutate: func(m map[string]any) { delete(m, "strm_path") }, want: "/media/电影/星际穿越 (2014)/星际穿越.mkv"},
		{name: "cloud when strm and dest empty", mutate: func(m map[string]any) { delete(m, "strm_path"); delete(m, "dest_path") }, want: "/115/电影/星际穿越 (2014)/星际穿越.mkv"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
			p := newTestPlugin(host, Config{Enabled: true})
			payload := basePayload()
			tc.mutate(payload)
			fireEvent(t, p, transferEvent(payload))
			calls := host.callsSnapshot()
			if len(calls) != 1 || calls[0].req.Path != tc.want {
				t.Fatalf("刷新目标路径错误: calls=%+v want=%q", calls, tc.want)
			}
		})
	}

	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	p := newTestPlugin(host, Config{Enabled: true})
	payload := basePayload()
	delete(payload, "strm_path")
	delete(payload, "dest_path")
	delete(payload, "cloud_path")
	fireEvent(t, p, transferEvent(payload))
	if len(host.callsSnapshot()) != 0 {
		t.Fatalf("无刷新路径时不应调用刷新: %+v", host.callsSnapshot())
	}
}

func TestOnEventSkipsDisabledFailedAndUnexpectedEvents(t *testing.T) {
	servers := []pluginsdk.AnnualMediaServerOverview{{Name: "Emby-A", Type: "emby", Enabled: true}}
	mk := func(cfg Config, ev pluginsdk.PluginEvent) int {
		host := newFakeRefreshHost(servers...)
		p := newTestPlugin(host, cfg)
		fireEvent(t, p, ev)
		return len(host.callsSnapshot())
	}

	if n := mk(Config{Enabled: false}, transferEvent(basePayload())); n != 0 {
		t.Fatalf("禁用时不应刷新: %d", n)
	}
	failed := basePayload()
	failed["success"] = false
	if n := mk(Config{Enabled: true}, transferEvent(failed)); n != 0 {
		t.Fatalf("失败事件不应刷新: %d", n)
	}
	if n := mk(Config{Enabled: true}, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: basePayload()}); n != 0 {
		t.Fatalf("非 transfer.complete 事件不应刷新: %d", n)
	}
	missingSuccess := basePayload()
	delete(missingSuccess, "success")
	if n := mk(Config{Enabled: true}, transferEvent(missingSuccess)); n != 1 {
		t.Fatalf("旧载荷缺失 success 字段时应按成功处理: %d", n)
	}
}

func TestOnEventDelayDefersRefresh(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	p := newTestPlugin(host, Config{Enabled: true, Delay: 0.05})
	fireEvent(t, p, transferEvent(basePayload()))
	if n := len(host.callsSnapshot()); n != 0 {
		t.Fatalf("延迟刷新不应立即执行: %d", n)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(host.callsSnapshot()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	calls := host.callsSnapshot()
	if len(calls) != 1 || calls[0].req.Server != "Emby-A" {
		t.Fatalf("延迟刷新未执行或参数错误: %+v", calls)
	}
}

func TestStopFlushesPendingDelayedRefresh(t *testing.T) {
	// 上游 1.3.3 stop_service 把 _end_time 置 0（未清空 _pending_items），放弃等待并立即刷新剩余批次。
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	p := newTestPlugin(host, Config{Enabled: true, Delay: 30, MediaServers: []string{"Emby-A"}})
	fireEvent(t, p, transferEvent(basePayload()))
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(host.callsSnapshot()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	calls := host.callsSnapshot()
	if len(calls) != 1 || calls[0].req.Server != "Emby-A" {
		t.Fatalf("Stop 应立即刷新 pending 批次一次: %+v", calls)
	}
	// 稍后原 30s 定时器不会再次触发。
	time.Sleep(50 * time.Millisecond)
	if n := len(host.callsSnapshot()); n != 1 {
		t.Fatalf("Stop 后不应有重复延迟刷新: %d", n)
	}
}

func TestRefreshSkipsBatchWhenListFailsWithoutCache(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host.listErr = context.DeadlineExceeded
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})
	fireEvent(t, p, transferEvent(basePayload()))
	if calls := host.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("无缓存且列表读取失败时不应盲刷路径: %+v", calls)
	}
}

func TestRefreshNoEnabledServersSkips(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-Disabled", Type: "emby", Enabled: false},
		pluginsdk.AnnualMediaServerOverview{Name: "Ugreen", Type: "ugreen", Enabled: true},
	)
	p := newTestPlugin(host, Config{Enabled: true})
	fireEvent(t, p, transferEvent(basePayload()))
	if n := len(host.callsSnapshot()); n != 0 {
		t.Fatalf("无启用的 Emby/Jellyfin/Plex 时不应刷新: %d", n)
	}
}

func TestRefreshPartialFailureStillTriesOtherServers(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
	)
	host.refreshErrs["Emby-A"] = context.DeadlineExceeded
	p := newTestPlugin(host, Config{Enabled: true})
	fireEvent(t, p, transferEvent(basePayload()))
	calls := host.callsSnapshot()
	if len(calls) != 2 {
		t.Fatalf("单个媒体服失败后仍应尝试其他媒体服: %+v", calls)
	}
	if calls[0].req.Server != "Emby-A" || calls[1].req.Server != "Jellyfin-B" {
		t.Fatalf("刷新顺序错误: %+v", calls)
	}
}

func TestHandleActionConfigAndState(t *testing.T) {
	host := newFakeRefreshHost()
	p := newTestPlugin(host, Config{Enabled: false})

	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/config"})
	var out struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("解析 GET /config 响应失败: %v", err)
	}
	if !out.Success || out.Data["enabled"] != false || out.Data["delay"] != float64(0) {
		t.Fatalf("GET /config 响应错误: %+v", out)
	}

	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/config", Body: []byte(`{"enabled":true,"delay":9}`),
	})
	out = struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}{}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("解析 POST /config 响应失败: %v", err)
	}
	if !out.Success {
		t.Fatalf("POST /config 应成功: %s", out.Message)
	}
	saved := host.savedSnapshot()
	if len(saved) != 1 || saved[0]["enabled"] != true || saved[0]["delay"] != float64(9) {
		t.Fatalf("未向宿主保存配置: %+v", saved)
	}
	if got := p.configMap(); got["enabled"] != true || got["delay"] != float64(9) {
		t.Fatalf("保存后内存配置未更新: %+v", got)
	}

	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/config", Body: []byte(`{"enabled":true,"delay":-3}`),
	})
	out = struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}{}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("解析非法配置响应失败: %v", err)
	}
	if out.Success {
		t.Fatalf("非法延迟应被拒绝: %+v", out)
	}
	if len(host.savedSnapshot()) != 1 {
		t.Fatalf("非法配置不应调用 ConfigSave: %+v", host.savedSnapshot())
	}

	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/state"})
	if err := json.Unmarshal(resp.Body, &out); err != nil || !out.Success {
		t.Fatalf("GET /state 失败: %v %+v", err, out)
	}
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/unknown"})
	if err := json.Unmarshal(resp.Body, &out); err != nil || out.Success {
		t.Fatalf("未知动作应失败: %v %+v", err, out)
	}
}

func TestHandleActionReportsHostSaveError(t *testing.T) {
	host := newFakeRefreshHost()
	host.saveErr = context.DeadlineExceeded
	p := newTestPlugin(host, Config{Enabled: false})
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/config", Body: []byte(`{"enabled":true,"delay":2}`),
	})
	var out struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if out.Success || !strings.Contains(out.Message, "保存配置失败") {
		t.Fatalf("宿主保存失败应返回错误: %+v", out)
	}
	if got := p.configMap(); got["enabled"] != false || got["delay"] != float64(0) {
		t.Fatalf("宿主保存失败不应更新内存配置: %+v", got)
	}
}

func TestServeProxyHTTPConfigRoutes(t *testing.T) {
	host := newFakeRefreshHost()
	p := newTestPlugin(host, Config{Enabled: true, Delay: 7})

	req := httptest.NewRequest(http.MethodGet, "/state", nil)
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /state 状态码错误: %d", rec.Code)
	}
	var out struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.Success {
		t.Fatalf("GET /state 响应错误: %v %+v", err, out)
	}
	if out.Data["enabled"] != true || out.Data["delay"] != float64(7) {
		t.Fatalf("GET /state 数据错误: %+v", out.Data)
	}

	req = httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`{"enabled":false,"delay":0}`))
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /config 状态码错误: %d %s", rec.Code, rec.Body.String())
	}
	if got := p.configMap(); got["enabled"] != false || got["delay"] != float64(0) {
		t.Fatalf("POST /config 未生效: %+v", got)
	}

	req = httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`{"delay":"bad"}`))
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 值应返回 400: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`not-json`))
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应返回 400: %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/ping", nil)
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), pluginVersion) {
		t.Fatalf("GET /ping 响应错误: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/nope", nil)
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知路径应返回 404: %d", rec.Code)
	}
}

func TestEventHelpers(t *testing.T) {
	if !eventSuccess(nil) || !eventSuccess(map[string]any{}) {
		t.Fatal("缺失 success 字段应视为成功")
	}
	if eventSuccess(map[string]any{"success": false}) || eventSuccess(map[string]any{"success": "false"}) {
		t.Fatal("success=false 应视为失败")
	}
	data := pluginsdk.TransferCompleteEventData{StrmPath: " /a.strm ", DestPath: "/b.mkv"}
	if got := refreshTargetPath(data); got != "/a.strm" {
		t.Fatalf("刷新目标应优先 STRM: %q", got)
	}
	data = pluginsdk.TransferCompleteEventData{DestPath: "/b.mkv", CloudPath: "/c.mkv"}
	if got := refreshTargetPath(data); got != "/b.mkv" {
		t.Fatalf("刷新目标应回退 dest: %q", got)
	}
	data = pluginsdk.TransferCompleteEventData{CloudPath: "/c.mkv"}
	if got := refreshTargetPath(data); got != "/c.mkv" {
		t.Fatalf("刷新目标应回退 cloud: %q", got)
	}
	if got := refreshTargetPath(pluginsdk.TransferCompleteEventData{}); got != "" {
		t.Fatalf("无路径应返回空: %q", got)
	}
}
