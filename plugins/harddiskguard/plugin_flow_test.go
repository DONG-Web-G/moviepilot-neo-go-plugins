package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// fakeHost 实现 hostAPI，模拟经 UDS 调用宿主后的能力；测试只注入内存数据，
// 不触碰真实文件系统或宿主数据库。
type fakeHost struct {
	mu               sync.Mutex
	kv               map[string]json.RawMessage
	kvGetErr         error
	kvGetErrs        map[string]error
	kvSets           int
	savedConfig      map[string]any
	configRev        int
	snaps            []pluginsdk.DownloaderSnapshot
	caps             pluginsdk.HostCapabilitiesResponse
	capsErr          error
	moveCalls        []pluginsdk.StorageMoveRequest
	moveErr          error
	moveResp         *pluginsdk.StorageMoveResponse
	deleteCalls      []pluginsdk.DeleteTorrentRequest
	deleteOK         bool
	deleteMsg        string
	deleteErr        error
	messages         []pluginsdk.NotifyMessageRequest
	histories        []pluginsdk.TransferHistoryEntry
	historyErr       error
	downloadersErr   error
	delHistory       []pluginsdk.DeleteTransferHistoryRequest
	delHistoryErr    map[int64]error
	downloadContexts map[string]string
	directories      []pluginsdk.DirectoryMapping
	directoriesErr   error
	storageEntries   map[string][]pluginsdk.StorageEntry
	storageListErrs  map[string]error
	storageListErr   error
	storageDeleteErr error
	deleteDirs       []pluginsdk.DeleteStorageDirectoryRequest
}

func newFakeHost() *fakeHost {
	caps := pluginsdk.HostCapabilitiesResponse{Features: []string{
		pluginsdk.HostFeatureTransferHistoryDelete,
		pluginsdk.HostFeatureTransferHistoryDeleteGuard,
		pluginsdk.HostFeatureStorageDelete,
		pluginsdk.HostFeatureHistoryRead,
		pluginsdk.HostFeatureStorageBridge,
	}}
	caps.GrantedPermissions = testGrantedPermissions()
	return &fakeHost{
		kv:               map[string]json.RawMessage{},
		downloadContexts: map[string]string{},
		caps:             caps,
		delHistoryErr:    map[int64]error{},
	}
}

func futureCaps() pluginsdk.HostCapabilitiesResponse {
	caps := pluginsdk.HostCapabilitiesResponse{Features: []string{
		pluginsdk.HostFeatureStorageMove,
		pluginsdk.HostFeatureTransferHistoryDelete,
		pluginsdk.HostFeatureTransferHistoryDeleteGuard,
		pluginsdk.HostFeatureStorageDelete,
		pluginsdk.HostFeatureDownloaderDeleteGuard,
		pluginsdk.HostFeatureDownloadContext,
		pluginsdk.HostFeatureHistoryRead,
		pluginsdk.HostFeatureStorageBridge,
		pluginsdk.HostFeatureDashboardWidgets,
	}}
	caps.GrantedPermissions = testGrantedPermissions()
	return caps
}

func testGrantedPermissions() []string {
	return []string{
		pluginsdk.PermKVRead, pluginsdk.PermKVWrite, pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
		pluginsdk.PermDownloaderRead, pluginsdk.PermDownloaderWrite, pluginsdk.PermNotifySend,
		pluginsdk.PermTransferRead, pluginsdk.PermTransferWrite, pluginsdk.PermStorageRead,
		pluginsdk.PermStorageDelete, pluginsdk.PermStorageMove,
		pluginsdk.PermUIESM,
	}
}

func futureManifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		ID: pluginID, StorageNamespace: pluginID, Name: "硬盘守卫", Version: pluginVersion, Binary: "harddiskguard",
		Permissions: []string{
			pluginsdk.PermKVRead, pluginsdk.PermKVWrite, pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
			pluginsdk.PermDownloaderRead, pluginsdk.PermDownloaderWrite, pluginsdk.PermNotifySend,
			pluginsdk.PermTransferRead, pluginsdk.PermTransferWrite, pluginsdk.PermStorageDelete, pluginsdk.PermStorageMove,
			pluginsdk.PermStorageRead,
			pluginsdk.PermUIESM,
		},
	}
}

func installTestManifest(p *Plugin, m pluginsdk.Manifest) {
	// Unit tests use a synthetic manifest; real manifest loading is covered separately.
	installManifest(p, m)
}

func installManifest(p *Plugin, m pluginsdk.Manifest) {
	p.manifestOnce.Do(func() {})
	p.manifest = m
}

func (f *fakeHost) putKV(key string, v any) {
	raw, _ := json.Marshal(v)
	f.mu.Lock()
	f.kv[key] = raw
	f.mu.Unlock()
}

func (f *fakeHost) getKV(key string, dst any) bool {
	f.mu.Lock()
	raw, ok := f.kv[key]
	f.mu.Unlock()
	if !ok {
		return false
	}
	if dst != nil {
		_ = json.Unmarshal(raw, dst)
	}
	return true
}

func (f *fakeHost) KVSet(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.kvSets++
	if f.kv == nil {
		f.kv = map[string]json.RawMessage{}
	}
	f.kv[key] = raw
	f.mu.Unlock()
	return nil
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	raw, ok := f.kv[key]
	getErr := f.kvGetErr
	if getErr == nil && f.kvGetErrs != nil {
		getErr = f.kvGetErrs[key]
	}
	f.mu.Unlock()
	if getErr != nil {
		return false, getErr
	}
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

func (f *fakeHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]any, len(f.savedConfig))
	for k, v := range f.savedConfig {
		out[k] = v
	}
	rev := f.configRev
	if rev <= 0 {
		rev = 1
	}
	return out, fmt.Sprintf("rev-%d", rev), nil
}

func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	if strings.TrimSpace(ifMatch) == "" {
		return "", errors.New("ifMatch 不能为空")
	}
	raw, _ := json.Marshal(cfg)
	var copyMap map[string]any
	_ = json.Unmarshal(raw, &copyMap)
	f.mu.Lock()
	f.savedConfig = copyMap
	f.configRev++
	rev := f.configRev
	f.mu.Unlock()
	return fmt.Sprintf("rev-%d", rev), nil
}

func (f *fakeHost) ListDownloaders(context.Context) ([]pluginsdk.DownloaderSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.downloadersErr != nil {
		return nil, f.downloadersErr
	}
	out := make([]pluginsdk.DownloaderSnapshot, len(f.snaps))
	copy(out, f.snaps)
	return out, nil
}

