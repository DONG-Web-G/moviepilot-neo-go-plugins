package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// ==================== 0.8.1 识别审计脱敏 / 候选摘要 / 通知明细预算 ====================

func TestRedactAuditTextPathBoundary(t *testing.T) {
	// 类型标签里的斜杠文本不应被当作本地路径脱敏（上游 #500）
	slashText := "类型:剧情/爱情/历史"
	if got := RedactAuditText(slashText); got != slashText {
		t.Fatalf("slash separated type text must not be redacted, got %q", got)
	}
	// 边界起始的绝对路径仍需脱敏
	withPath := "检查目录 /media/download/movies/4K/abc.mkv 失败"
	got := RedactAuditText(withPath)
	if strings.Contains(got, "/media/download") || !strings.Contains(got, "[redacted-path]") {
		t.Fatalf("absolute path must be redacted, got %q", got)
	}
	// URL 仍优先脱敏
	u := "https://pt.site/download.php?id=1&passkey=secret"
	if red := RedactAuditText(u); strings.Contains(red, "pt.site") || !strings.Contains(red, "[redacted-url]") {
		t.Fatalf("url must be redacted, got %q", red)
	}
	// 相对斜杠与普通文本保持不变
	title := "Show.S01E01.1080p 国漫/日漫"
	if got := RedactAuditText(title); got != title {
		t.Fatalf("plain title must be kept intact, got %q", got)
	}
}

func TestSanitizeCandidateSummaryBudget(t *testing.T) {
	longTitle := strings.Repeat("标", 400)
	cand := RecognitionCandidate{
		SiteName:    "站点A",
		Title:       longTitle,
		Description: "副标题/信息 " + strings.Repeat("副", 200),
		Enclosure:   "https://pt.site/download?id=1",
		PageURL:     "https://pt.site/details?id=1",
	}
	out := sanitizeCandidateSummary(cand, 260, true)
	if n := utf8.RuneCountInString(out); n > 260 {
		t.Fatalf("summary must fit budget 260, got %d", n)
	}
	prefix := "站点A #" + candidateFingerprint(cand) + " "
	if !strings.HasPrefix(out, prefix) {
		t.Fatalf("summary must start with site + fingerprint, got %q", out)
	}
	// 标题被截断时以 ... 结尾，且先保留完整标题再考虑副标题
	if !strings.HasSuffix(out, "...") {
		t.Fatalf("long title truncated summary should end with ellipsis, got %q", out)
	}
	if strings.Contains(out, "副") {
		t.Fatalf("no budget left for description when title fills summary, got %q", out)
	}
	// 不包含副标题时同样不超过预算
	noDesc := sanitizeCandidateSummary(cand, 260, false)
	if strings.Contains(noDesc, "副") || utf8.RuneCountInString(noDesc) > 260 {
		t.Fatalf("include_description=false should drop description, got %q", noDesc)
	}
	// 短标题+副标题都能保留
	short := RecognitionCandidate{SiteName: "站点A", Title: "剧名 S01E01 4K", Description: "国漫 高码率", Enclosure: "x"}
	s := sanitizeCandidateSummary(short, 260, true)
	if !strings.Contains(s, "剧名 S01E01 4K") || !strings.Contains(s, "国漫 高码率") {
		t.Fatalf("short title & description should both be preserved, got %q", s)
	}
	// 仅有副标题时候选前缀后保留副标题
	onlyDesc := sanitizeCandidateSummary(RecognitionCandidate{SiteName: "站点A", Description: "只有副标题"}, 260, true)
	if !strings.Contains(onlyDesc, "只有副标题") {
		t.Fatalf("description only candidate should show description, got %q", onlyDesc)
	}
}

