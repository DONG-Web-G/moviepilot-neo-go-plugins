package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- 宿主桥模拟（Neo v1.0.15 UDS 能力） ----------------

type saeMockHost struct {
	mu              sync.Mutex
	requests        []string
	items           []pluginsdk.SubscribeItem
	updateReqs      []pluginsdk.UpdateSubscribeRequest
	createReqs      []pluginsdk.CreateSubscribeRequest
	removedIDs      []int64
	removeFailed    map[int64]string
	deleteReqs      []pluginsdk.DeleteTransferHistoryRequest
	deleteErr       bool
	mutateReqs      []pluginsdk.MutateSubscribeBestVersionRequest
	decisions       pluginsdk.SubscribeDecisionsResponse
	history         pluginsdk.SubscribeHistoryPage
	downloadHistory pluginsdk.DownloadHistoryPage
	transferHistory pluginsdk.TransferHistoryPage
	lastSearch      pluginsdk.LastSearchResultsResponse
	defaultTV       pluginsdk.DefaultTVSubscribeConfigResponse
	features        []string
	rollbackReqs    []pluginsdk.RollbackSubscribeEpisodesRequest
	activeItems     []pluginsdk.SubscribeItem
	useActiveItems  bool
}

func (m *saeMockHost) requestLog() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.requests...)
}

func (m *saeMockHost) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		path := r.URL.Path
		rest := strings.TrimPrefix(path, "/host/v1/")
		m.mu.Lock()
		m.requests = append(m.requests, r.Method+" "+r.URL.RequestURI())
		items := append([]pluginsdk.SubscribeItem(nil), m.items...)
		decisions := m.decisions
		history := m.history
		dlHistory := m.downloadHistory
		tfHistory := m.transferHistory
		lastSearch := m.lastSearch
		defaultTV := m.defaultTV
		removeFailed := map[int64]string{}
		for k, v := range m.removeFailed {
			removeFailed[k] = v
		}
		deleteErr := m.deleteErr
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		writeErr := func(code int, msg string) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": msg})
		}

		switch {
		case r.Method == http.MethodGet && path == "/host/v1/capabilities":
			m.mu.Lock()
			features := append([]string(nil), m.features...)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(pluginsdk.HostCapabilitiesResponse{
				CoreVersion: "v1.0.16-main", APIVersion: 1, Features: features,
			})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes/rollback-episodes":
			var req pluginsdk.RollbackSubscribeEpisodesRequest
			if err := json.Unmarshal(rawBody, &req); err != nil {
				writeErr(http.StatusBadRequest, err.Error())
				return
			}
			m.mu.Lock()
			m.rollbackReqs = append(m.rollbackReqs, req)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(pluginsdk.RollbackSubscribeEpisodesResponse{
				Success: true, Changed: true, RemovedEpisodes: req.Episodes, Message: "已受控回退订阅已完成集数",
			})
		case r.Method == http.MethodGet && path == "/host/v1/subscribes":
			if m.useActiveItems {
				m.mu.Lock()
				active := append([]pluginsdk.SubscribeItem(nil), m.activeItems...)
				m.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"items": active})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodGet && path == "/host/v1/subscribes/history":
			_ = json.NewEncoder(w).Encode(history)
		case r.Method == http.MethodGet && path == "/host/v1/subscribes/default-tv-config":
			_ = json.NewEncoder(w).Encode(defaultTV)
		case r.Method == http.MethodGet && strings.HasPrefix(rest, "subscribes/") && strings.HasSuffix(rest, "/decisions"):
			_ = json.NewEncoder(w).Encode(decisions)
		case r.Method == http.MethodGet && strings.HasPrefix(rest, "subscribes/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(rest, "subscribes/"), 10, 64)
			for _, it := range items {
				if it.ID == id {
					_ = json.NewEncoder(w).Encode(it)
					return
				}
			}
			writeErr(http.StatusNotFound, "subscribe not found")
		case r.Method == http.MethodPut && strings.HasPrefix(rest, "subscribes/"):
			var req pluginsdk.UpdateSubscribeRequest
			if err := json.Unmarshal(rawBody, &req); err != nil {
				writeErr(http.StatusBadRequest, err.Error())
				return
			}
			m.mu.Lock()
			m.updateReqs = append(m.updateReqs, req)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(pluginsdk.UpdateSubscribeResponse{Success: true})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes":
			var req pluginsdk.CreateSubscribeRequest
			if err := json.Unmarshal(rawBody, &req); err != nil {
				writeErr(http.StatusBadRequest, err.Error())
				return
			}
			m.mu.Lock()
			m.createReqs = append(m.createReqs, req)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(pluginsdk.CreateSubscribeResponse{Success: true, SubscribeID: 9001})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes/remove":
			var req pluginsdk.RemoveSubscribesRequest
			_ = json.Unmarshal(rawBody, &req)
			m.mu.Lock()
			m.removedIDs = append(m.removedIDs, req.IDs...)
			m.mu.Unlock()
			resp := pluginsdk.RemoveSubscribesResponse{}
			for _, id := range req.IDs {
				if msg, failed := removeFailed[id]; failed {
					if resp.FailedIDs == nil {
						resp.FailedIDs = map[int64]string{}
					}
					resp.FailedIDs[id] = msg
				} else {
					resp.DeletedIDs = append(resp.DeletedIDs, id)
				}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPost && strings.HasSuffix(rest, "/force-search"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rest, "subscribes/"), "/force-search"), 10, 64)
			_ = json.NewEncoder(w).Encode(pluginsdk.ForceSearchSubscribeResponse{Success: true, SubscribeID: id, Status: "queued"})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes/state":
			var req pluginsdk.SetSubscribeStateRequest
			_ = json.Unmarshal(rawBody, &req)
			_ = json.NewEncoder(w).Encode(pluginsdk.SetSubscribeStateResponse{UpdatedIDs: req.IDs})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes/refresh-progress":
			_ = json.NewEncoder(w).Encode(pluginsdk.SubscribeMutationResponse{Success: true})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes/backfill-episodes":
			_ = json.NewEncoder(w).Encode(pluginsdk.SubscribeMutationResponse{Success: true})
		case r.Method == http.MethodPost && path == "/host/v1/subscribes/best-version":
			var req pluginsdk.MutateSubscribeBestVersionRequest
			_ = json.Unmarshal(rawBody, &req)
			m.mu.Lock()
			m.mutateReqs = append(m.mutateReqs, req)
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(pluginsdk.SubscribeMutationResponse{Success: true})
		case r.Method == http.MethodGet && path == "/host/v1/download/history":
			_ = json.NewEncoder(w).Encode(dlHistory)
		case r.Method == http.MethodGet && path == "/host/v1/transfer/history":
			_ = json.NewEncoder(w).Encode(tfHistory)
		case r.Method == http.MethodPost && path == "/host/v1/transfer/history/delete":
			var req pluginsdk.DeleteTransferHistoryRequest
			_ = json.Unmarshal(rawBody, &req)
			m.mu.Lock()
			m.deleteReqs = append(m.deleteReqs, req)
			m.mu.Unlock()
			if deleteErr {
				writeErr(http.StatusInternalServerError, "host delete failed")
				return
			}
			_ = json.NewEncoder(w).Encode(pluginsdk.DeleteTransferHistoryResponse{Success: true, ID: req.ID, RecordDeleted: true})
		case r.Method == http.MethodGet && path == "/host/v1/search/last":
			_ = json.NewEncoder(w).Encode(lastSearch)
		default:
			writeErr(http.StatusNotFound, "unexpected route "+r.Method+" "+r.URL.RequestURI())
		}
	})
}

