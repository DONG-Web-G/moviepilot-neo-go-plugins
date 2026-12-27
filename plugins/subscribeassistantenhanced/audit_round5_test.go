package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- Neo v1.0.15 二次审计（第五轮）回归 ----------------

func TestRound5ManifestDeclaresLifecycleEventsAndIframe(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	events := map[string]bool{}
	for _, e := range m.Events {
		events[e] = true
	}
	// OnEvent 已实现订阅生命周期分支；未在 manifest 声明会导致宿主按白名单过滤后永不投递。
	for _, want := range []string{
		pluginsdk.EventSubscribeAdded,
		pluginsdk.EventSubscribeModified,
		pluginsdk.EventSubscribeComplete,
		pluginsdk.EventSubscribeDeleted,
		pluginsdk.EventSubscribeMatched,
		pluginsdk.EventDownloadAdded,
		pluginsdk.EventTransferComplete,
		pluginsdk.EventMessageAction,
		pluginsdk.EventPluginAction,
	} {
		if !events[want] {
			t.Errorf("manifest missing event %q (events=%v)", want, m.Events)
		}
	}
	if m.UI.MountProtocol != pluginsdk.MountProtocolIframe {
		t.Errorf("manifest ui.mount_protocol = %q, want iframe", m.UI.MountProtocol)
	}
	if !m.HasHook(pluginsdk.HookPluginDataReset) {
		t.Errorf("manifest missing hook %q", pluginsdk.HookPluginDataReset)
	}
	foundCmd := false
	for _, c := range m.Commands {
		if strings.EqualFold(c.Cmd, "/subscribe_toggle") && c.Action == "subscribe_toggle" {
			foundCmd = true
		}
	}
	if !foundCmd {
		t.Errorf("manifest missing /subscribe_toggle command: %+v", m.Commands)
	}
}