func TestRecognitionNotificationDetailBudget(t *testing.T) {
	items := make([]recognitionNotifyItem, 0, 12)
	for i := 0; i < 12; i++ {
		cand := RecognitionCandidate{
			SiteName:  "站点",
			Title:     strings.Repeat("长标题", 120),
			Enclosure: "https://pt.site/download?id=1",
		}
		dec := RecognitionDecision{Code: "missing_year", Reason: "候选缺少年份 https://pt.site/x?token=1"}
		items = append(items, recognitionNotifyItem{Cand: cand, Dec: dec})
	}
	lines := formatRecognitionNotificationDetailLines(items)
	if len(lines) < 2 || len(lines) > notificationMaxCandidates+1 {
		t.Fatalf("unexpected detail line count %d", len(lines))
	}
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "…另有 ") || !strings.HasSuffix(last, " 条候选未展示") {
		t.Fatalf("expected omission footer, got %q", last)
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "pt.site") {
		t.Fatalf("reason URL must be redacted in detail lines")
	}
	for _, line := range lines[:len(lines)-1] {
		if !strings.HasPrefix(line, "- missing_year：") {
			t.Fatalf("detail line missing decision prefix: %q", line)
		}
		if utf8.RuneCountInString(line) > notificationCandidateMaxLength+60 {
			t.Fatalf("detail line exceeds expected length: %d", utf8.RuneCountInString(line))
		}
	}
	if utf8.RuneCountInString(joined) > notificationDetailBudget+120 {
		t.Fatalf("notification detail exceeds budget: %d", utf8.RuneCountInString(joined))
	}
	// 少量候选时直接展示，不带省略脚标
	few := formatRecognitionNotificationDetailLines(items[:2])
	if len(few) != 2 {
		t.Fatalf("expected 2 detail lines without footer, got %d", len(few))
	}
}

func TestMaxDiagnosticTextLengthAligned(t *testing.T) {
	if maxDiagnosticTextLength != 3000 {
		t.Fatalf("expected upstream diagnostic budget 3000, got %d", maxDiagnosticTextLength)
	}
}

// ==================== 0.8.2 完成快照迁移 / 身份校验 / 清理边界 ====================

