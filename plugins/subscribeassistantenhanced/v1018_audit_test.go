package main

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ==================== 宿主 main 94a9913 / 下一版本（#562/#563/#568/#569/#570）审计回归 ====================

// TestV1018HostTMDBStatusEpisodeMappingAndSignals 验证 #570：
// 宿主仅返回 GetTMDBMetadata（无插件 TMDB Key 或直连失败）时，E/I 完结信号也能使用
// 结构化 Status / NextEpisodeToAir / LastEpisodeToAir / EpisodeType；旧宿主空值回退 Raw。
func TestV1018HostTMDBStatusEpisodeMappingAndSignals(t *testing.T) {
	t.Run("host-only structured fields drive E:ended and I:last_ep_beyond", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		host.tmdbFn = func(mediaType string, tmdbID int) (int, any) {
			return http.StatusOK, pluginsdk.TMDBMetadataResponse{
				MediaType: "tv", TMDBID: tmdbID, Title: "宿主信号剧", Year: "2027",
				Status: "Ended",
				NextEpisodeToAir: &pluginsdk.TMDBEpisodeItem{
					SeasonNumber: 2, EpisodeNumber: 2, AirDate: "2028-01-15", EpisodeType: "premiere",
				},
				LastEpisodeToAir: &pluginsdk.TMDBEpisodeItem{
					SeasonNumber: 2, EpisodeNumber: 1, AirDate: "2028-01-08", EpisodeType: "finale", Name: "新季首集",
				},
				Seasons: []map[string]any{{"season_number": 1, "episode_count": 12}},
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		sub := &SubscribeRecord{
			ID: 9101, Type: MediaTypeTV, TMDBID: 6101,
			MediaSource: "themoviedb", MediaID: "6101", Season: intPtr(1),
		}
		mi, err := mp.FetchMediaInfo(context.Background(), sub)
		if err != nil || mi == nil {
			t.Fatalf("host-only FetchMediaInfo failed: mi=%+v err=%v", mi, err)
		}
		if mi.Status != "Ended" {
			t.Fatalf("structured host Status not mapped: %q", mi.Status)
		}
		if mi.NextEpisodeToAir == nil || mi.NextEpisodeToAir.SeasonNumber != 2 ||
			mi.NextEpisodeToAir.EpisodeNumber != 2 || mi.NextEpisodeToAir.EpisodeType != "premiere" ||
			mi.NextEpisodeToAir.AirDate != "2028-01-15" {
			t.Fatalf("NextEpisodeToAir not mapped: %+v", mi.NextEpisodeToAir)
		}
		if mi.LastEpisodeToAir == nil || mi.LastEpisodeToAir.SeasonNumber != 2 ||
			mi.LastEpisodeToAir.EpisodeNumber != 1 ||
			mi.LastEpisodeToAir.EpisodeType != "finale" || mi.LastEpisodeToAir.Name != "新季首集" {
			t.Fatalf("LastEpisodeToAir not mapped: %+v", mi.LastEpisodeToAir)
		}

		scope := SeasonScope{
			TMDBID: 6101, Season: intPtr(1),
			Episodes: []TMDBEpisode{
				{SeasonNumber: 1, EpisodeNumber: 11, AirDate: "2027-05-25", EpisodeType: "standard"},
				{SeasonNumber: 1, EpisodeNumber: 12, AirDate: "2027-06-01", EpisodeType: "finale"},
			},
			Total: 2,
		}
		today := time.Date(2027, 6, 2, 0, 0, 0, 0, time.UTC)
		eSig := checkESignal(mi, scope, today)
		if eSig == nil || !eSig.Completed || len(eSig.Signals) != 1 || eSig.Signals[0] != "E:ended" {
			t.Fatalf("structured host Status should produce E:ended: %+v", eSig)
		}

		// I-2：last_episode_to_air 落在后续季（结构化 LastEpisodeToAir 驱动）。
		mi.Status = "Returning Series"
		iSig := checkISignal(mi, scope, 7, false, today)
		if iSig == nil || !iSig.Completed || len(iSig.Signals) != 1 || iSig.Signals[0] != "I:last_ep_beyond" {
			t.Fatalf("structured host LastEpisodeToAir should produce I:last_ep_beyond: %+v", iSig)
		}
	})

	t.Run("host episodes map episode_type and drive E:finale", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		host.tmdbFn = func(mediaType string, tmdbID int) (int, any) {
			return http.StatusOK, pluginsdk.TMDBMetadataResponse{
				MediaType: "tv", TMDBID: tmdbID, Title: "结局标记剧", Year: "2027",
				Status: "Returning Series",
				LastEpisodeToAir: &pluginsdk.TMDBEpisodeItem{
					SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2027-06-01", EpisodeType: "finale",
				},
				Seasons: []map[string]any{{"season_number": 1, "episode_count": 2}},
			}
		}
		host.episodesFn = func(id int, season *int, group string) (int, any) {
			return http.StatusOK, pluginsdk.TMDBTVEpisodesResponse{
				TMDBID: id, Season: season,
				Episodes: []pluginsdk.TMDBEpisodeItem{
					{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2027-05-25", EpisodeType: "standard"},
					{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2027-06-01", EpisodeType: "finale", Name: "结局"},
				},
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		sub := &SubscribeRecord{
			ID: 9102, Type: MediaTypeTV, TMDBID: 6102,
			MediaSource: "themoviedb", MediaID: "6102", Season: intPtr(1),
		}
		mi, err := mp.FetchMediaInfo(context.Background(), sub)
		if err != nil || mi == nil {
			t.Fatalf("FetchMediaInfo failed: mi=%+v err=%v", mi, err)
		}
		eps, err := mp.FetchTMDBEpisodes(context.Background(), 6102, 1, "")
		if err != nil || len(eps) != 2 {
			t.Fatalf("host episodes failed: eps=%+v err=%v", eps, err)
		}
		if eps[0].EpisodeType != "standard" || eps[1].EpisodeType != "finale" {
			t.Fatalf("host episode_type not mapped: %+v", eps)
		}
		scope := buildSeasonScope(context.Background(), nil, sub, mi, eps)
		today := time.Date(2027, 6, 2, 0, 0, 0, 0, time.UTC)
		sig := checkESignal(mi, scope, today)
		if sig == nil || !sig.Completed || len(sig.Signals) != 1 || sig.Signals[0] != "E:finale" {
			t.Fatalf("host episode_type finale should produce E:finale: %+v", sig)
		}
	})

	t.Run("direct TMDB failure falls back to host structured fields", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		host.netFetchFn = func(req pluginsdk.NetFetchRequest) (int, any) {
			return http.StatusOK, pluginsdk.NetFetchResponse{StatusCode: http.StatusInternalServerError, Body: `{}`}
		}
		host.tmdbFn = func(mediaType string, tmdbID int) (int, any) {
			return http.StatusOK, pluginsdk.TMDBMetadataResponse{
				MediaType: "tv", TMDBID: tmdbID, Title: "直连失败回退", Status: "Canceled",
				LastEpisodeToAir: &pluginsdk.TMDBEpisodeItem{SeasonNumber: 1, EpisodeNumber: 8, AirDate: "2027-03-01"},
			}
		}
		cfg := DefaultConfig()
		cfg.TMDBAPIKey = "test-key"
		mp := NewMPClient(hc, func() Config { return cfg })
		sub := &SubscribeRecord{
			ID: 9103, Type: MediaTypeTV, TMDBID: 6103,
			MediaSource: "themoviedb", MediaID: "6103", Season: intPtr(1),
		}
		mi, err := mp.FetchMediaInfo(context.Background(), sub)
		if err != nil || mi == nil || mi.Status != "Canceled" || mi.LastEpisodeToAir == nil {
			t.Fatalf("direct failure should fall back to host structured status: mi=%+v err=%v", mi, err)
		}
	})

	t.Run("old host raw fallback and structured precedence", func(t *testing.T) {
		old := mediaInfoFromHostTMDB(&pluginsdk.TMDBMetadataResponse{
			MediaType: "tv", TMDBID: 6201, Title: "旧宿主",
			Raw: map[string]any{
				"status": "Ended",
				"next_episode_to_air": map[string]any{
					"season_number": float64(1), "episode_number": float64(3), "air_date": "2027-06-08",
				},
			},
		}, MediaTypeTV)
		if old.Status != "Ended" || old.NextEpisodeToAir == nil ||
			old.NextEpisodeToAir.SeasonNumber != 1 || old.NextEpisodeToAir.EpisodeNumber != 3 ||
			old.NextEpisodeToAir.AirDate != "2027-06-08" {
			t.Fatalf("old host Raw fallback not applied: %+v", old)
		}
		// 结构化字段优先于 Raw（旧宿主 Raw 中的 status 不得覆盖宿主新投影）。
		both := mediaInfoFromHostTMDB(&pluginsdk.TMDBMetadataResponse{
			MediaType: "tv", TMDBID: 6202, Title: "结构化优先", Status: "Returning Series",
			Raw: map[string]any{"status": "Ended"},
		}, MediaTypeTV)
		if both.Status != "Returning Series" {
			t.Fatalf("structured Status must win over Raw: %q", both.Status)
		}
	})
}

// TestV1018DownloadAddedTitleFallback 验证 #562：
// title_is_fallback=true 时 title 只是回退资源名，不得当作干净媒体标题匹配下载历史 Title；
// 旧宿主缺失该字段时保持原行为（title 可作为干净标题匹配 Title）。
func TestV1018DownloadAddedTitleFallback(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("candidate matching semantics", func(t *testing.T) {
		p, mock := newTestPlugin(now)
		ctx := context.Background()
		mock.downloadHistory = []DownloadHistoryRow{
			{DownloadHash: "h-resource", SubscribeID: 1, TorrentName: "Fallback.Resource.Name", Title: "某媒体", Episodes: "1", TorrentDesc: "by-resource"},
			{DownloadHash: "h-title-only", SubscribeID: 1, TorrentName: "Other.Torrent.Name", Title: "Fallback.Title.Only", Episodes: "1", TorrentDesc: "by-title"},
			{DownloadHash: "h-clean", SubscribeID: 1, TorrentName: "Clean.Show.S01E01", Title: "干净媒体标题", Episodes: "1", TorrentDesc: "by-clean"},
		}

		// fallback 资源名可按 TorrentName 匹配，并标注来源 title_fallback。
		cands := downloadHistoryCandidates("Raw.Torrent.S01E01", "", "Fallback.Resource.Name", true)
		got, source := p.lookupDownloadHistoryForEventMatch(ctx, 1, "", cands...)
		if got == nil || got.TorrentDesc != "by-resource" || source != "title_fallback" {
			t.Fatalf("fallback resource name should match TorrentName with source title_fallback: got=%+v source=%q", got, source)
		}

		// fallback 资源名不得当作干净标题匹配历史 Title。
		cands = downloadHistoryCandidates("Raw.Torrent.S02E01", "", "Fallback.Title.Only", true)
		if got, source = p.lookupDownloadHistoryForEventMatch(ctx, 1, "", cands...); got != nil {
			t.Fatalf("fallback resource name must not match history Title: got=%+v source=%q", got, source)
		}

		// title_year 派生的干净标题可按 Title 匹配（来源 clean_title），优先于回退资源名。
		cands = downloadHistoryCandidates("Raw.Torrent.S01E01", "干净媒体标题", "Fallback.Resource.Name", true)
		got, source = p.lookupDownloadHistoryForEventMatch(ctx, 1, "", cands...)
		if got == nil || got.TorrentDesc != "by-clean" || source != "clean_title" {
			t.Fatalf("clean title should match history Title: got=%+v source=%q", got, source)
		}

		// 旧宿主无 title_is_fallback 字段：title 仍是干净媒体标题，可匹配历史 Title。
		cands = downloadHistoryCandidates("Not.In.History.S01E01", "干净媒体标题", "", false)
		got, source = p.lookupDownloadHistoryForEventMatch(ctx, 1, "", cands...)
		if got == nil || got.TorrentDesc != "by-clean" || source != "title" {
			t.Fatalf("legacy clean title match regressed: got=%+v source=%q", got, source)
		}
	})

	t.Run("event fallback keeps resource title and does not treat it as clean title", func(t *testing.T) {
		p, mock := newTestPlugin(now)
		p.cfg.Enabled = true
		sub := &SubscribeRecord{
			ID: 4101, Name: "干净媒体标题", Type: MediaTypeTV, TMDBID: 7101,
			MediaSource: "themoviedb", MediaID: "7101", Season: intPtr(1), State: "R",
		}
		mock.subs[4101] = sub
		ctx := context.Background()
		hash := "dddddddddddddddddddddddddddddddddddddddd"
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
			Type: pluginsdk.EventDownloadAdded,
			Payload: map[string]any{
				"subscribe_id":      float64(4101),
				"download_hash":     hash,
				"downloader":        "qb",
				"title":             "Raw.Resource.Name.S01E01.2160p",
				"title_year":        "干净媒体标题 (2027)",
				"title_is_fallback": true,
				"torrent_title":     "Raw.Resource.Name.S01E01.2160p",
				"download_episodes": "E01",
				"site_name":         "ExampleSite",
				"media_source":      "themoviedb",
				"media_id":          "7101",
				"media_type":        "电视剧",
			},
		}); err != nil {
			t.Fatalf("OnEvent download.added fallback failed: %v", err)
		}
		if !waitForCondition(t, 3*time.Second, func() bool {
			_, ok := p.store.ReadTorrents(ctx)[hash]
			return ok
		}) {
			t.Fatal("fallback download.added did not register torrent task")
		}
		task := p.store.ReadTorrents(ctx)[hash]
		if task.Title != "Raw.Resource.Name.S01E01.2160p" {
			t.Fatalf("fallback title must remain resource-name semantics, got %q", task.Title)
		}
		if task.SubscribeID != 4101 || len(task.Episodes) != 1 || task.Episodes[0] != 1 {
			t.Fatalf("fallback torrent task fields mismatch: %+v", task)
		}
	})

	t.Run("legacy event without title_is_fallback keeps old title behavior", func(t *testing.T) {
		p, mock := newTestPlugin(now)
		p.cfg.Enabled = true
		sub := &SubscribeRecord{
			ID: 4102, Name: "旧宿主媒体", Type: MediaTypeTV, TMDBID: 7102,
			MediaSource: "themoviedb", MediaID: "7102", Season: intPtr(1), State: "R",
		}
		mock.subs[4102] = sub
		ctx := context.Background()
		hash := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
			Type: pluginsdk.EventDownloadAdded,
			Payload: map[string]any{
				"subscribe_id":      float64(4102),
				"download_hash":     hash,
				"downloader":        "qb",
				"title":             "旧宿主媒体",
				"torrent_title":     "Legacy.Show.S01E02.1080p",
				"download_episodes": "E02",
				"media_source":      "themoviedb",
				"media_id":          "7102",
				"media_type":        "电视剧",
			},
		}); err != nil {
			t.Fatalf("OnEvent legacy download.added failed: %v", err)
		}
		if !waitForCondition(t, 3*time.Second, func() bool {
			_, ok := p.store.ReadTorrents(ctx)[hash]
			return ok
		}) {
			t.Fatal("legacy download.added did not register torrent task")
		}
		task := p.store.ReadTorrents(ctx)[hash]
		if task.Title != "Legacy.Show.S01E02.1080p" || len(task.Episodes) != 1 || task.Episodes[0] != 2 {
			t.Fatalf("legacy download.added task mismatch: %+v", task)
		}
	})
}

