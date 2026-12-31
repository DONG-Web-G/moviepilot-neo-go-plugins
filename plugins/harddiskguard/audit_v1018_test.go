package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hdgCountingHost 在 fakeHost 之上统计 ConfigSave 与 ListDownloaders 调用，用于断言 Init 的副作用。
type hdgCountingHost struct {
	*fakeHost
	statMu                   sync.Mutex
	configSaves              []map[string]any
	unconditionalConfigSaves int
	listCalls                int
}

func (h *hdgCountingHost) ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error) {
	cp := make(map[string]any, len(cfg))
	for k, v := range cfg {
		cp[k] = v
	}
	h.statMu.Lock()
	h.configSaves = append(h.configSaves, cp)
	h.statMu.Unlock()
	return h.fakeHost.ConfigSaveIfMatch(ctx, cfg, ifMatch)
}

// ConfigSave 不应再被任何生产路径调用（配置保存只走 CAS）；保留计数用于断言未回退旧接口。
func (h *hdgCountingHost) ConfigSave(_ context.Context, _ map[string]any) error {
	h.statMu.Lock()
	h.unconditionalConfigSaves++
	h.statMu.Unlock()
	return errors.New("unexpected unconditional ConfigSave call")
}

func (h *hdgCountingHost) unconditionalSaves() int {
	h.statMu.Lock()
	defer h.statMu.Unlock()
	return h.unconditionalConfigSaves
}

func (h *hdgCountingHost) ListDownloaders(ctx context.Context) ([]pluginsdk.DownloaderSnapshot, error) {
	h.statMu.Lock()
	h.listCalls++
	h.statMu.Unlock()
	return h.fakeHost.ListDownloaders(ctx)
}

func (h *hdgCountingHost) configSaveCount() int {
	h.statMu.Lock()
	defer h.statMu.Unlock()
	return len(h.configSaves)
}

func (h *hdgCountingHost) listCallCount() int {
	h.statMu.Lock()
	defer h.statMu.Unlock()
	return h.listCalls
}

func (h *hdgCountingHost) savedConfigs() []map[string]any {
	h.statMu.Lock()
	defer h.statMu.Unlock()
	out := make([]map[string]any, len(h.configSaves))
	copy(out, h.configSaves)
	return out
}

// TestV1018InitDoesNotConsumeRunOnce 固化 #563 审计结论：run_once 只在插件保存路径
// （saveConfig，即 /config 动作或 iframe 保存）消费；Init 不消费、不写回、不触发扫描，
// 无论 reason 是空（旧宿主）还是 startup/user_save/config_convergence。
func TestV1018InitDoesNotConsumeRunOnce(t *testing.T) {
	cases := []struct {
		name   string
		reason string
	}{
		{"old_host_empty_reason", ""},
		{"startup", pluginsdk.InitReasonStartup},
		{"user_save", pluginsdk.InitReasonUserSave},
		{"config_convergence", pluginsdk.InitReasonConfigConvergence},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &hdgCountingHost{fakeHost: newFakeHost()}
			p := NewPlugin()
			resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{
				Reason: tc.reason,
				Config: map[string]any{"enabled": false, "run_once": true},
			})
			if err != nil {
				t.Fatalf("Init failed: %v", err)
			}
			if resp == nil || !resp.OK || resp.Enabled || resp.CronJobs == nil || len(resp.CronJobs) != 0 {
				t.Fatalf("disabled InitResponse must be accurate: %+v", resp)
			}
			if got := h.configSaveCount(); got != 0 {
				t.Fatalf("Init must not ConfigSave to consume run_once, saves=%d", got)
			}
			time.Sleep(100 * time.Millisecond)
			if got := h.listCallCount(); got != 0 {
				t.Fatalf("Init must not start a scan for run_once, ListDownloaders calls=%d", got)
			}
			p.mu.RLock()
			histN, lastRun, runOnce := len(p.history), p.lastRun, p.cfg.RunOnce
			p.mu.RUnlock()
			if histN != 0 || !lastRun.IsZero() {
				t.Fatalf("Init must not run a scan: history=%d last_run=%v", histN, lastRun)
			}
			if !runOnce {
				t.Fatal("Init must leave run_once untouched (only the save path consumes it)")
			}
			if got := p.cfgMap()["run_once"]; got != false {
				t.Fatalf("public config must keep exposing run_once=false, got %v", got)
			}
		})
	}
}