func TestSnapshotIdentityMigrationAndDedupe(t *testing.T) {
	ctx := context.Background()
	store := NewTaskStore(NewMemoryKV())
	s1 := 1
	seed := []CompletionSnapshot{
		// 旧 V2 快照：仅含 tmdbid（存在订阅配置）
		{LegacyTMDBID: float64(1001), Season: &s1, TotalAtCompletion: 12, CompletedAt: 100,
			SubscribeConfig: map[string]any{"name": "旧剧", "tmdbid": float64(1001)}},
		// 同键但更新的一条旧快照，迁移后应保留较新记录
		{LegacyTMDBID: 1001.0, Season: &s1, TotalAtCompletion: 12, CompletedAt: 200},
		// 已有顶层身份，但 subscribe_config 仍是 V2 格式（含 tmdbid 缺身份）
		{MediaSource: "themoviedb", MediaID: "2002", Season: &s1, TotalAtCompletion: 6, CompletedAt: 150,
			SubscribeConfig: map[string]any{"name": "", "tmdbid": float64(2002), "best_version": true}},
		// 无身份且无 tmdbid 的损坏条目，应原样保留
		{Season: &s1, CompletedAt: 0, SubscribeConfig: map[string]any{"name": "损坏"}},
	}
	_ = store.UpdateSnapshots(ctx, func([]CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return seed, true
	})

	migrated := migrateSnapshotIdentitiesInStore(ctx, store)
	if migrated != 3 {
		t.Fatalf("expected 3 migrated records, got %d", migrated)
	}
	list := store.ReadSnapshots(ctx)
	if len(list) != 3 {
		t.Fatalf("expected dedupe to keep 3 records, got %d", len(list))
	}
	// 重复键保留 completed_at 较新的一条
	var legacy *CompletionSnapshot
	for i := range list {
		if list[i].MediaSource == "themoviedb" && list[i].MediaID == "1001" {
			legacy = &list[i]
		}
	}
	if legacy == nil || legacy.CompletedAt != 200 {
		t.Fatalf("expected newer snapshot (completed_at=200) kept after migration, got %+v", legacy)
	}
	if legacy.LegacyTMDBID != nil {
		t.Fatalf("migrated record must clear legacy tmdbid field")
	}
	if tid, ok := snapshotTMDBID(*legacy); !ok || tid != 1001 {
		t.Fatalf("expected TMDB id 1001 after migration, got %d %v", tid, ok)
	}
	var configMigrated *CompletionSnapshot
	for i := range list {
		if list[i].MediaID == "2002" {
			configMigrated = &list[i]
		}
	}
	if configMigrated == nil || configMigrated.SubscribeConfig == nil {
		t.Fatalf("expected 2002 snapshot present")
	}
	if anyToString(configMigrated.SubscribeConfig["media_source"]) != "themoviedb" ||
		anyToString(configMigrated.SubscribeConfig["media_id"]) != "2002" {
		t.Fatalf("subscribe_config identity not migrated: %+v", configMigrated.SubscribeConfig)
	}
	if _, exists := configMigrated.SubscribeConfig["tmdbid"]; exists {
		t.Fatalf("migrated subscribe_config must drop tmdbid")
	}
	// 幂等：再次调用不再写盘/计数
	if again := migrateSnapshotIdentitiesInStore(ctx, store); again != 0 {
		t.Fatalf("second migration should be a no-op, got %d", again)
	}
	// 损坏条目仍在且键含 __corrupted__
	corruptKeySeen := false
	for _, snap := range list {
		if !strings.Contains(snapshotKey(snap), "__corrupted__") {
			continue
		}
		corruptKeySeen = true
		// 名称配置优先；名称缺失时才回退到身份/未知媒体标签
		if formatSnapshotLabel(snap) != "损坏 S1" {
			t.Fatalf("corrupted snapshot label fallback mismatch, got %q", formatSnapshotLabel(snap))
		}
	}
	if !corruptKeySeen {
		t.Fatalf("corrupted snapshot must keep distinct corrupted key")
	}
}

func TestCleanupExpiredSnapshotsMigratesAndKeepsInvalid(t *testing.T) {
	ctx := context.Background()
	store := NewTaskStore(NewMemoryKV())
	s1 := 1
	_ = store.UpdateSnapshots(ctx, func([]CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return []CompletionSnapshot{
			{LegacyTMDBID: float64(3003), Season: &s1, CompletedAt: 1}, // 过期旧格式
			{Season: &s1, CompletedAt: 0},
		}, true
	})
	now := time.Unix(1000000, 0)
	removed := cleanupExpiredSnapshots(ctx, store, 1, now)
	if removed != 1 {
		t.Fatalf("expected only one expired snapshot removed, got %d", removed)
	}
	list := store.ReadSnapshots(ctx)
	if len(list) != 1 || list[0].CompletedAt != 0 {
		t.Fatalf("zero-timestamp snapshot must be kept untouched, got %+v", list)
	}
	if formatSnapshotLabel(list[0]) != "未知媒体 S1" {
		t.Fatalf("expected unknown media fallback label, got %q", formatSnapshotLabel(list[0]))
	}
}

