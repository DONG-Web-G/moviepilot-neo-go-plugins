package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func readUIHTML() (string, error) {
	b, err := os.ReadFile("ui/index.html")
	return string(b), err
}

// 第八轮：订阅助手自身前后端与宿主联动第二次审计回归。

func TestAuditNormalizeHostTorrentProgressAndRawState(t *testing.T) {
	// MP-Go 快照进度固定为 0~100；1 表示 1% 而不是 100%。
	n1 := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "aa", "name": "slow", "size": float64(1000), "progress": float64(1), "state": "downloading",
	})
	if n1.Progress < 0.0099 || n1.Progress > 0.0101 {
		t.Fatalf("progress=1 should normalize to 0.01, got %v", n1.Progress)
	}
	if n1.Completed {
		t.Fatalf("1%% progress torrent must not be completed: %+v", n1)
	}
	n2 := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "bb", "name": "half", "size": float64(1000), "progress": float64(0.5), "state": "downloading",
	})
	if n2.Progress < 0.0049 || n2.Progress > 0.0051 {
		t.Fatalf("progress=0.5 should normalize to 0.005, got %v", n2.Progress)
	}
	nFull := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "cc", "name": "done", "size": float64(1000), "progress": float64(100), "state": "stalled",
		"raw_state": "stalledUP",
	})
	if nFull.Progress != 1.0 || !nFull.Completed {
		t.Fatalf("progress=100 / stalledUP should be completed, got %+v", nFull)
	}
	nQueue := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "dd", "name": "queued", "size": float64(1000), "progress": float64(0), "state": "downloading",
		"raw_state": "queuedDL",
	})
	if !nQueue.QueueWaiting {
		t.Fatalf("raw_state queuedDL should mark QueueWaiting: %+v", nQueue)
	}
}

func TestAuditDoubanReleaseDateMapping(t *testing.T) {
	dm := &pluginsdk.DoubanMetadataResponse{
		DoubanID:      "36000001",
		Title:         "豆瓣剧场版",
		OriginalTitle: "Original",
		Year:          "2027",
		ReleaseDate:   "2027-02-01",
		IMDBID:        "tt1234567",
		Genres:        []string{"动画"},
	}
	mi := mediaInfoFromDouban(dm, &SubscribeRecord{Name: "订阅名", DoubanID: "36000001", Type: MediaTypeTV}, MediaTypeTV)
	if mi == nil || mi.ReleaseDate != "2027-02-01" {
		t.Fatalf("douban release_date must not fall back to year: %+v", mi)
	}
	if mi.Year != "2027" || mi.OriginalTitle != "Original" || mi.IMDBID != "tt1234567" || len(mi.Genres) != 1 {
		t.Fatalf("douban metadata mapping incomplete: %+v", mi)
	}
	// 缺失 release_date 时保持空，而不是写入年份导致 parseDateOnly 误判。
	miEmpty := mediaInfoFromDouban(&pluginsdk.DoubanMetadataResponse{DoubanID: "2", Title: "T", Year: "2027"}, nil, MediaTypeMovie)
	if miEmpty.ReleaseDate != "" {
		t.Fatalf("missing release_date must stay empty, got %q", miEmpty.ReleaseDate)
	}
}

func TestAuditSubscribeHistoryHostFallbackMapping(t *testing.T) {
	items := []pluginsdk.SubscribeHistoryItem{
		{ID: 1, Name: "剧A", Year: "2026", Type: MediaTypeTV, TMDBID: 1001, Season: 2, Date: "2026-12-01 10:00:00", Username: "alice", EpisodeGroup: "grp", TotalEpisode: 12},
		{ID: 2, Name: "电影B", Year: "2025", Type: MediaTypeMovie, TMDBID: 2002, Date: "2026-12-02 10:00:00"},
	}
	tv := subscribeRecordsFromHistoryItems(items, MediaTypeTV)
	if len(tv) != 1 || tv[0].Name != "剧A" || tv[0].TMDBID != 1001 || tv[0].Season == nil || *tv[0].Season != 2 || subscribeEpisodeGroup(tv[0]) != "grp" {
		t.Fatalf("tv history mapping mismatch: %+v", tv)
	}
	if src, id := subscribeMediaIdentity(tv[0]); src != "themoviedb" || id != "1001" {
		t.Fatalf("history identity mismatch: %s:%s", src, id)
	}
	mv := subscribeRecordsFromHistoryItems(items, MediaTypeMovie)
	if len(mv) != 1 || mv[0].Name != "电影B" || mv[0].Season != nil {
		t.Fatalf("movie history mapping mismatch: %+v", mv)
	}
}