// TestV1018InitRestoreConvergesWithoutSecondConfigWrite 固化 Init 唯一配置回写路径（配置被清空且存在
// 备份）的收敛性：恢复分支复位 enabled/run_once 后只 ConfigSave 一次；宿主补发 config_convergence
// Init 带回落后的配置时只更新备份并 flush 私有 KV，不再写回配置，也不会触发扫描。
func TestV1018InitRestoreConvergesWithoutSecondConfigWrite(t *testing.T) {
	h := &hdgCountingHost{fakeHost: newFakeHost()}
	h.putKV(kvConfigBackupKey, ConfigBackup{
		SavedAt: "2026-12-28 04:00:00",
		Config: map[string]any{
			"enabled": false, "dry_run": false,
			"dir_pairs": "主库 | movie | /seed/movies => /upload/watch",
			"run_once":  true,
		},
	})
	p := NewPlugin()
	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup, Config: map[string]any{}})
	if err != nil {
		t.Fatalf("restore Init failed: %v", err)
	}
	if resp == nil || !resp.OK || resp.Enabled {
		t.Fatalf("restored config must stay disabled: %+v", resp)
	}
	saves := h.savedConfigs()
	if len(saves) != 1 {
		t.Fatalf("restore path must ConfigSave exactly once, got %d", len(saves))
	}
	restored := saves[0]
	if restored["enabled"] != false || restored["run_once"] != false {
		t.Fatalf("restored config must reset enabled/run_once: %+v", restored)
	}
	if restored["dir_pairs"] != "主库 | movie | /seed/movies => /upload/watch" {
		t.Fatalf("restored config lost dir_pairs: %+v", restored)
	}
	p.mu.RLock()
	cfgEnabled, cfgRunOnce, cfgDirPairs := p.cfg.Enabled, p.cfg.RunOnce, p.cfg.DirPairs
	p.mu.RUnlock()
	if cfgEnabled || cfgRunOnce || cfgDirPairs != "主库 | movie | /seed/movies => /upload/watch" {
		t.Fatalf("in-memory restored config mismatch: enabled=%v run_once=%v dir_pairs=%q", cfgEnabled, cfgRunOnce, cfgDirPairs)
	}

	// 宿主 config_convergence 补发：携带上面回写的配置。
	resp, err = p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonConfigConvergence, Config: restored})
	if err != nil {
		t.Fatalf("convergence Init failed: %v", err)
	}
	if resp == nil || !resp.OK || resp.Enabled {
		t.Fatalf("convergence InitResponse must be accurate: %+v", resp)
	}
	if got := h.configSaveCount(); got != 1 {
		t.Fatalf("convergence Init must not ConfigSave again, saves=%d", got)
	}
	if got := h.listCallCount(); got != 0 {
		t.Fatalf("convergence Init must not trigger a scan, ListDownloaders calls=%d", got)
	}
}

// TestV1018InitDoesNotWaitForRunMu 固化 #569：Init 不获取 runMu（清理/扫描/移动长动作锁），
// 在途长任务持锁期间 Init 仍可快速返回并返回准确运行态，且不会释放不属于自己的锁。
func TestV1018InitDoesNotWaitForRunMu(t *testing.T) {
	h := newFakeHost()
	p := NewPlugin()
	p.runMu.Lock()
	locked := true
	defer func() {
		if locked {
			p.runMu.Unlock()
		}
	}()

	type initResult struct {
		resp *pluginsdk.InitResponse
		err  error
	}
	done := make(chan initResult, 1)
	go func() {
		resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonConfigConvergence})
		done <- initResult{resp: resp, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Init failed while runMu held: %v", r.err)
		}
		if r.resp == nil || !r.resp.OK || r.resp.CronJobs == nil {
			t.Fatalf("InitResponse must be accurate while runMu held: %+v", r.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Init must not wait for runMu held by an in-flight cleanup/scan/move task")
	}
	if p.runMu.TryLock() {
		p.runMu.Unlock()
		t.Fatal("Init must not release runMu it does not own")
	}
	p.runMu.Unlock()
	locked = false
	if !p.runMu.TryLock() {
		t.Fatal("runMu should be free after the test releases it")
	}
	p.runMu.Unlock()
}

