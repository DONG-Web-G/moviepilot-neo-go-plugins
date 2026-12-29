package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 热重载时内存已有未落盘变更（含已移除条目）：不得再合并 KV 旧条目把已完成的待跟踪项复活。
func TestRound5InitPendingDirtyDoesNotResurrectRemoved(t *testing.T) {
	host, mock := newTTMockHost(t)
	oldHash := ttHash(71)
	preset := map[string]pendingRemoval{
		oldHash + "|oldsrc|olddst": {Schema: 2, Hash: oldHash, SourceDownloader: "oldsrc", TargetDownloader: "olddst", DeleteSource: true},
	}
	raw, _ := json.Marshal(preset)
	mock.mu.Lock()
	mock.kv = map[string]json.RawMessage{kvPendingRemovals: raw}
	mock.mu.Unlock()

	p := NewPlugin()
	p.pendingRemovals = map[string]pendingRemoval{}
	p.pendingDirty = true
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	p.mu.Lock()
	_, resurrected := p.pendingRemovals[oldHash+"|oldsrc|olddst"]
	p.mu.Unlock()
	if resurrected {
		t.Fatal("Init with pendingDirty memory must not merge stale KV pending entries back")
	}
}

func TestRound5ReconcileKeepsPendingWhenHostSnapshotsUnavailable(t *testing.T) {
	host, _ := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg.Enabled = true
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "dst"
	h := ttHash(72)
	key := h + "|src|dst"
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: h, Name: "ep", SourceDownloader: "src", TargetDownloader: "dst", DeleteSource: true})

	// 本轮下载器快照整体获取失败（空 map）：绝不能把所有待跟踪条目当成目标下载器不存在而清空。
	removed, _ := p.reconcilePendingRemovals(context.Background(), host, p.cfg, map[string]targetSnapshot{}, nil, nil)
	if removed != 0 {
		t.Fatalf("expected no removal, got %d", removed)
	}
	p.mu.RLock()
	_, kept := p.pendingRemovals[key]
	p.mu.RUnlock()
	if !kept {
		t.Fatal("pending entry must be kept when host snapshot is unavailable")
	}
	if statuses := collectHistoryStatuses(p); len(statuses) != 0 {
		t.Fatalf("must not record stop-tracking history for unavailable snapshot, got %v", statuses)
	}
}

func TestRound5PendingReadErrorAndDeleteFailureCapped(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg.Enabled = true
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "dst"

	// 1) 目标下载器连续读取失败达到上限 → 停止跟踪并记录，绝不删源。
	hRead := ttHash(73)
	readKey := hRead + "|src|dst"
	p.mu.Lock()
	p.pendingRemovals = map[string]pendingRemoval{
		readKey: {Schema: 3, Hash: hRead, SourceAddedOn: 1700000000, Name: "readerr", SourceDownloader: "src", TargetDownloader: "dst", DeleteSource: true, ReadErrors: maxPendingReadErrors - 1},
	}
	p.mu.Unlock()
	removed, _ := p.reconcilePendingRemovals(context.Background(), host, p.cfg, map[string]targetSnapshot{"dst": {err: "connection refused"}}, nil, nil)
	if removed != 0 {
		t.Fatalf("read-error stop must not count as removed, got %d", removed)
	}
	p.mu.RLock()
	_, stillThere := p.pendingRemovals[readKey]
	p.mu.RUnlock()
	if stillThere {
		t.Fatal("pending entry should be dropped after reaching read-error cap")
	}
	if !containsStatus(collectHistoryStatuses(p), "目标读取失败停止跟踪") {
		t.Fatalf("expected read-error stop history, got %v", collectHistoryStatuses(p))
	}
	if len(mock.deleteReqs) != 0 {
		t.Fatalf("must never delete source on read error, got %#v", mock.deleteReqs)
	}

	// 2) 删除源任务连续失败达到上限 → 停止跟踪并记录错误，不再无限滞留。
	hDel := ttHash(74)
	delKey := hDel + "|src|dst"
	p.mu.Lock()
	p.pendingRemovals = map[string]pendingRemoval{
		delKey: {Schema: 3, Hash: hDel, SourceAddedOn: 1700000000, Name: "delfail", SourceDownloader: "src", TargetDownloader: "dst", DeleteSource: true, DeleteFails: maxPendingDeleteFails - 1},
	}
	p.mu.Unlock()
	mock.onDelete = func(req pluginsdk.DeleteTorrentRequest) (int, any) {
		return 200, pluginsdk.DeleteTorrentResponse{Deleted: false, Message: "disk busy"}
	}
	snaps := []pluginsdk.DownloaderSnapshot{ttTargetSnap("dst", ttSeedState(hDel, "seeding", 100, true))}
	removed, _ = p.reconcilePendingRemovals(context.Background(), host, p.cfg, buildTargetSnapshots(snaps), nil, nil)
	if removed != 0 {
		t.Fatalf("delete failure stop must not count as removed, got %d", removed)
	}
	p.mu.RLock()
	_, stillThere = p.pendingRemovals[delKey]
	p.mu.RUnlock()
	if stillThere {
		t.Fatal("pending entry should be dropped after reaching delete-failure cap")
	}
	if !containsStatus(collectHistoryStatuses(p), "删除源任务失败停止跟踪") {
		t.Fatalf("expected delete-failure stop history, got %v", collectHistoryStatuses(p))
	}
}