func TestAuditHostControlledSubscribeMutations(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	// 1. 宿主受控回填：新版宿主能力优先，不再依赖被 REST PUT 忽略的 episode_priority。
	sub := &SubscribeRecord{
		ID: 211, Name: "分集洗版剧", Type: MediaTypeTV, TMDBID: 2110, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 4, BestVersion: true, State: "R",
		EpisodePriority: map[string]int{"1": 50},
	}
	mock.subs[sub.ID] = sub
	mock.mediaExists[sub.ID] = []int{1, 2}
	mock.hostBackfillOK = true
	updated, filled := p.backfillExistingEpisodes(ctx, sub)
	if !updated || filled <= 0 {
		t.Fatalf("host backfill should report success: updated=%v filled=%d", updated, filled)
	}
	if len(mock.hostBackfillCalls) != 1 || mock.hostBackfillCalls[0] != sub.ID {
		t.Fatalf("expected host backfill call for %d, got %v", sub.ID, mock.hostBackfillCalls)
	}
	if mock.subs[sub.ID].EpisodePriority["1"] != 50 {
		t.Fatal("host mutation path should not fall back to ignored PUT write")
	}

	// 2. 宿主受控洗版达标：优先 mark_satisfied；宿主不支持时才回退 PUT。
	subTV := &SubscribeRecord{
		ID: 212, Name: "洗版剧", Type: MediaTypeTV, TMDBID: 2120, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 2, BestVersion: true, BestVersionFull: false, State: "R",
	}
	mock.subs[subTV.ID] = subTV
	mock.hostMutateOK = true
	if err := p.markBestVersionComplete(ctx, subTV); err != nil {
		t.Fatalf("host mark satisfied failed: %v", err)
	}
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "212:mark_satisfied" {
		t.Fatalf("expected host mark_satisfied call, got %v", mock.hostMutateCalls)
	}
	if len(mock.subs[subTV.ID].EpisodePriority) != 0 {
		t.Fatal("host mutation path should not fall back to ignored PUT write")
	}

	subTV2 := &SubscribeRecord{
		ID: 213, Name: "洗版剧2", Type: MediaTypeTV, TMDBID: 2130, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 2, BestVersion: true, BestVersionFull: false, State: "R",
	}
	mock.subs[subTV2.ID] = subTV2
	mock.hostMutateOK = false
	if err := p.markBestVersionComplete(ctx, subTV2); err == nil {
		t.Fatal("non-applied native mark_satisfied must return error, never fall back to protected episode_priority PUT")
	}
	if len(mock.subs[subTV2.ID].EpisodePriority) != 0 {
		t.Fatalf("must not write protected episode_priority directly, got %+v", mock.subs[subTV2.ID].EpisodePriority)
	}
}

