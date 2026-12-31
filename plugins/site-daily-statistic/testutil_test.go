package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const gib = int64(1024 * 1024 * 1024)

type fakeHost struct {
	mu sync.Mutex

	kv map[string]string

	sites    []pluginsdk.SiteSummary
	sitesErr error

	siteData    *pluginsdk.SiteUserDataResponse
	siteDataErr error

	savedConfigs []map[string]any
	messages     []pluginsdk.NotifyMessageRequest
	deletedKeys  []string
	sendResult   *pluginsdk.NotifySendResponse
	sendErr      error
	sendFn       func(req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
}

func newFakeHost() *fakeHost {
	return &fakeHost{kv: map[string]string{}}
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	raw, ok := f.kv[key]
	f.mu.Unlock()
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, err
	}
	return true, nil
}

func (f *fakeHost) KVSet(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.kv[key] = string(raw)
	f.mu.Unlock()
	return nil
}

func (f *fakeHost) KVDelete(_ context.Context, key string) error {
	f.mu.Lock()
	delete(f.kv, key)
	f.deletedKeys = append(f.deletedKeys, key)
	f.mu.Unlock()
	return nil
}

func (f *fakeHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]any{}
	if n := len(f.savedConfigs); n > 0 {
		for k, v := range f.savedConfigs[n-1] {
			out[k] = v
		}
	}
	return out, fmt.Sprintf("rev-%d", len(f.savedConfigs)+1), nil
}

func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	if strings.TrimSpace(ifMatch) == "" {
		return "", errors.New("ifMatch 不能为空")
	}
	raw, _ := json.Marshal(cfg)
	var copied map[string]any
	_ = json.Unmarshal(raw, &copied)
	f.mu.Lock()
	f.savedConfigs = append(f.savedConfigs, copied)
	rev := fmt.Sprintf("rev-%d", len(f.savedConfigs)+1)
	f.mu.Unlock()
	return rev, nil
}

func (f *fakeHost) ListSites(context.Context) ([]pluginsdk.SiteSummary, error) {
	if f.sitesErr != nil {
		return nil, f.sitesErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]pluginsdk.SiteSummary, len(f.sites))
	copy(out, f.sites)
	return out, nil
}

func (f *fakeHost) ListSiteUserData(context.Context) (*pluginsdk.SiteUserDataResponse, error) {
	if f.siteDataErr != nil {
		return nil, f.siteDataErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.siteData == nil {
		return &pluginsdk.SiteUserDataResponse{Ready: false, Items: []pluginsdk.SiteUserDataItem{}}, nil
	}
	out := &pluginsdk.SiteUserDataResponse{Ready: f.siteData.Ready, Items: append([]pluginsdk.SiteUserDataItem(nil), f.siteData.Items...)}
	return out, nil
}

func (f *fakeHost) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	f.mu.Lock()
	f.messages = append(f.messages, req)
	fn, res, err := f.sendFn, f.sendResult, f.sendErr
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	if res != nil || err != nil {
		return res, err
	}
	return &pluginsdk.NotifySendResponse{Success: true}, nil
}

func (f *fakeHost) setUserData(items ...pluginsdk.SiteUserDataItem) {
	f.mu.Lock()
	f.siteData = &pluginsdk.SiteUserDataResponse{Ready: len(items) > 0, Items: items}
	f.mu.Unlock()
}

func (f *fakeHost) titles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.messages))
	for _, m := range f.messages {
		out = append(out, m.Title)
	}
	return out
}

func (f *fakeHost) messagesSnapshot() []pluginsdk.NotifyMessageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.NotifyMessageRequest(nil), f.messages...)
}

func (f *fakeHost) clearMessages() {
	f.mu.Lock()
	f.messages = nil
	f.mu.Unlock()
}

func (f *fakeHost) savedConfigSnapshot() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.savedConfigs...)
}

func (f *fakeHost) getKV(key string, dst any) bool {
	raw, ok := f.kv[key]
	if !ok {
		return false
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false
	}
	return true
}

func testConfig() Config {
	cfg := defaultConfig()
	cfg.Enabled = true
	return cfg
}

func newFixture(t *testing.T, cfg Config, now time.Time) (*Plugin, *fakeHost) {
	t.Helper()
	host := newFakeHost()
	p := NewPlugin()
	p.host = host
	p.cfg = cfg
	p.now = func() time.Time { return now }
	p.onceDelay = 5 * time.Millisecond
	return p, host
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待条件超时（%s）", timeout)
}

func seedSiteData(t *testing.T, p *Plugin, date string, data map[string]SiteData) {
	t.Helper()
	if err := p.saveDay(context.Background(), date, data); err != nil {
		t.Fatalf("seed day %s: %v", date, err)
	}
}

var errFake = errors.New("fake host error")
