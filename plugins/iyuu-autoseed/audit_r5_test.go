package main

import (
	"context"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// R5 回归：对应线上事故——NAS 旧版 IYUUAutoSeed 在 skipverify=true + auto_start=true 时
// 对 Transmission 目标也按“不暂停”入种，且 TR 不支持 skip_checking，导致辅种双文件包时
// TR 直接补下载缺失文件并长期卡在 58%~60%。
// 对齐上游 2.47：所有下载器入种一律 is_paused=True；skip_checking 仅 qBittorrent 传入，
// 非 qB 目标通过待校验队列等整包校验完成后再由 checkRecheck 自动开始。
func TestR5TRTargetWithSkipVerifyAutoStartStillAddsPaused(t *testing.T) {
	cli, mock := newMockHostClient(t)
	h := validHexHash(9501)
	mock.onAdd = func(req pluginsdk.AddTorrentRequest) (int, any) {
		return 200, pluginsdk.AddTorrentResponse{Success: true, Downloader: req.Downloader, Hash: h}
	}
	p := NewPlugin()
	p.host = cli
	tgt := &targetDownloader{Name: "tr", Type: "transmission", host: cli}
	r := &v247Runtime{p: p}
	cfg := Config{SkipVerify: true, AutoStart: true, ReuseSavePath: true, AddHostToTag: true}

	out := r.addTorrentV247(context.Background(), cfg, tgt, []byte("d4:infod4:name1:xee"), "x.torrent", "/downloads/tv", "", []string{"已整理", "辅种"})
	if out.err != nil || !out.added || out.already || out.targetHash != h {
		t.Fatalf("addTorrentV247 failed: %+v", out)
	}
	mock.mu.Lock()
	reqs := append([]pluginsdk.AddTorrentRequest(nil), mock.addReqs...)
	mock.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("expected one AddTorrent request, got %d", len(reqs))
	}
	req := reqs[0]
	if !req.Paused {
		t.Fatal("non-qBittorrent target must always be added paused (upstream __download is_paused=True), even with skipverify+auto_start")
	}
	if req.SkipChecking {
		t.Fatal("skip_checking is qBittorrent-only and must not be sent to Transmission")
	}
	if req.SavePath != "/downloads/tv" || req.Downloader != "tr" {
		t.Fatalf("unexpected add request: %+v", req)
	}

	// Transmission 虽不支持 skip_checking，但必须进入待校验/自动开始队列，校验整包完成后再启动做种。
	r.enqueueAddedRechecks(context.Background(), cfg, []reseedAddedTarget{{target: tgt, hash: h}}, "PTzone", "x")
	p.mu.RLock()
	ck := recheckCompositeKey("tr", h)
	queued := p.recheckSet[ck]
	owner := p.recheckOwner[ck]
	p.mu.RUnlock()
	if !queued || owner != "tr" {
		t.Fatalf("TR added torrent must be queued for verification/auto-start, queued=%v owner=%q", queued, owner)
	}
}