func (f *fakeHost) MoveStorage(_ context.Context, req pluginsdk.StorageMoveRequest) (*pluginsdk.StorageMoveResponse, error) {
	f.mu.Lock()
	f.moveCalls = append(f.moveCalls, req)
	err := f.moveErr
	custom := f.moveResp
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if custom != nil {
		return custom, nil
	}
	res := &pluginsdk.StorageMoveResponse{Success: true, Storage: "local", TargetPath: req.TargetPath, Total: len(req.Items), Message: "移动完成"}
	for _, item := range req.Items {
		name := item.Name
		if name == "" {
			name = path.Base(item.Path)
		}
		dst := path.Join(req.TargetPath, name)
		if req.DryRun {
			res.PlannedCount++
			res.Items = append(res.Items, pluginsdk.StorageMoveItemResult{SourcePath: item.Path, TargetPath: dst, Status: pluginsdk.StorageMoveStatusPlanned, Method: pluginsdk.StorageMoveMethodDryRun})
			continue
		}
		res.MovedCount++
		res.Items = append(res.Items, pluginsdk.StorageMoveItemResult{SourcePath: item.Path, TargetPath: dst, Status: pluginsdk.StorageMoveStatusMoved, Method: pluginsdk.StorageMoveMethodRename})
	}
	if req.DryRun {
		res.Message = "预演完成"
	}
	return res, nil
}

func (f *fakeHost) GetDownloadContext(_ context.Context, hash string) (*pluginsdk.DownloadContextResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.downloadContexts == nil {
		f.downloadContexts = map[string]string{}
	}
	typ, ok := f.downloadContexts[strings.ToLower(strings.TrimSpace(hash))]
	if !ok {
		return nil, fmt.Errorf("download context not found")
	}
	return &pluginsdk.DownloadContextResponse{DownloadHash: hash, Type: typ}, nil
}

func (f *fakeHost) ListDirectories(context.Context) ([]pluginsdk.DirectoryMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.directoriesErr != nil {
		return nil, f.directoriesErr
	}
	return append([]pluginsdk.DirectoryMapping(nil), f.directories...), nil
}

func (f *fakeHost) ListStorageFiles(_ context.Context, storage, dirPath string) ([]pluginsdk.StorageEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.storageListErr != nil {
		return nil, f.storageListErr
	}
	if f.storageListErrs != nil {
		if err := f.storageListErrs[strings.ToLower(strings.TrimSpace(storage))+"|"+dirPath]; err != nil {
			return nil, err
		}
	}
	if f.storageEntries == nil {
		return nil, nil
	}
	return append([]pluginsdk.StorageEntry(nil), f.storageEntries[strings.ToLower(strings.TrimSpace(storage))+"|"+dirPath]...), nil
}

func (f *fakeHost) DeleteStorageDirectory(_ context.Context, req pluginsdk.DeleteStorageDirectoryRequest) (*pluginsdk.StorageDeleteResponse, error) {
	f.mu.Lock()
	f.deleteDirs = append(f.deleteDirs, req)
	err := f.storageDeleteErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &pluginsdk.StorageDeleteResponse{Success: true, Deleted: true, Storage: req.Storage, Path: req.Path}, nil
}

func (f *fakeHost) DeleteTorrent(_ context.Context, req pluginsdk.DeleteTorrentRequest) (bool, string, error) {
	f.mu.Lock()
	f.deleteCalls = append(f.deleteCalls, req)
	ok, msg, err := f.deleteOK, f.deleteMsg, f.deleteErr
	f.mu.Unlock()
	return ok, msg, err
}

func (f *fakeHost) GetHostCapabilities(context.Context) (*pluginsdk.HostCapabilitiesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.capsErr != nil {
		return nil, f.capsErr
	}
	c := f.caps
	c.Features = append([]string(nil), f.caps.Features...)
	c.GrantedPermissions = append([]string(nil), f.caps.GrantedPermissions...)
	return &c, nil
}

func (f *fakeHost) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	f.mu.Lock()
	f.messages = append(f.messages, req)
	f.mu.Unlock()
	return &pluginsdk.NotifySendResponse{}, nil
}

func (f *fakeHost) ListTransferHistory(_ context.Context, req pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	if req.Page > 1 {
		return &pluginsdk.TransferHistoryPage{Items: []pluginsdk.TransferHistoryEntry{}}, nil
	}
	items := []pluginsdk.TransferHistoryEntry{}
	for _, e := range f.histories {
		if req.DownloadHash != "" && !strings.EqualFold(strings.TrimSpace(req.DownloadHash), e.DownloadHash) {
			continue
		}
		items = append(items, e)
	}
	return &pluginsdk.TransferHistoryPage{Items: items, Total: len(items), HasMore: false}, nil
}

func (f *fakeHost) DeleteTransferHistory(_ context.Context, req pluginsdk.DeleteTransferHistoryRequest) (*pluginsdk.DeleteTransferHistoryResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delHistory = append(f.delHistory, req)
	if err := f.delHistoryErr[req.ID]; err != nil {
		return nil, err
	}
	idx := -1
	for i, e := range f.histories {
		if e.ID == req.ID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, errors.New("整理历史记录不存在")
	}
	f.histories = append(f.histories[:idx], f.histories[idx+1:]...)
	return &pluginsdk.DeleteTransferHistoryResponse{Success: true, ID: req.ID, RecordDeleted: true, Message: "整理历史已删除"}, nil
}

func actionRequest(action string, payload any) *pluginsdk.ActionRequest {
	req := &pluginsdk.ActionRequest{Action: action, Method: "POST"}
	if payload != nil {
		req.Body, _ = json.Marshal(payload)
	}
	return req
}

