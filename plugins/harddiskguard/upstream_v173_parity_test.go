package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestUpstreamV173ManualCleanupCannotOverrideGlobalDryRun(t *testing.T) {
	h := cleanupTestHost()
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(true) // 全局 dry_run=true
	p.cfg.CleanupHistoryEnabled = true
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}

	env := decodeAction(t, p.HandleAction(context.Background(), actionRequest("/cleanup_history", map[string]any{"dry_run": false})))
	if !env.Success {
		t.Fatalf("manual cleanup preview failed: %s", env.Message)
	}
	var res CleanupResult
	if err := json.Unmarshal(env.Data, &res); err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Deleted != 0 || len(h.delHistory) != 0 {
		t.Fatalf("global dry_run must win over payload dry_run=false: res=%+v calls=%d", res, len(h.delHistory))
	}
}

func TestUpstreamV173DefaultDirPairsAndDotSegmentNormalization(t *testing.T) {
	if cleanupHistoryPageSize != 200 || cleanupHistoryMaxPages != 10 {
		t.Fatalf("host max page size should be 200 x 10 pages, got %d x %d", cleanupHistoryPageSize, cleanupHistoryMaxPages)
	}
	cfg, err := parseConfigMap(map[string]any{})
	if err != nil || cfg.DirPairs != defaultDirPairs || cfg.Meaningful() {
		t.Fatalf("default dir_pairs mismatch: cfg=%+v err=%v", cfg, err)
	}
	explicitEmpty, err := parseConfigMap(map[string]any{"dir_pairs": ""})
	if err != nil || explicitEmpty.DirPairs != "" {
		t.Fatalf("explicit empty dir_pairs must stay empty: %+v %v", explicitEmpty, err)
	}
	pairs, err := parseDirPairs("剧集 | tv | /seed/./tv/ => /upload/tv/")
	if err != nil || len(pairs) != 1 || pairs[0].SeedRoot != "/seed/tv" || pairs[0].UploadRoot != "/upload/tv" {
		t.Fatalf("dot/trailing segment normalization failed: %+v %v", pairs, err)
	}
	if m := taskMediaType(map[string]any{"type": " Movie "}); m != "movie" {
		t.Fatalf("case-insensitive movie expected, got %q", m)
	}
	if m := taskMediaType(map[string]any{"type": "film"}); m != "" {
		t.Fatalf("task media field film must stay unknown per upstream, got %q", m)
	}
}

