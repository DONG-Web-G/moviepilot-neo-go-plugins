package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// r3CASConflictHost 在 fakeHost 之上注入 N 次配置版本冲突（412），并记录所有
// CAS 读取/写入与任何非法回退到无条件 ConfigSave 的调用。
type r3CASConflictHost struct {
	*fakeHost
	mu                 sync.Mutex
	conflictsLeft      int
	gets               int
	puts               int
	unconditionalCalls int
	lastIfMatch        string
}

func (h *r3CASConflictHost) ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error) {
	h.mu.Lock()
	h.gets++
	h.mu.Unlock()
	return h.fakeHost.ConfigGetWithRevision(ctx)
}

func (h *r3CASConflictHost) ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error) {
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

func (h *r3CASConflictHost) ConfigSave(context.Context, map[string]any) error {
	h.mu.Lock()
	h.unconditionalCalls++
	h.mu.Unlock()
	return errors.New("unconditional ConfigSave must never be called")
}

func (h *r3CASConflictHost) stats() (gets, puts, unconditional int, lastIfMatch string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gets, h.puts, h.unconditionalCalls, h.lastIfMatch
}

func TestR3SaveConfigUsesCASWithRetryOnConflict(t *testing.T) {
	base := newFakeHost()
	base.savedConfig = map[string]any{"host_ext_key": "keep-live"}
	h := &r3CASConflictHost{fakeHost: base, conflictsLeft: 2}
	p := NewPlugin()
	p.host = h
	p.cfg = Config{
		MinSeedHours: 72, DirPairs: "剧集 | tv | /seed/tv => /up/tv", CheckIntervalMin: 30, DryRun: true,
	}

	if err := p.saveConfig(context.Background(), map[string]any{"min_seed_hours": 96, "custom_ext": "x"}); err != nil {
		t.Fatalf("saveConfig with CAS conflicts should retry and succeed: %v", err)
	}
	gets, puts, unconditional, ifMatch := h.stats()
	if unconditional != 0 {
		t.Fatalf("saveConfig fell back to unconditional ConfigSave: %d", unconditional)
	}
	if gets != 3 || puts != 1 {
		t.Fatalf("want 3 CAS reads and 1 successful conditional write, got gets=%d puts=%d", gets, puts)
	}
	if strings.TrimSpace(ifMatch) == "" {
		t.Fatal("ConfigSaveIfMatch called without If-Match revision")
	}
	if base.savedConfig["host_ext_key"] != "keep-live" || base.savedConfig["custom_ext"] != "x" {
		t.Fatalf("CAS save dropped live/request extension keys: %+v", base.savedConfig)
	}
	if base.savedConfig["min_seed_hours"] != float64(96) || base.savedConfig["required_tags"] != "" {
		t.Fatalf("CAS save mismatch: %+v", base.savedConfig)
	}
}

func TestR3SaveConfigCASConflictExhaustedRollsBackMemory(t *testing.T) {
	base := newFakeHost()
	base.savedConfig = map[string]any{"host_ext_key": "keep-live"}
	h := &r3CASConflictHost{fakeHost: base, conflictsLeft: 10}
	p := NewPlugin()
	p.host = h
	p.cfg = Config{MinSeedHours: 72, RequiredTags: "before", DirPairs: "剧集 | tv | /seed/tv => /up/tv", CheckIntervalMin: 30, DryRun: true}

	err := p.saveConfig(context.Background(), map[string]any{"min_seed_hours": 120, "required_tags": "after"})
	if !pluginsdk.IsConfigConflict(err) {
		t.Fatalf("exhausted CAS conflict should surface conflict error, got %v", err)
	}
	gets, puts, unconditional, _ := h.stats()
	if unconditional != 0 || puts != 0 || gets != 3 {
		t.Fatalf("exhausted CAS must not blind-write: gets=%d puts=%d unconditional=%d", gets, puts, unconditional)
	}
	if p.cfg.MinSeedHours != 72 || p.cfg.RequiredTags != "before" {
		t.Fatalf("failed CAS save leaked uncommitted config into memory: %+v", p.cfg)
	}
	if base.savedConfig["host_ext_key"] != "keep-live" || base.savedConfig["required_tags"] != nil {
		t.Fatalf("host config unexpectedly mutated: %+v", base.savedConfig)
	}
}

func TestR3RestoreConfigUsesCASAndPreservesLiveExtras(t *testing.T) {
	base := newFakeHost()
	base.savedConfig = map[string]any{"host_ext_key": "keep-live", "required_tags": "live-tag"}
	h := &r3CASConflictHost{fakeHost: base}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = defaultConfig()
	backupCfg := defaultConfig().ToMap()
	backupCfg["backup_only_ext_key"] = "keep-backup"
	p.configBackup = ConfigBackup{SavedAt: "2026-12-30 12:00:00", Config: backupCfg}

	env := decodeAction(t, p.restoreConfigAction(context.Background()))
	if !env.Success {
		t.Fatalf("restoreConfigAction failed: %s", env.Message)
	}
	_, puts, unconditional, _ := h.stats()
	if unconditional != 0 || puts != 1 {
		t.Fatalf("restore must use one CAS write, puts=%d unconditional=%d", puts, unconditional)
	}
	if base.savedConfig["host_ext_key"] != "keep-live" || base.savedConfig["backup_only_ext_key"] != "keep-backup" {
		t.Fatalf("restore dropped extension keys: %+v", base.savedConfig)
	}
	if base.savedConfig["enabled"] != false {
		t.Fatalf("restored config must stay disabled: %+v", base.savedConfig)
	}
}

// r3CancelOnMoveHost 在第一次受控移动时取消调用方上下文，模拟 10 分钟 cron/action
// 预算在扫描中途耗尽，用于验证中断轮不做状态 GC。
type r3CancelOnMoveHost struct {
	*fakeHost
	cancel context.CancelFunc
	moved  int
}

func (h *r3CancelOnMoveHost) MoveStorage(ctx context.Context, req pluginsdk.StorageMoveRequest) (*pluginsdk.StorageMoveResponse, error) {
	h.mu.Lock()
	h.moveCalls = append(h.moveCalls, req)
	h.moved++
	first := h.moved == 1
	h.mu.Unlock()
	if first && h.cancel != nil {
		h.cancel()
		return nil, ctx.Err()
	}
	return &pluginsdk.StorageMoveResponse{Success: true, Storage: "local", Total: 1, MovedCount: 1}, nil
}

func TestR3InterruptedScanKeepsUnvisitedTaskStatesAndRetries(t *testing.T) {
	h := &r3CancelOnMoveHost{fakeHost: newFakeHost()}
	h.caps = futureCaps()
	first := scanTask()
	second := scanTask()
	second["hash"] = "SECONDHASH"
	second["name"] = "Other.Show"
	second["content_path"] = "/seed/tv/Other.Show/Other.Show.mkv"
	second["save_path"] = "/seed/tv/Other.Show"
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{first, second}}}

	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = false
	staleKey := taskKey("qb", "secondhash")
	p.states = map[string]TaskState{staleKey: {
		Key: staleKey, Stage: stageWaiting, Downloader: "qb", Hash: "secondhash", Name: "Other.Show",
		SavePath: "/seed/tv/Other.Show", SourcePath: "/seed/tv/Other.Show/Other.Show.mkv",
		FirstSeen: 1700000000, UpdatedAt: "2026-12-30 10:00:00",
	}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.cancel = cancel

	sum, err := p.run(ctx, "manual", false)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted scan must fail with context.Canceled, got err=%v sum=%+v", err, sum)
	}
	if _, ok := p.states[staleKey]; !ok {
		t.Fatal("unvisited task state was garbage-collected after interrupted scan")
	}
	if !p.lastScheduled.IsZero() {
		t.Fatalf("interrupted manual run must not advance lastScheduled: %v", p.lastScheduled)
	}
	if len(p.history) == 0 {
		t.Fatal("interrupted run should still be recorded in history")
	}
	if !strings.Contains(p.history[0].Message, "中断") {
		t.Fatalf("interrupted run history should explain the interruption, got %q", p.history[0].Message)
	}
}