type actionEnvelope struct {
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func decodeAction(t *testing.T, resp *pluginsdk.ActionResponse) actionEnvelope {
	t.Helper()
	var env actionEnvelope
	if resp == nil {
		t.Fatal("nil action response")
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("decode action response: %v body=%s", err, string(resp.Body))
	}
	return env
}

func scanConfig(dry bool) Config {
	c := defaultConfig()
	c.Enabled = true
	c.DryRun = dry
	c.DirPairs = "剧集 | tv | /seed => /upload"
	c.MinSeedHours = 72
	c.CleanupEmptyParents = false
	return c
}

func scanTask() map[string]any {
	return map[string]any{
		"hash": "ABCDEF", "name": "Show.S01", "save_path": "/seed/tv",
		"content_path": "/seed/tv/Show.S01", "completed": true,
		"seeding_time": 80 * 3600.0, "tags": []string{"keep"}, "added_on": 1700000000.0,
	}
}

func TestInitRestoresConfigBackupWithoutEnabling(t *testing.T) {
	h := newFakeHost()
	h.putKV(kvConfigBackupKey, ConfigBackup{
		SavedAt: "2026-01-01 00:00:00",
		Config: map[string]any{
			"enabled": true, "dry_run": false, "dir_pairs": "电影 | movie | /seed => /upload",
			"min_seed_hours": 48, "notification_enabled": true,
		},
	})
	p := NewPlugin()
	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if resp.Enabled || p.cfg.Enabled {
		t.Fatal("auto-restored config must not auto-enable")
	}
	if p.cfg.DirPairs != "电影 | movie | /seed => /upload" || p.cfg.MinSeedHours != 48 || p.cfg.DryRun || !p.cfg.NotificationEnabled {
		t.Fatalf("restored config mismatch: %+v", p.cfg)
	}
	if p.configBackup.RestoredAt == "" {
		t.Fatal("restored_at not recorded")
	}
	if h.savedConfig == nil || h.savedConfig["enabled"] != false {
		t.Fatalf("restored config must be written back disabled: %#v", h.savedConfig)
	}
}

func TestInitSavesMeaningfulConfigBackup(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.directories = []pluginsdk.DirectoryMapping{{Storage: "local", DownloadPath: "/seed", LibraryStorage: "local", LibraryPath: "/upload", StrmPath: "/strm"}}
	p := NewPlugin()
	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "dry_run": false, "dir_pairs": "剧集 | tv | /seed => /upload", "min_seed_hours": 36,
	}})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if !resp.Enabled {
		t.Fatal("explicit enabled config should remain enabled")
	}
	var backup ConfigBackup
	if !h.getKV(kvConfigBackupKey, &backup) || len(backup.Config) == 0 || backup.SavedAt == "" {
		t.Fatalf("backup not saved: %+v", backup)
	}
	if backup.Config["dir_pairs"] != "剧集 | tv | /seed => /upload" {
		t.Fatalf("backup config mismatch: %+v", backup.Config)
	}
	if backup.Config["run_once"] != false {
		t.Fatalf("run_once should not be persisted in backup: %+v", backup.Config)
	}
}

func TestRestoreConfigActionKeepsDisabledAndWritesHost(t *testing.T) {
	h := newFakeHost()
	p := NewPlugin()
	p.host = h
	p.cfg = scanConfig(true)
	p.cfg.Enabled = false
	p.configBackup = ConfigBackup{SavedAt: "2026-01-01 00:00:00", Config: map[string]any{
		"enabled": true, "dry_run": true, "dir_pairs": "电影 | movie | /seed => /upload", "min_seed_hours": 24,
	}}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/restore_config", nil)))
	if !env.Success {
		t.Fatalf("restore failed: %s", env.Message)
	}
	var data struct {
		Restored bool           `json:"restored"`
		Config   map[string]any `json:"config"`
	}
	_ = json.Unmarshal(env.Data, &data)
	if !data.Restored || data.Config["enabled"] != false || data.Config["min_seed_hours"] != float64(24) {
		t.Fatalf("restore data mismatch: %+v", data)
	}
	if p.cfg.Enabled || p.cfg.DirPairs != "电影 | movie | /seed => /upload" {
		t.Fatalf("plugin config not restored safely: %+v", p.cfg)
	}
	if h.savedConfig == nil || h.savedConfig["enabled"] != false {
		t.Fatalf("host config not written back disabled: %#v", h.savedConfig)
	}
	if p.configBackup.RestoredAt == "" {
		t.Fatal("restored_at missing")
	}

	// 无备份时明确返回 restored=false，不破坏当前配置。
	p2 := NewPlugin()
	p2.host = newFakeHost()
	p2.cfg = scanConfig(true)
	env2 := decodeAction(t, p2.HandleAction(context.Background(), actionRequest("/restore_config", nil)))
	if !env2.Success || !strings.Contains(env2.Message, "没有可恢复") {
		t.Fatalf("no-backup restore: %+v", env2)
	}
}

func TestClearHistoryKeepsTrackedStates(t *testing.T) {
	h := newFakeHost()
	p := NewPlugin()
	p.host = h
	p.cfg = scanConfig(true)
	p.history = []RunSummary{{Time: "t", Trigger: "manual", Moved: 2}}
	p.states = map[string]TaskState{"qb|h": {Key: "qb|h", Stage: stageMoved, Downloader: "qb"}}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/clear_history", nil)))
	if !env.Success || len(p.history) != 0 {
		t.Fatalf("history not cleared: %+v / %+v", env, p.history)
	}
	if len(p.states) != 1 {
		t.Fatal("clearing run history must not clear task tracking states")
	}
	if p.states["qb|h"].Stage != stageMoved {
		t.Fatal("moved state changed by clear_history")
	}
}

func TestScanDryRunPreviewKeepsRelativePath(t *testing.T) {
	h := newFakeHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	p.cfg = scanConfig(true)
	_ = p.Manifest()
	sum, err := p.run(context.Background(), "scan", true)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if sum.Scanned != 1 || sum.Skipped != 1 || sum.Moved != 0 || sum.Waiting != 0 || len(sum.Records) != 1 {
		t.Fatalf("summary=%+v", sum)
	}
	rec := sum.Records[0]
	if rec.Stage != stageDry || rec.Destination != "/upload/tv/Show.S01" {
		t.Fatalf("record=%+v", rec)
	}
	if len(h.moveCalls) != 0 {
		t.Fatal("dry-run must not call MoveStorage")
	}
	state := p.states[taskKey("qb", "abcdef")]
	if state.Stage != stageDry || state.Destination != "/upload/tv/Show.S01" || state.SourcePath != "/seed/tv/Show.S01" {
		t.Fatalf("state=%+v", state)
	}
	// 状态快照应包含动态统计与等待/历史数据。
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/state", nil)))
	if !env.Success {
		t.Fatalf("state failed: %s", env.Message)
	}
	var snap map[string]any
	_ = json.Unmarshal(env.Data, &snap)
	counts, _ := snap["counts"].(map[string]any)
	if counts["tracked"] != float64(1) || counts["dry_run"] != float64(1) {
		t.Fatalf("counts=%#v", counts)
	}
	if _, ok := snap["last_run"].(map[string]any); !ok {
		t.Fatalf("last_run should be last summary object: %#v", snap["last_run"])
	}
	if rows, ok := snap["overview_rows"].([]any); !ok || len(rows) == 0 {
		t.Fatalf("overview_rows missing: %#v", snap["overview_rows"])
	}
}

