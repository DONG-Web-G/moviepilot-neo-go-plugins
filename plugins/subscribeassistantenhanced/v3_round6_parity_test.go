package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 第六轮：配置类型/边界、媒体库核验、历史归档、下载事件补齐与生命周期启发式。
func TestRound6ConfigNumericContractAndCadenceBoundary(t *testing.T) {
	cfg, _ := ParseConfig(DefaultConfig(), map[string]any{
		"cadence_min_episodes":            1,
		"auto_check_interval_minutes":     "20",
		"paused_probe_interval_hours":     "48",
		"download_check_interval_minutes": 15,
		"meta_check_interval_hours":       6,
	})
	if cfg.CadenceMinEpisodes != 1 {
		t.Fatalf("cadence_min_episodes=1 must be preserved, got %d", cfg.CadenceMinEpisodes)
	}
	m := cfg.ToMap()
	want := map[string]int{
		"auto_check_interval_minutes":     20,
		"download_check_interval_minutes": 15,
		"meta_check_interval_hours":       6,
		"paused_probe_interval_hours":     48,
	}
	for k, w := range want {
		v, ok := m[k].(int)
		if !ok {
			t.Fatalf("%s must be numeric in ToMap, got %T (%v)", k, m[k], m[k])
		}
		if v != w {
			t.Fatalf("%s=%d, want %d", k, v, w)
		}
	}
}

func TestRound6CanonicalMediaIdentityAndManualTotalField(t *testing.T) {
	sub := &SubscribeRecord{
		ID: 1, Name: "示例", Type: MediaTypeTV, TMDBID: 123, DoubanID: "456",
		MediaSource: "imdb", MediaID: "tt1234567", Season: intPtr(1),
	}
	src, id := subscribeMediaIdentity(sub)
	if src != "imdb" || id != "tt1234567" {
		t.Fatalf("explicit V3 media identity must win, got %q:%q", src, id)
	}
	sub.MediaSource, sub.MediaID = "", ""
	src, id = subscribeMediaIdentity(sub)
	if src != "themoviedb" || id != "123" {
		t.Fatalf("legacy fallback identity got %q:%q", src, id)
	}

	manual := &SubscribeRecord{ID: 2, Name: "手动", Type: MediaTypeTV, ManualTotalEpisode: true}
	if !isManualTotalEpisode(manual) {
		t.Fatal("top-level manual_total_episode must be recognized without note sync")
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	stored := &SubscribeRecord{ID: 2, Name: "手动", Type: MediaTypeTV, TotalEpisode: 99, State: "R", ManualTotalEpisode: true}
	mock.subs[2] = stored
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["2"] = SubscribeTask{State: "P", LockedTotal: 99, OrigTotalEpisode: 12, PendingSources: map[string]PendingSourceEntry{PendingSourceJudge: {Since: 1}}}
		return true
	})
	changed, err := p.releaseMPGoPendingProtection(ctx, p.cfg, stored, 12, &SubscribeTask{State: "P", LockedTotal: 99})
	if err != nil || !changed {
		t.Fatalf("release pending protection failed: changed=%v err=%v", changed, err)
	}
	if stored.ManualTotalEpisode || isManualTotalEpisode(stored) || stored.TotalEpisode != 12 {
		t.Fatalf("manual total/protection not restored in memory: %+v", stored)
	}
}

func TestRound6NonTMDBSubscriptionDoesNotUseLegacyTMDBID(t *testing.T) {
	for _, source := range []string{"douban", "imdb", "bangumi"} {
		sub := &SubscribeRecord{
			ID:          3,
			Type:        MediaTypeTV,
			MediaSource: source,
			MediaID:     "native-id",
			TMDBID:      123,
		}
		if got := subscribeTMDBID(sub); got != 0 {
			t.Fatalf("non-TMDB source %q must not use legacy TMDBID, got %d", source, got)
		}
	}
	if got := subscribeTMDBID(&SubscribeRecord{MediaSource: "themoviedb", TMDBID: 123}); got != 123 {
		t.Fatalf("TMDB source should use TMDBID, got %d", got)
	}
}