func TestUpstreamV173GenerationResetBeforeDirectoryMapping(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	task := scanTask()
	task["save_path"] = "/unmapped/new-location"
	task["content_path"] = "/unmapped/new-location/Show.S01"
	task["added_on"] = 1700000999.0
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{task}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(true)
	oldKey := taskKey("qb", "abcdef")
	p.states = map[string]TaskState{oldKey: {Key: oldKey, Downloader: "qb", Hash: "abcdef", Stage: stageMoved, AddedOn: 1700000000}}

	sum, err := p.run(context.Background(), "manual", true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.GenerationResets != 1 {
		t.Fatalf("expected generation reset before pair matching, got %+v", sum)
	}
	if _, exists := p.states[oldKey]; exists {
		t.Fatal("old generation state survived when reused hash moved outside mapping")
	}
}

func TestUpstreamV173HostWrappedMissingSourceClassifiedSkipped(t *testing.T) {
	errText := errors.New(`存储移动策略拒绝: 无法访问源路径: lstat /seed/tv/Show.S01: no such file or directory`)
	if !isMoveSourceMissing(errText) {
		t.Fatal("host wrapped lstat source-missing message must be recognized")
	}
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	h.moveResp = &pluginsdk.StorageMoveResponse{
		ErrorCount: 1, Items: []pluginsdk.StorageMoveItemResult{{
			SourcePath: "/seed/tv/Show.S01", Status: pluginsdk.StorageMoveStatusError,
			Error: "open /seed/tv/Show.S01: no such file or directory",
		}},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = false
	sum, err := p.run(context.Background(), "manual", false)
	if err != nil || sum.Skipped != 1 || sum.Failed != 0 {
		t.Fatalf("item-level missing source must be skipped: sum=%+v err=%v", sum, err)
	}
}

func TestUpstreamV173SourceRemainingClearsAfterExternalRemoval(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupEmptyParents = false
	st := TaskState{
		Key: taskKey("qb", "abcdef"), Downloader: "qb", Hash: "abcdef", Name: "Show.S01",
		Stage: stageMoved, SourcePath: "/seed/tv/Show.S01", SavePath: "/seed/tv", SourceRoot: "/seed",
		SourceRemaining: true, Cleanup: "", AddedOn: 1700000000,
	}
	p.states = map[string]TaskState{st.Key: st}
	// 残留源目录仍在：标记保持。
	h.storageEntries = map[string][]pluginsdk.StorageEntry{"local|/seed/tv": {{Name: "Show.S01", Path: st.SourcePath, IsDir: true}}}
	if _, err := p.run(context.Background(), "manual", true); err != nil {
		t.Fatal(err)
	}
	if !p.states[st.Key].SourceRemaining {
		t.Fatal("source remaining flag cleared while source still exists")
	}
	// 外部清除残留后：下一轮只读确认并解除标记。
	delete(h.storageEntries, "local|/seed/tv")
	if _, err := p.run(context.Background(), "manual", true); err != nil {
		t.Fatal(err)
	}
	if p.states[st.Key].SourceRemaining || !cleanupStateEligible(p.states[st.Key]) {
		t.Fatalf("resolved source remaining must rejoin cleanup eligibility: %+v", p.states[st.Key])
	}
}

func TestUpstreamV173HandledHistoryIDsSkippedAndCountedForCompletion(t *testing.T) {
	h := cleanupTestHost()
	h.histories = []pluginsdk.TransferHistoryEntry{
		{ID: 1, SrcPath: "/seed/tv/Show/ep1.mkv", SrcStorage: "local", DestPath: "/media/Show/ep1.mkv", DestStorage: "local", Mode: "link", DownloadHash: "h1", Status: true},
		{ID: 2, SrcPath: "/seed/tv/Show/ep2.mkv", SrcStorage: "local", DestPath: "/media/Show/ep2.mkv", DestStorage: "local", Mode: "link", DownloadHash: "h1", Status: true},
	}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(false)
	p.cfg.CleanupDeleteScope = "history"
	p.states = map[string]TaskState{taskKey("qb", "h1"): cleanupTestState()}
	p.handledHistory = map[int64]bool{1: true}

	res, err := p.cleanupMovedHistories(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 1 || res.Deleted != 1 || res.MarkedDone != 1 || len(h.delHistory) != 1 || h.delHistory[0].ID != 2 {
		t.Fatalf("prior handled ID must be skipped and counted toward done: res=%+v calls=%+v", res, h.delHistory)
	}
	if st := p.states[taskKey("qb", "h1")]; st.Cleanup != "done" {
		t.Fatalf("state not marked done: %+v", st)
	}

	// 仅剩已处理 ID 的历史匹配（例如上次部分响应已删除但标记未推进）也应收尾 done。
	key2 := "qb|h2"
	st2 := cleanupTestState()
	st2.Key = key2
	st2.Hash = "h2"
	h.histories = []pluginsdk.TransferHistoryEntry{{ID: 9, SrcPath: st2.SourcePath + "/a.mkv", SrcStorage: "local", DestPath: "/media/a.mkv", Mode: "link", DownloadHash: "h2", Status: true}}
	p.states[key2] = st2
	p.handledHistory = map[int64]bool{9: true}
	h.delHistory = nil
	res, err = p.cleanupMovedHistories(context.Background(), false)
	if err != nil || res.Deleted != 0 || res.MarkedDone != 1 || len(h.delHistory) != 0 || p.states[key2].Cleanup != "done" {
		t.Fatalf("prior-only handled completion failed: res=%+v err=%v calls=%d", res, err, len(h.delHistory))
	}
}

func TestUpstreamV173DownloaderTypeAliases(t *testing.T) {
	h := newFakeHost()
	h.caps = futureCaps()
	h.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb-alias", Type: "qb", Torrents: []map[string]any{scanTask()}}}
	p := NewPlugin()
	p.host = h
	installManifest(p, futureManifest())
	p.cfg = scanConfig(true)
	sum, err := p.run(context.Background(), "manual", true)
	if err != nil || sum.Scanned != 1 {
		t.Fatalf("qb alias must be scanned like upstream: sum=%+v err=%v", sum, err)
	}
}