func newSAEHostClient(t *testing.T) (*pluginsdk.HostClient, *saeMockHost) {
	t.Helper()
	var sockPath string
	var ln net.Listener
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("sae4_%d_%d.sock", os.Getpid(), time.Now().UnixNano()%1000000+int64(attempt)))
		l, err := net.Listen("unix", sockPath)
		if err == nil {
			ln = l
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ln == nil {
		t.Skipf("当前环境不支持 Unix domain socket，跳过宿主桥集成测试")
	}
	m := &saeMockHost{}
	srv := &http.Server{Handler: m.handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token"), m
}

// ---------------- DTO 映射 ----------------

func TestRound4SubscribeItemMappingCoversV15Fields(t *testing.T) {
	season := 2
	total := 24
	start := 1
	lack := 3
	item := pluginsdk.SubscribeItem{
		ID:                           42,
		Name:                         "映射测试剧",
		Year:                         "2026",
		Type:                         MediaTypeTV,
		Keyword:                      "kw",
		TMDBID:                       4200,
		IMDBID:                       "tt1234567",
		DoubanID:                     "123456",
		BangumiID:                    789,
		MediaSource:                  "themoviedb",
		MediaID:                      "4200",
		Season:                       &season,
		EpisodeGroup:                 "G1",
		Poster:                       "p.jpg",
		Vote:                         8.6,
		State:                        "R",
		TotalEpisode:                 &total,
		ManualTotalEpisode:           true,
		StartEpisode:                 &start,
		LackEpisode:                  &lack,
		CompletedEpisodes:            []int{1, 2},
		Sites:                        []int64{3, 5},
		Downloader:                   "qb",
		SavePath:                     "/downloads/tv",
		TargetStorage:                "local",
		Filter:                       "filter-rule",
		FilterGroups:                 []string{"g1", "g2"},
		Include:                      "中字",
		Exclude:                      "TS",
		Quality:                      "WEB-DL",
		Resolution:                   "2160p",
		Effect:                       "HDR",
		ReleaseGroup:                 "GRP",
		EpisodeOffset:                "1",
		CustomWords:                  "custom",
		UpgradeMinDelta:              20,
		BestVersion:                  true,
		BestVersionFull:              true,
		BestVersionSatisfied:         true,
		BestVersionSatisfiedEpisodes: []int{1, 2},
		ReplaceOldOnUpgrade:          true,
		HoldForBestVersion:           true,
		SkipLibraryCheck:             true,
		SearchIMDBID:                 true,
		MediaCategory:                "anime",
		IncludeVariants:              true,
		IncludeVariantTypes:          []string{"v1"},
		VersionMode:                  "multi",
		UserNote:                     "备注",
		Date:                         "2026-12-01",
		LastUpdate:                   "2026-12-27",
		Username:                     "alice",
	}
	rec := subscribeRecordFromHostItem(item)
	if rec.ID != 42 || rec.Name != "映射测试剧" || rec.Year != "2026" || rec.Type != MediaTypeTV {
		t.Fatalf("basic identity fields lost: %#v", rec)
	}
	if rec.Keyword != "kw" || rec.TMDBID != 4200 || rec.IMDBID != "tt1234567" || rec.DoubanID != "123456" || rec.BangumiID != 789 {
		t.Fatalf("identity ids lost: %#v", rec)
	}
	if rec.MediaSource != "themoviedb" || rec.MediaID != "4200" || rec.EpisodeGroup == nil || *rec.EpisodeGroup != "G1" {
		t.Fatalf("media identity lost: %#v", rec)
	}
	if rec.Season == nil || *rec.Season != 2 || rec.TotalEpisode != 24 || rec.StartEpisode != 1 || rec.LackEpisode != 3 || !rec.ManualTotalEpisode {
		t.Fatalf("episode progress fields lost: %#v", rec)
	}
	if len(rec.CompletedEpisodes) != 2 || rec.CompletedEpisodes[1] != 2 {
		t.Fatalf("completed episodes lost: %#v", rec.CompletedEpisodes)
	}
	if len(rec.Sites) != 2 || rec.Sites[0] != 3 || rec.Sites[1] != 5 {
		t.Fatalf("sites lost: %#v", rec.Sites)
	}
	if rec.Downloader != "qb" || rec.SavePath != "/downloads/tv" || rec.TargetStorage != "local" {
		t.Fatalf("downloader/save path lost: %#v", rec)
	}
	if rec.Filter != "filter-rule" || len(rec.FilterGroups) != 2 || rec.Include != "中字" || rec.Exclude != "TS" || rec.Quality != "WEB-DL" || rec.Resolution != "2160p" || rec.Effect != "HDR" || rec.ReleaseGroup != "GRP" || rec.EpisodeOffset != "1" || rec.CustomWords != "custom" {
		t.Fatalf("search filter fields lost: %#v", rec)
	}
	if !rec.BestVersion || !rec.BestVersionFull || !rec.BestVersionSatisfied || !rec.ReplaceOldOnUpgrade || !rec.HoldForBestVersion || !rec.SearchIMDBID {
		t.Fatalf("boolean flags lost: %#v", rec)
	}
	if len(rec.BestVersionSatisfiedEpisodes) != 2 || rec.MediaCategory != "anime" || rec.UserNote != "备注" {
		t.Fatalf("v15 extension fields lost: %#v", rec)
	}
	if rec.Username != "alice" || rec.Date != "2026-12-01" || rec.LastUpdate != "2026-12-27" {
		t.Fatalf("audit fields lost: %#v", rec)
	}
}

func TestRound4UpdateSubscribePatchWhitelistAndProtectedFields(t *testing.T) {
	patch := map[string]any{
		"name":                   "新名",
		"year":                   "2027",
		"type":                   MediaTypeMovie,
		"keyword":                "kw2",
		"tmdbid":                 float64(555),
		"imdbid":                 "tt7654321",
		"doubanid":               "999",
		"bangumiid":              88,
		"season":                 3,
		"poster":                 "p2.jpg",
		"backdrop":               "b2.jpg",
		"description":            "desc",
		"vote":                   "8.8",
		"total_episode":          float64(12),
		"start_episode":          2,
		"manual_total_episode":   true,
		"save_path":              "/new/path",
		"downloader":             "tr",
		"target_storage":         "u115",
		"best_version":           true,
		"best_version_full":      true,
		"hold_for_best_version":  true,
		"replace_old_on_upgrade": true,
		"upgrade_min_delta":      10,
		"filter":                 "f2",
		"filter_groups":          "A,B",
		"include":                "inc",
		"exclude":                "exc",
		"quality":                "Blu-ray",
		"resolution":             "1080p",
		"effect":                 "DV",
		"release_group":          "FRDS",
		"episode_offset":         "2",
		"custom_words":           "cw",
		"episode_group":          "EG",
		"sites":                  []any{float64(1), float64(4)},
		"state":                  "S",
		"skip_library_check":     true,
		"search_imdbid":          true,
		"media_category":         "movie",
		"include_variants":       true,
		"include_variant_types":  []any{"v1", "v2"},
		"version_mode":           "single",
		"user_note":              "note2",
		// 受保护运行态字段与非白名单键必须归入 unsupported，绝不能发往宿主。
		"episode_priority":   map[string]any{"1": 200},
		"current_priority":   200,
		"completed_episodes": []int{1, 2},
		"username":           "hacker",
		"lack_episode":       1,
		"note":               map[string]any{"x": 1},
		"nil_field":          nil,
	}
	req, supported, unsupported := updateSubscribeRequestFromPatch(42, patch)
	if req.ID != 42 {
		t.Fatalf("id not set: %d", req.ID)
	}
	if supported != 44 {
		t.Fatalf("expected 44 supported whitelist keys, got %d (unsupported=%v)", supported, unsupported)
	}
	if req.Name == nil || *req.Name != "新名" || req.Year == nil || *req.Year != "2027" || req.Type == nil || *req.Type != MediaTypeMovie {
		t.Fatalf("name/year/type not mapped: %#v", req)
	}
	if req.TMDBID == nil || *req.TMDBID != 555 || req.Season == nil || *req.Season != 3 || req.TotalEpisode == nil || *req.TotalEpisode != 12 {
		t.Fatalf("numeric ids not mapped: %#v", req)
	}
	if req.Vote == nil || *req.Vote != 8.8 || req.UpgradeMinDelta == nil || *req.UpgradeMinDelta != 10 {
		t.Fatalf("vote/delta not mapped: %#v", req)
	}
	if !req.FilterGroupsSet || len(req.FilterGroups) != 2 || req.FilterGroups[0] != "A" || !req.SitesSet || len(req.Sites) != 2 || req.Sites[1] != 4 {
		t.Fatalf("set flags not mapped: %#v", req)
	}
	if len(req.IncludeVariantTypes) != 2 || req.UserNote == nil || *req.UserNote != "note2" || req.State == nil || *req.State != "S" {
		t.Fatalf("v15 list/note fields not mapped: %#v", req)
	}
	wantUnsupported := map[string]bool{"episode_priority": true, "current_priority": true, "completed_episodes": true, "username": true, "lack_episode": true, "note": true, "nil_field": true}
	if len(unsupported) != len(wantUnsupported) {
		t.Fatalf("unsupported keys mismatch: %v", unsupported)
	}
	for _, k := range unsupported {
		if !wantUnsupported[k] {
			t.Fatalf("unexpected unsupported key %q (%v)", k, unsupported)
		}
	}

	// 仅受保护字段时 supported==0，调用方不得向宿主发送 UpdateSubscribeRequest。
	_, onlySupported, onlyUnsupported := updateSubscribeRequestFromPatch(42, map[string]any{"completed_episodes": []int{1}})
	if onlySupported != 0 || len(onlyUnsupported) != 1 || onlyUnsupported[0] != "completed_episodes" {
		t.Fatalf("protected-only patch must not be sent to host: supported=%d unsupported=%v", onlySupported, onlyUnsupported)
	}
}

func TestRound4AddSubscribePayloadMapping(t *testing.T) {
	req, ok := addSubscribeRequestFromPayload(map[string]any{
		"name":                   "新建剧",
		"type":                   MediaTypeTV,
		"year":                   "2026",
		"keyword":                "kw",
		"tmdbid":                 123,
		"imdbid":                 "tt1",
		"doubanid":               "d1",
		"bangumiid":              456,
		"media_source":           "themoviedb",
		"media_id":               "123",
		"episode_group":          "G",
		"season":                 2,
		"total_episode":          12,
		"manual_total_episode":   true,
		"start_episode":          1,
		"sites":                  []any{float64(2), float64(3)},
		"filter":                 "f",
		"filter_groups":          "g1,g2",
		"downloader":             "qb",
		"save_path":              "/save",
		"target_storage":         "local",
		"quality":                "WEB-DL",
		"resolution":             "1080p",
		"effect":                 "HDR",
		"release_group":          "GRP",
		"episode_offset":         "0",
		"include":                "inc",
		"exclude":                "exc",
		"custom_words":           "cw",
		"best_version":           true,
		"best_version_full":      true,
		"hold_for_best_version":  true,
		"replace_old_on_upgrade": true,
		"search_imdbid":          true,
		"skip_library_check":     true,
		"state":                  "R",
		"user_note":              "note",
		"username":               "alice",
		"exist_ok":               true,
	})
	if !ok {
		t.Fatal("valid payload must map to AddSubscribeRequest")
	}
	if req.Title != "新建剧" || req.Type != MediaTypeTV || req.TMDBID == nil || *req.TMDBID != 123 || req.Season == nil || *req.Season != 2 {
		t.Fatalf("core fields not mapped: %#v", req)
	}
	if req.BestVersion != 1 || !req.BestVersionFull || !req.HoldForBestVersion || !req.ReplaceOldOnUpgrade || !req.SearchIMDBID || !req.SkipLibraryCheck {
		t.Fatalf("boolean fields not mapped: %#v", req)
	}
	if len(req.Sites) != 2 || len(req.FilterGroups) != 2 || req.Username != "alice" || !req.ExistOK || req.UserNote != "note" {
		t.Fatalf("list/owner fields not mapped: %#v", req)
	}
	if !req.SkipIntercept {
		t.Fatal("plugin-created subscribe must set SkipIntercept to bypass approval interception")
	}

	if _, ok := addSubscribeRequestFromPayload(map[string]any{"name": "缺类型"}); ok {
		t.Fatal("payload without type must be rejected")
	}
	if _, ok := addSubscribeRequestFromPayload(map[string]any{"type": MediaTypeTV}); ok {
		t.Fatal("payload without title must be rejected")
	}
	if _, ok := addSubscribeRequestFromPayload(nil); ok {
		t.Fatal("empty payload must be rejected")
	}
}

func TestRound4HostSummaryMappers(t *testing.T) {
	summary := subscribeDecisionSummaryFromHost(&pluginsdk.SubscribeDecisionsResponse{
		SubscribeID: 1,
		Rounds: []pluginsdk.SubscribeDecisionRound{{
			RoundID:   "r1",
			Trigger:   "search",
			Timestamp: "2026-12-27 10:00:00",
			Candidates: []pluginsdk.SubscribeDecisionCandidate{{
				Title: "候选标题", Description: "desc", SiteName: "站点", InfoHash: "hash",
				Episodes: []int{1, 2}, IsSeasonPack: true, Outcome: "selected", EncodedPriority: 200,
			}},
		}},
	})
	if summary == nil || len(summary.Rounds) != 1 || len(summary.Rounds[0].Candidates) != 1 {
		t.Fatalf("decision summary not mapped: %#v", summary)
	}
	c := summary.Rounds[0].Candidates[0]
	if c.Title != "候选标题" || c.InfoHash != "hash" || len(c.Episodes) != 2 || !c.IsSeasonPack || c.Outcome != "selected" || c.EncodedPriority != 200 {
		t.Fatalf("decision candidate fields not mapped: %#v", c)
	}
	if subscribeDecisionSummaryFromHost(&pluginsdk.SubscribeDecisionsResponse{}) != nil {
		t.Fatal("empty decisions should map to nil")
	}

	subID := int64(77)
	rows := downloadHistoryRowsFromHost([]pluginsdk.DownloadHistoryItem{{
		ID: 9, Type: MediaTypeTV, Title: "下载", Year: "2026", TMDBID: 9,
		Seasons: "1", Episodes: "1-2", Date: "2026-12-27", Downloader: "qb",
		DownloadHash: "h", TorrentName: "tn", TorrentDescription: "td", TorrentSite: "site", SubscribeID: &subID,
	}})
	if len(rows) != 1 || rows[0].ID != 9 || rows[0].SubscribeID != 77 || rows[0].TorrentSite != "site" || rows[0].DownloadHash != "h" {
		t.Fatalf("download history not mapped: %#v", rows)
	}

	tf := transferHistoryEntriesFromHost([]pluginsdk.TransferHistoryEntry{{
		ID: 5, SrcPath: "/src", DestPath: "/dest", Type: MediaTypeTV, Title: "整理",
		Year: "2026", TMDBID: 10, Season: "1", Episode: "3", DownloadHash: "h2", Status: true,
	}})
	if len(tf) != 1 || tf[0].ID != 5 || tf[0].Src != "/src" || tf[0].Dest != "/dest" || tf[0].Seasons != "1" || tf[0].Episodes != "3" || !tf[0].Status {
		t.Fatalf("transfer history not mapped: %#v", tf)
	}

	cands := decisionCandidatesFromHost(&pluginsdk.LastSearchResultsResponse{Items: []pluginsdk.LastSearchResultItem{
		{Title: "  "},
		{Title: "候选A", Description: "d", SiteName: "s", Episodes: []int{1}, IsSeasonPack: true},
	}})
	if len(cands) != 1 || cands[0].Title != "候选A" || len(cands[0].Episodes) != 1 || !cands[0].IsSeasonPack {
		t.Fatalf("last search candidates not mapped: %#v", cands)
	}
}

// ---------------- MPClient 宿主优先路径（UDS 能力桥，无 REST Token 依赖） ----------------

func TestRound4MPClientHostFirstPaths(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	restHits := 0
	restSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		restHits++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"success":false,"message":"rest should not be required"}`))
	}))
	defer restSrv.Close()

	cfg := DefaultConfig()
	cfg.MPAPIURL = restSrv.URL
	cfg.MPAPIToken = "test-token"
	mp := NewMPClient(hc, func() Config { return cfg })
	ctx := context.Background()

	season := 1
	total := 12
	start := 1
	lack := 2
	mock.items = []pluginsdk.SubscribeItem{{
		ID: 11, Name: "宿主播", Type: MediaTypeTV, State: "R", TMDBID: 111,
		Season: &season, TotalEpisode: &total, StartEpisode: &start, LackEpisode: &lack,
		Sites: []int64{3, 5}, Downloader: "qb", SavePath: "/downloads", MediaID: "111",
		MediaSource: "themoviedb", Keyword: "kw", UserNote: "note",
	}}

	subs, err := mp.ListAllSubscribes(ctx)
	if err != nil || len(subs) != 1 || subs[0].ID != 11 || subs[0].Name != "宿主播" || subs[0].Downloader != "qb" || subs[0].MediaID != "111" || len(subs[0].Sites) != 2 {
		t.Fatalf("ListAllSubscribes host-first failed: subs=%#v err=%v", subs, err)
	}
	got, err := mp.GetSubscribe(ctx, 11)
	if err != nil || got == nil || got.ID != 11 || got.Name != "宿主播" {
		t.Fatalf("GetSubscribe host-first failed: got=%#v err=%v", got, err)
	}
	if missing, err := mp.GetSubscribe(ctx, 999); err != nil || missing != nil {
		t.Fatalf("GetSubscribe missing should return nil,nil via host list fallback: got=%#v err=%v", missing, err)
	}
	// 主机 GetSubscribe 404 后插件会尝试 REST 兼容读取再回落宿主列表；从这里开始统计 REST 命中。
	restHits = 0

	// 白名单字段更新：直接走宿主受控接口，REST 不应被触发。
	if err := mp.UpdateSubscribe(ctx, 11, map[string]any{
		"name": "新名", "total_episode": 24, "state": "S", "sites": []any{float64(3)},
		"filter_groups": "A,B", "user_note": "n2", "best_version": true,
	}); err != nil {
		t.Fatalf("UpdateSubscribe host-first failed: %v", err)
	}
	if len(mock.updateReqs) != 1 {
		t.Fatalf("expected 1 host update request, got %d", len(mock.updateReqs))
	}
	up := mock.updateReqs[0]
	if up.ID != 11 || up.Name == nil || *up.Name != "新名" || up.TotalEpisode == nil || *up.TotalEpisode != 24 || up.State == nil || *up.State != "S" {
		t.Fatalf("host update request mismatch: %#v", up)
	}
	if !up.SitesSet || len(up.Sites) != 1 || up.Sites[0] != 3 || !up.FilterGroupsSet || len(up.FilterGroups) != 2 || up.UserNote == nil || *up.UserNote != "n2" {
		t.Fatalf("host update list fields mismatch: %#v", up)
	}
	if restHits != 0 {
		t.Fatalf("whitelisted update must not hit REST, hits=%d", restHits)
	}

	// 混合补丁：白名单字段成功 + 受保护字段尝试 REST 失败时保留已成功的配置变更。
	if err := mp.UpdateSubscribe(ctx, 11, map[string]any{"name": "混合", "episode_priority": map[string]int{"1": 200}}); err != nil {
		t.Fatalf("mixed patch should tolerate REST rejection and keep host config change: %v", err)
	}
	if len(mock.updateReqs) != 2 || mock.updateReqs[1].Name == nil || *mock.updateReqs[1].Name != "混合" {
		t.Fatalf("mixed patch must still send whitelisted name to host: %#v", mock.updateReqs)
	}
	if restHits == 0 {
		t.Fatal("mixed patch with protected keys should attempt REST compatibility fallback")
	}

	// 仅受保护字段：supported==0，不得向宿主发送 UpdateSubscribe（否则 422），直接 REST 回退失败。
	before := len(mock.updateReqs)
	if err := mp.UpdateSubscribe(ctx, 11, map[string]any{"completed_episodes": []int{1}}); err == nil {
		t.Fatal("protected-only patch should fail when REST fallback unavailable")
	}
	if len(mock.updateReqs) != before {
		t.Fatalf("protected-only patch must not call host UpdateSubscribe, got %d new requests", len(mock.updateReqs)-before)
	}

	// 创建订阅
	newID, err := mp.CreateSubscribe(ctx, map[string]any{
		"name": "新剧", "type": MediaTypeTV, "tmdbid": 222, "season": 1,
		"best_version": true, "sites": []any{float64(1)}, "filter_groups": []any{"组1", "组2"},
	})
	if err != nil || newID != 9001 {
		t.Fatalf("CreateSubscribe host-first failed: id=%d err=%v", newID, err)
	}
	if len(mock.createReqs) != 1 || mock.createReqs[0].Title != "新剧" || mock.createReqs[0].BestVersion != 1 || len(mock.createReqs[0].Sites) != 1 {
		t.Fatalf("host create request mismatch: %#v", mock.createReqs)
	}

	// 删除订阅（成功 + “不存在”视为幂等成功）
	if err := mp.DeleteSubscribe(ctx, 11); err != nil {
		t.Fatalf("DeleteSubscribe host-first failed: %v", err)
	}
	mock.removeFailed = map[int64]string{12: "订阅不存在"}
	if err := mp.DeleteSubscribe(ctx, 12); err != nil {
		t.Fatalf("DeleteSubscribe not-found message should be treated as success: %v", err)
	}
	if len(mock.removedIDs) < 2 || mock.removedIDs[0] != 11 {
		t.Fatalf("host remove ids mismatch: %v", mock.removedIDs)
	}

	// 强制搜索
	if err := mp.ForceSearchSubscribe(ctx, 11); err != nil {
		t.Fatalf("ForceSearchSubscribe host-first failed: %v", err)
	}

	// 决策摘要
	mock.decisions = pluginsdk.SubscribeDecisionsResponse{SubscribeID: 11, Rounds: []pluginsdk.SubscribeDecisionRound{{
		RoundID: "r1", Trigger: "rss",
		Candidates: []pluginsdk.SubscribeDecisionCandidate{{Title: "候选", Outcome: "rejected"}},
	}}}
	dec, err := mp.GetSubscribeDecisions(ctx, 11)
	if err != nil || dec == nil || len(dec.Rounds) != 1 || len(dec.Rounds[0].Candidates) != 1 || dec.Rounds[0].Candidates[0].Title != "候选" {
		t.Fatalf("GetSubscribeDecisions host-first failed: dec=%#v err=%v", dec, err)
	}

	// 订阅历史
	mock.history = pluginsdk.SubscribeHistoryPage{Items: []pluginsdk.SubscribeHistoryItem{{
		ID: 21, Name: "完结剧", Type: MediaTypeTV, TMDBID: 210, Season: 1, TotalEpisode: 12,
	}}, Total: 1}
	hist, err := mp.ListSubscribeHistory(ctx, MediaTypeTV, 20)
	if err != nil || len(hist) != 1 || hist[0].ID != 21 || hist[0].Name != "完结剧" || hist[0].Season == nil || *hist[0].Season != 1 {
		t.Fatalf("ListSubscribeHistory host-first failed: hist=%#v err=%v", hist, err)
	}

	// 默认电视剧订阅配置
	mock.defaultTV = pluginsdk.DefaultTVSubscribeConfigResponse{Found: true, Config: map[string]any{"best_version": true, "best_version_full": true}}
	if bv, bvf := mp.GetDefaultTVSubscribeMode(ctx); !bv || !bvf {
		t.Fatalf("GetDefaultTVSubscribeMode host-first failed: bv=%v bvf=%v", bv, bvf)
	}

	// 下载历史 / 整理历史 / 删除整理历史 / 最近搜索候选
	mock.downloadHistory = pluginsdk.DownloadHistoryPage{Items: []pluginsdk.DownloadHistoryItem{{ID: 31, Title: "下载历史", TorrentSite: "站"}}}
	if rows, err := mp.ListDownloadHistory(ctx, 50); err != nil || len(rows) != 1 || rows[0].Title != "下载历史" || rows[0].TorrentSite != "站" {
		t.Fatalf("ListDownloadHistory host-first failed: rows=%#v err=%v", rows, err)
	}
	mock.transferHistory = pluginsdk.TransferHistoryPage{Items: []pluginsdk.TransferHistoryEntry{{ID: 41, SrcPath: "/s", DestPath: "/d", Status: true}}}
	if rows, err := mp.ListTransferHistory(ctx, "", 50); err != nil || len(rows) != 1 || rows[0].ID != 41 || rows[0].Src != "/s" {
		t.Fatalf("ListTransferHistory host-first failed: rows=%#v err=%v", rows, err)
	}
	if err := mp.DeleteTransferHistory(ctx, 41, true, true); err != nil {
		t.Fatalf("DeleteTransferHistory host-first failed: %v", err)
	}
	if len(mock.deleteReqs) != 1 || mock.deleteReqs[0].ID != 41 || !mock.deleteReqs[0].DeleteSrc || !mock.deleteReqs[0].DeleteDest {
		t.Fatalf("host delete transfer request mismatch: %#v", mock.deleteReqs)
	}
	mock.lastSearch = pluginsdk.LastSearchResultsResponse{Items: []pluginsdk.LastSearchResultItem{{Title: "最近候选", SiteName: "站A", Episodes: []int{1}}}}
	if cands, err := mp.ListLastSearchCandidates(ctx); err != nil || len(cands) != 1 || cands[0].Title != "最近候选" || cands[0].SiteName != "站A" {
		t.Fatalf("ListLastSearchCandidates host-first failed: cands=%#v err=%v", cands, err)
	}

	// 宿主删除整理历史失败时回退 REST（同样失败）应合并错误返回，而不是伪成功。
	mock.deleteErr = true
	if err := mp.DeleteTransferHistory(ctx, 42, false, false); err == nil {
		t.Fatal("delete transfer history should surface host+REST failure")
	}
}

// ---------------- plugin.action 远程命令（Neo v1.0.15 commands 精准定向） ----------------

func findNotifyByTitle(mock *mockHostAPI, substr string) *pluginsdk.NotifyMessageRequest {
	mock.mu.Lock()
	defer mock.mu.Unlock()
	for i := range mock.notifies {
		if strings.Contains(mock.notifies[i].Title, substr) {
			cp := mock.notifies[i]
			return &cp
		}
	}
	return nil
}

func TestRound4PluginActionCommandRouting(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.PauseEnhancedEnabled = true
	ctx := context.Background()
	mock.subs[701] = &SubscribeRecord{ID: 701, Name: "远程切换剧", Type: MediaTypeTV, TMDBID: 7010, Season: intPtr(1), State: "R"}

	err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventPluginAction,
		Payload: map[string]any{
			"plugin_id": pluginID,
			"command":   "/subscribe_toggle",
			"action":    "subscribe_toggle",
			"args":      "701",
			"raw_text":  "/subscribe_toggle 701",
			"channel":   "telegram",
			"userid":    "alice",
			"username":  "alice_u",
			"chat_id":   "10001",
		},
	})
	if err != nil {
		t.Fatalf("plugin.action event handling failed: %v", err)
	}
	if mock.subs[701].State != "S" {
		t.Fatalf("/subscribe_toggle 701 should pause subscription, got state %q", mock.subs[701].State)
	}
	reply := findNotifyByTitle(mock, "已禁用")
	if reply == nil {
		t.Fatalf("toggle command should reply via notify, got %+v", mock.notifies)
	}
	if reply.UserID != "10001" || reply.ChatID != "10001" || reply.Channel != "telegram" {
		t.Fatalf("plugin.action reply must route to chat target via userid/chat_id: %#v", reply)
	}
	if reply.MType != "订阅" {
		t.Fatalf("reply mtype mismatch: %#v", reply)
	}
}

func TestRound4PluginActionRawTextAndLegacyCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.PauseEnhancedEnabled = true
	ctx := context.Background()

	// 1) plugin.action 仅提供 raw_text（无 args），且只有 userid：回复必须回落到 userid。
	mock.subs[702] = &SubscribeRecord{ID: 702, Name: "rawtext 剧", Type: MediaTypeTV, TMDBID: 7020, Season: intPtr(1), State: "R"}
	p.handleMessageActionCommand(ctx, p.cfg, map[string]any{
		"command": "/subscribe_toggle", "raw_text": "/subscribe_toggle 702", "userid": "bob",
	})
	if mock.subs[702].State != "S" {
		t.Fatalf("raw_text args fallback should toggle sub 702, got %q", mock.subs[702].State)
	}
	reply := findNotifyByTitle(mock, "已禁用")
	if reply == nil || reply.UserID != "bob" || reply.ChatID != "" {
		t.Fatalf("reply without chat_id must route to userid: %#v", reply)
	}

	// 2) 旧 message.action（text/arg_str/user）保持兼容。
	mock.subs[703] = &SubscribeRecord{ID: 703, Name: "旧事件剧", Type: MediaTypeTV, TMDBID: 7030, Season: intPtr(1), State: "R"}
	p.handleMessageActionCommand(ctx, p.cfg, map[string]any{
		"text": "/subscribe_toggle", "arg_str": "703", "user": "carol", "channel": "wechat",
	})
	if mock.subs[703].State != "S" {
		t.Fatalf("legacy message.action with arg_str should toggle sub 703, got %q", mock.subs[703].State)
	}

	// 3) 仅 action 字段（subscribe_toggle）+ arg_str。
	mock.subs[704] = &SubscribeRecord{ID: 704, Name: "action 剧", Type: MediaTypeTV, TMDBID: 7040, Season: intPtr(1), State: "R"}
	p.handleMessageActionCommand(ctx, p.cfg, map[string]any{"action": "subscribe_toggle", "arg_str": "704"})
	if mock.subs[704].State != "S" {
		t.Fatalf("action-only payload should toggle sub 704, got %q", mock.subs[704].State)
	}

	// 4) 非目标命令必须被忽略，不得误触发状态切换。
	mock.subs[705] = &SubscribeRecord{ID: 705, Name: "无关剧", Type: MediaTypeTV, TMDBID: 7050, Season: intPtr(1), State: "R"}
	p.handleMessageActionCommand(ctx, p.cfg, map[string]any{"command": "/help", "args": "705"})
	if mock.subs[705].State != "R" {
		t.Fatalf("unrelated command must not toggle subscription, got %q", mock.subs[705].State)
	}
}

// ---------------- 配置默认端口迁移 / cron 三态 / 数据重置 Hook ----------------

func TestRound4MPAPIURLDefaultAndLegacyMigration(t *testing.T) {
	if def := DefaultConfig(); def.MPAPIURL != "http://127.0.0.1:3000" {
		t.Fatalf("default mp_api_url must be Neo default port 3000, got %q", def.MPAPIURL)
	}
	for _, legacy := range []string{"http://127.0.0.1:13000", "http://localhost:13000/", "HTTP://127.0.0.1:13000"} {
		raw := DefaultConfig().ToMap()
		raw["mp_api_url"] = legacy
		cfg, changed := ParseConfig(DefaultConfig(), raw)
		if !changed || cfg.MPAPIURL != defaultMPAPIURL {
			t.Fatalf("legacy default %q must migrate to %q with changed=true, got %q changed=%v", legacy, defaultMPAPIURL, cfg.MPAPIURL, changed)
		}
	}
	raw := DefaultConfig().ToMap()
	raw["mp_api_url"] = "http://192.168.1.5:13000"
	cfg, changed := ParseConfig(DefaultConfig(), raw)
	if changed || cfg.MPAPIURL != "http://192.168.1.5:13000" {
		t.Fatalf("custom mp_api_url must be preserved: %q changed=%v", cfg.MPAPIURL, changed)
	}
	raw = DefaultConfig().ToMap()
	raw["mp_api_url"] = ""
	cfg, _ = ParseConfig(DefaultConfig(), raw)
	if cfg.MPAPIURL != defaultMPAPIURL {
		t.Fatalf("empty mp_api_url must fallback to default, got %q", cfg.MPAPIURL)
	}
}

func TestRound4RuntimeStatusAndCronTriState(t *testing.T) {
	ctx := context.Background()
	p := NewPlugin()
	p.cfg.Enabled = false

	// BuildCronJobs 禁用时必须返回非 nil 空切片（v1.0.15 三态：显式清空宿主动态 cron）。
	jobs := p.cfg.BuildCronJobs()
	if jobs == nil || len(jobs) != 0 {
		t.Fatalf("disabled BuildCronJobs must return non-nil empty slice, got %#v", jobs)
	}
	raw, err := json.Marshal(pluginsdk.InitResponse{OK: true, CronJobs: jobs})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"cron_jobs":[]`) {
		t.Fatalf("disabled cron_jobs must serialize as explicit empty array: %s", raw)
	}

	en, nav, crons := p.RuntimeStatus(ctx)
	if en {
		t.Fatal("disabled RuntimeStatus must report enabled=false")
	}
	if len(nav) == 0 {
		t.Fatal("disabled RuntimeStatus must keep full SidebarNav for host-side filtering")
	}
	if crons == nil || len(crons) != 0 {
		t.Fatalf("disabled RuntimeStatus must return non-nil empty cron list, got %#v", crons)
	}

	p.cfg.Enabled = true
	p.cfg.VerifyEnabled = true
	en, nav, crons = p.RuntimeStatus(ctx)
	if !en || len(nav) == 0 || len(crons) == 0 {
		t.Fatalf("enabled RuntimeStatus should expose nav+cron jobs: en=%v nav=%d crons=%d", en, len(nav), len(crons))
	}
	for _, job := range crons {
		if strings.TrimSpace(job.ID) == "" || strings.TrimSpace(job.Expr) == "" || strings.TrimSpace(job.Action) == "" {
			t.Fatalf("cron job must have id/expr/action: %#v", job)
		}
	}
}