func TestSnapshotLabelAndPositiveIntParsing(t *testing.T) {
	s1 := 1
	legacy := CompletionSnapshot{LegacyTMDBID: float64(4321), Season: &s1}
	if got := formatSnapshotLabel(legacy); got != "TMDB 4321 S1" {
		t.Fatalf("legacy label mismatch: %q", got)
	}
	named := CompletionSnapshot{MediaSource: "themoviedb", MediaID: "4321", Season: &s1,
		SubscribeConfig: map[string]any{"name": "剧名"}}
	if got := formatSnapshotLabel(named); got != "剧名 S1" {
		t.Fatalf("named label mismatch: %q", got)
	}
	anon := CompletionSnapshot{MediaSource: "themoviedb", MediaID: "4321", Season: &s1}
	if got := formatSnapshotLabel(anon); got != "themoviedb:4321 S1" {
		t.Fatalf("anonymous label mismatch: %q", got)
	}
	if got := formatSnapshotLabel(CompletionSnapshot{Season: &s1}); got != "未知媒体 S1" {
		t.Fatalf("unknown media label mismatch: %q", got)
	}

	if _, ok := parsePositiveIntValue(true); ok {
		t.Fatal("bool must not parse as positive int")
	}
	if _, ok := parsePositiveIntValue(12.5); ok {
		t.Fatal("non-integral float must not parse as positive int")
	}
	if _, ok := parsePositiveIntValue(float64(0)); ok {
		t.Fatal("zero must not parse as positive int")
	}
	if n, ok := parsePositiveIntValue(float64(123)); !ok || n != 123 {
		t.Fatalf("integral json float should parse, got %d %v", n, ok)
	}
	if n, ok := parsePositiveIntValue(" 77 "); !ok || n != 77 {
		t.Fatalf("numeric string should parse, got %d %v", n, ok)
	}
	if _, ok := parsePositiveIntValue("abc"); ok {
		t.Fatal("non numeric text must not parse")
	}
}

// ==================== 0.8.2 洗版保存路径 ====================