// TestV1018TransferHistoryContextAndCleanup 验证 #568：
// TransferHistoryEntry 新字段映射、季范围（S01-S03）、订阅/历史规范媒体身份与 episode_group
// 在 Stage 1 快照、Stage 2 事件清理以及无 subscribe_id 归属解析中的生效与旧宿主回退。
func TestV1018TransferHistoryContextAndCleanup(t *testing.T) {
	t.Run("map new transfer history fields", func(t *testing.T) {
		rows := transferHistoryEntriesFromHost([]pluginsdk.TransferHistoryEntry{{
			ID: 7, SrcPath: "/src", DestPath: "/dest", Type: MediaTypeTV, Title: "剧", Year: "2026",
			TMDBID: 10, MediaSource: "douban", MediaID: "d-10", Season: "S01-S03", Episode: "1-2",
			EpisodeGroup: "eg-10", DownloadHash: "h", Status: true,
		}})
		if len(rows) != 1 || rows[0].MediaSource != "douban" || rows[0].MediaID != "d-10" ||
			rows[0].EpisodeGroup != "eg-10" || rows[0].Seasons != "S01-S03" || rows[0].Episodes != "1-2" {
			t.Fatalf("transfer history context fields not mapped: %+v", rows)
		}
	})

	t.Run("season range matching", func(t *testing.T) {
		cases := []struct {
			raw, want string
			ok        bool
		}{
			{"S01-S03", "S02", true},
			{"S01-S03", "S01", true},
			{"S01-S03", "S03", true},
			{"S01-S03", "S04", false},
			{"S01–S03", "S02", true},
			{"S01~S02", "S02", true},
			{"S01,S05", "S05", true},
			{"S01,S05", "S02", false},
			{"S01", "S01", true},
			{"", "S02", true},
		}
		for _, tc := range cases {
			if got := historySeasonIncludes(tc.raw, tc.want); got != tc.ok {
				t.Errorf("historySeasonIncludes(%q, %q) = %v, want %v", tc.raw, tc.want, got, tc.ok)
			}
		}
	})

	t.Run("stage1 uses identity episode_group and season range", func(t *testing.T) {
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		p, mock := newTestPlugin(now)
		ctx := context.Background()
		cfg := p.cfg
		cfg.SubscriptionCleanupHistoryType = "tv"
		cfg.SubscriptionCleanupHistoryScenes = []string{"normal"}
		cfg.Notify = false
		eg := "eg-1"
		sub := &SubscribeRecord{
			ID: 1, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100,
			MediaSource: "douban", MediaID: "d1", Season: intPtr(1), EpisodeGroup: &eg,
			State: "R", TotalEpisode: 12,
		}
		mock.transferHistory = []TransferHistoryEntry{
			// 显式身份一致 + 剧集组一致 + 季范围覆盖 S01：命中
			{ID: 1, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, MediaSource: "douban", MediaID: "d1", EpisodeGroup: "eg-1", Seasons: "S01-S02", Episodes: "1", Src: "/src/1", Dest: "/dest/1"},
			// 同身份但剧集组不一致：跳过
			{ID: 2, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, MediaSource: "douban", MediaID: "d1", EpisodeGroup: "eg-2", Seasons: "S01", Episodes: "1", Src: "/src/2", Dest: "/dest/2"},
			// 显式身份冲突（同来源不同 ID）：即便 TMDBID 相同也绝不进入不可逆删除
			{ID: 3, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, MediaSource: "douban", MediaID: "d-other", Seasons: "S01", Episodes: "1", Src: "/src/3", Dest: "/dest/3"},
			// 旧宿主历史行（无身份/无剧集组）：回退 TMDBID 旧逻辑，季范围新格式仍可命中
			{ID: 4, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S01-S02", Episodes: "1", Src: "/src/4", Dest: "/dest/4"},
			// 旧宿主历史行：季不覆盖 S01
			{ID: 5, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S02", Episodes: "1", Src: "/src/5", Dest: "/dest/5"},
		}
		p.handleDownloadStageHistoryCleanup(ctx, cfg, sub, "Show.S01E01", []int{1})
		snaps := p.store.ReadCleanupHistories(ctx)
		if len(snaps) != 1 {
			t.Fatalf("expected one cleanup snapshot, got %d", len(snaps))
		}
		var snap CleanupSnapshot
		for _, v := range snaps {
			snap = v
		}
		if snap.MediaSource != "themoviedb" || snap.MediaID != "100" {
			t.Fatalf("canonical snapshot identity mismatch: %+v", snap)
		}
		if snap.OriginMediaSource != "douban" || snap.OriginMediaID != "d1" || snap.EpisodeGroup != "eg-1" {
			t.Fatalf("origin identity / episode group not recorded: %+v", snap)
		}
		gotIDs := map[int64]bool{}
		for _, h := range snap.Histories {
			gotIDs[h.ID] = true
		}
		if len(gotIDs) != 2 || !gotIDs[1] || !gotIDs[4] {
			t.Fatalf("stage1 matched history IDs = %v, want {1,4}", gotIDs)
		}
	})

	t.Run("stage2 matches origin identity and episode_group", func(t *testing.T) {
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		p, _ := newTestPlugin(now)
		ctx := context.Background()
		cfg := p.cfg
		cfg.Notify = false
		base := CleanupSnapshot{
			SubscribeID: 1, MediaSource: "themoviedb", MediaID: "100",
			OriginMediaSource: "douban", OriginMediaID: "d1",
			Type: MediaTypeTV, Season: "S01", Scene: "normal", TargetEpisodes: []int{1},
			Time: float64(now.Unix()),
		}
		snapA := base
		snapA.EpisodeGroup = "eg-1"
		snapA.Histories = []TransferHistoryEntry{{ID: 11, Episodes: "E01", Dest: "/lib/a1.mkv"}}
		snapB := base
		snapB.EpisodeGroup = "eg-2"
		snapB.Histories = []TransferHistoryEntry{{ID: 12, Episodes: "E01", Dest: "/lib/b1.mkv"}}
		_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
			m["a"] = snapA
			m["b"] = snapB
			return true
		})

		// 事件只带显式非 TMDB 身份 + 剧集组（tmdbID=0）：按原始主身份与剧集组精确消费 eg-2。
		p.handleTransferStageHistoryCleanupWithContext(ctx, cfg,
			transferCompleteContext{MediaSource: "douban", MediaID: "d1", EpisodeGroup: "eg-2"},
			0, MediaTypeTV, intPtr(1), intPtr(1), "/lib/b1.mkv")
		left := p.store.ReadCleanupHistories(ctx)
		if _, ok := left["b"]; ok {
			t.Fatalf("eg-2 snapshot should be consumed, left=%v", left)
		}
		if _, ok := left["a"]; !ok {
			t.Fatal("eg-1 snapshot must not be consumed by eg-2 event")
		}

		// 同源显式身份冲突（douban 不同 ID）即使 tmdbID 相同也不得消费快照，避免跨媒体删除。
		p.handleTransferStageHistoryCleanupWithContext(ctx, cfg,
			transferCompleteContext{MediaSource: "douban", MediaID: "d-other", EpisodeGroup: "eg-1"},
			100, MediaTypeTV, intPtr(1), intPtr(1), "/lib/a1.mkv")
		if got := p.store.ReadCleanupHistories(ctx); len(got) != 1 {
			t.Fatalf("conflicting explicit identity must not consume snapshot, left=%v", got)
		}

		// 旧宿主事件（无 media_source/episode_group，仅 tmdb_id）：回退 canonical TMDB 匹配消费 eg-1。
		p.handleTransferStageHistoryCleanup(ctx, cfg, 100, MediaTypeTV, intPtr(1), intPtr(1), "/lib/a1.mkv")
		if got := p.store.ReadCleanupHistories(ctx); len(got) != 0 {
			t.Fatalf("old-host tmdb fallback should consume remaining snapshot, left=%v", got)
		}
	})

	t.Run("transfer.complete resolves unique subscribe by identity season and episode_group", func(t *testing.T) {
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		p, mock := newTestPlugin(now)
		p.cfg.Enabled = true
		ctx := context.Background()
		egA, egB := "eg-A", "eg-B"
		subS1 := &SubscribeRecord{ID: 5001, Name: "Show", Type: MediaTypeTV, TMDBID: 8001, MediaSource: "douban", MediaID: "d1", Season: intPtr(1), State: "R"}
		subS2A := &SubscribeRecord{ID: 5002, Name: "Show", Type: MediaTypeTV, TMDBID: 8001, MediaSource: "douban", MediaID: "d1", Season: intPtr(2), EpisodeGroup: &egA, State: "R"}
		subS2B := &SubscribeRecord{ID: 5003, Name: "Show", Type: MediaTypeTV, TMDBID: 8001, MediaSource: "douban", MediaID: "d1", Season: intPtr(2), EpisodeGroup: &egB, State: "R"}
		mock.subs[5001], mock.subs[5002], mock.subs[5003] = subS1, subS2A, subS2B
		hash := "ffffffffffffffffffffffffffffffffffffffff"
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			for _, sid := range []string{"5001", "5002", "5003"} {
				m[sid] = SubscribeTask{DownloadPending: map[string]DownloadPendingEntry{hash: {Hash: hash, StartedAt: float64(now.Unix())}}}
			}
			return true
		})
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
			Type: pluginsdk.EventTransferComplete,
			Payload: map[string]any{
				"download_hash": hash, "media_type": "电视剧", "season": 2, "episode": 1,
				"media_source": "douban", "media_id": "d1", "episode_group": "eg-A",
				"title": "Show", "success": true,
			},
		}); err != nil {
			t.Fatalf("OnEvent transfer.complete failed: %v", err)
		}
		if !waitForCondition(t, 3*time.Second, func() bool {
			return len(p.store.ReadSubscribes(ctx)["5002"].DownloadPending) == 0
		}) {
			t.Fatal("transfer.complete with identity/episode_group did not resolve unique subscribe 5002")
		}
		time.Sleep(120 * time.Millisecond)
		tasks := p.store.ReadSubscribes(ctx)
		if len(tasks["5001"].DownloadPending) != 1 || len(tasks["5003"].DownloadPending) != 1 {
			t.Fatalf("other season/episode-group subscribes must not be touched: 5001=%d 5003=%d",
				len(tasks["5001"].DownloadPending), len(tasks["5003"].DownloadPending))
		}
	})

	t.Run("old host event without context fields keeps tmdb fallback", func(t *testing.T) {
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		p, mock := newTestPlugin(now)
		p.cfg.Enabled = true
		ctx := context.Background()
		sub := &SubscribeRecord{ID: 5101, Name: "OldHost", Type: MediaTypeTV, TMDBID: 8101, Season: intPtr(1), State: "R"}
		mock.subs[5101] = sub
		hash := "abababababababababababababababababababab"
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			m["5101"] = SubscribeTask{DownloadPending: map[string]DownloadPendingEntry{hash: {Hash: hash, StartedAt: float64(now.Unix())}}}
			return true
		})
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
			Type: pluginsdk.EventTransferComplete,
			Payload: map[string]any{
				"download_hash": hash, "media_type": "电视剧", "season": 1, "episode": 1,
				"tmdb_id": 8101, "title": "OldHost", "success": true,
			},
		}); err != nil {
			t.Fatalf("OnEvent old-host transfer.complete failed: %v", err)
		}
		if !waitForCondition(t, 3*time.Second, func() bool {
			return len(p.store.ReadSubscribes(ctx)["5101"].DownloadPending) == 0
		}) {
			t.Fatal("old-host transfer.complete tmdb fallback regressed")
		}
	})
}