func TestRound6MediaLibraryVerifiedAndCompleteSemantics(t *testing.T) {
	target := []int{1, 2, 3}
	exists, existing, missing, err := mediaLibraryTVResult(&pluginsdk.MediaLibraryExistsResponse{
		Verified: false, Reason: "未连接可用媒体服务器且本地媒体库快照为空",
	}, target)
	if err == nil || exists || len(existing) != 0 || len(missing) != 3 {
		t.Fatalf("unverified media library must be query failure, got exists=%v existing=%v missing=%v err=%v", exists, existing, missing, err)
	}
	exists, existing, missing, err = mediaLibraryTVResult(&pluginsdk.MediaLibraryExistsResponse{
		Verified: true, Complete: true,
	}, target)
	if err != nil || !exists || len(missing) != 0 || len(existing) != 3 {
		t.Fatalf("verified complete response must cover full target, got exists=%v existing=%v missing=%v err=%v", exists, existing, missing, err)
	}
	exists, existing, missing, err = mediaLibraryTVResult(&pluginsdk.MediaLibraryExistsResponse{
		Verified: true, Complete: false, Exists: true, ExistingEpisodes: []int{1, 3},
	}, target)
	if err != nil || exists || len(existing) != 2 || len(missing) != 1 || missing[0] != 2 {
		t.Fatalf("partial verified response got exists=%v existing=%v missing=%v err=%v", exists, existing, missing, err)
	}
	if _, _, _, err = mediaLibraryTVResult(nil, target); err == nil {
		t.Fatal("nil media library response must fail")
	}
}

func TestRound6ArchiveSubscribeHistoryPayloadKeepsScope(t *testing.T) {
	eg := "eg-5"
	sub := &SubscribeRecord{
		ID: 7, Name: "示例剧", Year: "2025", Type: MediaTypeTV, TMDBID: 1001, DoubanID: "d7",
		MediaSource: "themoviedb", MediaID: "1001", Season: intPtr(2), EpisodeGroup: &eg,
		Poster: "p", Backdrop: "b", Description: "desc", TotalEpisode: 12, StartEpisode: 3,
		Vote: 8.5, Username: "alice", Sites: []int64{1, 2}, FilterGroups: []string{"g1"},
		BestVersion: true, BestVersionFull: false, SavePath: "/tmp/a", Downloader: "qb",
		Quality: "1080p", Resolution: "1920x1080", Effect: "HDR", Include: "inc", Exclude: "exc",
		UserNote: "note", Keyword: "kw", IMDBID: "tt1", CustomWords: "cw",
	}
	req := buildArchiveSubscribeRequest(sub)
	if req.Title != sub.Name || req.MediaSource != "themoviedb" || req.MediaID != "1001" {
		t.Fatalf("identity fields missing: %+v", req)
	}
	if req.EpisodeGroup != "eg-5" || req.TotalEpisode == nil || *req.TotalEpisode != 12 ||
		req.StartEpisode == nil || *req.StartEpisode != 3 || req.Season == nil || *req.Season != 2 {
		t.Fatalf("scope/progress fields missing: %+v", req)
	}
	if req.TMDBID == nil || *req.TMDBID != 1001 || req.BestVersion != 1 || req.BestVersionFull {
		t.Fatalf("TMDB/best-version fields incorrect: %+v", req)
	}
	if req.Poster != "p" || req.Backdrop != "b" || req.Description != "desc" || req.Username != "alice" ||
		len(req.Sites) != 2 || len(req.FilterGroups) != 1 || req.Vote == nil || *req.Vote != 8.5 {
		t.Fatalf("metadata fields missing: %+v", req)
	}
}

func TestRound6DownloadHistoryEnrichmentLookup(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	mock.downloadHistory = []DownloadHistoryRow{
		{DownloadHash: "HASH-A", SubscribeID: 1, TorrentName: "Show S01E03-E04", Episodes: "3,4", TorrentDesc: "desc", TorrentSite: "siteA"},
		{DownloadHash: "HASH-B", SubscribeID: 1, TorrentName: "Show S01E01", Episodes: "1"},
	}
	row := p.lookupDownloadHistoryForEvent(ctx, 1, "hash-a", "")
	if row == nil || row.Episodes != "3,4" || row.TorrentDesc != "desc" || row.TorrentSite != "siteA" {
		t.Fatalf("hash lookup did not enrich event: %+v", row)
	}
	if got := p.lookupDownloadHistoryForEvent(ctx, 1, "missing-hash", "Show S01E01"); got != nil {
		t.Fatalf("non-empty unmatched hash must not fall back to title, got %+v", got)
	}
	if got := p.lookupDownloadHistoryForEvent(ctx, 1, "", "Show S01E01"); got == nil || got.DownloadHash != "HASH-B" {
		t.Fatalf("title fallback lookup failed: %+v", got)
	}
}

