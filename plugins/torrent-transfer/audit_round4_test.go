package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
)

// ---------------- 通知分类与失败回执 ----------------

func TestRound4NotifyUsesBuiltinCategoryAndRecordsFailure(t *testing.T) {
	host, mock := newTTMockHost(t)
	h := ttHash(60)
	src := ttSeedState(h, "seeding", 100, true)
	src["save_path"] = "/data"
	dst := ttTargetSnap("dst")
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		dst,
	}
	mock.notifyFail = true
	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, Notify: true, FromDownloader: "src", ToDownloader: "dst",
		TransferEmptyLabel: true, AddTorrentTags: "转移做种",
	}
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	mock.mu.Lock()
	reqs := append([]pluginsdk.NotifyMessageRequest(nil), mock.notifyReqs...)
	mock.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("expected one notify request, got %d", len(reqs))
	}
	if reqs[0].MType != "资源下载" {
		t.Fatalf("notify must use host builtin category 资源下载 (old custom 下载器 would be dropped), got %q", reqs[0].MType)
	}
	hist := countKV(t, mock, kvHistoryKey)
	if !strings.Contains(string(hist), "通知发送失败") {
		t.Fatalf("failed notify receipt must be recorded in history: %s", hist)
	}
}

// ---------------- 超时后回查必须脱离已取消父 ctx ----------------

func TestRound4CanceledCallerContextDoesNotTriggerCompensation(t *testing.T) {
	host, mock := newTTMockHost(t)
	h := ttHash(61)
	cfg := Config{FromDownloader: "src", ToDownloader: "dst", ToType: "qbittorrent"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := NewPlugin()
	_, _, _, err := p.transferViaHostDetailed(ctx, h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"})
	if err == nil {
		t.Fatal("canceled caller context must surface transfer error")
	}
	mock.mu.Lock()
	ctrlN := len(mock.controlReqs)
	mock.mu.Unlock()
	if ctrlN != 0 {
		t.Fatalf("canceled transfer must not issue compensating control, got %d", ctrlN)
	}
}

// ---------------- 源下载器类型限制 / rTorrent recheck / 消息收窄 ----------------

func TestRound4SourceDownloaderMustBeQBittorrent(t *testing.T) {
	host, mock := newTTMockHost(t)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "transmission", Torrents: []map[string]any{ttSeedState(ttHash(62), "seeding", 100, true)}},
		{Name: "dst", Type: "qbittorrent"},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "dst"}
	if _, err := p.runTransfer(context.Background()); err == nil || !strings.Contains(err.Error(), "仅 qBittorrent 可作为源下载器") {
		t.Fatalf("transmission source must fail with clear error, got %v", err)
	}
}

func TestRound4RTorrentTargetRequestsRecheck(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	cfg := Config{FromDownloader: "src", ToDownloader: "rt", ToType: "rtorrent"}
	h := ttHash(63)
	if _, _, err := p.transferViaHostOrClient(context.Background(), h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"}); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	reqs := append([]pluginsdk.TransferTorrentRequest(nil), mock.transferReqs...)
	mock.mu.Unlock()
	if len(reqs) != 1 || !reqs[0].Recheck {
		t.Fatalf("rTorrent target without skipverify must request recheck on v1.0.15: %#v", reqs)
	}
}

func TestRound4TransferAddsPausedAndQBitOnlySkipChecking(t *testing.T) {
	h := ttHash(631)
	src := ttSeedState(h, "stoppedUP", 100, true)
	src["save_path"] = "/data"

	// V3 always adds the destination paused when autostart is enabled; the
	// queue finalizer starts it only after verification.  skip_checking must
	// also stay qBittorrent-specific.
	host, mock := newTTMockHost(t)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "dst", Type: "transmission"},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "dst",
		TransferEmptyLabel: true, AutoStart: true, SkipVerify: true,
	}
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	mock.mu.Lock()
	reqs := append([]pluginsdk.TransferTorrentRequest(nil), mock.transferReqs...)
	mock.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("expected one transfer request, got %#v", reqs)
	}
	if !reqs[0].Paused {
		t.Fatal("autostart transfer must add target paused until verification completes")
	}
	if reqs[0].SkipChecking {
		t.Fatal("skip_checking must not be sent to a Transmission target")
	}
}

func TestRound4EmptyLabelTransferIgnoresIncludeLabels(t *testing.T) {
	h := ttHash(632)
	src := ttSeedState(h, "stoppedUP", 100, true)
	src["save_path"] = "/data"
	host, mock := newTTMockHost(t)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "dst", Type: "qbittorrent"},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "dst",
		TransferEmptyLabel: true, IncludeLabels: "电影",
	}
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	mock.mu.Unlock()
	if transfers != 1 {
		t.Fatalf("V3 transferemptylabel must admit empty-label torrent even with includelabels configured, transfers=%d", transfers)
	}
}

