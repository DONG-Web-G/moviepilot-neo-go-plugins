package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestUpstreamForcedTypeFilterAndExcludeTrailingSlash(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "电影", "Movie (2020)")
	tvDir := filepath.Join(root, "电视剧", "Show")
	writeFile(t, filepath.Join(movieDir, "m.mkv"), "x")
	writeFile(t, filepath.Join(tvDir, "Season 01", "Show.S01E01.mkv"), "x")
	writeFile(t, filepath.Join(tvDir, "Excluded", "Show.S01E02.mkv"), "x")

	p := &Plugin{}
	// 强制电视剧：跳过“电影”分类目录；排除目录带尾部斜杠仍应生效。
	items := p.scanWithConfig(Config{
		ScraperPaths: root + "#电视剧",
		ExcludePaths: filepath.Join(tvDir, "Excluded") + string(filepath.Separator),
	})
	if len(items) == 0 {
		t.Fatal("强制电视剧应至少返回剧集目标")
	}
	for _, it := range items {
		if it.Type != "电视剧" {
			t.Fatalf("强制电视剧时混入非电视剧目标: %+v", it)
		}
		if strings.HasPrefix(it.Path, movieDir) || strings.Contains(it.Path, "Excluded") {
			t.Fatalf("未过滤电影分类或排除目录: %+v", it)
		}
	}

	// 强制电影：跳过“电视剧”分类目录，电影保持目录目标（文件位于子目录）。
	items = p.scanWithConfig(Config{ScraperPaths: root + "#电影"})
	for _, it := range items {
		if it.Type != "电影" {
			t.Fatalf("强制电影时混入电视剧目标: %+v", it)
		}
	}
	if matchForcedTypePath(filepath.Join(root, "电影", "a.mkv"), root, "电视剧") {
		t.Fatal("matchForcedTypePath 不应允许电视剧强制类型处理电影目录")
	}
	if !matchForcedTypePath(filepath.Join(root, "其他", "a.mkv"), root, "电影") {
		// 无分类层目录时强制类型作为默认值处理
		t.Fatal("无分类层时不应排除强制类型")
	}
}

func TestUpstreamDetectTypeByFilenameWhenRootHasNoCategoryName(t *testing.T) {
	root := t.TempDir()
	showDir := filepath.Join(root, "anime-lib", "Some Show (2025)")
	writeFile(t, filepath.Join(showDir, "Show.S01E03.mkv"), "x")
	writeFile(t, filepath.Join(showDir, "Show.S01E04.strm"), "x")

	p := &Plugin{}
	items := p.scanWithConfig(Config{ScraperPaths: filepath.Join(root, "anime-lib")})
	// 文件直接在剧集根下无 Season 子目录：剧集根 1 个目录目标 + 2 个文件目标 = 3
	if len(items) != 3 {
		t.Fatalf("期望 3 个电视剧目标，实际 %d: %#v", len(items), items)
	}
	for _, it := range items {
		if it.Type != "电视剧" {
			t.Fatalf("非标准目录名下的剧集被误判为电影: %+v", it)
		}
	}
	if got := detectType(filepath.Join(root, "tv", "s", "file.mkv"), root, ""); got != "电视剧" {
		t.Fatalf("小写 tv 目录层应识别为电视剧: %q", got)
	}
	if got := detectType(filepath.Join(root, "movies", "s", "file.mkv"), root, ""); got != "电影" {
		t.Fatalf("movies 目录层应识别为电影: %q", got)
	}
}