func TestRound6LastDownloadDateUsesAuthoritativeIdentityAndSeason(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 10, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1)}
	mock.downloadHistory = []DownloadHistoryRow{
		{SubscribeID: 10, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S1", Date: "2026-01-01 10:00:00"},
		{SubscribeID: 99, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S01", Date: "2026-06-01 10:00:00"},
		{SubscribeID: 10, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S2", Date: "2026-07-01 10:00:00"},
		{SubscribeID: 0, Type: MediaTypeTV, Title: "Other", Year: "2020", TMDBID: 100, Seasons: "S01", Date: "2026-08-01 10:00:00"},
	}
	got := p.findLastDownloadDate(ctx, sub)
	if got == nil || got.Format("2006-01-02") != "2026-01-01" {
		t.Fatalf("authoritative subscribe_id/season should yield 2026-01-01, got %v", got)
	}
	mock.downloadHistory = []DownloadHistoryRow{
		{SubscribeID: 0, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S1,S2", Date: "2026-02-02 10:00:00"},
		{SubscribeID: 0, Type: MediaTypeTV, Title: "Show", Year: "2019", TMDBID: 100, Seasons: "S01", Date: "2026-09-09 10:00:00"},
	}
	got = p.findLastDownloadDate(ctx, sub)
	if got == nil || got.Format("2006-01-02") != "2026-02-02" {
		t.Fatalf("fallback title/year/multi-season match should yield 2026-02-02, got %v", got)
	}
}

func TestRound6DisappearedCompletionHeuristicAndResetFields(t *testing.T) {
	oldSub := &SubscribeRecord{
		ID: 1, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1),
		Date: "2026-05-01 10:00:00", LastUpdate: "2026-05-10 10:00:00",
	}
	oldHistory := &SubscribeRecord{
		ID: 50, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1),
		Date: "2026-04-01 10:00:00",
	}
	if subscribeCompletedByHistory(oldSub, oldHistory) {
		t.Fatal("history older than the current subscription must not look like completion")
	}
	fresh := *oldHistory
	fresh.Date = "2026-05-11 10:00:00"
	if !subscribeCompletedByHistory(oldSub, &fresh) {
		t.Fatal("fresh matching history should count as completion")
	}
	if !subscribeCompletedByHistory(oldSub, &SubscribeRecord{Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1)}) {
		t.Fatal("history without date should keep legacy identity fallback")
	}

	a := &SubscribeRecord{ID: 3, Type: MediaTypeTV, EpisodePriority: map[string]int{"1": 100}, Note: map[string]any{"k": "v"}, CurrentPriority: 1, LackEpisode: 0}
	b := *a
	b.Note = map[string]any{"k": "v"}
	if subscribeResetFieldsChanged(a, &b) {
		t.Fatal("identical reset-tracked fields must not trigger")
	}
	b.EpisodePriority = map[string]int{"1": 0}
	if !subscribeResetFieldsChanged(a, &b) {
		t.Fatal("episode priority reset must trigger backfill detect")
	}
	b = *a
	b.State = "S"
	if subscribeResetFieldsChanged(a, &b) {
		t.Fatal("state-only change must not trigger reset backfill")
	}
	b = *a
	b.Note = map[string]any{"k": "v", "missing_episodes": []int{4, 5}}
	if subscribeResetFieldsChanged(a, &b) {
		t.Fatal("runtime missing_episodes note changes must not retrigger reset backfill")
	}
	b = *a
	b.LackEpisode = 2
	if !subscribeResetFieldsChanged(a, &b) {
		t.Fatal("lack_episode reset must trigger backfill detect")
	}
}

