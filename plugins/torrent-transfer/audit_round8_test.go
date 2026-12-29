package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 宿主 TransferTorrent 回执会返回目标下载器实际索引 hash：qB 5.x BEP-52 Hybrid 源（v2 truncated）
// 转入 Transmission 目标（v1）时与源 hash 不同。待跟踪队列必须用目标 hash 对账、开始与删源。
func TestRound8TransferUsesHostReturnedTargetHash(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(90)
	dstHash := ttHash(91)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "tr", Type: "transmission"},
	}
	mock.onTransfer = func(_ *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success:          true,
			SourceDownloader: req.SourceDownloader,
			TargetDownloader: req.TargetDownloader,
			SourceHash:       srcHash,
			Hash:             dstHash,
		}
	}

	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "tr",
		AutoStart: true, DeleteSource: true, AddTorrentTags: "转移做种",
	}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "待跟踪 1 个") {
		t.Fatalf("unexpected summary: %q", msg)
	}
	key := srcHash + "|src|tr"
	p.mu.RLock()
	pr, ok := p.pendingRemovals[key]
	p.mu.RUnlock()
	if !ok {
		t.Fatalf("pending entry should be created with key %s", key)
	}
	if pr.Hash != srcHash || pr.TargetHash != dstHash {
		t.Fatalf("pending entry must keep source hash and host-returned target hash, got %#v", pr)
	}

	// 目标下载器快照中使用的是宿主回执的目标 hash（Transmission 的 v1 hash）。
	mock.mu.Lock()
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{ttSeedState(dstHash, "seeding", 100, true)}},
	}
	mock.mu.Unlock()

	if _, err := p.checkPendingQueue(context.Background()); err != nil {
		t.Fatalf("checkPendingQueue failed: %v", err)
	}
	mock.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	dels := append([]pluginsdk.DeleteTorrentRequest(nil), mock.deleteReqs...)
	mock.mu.Unlock()
	if len(ctrls) != 1 || ctrls[0].Action != "start" || ctrls[0].Downloader != "tr" ||
		len(ctrls[0].Hashes) != 1 || ctrls[0].Hashes[0] != dstHash {
		t.Fatalf("auto-start must target the host-returned hash %s, got %#v", dstHash, ctrls)
	}
	if len(dels) != 1 || dels[0].Downloader != "src" || dels[0].Hash != srcHash {
		t.Fatalf("source deletion must still use the source hash %s, got %#v", srcHash, dels)
	}
	p.mu.RLock()
	_, still := p.pendingRemovals[key]
	p.mu.RUnlock()
	if still {
		t.Fatal("pending entry should be removed after target verified and source deleted")
	}
}

// 待跟踪中的源种子再次出现在源列表时，不得重复调用宿主转种；目标 hash 不同（Hybrid）时也一样。
func TestRound8PendingSourceIsNotTransferredAgain(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(92)
	dstHash := ttHash(93)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	waitingTarget := ttSeedState(dstHash, "downloading", 50, false)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{waitingTarget}},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", AutoStart: true, DeleteSource: true, AddTorrentTags: "转移做种"}
	p.pendingRemovals = map[string]pendingRemoval{
		srcHash + "|src|tr": {
			Schema: 3, Hash: srcHash, SourceAddedOn: 1700000000, TargetHash: dstHash, Name: "n",
			SourceDownloader: "src", TargetDownloader: "tr", AutoStart: true, DeleteSource: true,
		},
	}
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	mock.mu.Unlock()
	if transfers != 0 {
		t.Fatalf("pending source must not be transferred again, got %d transfer requests", transfers)
	}
	p.mu.RLock()
	pr, ok := p.pendingRemovals[srcHash+"|src|tr"]
	p.mu.RUnlock()
	if !ok || pr.TargetHash != dstHash || pr.Waits != 1 {
		t.Fatalf("pending entry should stay waiting for target readiness, got ok=%v %#v", ok, pr)
	}
}

// 宿主回执 AlreadyExists 且目标 hash 与源 hash 不同时，若目标尚未校验/做种就绪，绝不能删源。
func TestRound8AlreadyExistsNotReadyDoesNotDeleteSource(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(94)
	dstHash := ttHash(95)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	checkingTarget := ttSeedState(dstHash, "checkingDL", 20, false)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{checkingTarget}},
	}
	mock.onTransfer = func(_ *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, AlreadyExists: true, SourceDownloader: req.SourceDownloader,
			TargetDownloader: req.TargetDownloader, SourceHash: srcHash, Hash: dstHash,
		}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", DeleteDuplicate: true, AddTorrentTags: "转移做种"}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "已存在跳过 1 个") {
		t.Fatalf("not-ready target should be skipped, got %q", msg)
	}
	mock.mu.Lock()
	deletes := len(mock.deleteReqs)
	mock.mu.Unlock()
	if deletes != 0 {
		t.Fatalf("source must not be deleted while target is not ready, got %d delete requests", deletes)
	}
}