func TestUpstreamFlatMovieFallsBackToFileTarget(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "Movie A (2020).mkv")
	f2 := filepath.Join(root, "Movie B (2021).strm")
	writeFile(t, f1, "x")
	writeFile(t, f2, "x")
	writeFile(t, filepath.Join(root, "Movie A (2020).nfo"), `<movie><uniqueid type="tmdb">111</uniqueid></movie>`)
	subDir := filepath.Join(root, "Movie C (2022)")
	writeFile(t, filepath.Join(subDir, "c.mkv"), "x")

	p := &Plugin{}
	items := p.scanWithConfig(Config{ScraperPaths: root})
	byPath := map[string]ScrapeItem{}
	for _, it := range items {
		byPath[it.Path] = it
	}
	if len(items) != 3 {
		t.Fatalf("平铺两部电影 + 子目录一部电影应产生 3 个目标，实际 %d: %#v", len(items), items)
	}
	for _, fp := range []string{f1, f2} {
		it, ok := byPath[fp]
		if !ok || it.TargetType != "file" {
			t.Fatalf("平铺电影应回退为单文件目标: %+v", it)
		}
	}
	if byPath[f1].MediaID != "111" || byPath[f1].MediaSource != "tmdb" {
		t.Fatalf("平铺电影未读取自身 NFO 身份: %+v", byPath[f1])
	}
	if it, ok := byPath[subDir]; !ok || it.TargetType != "dir" {
		t.Fatalf("子目录中的电影应保持目录目标: %+v", byPath[subDir])
	}
}

func TestBridgeMultiEpisodeOmitsSingleEpisodeAndOrdersGroupedTargets(t *testing.T) {
	root := t.TempDir()
	tvShow := filepath.Join(root, "Show (2025)")
	seasonDir := filepath.Join(tvShow, "Season 01")
	multi := filepath.Join(seasonDir, "Show.S01E01-E02.mkv")
	single := filepath.Join(seasonDir, "Show.S01E03.mkv")
	writeFile(t, multi, "x")
	writeFile(t, single, "x")
	writeFile(t, filepath.Join(tvShow, "tvshow.nfo"), `<tvshow><uniqueid type="tmdb">777</uniqueid></tvshow>`)

	host := &fakeHost{features: map[string]bool{
		pluginsdk.HostFeatureMediaScrapeLocal:       true,
		pluginsdk.HostFeatureTransferHistoryContext: true,
	}, history: []pluginsdk.TransferHistoryEntry{
		{ID: 9, Date: "2026-12-01 00:00:00", Status: true, MediaSource: "tmdb", MediaID: "777", Season: "S01", EpisodeGroup: "G-777"},
	}}
	p := &Plugin{host: host}
	p.cfg = Config{Enabled: true, ScraperPaths: tvShow}
	if _, err := p.runLibraryScraper(context.Background()); err != nil {
		t.Fatalf("桥刮削失败: %v", err)
	}

	// 验证 missing_only 下剧集根目录请求排在季目录与单集之后（避免无 group 递归预写占坑）。
	lastGroupedIdx, showRootIdx := -1, -1
	var multiReq *pluginsdk.LocalMediaScrapeRequest
	for i := 0; i < host.bridgeCount(); i++ {
		r := host.bridgeCall(i)
		if r.Path == tvShow {
			showRootIdx = i
			if r.EpisodeGroup != "" {
				t.Fatalf("剧集根目标不应写入单一季剧集组: %+v", r)
			}
			continue
		}
		if r.EpisodeGroup == "G-777" {
			lastGroupedIdx = i
		}
		if r.Path == multi {
			rr := r
			multiReq = &rr
		}
		if r.Path == single && r.Episode == nil {
			t.Fatalf("普通单集仍应传递 episode: %+v", r)
		}
	}
	if showRootIdx < lastGroupedIdx || lastGroupedIdx < 0 {
		t.Fatalf("missing_only 下剧集根应在带剧集组目标之后执行: root=%d lastGroup=%d", showRootIdx, lastGroupedIdx)
	}
	if multiReq == nil || multiReq.Episode != nil || multiReq.Season == nil || *multiReq.Season != 1 {
		t.Fatalf("多集文件请求不应强制单集 episode 且应保留季号: %+v", multiReq)
	}
	if !hasMultiEpisodeRange("Show.S01E01E02.mkv") || !hasMultiEpisodeRange("Show.S01E01-S02E03.mkv") || hasMultiEpisodeRange("Show.2020.1080p.mkv") {
		t.Fatal("多集文件名识别范围异常")
	}

	// force_all 下剧集根应最先执行，随后各季覆盖为正确剧集组。
	if got := orderBridgeItems([]ScrapeItem{
		{Path: "/a", Type: "电影", TargetType: "dir"},
		{Path: tvShow, Type: "电视剧", TargetType: "dir"},
		{Path: seasonDir, Type: "电视剧", TargetType: "dir", Season: intPtr(1)},
		{Path: single, Type: "电视剧", TargetType: "file", Season: intPtr(1), Episode: intPtr(3)},
	}, "force_all"); len(got) != 4 || got[0].Path != "/a" || got[1].Path != tvShow || got[2].Path != seasonDir {
		t.Fatalf("force_all 排序异常: %+v", got)
	}
}