func TestAuditOwnershipPreservedOnPluginCreatedSubscribes(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	// 1. 自动洗版订阅沿用原订阅归属与存储/发布组
	p.cfg.BestVersionType = "all"
	sub := &SubscribeRecord{
		ID: 301, Name: "电影C", Year: "2026", Type: MediaTypeMovie, TMDBID: 3010, State: "N",
		CurrentPriority: 10, Username: "alice", TargetStorage: "u115", ReleaseGroup: "GroupX",
	}
	mock.subs[sub.ID] = sub
	mock.mediaInfos[sub.ID] = &MediaInfo{Type: MediaTypeMovie, TMDBID: 3010, Title: "电影C", TMDBFound: true}
	p.startBestVersionOnComplete(ctx, p.cfg, sub, mock.mediaInfos[sub.ID])
	var created *SubscribeRecord
	for id, s := range mock.subs {
		if id != sub.ID {
			created = s
		}
	}
	if created == nil {
		t.Fatal("expected best-version subscribe created")
	}
	if created.Username != "alice" || created.TargetStorage != "u115" || created.ReleaseGroup != "GroupX" {
		t.Fatalf("best-version subscribe must preserve source ownership/storage/release_group: %+v", created)
	}

	// 2. 完成快照重建保留原始 username，不能落成插件名
	p2, mock2 := newTestPlugin(now)
	eps := make([]TMDBEpisode, 4)
	for i := 0; i < 4; i++ {
		eps[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-12-01"}
	}
	mock2.tmdbEpisodes["555:1:"] = eps
	snapSub := &SubscribeRecord{
		ID: 311, Name: "快照剧", Year: "2026", Type: MediaTypeTV, TMDBID: 555, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 2, Username: "bob", TargetStorage: "local",
	}
	mock2.subs[snapSub.ID] = snapSub
	// 生成快照但使用旧 total=2，随后 TMDB 增集为 4 触发重建
	_ = p2.store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return append(list, CompletionSnapshot{
			MediaSource: "themoviedb", MediaID: "555", Season: intPtr(1),
			TotalAtCompletion: 2, CompletedAt: float64(now.Unix()),
			SubscribeConfig: extractSubscribeConfigForSnapshot(&SubscribeRecord{
				Name: "快照剧", Year: "2026", Type: MediaTypeTV, TMDBID: 555, Season: intPtr(1),
				StartEpisode: 1, TotalEpisode: 2, Username: "bob", TargetStorage: "local",
			}),
		}), true
	})
	// 移除旧订阅，模拟旧订阅已归档/删除后重建
	delete(mock2.subs, snapSub.ID)
	_, rebuilt := p2.runCompletionVerifyAll(ctx, p2.cfg)
	if rebuilt != 1 {
		t.Fatalf("expected rebuilt subscription, got %d", rebuilt)
	}
	var rebuiltSub *SubscribeRecord
	for _, s := range mock2.subs {
		if s.TMDBID == 555 {
			rebuiltSub = s
		}
	}
	if rebuiltSub == nil || rebuiltSub.Username != "bob" || rebuiltSub.TargetStorage != "local" {
		t.Fatalf("rebuilt subscribe must preserve snapshot username/target_storage, got %+v", rebuiltSub)
	}
}

func TestAuditCompletionVerifyAbortsOnListFailure(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	eps := make([]TMDBEpisode, 4)
	for i := 0; i < 4; i++ {
		eps[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-12-01"}
	}
	mock.tmdbEpisodes["666:1:"] = eps
	_ = p.store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return append(list, CompletionSnapshot{
			MediaSource: "themoviedb", MediaID: "666", Season: intPtr(1),
			TotalAtCompletion: 2, CompletedAt: float64(now.Unix()),
			SubscribeConfig: map[string]any{"name": "列表失败剧", "type": MediaTypeTV},
		}), true
	})
	mock.listErr = errors.New("host list down")
	checked, rebuilt := p.runCompletionVerifyAll(ctx, p.cfg)
	if checked != 0 || rebuilt != 0 {
		t.Fatalf("list failure must abort verify, checked=%d rebuilt=%d", checked, rebuilt)
	}
	if len(mock.subs) != 0 {
		t.Fatalf("must not create duplicate subscribe when list fails: %+v", mock.subs)
	}
	if len(p.store.ReadAuditHistory(ctx)) == 0 {
		t.Fatal("list failure should record audit entry")
	}
}