func TestRound4TorrentMissingMessageNarrowed(t *testing.T) {
	for _, msg := range []string{"下载任务不存在: abc", "种子不存在: abc", "未找到种子", "torrent not found"} {
		if !isTorrentMissingMessage(msg) {
			t.Errorf("expected torrent-missing message: %q", msg)
		}
	}
	for _, msg := range []string{"未找到下载器: src", "下载器不存在: qb", "权限不足", "宿主未删除种子"} {
		if isTorrentMissingMessage(msg) {
			t.Errorf("downloader-missing/permission message must not be treated as torrent missing: %q", msg)
		}
	}
}

// ---------------- OnCron 精确分发 / 自动开始失败上限 / Init 热重载合并 ----------------

func TestRound4OnCronUnknownJobIgnored(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, Cron: "0 2 * * *", FromDownloader: "src", ToDownloader: "dst"}
	if err := p.OnCron(context.Background(), "UnknownJobID"); err != nil {
		t.Fatalf("unknown job id must be ignored: %v", err)
	}
	mock.mu.Lock()
	cnt := mock.listCnt
	mock.mu.Unlock()
	if cnt != 0 {
		t.Fatalf("unknown job id must not trigger runTransfer/checkPendingQueue, listCnt=%d", cnt)
	}
}

func TestRound4AutoStartFailureTimesOutWithoutDeletingSource(t *testing.T) {
	host, mock := newTTMockHost(t)
	h := ttHash(64)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent"},
		{Name: "dst", Type: "qbittorrent", Torrents: []map[string]any{ttSeedState(h, "seeding", 100, true)}},
	}
	mock.onControl = func(req pluginsdk.ControlTorrentsRequest) (int, any) {
		return 500, map[string]any{"success": false, "message": "start failed"}
	}
	p := NewPlugin()
	p.host = host
	key := h + "|src|dst"
	p.pendingRemovals = map[string]pendingRemoval{
		key: {Schema: 2, Hash: h, Name: "n", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, Waits: maxPendingWaits - 1},
	}
	targets := buildTargetSnapshots(mock.snaps)
	cfg := Config{FromDownloader: "src", ToDownloader: "dst"}
	p.reconcilePendingRemovals(context.Background(), host, cfg, targets, nil, nil)
	p.mu.RLock()
	_, still := p.pendingRemovals[key]
	p.mu.RUnlock()
	if still {
		t.Fatal("pending entry must stop tracking after repeated AutoStart failures reach maxPendingWaits")
	}
	mock.mu.Lock()
	deletes := len(mock.deleteReqs)
	mock.mu.Unlock()
	if deletes != 0 {
		t.Fatalf("AutoStart failure timeout must never delete source, got %d delete requests", deletes)
	}
}

func TestRound4InitHotReloadMergesPendingAndKeepsMemoryHistory(t *testing.T) {
	host, mock := newTTMockHost(t)
	oldHash := ttHash(65)
	preset := map[string]pendingRemoval{
		oldHash + "|oldsrc|olddst": {Schema: 2, Hash: oldHash, SourceDownloader: "oldsrc", TargetDownloader: "olddst", DeleteSource: true},
	}
	raw, _ := json.Marshal(preset)
	mock.mu.Lock()
	mock.kv = map[string]json.RawMessage{kvPendingRemovals: raw}
	mock.mu.Unlock()

	p := NewPlugin()
	newHash := ttHash(66)
	p.pendingRemovals = map[string]pendingRemoval{
		newHash + "|src|dst": {Schema: 2, Hash: newHash, SourceDownloader: "src", TargetDownloader: "dst", DeleteSource: true},
	}
	p.history = []HistoryItem{{Time: "2026-12-27 12:00:00", Hash: newHash, Status: "内存记录"}}
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	p.mu.Lock()
	_, hasOld := p.pendingRemovals[oldHash+"|oldsrc|olddst"]
	_, hasNew := p.pendingRemovals[newHash+"|src|dst"]
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.Unlock()
	if !hasOld || !hasNew {
		t.Fatalf("hot-reload Init must merge KV pending entries with in-memory entries: hasOld=%v hasNew=%v", hasOld, hasNew)
	}
	if len(hist) != 1 || hist[0].Status != "内存记录" {
		t.Fatalf("hot-reload Init must keep in-memory history, got %#v", hist)
	}
}