// TestV1018InitReasonAwareConvergence 验证 #563：
// config_convergence 只应用配置并返回准确 Enabled/CronJobs，跳过一次性开关消费/ConfigSave/
// 任务取消与重排；user_save 按原语义消费；空 reason（旧宿主）由既有 v1017 测试覆盖。
func TestV1018InitReasonAwareConvergence(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	hc, host := newSAEV1017Host(t)
	p, mock := newTestPlugin(now)
	mock.hostBackfillOK = true
	mock.subs[503] = &SubscribeRecord{
		ID: 503, Name: "洗版剧", Type: MediaTypeTV, TMDBID: 5030,
		Season: intPtr(1), TotalEpisode: 12, State: "R", BestVersion: true,
	}
	mock.mediaExists[503] = []int{1, 2}
	counter := &countingListAPI{mockHostAPI: mock}
	p.api = counter
	p.onlyOnceDelay = 300 * time.Millisecond

	raw := DefaultConfig().ToMap()
	raw["enabled"] = true
	raw["onlyonce"] = true
	raw["reset_task"] = true
	raw["backfill_best_version_now"] = true
	raw["new_sub_watch_interval"] = 0
	raw["best_version_type"] = "no"
	raw["verify_enabled"] = false
	raw["pending_download_enabled"] = false
	raw["download_monitor_enabled"] = false
	raw["pause_enhanced_enabled"] = false
	raw["notify"] = false
	wantCfg, _ := ParseConfig(DefaultConfig(), raw)
	wantCron := wantCfg.BuildCronJobs()

	ctx := context.Background()

	// 1) 仅有收敛 Init（无同轮 user_save）：不得消费一次性开关、不得写回配置、不得取消/重排任务。
	resp, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw, Reason: pluginsdk.InitReasonConfigConvergence})
	if err != nil || resp == nil || !resp.OK {
		t.Fatalf("convergence Init failed: resp=%+v err=%v", resp, err)
	}
	if got := len(host.savedConfigs()); got != 0 {
		t.Fatalf("convergence Init must not ConfigSave, got %d saves", got)
	}
	if !resp.Enabled || !reflect.DeepEqual(resp.CronJobs, wantCron) {
		t.Fatalf("convergence Init must return accurate Enabled/CronJobs: enabled=%v cron=%+v want=%+v", resp.Enabled, resp.CronJobs, wantCron)
	}
	cfgAfter := p.currentConfig()
	if !cfgAfter.OnlyOnce || !cfgAfter.ResetTask || !cfgAfter.BackfillBestVersionNow {
		t.Fatalf("convergence Init must not consume one-shot switches: %+v", cfgAfter)
	}
	time.Sleep(350 * time.Millisecond)
	if pluginLastRun(p) != "" {
		t.Fatalf("convergence Init must not arm onlyonce run, lastRun=%q", pluginLastRun(p))
	}
	if got := counter.listCalls.Load(); got != 0 {
		t.Fatalf("convergence Init must not run reset/backfill/list, got %d list calls", got)
	}
	if got := host.emptySetCount("subscribes"); got != 0 {
		t.Fatalf("convergence Init must not clear buckets, got %d", got)
	}

	// 2) user_save：按原语义消费一次性开关 + ConfigSave + 执行重置/回填/一次性巡检。
	if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("user_save Init failed: %v", err)
	}
	saved := host.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("user_save Init should persist one-shot resets once, got %d saves", len(saved))
	}
	for _, key := range []string{"onlyonce", "reset_task", "backfill_best_version_now"} {
		if v, ok := saved[0][key].(bool); !ok || v {
			t.Fatalf("user_save Init must persist %s=false, got %#v", key, saved[0][key])
		}
	}
	// #569：重置/回填在后台执行，Init 本身不等待；等待后台动作完成后再断言执行结果。
	if !waitForCondition(t, 5*time.Second, func() bool {
		mock.mu.Lock()
		backfill := len(mock.hostBackfillCalls)
		mock.mu.Unlock()
		return backfill == 1 && host.emptySetCount("subscribes") == 1
	}) {
		t.Fatalf("user_save Init one-shot reset/backfill did not run in background: backfill=%d resets=%d",
			func() int { mock.mu.Lock(); defer mock.mu.Unlock(); return len(mock.hostBackfillCalls) }(), host.emptySetCount("subscribes"))
	}
	mock.mu.Lock()
	backfillCalls := len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillCalls != 1 || host.emptySetCount("subscribes") != 1 {
		t.Fatalf("user_save Init should run reset+backfill once: backfill=%d resets=%d", backfillCalls, host.emptySetCount("subscribes"))
	}
	// reset restore + backfill 各读取一次订阅列表；onlyonce 延迟 300ms 尚未执行。
	if got := counter.listCalls.Load(); got != 2 {
		t.Fatalf("user_save Init list calls = %d, want 2", got)
	}

	// 3) 同轮收敛 Init（即使携带尚未复位的 onlyonce=true）：不得重复写回/重复调度/取消已安排的一次性巡检。
	if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw, Reason: pluginsdk.InitReasonConfigConvergence}); err != nil {
		t.Fatalf("convergence Init after user_save failed: %v", err)
	}
	if got := len(host.savedConfigs()); got != 1 {
		t.Fatalf("convergence Init after user_save must not persist again, got %d saves", got)
	}
	mock.mu.Lock()
	backfillCalls = len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillCalls != 1 || host.emptySetCount("subscribes") != 1 {
		t.Fatalf("convergence Init must not repeat reset/backfill: backfill=%d resets=%d", backfillCalls, host.emptySetCount("subscribes"))
	}
	// 一次性巡检仍应只执行一次。
	if !waitForCondition(t, 5*time.Second, func() bool { return pluginLastRun(p) != "" }) {
		t.Fatal("onlyonce full check did not run after user_save + convergence Init")
	}
	time.Sleep(200 * time.Millisecond)
	mock.mu.Lock()
	backfillCalls = len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillCalls != 1 {
		t.Fatalf("onlyonce runAllChecks must not trigger extra backfill, got %d", backfillCalls)
	}
	if got := counter.listCalls.Load(); got != 4 {
		t.Fatalf("expected reset+backfill+one full check (4 list calls), got %d", got)
	}

	// 4) 使用已复位配置的收敛 Init：无任何副作用。
	if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: saved[0], Reason: pluginsdk.InitReasonConfigConvergence}); err != nil {
		t.Fatalf("second convergence Init failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := len(host.savedConfigs()); got != 1 {
		t.Fatalf("second convergence Init must not persist, got %d", got)
	}
	if got := counter.listCalls.Load(); got != 4 {
		t.Fatalf("second convergence Init must not run checks, list calls=%d", got)
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}

// TestV1018InitDoesNotWaitForInFlightLongAction 验证 #569：
// 在途长动作（巡检/秒级监听）持有 p.runMu 时，Init（含一次性重置/回填）与收敛 Init 都必须
// 快速返回；一次性动作在锁释放后由后台补齐执行，不丢任务、不重复。
func TestV1018InitDoesNotWaitForInFlightLongAction(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	hc, host := newSAEV1017Host(t)
	p, mock := newTestPlugin(now)
	mock.hostBackfillOK = true
	mock.subs[504] = &SubscribeRecord{
		ID: 504, Name: "洗版剧", Type: MediaTypeTV, TMDBID: 5040,
		Season: intPtr(1), TotalEpisode: 12, State: "R", BestVersion: true,
	}
	mock.mediaExists[504] = []int{1, 2}
	counter := &countingListAPI{mockHostAPI: mock}
	p.api = counter
	p.onlyOnceDelay = 100 * time.Millisecond

	raw := DefaultConfig().ToMap()
	raw["enabled"] = true
	raw["reset_task"] = true
	raw["backfill_best_version_now"] = true
	raw["new_sub_watch_interval"] = 0
	raw["best_version_type"] = "no"
	raw["verify_enabled"] = false
	raw["pending_download_enabled"] = false
	raw["download_monitor_enabled"] = false
	raw["pause_enhanced_enabled"] = false
	raw["notify"] = false

	ctx := context.Background()
	// 构造在途长动作占锁场景（watch tick / 全量巡检 / run 动作都会持有 p.runMu）。
	p.runMu.Lock()
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw, Reason: pluginsdk.InitReasonUserSave}); err != nil {
			t.Errorf("Init failed: %v", err)
		}
		done <- time.Since(start)
	}()
	select {
	case elapsed := <-done:
		if elapsed > time.Second {
			t.Fatalf("Init waited for in-flight runMu: elapsed=%v", elapsed)
		}
	case <-time.After(2 * time.Second):
		p.runMu.Unlock()
		t.Fatal("Init blocked on in-flight long action lock")
	}
	// Init 已返回但长动作尚未执行（配置已消费落盘，动作后台排队）。
	if got := len(host.savedConfigs()); got != 1 {
		t.Fatalf("Init should persist consumed one-shot flags immediately, got %d saves", got)
	}
	mock.mu.Lock()
	backfillBefore := len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillBefore != 0 || host.emptySetCount("subscribes") != 0 {
		t.Fatalf("one-shot actions must not run while runMu is held: backfill=%d resets=%d", backfillBefore, host.emptySetCount("subscribes"))
	}

	// 释放长动作锁后，后台应补齐执行一次重置 + 一次回填。
	p.runMu.Unlock()
	if !waitForCondition(t, 5*time.Second, func() bool {
		mock.mu.Lock()
		backfill := len(mock.hostBackfillCalls)
		mock.mu.Unlock()
		return backfill == 1 && host.emptySetCount("subscribes") == 1
	}) {
		t.Fatal("deferred one-shot actions did not run after runMu released")
	}
	time.Sleep(150 * time.Millisecond)
	if got := counter.listCalls.Load(); got != 2 {
		t.Fatalf("deferred reset+backfill should list twice, got %d", got)
	}

	// 收敛 Init 在 runMu 被占用时同样必须立即返回且无副作用。
	p.runMu.Lock()
	start := time.Now()
	convResp, convErr := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw, Reason: pluginsdk.InitReasonConfigConvergence})
	elapsed := time.Since(start)
	p.runMu.Unlock()
	if convErr != nil || convResp == nil || !convResp.OK {
		t.Fatalf("convergence Init while runMu held failed: resp=%+v err=%v", convResp, convErr)
	}
	if elapsed > time.Second {
		t.Fatalf("convergence Init waited for in-flight runMu: elapsed=%v", elapsed)
	}
	time.Sleep(150 * time.Millisecond)
	mock.mu.Lock()
	backfillAfter := len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillAfter != 1 || host.emptySetCount("subscribes") != 1 {
		t.Fatalf("convergence Init must not rerun one-shot actions: backfill=%d resets=%d", backfillAfter, host.emptySetCount("subscribes"))
	}
	if got := len(host.savedConfigs()); got != 1 {
		t.Fatalf("convergence Init must not ConfigSave, got %d saves", got)
	}
}

// TestV1018TitleBaseWithoutYear 覆盖 #562 的 title_year 清洗辅助。
func TestV1018TitleBaseWithoutYear(t *testing.T) {
	cases := map[string]string{
		"干净媒体标题 (2027)": "干净媒体标题",
		"干净媒体标题（2027）":  "干净媒体标题",
		"无年份标题":         "无年份标题",
		"标题 (2027) 尾部":  "标题 (2027) 尾部",
	}
	for in, want := range cases {
		if got := titleBaseWithoutYear(in); got != want {
			t.Errorf("titleBaseWithoutYear(%q) = %q, want %q", in, got, want)
		}
	}
	if got := strings.TrimSpace(titleBaseWithoutYear("  ")); got != "" {
		t.Errorf("blank title should stay blank, got %q", got)
	}
}
