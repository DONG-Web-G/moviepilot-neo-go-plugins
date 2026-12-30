package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	testInstanceID = "11111111-1111-4111-8111-111111111111"
	testAPIKey     = "fc_test_api_key_abcdefghijklmnopqrstuvwxyz"
	testMPAPIKey   = "mp_test_apikey_abcdefghijklmnopqrstuvwxyz"
)

// kvWriteRecord 记录一次 KVSet 的写入，用于验证并发场景下的落盘顺序。
type kvWriteRecord struct {
	Key   string
	Value string
}

// fakeHost 实现 hostAPI 的最小内存版本（含 v1.0.17 的 ListSiteUserData 与能力探测）。
type fakeHost struct {
	mu              sync.Mutex
	kv              map[string]json.RawMessage
	kvWrites        []kvWriteRecord
	kvSetHook       func(key string)
	config          map[string]any
	configSaves     []map[string]any
	netRequests     []pluginsdk.NetFetchRequest
	netHandler      func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	messages        []pluginsdk.NotifyMessageRequest
	messageErr      error
	siteUserData    *pluginsdk.SiteUserDataResponse
	siteUserDataErr error
	caps            *pluginsdk.HostCapabilitiesResponse
	capErr          error
	kvErrors        map[string]error
	messageCalls    int
	kvGets          int
	capsCalls       int
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		kv:       map[string]json.RawMessage{},
		config:   map[string]any{},
		kvErrors: map[string]error{},
		caps: &pluginsdk.HostCapabilitiesResponse{
			CoreVersion: "1.0.17",
			APIVersion:  1,
			Features: []string{
				pluginsdk.HostFeatureSiteUserData,
				pluginsdk.HostFeaturePublicRoutes,
				pluginsdk.HostFeatureNetFetchPut,
				pluginsdk.HostFeatureNetFetchNoRedirect,
				pluginsdk.HostFeatureNetFetchResponseHeaders,
			},
			GrantedPermissions: []string{pluginsdk.PermSiteUserDataRead, pluginsdk.PermPublicRoute},
			PublicRoutePrefix:  pluginsdk.PublicRoutePathPrefix,
		},
	}
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kvGets++
	if err := f.kvErrors[key]; err != nil {
		return false, err
	}
	raw, ok := f.kv[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (f *fakeHost) KVSet(_ context.Context, key string, value any) error {
	f.mu.Lock()
	hook := f.kvSetHook
	f.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.kvErrors[key]; err != nil {
		return err
	}
	if value == nil {
		f.kv[key] = json.RawMessage("null")
		f.kvWrites = append(f.kvWrites, kvWriteRecord{Key: key, Value: "null"})
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.kv[key] = raw
	f.kvWrites = append(f.kvWrites, kvWriteRecord{Key: key, Value: string(raw)})
	return nil
}

func (f *fakeHost) setKVSetHook(hook func(key string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kvSetHook = hook
}

func (f *fakeHost) kvWritesCopy(key string) []kvWriteRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]kvWriteRecord, 0, len(f.kvWrites))
	for _, item := range f.kvWrites {
		if item.Key == key {
			out = append(out, item)
		}
	}
	return out
}

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.config = cloneJSONMap(cfg)
	f.configSaves = append(f.configSaves, cloneJSONMap(cfg))
	return nil
}

func (f *fakeHost) ConfigGetWithRevision(_ context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneJSONMap(f.config), fmt.Sprintf(`"%d"`, len(f.configSaves)+1), nil
}

func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := fmt.Sprintf(`"%d"`, len(f.configSaves)+1)
	if strings.TrimSpace(ifMatch) != want {
		return "", &pluginsdk.ConfigConflictError{StatusCode: 412}
	}
	f.config = cloneJSONMap(cfg)
	f.configSaves = append(f.configSaves, cloneJSONMap(cfg))
	return fmt.Sprintf(`"%d"`, len(f.configSaves)+1), nil
}