// TestV1018InitDoesNotReloadKVOverInFlightState 固化 #569 的“在途长动作基于独立快照运行”：
// 热更新 Init 与在途扫描/移动同进程到达时，不得用 KV 旧快照覆盖内存中已推进但尚未 flush 的状态；
// 状态 KV 每进程只在首次 Init 加载一次，热更新 Init 也不因 KV 瞬时读取失败而失败。
func TestV1018InitDoesNotReloadKVOverInFlightState(t *testing.T) {
	h := &hdgCountingHost{fakeHost: newFakeHost()}
	h.putKV(kvStateKey, map[string]TaskState{
		"qb|hash-old": {Key: "qb|hash-old", Downloader: "qb", Hash: "hash-old", Name: "Old", Stage: stageWaiting},
	})
	p := NewPlugin()
	if _, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("startup Init failed: %v", err)
	}
	// 模拟在途长任务：run 只在结束时 flush，期间仅更新内存状态与历史。
	p.mu.Lock()
	oldTask := p.states["qb|hash-old"]
	oldTask.Stage = stageMoved
	p.states["qb|hash-old"] = oldTask
	p.states["qb|hash-new"] = TaskState{Key: "qb|hash-new", Downloader: "qb", Hash: "hash-new", Name: "New", Stage: stageWaiting}
	p.history = append(p.history, RunSummary{Time: "2026-12-30 12:00:00", Trigger: "scheduled", Moved: 1})
	p.mu.Unlock()

	// 让 KV 读取失败：热更新 Init 不应重载 KV，也不应因此失败或回滚配置。
	h.mu.Lock()
	h.kvGetErr = errors.New("kv temporarily unavailable")
	h.mu.Unlock()
	if _, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: map[string]any{"enabled": false, "min_seed_hours": 48},
	}); err != nil {
		t.Fatalf("hot Init must not depend on KV reload: %v", err)
	}
	h.mu.Lock()
	h.kvGetErr = nil
	h.mu.Unlock()

	p.mu.RLock()
	moved, hasOld := p.states["qb|hash-old"]
	_, hasNew := p.states["qb|hash-new"]
	histN := len(p.history)
	p.mu.RUnlock()
	if !hasOld || moved.Stage != stageMoved || !hasNew || histN < 1 {
		t.Fatalf("hot Init clobbered in-flight state: old=%+v oldFound=%v newFound=%v history=%d", moved, hasOld, hasNew, histN)
	}
	if p.cfg.MinSeedHours != 48 {
		t.Fatalf("hot Init must still apply new config: min_seed_hours=%d", p.cfg.MinSeedHours)
	}

	// Init 的 flush 落盘的是内存权威快照（含在途更新），不是 KV 旧值。
	var persisted map[string]TaskState
	if !h.getKV(kvStateKey, &persisted) {
		t.Fatal("Init must flush state back to KV")
	}
	if st, ok := persisted["qb|hash-old"]; !ok || st.Stage != stageMoved {
		t.Fatalf("persisted state missing in-flight moved update: %+v", persisted)
	}
	if st, ok := persisted["qb|hash-new"]; !ok || st.Stage != stageWaiting {
		t.Fatalf("persisted state missing in-flight new task: %+v", persisted)
	}
}

// TestV1018CleanupMatchingIgnoresNewMediaContextFields 固化 #568 审计结论：清理匹配保持
// “源路径精确匹配 + hash 代际 + 严格首层任务目录名兜底”，不消费整理历史新增的
// media_source/media_id/episode_group/title 字段；同路径/同 hash 仍命中，仅媒体身份相同但路径不同不得命中。
func TestV1018CleanupMatchingIgnoresNewMediaContextFields(t *testing.T) {
	st := cleanupSafetyState()
	seedRoots := []string{"/seed"}

	withContext := cleanupSafetyEntry()
	withContext.Title = "Show"
	withContext.MediaSource = "tmdb"
	withContext.MediaID = "12345"
	withContext.EpisodeGroup = "group-a"
	if got := cleanupMatchHistory([]pluginsdk.TransferHistoryEntry{withContext}, st, seedRoots, false); len(got) != 1 {
		t.Fatalf("exact path+hash match must not depend on new media fields: %+v", got)
	}

	// 媒体身份相同但源路径不同：不得因新字段扩大匹配范围。
	otherPath := cleanupSafetyEntry()
	otherPath.ID = 2
	otherPath.SrcPath = "/seed/tv/OtherShow/ep1.mkv"
	otherPath.DestPath = "/media/OtherShow/ep1.mkv"
	otherPath.Title = "Show"
	otherPath.MediaSource = "tmdb"
	otherPath.MediaID = "12345"
	otherPath.EpisodeGroup = "group-a"
	if got := cleanupMatchHistory([]pluginsdk.TransferHistoryEntry{otherPath}, st, seedRoots, false); len(got) != 0 {
		t.Fatalf("different source path must not match by media identity: %+v", got)
	}
	if got := cleanupMatchHistory([]pluginsdk.TransferHistoryEntry{otherPath}, st, seedRoots, true); len(got) != 0 {
		t.Fatalf("name fallback must not match by media identity: %+v", got)
	}

	// 媒体身份不同但源路径/hash 相同：既有精确匹配路径保持原行为（新字段被忽略）。
	otherIdentity := cleanupSafetyEntry()
	otherIdentity.ID = 3
	otherIdentity.Title = "Other"
	otherIdentity.MediaSource = "douban"
	otherIdentity.MediaID = "999"
	otherIdentity.EpisodeGroup = "group-b"
	if got := cleanupMatchHistory([]pluginsdk.TransferHistoryEntry{otherIdentity}, st, seedRoots, false); len(got) != 1 {
		t.Fatalf("exact path+hash match must remain path/hash based, got=%+v", got)
	}
}