func TestAuditPauseResumeFailureKeepsRecordAndReportsError(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.PauseEnhancedEnabled = true
	sub := &SubscribeRecord{ID: 401, Name: "暂停失败剧", Type: MediaTypeTV, TMDBID: 4010, Season: intPtr(1), State: "S"}
	mock.subs[sub.ID] = sub
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["401"] = SubscribeTask{PauseReason: PauseReasonPreAir, PauseSince: float64(now.Unix()), PauseDetail: "未开播"}
		return true
	})
	mock.updateErr = errors.New("api down")
	if changed, err := p.resumeSubscribe(ctx, p.cfg, sub, nil, false); err == nil || changed {
		t.Fatalf("resume must fail on update error: changed=%v err=%v", changed, err)
	}
	if rec := p.getPauseRecord(ctx, sub.ID); rec == nil || rec.Reason != PauseReasonPreAir {
		t.Fatalf("failed resume must keep pause record, got %+v", rec)
	}
	if sub.State != "S" || mock.subs[sub.ID].State != "S" {
		t.Fatalf("failed resume must keep state S, got %s", mock.subs[sub.ID].State)
	}
	msg := p.executeSubscribeToggleCommand(ctx, p.cfg, "401")
	if !strings.Contains(msg, "恢复订阅失败") || !strings.Contains(msg, "api down") {
		t.Fatalf("toggle command must report failure instead of success, got %q", msg)
	}

	// 暂停方向失败同样必须保留 R 状态并回报失败
	sub2 := &SubscribeRecord{ID: 402, Name: "暂停失败剧2", Type: MediaTypeTV, TMDBID: 4020, Season: intPtr(1), State: "R"}
	mock.subs[sub2.ID] = sub2
	msg2 := p.executeSubscribeToggleCommand(ctx, p.cfg, "402")
	if !strings.Contains(msg2, "暂停订阅失败") || !strings.Contains(msg2, "api down") {
		t.Fatalf("toggle pause failure must report error, got %q", msg2)
	}
	if mock.subs[sub2.ID].State != "R" {
		t.Fatalf("failed pause must keep state R, got %s", mock.subs[sub2.ID].State)
	}
}

func TestAuditTransferCompleteFailureSkipsSideEffects(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.Enabled = true
	const hash = "1234567890abcdef1234567890abcdef12345678"
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["501"] = SubscribeTask{
			State:          "P",
			PendingSources: map[string]PendingSourceEntry{PendingSourceDownload: {Since: float64(now.Unix())}},
			DownloadPending: map[string]DownloadPendingEntry{
				hash: {Hash: hash, StartedAt: float64(now.Unix()), Episodes: []int{1}},
			},
		}
		return true
	})
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		m[hash] = TorrentTask{Hash: hash, SubscribeID: 501, Downloader: "qb"}
		return true
	})
	err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"subscribe_id":  int64(501),
			"download_hash": hash,
			"mode":          "move",
			"media_type":    MediaTypeTV,
			"tmdb_id":       5010,
			"success":       false,
		},
	})
	if err != nil {
		t.Fatalf("OnEvent failed: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if len(p.store.ReadSubscribes(ctx)["501"].DownloadPending) != 1 {
		t.Fatal("failed transfer.complete must not clear download_pending")
	}
	if _, exists := p.store.ReadTorrents(ctx)[hash]; !exists {
		t.Fatal("failed transfer.complete must not clean local torrent task")
	}
}

func TestAuditSkipDeletionWorksWithoutDownloadMonitor(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.DownloadMonitorEnabled = false
	p.cfg.SkipDeletion = true
	p.cfg.RecognitionGuardMode = "off"
	sub := &SubscribeRecord{ID: 601, Name: "跳过删除剧", Type: MediaTypeTV, TMDBID: 6010, Season: intPtr(1), StartEpisode: 1, TotalEpisode: 4, State: "R"}
	mock.subs[sub.ID] = sub
	const hash = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	saveDeleteFingerprint(ctx, p.store, TorrentTask{Hash: hash, SubscribeID: sub.ID, Title: "Bad", Enclosure: "https://pt.example/dl?id=12345"}, "timeout", now)
	task := TorrentTask{Hash: hash, SubscribeID: sub.ID, Downloader: "qb", Title: "Bad", Enclosure: "https://pt.example/dl?id=12345"}
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool { m[hash] = task; return true })
	// 删种必须经宿主 added_on 代际校验：下载器快照给出当前任务 added_on。
	const skipAddedOn = int64(1700000100)
	mock.downloaders["qb"] = []NormalizedTorrent{{Downloader: "qb", Hash: hash, AddOn: skipAddedOn}}
	if !p.postCheckNewDownload(ctx, p.cfg, sub, task) {
		t.Fatal("skip_deletion must intercept independently of download_monitor_enabled")
	}
	if len(mock.deletedTorrents) != 1 || !strings.HasSuffix(mock.deletedTorrents[0], ":"+hash) {
		t.Fatalf("expected torrent deleted via skip_deletion, got %v", mock.deletedTorrents)
	}
	if len(mock.deletedTorrentAddOns) != 1 || mock.deletedTorrentAddOns[0] != skipAddedOn {
		t.Fatalf("deleted torrent must carry snapshot added_on=%d, got %v", skipAddedOn, mock.deletedTorrentAddOns)
	}
	// 删除指纹在下载监控关闭时也应由删除事件写入
	const hash2 = "9999999999999999999999999999999999999999"
	p.handleTorrentDeleted(ctx, p.cfg, sub, hash2, "recognition_guard", "test", "qb", false, false)
	if _, ok := p.store.ReadDeletes(ctx)[hash2]; !ok {
		t.Fatal("delete fingerprint should be saved even when download monitor is disabled")
	}
}