func TestR3SkippedConflictMoveDetailMatchesUpstream(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	// 宿主 storage.move：on_conflict=skip，目标已存在 → skipped 条目无 error、无顶层 message。
	h.moveResp = &pluginsdk.StorageMoveResponse{
		Success: false, Storage: "local", Total: 1, SkippedCount: 1,
		Items: []pluginsdk.StorageMoveItemResult{{SourcePath: "/seed/tv/Show.S01", TargetPath: "/upload/tv/Show.S01", Status: pluginsdk.StorageMoveStatusSkipped}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Skipped != 1 || sum.Failed != 0 || sum.Moved != 0 {
		t.Fatalf("summary=%+v", sum)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.Stage != stageSkipped || st.Detail != "目标已存在，跳过" {
		t.Fatalf("skipped-conflict detail must align upstream, got stage=%q detail=%q", st.Stage, st.Detail)
	}
}

func TestR3DryRunConflictPrecheckDetail(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	h.moveResp = &pluginsdk.StorageMoveResponse{
		Success: true, Storage: "local", DryRun: true, Total: 1, SkippedCount: 1,
		Items: []pluginsdk.StorageMoveItemResult{{SourcePath: "/seed/tv/Show.S01", TargetPath: "/upload/tv/Show.S01", Status: pluginsdk.StorageMoveStatusSkipped}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(true)
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Skipped != 1 || sum.Failed != 0 {
		t.Fatalf("summary=%+v", sum)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.Stage != stageDry || !strings.Contains(st.Detail, "宿主预检: 目标已存在，跳过") || strings.Contains(st.Detail, "移动失败") {
		t.Fatalf("dry-run precheck detail=%q", st.Detail)
	}
}