func TestRealMoveUsesControlledStorageMoveAndNotifies(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.downloadContexts["abcdef"] = "电视剧"
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.NotificationEnabled = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Moved != 1 || sum.Failed != 0 || len(sum.Records) != 1 {
		t.Fatalf("summary=%+v", sum)
	}
	if len(h.moveCalls) != 1 {
		t.Fatalf("move calls=%d", len(h.moveCalls))
	}
	req := h.moveCalls[0]
	if req.Storage != "local" || req.TargetPath != "/upload/tv" || req.SourceRoot != "/seed" || req.OnConflict != "skip" || req.DryRun {
		t.Fatalf("move request=%+v", req)
	}
	if len(req.Items) != 1 || req.Items[0].Path != "/seed/tv/Show.S01" || req.Items[0].Name != "Show.S01" {
		t.Fatalf("move items=%+v", req.Items)
	}
	if req.CleanupEmptyParents || len(req.PreserveDirs) != 0 {
		t.Fatalf("default move must not request empty-parent cleanup: %+v", req)
	}
	state := p.states[taskKey("qb", "abcdef")]
	if state.Stage != stageMoved || state.Destination != "/upload/tv/Show.S01" || state.Cleanup != "" || state.MediaType != "tv" {
		t.Fatalf("moved state=%+v", state)
	}
	if len(h.messages) != 1 {
		t.Fatalf("notifications=%d", len(h.messages))
	}
	msg := h.messages[0]
	if !strings.Contains(msg.Title, "保种") || !strings.Contains(msg.Text, "1 个") {
		t.Fatalf("notification=%+v", msg)
	}
	// 通知只包含任务名，不携带完整本地源/目标路径。
	if strings.Contains(msg.Text, "/seed") || strings.Contains(msg.Text, "/upload") {
		t.Fatalf("notification leaked paths: %q", msg.Text)
	}
	if got := sum.Records[0].Stage; got != stageMoved {
		t.Fatalf("record stage=%q", got)
	}
}

func TestRealMoveWithoutHostCapabilityDegradesClearly(t *testing.T) {
	h := newFakeHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	_ = p.Manifest()
	p.cfg = scanConfig(false)
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Failed != 1 || sum.Moved != 0 || len(h.moveCalls) != 0 {
		t.Fatalf("summary=%+v moveCalls=%d", sum, len(h.moveCalls))
	}
	rec := sum.Records[0]
	if rec.Stage != stageFailed || !strings.Contains(rec.Detail, "storage.move.v1") {
		t.Fatalf("record=%+v", rec)
	}
	if caps := p.capabilities(context.Background()); caps.StorageMove.Supported {
		t.Fatalf("storage move must be unsupported: %+v", caps.StorageMove)
	}
}

func TestCapabilitiesRequireManifestPermission(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	p := NewPlugin()
	p.host = h
	// 模拟一个未声明 storage:move / downloader:write 的旧安装包。
	m := futureManifest()
	perms := make([]string, 0, len(m.Permissions))
	for _, perm := range m.Permissions {
		if perm != pluginsdk.PermStorageMove && perm != pluginsdk.PermDownloaderWrite {
			perms = append(perms, perm)
		}
	}
	m.Permissions = perms
	installManifest(p, m)
	// 宿主宣告特性，但安装包未声明 storage:move -> 不得误报可用。
	caps := p.capabilities(context.Background())
	if caps.StorageMove.Supported || !strings.Contains(caps.StorageMove.Reason, "尚未声明") {
		t.Fatalf("caps=%+v", caps.StorageMove)
	}
	if !caps.CleanupHistory.Supported {
		t.Fatalf("other caps should be supported with future manifest/caps: %+v", caps)
	}
	if caps.DeleteTaskAfterMove.Supported || !strings.Contains(caps.DeleteTaskAfterMove.Reason, "downloader:write") {
		t.Fatalf("delete capability must require manifest downloader:write: %+v", caps.DeleteTaskAfterMove)
	}
	// 未来安装包声明权限后即可启用真实移动。
	p2 := NewPlugin()
	p2.host = h
	installManifest(p2, futureManifest())
	c2 := p2.capabilities(context.Background())
	if !c2.StorageMove.Supported || !c2.DeleteTaskAfterMove.Supported || !c2.MediaTypeContext.Supported {
		t.Fatalf("full manifest should support move/delete/media: %+v", c2)
	}
}

func TestDeleteTaskAfterMoveDegradesUntilGenerationFeature(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	// 模拟宿主已支持受控移动与代际校验，但插件包还未声明 downloader:write。
	m := futureManifest()
	perms := make([]string, 0, len(m.Permissions))
	for _, perm := range m.Permissions {
		if perm != pluginsdk.PermDownloaderWrite {
			perms = append(perms, perm)
		}
	}
	m.Permissions = perms
	installManifest(p, m)
	p.cfg = scanConfig(false)
	p.cfg.DeleteTaskAfterMove = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Moved != 1 || sum.TasksDeleted != 0 || len(h.deleteCalls) != 0 {
		t.Fatalf("summary=%+v deleteCalls=%d", sum, len(h.deleteCalls))
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.TaskDeleted || !strings.Contains(st.TaskDeleteError, "downloader:write") {
		t.Fatalf("state should carry degradation reason: %+v", st)
	}
	// 保留的未来调用：特性 + 权限 + added_on 齐备时才会发起，并要求 added_on 代际校验。
	h2 := newFakeHost()
	h2.caps = futureCaps()
	h2.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	h2.deleteOK = true
	p2 := NewPlugin()
	p2.host = h2
	installManifest(p2, futureManifest())
	p2.cfg = scanConfig(false)
	p2.cfg.DeleteTaskAfterMove = true
	sum2, err := p2.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	if sum2.Moved != 1 || sum2.TasksDeleted != 1 || len(h2.deleteCalls) != 1 {
		t.Fatalf("summary2=%+v deleteCalls=%d", sum2, len(h2.deleteCalls))
	}
	req := h2.deleteCalls[0]
	if req.Hash == "" || req.DeleteFiles || req.AddedOn == nil || *req.AddedOn != 1700000000 {
		t.Fatalf("delete request must be non-destructive + generation-checked: %+v", req)
	}
	if st2 := p2.states[taskKey("qb", "abcdef")]; !st2.TaskDeleted || st2.TaskDeleteError != "" {
		t.Fatalf("state=%+v", st2)
	}
}

func TestRunGCKeepsUnreadableDownloaderAndRemovesDisappearedState(t *testing.T) {
	h := newFakeHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{{"hash": "newhash", "name": "New", "save_path": "/seed/tv", "completed": false}}},
		{Name: "tr", Type: "transmission", Error: "连接超时"},
	}
	p := NewPlugin()
	p.host = h
	_ = p.Manifest()
	p.cfg = scanConfig(false)
	p.states = map[string]TaskState{
		taskKey("qb", "old"):  {Key: taskKey("qb", "old"), Downloader: "qb", Stage: stageWaiting, Name: "Old"},
		taskKey("tr", "keep"): {Key: taskKey("tr", "keep"), Downloader: "tr", Stage: stageWaiting, Name: "Keep"},
	}
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.StaleTasksRemoved != 1 {
		t.Fatalf("stale removed=%d", sum.StaleTasksRemoved)
	}
	if _, ok := p.states[taskKey("qb", "old")]; ok {
		t.Fatal("disappeared task on readable downloader was not GC'd")
	}
	if _, ok := p.states[taskKey("tr", "keep")]; !ok {
		t.Fatal("state of failed/unreadable downloader must be kept")
	}
	if len(sum.DownloaderErrors) == 0 || !strings.Contains(sum.DownloaderErrors[0], "tr") {
		t.Fatalf("downloader error not reported: %+v", sum.DownloaderErrors)
	}
}