func TestRound4ManifestDeclaresV15Contracts(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	perms := map[string]bool{}
	for _, p := range m.Permissions {
		perms[p] = true
	}
	for _, want := range []string{"transfer:write", "storage:delete", "transfer:read", "subscribe:write"} {
		if !perms[want] {
			t.Errorf("manifest missing permission %q", want)
		}
	}
	events := map[string]bool{}
	for _, e := range m.Events {
		events[e] = true
	}
	if !events[pluginsdk.EventPluginAction] || !events[pluginsdk.EventMessageAction] {
		t.Errorf("manifest must subscribe plugin.action and message.action, got %v", m.Events)
	}
	hasHook := false
	for _, h := range m.Hooks {
		if h == pluginsdk.HookPluginDataReset {
			hasHook = true
		}
	}
	if !hasHook {
		t.Errorf("manifest must declare hook %q, got %v", pluginsdk.HookPluginDataReset, m.Hooks)
	}
	hasCmd := false
	for _, c := range m.Commands {
		if strings.EqualFold(c.Cmd, "/subscribe_toggle") && c.Action == "subscribe_toggle" {
			hasCmd = true
		}
	}
	if !hasCmd {
		t.Errorf("manifest must declare /subscribe_toggle command, got %+v", m.Commands)
	}
}