func TestAuditConfigWarningsExposedToFrontend(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	resp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Method: "POST", Action: "/config",
		Body: []byte(`{"recognition_guard_mode":"bogus","recognition_guard_cache_maxsize":1}`),
	})
	if resp == nil || strings.Contains(string(resp.Body), `"success":false`) {
		t.Fatalf("config save failed: %s", string(resp.Body))
	}
	if !strings.Contains(string(resp.Body), "配置告警") {
		t.Fatalf("config save response should surface warnings: %s", string(resp.Body))
	}
	st := p.panelStateJSON(ctx)
	warnings, _ := st["config_warnings"].([]string)
	if len(warnings) < 2 {
		t.Fatalf("state should expose config warnings: %#v", st["config_warnings"])
	}
	// 前端保存提示必须展示后端返回的 message（包含告警），而不是固定“配置已保存”。
	html, err := readUIHTML()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "toast((r && r.message) || '配置已保存', false);") {
		t.Fatal("custom frontend save handler must display backend save message/warnings")
	}
	if !strings.Contains(html, "config_warnings") || !strings.Contains(html, "warn-panel") {
		t.Fatal("custom frontend should render config_warnings banner from state payload")
	}
	// 简单验证告警文本为合法 UTF-8（防止前端拼接乱码）
	if !utf8.ValidString(strings.Join(warnings, "；")) {
		t.Fatal("invalid utf8 warnings")
	}
}

func TestAuditCompleteEventMarkerDrivesSnapshotAndBestVersion(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.Enabled = true
	cfg.BestVersionType = "tv"

	oldSub := &SubscribeRecord{
		ID: 501, Name: "完结剧", Type: MediaTypeTV, TMDBID: 5010, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 12, State: "R", Username: "alice", Poster: "p.jpg",
	}
	p.mu.Lock()
	p.subsSeeded = true
	p.knownSubs = map[int64]subWatchSnapshot{oldSub.ID: {ID: oldSub.ID, State: "R", Sub: oldSub}}
	p.mu.Unlock()
	mock.mediaInfos[oldSub.ID] = &MediaInfo{Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "5010", TMDBID: 5010, Title: "完结剧", TMDBFound: true}

	// 历史为空时仅靠历史推断无法识别完结；宿主 subscribe.complete 事件标记必须驱动完结处理。
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["501"] = SubscribeTask{State: "R", Name: oldSub.Name}
		return true
	})
	p.handleSubscribeLifecycleEvent(ctx, "complete", map[string]any{
		"id": 501, "name": "完结剧", "type": "电视剧", "tmdbid": 5010, "season": 1,
		"username": "alice", "poster": "p.jpg", "total_episode": 12,
	})
	p.runWatchTick(ctx, cfg)

	snaps := p.store.ReadSnapshots(ctx)
	if len(snaps) != 1 || snaps[0].TotalAtCompletion != 12 {
		t.Fatalf("complete event should save completion snapshot, got %+v", snaps)
	}
	if _, ok := p.store.GetSubscribeTask(ctx, 501); ok {
		t.Fatal("old subscribe task should be cleared after completion")
	}
	if len(mock.subs) != 1 {
		t.Fatalf("expected best-version subscribe created, got %+v", mock.subs)
	}
	for _, s := range mock.subs {
		if !s.BestVersion || s.Username != "alice" || !isFullBestVersionSub(s) {
			t.Fatalf("best-version subscribe should preserve owner and full flag: %+v", s)
		}
	}
	if len(p.store.ReadSubscribeEventMarkers(ctx)) != 0 {
		t.Fatal("consumed event marker should be removed")
	}
}

