package main

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// sdsCASHost 在 fakeHost 之上注入配置版本冲突（412），并记录 CAS 读取/条件写入
// 与任何非法回退到无条件 ConfigSave 的调用。
type sdsCASHost struct {
	*fakeHost
	mu                 sync.Mutex
	conflictsLeft      int
	gets               int
	puts               int
	unconditionalCalls int
	lastIfMatch        string
}

func (h *sdsCASHost) ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error) {
	h.mu.Lock()
	h.gets++
	h.mu.Unlock()
	return h.fakeHost.ConfigGetWithRevision(ctx)
}

func (h *sdsCASHost) ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error) {
	h.mu.Lock()
	if h.conflictsLeft > 0 {
		h.conflictsLeft--
		h.mu.Unlock()
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed, CurrentRevision: "rev-other"}
	}
	h.puts++
	h.lastIfMatch = ifMatch
	h.mu.Unlock()
	return h.fakeHost.ConfigSaveIfMatch(ctx, cfg, ifMatch)
}

func (h *sdsCASHost) ConfigSave(context.Context, map[string]any) error {
	h.mu.Lock()
	h.unconditionalCalls++
	h.mu.Unlock()
	return errors.New("unconditional ConfigSave must never be called")
}

func (h *sdsCASHost) stats() (gets, puts, unconditional int, lastIfMatch string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gets, h.puts, h.unconditionalCalls, h.lastIfMatch
}

func TestR3SDSReadSaveConfigUsesCASWithRetryAndPreservesLiveExtras(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	base := newFakeHost()
	base.savedConfigs = []map[string]any{{"host_ext_key": "keep-live", "enabled": false}}
	h := &sdsCASHost{fakeHost: base, conflictsLeft: 1}
	p := NewPlugin()
	p.host = h
	p.now = func() time.Time { return now }
	p.cfg = defaultConfig()

	if err := p.saveConfig(context.Background(), map[string]any{
		"enabled": true, "cron": "0 3 * * *", "unknown_body_key": "ignored",
	}); err != nil {
		t.Fatalf("saveConfig with one CAS conflict should retry and succeed: %v", err)
	}
	gets, puts, unconditional, ifMatch := h.stats()
	if unconditional != 0 {
		t.Fatalf("saveConfig fell back to unconditional ConfigSave: %d", unconditional)
	}
	if gets != 2 || puts != 1 || strings.TrimSpace(ifMatch) == "" {
		t.Fatalf("want 2 CAS reads + 1 conditional write with If-Match, got gets=%d puts=%d ifMatch=%q", gets, puts, ifMatch)
	}
	saved := base.savedConfigSnapshot()
	last := saved[len(saved)-1]
	if last["host_ext_key"] != "keep-live" {
		t.Fatalf("CAS save dropped live host extension key: %+v", last)
	}
	if last["enabled"] != true || last["cron"] != "0 3 * * *" || last["onlyonce"] != false {
		t.Fatalf("CAS save mismatch: %+v", last)
	}
	if _, exists := last["unknown_body_key"]; exists {
		t.Fatalf("unknown request key must stay filtered out: %+v", last)
	}
}

func TestR3SDSReadSaveConfigExhaustedConflictDoesNotMutateMemory(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	base := newFakeHost()
	base.savedConfigs = []map[string]any{{"host_ext_key": "keep-live", "enabled": false}}
	h := &sdsCASHost{fakeHost: base, conflictsLeft: 10}
	p := NewPlugin()
	p.host = h
	p.now = func() time.Time { return now }
	p.cfg = defaultConfig()
	p.cfg.Cron = "0 3 * * *"

	err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "cron": "10 4 * * *"})
	if !pluginsdk.IsConfigConflict(err) {
		t.Fatalf("exhausted CAS conflict should surface conflict error, got %v", err)
	}
	gets, puts, unconditional, _ := h.stats()
	if unconditional != 0 || puts != 0 || gets != 3 {
		t.Fatalf("exhausted CAS must not blind-write: gets=%d puts=%d unconditional=%d", gets, puts, unconditional)
	}
	cfg := p.currentConfig()
	if cfg.Enabled || cfg.Cron != "0 3 * * *" {
		t.Fatalf("failed CAS save leaked uncommitted config into memory: %+v", cfg)
	}
	if len(base.savedConfigSnapshot()) != 1 {
		t.Fatalf("host config unexpectedly mutated: %+v", base.savedConfigSnapshot())
	}
}

func TestR3SDSPersistSelectionUsesCASAndKeepsLiveExtras(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	cfg.StatisticSites = []int64{1, 99}
	base := newFakeHost()
	base.savedConfigs = []map[string]any{{"host_ext_key": "keep-live"}}
	h := &sdsCASHost{fakeHost: base}
	p := NewPlugin()
	p.host = h
	p.now = func() time.Time { return now }
	p.cfg = cfg
	base.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	base.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	_, puts, unconditional, _ := h.stats()
	if unconditional != 0 || puts != 1 {
		t.Fatalf("selection prune must use one CAS write, puts=%d unconditional=%d", puts, unconditional)
	}
	saved := base.savedConfigSnapshot()
	last := saved[len(saved)-1]
	if last["host_ext_key"] != "keep-live" {
		t.Fatalf("persistSelection dropped live extension key: %+v", last)
	}
	if !reflect.DeepEqual(last["statistic_sites"], []any{float64(1)}) {
		t.Fatalf("pruned selection not persisted: %+v", last)
	}
}

func TestR3SDSInitOnlyOnceResetUsesCAS(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	base := newFakeHost()
	base.savedConfigs = []map[string]any{{"host_ext_key": "keep-live"}}
	h := &sdsCASHost{fakeHost: base}
	p := NewPlugin()
	p.now = func() time.Time { return now }
	p.onceDelay = time.Hour // 不实际触发刷新，仅验证配置写回链路
	base.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	base.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})

	if _, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "notify": false, "sitemsg": false,
	}}); err != nil {
		t.Fatalf("init: %v", err)
	}
	_, puts, unconditional, _ := h.stats()
	if unconditional != 0 || puts != 1 {
		t.Fatalf("onlyonce reset must use one CAS write, puts=%d unconditional=%d", puts, unconditional)
	}
	saved := base.savedConfigSnapshot()
	last := saved[len(saved)-1]
	if last["onlyonce"] != false || last["host_ext_key"] != "keep-live" {
		t.Fatalf("onlyonce reset CAS write mismatch: %+v", last)
	}
}
