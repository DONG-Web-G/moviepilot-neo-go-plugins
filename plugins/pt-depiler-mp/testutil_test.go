package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// fakeHost 是 hostAPI 的内存实现，用于测试 Init/状态装配/KV/配置保存。
type fakeHost struct {
	mu sync.Mutex

	sites         []pluginsdk.SiteSummary
	userData      *pluginsdk.SiteUserDataResponse
	listSitesErr  error
	listUserErr   error
	configSaveErr error

	// 配置 CAS（ConfigGetWithRevision / ConfigSaveIfMatch）模拟状态：
	// configLive 为宿主最新落盘配置（为空时等价于尚未保存过任何键）；configRev 每次成功保存递增；
	// configConflicts 为接下来要模拟的 412 冲突次数；configOmitRev 模拟宿主未返回修订版本。
	configLive      map[string]any
	configRev       int
	configGetErr    error
	configGetCalls  int
	configConflicts int
	configOmitRev   bool

	kv          map[string]string
	configSaves []map[string]any
}

func newFakeHost() *fakeHost {
	return &fakeHost{kv: map[string]string{}}
}

func (f *fakeHost) ListSites(context.Context) ([]pluginsdk.SiteSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listSitesErr != nil {
		return nil, f.listSitesErr
	}
	out := make([]pluginsdk.SiteSummary, len(f.sites))
	copy(out, f.sites)
	return out, nil
}

func (f *fakeHost) ListSiteUserData(context.Context) (*pluginsdk.SiteUserDataResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listUserErr != nil {
		return nil, f.listUserErr
	}
	if f.userData == nil {
		return &pluginsdk.SiteUserDataResponse{Ready: false, Items: []pluginsdk.SiteUserDataItem{}}, nil
	}
	out := *f.userData
	out.Items = append([]pluginsdk.SiteUserDataItem(nil), f.userData.Items...)
	return &out, nil
}

func (f *fakeHost) ConfigGetWithRevision(_ context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configGetCalls++
	if f.configGetErr != nil {
		return nil, "", f.configGetErr
	}
	out := make(map[string]any, len(f.configLive))
	for k, v := range f.configLive {
		out[k] = v
	}
	if f.configOmitRev {
		return out, "", nil
	}
	if f.configConflicts > 0 {
		f.configConflicts--
		return out, "stale-rev", nil
	}
	return out, fmt.Sprintf("rev-%d", f.configRev), nil
}

func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configSaveErr != nil {
		return "", f.configSaveErr
	}
	if strings.TrimSpace(ifMatch) != fmt.Sprintf("rev-%d", f.configRev) {
		return "", fmt.Errorf("config revision conflict: %w", pluginsdk.ErrConfigConflict)
	}
	clone := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if list, ok := v.([]string); ok {
			clone[k] = append([]string(nil), list...)
			continue
		}
		clone[k] = v
	}
	f.configSaves = append(f.configSaves, clone)
	f.configLive = clone
	f.configRev++
	return fmt.Sprintf("rev-%d", f.configRev), nil
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.kv[key]
	if !ok {
		return false, nil
	}
	switch out := dst.(type) {
	case *string:
		*out = raw
		return true, nil
	case *map[string]any:
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return false, err
		}
		*out = m
		return true, nil
	default:
		return false, nil
	}
}

func (f *fakeHost) KVSet(_ context.Context, key string, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := value.(string); ok {
		f.kv[key] = s
		return nil
	}
	raw, _ := json.Marshal(value)
	f.kv[key] = string(raw)
	return nil
}

func (f *fakeHost) KVDelete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kv, key)
	return nil
}

func (f *fakeHost) kvValue(key string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[key]
	return v, ok
}

func fixedNow() time.Time {
	return time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
}

func newTestPlugin(host hostAPI) *Plugin {
	p := NewPlugin()
	p.now = fixedNow
	p.host = host
	p.repo = NewRuleRepository("")
	p.overlayRulesDir = ""
	return p
}

func siteSummary(id int64, name, domain string, enabled bool) pluginsdk.SiteSummary {
	return pluginsdk.SiteSummary{ID: id, Name: name, Domain: domain, Enabled: enabled}
}

func userItem(siteID int64, name string, level string, joinAt string, upload, download int64, ratio, bonus float64, seeding, leeching int, seedingSize int64, day, tm string) pluginsdk.SiteUserDataItem {
	return pluginsdk.SiteUserDataItem{
		SiteID: siteID, Name: name, Domain: name + ".example.com",
		UserLevel: level, JoinAt: joinAt,
		Upload: upload, Download: download, Ratio: ratio, Bonus: bonus,
		Seeding: seeding, Leeching: leeching, SeedingSize: seedingSize,
		UpdatedDay: day, UpdatedTime: tm,
	}
}

func boolPtr(v bool) *bool { return &v }
