package main

import (
	"context"
	"encoding/json"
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

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configSaveErr != nil {
		return f.configSaveErr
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
	return nil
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