func TestRound6Stage1CleanupHistoryIdentityGuards(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.SubscriptionCleanupHistoryType = "tv"
	cfg.SubscriptionCleanupHistoryScenes = []string{"normal"}
	cfg.Notify = false
	sub := &SubscribeRecord{
		ID: 1, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100,
		Season: intPtr(1), State: "R", TotalEpisode: 12,
	}
	mock.transferHistory = []TransferHistoryEntry{
		{ID: 10, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 100, Seasons: "S01", Episodes: "1", Src: "/src/1", Dest: "/dest/1"},
		{ID: 11, Type: MediaTypeTV, Title: "Show", Year: "2020", TMDBID: 100, Seasons: "S01", Episodes: "1", Src: "/src/old", Dest: "/dest/old"},
		{ID: 12, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 999, Seasons: "S01", Episodes: "1", Src: "/src/wrong", Dest: "/dest/wrong"},
		{ID: 13, Type: MediaTypeTV, Title: "Show", Year: "2024", TMDBID: 0, Seasons: "S1", Episodes: "1", Src: "/src/legacy", Dest: "/dest/legacy"},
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
	if len(snap.Histories) != 2 {
		t.Fatalf("only identity/year-matching histories should be deleted, got %+v", snap.Histories)
	}
	for _, h := range snap.Histories {
		if h.ID == 11 || h.ID == 12 {
			t.Fatalf("mismatched history %d must never enter destructive cleanup", h.ID)
		}
	}
}

func TestRound6TransferCompleteUsesAuthoritativeFieldsAndMoveCleanup(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.Enabled = true
	ctx := context.Background()
	const hash = "abcdef0123456789abcdef0123456789abcdef01"
	subA := &SubscribeRecord{ID: 5, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1), State: "R"}
	subB := &SubscribeRecord{ID: 6, Name: "Show", Year: "2024", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1), State: "R"}
	mock.subs[5], mock.subs[6] = subA, subB
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		for _, sid := range []string{"5", "6"} {
			m[sid] = SubscribeTask{
				State:           "P",
				PendingSources:  map[string]PendingSourceEntry{PendingSourceDownload: {Since: float64(now.Unix())}},
				DownloadPending: map[string]DownloadPendingEntry{hash: {Hash: hash, StartedAt: float64(now.Unix())}},
			}
		}
		return true
	})
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		m[hash] = TorrentTask{Hash: hash, SubscribeID: 5, Downloader: "qb", BaselineAt: float64(now.Unix()), Time: float64(now.Unix())}
		return true
	})
	err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"subscribe_id":  int64(5),
			"download_hash": hash,
			"episodes":      []int{2},
			"mode":          "move",
			"media_type":    MediaTypeTV,
			"tmdb_id":       100,
			"season":        1,
			"episode":       2,
			"title":         "Show S01E02",
			"dest_path":     "/tv/Show S01E02.mkv",
			"success":       true,
		},
	})
	if err != nil {
		t.Fatalf("OnEvent transfer.complete failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tasks := p.store.ReadSubscribes(ctx)
		if len(tasks["5"].DownloadPending) == 0 && len(tasks["6"].DownloadPending) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tasks := p.store.ReadSubscribes(ctx)
	if len(tasks["5"].DownloadPending) != 0 {
		t.Fatalf("authoritative subscribe_id=5 pending should be cleared, got %+v", tasks["5"].DownloadPending)
	}
	if len(tasks["6"].DownloadPending) != 1 {
		t.Fatalf("same TMDB/season sibling subscribe 6 must not be touched, got %+v", tasks["6"].DownloadPending)
	}
	if _, exists := p.store.ReadTorrents(ctx)[hash]; exists {
		t.Fatalf("move mode transfer.complete must remove local torrent task %s", hash)
	}
}

func TestRound6FrontendRunSavesDraftAndStepperPreservesInput(t *testing.T) {
	data, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	html := string(data)
	for _, needle := range []string{
		"cfg.onlyonce=false; cfg.reset_task=false;",
		"return api('/run','POST', {}, 600000);",
		"function parseInput(v, current)",
		"if (!s) return current;",
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("ui/index.html missing round6 frontend parity snippet: %s", needle)
		}
	}
}