func TestRound5SubscribeCompletePayloadMapsSearchFilters(t *testing.T) {
	now := time.Date(2026, 12, 27, 17, 10, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()

	payload := map[string]any{
		"subscribe_id":           float64(801),
		"name":                   "事件重建剧",
		"year":                   "2026",
		"type":                   "电视剧",
		"keyword":                "kw",
		"tmdbid":                 float64(8010),
		"imdbid":                 "tt801",
		"doubanid":               "801",
		"bangumiid":              float64(1801),
		"media_source":           "themoviedb",
		"media_id":               "8010",
		"season":                 float64(2),
		"episode_group":          "EG1",
		"poster":                 "p.jpg",
		"state":                  "R",
		"total_episode":          float64(24),
		"start_episode":          float64(1),
		"lack_episode":           float64(0),
		"manual_total_episode":   true,
		"best_version":           true,
		"best_version_full":      true,
		"hold_for_best_version":  true,
		"replace_old_on_upgrade": true,
		"sites":                  []any{float64(3), float64(5)},
		"downloader":             "qb",
		"save_path":              "/downloads/tv",
		"target_storage":         "local",
		"filter":                 "rule-1",
		"filter_groups":          []any{"g1", "g2"},
		"include":                "中字",
		"exclude":                "TS",
		"quality":                "WEB-DL",
		"resolution":             "2160p",
		"effect":                 "HDR",
		"release_group":          "GRP",
		"episode_offset":         "1",
		"custom_words":           "cw",
		"search_imdbid":          true,
		"media_category":         "anime",
		"user_note":              "备注",
		"date":                   "2026-12-01",
		"last_update":            "2026-12-27",
		"username":               "alice",
	}
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeComplete, Payload: payload}); err != nil {
		t.Fatalf("OnEvent subscribe.complete failed: %v", err)
	}
	markers := p.store.ReadSubscribeEventMarkers(ctx)
	marker, ok := markers["801"]
	if !ok || marker.Event != "complete" || marker.Sub == nil {
		t.Fatalf("complete marker not recorded: %#v", markers)
	}
	rec := marker.Sub
	if rec.ID != 801 || rec.Name != "事件重建剧" || rec.Type != MediaTypeTV || rec.TMDBID != 8010 {
		t.Fatalf("identity fields lost: %#v", rec)
	}
	if rec.Season == nil || *rec.Season != 2 || rec.TotalEpisode != 24 || rec.StartEpisode != 1 || !rec.ManualTotalEpisode {
		t.Fatalf("episode fields lost: %#v", rec)
	}
	if len(rec.Sites) != 2 || rec.Sites[0] != 3 || rec.Sites[1] != 5 {
		t.Fatalf("sites lost: %#v", rec.Sites)
	}
	if len(rec.FilterGroups) != 2 || rec.FilterGroups[0] != "g1" || rec.FilterGroups[1] != "g2" {
		t.Fatalf("filter_groups lost: %#v", rec.FilterGroups)
	}
	if rec.Keyword != "kw" || rec.Filter != "rule-1" || rec.Include != "中字" || rec.Exclude != "TS" || rec.Quality != "WEB-DL" ||
		rec.Resolution != "2160p" || rec.Effect != "HDR" || rec.ReleaseGroup != "GRP" || rec.EpisodeOffset != "1" || rec.CustomWords != "cw" {
		t.Fatalf("search filter fields lost: %#v", rec)
	}
	if !rec.SearchIMDBID || !rec.BestVersion || !rec.BestVersionFull || !rec.HoldForBestVersion || !rec.ReplaceOldOnUpgrade {
		t.Fatalf("flags lost: %#v", rec)
	}
	if rec.MediaID != "8010" || rec.MediaSource != "themoviedb" || rec.Downloader != "qb" || rec.MediaCategory != "anime" || rec.Username != "alice" {
		t.Fatalf("summary fields lost: %#v", rec)
	}

	// 删除事件：仍应记录 deleted 标记（供冷启动/事件驱动清理残留任务）。
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeDeleted, Payload: map[string]any{"subscribe_id": float64(802)}}); err != nil {
		t.Fatalf("OnEvent subscribe.deleted failed: %v", err)
	}
	if m, ok := p.store.ReadSubscribeEventMarkers(ctx)["802"]; !ok || m.Event != "deleted" {
		t.Fatalf("deleted marker not recorded: %#v", p.store.ReadSubscribeEventMarkers(ctx))
	}
	// 新增/修改事件应安全触发监听唤醒（不 panic / 不写标记）。
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeAdded, Payload: map[string]any{"subscribe_id": float64(803)}}); err != nil {
		t.Fatalf("OnEvent subscribe.added failed: %v", err)
	}
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeModified, Payload: map[string]any{"subscribe_id": float64(803)}}); err != nil {
		t.Fatalf("OnEvent subscribe.modified failed: %v", err)
	}
}

func TestRound5ListTransferHistoryHostUsesPageCount(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	cfg := DefaultConfig()
	cfg.MPAPIURL = "http://127.0.0.1:1"
	cfg.MPAPIToken = "test-token"
	mp := NewMPClient(hc, func() Config { return cfg })
	ctx := context.Background()

	mock.transferHistory = pluginsdk.TransferHistoryPage{Items: []pluginsdk.TransferHistoryEntry{
		{ID: 91, SrcPath: "/newest", DestPath: "/dest", Title: "最新整理", Status: true},
	}}
	rows, err := mp.ListTransferHistory(ctx, "", 50)
	if err != nil || len(rows) != 1 || rows[0].ID != 91 || rows[0].Src != "/newest" {
		t.Fatalf("ListTransferHistory host-first failed: rows=%#v err=%v", rows, err)
	}
	logs := mock.requestLog()
	found := false
	for _, line := range logs {
		if strings.HasPrefix(line, "GET /host/v1/transfer/history?") {
			found = true
			if !strings.Contains(line, "count=50") || !strings.Contains(line, "page=1") {
				t.Fatalf("host transfer history request must carry page=1&count=50 for DESC filtered path, got %q", line)
			}
			if strings.Contains(line, "limit=") {
				t.Fatalf("host transfer history request should not rely on cursor limit only, got %q", line)
			}
		}
	}
	if !found {
		t.Fatalf("expected host transfer history request, got logs %v", logs)
	}

	// 带标题过滤时同样保持 page/count + title 过滤降序语义。
	if _, err := mp.ListTransferHistory(ctx, "整理", 20); err != nil {
		t.Fatalf("ListTransferHistory with title failed: %v", err)
	}
	matched := false
	for _, line := range mock.requestLog() {
		if strings.HasPrefix(line, "GET /host/v1/transfer/history?") && strings.Contains(line, "title=") {
			matched = strings.Contains(line, "count=20") && strings.Contains(line, "page=1")
		}
	}
	if !matched {
		t.Fatalf("title filtered host transfer history request mismatch: %v", mock.requestLog())
	}
}

