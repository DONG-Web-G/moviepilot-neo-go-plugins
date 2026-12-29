package main

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestIsCompletedPriorityAndFallback(t *testing.T) {
	cases := []struct {
		name string
		task map[string]any
		want bool
	}{
		{"completed false wins over progress", map[string]any{"completed": false, "progress": 100.0, "state": "seeding"}, false},
		{"completed true", map[string]any{"completed": true}, true},
		{"legacy progress+amount_zero", map[string]any{"progress": 100.0, "amount_left": 0}, true},
		{"legacy progress with amount left", map[string]any{"progress": 100.0, "amount_left": 10}, false},
		{"legacy seeding state", map[string]any{"state": "seeding", "progress": 42.0}, true},
		{"legacy downloading", map[string]any{"state": "downloading", "progress": 99.0}, false},
		{"no fields", map[string]any{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCompleted(tc.task); got != tc.want {
				t.Fatalf("isCompleted(%v)=%v want %v", tc.task, got, tc.want)
			}
		})
	}
}

func TestSeedingSecondsExplicitAndFallbacks(t *testing.T) {
	if got, ok := seedingSeconds(map[string]any{"seeding_time": 7200.0}); !ok || got != 7200 {
		t.Fatalf("seeding_time got=%v ok=%v", got, ok)
	}
	if got, ok := seedingSeconds(map[string]any{"seed_hours": 3.0}); !ok || got != 10800 {
		t.Fatalf("seed_hours got=%v ok=%v", got, ok)
	}
	if got, ok := seedingSeconds(map[string]any{"seeding_time": 0.0}); !ok || got != 0 {
		t.Fatalf("explicit zero should be kept, got=%v ok=%v", got, ok)
	}
	if _, ok := seedingSeconds(map[string]any{}); ok {
		t.Fatal("missing seeding time should not be explicit")
	}
	// completed_on fallback
	if got := resolvedSeedSeconds(map[string]any{"completion_on": 1000.0}, 0, 4600); got != 3600 {
		t.Fatalf("completion_on fallback got=%v", got)
	}
	// first seen fallback when completion_on absent
	if got := resolvedSeedSeconds(map[string]any{}, 1000, 2800); got != 1800 {
		t.Fatalf("first_seen fallback got=%v", got)
	}
	// negative/old completion timestamps clamp to zero
	if got := resolvedSeedSeconds(map[string]any{"completion_on": 5000.0}, 0, 4000); got != 0 {
		t.Fatalf("future completion should clamp, got=%v", got)
	}
}

func TestPlanMovePreservesRelativeAndRejectsDangerousPaths(t *testing.T) {
	dest, reason := planMove("/seed/tv/Show/S01E01.mkv", "/seed", "/upload", "/seed/tv/Show")
	if reason != "" || dest != "/upload/tv/Show/S01E01.mkv" {
		t.Fatalf("dest=%q reason=%q", dest, reason)
	}
	cases := []struct {
		name, src, seed, upload, save string
	}{
		{"seed root itself", "/seed", "/seed", "/upload", "/seed/tv"},
		{"save path itself", "/seed/tv/Show", "/seed", "/upload", "/seed/tv/Show"},
		{"outside seed", "/other/Show/file", "/seed", "/upload", "/other/Show"},
		{"outside save", "/seed/other/file", "/seed", "/upload", "/seed/tv/Show"},
		{"source under upload", "/upload/tv/file", "/seed", "/upload", "/upload/tv"},
		{"destination inside source", "/seed/Show", "/seed", "/seed/Show/upload", "/seed"},
		{"traversal segment", "/seed/../etc/passwd", "/seed", "/upload", "/seed"},
		{"relative path", "seed/Show", "/seed", "/upload", "/seed"},
		{"filesystem root", "/", "/", "/upload", ""},
		{"empty source", "", "/seed", "/upload", "/seed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, reason := planMove(tc.src, tc.seed, tc.upload, tc.save); reason == "" {
				t.Fatalf("expected rejection for %+v", tc)
			}
		})
	}
}

func TestTaskSourcePath(t *testing.T) {
	if got := taskSourcePath(map[string]any{"save_path": "/seed/tv", "content_path": "/seed/tv/Show", "name": "Show"}); got != "/seed/tv/Show" {
		t.Fatalf("content_path preferred, got=%q", got)
	}
	if got := taskSourcePath(map[string]any{"save_path": "/seed/tv", "name": "Movie.mkv"}); got != "/seed/tv/Movie.mkv" {
		t.Fatalf("fallback got=%q", got)
	}
	if got := taskSourcePath(map[string]any{"save_path": "/seed/tv", "name": "../escape"}); got != "" {
		t.Fatalf("unsafe name must not fallback, got=%q", got)
	}
}