func TestStopCancelsPendingOnceAndInFlightBridge(t *testing.T) {
	old := onceDelay
	onceDelay = 200 * time.Millisecond
	defer func() { onceDelay = old }()

	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie (2020)")
	writeFile(t, filepath.Join(movieDir, "m.mkv"), "x")

	// 1. 取消尚未触发的 once
	host := &fakeHost{features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true}}
	p := &Plugin{host: host, cfg: Config{ScraperPaths: movieDir}}
	p.scheduleOnce()
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(350 * time.Millisecond)
	if host.bridgeCount() != 0 {
		t.Fatalf("Stop 后 once 不应再触发，实际请求 %d 次", host.bridgeCount())
	}

	// 2. 取消在途桥请求，循环应终止且 Stop 立即返回
	started := make(chan struct{})
	var once sync.Once
	host2 := &fakeHost{features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true}}
	host2.bridgeFn = func(ctx context.Context, req pluginsdk.LocalMediaScrapeRequest) (*pluginsdk.LocalMediaScrapeResponse, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	// 构造多个目标（2 部电影各自子目录）
	for _, name := range []string{"M1 (2020)", "M2 (2021)"} {
		writeFile(t, filepath.Join(root, name, "m.mkv"), "x")
	}
	p2 := &Plugin{host: host2, cfg: Config{ScraperPaths: filepath.Join(root, "M1 (2020)") + "\n" + filepath.Join(root, "M2 (2021)")}}
	done := make(chan error, 1)
	go func() {
		_, err := p2.runLibraryScraper(context.Background())
		done <- err
	}()
	<-started
	time.Sleep(20 * time.Millisecond)
	if err := p2.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 未取消在途刮削")
	}
	if host2.bridgeCount() >= 2 {
		t.Fatalf("取消后不应继续请求后续目标，实际 %d 次", host2.bridgeCount())
	}
}

type staticPageHost struct {
	*fakeHost
	calls int
}

func (s *staticPageHost) ListTransferHistory(context.Context, pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error) {
	s.calls++
	items := make([]pluginsdk.TransferHistoryEntry, transferHistoryPageSize)
	for i := range items {
		items[i] = pluginsdk.TransferHistoryEntry{ID: int64(100 + i), MediaSource: "tmdb", MediaID: "1"}
	}
	return &pluginsdk.TransferHistoryPage{Items: items, HasMore: true}, nil
}

func TestHistoryStopsWhenHostIgnoresPageParam(t *testing.T) {
	base := &fakeHost{}
	h := &staticPageHost{fakeHost: base}
	p := &Plugin{host: h}
	entries, truncated, err := p.loadTransferHistoryForGroups(context.Background())
	if err != nil || truncated {
		t.Fatalf("忽略 page 参数的宿主应正常终止而非报错/截断: err=%v truncated=%v", err, truncated)
	}
	if h.calls != 2 || len(entries) != transferHistoryPageSize {
		t.Fatalf("应在检测到重复页后停止（期望 2 次调用一页记录），实际 calls=%d items=%d", h.calls, len(entries))
	}
}