func TestRound5BestVersionSatisfiedFallback(t *testing.T) {
	// 宿主受控 SubscribeItem 不含 episode_priority/current_priority，但会下发 best_version_satisfied*。
	season := 1
	partial := &SubscribeRecord{
		ID: 901, Type: MediaTypeTV, Season: &season, StartEpisode: 1, TotalEpisode: 4,
		BestVersion: true, BestVersionSatisfied: false, BestVersionSatisfiedEpisodes: []int{1, 3},
	}
	pm := episodePriorityValueMap(partial, 4)
	if len(pm) != 2 || pm[1] != 100 || pm[3] != 100 {
		t.Fatalf("satisfied episodes fallback mismatch: %#v", pm)
	}
	if pm[2] != 0 || pm[4] != 0 {
		t.Fatalf("unsatisfied episodes must remain 0: %#v", pm)
	}
	all := &SubscribeRecord{
		ID: 902, Type: MediaTypeTV, Season: &season, StartEpisode: 1, TotalEpisode: 4,
		BestVersion: true, BestVersionFull: true, BestVersionSatisfied: true,
	}
	pmAll := episodePriorityValueMap(all, 4)
	for ep := 1; ep <= 4; ep++ {
		if pmAll[ep] != 100 {
			t.Fatalf("overall satisfied fallback must mark all target episodes 100: %#v", pmAll)
		}
	}

	// 电影：best_version_satisfied 等价于旧 current_priority>=100 的顶档语义。
	movie := &SubscribeRecord{ID: 903, Type: MediaTypeMovie, BestVersion: true, BestVersionSatisfied: true}
	if !movieBestVersionTopTier(movie) {
		t.Fatal("BestVersionSatisfied movie must be treated as top-tier reached")
	}
	if movieBestVersionTopTier(&SubscribeRecord{ID: 904, Type: MediaTypeMovie, BestVersion: true}) {
		t.Fatal("movie without priority/satisfied must not be top-tier")
	}
	ctx := context.Background()
	p, mock := newTestPlugin(time.Date(2026, 12, 27, 17, 10, 0, 0, time.UTC))
	_ = p
	if ok, reason := resolveSubscribeMissing(ctx, mock, movie, nil, nil, false); !ok {
		t.Fatalf("movie best-version with BestVersionSatisfied should satisfy missing check, reason=%q", reason)
	}
	notSat := &SubscribeRecord{ID: 905, Type: MediaTypeMovie, BestVersion: true}
	if ok, _ := resolveSubscribeMissing(ctx, mock, notSat, nil, nil, false); ok {
		t.Fatal("movie best-version without priority/satisfied should not satisfy missing check")
	}
}

func TestRound5SAEFrontendExposesToggle(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html failed: %v", err)
	}
	html := string(raw)
	for _, want := range []string{"id = 'toggle-keyword'", "api('/toggle', 'POST'", "暂停 / 恢复"} {
		if !strings.Contains(html, want) {
			t.Errorf("SAE iframe UI missing toggle control marker %q", want)
		}
	}
}

func TestRound5IYUUTTFrontendExposesRecheck(t *testing.T) {
	// 仅为 front/back 动作一致性保护：确保改动的 UI 仍保留新按钮与 /recheck 调用。
	cases := []struct {
		path string
		want []string
	}{
		{"../iyuu-autoseed/ui/index.html", []string{`id="btn-recheck"`, "api('/recheck', 'POST'"}},
		{"../torrent-transfer/ui/index.html", []string{`id="btn-recheck"`, "api('/recheck', 'POST'"}},
	}
	for _, tc := range cases {
		raw, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s failed: %v", tc.path, err)
		}
		html := string(raw)
		for _, want := range tc.want {
			if !strings.Contains(html, want) {
				t.Errorf("%s missing %q", tc.path, want)
			}
		}
	}
}