// 宿主回执 AlreadyExists 但目标状态无法从快照确认时同样 fail-closed：绝不删源。
func TestRound8AlreadyExistsUnknownStateDoesNotDeleteSource(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(100)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "dst", Type: "qbittorrent"},
	}
	mock.onTransfer = func(_ *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true, AlreadyExists: true}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "dst", DeleteDuplicate: true, AddTorrentTags: "转移做种"}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "已存在跳过 1 个") {
		t.Fatalf("unknown target state should be skipped, got %q", msg)
	}
	mock.mu.Lock()
	deletes := len(mock.deleteReqs)
	mock.mu.Unlock()
	if deletes != 0 {
		t.Fatalf("source must not be deleted when target readiness is unknown, got %d delete requests", deletes)
	}
}

// 转种请求在“已入种但校验/响应失败”后返回错误时，应以 Recheck=false 幂等探测拿到目标实际 hash，
// 建立待跟踪队列并补发校验；Hybrid 源/目标 hash 不同场景不再误判失败。
func TestRound8TransferErrorProbeRecoversTargetHash(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(96)
	dstHash := ttHash(97)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "dst", Type: "qbittorrent"},
	}
	calls := 0
	mock.onTransfer = func(_ *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		calls++
		if calls == 1 {
			return 500, map[string]any{"success": false, "message": "种子已写入目标但触发 recheck 失败: timeout"}
		}
		if req.Recheck {
			return 500, map[string]any{"success": false, "message": "probe must disable recheck"}
		}
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, AlreadyExists: true, SourceDownloader: req.SourceDownloader,
			TargetDownloader: req.TargetDownloader, SourceHash: srcHash, Hash: dstHash,
		}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "dst", AutoStart: true, DeleteSource: true, AddTorrentTags: "转移做种"}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "失败 0 个") {
		t.Fatalf("probe-confirmed transfer should count as success, got %q", msg)
	}
	key := srcHash + "|src|dst"
	p.mu.RLock()
	pr, ok := p.pendingRemovals[key]
	p.mu.RUnlock()
	if !ok || pr.Hash != srcHash || pr.TargetHash != dstHash || !pr.AutoStart || !pr.DeleteSource {
		t.Fatalf("pending entry should use probed target hash and keep queue flags, got ok=%v %#v", ok, pr)
	}
	mock.mu.Lock()
	transfers := append([]pluginsdk.TransferTorrentRequest(nil), mock.transferReqs...)
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	mock.mu.Unlock()
	if len(transfers) != 2 || !transfers[0].Recheck || transfers[1].Recheck {
		t.Fatalf("expected one normal transfer followed by one Recheck=false probe, got %#v", transfers)
	}
	if len(ctrls) != 1 || ctrls[0].Action != "recheck" || len(ctrls[0].Hashes) != 1 || ctrls[0].Hashes[0] != dstHash {
		t.Fatalf("probe recovery must re-issue recheck with target hash %s, got %#v", dstHash, ctrls)
	}
}

// Hybrid 源/目标 hash 不同的映射需要跨运行持久化：默认不删源/不自动开始时，
// 下一轮（含插件重启后）必须直接用别名预检目标，而不是每个周期重复调用宿主转种。
func TestRound8HybridAliasPersistsAcrossRuns(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(98)
	dstHash := ttHash(99)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "tr", Type: "transmission"},
	}
	mock.onTransfer = func(_ *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, SourceDownloader: req.SourceDownloader, TargetDownloader: req.TargetDownloader,
			SourceHash: srcHash, Hash: dstHash,
		}
	}
	cfg := Config{Enabled: true, FromDownloader: "src", ToDownloader: "tr", AddTorrentTags: "转移做种"}
	p := NewPlugin()
	p.host = host
	p.cfg = cfg
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("first runTransfer failed: %v", err)
	}
	if raw := string(countKV(t, mock, kvHashAliases)); !strings.Contains(raw, dstHash) {
		t.Fatalf("source→target hash alias must be persisted to KV, got %q", raw)
	}
	// 模拟目标下载器已收录 Hybrid 种子（Transmission 侧为 v1 hash）。
	mock.mu.Lock()
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{ttSeedState(dstHash, "seeding", 100, true)}},
	}
	mock.mu.Unlock()

	// 模拟插件重启并从 KV 恢复别名缓存后再次运行。
	p2 := NewPlugin()
	if _, err := p2.Init(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "from_downloader": "src", "to_downloader": "tr", "add_torrent_tags": "转移做种",
	}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if alias, ok := p2.hashAliases[hashAliasKey(srcHash, "tr")]; !ok || alias.TargetHash != dstHash {
		t.Fatalf("alias should be restored from KV, got %#v", p2.hashAliases)
	}
	if _, err := p2.runTransfer(context.Background()); err != nil {
		t.Fatalf("second runTransfer failed: %v", err)
	}
	mock.mu.Lock()
	transfers := len(mock.transferReqs)
	mock.mu.Unlock()
	if transfers != 1 {
		t.Fatalf("alias precheck must avoid repeated transfer, got %d transfer requests", transfers)
	}
}

