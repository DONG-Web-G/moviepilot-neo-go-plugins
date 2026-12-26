package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// fakeHost 是 hostAPI 的内存实现，记录所有宿主调用并按用例注入结果。
type fakeHost struct {
	mu sync.Mutex

	kv          map[string][]byte
	kvGetErr    error
	kvSetErr    error
	kvDeleteErr error

	savedConfig map[string]any
	saveCount   int
	saveErr     error

	fetchFn   func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	notifyFn  func(req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
	tmdbFn    func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
	caps      *pluginsdk.HostCapabilitiesResponse
	capsErr   error
	capsCalls int

	fetches  []pluginsdk.NetFetchRequest
	notifies []pluginsdk.NotifyMessageRequest
}

func newFakeHost() *fakeHost {
	return &fakeHost{kv: map[string][]byte{}}
}

func defaultCaps() *pluginsdk.HostCapabilitiesResponse {
	return &pluginsdk.HostCapabilitiesResponse{
		CoreVersion: "v2.0.0-go",
		APIVersion:  1,
		Features: []string{
			pluginsdk.HostFeatureNetFetch,
			pluginsdk.HostFeatureCapabilitiesEndpoint,
		},
		GrantedPermissions: []string{
			pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite, pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
			pluginsdk.PermNotifyRead, pluginsdk.PermNotifySend, pluginsdk.PermMetadataRead,
		},
	}
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kvGetErr != nil {
		return false, f.kvGetErr
	}
	raw, ok := f.kv[key]
	if !ok {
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
	defer f.mu.Unlock()
	if f.kvSetErr != nil {
		return f.kvSetErr
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.kv[key] = raw
	return nil
}

func (f *fakeHost) KVDelete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kvDeleteErr != nil {
		return f.kvDeleteErr
	}
	delete(f.kv, key)
	return nil
}

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saveCount++
	f.savedConfig = cfg
	return nil
}

func (f *fakeHost) NetFetch(_ context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
	f.mu.Lock()
	f.fetches = append(f.fetches, req)
	fn := f.fetchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"status":200,"data":true,"msg":"ok"}`}, nil
}

func (f *fakeHost) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	f.mu.Lock()
	f.notifies = append(f.notifies, req)
	fn := f.notifyFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return &pluginsdk.NotifySendResponse{Success: true, Delivered: 1}, nil
}

func (f *fakeHost) GetTMDBMetadata(_ context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
	f.mu.Lock()
	fn := f.tmdbFn
	f.mu.Unlock()
	if fn != nil {
		return fn(mediaType, tmdbID, language)
	}
	return nil, errors.New("no metadata")
}

func (f *fakeHost) GetHostCapabilities(_ context.Context) (*pluginsdk.HostCapabilitiesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capsCalls++
	if f.capsErr != nil {
		return nil, f.capsErr
	}
	if f.caps != nil {
		return f.caps, nil
	}
	return defaultCaps(), nil
}

func (f *fakeHost) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.fetches)
}

func (f *fakeHost) lastFetch() pluginsdk.NetFetchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fetches) == 0 {
		return pluginsdk.NetFetchRequest{}
	}
	return f.fetches[len(f.fetches)-1]
}

func (f *fakeHost) notifyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.notifies)
}

// fixedClock 返回可手动推进的时钟函数。
func fixedClock(t *testing.T) (now func() time.Time, advance func(d time.Duration)) {
	t.Helper()
	cur := time.Date(2026, 12, 26, 10, 0, 0, 0, time.Local)
	return func() time.Time { return cur }, func(d time.Duration) { cur = cur.Add(d) }
}

func mustConfig(t *testing.T, overrides map[string]any) Config {
	t.Helper()
	cfg, err := configFromMap(overrides)
	if err != nil {
		t.Fatalf("configFromMap(%v) 失败: %v", overrides, err)
	}
	return cfg
}

func baseOverrides() map[string]any {
	return map[string]any{
		"enabled":  true,
		"server":   "https://api.chuckfang.com",
		"nickname": "tester",
	}
}

// newReadyPlugin 构造一个已启用、已配置昵称、宿主能力完整的测试插件。
func newReadyPlugin(t *testing.T, overrides map[string]any, now func() time.Time) (*Plugin, *fakeHost) {
	t.Helper()
	ov := baseOverrides()
	for k, v := range overrides {
		ov[k] = v
	}
	cfg := mustConfig(t, ov)
	host := newFakeHost()
	p := newTestPlugin(host, cfg, now)
	p.capsKnown = true
	caps := defaultCaps()
	p.features = map[string]bool{}
	for _, f := range caps.Features {
		p.features[f] = true
	}
	p.granted = map[string]bool{}
	for _, g := range caps.GrantedPermissions {
		p.granted[g] = true
	}
	if err := p.store.Load(context.Background()); err != nil {
		t.Fatalf("store.Load 失败: %v", err)
	}
	return p, host
}

func okJSON(t *testing.T, resp *pluginsdk.ActionResponse) map[string]any {
	t.Helper()
	if resp == nil {
		t.Fatal("响应为 nil")
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v body=%s", err, string(resp.Body))
	}
	return out
}

func actionReq(action, method string, body any) *pluginsdk.ActionRequest {
	req := &pluginsdk.ActionRequest{Action: action, Method: method}
	if body != nil {
		switch b := body.(type) {
		case []byte:
			req.Body = b
		case string:
			req.Body = []byte(b)
		default:
			raw, _ := json.Marshal(body)
			req.Body = raw
		}
	}
	return req
}