func (f *fakeHost) NetFetch(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
	f.mu.Lock()
	copied := req
	if req.Headers != nil {
		copied.Headers = make(map[string]string, len(req.Headers))
		for k, v := range req.Headers {
			copied.Headers[k] = v
		}
	}
	f.netRequests = append(f.netRequests, copied)
	handler := f.netHandler
	f.mu.Unlock()
	if handler == nil {
		return nil, fmt.Errorf("unexpected net fetch: %s %s", req.Method, req.URL)
	}
	return handler(ctx, req)
}

func (f *fakeHost) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messageCalls++
	if f.messageErr != nil {
		return nil, f.messageErr
	}
	f.messages = append(f.messages, req)
	return &pluginsdk.NotifySendResponse{Success: true, Message: "ok"}, nil
}

func (f *fakeHost) GetHostCapabilities(_ context.Context) (*pluginsdk.HostCapabilitiesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capsCalls++
	if f.capErr != nil {
		return nil, f.capErr
	}
	return f.caps, nil
}

func (f *fakeHost) ListSiteUserData(_ context.Context) (*pluginsdk.SiteUserDataResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.siteUserDataErr != nil {
		return nil, f.siteUserDataErr
	}
	if f.siteUserData == nil {
		return &pluginsdk.SiteUserDataResponse{Ready: false, Items: []pluginsdk.SiteUserDataItem{}}, nil
	}
	out := *f.siteUserData
	out.Items = append([]pluginsdk.SiteUserDataItem{}, f.siteUserData.Items...)
	return &out, nil
}

// setGrantedPermissions 替换能力探测返回的已授权权限快照（用于模拟授权撤销/恢复）。
func (f *fakeHost) setGrantedPermissions(perms []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.caps == nil {
		f.caps = &pluginsdk.HostCapabilitiesResponse{CoreVersion: "1.0.17", APIVersion: 1}
	}
	cp := *f.caps
	cp.GrantedPermissions = append([]string(nil), perms...)
	f.caps = &cp
}

// setSiteUserData 设置 ListSiteUserData 的强类型响应（nil 表示未就绪空统计）。
func (f *fakeHost) setSiteUserData(resp *pluginsdk.SiteUserDataResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if resp == nil {
		f.siteUserData = nil
		return
	}
	cp := *resp
	cp.Items = append([]pluginsdk.SiteUserDataItem{}, resp.Items...)
	f.siteUserData = &cp
}

func (f *fakeHost) setNetHandler(h func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.netHandler = h
}

func (f *fakeHost) netRequestsCopy() []pluginsdk.NetFetchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]pluginsdk.NetFetchRequest, len(f.netRequests))
	copy(out, f.netRequests)
	return out
}

func (f *fakeHost) messagesCopy() []pluginsdk.NotifyMessageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]pluginsdk.NotifyMessageRequest, len(f.messages))
	copy(out, f.messages)
	return out
}

func (f *fakeHost) kvValue(key string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.kv[key]
	if !ok || string(raw) == "null" {
		return "", false
	}
	return string(raw), true
}

func (f *fakeHost) configSavesCopy() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, len(f.configSaves))
	copy(out, f.configSaves)
	return out
}

// hostCallCounts 返回 KV 读取、KV 写入、能力探测与配置回写次数快照，
// 用于验证 #563 收敛 Init 不产生重复 IO/落盘。
func (f *fakeHost) hostCallCounts() (kvGets, kvWrites, capsCalls, configSaves int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kvGets, len(f.kvWrites), f.capsCalls, len(f.configSaves)
}

func jsonFetchResponse(status int, payload any) *pluginsdk.NetFetchResponse {
	body := ""
	if payload != nil {
		raw, _ := json.Marshal(payload)
		body = string(raw)
	}
	return &pluginsdk.NetFetchResponse{StatusCode: status, ContentType: "application/json", Body: body, Headers: map[string]string{}}
}