// 旧版 qBittorrent（无 /torrents/export）或宿主导出失败时，应回退读取本地 .torrent 并经宿主加种，
// 不能直接判失败放弃整条转移；加种后仍需按目标类型补发 recheck 并建立待跟踪队列。
func TestRound8ExportFailureFallsBackToLocalTorrent(t *testing.T) {
	host, mock := newTTMockHost(t)
	srcHash := ttHash(101)
	dstHash := ttHash(102)
	srcTorrent := ttSeedState(srcHash, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "dst", Type: "qbittorrent"},
	}
	mock.onTransfer = func(_ *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 500, map[string]any{"success": false, "message": "从源下载器 src 导出种子失败: 导出种子失败：下载器未找到该种子或不支持 /api/v2/torrents/export"}
	}
	root := t.TempDir()
	raw := []byte("d8:announce14:http://tracker4:infod4:name4:testee")
	if err := os.WriteFile(filepath.Join(root, srcHash+".torrent"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mock.onAdd = func(req pluginsdk.AddTorrentRequest) (int, any) {
		if req.TorrentBase64 == "" || req.Downloader != "dst" || !req.Paused {
			return 400, map[string]any{"success": false, "message": "unexpected add request"}
		}
		return 200, pluginsdk.AddTorrentResponse{Success: true, Downloader: req.Downloader, Hash: dstHash}
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "dst",
		FromTorrentPath: root, AutoStart: true, DeleteSource: true, AddTorrentTags: "转移做种",
	}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "待跟踪 1 个") {
		t.Fatalf("local fallback should count as success with queue tracking, got %q", msg)
	}
	p.mu.RLock()
	pr, ok := p.pendingRemovals[srcHash+"|src|dst"]
	p.mu.RUnlock()
	if !ok || pr.Hash != srcHash || pr.TargetHash != dstHash {
		t.Fatalf("fallback pending entry wrong: ok=%v %#v", ok, pr)
	}
	mock.mu.Lock()
	addReqs := append([]pluginsdk.AddTorrentRequest(nil), mock.addReqs...)
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	mock.mu.Unlock()
	if len(addReqs) != 1 || addReqs[0].FileName != srcHash+".torrent" {
		t.Fatalf("expected one local-torrent AddTorrent request, got %#v", addReqs)
	}
	foundRecheck := false
	for _, c := range ctrls {
		if c.Action == "recheck" && len(c.Hashes) == 1 && c.Hashes[0] == dstHash {
			foundRecheck = true
		}
	}
	if !foundRecheck {
		t.Fatalf("fallback should re-issue recheck with target hash %s, got %#v", dstHash, ctrls)
	}
}

// cron 校验需与宿主 v1.0.17 的 pluginsdk.ValidateCronExpr（标准 5 段 Vixie）一致：
// 支持 jan..dec / sun..sat 大小写不敏感英文缩写与 0/7=周日，严格校验步长上界/区间跨度，
// 禁止名称与数字混用；非法 5 段表达式必须在保存时拒绝，不能写入后由宿主拒绝/跳过调度。
func TestRound8CronValidationMatchesHost(t *testing.T) {
	for _, ok := range []string{
		"* * * * *", "*/5 * * * *", "0 2 * * *", "0 0 1-31/2 * 1,7", "30 4 1,15 * 1-5", "0 12 * * 7",
		"0 2 * * mon", "0 2 * * MON", "0 2 * jan-mar *", "0 2 * * sat-sun", "0 2 * * fri-sun",
	} {
		if !isValidCronExpr(ok) {
			t.Fatalf("valid cron %q rejected", ok)
		}
	}
	for _, bad := range []string{
		"0 25 * * *", "60 * * * *", "0 2 * * 8", "* * *", "*/0 * * * *", "0 0 0 * *", "0 0 * 13 *", "0 2 5-1 * *",
		"*/60 * * * *", "0 */24 * * *", "0 0 */31 * *", "0 0 * */12 *", "0 2 * * */7",
		"0 2 * * 7/2", "0 2 1-5/9 * *", "0 2 * * mon-5", "0 2 * jan-3 *",
	} {
		if isValidCronExpr(bad) {
			t.Fatalf("invalid cron %q accepted", bad)
		}
	}
	p := NewPlugin()
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "0 25 * * *"}); err == nil {
		t.Fatal("saveConfig must reject host-unparseable cron expression")
	}
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "*/60 * * * *"}); err == nil {
		t.Fatal("saveConfig must reject host-invalid step expression")
	}
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "0 3 * * *"}); err != nil {
		t.Fatalf("valid cron should save: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "0 2 * * MON"}); err != nil {
		t.Fatalf("host-valid weekday alias should save: %v", err)
	}
	if p.cfg.Cron != "0 2 * * MON" {
		t.Fatalf("valid cron not applied: %q", p.cfg.Cron)
	}
}