func cleanupTestState() TaskState {
	return TaskState{
		Key: taskKey("qb", "h1"), Hash: "h1", Downloader: "qb", Name: "Show", Stage: stageMoved,
		SourcePath: "/seed/tv/Show", SavePath: "/seed/tv", Cleanup: "",
	}
}

func cleanupTestHost() *fakeHost {
	h := newFakeHost()
	h.histories = []pluginsdk.TransferHistoryEntry{
		{ID: 1, SrcPath: "/seed/tv/Show/ep1.mkv", SrcStorage: "local", DestPath: "/media/Show/ep1.mkv", DestStorage: "local", Mode: "link", DownloadHash: "h1", Status: true},
		{ID: 2, SrcPath: "/seed/tv/Other/ep1.mkv", SrcStorage: "local", Mode: "link", DownloadHash: "h1", Status: true},
		{ID: 3, SrcPath: "/seed/tv/Show/ep1.mkv", SrcStorage: "local", Mode: "upload", DownloadHash: "h1", Status: true},
		{ID: 4, SrcPath: "/elsewhere/Show/ep1.mkv", SrcStorage: "local", Mode: "link", DownloadHash: "h1", Status: true},
	}
	return h
}

func TestCleanupHistoryPreviewThenActualMarksDone(t *testing.T) {
	h := cleanupTestHost()
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(true) // 预演模式
	p.cfg.CleanupHistoryEnabled = true
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}

	// 1) 显式预演：只统计匹配，不删除、不标记。
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", map[string]any{"dry_run": true})))
	if !env.Success {
		t.Fatalf("preview failed: %s", env.Message)
	}
	var preview CleanupResult
	_ = json.Unmarshal(env.Data, &preview)
	if preview.Matched != 1 || preview.Deleted != 0 || preview.MarkedDone != 0 || !preview.DryRun {
		t.Fatalf("preview=%+v", preview)
	}
	if len(h.delHistory) != 0 {
		t.Fatal("preview must not delete history")
	}
	if p.states[taskKey("qb", "h1")].Cleanup == "done" {
		t.Fatal("preview must not mark cleanup done")
	}

	// 2) 真实模式 + history_media：删除历史 + 入库目标 + STRM（DeleteDest/DeleteSTRM=true），先保留源。
	p.cfg.DryRun = false
	p.cfg.CleanupDeleteScope = "history_media"
	env = decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", map[string]any{"dry_run": false})))
	if !env.Success {
		t.Fatalf("cleanup failed: %s", env.Message)
	}
	var actual CleanupResult
	_ = json.Unmarshal(env.Data, &actual)
	if actual.Matched != 1 || actual.Deleted != 1 || actual.Failed != 0 || actual.MarkedDone != 1 {
		t.Fatalf("actual=%+v", actual)
	}
	if len(h.delHistory) != 1 {
		t.Fatalf("delete calls=%d", len(h.delHistory))
	}
	req := h.delHistory[0]
	if req.ID != 1 || req.DeleteSrc || !req.DeleteDest || !req.DeleteSTRM {
		t.Fatalf("history_media request=%+v", req)
	}
	if p.states[taskKey("qb", "h1")].Cleanup != "done" {
		t.Fatalf("state not marked done: %+v", p.states[taskKey("qb", "h1")])
	}
	if !p.handledHistory[1] {
		t.Fatal("handled history id not remembered")
	}
	if len(h.histories) != 3 {
		t.Fatalf("fake history remaining=%d (only ID 1 should be deleted)", len(h.histories))
	}
}

func TestCleanupHistoryFailureStaysPending(t *testing.T) {
	h := cleanupTestHost()
	h.delHistoryErr[1] = errors.New("宿主删除失败")
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupHistoryEnabled = true
	p.cfg.CleanupDeleteScope = "history_media"
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", nil)))
	if env.Success {
		t.Fatalf("expected failure envelope: %s", env.Message)
	}
	var res CleanupResult
	_ = json.Unmarshal(env.Data, &res)
	if res.Failed != 1 || res.Deleted != 0 || res.MarkedDone != 0 {
		t.Fatalf("result=%+v", res)
	}
	if p.states[taskKey("qb", "h1")].Cleanup == "done" {
		t.Fatal("failed cleanup must stay pending")
	}
	if len(h.delHistory) != 1 || h.delHistory[0].DeleteSrc || !h.delHistory[0].DeleteDest || !h.delHistory[0].DeleteSTRM {
		t.Fatalf("media flags mismatch: %+v", h.delHistory)
	}
}

func TestCleanupUnsupportedFailsClosed(t *testing.T) {
	h := cleanupTestHost()
	h.caps.Features = nil // 宿主未宣告整理历史删除特性
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", nil)))
	if env.Success || !strings.Contains(env.Message, "transfer.history_delete.v1") {
		t.Fatalf("unsupported cleanup should fail clearly: %+v", env)
	}
	if len(h.delHistory) != 0 || p.states[taskKey("qb", "h1")].Cleanup == "done" {
		t.Fatal("unsupported cleanup must not delete/mark")
	}
}

// Neo v1.0.16 安全契约：delete_src 不再隐式删种，源文件档在宿主宣告
// transfer.history_delete_guard.v1 时可用于 source 档场景；STRM 仅在 *_strm 档显式传递。
func TestCleanupSourceScopesUseDeleteGuardContract(t *testing.T) {
	for _, tc := range []struct {
		scope    string
		wantSTRM bool
	}{
		{"history_source_media", false},
		{"history_source_media_strm", true},
	} {
		h := cleanupTestHost()
		p := NewPlugin()
		p.host = h
		installManifest(p, futureManifest())
		p.cfg = scanConfig(false)
		p.cfg.CleanupDeleteScope = tc.scope
		p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
		env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", nil)))
		if !env.Success {
			t.Fatalf("scope %s failed: %s", tc.scope, env.Message)
		}
		if len(h.delHistory) != 1 {
			t.Fatalf("scope %s delete calls=%d", tc.scope, len(h.delHistory))
		}
		req := h.delHistory[0]
		if !req.DeleteSrc || !req.DeleteDest || req.DeleteSTRM != tc.wantSTRM {
			t.Fatalf("scope %s request=%+v", tc.scope, req)
		}
	}
}