func TestRound5InvalidCronRejectedAndLegacyCredentialsHidden(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{"cron": "0 2 * * *"})
	if p.cfg.Cron != "0 2 * * *" {
		t.Fatalf("valid 5-field cron should apply, got %q", p.cfg.Cron)
	}
	// 非 5 段表达式宿主解析会失败静默不调度：保留原值而不是写入无效周期。
	p.applyConfigMap(map[string]any{"cron": "0 2 * *"})
	if p.cfg.Cron != "0 2 * * *" {
		t.Fatalf("invalid cron must keep previous value, got %q", p.cfg.Cron)
	}
	p.applyConfigMap(map[string]any{"cron": ""})
	if p.cfg.Cron != "" {
		t.Fatalf("explicit empty cron must still clear schedule, got %q", p.cfg.Cron)
	}

	p.cfg.FromHost = "http://user:pass@127.0.0.1:8080"
	p.cfg.FromUser = "user"
	p.cfg.FromPass = "secret"
	p.cfg.ToHost = "http://u:p@127.0.0.1:9091"
	p.cfg.ToPass = "secret2"
	m := p.publicConfigMapLocked()
	for _, k := range []string{"from_host", "from_user", "from_pass", "to_host", "to_user", "to_pass"} {
		if _, ok := m[k]; ok {
			t.Fatalf("public config must hide legacy credential field %q", k)
		}
	}
	if m["from_type"] != p.cfg.FromType {
		t.Fatalf("non-credential legacy field should remain visible, got %#v", m["from_type"])
	}
}

func TestRound5UpdatePendingDoesNotResurrectRemovedEntry(t *testing.T) {
	p := NewPlugin()
	h := ttHash(75)
	key := h + "|src|dst"
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: h, Name: "x", SourceDownloader: "src", TargetDownloader: "dst"})
	p.removePendingRemoval(context.Background(), key)
	p.updatePendingRemoval(key, pendingRemoval{Hash: h, Name: "x", DeleteFails: 3})
	if len(p.pendingRemovals) != 0 {
		t.Fatalf("update on removed key must not resurrect entry, got %#v", p.pendingRemovals)
	}
}

func containsStatus(statuses []string, want string) bool {
	for _, s := range statuses {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

func TestRound5UIFrontendGuards(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html failed: %v", err)
	}
	html := string(raw)
	for _, want := range []string{
		"if (h > 4096) h = 4096;",
		"var themeApplied = false;",
		"if (!themeApplied && n < 6)",
		"askConfirm('清空运行记录'",
		`id="confirm-overlay"`,
		"if (btn.disabled) return;",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("TT ui missing %q", want)
		}
	}
	if strings.Contains(html, "window.confirm(") {
		t.Fatal("host iframe sandbox has no allow-modals; window.confirm() would silently return false")
	}
}

func TestRound5AlreadyExistsHonorsDeleteDuplicate(t *testing.T) {
	host, mock := newTTMockHost(t)
	h := ttHash(76)
	dstHash := ttHash(77)
	srcTorrent := ttSeedState(h, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "dst", Type: "qbittorrent", Torrents: []map[string]any{ttSeedState(dstHash, "seeding", 100, true)}},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true, AlreadyExists: true, Hash: dstHash, SourceHash: h}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "dst", DeleteDuplicate: true}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "去重删源 1 个") {
		t.Fatalf("alreadyExists response with DeleteDuplicate must remove source, got %q", msg)
	}
	if len(mock.deleteReqs) != 1 || mock.deleteReqs[0].Downloader != "src" || mock.deleteReqs[0].Hash != h {
		t.Fatalf("expected source delete request for duplicate, got %#v", mock.deleteReqs)
	}
}