func TestMatchDownloadDirectorySavePath(t *testing.T) {
	disabled := false
	dirs := []DownloadDirectory{
		{Name: "电影", Storage: "local", DownloadPath: "/media/download/movies", SavePath: "/media/download/movies"},
		{Name: "剧集", Storage: "local", DownloadPath: "/media/download/tv", SavePath: "/media/download/tv"},
		{Name: "云端电影", Storage: "u115", DownloadPath: "/cloud/download/movies", SavePath: "/cloud/download/movies"},
		{Name: "停用目录", Storage: "local", DownloadPath: "/media/download/off", Enabled: &disabled},
	}
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"电影", "/media/download/movies", true},
		{"剧集", "/media/download/tv", true},
		{"电影/4K", "", false},
		{"/media/download/movies/4K", "/media/download/movies/4K", true},
		{"/media/download/movies2/4K", "", false}, // 目录边界不匹配
		{"/etc/passwd", "", false},
		{"movies/4K", "", false},
		{"u115:/cloud/download/movies/4K", "u115:/cloud/download/movies/4K", true},
		{"/cloud/download/movies/4K", "", false}, // 非本地目录不能用无前缀本地路径命中
		{"云端电影", "u115:/cloud/download/movies", true},
		{"停用目录", "", false},
		{"不存在", "", false},
	}
	for _, tc := range cases {
		got, ok := matchDownloadDirectorySavePath(dirs, tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("match(%q) = (%q,%v), want (%q,%v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestResolveBestVersionSavePathFallbacks(t *testing.T) {
	p, mock := newTestPlugin(time.Now())
	ctx := context.Background()
	mock.downloadDirs = []DownloadDirectory{
		{Name: "电影", Storage: "local", DownloadPath: "/media/download/movies", SavePath: "/media/download/movies"},
	}
	if got := p.resolveBestVersionSavePath(ctx, "  ", "电影洗版"); got != "" {
		t.Fatalf("blank path must resolve to empty, got %q", got)
	}
	if got := p.resolveBestVersionSavePath(ctx, " 电影 ", "电影洗版"); got != "/media/download/movies" {
		t.Fatalf("alias should resolve to root path, got %q", got)
	}
	if got := p.resolveBestVersionSavePath(ctx, "/etc/passwd", "电影洗版"); got != "" {
		t.Fatalf("invalid path must fall back to empty, got %q", got)
	}
	mock.downloadDirsErr = errors.New("host api down")
	if got := p.resolveBestVersionSavePath(ctx, "/media/download/movies", "电影洗版"); got != "" {
		t.Fatalf("directory query failure must fall back to empty, got %q", got)
	}
}

func TestBestVersionOrchestratorSavePathOverride(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	ctx := context.Background()
	dirs := []DownloadDirectory{
		{Name: "电影", Storage: "local", DownloadPath: "/media/download/movies", SavePath: "/media/download/movies"},
		{Name: "剧集", Storage: "local", DownloadPath: "/media/download/tv", SavePath: "/media/download/tv"},
	}

	// 电影：配置了有效保存路径 -> 覆盖原订阅保存路径
	p, mock := newTestPlugin(now)
	mock.downloadDirs = dirs
	p.cfg.BestVersionType = "all"
	p.cfg.BestVersionMovieSavePath = "电影"
	sub := &SubscribeRecord{ID: 1, Name: "电影A", Type: MediaTypeMovie, TMDBID: 100, State: "N", CurrentPriority: 10, SavePath: "/old/movies", Year: "2026"}
	mock.subs[sub.ID] = sub
	mock.mediaInfos[sub.ID] = &MediaInfo{Type: MediaTypeMovie, TMDBID: 100, Title: "电影A", TMDBFound: true}
	p.startBestVersionOnComplete(ctx, p.cfg, sub, mock.mediaInfos[sub.ID])
	createdID := int64(0)
	for id := range mock.subs {
		if id != sub.ID {
			createdID = id
		}
	}
	if createdID == 0 {
		t.Fatal("expected best-version subscription created")
	}
	if created := mock.subs[createdID]; created.SavePath != "/media/download/movies" {
		t.Fatalf("movie best-version save_path should use override, got %q", created.SavePath)
	}

	// 电影：配置路径非法 -> 降级沿用原订阅保存路径
	p2, mock2 := newTestPlugin(now)
	mock2.downloadDirs = dirs
	p2.cfg.BestVersionType = "all"
	p2.cfg.BestVersionMovieSavePath = "/outside/path"
	sub2 := &SubscribeRecord{ID: 2, Name: "电影B", Type: MediaTypeMovie, TMDBID: 101, State: "N", CurrentPriority: 10, SavePath: "/old/moviesB"}
	mock2.subs[sub2.ID] = sub2
	mock2.mediaInfos[sub2.ID] = &MediaInfo{Type: MediaTypeMovie, TMDBID: 101, Title: "电影B", TMDBFound: true}
	p2.startBestVersionOnComplete(ctx, p2.cfg, sub2, mock2.mediaInfos[sub2.ID])
	createdID2 := int64(0)
	for id := range mock2.subs {
		if id != sub2.ID {
			createdID2 = id
		}
	}
	if created := mock2.subs[createdID2]; created == nil || created.SavePath != "/old/moviesB" {
		t.Fatalf("invalid override should fall back to original save_path, got %+v", created)
	}

	// 剧集：使用全集洗版保存路径
	p3, mock3 := newTestPlugin(now)
	mock3.downloadDirs = dirs
	p3.cfg.BestVersionType = "all"
	p3.cfg.BestVersionTVSavePath = "/media/download/tv/4K"
	season := 1
	sub3 := &SubscribeRecord{ID: 3, Name: "剧集A", Type: MediaTypeTV, TMDBID: 102, State: "N", Season: &season, SavePath: "/old/tv"}
	mock3.subs[sub3.ID] = sub3
	mock3.mediaInfos[sub3.ID] = &MediaInfo{Type: MediaTypeTV, TMDBID: 102, Title: "剧集A", TMDBFound: true}
	p3.startBestVersionOnComplete(ctx, p3.cfg, sub3, mock3.mediaInfos[sub3.ID])
	createdID3 := int64(0)
	for id := range mock3.subs {
		if id != sub3.ID {
			createdID3 = id
		}
	}
	if created := mock3.subs[createdID3]; created == nil || created.SavePath != "/media/download/tv/4K" {
		t.Fatalf("tv best-version save_path should use override, got %+v", created)
	}
}

func TestBestVersionConverterPatchesSavePath(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	ctx := context.Background()
	p, mock := newTestPlugin(now)
	mock.downloadDirs = []DownloadDirectory{
		{Name: "剧集", Storage: "local", DownloadPath: "/media/download/tv", SavePath: "/media/download/tv"},
	}
	season := 1
	sub := &SubscribeRecord{
		ID: 7, Name: "分集洗版剧", Type: MediaTypeTV, TMDBID: 300, Season: &season,
		State: "N", BestVersion: true, BestVersionFull: false,
		StartEpisode: 1, TotalEpisode: 3, SavePath: "/old/tv",
	}
	mock.subs[sub.ID] = sub
	mock.mediaExists[sub.ID] = []int{1, 2, 3}
	mock.mediaInfos[sub.ID] = &MediaInfo{Type: MediaTypeTV, TMDBID: 300, Title: "分集洗版剧", TMDBFound: true}
	p.cfg.BestVersionEpisodeToFull = true
	p.cfg.BestVersionTVSavePath = "/media/download/tv/4K"
	ok := p.convertEpisodeBestVersionToFullIfReady(ctx, p.cfg, sub, "test")
	if !ok {
		t.Fatal("expected episode best-version converted to full")
	}
	got, _ := mock.GetSubscribe(ctx, sub.ID)
	if got == nil || !got.BestVersionFull || got.SavePath != "/media/download/tv/4K" {
		t.Fatalf("expected full best-version with override save_path, got %+v", got)
	}
}

// ==================== 0.8.1 下载监控跨下载器复核 ====================

func seedMonitorTask(t *testing.T, p *Plugin, subID int64, hash string) {
	t.Helper()
	_ = p.store.UpdateTorrents(context.Background(), func(m map[string]TorrentTask) bool {
		task := m[hash]
		task.Hash = hash
		task.SubscribeID = subID
		task.Downloader = "dlA"
		task.Title = "Show.S01E01.1080p"
		task.Time = float64(p.now().Unix())
		m[hash] = task
		return true
	})
}

func monitorPlugin(t *testing.T) (*Plugin, *mockHostAPI, *SubscribeRecord, string) {
	t.Helper()
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.DownloadMonitorEnabled = true
	p.cfg.ManualDeleteListen = true
	p.cfg.DownloadTimeoutMinutes = 120
	sub := &SubscribeRecord{ID: 50, Name: "监控剧", Type: MediaTypeTV, TMDBID: 500, Season: intPtr(1), TotalEpisode: 12, State: "R"}
	mock.subs[sub.ID] = sub
	hash := "cccccccccccccccccccccccccccccccccccccccc"
	seedMonitorTask(t, p, sub.ID, hash)
	return p, mock, sub, hash
}

func TestMonitorCrossDownloaderTransferIncompleteUpdatesDownloader(t *testing.T) {
	ctx := context.Background()
	p, mock, _, hash := monitorPlugin(t)
	mock.downloaders["dlA"] = []NormalizedTorrent{}
	mock.downloaders["dlB"] = []NormalizedTorrent{{Downloader: "dlB", Hash: hash, Title: "Show.S01E01.1080p"}}
	// 即使上一轮已累计 1 次缺失，也要重置
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		task := m[hash]
		task.MissingCount = 1
		m[hash] = task
		return true
	})
	_, deleted, cleaned := p.runDownloadTimeoutCheck(ctx, p.cfg)
	if deleted != 0 || cleaned != 0 {
		t.Fatalf("transferred torrent must not be treated as manual delete, deleted=%d cleaned=%d", deleted, cleaned)
	}
	task, ok := p.store.ReadTorrents(ctx)[hash]
	if !ok {
		t.Fatal("transferred incomplete torrent should stay monitored")
	}
	if task.Downloader != "dlB" || task.MissingCount != 0 {
		t.Fatalf("expected downloader updated to dlB and missing reset, got %+v", task)
	}
}