func TestAuditDeletedEventMarkerPreventsFalseCompletion(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.Enabled = true
	cfg.BestVersionType = "tv"

	oldSub := &SubscribeRecord{
		ID: 502, Name: "被删剧", Type: MediaTypeTV, TMDBID: 5020, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 8, State: "R", Date: "2026-12-01 10:00:00",
	}
	p.mu.Lock()
	p.subsSeeded = true
	p.knownSubs = map[int64]subWatchSnapshot{oldSub.ID: {ID: oldSub.ID, State: "R", Sub: oldSub}}
	p.mu.Unlock()
	mock.mediaInfos[oldSub.ID] = &MediaInfo{Type: MediaTypeTV, TMDBID: 5020, Title: "被删剧", TMDBFound: true}
	// 旧的历史归档记录与媒体身份一致且时间更晚：若走历史推断会误判为完结。
	mock.subHistory = []*SubscribeRecord{{
		ID: 900, Name: "被删剧", Type: MediaTypeTV, TMDBID: 5020, Season: intPtr(1),
		Date: "2026-12-20 10:00:00",
	}}

	p.handleSubscribeLifecycleEvent(ctx, "deleted", map[string]any{"subscribe_id": 502})
	p.runWatchTick(ctx, cfg)

	if snaps := p.store.ReadSnapshots(ctx); len(snaps) != 0 {
		t.Fatalf("deleted subscription must not create completion snapshot, got %+v", snaps)
	}
	if len(mock.subs) != 0 {
		t.Fatalf("deleted subscription must not create best-version subscribe, got %+v", mock.subs)
	}
	if len(p.store.ReadSubscribeEventMarkers(ctx)) != 0 {
		t.Fatal("consumed deleted marker should be removed")
	}
}

func TestAuditCompleteEventMarkerSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.Enabled = true
	cfg.BestVersionType = "tv"

	// 插件收到 complete 事件后重启：knownSubs 为空、活跃列表也不含已归档订阅，仍应由持久化标记补做完结处理。
	p.handleSubscribeLifecycleEvent(ctx, "complete", map[string]any{
		"id": 503, "name": "重启完结剧", "type": "电视剧", "tmdbid": 5030, "season": 2,
		"username": "bob", "total_episode": 10,
	})
	mock.mediaInfos[503] = &MediaInfo{Type: MediaTypeTV, TMDBID: 5030, Title: "重启完结剧", TMDBFound: true}

	p.runWatchTick(ctx, cfg)

	if snaps := p.store.ReadSnapshots(ctx); len(snaps) != 1 || snaps[0].TotalAtCompletion != 10 {
		t.Fatalf("persisted complete marker should be consumed after restart, got %+v", snaps)
	}
	if len(mock.subs) != 1 {
		t.Fatalf("expected best-version subscribe created from marker payload, got %+v", mock.subs)
	}
	for _, s := range mock.subs {
		if s.TMDBID != 5030 || s.Username != "bob" || s.Season == nil || *s.Season != 2 {
			t.Fatalf("best-version subscribe should come from complete event payload: %+v", s)
		}
	}
}

func TestAuditDeletedEventMarkerDoesNotOverrideComplete(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	p.recordSubscribeEventMarker(ctx, SubscribeEventMarker{ID: 504, Event: "complete", Sub: &SubscribeRecord{ID: 504, Name: "无下载完结", Type: MediaTypeTV, TMDBID: 5040}, At: now.Unix()})
	// 插件自身归档后删除会收到宿主 subscribe.deleted，不得把已确认完结覆盖为普通删除。
	p.handleSubscribeLifecycleEvent(ctx, "deleted", map[string]any{"subscribe_id": 504})
	markers := p.store.ReadSubscribeEventMarkers(ctx)
	if m, ok := markers["504"]; !ok || m.Event != "complete" {
		t.Fatalf("complete marker must win over trailing deleted event, got %+v", markers)
	}
}