// newTestPlugin 构造一个使用固定时间、固定实例、零随机抖动的插件实例。
func newTestPlugin(t *testing.T, host hostAPI, cfg map[string]any) *Plugin {
	t.Helper()
	p := NewPlugin()
	p.loc = time.UTC
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	p.randFloat = func() float64 { return 0 }
	p.apiBaseOverride = "https://fengchao.test"
	p.signinJitterMax = 0
	p.infoJitterMax = 0
	p.manualDelay = 20 * time.Millisecond
	// 通知 Webhook 配置同步使用较长延迟，避免后台自动任务干扰单测；需要时测试直接调用 syncNotificationWebhook。
	p.webhookSyncDelay = 30 * time.Minute
	if cfg == nil {
		cfg = testConfigMap()
	}
	if host == nil {
		host = newFakeHost()
	}
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		PluginID:         pluginID,
		StorageNamespace: pluginID,
		CoreVersion:      "1.0.17",
		Config:           cfg,
	})
	if err != nil {
		t.Fatalf("init plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background()) })
	return p
}

func testConfigMap() map[string]any {
	m := DefaultConfig().ToMap()
	m["instance_id"] = testInstanceID
	return m
}

func cfgWith(overrides map[string]any) map[string]any {
	m := testConfigMap()
	for k, v := range overrides {
		m[k] = v
	}
	return m
}

// forumRouter 是基于路径/方法的内存论坛 API 模拟器。
type forumRouter struct {
	mu       sync.Mutex
	requests []pluginsdk.NetFetchRequest
	routes   map[string]func(req pluginsdk.NetFetchRequest) (int, map[string]string, string)
}

func newForumRouter() *forumRouter {
	return &forumRouter{routes: map[string]func(req pluginsdk.NetFetchRequest) (int, map[string]string, string){}}
}

func (f *forumRouter) on(method, path string, status int, payload any) {
	f.onWithHeaders(method, path, status, nil, payload)
}

func (f *forumRouter) onWithHeaders(method, path string, status int, headers map[string]string, payload any) {
	body := ""
	if payload != nil {
		switch v := payload.(type) {
		case string:
			body = v
		default:
			raw, _ := json.Marshal(payload)
			body = string(raw)
		}
	}
	f.mu.Lock()
	f.routes[method+" "+path] = func(pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		return status, headers, body
	}
	f.mu.Unlock()
}

func (f *forumRouter) onFunc(method, path string, fn func(req pluginsdk.NetFetchRequest) (int, map[string]string, string)) {
	f.mu.Lock()
	f.routes[method+" "+path] = fn
	f.mu.Unlock()
}

func (f *forumRouter) handler() func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
	return func(_ context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		f.mu.Lock()
		f.requests = append(f.requests, req)
		path := strings.TrimPrefix(req.URL, "https://fengchao.test")
		if strings.HasPrefix(req.URL, "http://") || strings.Contains(req.URL, "127.0.0.1") {
			path = req.URL
		}
		fn := f.routes[req.Method+" "+path]
		f.mu.Unlock()
		if fn == nil {
			return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL)
		}
		status, headers, body := fn(req)
		if headers == nil {
			headers = map[string]string{}
		}
		return &pluginsdk.NetFetchResponse{StatusCode: status, Headers: headers, Body: body, ContentType: headers["Content-Type"]}, nil
	}
}

func (f *forumRouter) requestsCopy() []pluginsdk.NetFetchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]pluginsdk.NetFetchRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *forumRouter) paths() []string {
	out := []string{}
	for _, r := range f.requestsCopy() {
		out = append(out, r.Method+" "+strings.TrimPrefix(r.URL, "https://fengchao.test"))
	}
	return out
}

func decodeMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode json %q: %v", raw, err)
	}
	return out
}

func mustContain(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("expected to contain %q\ngot: %s", want, got)
	}
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