func TestMediaTypesAndPairSelection(t *testing.T) {
	ps, err := parseDirPairs(`
# 注释
电影 | movie | /seed/common => /upload/common-movie
剧集 | tv | /seed/common => /upload/common-tv
纪录片 | /seed/common => /upload/common-any
` + "种子 | tv | /seed/seed => /upload/seed")
	if err != nil {
		t.Fatalf("parse pairs: %v", err)
	}
	// 同一保种目录下已知类型优先于未限制行，且不受配置顺序影响。
	if p := matchPair(ps, "/seed/common/Movie", "movie"); p == nil || p.Name != "电影" {
		t.Fatalf("movie pair=%+v", p)
	}
	if p := matchPair(ps, "/seed/common/Show", "tv"); p == nil || p.Name != "剧集" {
		t.Fatalf("tv pair=%+v", p)
	}
	// 任务类型未知时上游按最长前缀选行（同长度保持配置顺序），随后保守放行媒体类型。
	if p := matchPair(ps, "/seed/common/Unknown", ""); p == nil || p.Name != "电影" {
		t.Fatalf("unknown media pair=%+v", p)
	}
	// 最长前缀优先。
	if p := matchPair(ps, "/seed/seed/TV/Show", "tv"); p == nil || p.Name != "种子" {
		t.Fatalf("longest pair=%+v", p)
	}
	if !mediaTypeAllowed("", "movie") || mediaTypeAllowed("tv", "movie") || !mediaTypeAllowed("movie", "movie") {
		t.Fatal("mediaTypeAllowed mismatch")
	}
	if got := inferMediaTypeFromSavePath("/seed/common/anything", ps[:3]); got != "" {
		t.Fatalf("mixed media rows must not infer, got=%q", got)
	}
	onlyTV, _ := parseDirPairs("剧集 | tv | /seed/only => /upload/only")
	if got := inferMediaTypeFromSavePath("/seed/only/Show", onlyTV); got != "tv" {
		t.Fatalf("infer got=%q", got)
	}
	if got := normalizeMediaType("动漫"); got != "tv" {
		t.Fatalf("anime normalize got=%q", got)
	}
}

func TestDirPairValidationAndLegacyFormats(t *testing.T) {
	ps, err := parseDirPairs("电影 |  /seed/movies => /upload/movies\n/seed/old -> /upload/old\n/seed/eq = /upload/eq")
	if err != nil || len(ps) != 3 || ps[1].Name != "" || ps[2].UploadRoot != "/upload/eq" {
		t.Fatalf("pairs=%+v err=%v", ps, err)
	}
	bad := []string{
		"movie | /seed => /seed",
		"movie | /seed => /upload\nmovie | /seed => /upload2",
		"/ => /upload",
		"/seed => /",
		"movie | /seed/../x => /upload",
		"movie | relative => /upload",
		"movie | /seed",
	}
	for _, raw := range bad {
		if _, err := parseDirPairs(raw); err == nil {
			t.Fatalf("expected invalid dir_pairs: %q", raw)
		}
	}
}

