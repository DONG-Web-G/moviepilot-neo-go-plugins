package main

import (
	"context"
	"errors"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// g3HistoryHost 包装 fakeHost 以记录 ListTransferHistory 请求参数、模拟 KVSet 严格检查 ctx。
type g3HistoryHost struct {
	*fakeHost
	listReqs          []pluginsdk.ListTransferHistoryRequest
	kvSetRejectedCtxs int
}

func (h *g3HistoryHost) ListTransferHistory(ctx context.Context, req pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error) {
	h.listReqs = append(h.listReqs, req)
	return h.fakeHost.ListTransferHistory(ctx, req)
}

func (h *g3HistoryHost) KVSet(ctx context.Context, key string, value any) error {
	if err := ctx.Err(); err != nil {
		h.kvSetRejectedCtxs++
		return err
	}
	return h.fakeHost.KVSet(ctx, key, value)
}

func newG3CleanupPlugin(h *g3HistoryHost) *Plugin {
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupHistoryEnabled = true
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	return p
}

func TestG3CleanupHistoryPassesServerSideStatusTrueFilter(t *testing.T) {
	base := cleanupTestHost()
	h := &g3HistoryHost{fakeHost: base}
	p := newG3CleanupPlugin(h)

	if _, err := p.cleanupMovedHistories(context.Background(), true); err != nil {
		t.Fatalf("dry-run cleanup failed: %v", err)
	}
	if len(h.listReqs) == 0 {
		t.Fatal("expected ListTransferHistory calls during preview")
	}
	for _, req := range h.listReqs {
		if req.Status == nil || !*req.Status {
			t.Fatalf("expected server-side Status=true filter, got %+v", req)
		}
		if req.Count != cleanupHistoryPageSize {
			t.Fatalf("expected page size %d, got %d", cleanupHistoryPageSize, req.Count)
		}
	}
}

func TestG3CleanupHistoryTreatsNotFoundAsIdempotentSuccess(t *testing.T) {
	base := cleanupTestHost()
	base.delHistoryErr = map[int64]error{
		// 宿主 DeleteTransferHistoryForPlugin 在记录不存在时返回 HTTP 404 ErrTransferNotFound；
		// 即使错误文本不含 404 状态码（仅包含“不存在”）也必须幂等视为已删除。
		1: errors.New("整理历史记录不存在 (ErrTransferNotFound)"),
	}
	h := &g3HistoryHost{fakeHost: base}
	p := newG3CleanupPlugin(h)

	res, err := p.cleanupMovedHistories(context.Background(), false)
	if err != nil {
		t.Fatalf("idempotent cleanup should not fail: %v", err)
	}
	if res.Failed != 0 || res.Deleted != 1 {
		t.Fatalf("expected Deleted=1 Failed=0, got %+v", res)
	}
	if !p.handledHistory[1] {
		t.Fatal("expected history ID 1 recorded in handledHistory")
	}
	if got := p.states[taskKey("qb", "h1")].Cleanup; got != "done" {
		t.Fatalf("expected task cleanup=done, got %q", got)
	}
}

func TestG3CleanupHistoryNonNotFoundErrorStaysPending(t *testing.T) {
	base := cleanupTestHost()
	base.delHistoryErr = map[int64]error{
		1: errors.New("宿主返回错误 (403): storage:delete 权限不足"),
	}
	h := &g3HistoryHost{fakeHost: base}
	p := newG3CleanupPlugin(h)

	res, err := p.cleanupMovedHistories(context.Background(), false)
	if err == nil {
		t.Fatal("expected aggregated error returned when all deletes fail")
	}
	if res.Failed != 1 || res.Deleted != 0 {
		t.Fatalf("expected Deleted=0 Failed=1, got %+v", res)
	}
	if p.handledHistory[1] {
		t.Fatal("permission-denied ID must NOT be marked handled")
	}
	if got := p.states[taskKey("qb", "h1")].Cleanup; got == "done" {
		t.Fatal("task must stay pending on non-404 delete failure")
	}
}

func TestG3FlushPersistsAfterParentContextCanceled(t *testing.T) {
	h := &g3HistoryHost{fakeHost: newFakeHost()}
	p := NewPlugin()
	p.host = h
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	p.handledHistory = map[int64]bool{101: true}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.flush(ctx)

	if h.kvSetRejectedCtxs != 0 {
		t.Fatalf("flush used canceled context for %d KVSet calls", h.kvSetRejectedCtxs)
	}
	if !h.getKV(kvStateKey, new(map[string]TaskState)) {
		t.Fatal("expected state KV persisted despite canceled parent context")
	}
	var handled []int64
	if !h.getKV(kvHandledHistory, &handled) || len(handled) != 1 || handled[0] != 101 {
		t.Fatalf("expected handled history persisted, got %v", handled)
	}
}

func TestG3SaveAndRestoreConfigPreserveUnknownKeys(t *testing.T) {
	h := newFakeHost()
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = defaultConfig()

	m := defaultConfig().ToMap() // Enabled=false，跳过目录桥校验
	m["custom_future_key"] = "keep-me"
	m["run_once"] = false
	if err := p.saveConfig(context.Background(), m); err != nil {
		t.Fatalf("saveConfig failed: %v", err)
	}
	if h.savedConfig["custom_future_key"] != "keep-me" {
		t.Fatalf("saveConfig dropped unknown extension key: %+v", h.savedConfig)
	}
	if _, exists := h.savedConfig["run_once"]; exists {
		// c.ToMap() 固定回写 run_once=false 以防止宿主误消费一次性开关，允许存在但必须为 false。
		if h.savedConfig["run_once"] != false {
			t.Fatalf("run_once must be forced to false, got %v", h.savedConfig["run_once"])
		}
	}

	backupCfg := defaultConfig().ToMap()
	backupCfg["backup_only_ext_key"] = "keep-backup"
	p.configBackup = ConfigBackup{SavedAt: "2026-12-30 12:00:00", Config: backupCfg}
	env := decodeAction(t, p.restoreConfigAction(context.Background()))
	if !env.Success {
		t.Fatalf("restoreConfigAction failed: %s", env.Message)
	}
	if h.savedConfig["backup_only_ext_key"] != "keep-backup" {
		t.Fatalf("restoreConfigAction dropped backup unknown key: %+v", h.savedConfig)
	}
}

func TestG3ManifestLoadsAndActionRouteTimeoutsAreLegal(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile failed: %v", err)
	}
	if m.Version == "" {
		t.Fatalf("unexpected manifest version: %q", m.Version)
	}
	for _, rt := range m.ActionRoutes {
		if rt.TimeoutSeconds < 0 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Fatalf("route %s timeout %d exceeds host max %d", rt.Prefix, rt.TimeoutSeconds, pluginsdk.MaxActionRouteTimeoutSeconds)
		}
	}
}