func TestRound4PluginDataResetRestoresOwnedStates(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.PauseEnhancedEnabled = true
	ctx := context.Background()

	// 1) 插件自动暂停（pre_air）：重置前必须恢复为 R。
	mock.subs[401] = &SubscribeRecord{ID: 401, Name: "待播剧", Type: MediaTypeTV, TMDBID: 4010, Season: intPtr(1), State: "S"}
	// 2) 待定保护（状态 P + [待定] 备注）：重置前必须解除待定锁定。
	mock.subs[402] = &SubscribeRecord{ID: 402, Name: "待定剧", Type: MediaTypeTV, TMDBID: 4020, Season: intPtr(1), State: "P", UserNote: "[待定] 缺集"}
	// 3) 外部暂停（非插件托管）：不得被恢复。
	mock.subs[403] = &SubscribeRecord{ID: 403, Name: "外部暂停剧", Type: MediaTypeTV, TMDBID: 4030, Season: intPtr(1), State: "S"}
	if err := p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["401"] = SubscribeTask{PauseReason: PauseReasonPreAir, PauseSince: float64(now.Unix()), PauseDetail: "未开播"}
		m["402"] = SubscribeTask{State: "P", LockedTotal: 1}
		m["403"] = SubscribeTask{PauseReason: PauseReasonAutoUser, PauseSince: float64(now.Unix()), PauseDetail: "用户规则"}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	resp, err := p.OnPluginDataReset(ctx, pluginsdk.PluginDataResetRequest{
		PluginID: pluginID, StorageNamespace: pluginID, ResetScope: "reset", Reason: "test",
	})
	if err != nil {
		t.Fatalf("OnPluginDataReset returned error: %v", err)
	}
	if !resp.OK || resp.RestoredCount != 2 {
		t.Fatalf("expected 2 restored states, got %+v", resp)
	}
	if mock.subs[401].State != "R" {
		t.Fatalf("pre_air paused subscription must be resumed before reset, got %q", mock.subs[401].State)
	}
	if mock.subs[402].State != "R" {
		t.Fatalf("pending subscription must be released before reset, got %q", mock.subs[402].State)
	}
	if mock.subs[403].State != "S" {
		t.Fatalf("external/auto-user pause must not be resumed by reset hook, got %q", mock.subs[403].State)
	}
	foundAudit := false
	for _, it := range p.store.ReadAuditHistory(ctx) {
		if it.Title == "宿主清空插件数据前恢复" && it.Reason == resp.Message {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("reset hook should record audit entry with restore summary, got %#v", p.store.ReadAuditHistory(ctx))
	}
}

// ---------------- 洗版优先级回滚失败时回退宿主受控回滚 ----------------

func TestRound4RollbackBestVersionFallsBackToHostMutation(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID:              301,
		Name:            "洗版剧",
		Type:            MediaTypeTV,
		TMDBID:          3010,
		Season:          intPtr(1),
		BestVersion:     true,
		EpisodePriority: map[string]int{"1": 200, "2": 200},
	}
	if err := p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["301"] = SubscribeTask{
			PriorityBaseline: &PriorityBaseline{
				EpisodePriorityBaseline: map[string]int{"1": 100, "2": 100},
				ContributedPriority:     200,
				CurrentPriorityBaseline: 100,
			},
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// v1.0.15 严格拒绝 episode_priority 运行态字段，UpdateSubscribe 失败后必须回退宿主受控 rollback。
	mock.updateErr = errors.New("HTTP 422 rejected_fields=[episode_priority]")
	mock.hostMutateOK = true
	p.rollbackBestVersionPriority(ctx, sub, "")
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "301:rollback" {
		t.Fatalf("expected host rollback mutation fallback, got %v", mock.hostMutateCalls)
	}
	if notes := p.store.ReadAuditHistory(ctx); len(notes) == 0 {
		t.Fatal("rollback fallback should record audit entry")
	}
}

// ---------------- 下载清理回退已完成集数（v1.0.15 受保护字段兼容） ----------------

func TestRound4DeletedDownloadRollbackEpisodesFallback(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	// 1) 旧宿主允许 PUT 写 completed_episodes：直接移除受影响集。
	legacy := &SubscribeRecord{
		ID: 501, Name: "旧宿主剧", Type: MediaTypeTV, TMDBID: 5010, Season: intPtr(1),
		State: "R", CompletedEpisodes: []int{1, 2, 3},
	}
	mock.subs[501] = legacy
	p.rollbackDeletedDownloadEpisodes(ctx, legacy, []int{2})
	if got := mock.subs[501].CompletedEpisodes; len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("legacy host completed episodes rollback mismatch: %v", got)
	}
	if len(mock.hostMutateCalls) != 0 {
		t.Fatalf("legacy successful rollback must not call host mutation, got %v", mock.hostMutateCalls)
	}

	// 2) Neo v1.0.15 拒绝 completed_episodes（422）：回退宿主受控洗版回滚并记录审计。
	strict := &SubscribeRecord{
		ID: 502, Name: "新宿主剧", Type: MediaTypeTV, TMDBID: 5020, Season: intPtr(1),
		State: "R", CompletedEpisodes: []int{1, 2, 3}, BestVersion: true,
	}
	mock.subs[502] = strict
	mock.updateErr = errors.New("HTTP 422 rejected_fields=[completed_episodes]")
	mock.hostMutateOK = true
	p.rollbackDeletedDownloadEpisodes(ctx, strict, []int{2})
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "502:rollback" {
		t.Fatalf("strict host must fallback to controlled rollback mutation, got %v", mock.hostMutateCalls)
	}
	found := false
	for _, it := range p.store.ReadAuditHistory(ctx) {
		if it.Action == "回退已完成集数(宿主受控回滚)" && strings.Contains(it.Reason, "completed_episodes") {
			found = true
		}
	}
	if !found {
		t.Fatalf("rollback fallback should record audit, got %#v", p.store.ReadAuditHistory(ctx))
	}

	// 3) 宿主回滚同样失败：记录失败审计但不 panic。
	mock.updateErr = errors.New("HTTP 422 rejected_fields=[completed_episodes]")
	mock.hostMutateOK = false
	p.rollbackDeletedDownloadEpisodes(ctx, strict, []int{3})
	failed := false
	for _, it := range p.store.ReadAuditHistory(ctx) {
		if it.Action == "回退已完成集数失败" {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("failed rollback should record failure audit, got %#v", p.store.ReadAuditHistory(ctx))
	}

	// 4) 电影订阅：空 completed_episodes 回退 + 宿主回滚 eps 传空（整部）。
	mock.updateErr = nil
	mock.hostMutateOK = false
	movie := &SubscribeRecord{
		ID: 503, Name: "电影", Type: MediaTypeMovie, TMDBID: 5030,
		State: "R", CompletedEpisodes: []int{0},
	}
	mock.subs[503] = movie
	p.rollbackDeletedDownloadEpisodes(ctx, movie, nil)
	if got := mock.subs[503].CompletedEpisodes; len(got) != 0 {
		t.Fatalf("movie completed episodes should be cleared, got %v", got)
	}
}
