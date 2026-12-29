package main

import (
	"context"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/downloader"
)

// 宿主 AddTorrent 会回传目标下载器实际索引 hash（BEP-52 Hybrid/v2 场景可能与候选不同），
// 插件必须保留回执 hash 供后续目标侧对账与 recheck/start 使用。
func TestRound8AddTorrentReturnsHostActualHash(t *testing.T) {
	cli, mock := newMockHostClient(t)
	actual := validHexHash(802)
	mock.onAdd = func(req pluginsdk.AddTorrentRequest) (int, any) {
		return 200, pluginsdk.AddTorrentResponse{
			Success: true, Downloader: req.Downloader, Hash: actual,
		}
	}
	tgt := &targetDownloader{Name: "qb", Type: "qbittorrent", host: cli}
	added, already, gotHash, err := tgt.addTorrent(context.Background(), downloader.AddOptions{
		TorrentBytes: []byte("fake-torrent"), FileName: "x.torrent", Paused: true, Tags: []string{"辅种"},
	})
	if err != nil || !added || already || gotHash != actual {
		t.Fatalf("addTorrent should return host actual hash %s, got added=%v already=%v hash=%q err=%v",
			actual, added, already, gotHash, err)
	}
	mock.mu.Lock()
	reqs := append([]pluginsdk.AddTorrentRequest(nil), mock.addReqs...)
	mock.mu.Unlock()
	if len(reqs) != 1 || reqs[0].Downloader != "qb" || reqs[0].FileName != "x.torrent" || !reqs[0].Paused || reqs[0].TorrentBase64 == "" {
		t.Fatalf("unexpected AddTorrent request: %#v", reqs)
	}

	// AlreadyExists 回执中的 hash 同样可用于定位目标任务。
	mock.onAdd = func(req pluginsdk.AddTorrentRequest) (int, any) {
		return 200, pluginsdk.AddTorrentResponse{Success: true, Downloader: req.Downloader, Hash: actual, AlreadyExists: true}
	}
	added, already, gotHash, err = tgt.addTorrent(context.Background(), downloader.AddOptions{TorrentBytes: []byte("fake-torrent")})
	if err != nil || added || !already || gotHash != actual {
		t.Fatalf("AlreadyExists should return target hash %s, got added=%v already=%v hash=%q err=%v",
			actual, added, already, gotHash, err)
	}

	// 非法/空 hash 不进入控制队列，由调用方回退候选 hash。
	mock.onAdd = func(req pluginsdk.AddTorrentRequest) (int, any) {
		return 200, pluginsdk.AddTorrentResponse{Success: true, Downloader: req.Downloader, Hash: "not-a-hash"}
	}
	added, _, gotHash, err = tgt.addTorrent(context.Background(), downloader.AddOptions{TorrentBytes: []byte("fake-torrent")})
	if err != nil || !added || gotHash != "" {
		t.Fatalf("invalid host hash must be ignored, got added=%v hash=%q err=%v", added, gotHash, err)
	}
}

