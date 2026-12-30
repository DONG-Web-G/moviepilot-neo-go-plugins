package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestUpstream210105FilterRulesAndBrushTag(t *testing.T) {
	// 上游 1.10.5 不硬编码排除“刷流”标签；nolabels 仅由配置决定。
	// 分类过滤先于标签判断；空标签种子在 transferemptylabel=true 时绕过 nolabels/includelabels。
	host, mock := newTTMockHost(t)
	hBrush := ttHash(2101)
	brush := ttSeedState(hBrush, "seeding", 100, true)
	brush["save_path"] = "/data/a"
	brush["tags"] = []any{"刷流"}

	hNo := ttHash(2102)
	noLabel := ttSeedState(hNo, "seeding", 100, true)
	noLabel["save_path"] = "/data/b"
	noLabel["tags"] = []any{}

	hCat := ttHash(2103)
	wrongCat := ttSeedState(hCat, "seeding", 100, true)
	wrongCat["save_path"] = "/data/c"
	wrongCat["category"] = "tv"
	wrongCat["tags"] = []any{"电影"}

	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{brush, noLabel, wrongCat}},
		{Name: "dst", Type: "qbittorrent"},
	}
	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "dst",
		NoLabels: "排除标签", IncludeLabels: "", IncludeCategory: "",
		TransferEmptyLabel: false, AddTorrentTags: "转移做种",
	}
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer: %v", err)
	}
	// brush 标签未在 nolabels 配置中，不应被硬编码排除。
	mock.mu.Lock()
	got := append([]pluginsdk.TransferTorrentRequest(nil), mock.transferReqs...)
	mock.mu.Unlock()
	foundBrush := false
	for _, r := range got {
		if strings.EqualFold(r.Hash, hBrush) {
			foundBrush = true
		}
	}
	if !foundBrush {
		t.Fatalf("brush-tagged torrent must not be hardcoded-excluded, transfers=%+v", got)
	}

	// 开启 transferemptylabel 后，空标签种子按上游放行（即使配置了 includelabels）；
	// wrongCat 若命中分类且无标签同样放行，因此这里用分类 movie 过滤掉它。
	p.cfg.TransferEmptyLabel = true
	p.cfg.IncludeCategory = "movie"
	noLabel["category"] = "movie"
	mock.mu.Lock()
	mock.transferReqs = nil
	mock.mu.Unlock()
	if _, err := p.runTransfer(context.Background()); err != nil {
		t.Fatalf("runTransfer 2: %v", err)
	}
	mock.mu.Lock()
	got2 := append([]pluginsdk.TransferTorrentRequest(nil), mock.transferReqs...)
	mock.mu.Unlock()
	foundEmpty := false
	for _, r := range got2 {
		if strings.EqualFold(r.Hash, hNo) {
			foundEmpty = true
		}
		if strings.EqualFold(r.Hash, hCat) {
			t.Fatalf("includecategory must precede label branch, wrongCat transferred: %+v", got2)
		}
	}
	if !foundEmpty {
		t.Fatalf("empty-label torrent with transferemptylabel=true must transfer, got %+v", got2)
	}
}

func TestUpstream210105FromDownloaderAliasesAndSkipCount(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{"fromdownloader": "qb-src", "todownloader": "tr-dst"})
	if p.cfg.FromDownloader != "qb-src" || p.cfg.ToDownloader != "tr-dst" {
		t.Fatalf("upstream aliases not applied: %+v", p.cfg)
	}
	m := p.configMapLocked()
	if m["fromdownloader"] != "qb-src" || m["todownloader"] != "tr-dst" {
		t.Fatalf("config map missing upstream aliases: %+v", m)
	}

	host, mock := newTTMockHost(t)
	h := ttHash(2110)
	src := ttSeedState(h, "seeding", 100, true)
	src["save_path"] = "/data"
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{src}},
		{Name: "dst", Type: "qbittorrent", Torrents: []map[string]any{ttSeedState(h, "seeding", 100, true)}},
	}
	p2 := NewPlugin()
	p2.host = host
	p2.cfg = Config{Enabled: true, FromDownloader: "src", ToDownloader: "dst", NoLabels: "MOVIEPILOT", TransferEmptyLabel: true}
	msg, err := p2.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer duplicate: %v", err)
	}
	if !strings.Contains(msg, "已存在跳过 1 个") {
		t.Fatalf("already-existing torrent should count as skipped: %q", msg)
	}
}

func TestUpstream210105PathConversionWindowsAndEmpty(t *testing.T) {
	if got := cleanTransferPath(`D:\Movies\Pack\`); got != "D:/Movies/Pack" {
		t.Fatalf("backslash normalize got %q", got)
	}
	if !isUnderPath(`D:\Movies\Pack\a.mkv`, `D:\Movies`) {
		t.Fatal("windows path should match normalized root")
	}
	if !isUnderPath("/data/a", "/") {
		t.Fatal("root prefix should match absolute child")
	}
	if got := applyPathMapping("/data/a/b.mkv", pathMapping{From: "/", To: "/mnt"}); got != "/mnt/data/a/b.mkv" {
		t.Fatalf("root mapping got %q", got)
	}
}