func TestConfigNormalizationAndScopeValidation(t *testing.T) {
	c, err := parseConfigMap(map[string]any{
		"enabled": "true", "dry_run": "false", "downloaders": "qb-a, qb-b",
		"dir_pairs": "剧集 | tv | /seed => /upload", "min_seed_hours": "48",
		"cleanup_history_enabled": true, "cleanup_delete_scope": "HISTORY_MEDIA",
		"delete_task_after_move": true, "run_once": true, "required_tags": "keep，pt\n4k",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !c.Enabled || c.DryRun || len(c.Downloaders) != 2 || c.MinSeedHours != 48 || c.CleanupDeleteScope != "history_media" || !c.DeleteTaskAfterMove || !c.RunOnce {
		t.Fatalf("unexpected config: %+v", c)
	}
	if got := splitTagValues(c.RequiredTags); len(got) != 3 || got[1] != "pt" {
		t.Fatalf("tags=%v", got)
	}
	if _, err := parseConfigMap(map[string]any{"cleanup_delete_scope": "delete_everything"}); err == nil {
		t.Fatal("invalid cleanup scope accepted")
	}
	if _, err := parseConfigMap(map[string]any{"min_seed_hours": 0}); err == nil {
		t.Fatal("min_seed_hours=0 accepted")
	}
	if _, err := parseConfigMap(map[string]any{"check_interval_minutes": 4}); err == nil {
		t.Fatal("check_interval_minutes=4 accepted")
	}
	if !defaultConfig().DryRun || defaultConfig().CleanupDeleteScope != "history_media" {
		t.Fatal("unsafe defaults")
	}
}

func TestGCTaskStatesKeepsUnreadableAndPendingMoved(t *testing.T) {
	states := map[string]TaskState{
		"qb|waiting": {Key: "qb|waiting", Downloader: "qb", Stage: "waiting"},
		"qb|failed":  {Key: "qb|failed", Downloader: "qb", Stage: "failed"},
		"qb|moved":   {Key: "qb|moved", Downloader: "qb", Stage: "moved", Cleanup: ""},
		"qb|done":    {Key: "qb|done", Downloader: "qb", Stage: "moved", Cleanup: "done", UpdatedAt: "2026-01-01 00:00:00"},
		"tr|waiting": {Key: "tr|waiting", Downloader: "tr", Stage: "waiting"},
	}
	// qb 成功读取但任务全部消失；tr 读取失败，必须保留其状态。
	removed := gcTaskStates(states, map[string]bool{"qb": true}, map[string]bool{})
	if removed != 2 {
		t.Fatalf("removed=%d want 2", removed)
	}
	if _, ok := states["qb|moved"]; !ok {
		t.Fatal("pending moved state was removed")
	}
	if _, ok := states["qb|done"]; !ok {
		t.Fatal("cleanup-done moved state was removed")
	}
	if _, ok := states["tr|waiting"]; !ok {
		t.Fatal("unreadable downloader state was removed")
	}
	if _, ok := states["qb|waiting"]; ok {
		t.Fatal("stale waiting state not removed")
	}
	if _, ok := states["qb|failed"]; ok {
		t.Fatal("stale failed state not removed")
	}
}

func TestGCTaskStatesPrunesOnlyOldMovedDone(t *testing.T) {
	states := map[string]TaskState{}
	for i := 0; i < movedStateKeepLimit+5; i++ {
		key := taskKey("qb", "h"+string(rune('a'+i%26)))
		key = key + "-" + string(rune('0'+i/26))
		states[key] = TaskState{Key: key, Downloader: "qb", Stage: "moved", Cleanup: "done", UpdatedAt: "2026-01-01 00:00:" + string(rune('0'+i%10))}
	}
	states["qb|pending"] = TaskState{Key: "qb|pending", Downloader: "qb", Stage: "moved", Cleanup: ""}
	removed := gcTaskStates(states, map[string]bool{"qb": true}, map[string]bool{})
	if removed != 5 {
		t.Fatalf("removed=%d want 5", removed)
	}
	if _, ok := states["qb|pending"]; !ok {
		t.Fatal("pending moved pruned")
	}
	if len(states) != movedStateKeepLimit+1 {
		t.Fatalf("remaining=%d", len(states))
	}
}

func TestHistorySourceMatchingSafety(t *testing.T) {
	state := TaskState{
		Key: "qb|h", Hash: "hash1", Downloader: "qb", Name: "Show.S01", SourcePath: "/seed/tv/Show.S01",
		SavePath: "/seed/tv", Stage: "moved",
	}
	roots := []string{"/seed"}
	base := pluginsdk.TransferHistoryEntry{
		ID: 1, SrcPath: "/seed/tv/Show.S01/ep1.mkv", SrcStorage: "local",
		Mode: "link", DownloadHash: "hash1", DestPath: "/media/Show/ep1.mkv", DestStorage: "local",
	}
	if !historySourceMatches(base, state, roots) {
		t.Fatal("local hardlink under task source should match")
	}
	// 下载 hash 不同，即使路径相似也必须拒绝，避免跨任务误删。
	otherHash := base
	otherHash.DownloadHash = "hash2"
	if historySourceMatches(otherHash, state, roots) {
		t.Fatal("different hash matched")
	}
	// 非硬链接/非本地记录绝不匹配。
	for _, mode := range []string{"copy", "move", "upload", ""} {
		e := base
		e.Mode = mode
		if historySourceMatches(e, state, roots) {
			t.Fatalf("mode %q unexpectedly matched", mode)
		}
	}
	cloud := base
	cloud.SrcStorage = "u115"
	if historySourceMatches(cloud, state, roots) {
		t.Fatal("cloud source matched local cleanup")
	}
	// 源在保种根之外，拒绝。
	outside := base
	outside.SrcPath = "/other/tv/Show.S01/ep1.mkv"
	if historySourceMatches(outside, state, roots) {
		t.Fatal("outside root matched")
	}
	// 无 hash 的旧记录可按严格名称兜底；单集名不应成为宽泛兜底键。
	legacy := base
	legacy.DownloadHash = ""
	if !historySourceMatches(legacy, state, roots) {
		t.Fatal("legacy record without hash should match by path")
	}
	state.Name = "Show.S01E01.mkv"
	state.SourcePath = ""
	if len(historyFallbackKeys(state)) != 0 {
		t.Fatalf("episode name should not be fallback key: %v", historyFallbackKeys(state))
	}
}

func TestDeleteScopeFlags(t *testing.T) {
	cases := []struct {
		scope    string
		wantSrc  bool
		wantDest bool
		wantSTRM bool
	}{
		{"history", false, false, false},
		{"history_media", false, true, true},
		{"history_source_media", true, true, false},
		{"history_source_media_strm", true, true, true},
		{"", false, false, false},
	}
	for _, tc := range cases {
		s, d, st := deleteScopeFlags(tc.scope)
		if s != tc.wantSrc || d != tc.wantDest || st != tc.wantSTRM {
			t.Fatalf("scope %q => (%v,%v,%v)", tc.scope, s, d, st)
		}
	}
}