// 旧宿主缺少 transfer.history_delete_guard.v1 时，包含源文件/STRM 的范围必须 fail-closed，
// 但仅删除整理历史记录的 history 档仍可执行。
func TestCleanupGuardMissingFailsClosedByScope(t *testing.T) {
	h := cleanupTestHost()
	h.caps.Features = []string{
		pluginsdk.HostFeatureTransferHistoryDelete,
		pluginsdk.HostFeatureStorageDelete,
		pluginsdk.HostFeatureHistoryRead,
		pluginsdk.HostFeatureStorageBridge,
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupDeleteScope = "history_source_media"
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", nil)))
	if env.Success || !strings.Contains(env.Message, "transfer.history_delete_guard.v1") {
		t.Fatalf("missing delete guard must fail closed: %+v", env)
	}
	if len(h.delHistory) != 0 {
		t.Fatalf("missing guard must not call delete: %+v", h.delHistory)
	}

	// 仅删除记录不涉及源文件/STRM，旧宿主仍可执行。
	p.cfg.CleanupDeleteScope = "history"
	env = decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", nil)))
	if !env.Success {
		t.Fatalf("history scope should remain supported without guard: %s", env.Message)
	}
	if len(h.delHistory) != 1 || h.delHistory[0].DeleteSrc || h.delHistory[0].DeleteDest || h.delHistory[0].DeleteSTRM {
		t.Fatalf("history scope request=%+v", h.delHistory)
	}
}

func TestCleanupFallsBackToFullHistoryForLegacyRecordsWithoutHash(t *testing.T) {
	h := newFakeHost()
	h.histories = []pluginsdk.TransferHistoryEntry{
		{ID: 11, SrcPath: "/seed/tv/Show/ep1.mkv", SrcStorage: "local", DestPath: "/media/Show/ep1.mkv", DestStorage: "local", Mode: "link", Status: true},
		{ID: 12, SrcPath: "/seed/tv/Other/ep1.mkv", SrcStorage: "local", Mode: "link", Status: true},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupDeleteScope = "history"
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", nil)))
	if !env.Success {
		t.Fatalf("fallback cleanup failed: %s", env.Message)
	}
	var res CleanupResult
	_ = json.Unmarshal(env.Data, &res)
	if res.Matched != 1 || res.Deleted != 1 || res.MarkedDone != 1 {
		t.Fatalf("result=%+v", res)
	}
	if len(h.delHistory) != 1 || h.delHistory[0].ID != 11 || h.delHistory[0].DeleteSrc || h.delHistory[0].DeleteDest {
		t.Fatalf("fallback delete request=%+v", h.delHistory)
	}
	if p.states[taskKey("qb", "h1")].Cleanup != "done" {
		t.Fatalf("state=%+v", p.states[taskKey("qb", "h1")])
	}
}

func TestAutoCleanupRunsEvenWhenNoNewMoves(t *testing.T) {
	h := cleanupTestHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupHistoryEnabled = true
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Cleanup == nil || !sum.Cleanup.Enabled || sum.Cleanup.Deleted != 1 || sum.Cleanup.MarkedDone != 1 {
		t.Fatalf("auto cleanup summary=%+v", sum.Cleanup)
	}
	if len(h.delHistory) != 1 || p.states[taskKey("qb", "h1")].Cleanup != "done" {
		t.Fatalf("auto cleanup did not delete/mark: calls=%d state=%+v", len(h.delHistory), p.states[taskKey("qb", "h1")])
	}
}

func TestUISchemaExposesParityFieldsAndStatusTables(t *testing.T) {
	p := NewPlugin()
	schema, err := p.UISchema(context.Background())
	if err != nil {
		t.Fatalf("ui: %v", err)
	}
	if len(schema.Tabs) != 3 {
		t.Fatalf("tabs=%d", len(schema.Tabs))
	}
	keys := map[string]bool{}
	for _, tab := range schema.Tabs {
		for _, sec := range tab.Sections {
			for _, f := range sec.Fields {
				keys[f.Key] = true
			}
		}
	}
	for _, k := range []string{"cleanup_history_enabled", "cleanup_delete_scope", "delete_task_after_move", "dashboard_widget", "run_once"} {
		if !keys[k] {
			t.Fatalf("missing form field %s", k)
		}
	}
	paths := map[string]bool{}
	for _, tab := range schema.Tabs {
		for _, sec := range tab.Sections {
			if sec.DataPath != "" {
				paths[sec.DataPath] = true
			}
		}
	}
	for _, pth := range []string{"overview_rows", "waiting", "moved_tasks", "history"} {
		if !paths[pth] {
			t.Fatalf("missing data table path %s", pth)
		}
	}
	if len(schema.KPIs) != 4 || len(schema.HeaderActions) != 2 {
		t.Fatalf("kpis=%d actions=%d", len(schema.KPIs), len(schema.HeaderActions))
	}
}

func TestForceCleanupResetsOnlyPendingMoved(t *testing.T) {
	p := NewPlugin()
	p.host = newFakeHost()
	p.cfg = scanConfig(false)
	p.states = map[string]TaskState{
		"qb|pending": {Key: "qb|pending", Stage: stageMoved, Cleanup: "failed", Downloader: "qb"},
		"qb|done":    {Key: "qb|done", Stage: stageMoved, Cleanup: "done", Downloader: "qb"},
		"qb|waiting": {Key: "qb|waiting", Stage: stageWaiting, Downloader: "qb"},
	}
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/force_cleanup", nil)))
	if !env.Success {
		t.Fatalf("force cleanup failed: %s", env.Message)
	}
	var data struct {
		Marked int `json:"marked"`
	}
	_ = json.Unmarshal(env.Data, &data)
	if data.Marked != 1 {
		t.Fatalf("marked=%d", data.Marked)
	}
	if p.states["qb|pending"].Cleanup != "" || p.states["qb|done"].Cleanup != "done" || p.states["qb|waiting"].Stage != stageWaiting {
		t.Fatalf("states=%+v", p.states)
	}
}

func TestManualRunDisabledIsSkipped(t *testing.T) {
	h := newFakeHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	_ = p.Manifest()
	p.cfg = scanConfig(true)
	p.cfg.Enabled = false
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Scanned != 0 || !strings.Contains(sum.Message, "未启用") {
		t.Fatalf("summary=%+v", sum)
	}
	if len(p.history) != 0 || len(h.moveCalls) != 0 {
		t.Fatal("disabled manual run must not record or move")
	}
	// 显式预演仍可在未启用时执行，用于部署前确认路径。
	sum2, err := p.run(context.Background(), "scan", true)
	if err != nil || sum2.Scanned != 1 || sum2.Skipped != 1 {
		t.Fatalf("scan should work while disabled: %+v err=%v", sum2, err)
	}
}

func TestInitRejectsEnabledConfigOutsideHostRoots(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.directories = []pluginsdk.DirectoryMapping{{Storage: "local", DownloadPath: "/downloads", LibraryStorage: "local", LibraryPath: "/library", StrmPath: "/strm"}}
	// 宿主 storage/list 对白名单外路径返回 403；插件不得用 storage/list 探测把越界路径放行。
	h.storageListErrs = map[string]error{"local|/outside/seed": errors.New("安全拦截：目标路径不在已配置的本地根目录范围之内")}
	p := NewPlugin()
	_, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "dir_pairs": "/outside/seed => /downloads/upload",
	}})
	if err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected enabled config boundary error, got %v", err)
	}
}