func TestMonitorCrossDownloaderTransferCompletedRemovesTask(t *testing.T) {
	ctx := context.Background()
	p, mock, _, hash := monitorPlugin(t)
	mock.downloaders["dlA"] = []NormalizedTorrent{}
	mock.downloaders["dlB"] = []NormalizedTorrent{{Downloader: "dlB", Hash: hash, Title: "Show.S01E01.1080p", Completed: true}}
	_, deleted, cleaned := p.runDownloadTimeoutCheck(ctx, p.cfg)
	if deleted != 0 {
		t.Fatalf("completed transfer must not trigger manual delete, got deleted=%d", deleted)
	}
	if cleaned != 1 {
		t.Fatalf("expected local task removed once for completed transfer, got cleaned=%d", cleaned)
	}
	if _, ok := p.store.ReadTorrents(ctx)[hash]; ok {
		t.Fatal("completed transferred torrent should be removed from local tasks")
	}
}

func TestMonitorCrossDownloaderUnknownSkipsMissing(t *testing.T) {
	ctx := context.Background()
	p, mock, _, hash := monitorPlugin(t)
	mock.downloaders["dlA"] = []NormalizedTorrent{}
	mock.downloaderErrs["dlB"] = errors.New("downloader offline")
	for i := 0; i < 3; i++ {
		_, deleted, _ := p.runDownloadTimeoutCheck(ctx, p.cfg)
		if deleted != 0 {
			t.Fatalf("unknown other downloader state must skip missing handling, deleted=%d", deleted)
		}
	}
	task := p.store.ReadTorrents(ctx)[hash]
	if task.MissingCount != 0 {
		t.Fatalf("missing count must stay zero while other downloader unreachable, got %d", task.MissingCount)
	}
}