// 入种后的待校验队列必须使用宿主回执的实际目标 hash；qBittorrent 与 rTorrent 需要立即显式
// recheck，Transmission 依赖入种自动校验；SkipVerify 时不登记队列。
func TestRound8QueueReseedRechecksUsesTargetHashAndRTorrent(t *testing.T) {
	cli, mock := newMockHostClient(t)
	qbHash := validHexHash(811)
	rtHash := validHexHash(812)
	trHash := validHexHash(813)
	added := []reseedAddedTarget{
		{target: &targetDownloader{Name: "qb", Type: "qbittorrent", host: cli}, hash: qbHash},
		{target: &targetDownloader{Name: "rt", Type: "rtorrent", host: cli}, hash: rtHash},
		{target: &targetDownloader{Name: "tr", Type: "transmission", host: cli}, hash: trHash},
	}
	p := NewPlugin()
	p.host = cli
	p.queueReseedRechecks(context.Background(), Config{}, added, "站点", "种子")

	p.mu.RLock()
	for _, want := range []struct{ name, hash string }{{"qb", qbHash}, {"rt", rtHash}, {"tr", trHash}} {
		ck := recheckCompositeKey(want.name, want.hash)
		if !p.recheckSet[ck] || p.recheckOwner[ck] != want.name {
			p.mu.RUnlock()
			t.Fatalf("recheck queue missing %s/%s: set=%v owner=%v", want.name, want.hash, p.recheckSet, p.recheckOwner)
		}
	}
	p.mu.RUnlock()

	mock.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	mock.mu.Unlock()
	byDL := map[string]pluginsdk.ControlTorrentsRequest{}
	for _, c := range ctrls {
		byDL[c.Downloader] = c
	}
	for _, name := range []string{"qb", "rt"} {
		c, ok := byDL[name]
		if !ok || c.Action != pluginsdk.DownloaderActionRecheck || len(c.Hashes) != 1 {
			t.Fatalf("target %s should receive one immediate recheck, got %#v", name, ctrls)
		}
		if (name == "qb" && c.Hashes[0] != qbHash) || (name == "rt" && c.Hashes[0] != rtHash) {
			t.Fatalf("target %s recheck must use host actual hash, got %v", name, c.Hashes)
		}
	}
	if _, ok := byDL["tr"]; ok {
		t.Fatalf("transmission target must rely on automatic verification, got %#v", ctrls)
	}

	// SkipVerify 时不登记待校验队列，也不发 recheck。
	before := len(mock.controlReqs)
	p2 := NewPlugin()
	p2.host = cli
	p2.queueReseedRechecks(context.Background(), Config{SkipVerify: true}, added, "站点", "种子")
	mock.mu.Lock()
	after := len(mock.controlReqs)
	mock.mu.Unlock()
	if after != before {
		t.Fatalf("skipverify must not trigger recheck, before=%d after=%d", before, after)
	}
	if len(p2.recheckSet) != 0 {
		t.Fatalf("skipverify must not enqueue recheck items: %v", p2.recheckSet)
	}
}

// 宿主 v1.0.15 支持 rTorrent：暂停入种（load.raw）不会自动校验，checkRecheck 需要为 rTorrent
// 补发一次显式 recheck；Transmission 的既有行为不受影响。
func TestRound8CheckRecheckReissuesForRTorrent(t *testing.T) {
	cli, mock := newMockHostClient(t)
	h := validHexHash(821)
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "rt", Type: "rtorrent", Torrents: []map[string]any{
			{"hash": h, "name": "rt-item", "state": "paused", "raw_state": "stopped", "progress": 0.0},
		}},
	}
	p := NewPlugin()
	p.host = cli
	p.addRecheck(context.Background(), "rt", h)
	if err := p.checkRecheck(context.Background()); err != nil {
		t.Fatalf("checkRecheck failed: %v", err)
	}
	mock.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	mock.mu.Unlock()
	if len(ctrls) != 1 || ctrls[0].Action != pluginsdk.DownloaderActionRecheck ||
		ctrls[0].Downloader != "rt" || len(ctrls[0].Hashes) != 1 || ctrls[0].Hashes[0] != h {
		t.Fatalf("rTorrent paused torrent must receive one recheck, got %#v", ctrls)
	}
	// 已补发过的条目不得每个周期重复 recheck。
	if err := p.checkRecheck(context.Background()); err != nil {
		t.Fatalf("second checkRecheck failed: %v", err)
	}
	mock.mu.Lock()
	again := len(mock.controlReqs)
	mock.mu.Unlock()
	if again != len(ctrls) {
		t.Fatalf("rTorrent recheck must be issued only once, got %d controls", again)
	}
}

// cron 校验需与宿主 v1.0.17 的 pluginsdk.ValidateCronExpr（标准 5 段 Vixie）一致：
// 支持 jan..dec / sun..sat 大小写不敏感英文缩写与 0/7=周日，严格校验步长上界/区间跨度，
// 禁止名称与数字混用；非法 5 段表达式必须在保存时拒绝，不能写入后由宿主拒绝/跳过调度。
func TestRound8CronValidationMatchesHost(t *testing.T) {
	for _, ok := range []string{
		"* * * * *", "*/5 * * * *", "23 4 * * *", "0 0 1-31/2 * 1,7", "30 4 1,15 * 1-5", "0 12 * * 7",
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
	// Init/热更新收到非法 cron 时保留当前值，不写入无法调度的表达式。
	p.applyConfigMap(map[string]any{"cron": "0 25 * * *"})
	if p.cfg.Cron != "0 2 * * MON" {
		t.Fatalf("invalid cron from Init must be ignored, got %q", p.cfg.Cron)
	}
}