func TestInitDoesNotOverwriteBackupBeforeEnabledValidation(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.directories = []pluginsdk.DirectoryMapping{{Storage: "local", DownloadPath: "/downloads", LibraryStorage: "local", LibraryPath: "/library", StrmPath: "/strm"}}
	h.storageListErrs = map[string]error{"local|/outside/seed": errors.New("安全拦截：目标路径不在已配置的本地根目录范围之内")}
	h.putKV(kvConfigBackupKey, ConfigBackup{SavedAt: "known-good", Config: map[string]any{
		"enabled": true, "dir_pairs": "/downloads/seed => /library/upload", "min_seed_hours": 72,
	}})
	p := NewPlugin()
	_, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "dir_pairs": "/outside/seed => /downloads/upload", "min_seed_hours": 72,
	}})
	if err == nil {
		t.Fatal("expected enabled config validation error")
	}
	var backup ConfigBackup
	if !h.getKV(kvConfigBackupKey, &backup) || backup.SavedAt != "known-good" || backup.Config["dir_pairs"] != "/downloads/seed => /library/upload" {
		t.Fatalf("invalid enabled config overwrote recovery backup: %+v", backup)
	}
}

func TestInitAcceptsEnabledConfigInsideHostRoots(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.directories = []pluginsdk.DirectoryMapping{{Storage: "local", DownloadPath: "/downloads", LibraryStorage: "local", LibraryPath: "/library", StrmPath: "/strm"}}
	p := NewPlugin()
	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "dir_pairs": "/downloads/seed => /downloads/upload",
	}})
	if err != nil || resp == nil || !resp.Enabled {
		t.Fatalf("expected enabled init, resp=%+v err=%v", resp, err)
	}
}

// 宿主 #510 对齐 storage/move 后，/host/v1/storage/list 与目录选择器会接受已启用下载器的
// 本地保存根，而这些根不一定出现在 /host/v1/directories。插件保存/启用校验以 storage/list
// 的实际授权结果作为补充判据，避免宿主选择器可选、插件却拒绝保存。
func TestInitAcceptsDownloaderRootViaStorageList(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.directories = []pluginsdk.DirectoryMapping{{Storage: "local", DownloadPath: "/downloads", LibraryStorage: "local", LibraryPath: "/library", StrmPath: "/strm"}}
	h.storageEntries = map[string][]pluginsdk.StorageEntry{
		"local|/seeding":        {{Name: "show", Path: "/seeding/show", IsDir: true}},
		"local|/library/upload": {{Name: "movie", Path: "/library/upload/movie", IsDir: true}},
	}
	p := NewPlugin()
	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "dir_pairs": "/seeding => /library/upload",
	}})
	if err != nil || resp == nil || !resp.Enabled {
		t.Fatalf("downloader root accepted by host storage/list should pass: resp=%+v err=%v", resp, err)
	}
}

func TestMoveRequestDelegatesEmptyParentCleanupToHost(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.directories = []pluginsdk.DirectoryMapping{{Storage: "local", DownloadPath: "/seed", LibraryStorage: "local", LibraryPath: "/upload"}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = true
	state := TaskState{SourcePath: "/seed/tv/Show/Show.mkv", SavePath: "/seed/tv", Stage: stageMoved}
	if !p.capabilities(context.Background()).CleanupEmptyParents.Supported {
		t.Fatal("storage.move cleanup capability should be available")
	}
	// The request is asserted by the real move test below; this test only verifies
	// that the old plugin-side deletion path is no longer used.
	if len(h.deleteDirs) != 0 || state.ParentRemoved {
		t.Fatalf("plugin performed an out-of-band parent delete: %+v state=%+v", h.deleteDirs, state)
	}
	// Configured real run must pass the host-native cleanup contract.
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = true
	installManifest(p, futureManifest())
	if _, err := p.run(context.Background(), "manual", false); err != nil {
		t.Fatal(err)
	}
	if len(h.moveCalls) != 1 || !h.moveCalls[0].CleanupEmptyParents || len(h.moveCalls[0].PreserveDirs) != 2 {
		t.Fatalf("move cleanup contract=%+v", h.moveCalls)
	}
}

func TestScheduledThrottleIndependentFromManualRun(t *testing.T) {
	h := newFakeHost()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{}}}
	p := NewPlugin()
	p.host = h
	_ = p.Manifest()
	p.cfg = scanConfig(true)
	// 手动运行不应刷新计划巡检节流时间。
	if _, err := p.run(context.Background(), "manual", false); err != nil {
		t.Fatalf("manual: %v", err)
	}
	if _, err := p.run(context.Background(), "scheduled", false); err != nil {
		t.Fatalf("first scheduled: %v", err)
	}
	if p.lastScheduled.IsZero() {
		t.Fatal("scheduled run did not record lastScheduled")
	}
	sum, err := p.run(context.Background(), "scheduled", false)
	if err != nil {
		t.Fatalf("second scheduled: %v", err)
	}
	if sum.Scanned != 0 || !strings.Contains(sum.Message, "间隔未到") {
		t.Fatalf("expected throttled, got %+v", sum)
	}
	if len(p.history) != 2 {
		t.Fatalf("history=%d (manual + first scheduled only)", len(p.history))
	}
}