func TestMonitorNoOtherDownloaderKeepsManualDelete(t *testing.T) {
	ctx := context.Background()
	p, mock, _, hash := monitorPlugin(t)
	mock.downloaders["dlA"] = []NormalizedTorrent{}
	// dlB 可达但同样没有该种子 -> 确认缺失，按原逻辑两次后判手动删除
	mock.downloaders["dlB"] = []NormalizedTorrent{}
	_, del1, _ := p.runDownloadTimeoutCheck(ctx, p.cfg)
	if del1 != 0 {
		t.Fatalf("first absent poll must debounce, got deleted=%d", del1)
	}
	_, del2, _ := p.runDownloadTimeoutCheck(ctx, p.cfg)
	if del2 != 1 {
		t.Fatalf("second consecutive absent poll across reachable downloaders must trigger manual delete, got deleted=%d", del2)
	}
	_ = hash
}

// ==================== 配置字段 ====================

func TestConfigBestVersionSavePathTrim(t *testing.T) {
	cfg, _ := ParseConfig(DefaultConfig(), map[string]any{
		"best_version_movie_save_path": "  /media/download/movies  ",
		"best_version_tv_save_path":    "\t/media/download/tv\n",
	})
	if cfg.BestVersionMovieSavePath != "/media/download/movies" {
		t.Fatalf("movie save path should be trimmed, got %q", cfg.BestVersionMovieSavePath)
	}
	if cfg.BestVersionTVSavePath != "/media/download/tv" {
		t.Fatalf("tv save path should be trimmed, got %q", cfg.BestVersionTVSavePath)
	}
	m := cfg.ToMap()
	if m["best_version_movie_save_path"] != "/media/download/movies" || m["best_version_tv_save_path"] != "/media/download/tv" {
		t.Fatalf("ToMap missing new save path keys: %+v", m)
	}
	def := DefaultConfig()
	if def.BestVersionMovieSavePath != "" || def.BestVersionTVSavePath != "" {
		t.Fatalf("default save paths must be empty")
	}
}