func TestStateJSONUsesSnakeCaseContract(t *testing.T) {
	raw, err := json.Marshal(TaskState{Key: "qb|h", Stage: stageMoved, SeedSeconds: 1.5, UpdatedAt: "t"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, key := range []string{`"key"`, `"stage"`, `"seed_seconds"`, `"updated_at"`} {
		if !strings.Contains(text, key) {
			t.Fatalf("missing JSON key %s in %s", key, text)
		}
	}
	if strings.Contains(text, `"Key"`) {
		t.Fatalf("unexpected Go field name in JSON: %s", text)
	}
}

func TestStateStoreAndFlushRoundTrip(t *testing.T) {
	h := newFakeHost()
	p := NewPlugin()
	p.host = h
	p.cfg = scanConfig(true)
	p.states = map[string]TaskState{"qb|h": {Key: "qb|h", Stage: stageWaiting, Downloader: "qb"}}
	p.lastScheduled = p.lastScheduled.AddDate(2026, 0, 1)
	p.flush(context.Background())
	p2 := NewPlugin()
	p2.host = h
	p2.loadKV(context.Background())
	if _, ok := p2.states["qb|h"]; !ok {
		t.Fatalf("state did not round-trip: %+v", p2.states)
	}
	if p2.lastScheduled.IsZero() {
		t.Fatal("lastScheduled did not round-trip")
	}
}

func TestStatusSnapshotCapabilities(t *testing.T) {
	h := newFakeHost()
	p := NewPlugin()
	p.host = h
	_ = p.Manifest()
	p.cfg = scanConfig(true)
	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/state", nil)))
	var snap struct {
		Capabilities CapabilitySet  `json:"capabilities"`
		OverviewRows []OverviewRow  `json:"overview_rows"`
		ConfigBackup map[string]any `json:"config_backup"`
	}
	_ = json.Unmarshal(env.Data, &snap)
	if snap.Capabilities.StorageMove.Supported {
		t.Fatal("v1.0.15 manifest should not claim storage move")
	}
	if !snap.Capabilities.CleanupHistory.Supported {
		t.Fatalf("cleanup capability should be ready: %+v", snap.Capabilities.CleanupHistory)
	}
	if len(snap.OverviewRows) == 0 || snap.ConfigBackup["available"] != false {
		t.Fatalf("snap=%+v", snap)
	}
}

func TestCleanupErrorFormatting(t *testing.T) {
	// 防止错误辅助函数把普通错误误判为“记录已不存在”。
	if !isTransferNotFound(fmt.Errorf("整理历史记录不存在")) || isTransferNotFound(errors.New("权限不足")) {
		t.Fatal("isTransferNotFound mismatch")
	}
	if isTransferNotFound(nil) {
		t.Fatal("nil must not be not-found")
	}
}

func TestDownloadContextMediaTypeSelectsTypedPair(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.downloadContexts["abcdef"] = "电视剧"
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{{
		"hash": "ABCDEF", "name": "Show", "save_path": "/seed/common",
		"content_path": "/seed/common/Show", "completed": true, "seeding_time": 80 * 3600.0,
		"tags": []string{}, "added_on": 1700000000.0,
	}}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(true)
	p.cfg.DirPairs = "电影 | movie | /seed/common => /upload/movie\n剧集 | tv | /seed/common => /upload/tv"
	sum, err := p.run(context.Background(), "scan", true)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.MediaType != "tv" || st.PairMediaType != "tv" || st.PairName != "剧集" {
		t.Fatalf("download context media type not applied: %+v", st)
	}
	if st.Destination != "/upload/tv/Show" {
		t.Fatalf("destination should use tv row: %q", st.Destination)
	}
	if sum.Skipped != 1 || len(h.moveCalls) != 1 {
		t.Fatalf("dry run summary=%+v moveCalls=%d", sum, len(h.moveCalls))
	}
	if !h.moveCalls[0].DryRun {
		t.Fatalf("dry-run host preflight must use dry_run=true: %+v", h.moveCalls[0])
	}
	if !strings.Contains(st.Detail, "dry_run 校验通过") {
		t.Fatalf("dry-run detail should record host validation: %q", st.Detail)
	}
}

func TestMoveSourceRemainingMarksMovedWithWarning(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	h.moveResp = &pluginsdk.StorageMoveResponse{
		Success: false, Storage: "local", TargetPath: "/upload/tv", Total: 1, SourceRemainingCount: 1,
		Message: "部分条目目标已落位但源清理失败（source_remaining=1）",
		Items: []pluginsdk.StorageMoveItemResult{{
			SourcePath: "/seed/tv/Show.S01", TargetPath: "/upload/tv/Show.S01",
			Status: pluginsdk.StorageMoveStatusSourceRemaining, SourceRemaining: true,
			Method: pluginsdk.StorageMoveMethodCopyDelete, Error: "源文件删除失败: permission denied",
		}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.NotificationEnabled = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Moved != 1 || sum.SourceRemaining != 1 || sum.Failed != 0 || sum.Skipped != 0 {
		t.Fatalf("summary=%+v", sum)
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.Stage != stageMoved || !st.SourceRemaining || st.Destination != "/upload/tv/Show.S01" || !strings.Contains(st.Detail, "源文件清理失败") {
		t.Fatalf("source-remaining state=%+v", st)
	}
	if len(h.messages) != 1 || !strings.Contains(h.messages[0].Text, "源文件残留") {
		t.Fatalf("notification should warn source remaining: %+v", h.messages)
	}
}

func TestDeleteTaskWithoutAddedOnRefusesHashOnly(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	task := scanTask()
	delete(task, "added_on")
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{task}}}
	h.deleteOK = true
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.DeleteTaskAfterMove = true
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sum.Moved != 1 || sum.TasksDeleted != 0 || len(h.deleteCalls) != 0 {
		t.Fatalf("summary=%+v deleteCalls=%d", sum, len(h.deleteCalls))
	}
	st := p.states[taskKey("qb", "abcdef")]
	if st.TaskDeleted || !strings.Contains(st.TaskDeleteError, "added_on") {
		t.Fatalf("missing added_on must fail closed: %+v", st)
	}
}

func TestManifestTargetsHostCapabilities(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != pluginID || m.Version != pluginVersion || m.Name != "硬盘守卫" || m.Runtime != "binary" {
		t.Fatalf("manifest identity mismatch: %+v", m)
	}
	if strings.TrimSpace(m.MinCoreVersion) == "" {
		t.Fatal("min_core_version must be declared")
	}
	if ok, _ := pluginsdk.IsCoreVersionCompatible("v1.0.0", m.MinCoreVersion, m.MaxCoreVersion); ok {
		t.Fatalf("v1.0.0 must be rejected by min_core_version=%s", m.MinCoreVersion)
	}
	for _, hostVersion := range []string{m.MinCoreVersion, "v2.0.0-go"} {
		if ok, reason := pluginsdk.IsCoreVersionCompatible(hostVersion, m.MinCoreVersion, m.MaxCoreVersion); !ok {
			t.Fatalf("host %s should satisfy min_core_version=%s: %s", hostVersion, m.MinCoreVersion, reason)
		}
	}
	for _, perm := range []string{
		pluginsdk.PermStorageMove, pluginsdk.PermDownloaderWrite, pluginsdk.PermStorageDelete,
		pluginsdk.PermTransferRead, pluginsdk.PermTransferWrite, pluginsdk.PermDownloaderRead,
	} {
		if !m.HasPermission(perm) {
			t.Fatalf("manifest missing permission %s", perm)
		}
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != pluginsdk.MountProtocolIframe {
		t.Fatalf("hybrid iframe ui mismatch: %+v", m.UI)
	}
	if !m.HasPermission(pluginsdk.PermUIESM) {
		t.Fatal("manifest missing ui:esm permission")
	}
	if !m.HTTPProxy.Enabled {
		t.Fatal("http_proxy must be enabled for iframe bridge fetch")
	}
	if m.UI.DashboardWidget == nil || m.UI.DashboardWidget.DataAction != "/state" {
		t.Fatalf("declarative dashboard widget must remain available: %+v", m.UI.DashboardWidget)
	}
}
