package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// newUnixBridgeHostClient 启动本地 Unix Socket HTTP 服务并返回指向它的真实 pluginsdk.HostClient，
// 用于按宿主真实 wire JSON/Header 契约测试桥调用（不支持 Unix Socket 的环境自动跳过）。
func newUnixBridgeHostClient(t *testing.T, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	dir, err := os.MkdirTemp("", "saehc")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Skipf("当前环境不支持 Unix Socket: %v", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.RemoveAll(dir)
	})
	return pluginsdk.NewHostClient(sock, "test-token")
}

func TestBridge603BestVersionTimeoutDaysTriStateAndProtectedKeys(t *testing.T) {
	cases := []struct {
		name        string
		patch       map[string]any
		wantPtr     bool
		wantDays    int
		wantJSONHas string
		wantJSONNo  string
	}{
		{
			name:        "zero_unlimited",
			patch:       map[string]any{"best_version_timeout_days": 0},
			wantPtr:     true,
			wantDays:    0,
			wantJSONHas: `"best_version_timeout_days":0`,
		},
		{
			name:        "positive_days",
			patch:       map[string]any{"best_version_timeout_days": "14"},
			wantPtr:     true,
			wantDays:    14,
			wantJSONHas: `"best_version_timeout_days":14`,
		},
		{
			name:        "nil_clear_to_inherit",
			patch:       map[string]any{"best_version_timeout_days": nil},
			wantPtr:     false,
			wantJSONHas: `"best_version_timeout_days_set":true`,
			wantJSONNo:  `"best_version_timeout_days":`,
		},
		{
			name:        "explicit_set_flag_clear",
			patch:       map[string]any{"best_version_timeout_days_set": true},
			wantPtr:     false,
			wantJSONHas: `"best_version_timeout_days_set":true`,
			wantJSONNo:  `"best_version_timeout_days":`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, supported, unsupported := updateSubscribeRequestFromPatch(42, tc.patch)
			if supported != 1 || len(unsupported) != 0 {
				t.Fatalf("expected 1 supported field and no unsupported fallback, got supported=%d unsupported=%v", supported, unsupported)
			}
			if !req.BestVersionTimeoutDaysSet {
				t.Fatal("BestVersionTimeoutDaysSet must be true")
			}
			if tc.wantPtr {
				if req.BestVersionTimeoutDays == nil || *req.BestVersionTimeoutDays != tc.wantDays {
					t.Fatalf("unexpected timeout ptr: %+v", req.BestVersionTimeoutDays)
				}
			} else if req.BestVersionTimeoutDays != nil {
				t.Fatalf("expected nil timeout ptr for clear-to-inherit, got %v", *req.BestVersionTimeoutDays)
			}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			js := string(raw)
			if !strings.Contains(js, tc.wantJSONHas) {
				t.Fatalf("JSON %s missing %s", js, tc.wantJSONHas)
			}
			if tc.wantJSONNo != "" && strings.Contains(js, tc.wantJSONNo) {
				t.Fatalf("JSON %s must not contain %s", js, tc.wantJSONNo)
			}
		})
	}

	// #603 保护字段绝不进入 UpdateSubscribeRequest JSON。
	req, supported, unsupported := updateSubscribeRequestFromPatch(7, map[string]any{
		"archive_reason":            "best_version_timeout",
		"note":                      map[string]any{"best_version_started_at": 123},
		"current_priority":          100,
		"episode_priority":          map[string]int{"1": 80},
		"best_version_started_at":   123,
		"best_version_paused_at":    456,
		"best_version_timeout_days": 5,
	})
	if supported != 1 || len(unsupported) != 6 {
		t.Fatalf("protected fields must stay unsupported, got supported=%d unsupported=%v", supported, unsupported)
	}
	raw, _ := json.Marshal(req)
	for _, banned := range []string{"archive_reason", "note", "current_priority", "episode_priority", "best_version_started_at", "best_version_paused_at"} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("protected field %q leaked into bridge request JSON: %s", banned, string(raw))
		}
	}

	// AddSubscribe 0 与 nil 的区分。
	addZero, ok := addSubscribeRequestFromPayload(map[string]any{"name": "测试剧", "type": MediaTypeTV, "best_version_timeout_days": 0})
	if !ok || addZero.BestVersionTimeoutDays == nil || *addZero.BestVersionTimeoutDays != 0 {
		t.Fatalf("AddSubscribe best_version_timeout_days=0 must map non-nil pointer: %+v ok=%v", addZero.BestVersionTimeoutDays, ok)
	}
	addNil, ok := addSubscribeRequestFromPayload(map[string]any{"name": "测试剧", "type": MediaTypeTV, "best_version_timeout_days": nil})
	if !ok || addNil.BestVersionTimeoutDays != nil {
		t.Fatalf("AddSubscribe nil timeout must inherit (nil ptr), got %+v", addNil.BestVersionTimeoutDays)
	}

	// 读取侧透传 BestVersionTimeoutDays / ArchiveReason。
	days := 21
	rec := subscribeRecordFromHostItem(pluginsdk.SubscribeItem{ID: 9, Name: "A", Type: MediaTypeTV, BestVersionTimeoutDays: &days})
	if rec.BestVersionTimeoutDays == nil || *rec.BestVersionTimeoutDays != 21 {
		t.Fatalf("subscribeRecordFromHostItem lost BestVersionTimeoutDays: %+v", rec)
	}
	days = 99
	if rec.BestVersionTimeoutDays == nil || *rec.BestVersionTimeoutDays != 21 {
		t.Fatal("BestVersionTimeoutDays must be deep-copied")
	}
	d21 := 21
	hist := subscribeRecordsFromHistoryItems([]pluginsdk.SubscribeHistoryItem{{
		ID: 1, Name: "A", Type: MediaTypeTV, BestVersionTimeoutDays: &d21, ArchiveReason: "best_version_timeout",
	}}, MediaTypeTV)
	if len(hist) != 1 || hist[0].ArchiveReason != "best_version_timeout" || hist[0].BestVersionTimeoutDays == nil || *hist[0].BestVersionTimeoutDays != 21 {
		t.Fatalf("history mapping lost timeout/archive_reason: %+v", hist)
	}
}

func TestBridge603MPClientUpdateAndCreateOverHostBridge(t *testing.T) {
	var mu sync.Mutex
	var updateBodies []map[string]any
	var createBodies []map[string]any

	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/subscribes/55", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// 模拟宿主 handleHostUpdateSubscribe 的保护字段 422 行为（非静默剥离）。
		for _, banned := range []string{"archive_reason", "note", "current_priority", "username", "completed_episodes"} {
			if _, ok := body[banned]; ok {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"success":false,"message":"受保护字段禁止修改"}`))
				return
			}
		}
		mu.Lock()
		updateBodies = append(updateBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	mux.HandleFunc("/host/v1/subscribes", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		createBodies = append(createBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"subscribe_id":901,"message":"ok"}`))
	})

	hc := newUnixBridgeHostClient(t, mux)
	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	ctx := context.Background()

	for _, patch := range []map[string]any{
		{"best_version_timeout_days": nil},
		{"best_version_timeout_days": 0},
		{"best_version_timeout_days": 30},
	} {
		if err := mp.UpdateSubscribe(ctx, 55, patch); err != nil {
			t.Fatalf("UpdateSubscribe(%v) must succeed via host bridge without REST fallback: %v", patch, err)
		}
	}
	if len(updateBodies) != 3 {
		t.Fatalf("expected 3 bridge PUT requests, got %d", len(updateBodies))
	}
	if _, hasDays := updateBodies[0]["best_version_timeout_days"]; hasDays || updateBodies[0]["best_version_timeout_days_set"] != true {
		t.Fatalf("clear-to-inherit wire body wrong: %v", updateBodies[0])
	}
	if v, ok := updateBodies[1]["best_version_timeout_days"].(float64); !ok || v != 0 || updateBodies[1]["best_version_timeout_days_set"] != true {
		t.Fatalf("days=0 wire body wrong: %v", updateBodies[1])
	}
	if v, ok := updateBodies[2]["best_version_timeout_days"].(float64); !ok || v != 30 {
		t.Fatalf("days=30 wire body wrong: %v", updateBodies[2])
	}

	id, err := mp.CreateSubscribe(ctx, map[string]any{"name": "洗版剧", "type": MediaTypeTV, "best_version_timeout_days": 7})
	if err != nil || id != 901 {
		t.Fatalf("CreateSubscribe via bridge failed: id=%d err=%v", id, err)
	}
	if len(createBodies) != 1 || createBodies[0]["best_version_timeout_days"].(float64) != 7 || createBodies[0]["skip_intercept"] != true {
		t.Fatalf("unexpected create wire body: %v", createBodies)
	}
}

func TestBridge603CompletionCheckBestVersionTimeoutBypass(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.cfg.CompletionGuardMode = "strict"
	p.cfg.VolatilityEnabled = false
	season := 1
	base := pluginsdk.SubscribeCompletionCheckRequest{
		Subscribe: pluginsdk.SubscribeLifecycleEventData{
			SubscribeID: 88, Name: "连载剧", Type: MediaTypeTV, Season: &season, TotalEpisode: intPtr(12),
		},
		MediaInfo:    &pluginsdk.SubscribeCompletionMediaSummary{MediaType: MediaTypeTV, SeriesStatus: "Returning Series"},
		TotalEpisode: 12,
	}

	normal := base
	normal.Trigger = "ingest"
	resp, err := p.OnSubscribeCompletionCheck(context.Background(), normal)
	if err != nil || !resp.Cancel {
		t.Fatalf("normal ingest completion for returning series must still be vetoed: resp=%+v err=%v", resp, err)
	}

	for _, trig := range []string{archiveReasonBestVersionTimeout, "best_version_top_tier"} {
		req := base
		req.Trigger = trig
		resp, err := p.OnSubscribeCompletionCheck(context.Background(), req)
		if err != nil || resp.Cancel {
			t.Fatalf("trigger %q must pass without SAE guard veto, got resp=%+v err=%v", trig, resp, err)
		}
	}
}

func TestBridge603DisappearedTimeoutArchiveCleansWithoutRecreate(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.BestVersionType = "tv"
	p.cfg.Notify = false

	runCase := func(id int64, payload map[string]any) {
		t.Helper()
		season := 1
		sub := &SubscribeRecord{
			ID: id, Name: "洗版剧集", Type: MediaTypeTV, TMDBID: 8000 + int(id), Season: &season,
			State: "R", BestVersion: false, BestVersionTimeoutDays: intPtr(30),
			Date: "2026-12-01 00:00:00",
		}
		mock.mediaInfos[id] = &MediaInfo{Type: MediaTypeTV, TMDBID: sub.TMDBID, Title: sub.Name, TMDBFound: true}
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			m[strconv.FormatInt(id, 10)] = SubscribeTask{
				BestVersionAnchor: float64(now.Add(-40 * 24 * time.Hour).Unix()),
			}
			return true
		})
		payload["subscribe_id"] = id
		payload["type"] = MediaTypeTV
		payload["season"] = 1
		p.handleSubscribeLifecycleEvent(ctx, "complete", payload)
		p.handleDisappearedSubscribes(ctx, p.cfg,
			map[int64]subWatchSnapshot{id: {ID: id, State: "R", Sub: sub}},
			map[int64]*SubscribeRecord{})
	}

	runCase(77, map[string]any{"name": "洗版剧集", "tmdbid": 8077, "archive_reason": "best_version_timeout"})
	if _, ok := p.store.GetSubscribeTask(ctx, 77); ok {
		t.Fatal("timeout archived sub task (incl. BestVersionAnchor) must be cleared")
	}
	if snaps := p.store.ReadSnapshots(ctx); len(snaps) != 0 {
		t.Fatalf("timeout archive must NOT write completion snapshot, got %d", len(snaps))
	}
	if len(mock.createdPayloads) != 0 {
		t.Fatalf("timeout archive must NOT trigger startBestVersionOnComplete re-create, got %v", mock.createdPayloads)
	}
	if markers := p.store.ReadSubscribeEventMarkers(ctx); len(markers) != 0 {
		t.Fatalf("consumed marker must be removed, got %v", markers)
	}

	// 对照组：普通完结归档仍写完成快照并启动洗版。
	runCase(78, map[string]any{"name": "洗版剧集", "tmdbid": 8078})
	if len(mock.createdPayloads) != 1 {
		t.Fatalf("normal complete archive should still trigger best-version creation, got %d", len(mock.createdPayloads))
	}
	if snaps := p.store.ReadSnapshots(ctx); len(snaps) != 1 {
		t.Fatalf("normal complete archive should save completion snapshot, got %d", len(snaps))
	}
}

func TestBridge603EventRecordAndFallbackHistoryTimeoutReason(t *testing.T) {
	rec := subscribeRecordFromEventPayload(map[string]any{
		"tmdbid": 100, "archive_reason": "best_version_timeout", "best_version_timeout_days": 0,
	}, 12)
	if rec.ArchiveReason != "best_version_timeout" || rec.BestVersionTimeoutDays == nil || *rec.BestVersionTimeoutDays != 0 {
		t.Fatalf("event payload timeout fields not parsed: %+v", rec)
	}

	// 无事件 marker 回退路径：历史记录 ArchiveReason == best_version_timeout 时也不写快照/不重建洗版。
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.BestVersionType = "tv"
	p.cfg.Notify = false
	season := 1
	sub := &SubscribeRecord{ID: 91, Name: "回退剧", Type: MediaTypeTV, TMDBID: 9100, Season: &season, Date: "2026-12-20 00:00:00"}
	histRecs := subscribeRecordsFromHistoryItems([]pluginsdk.SubscribeHistoryItem{{
		ID: 555, Name: "回退剧", Type: MediaTypeTV, TMDBID: 9100, Season: 1, Date: "2026-12-30 11:00:00", ArchiveReason: "best_version_timeout",
	}}, MediaTypeTV)
	if len(histRecs) != 1 || !subscribeCompletedByHistory(sub, histRecs[0]) {
		t.Fatalf("fallback history item should match completed sub: %+v", histRecs)
	}
	mock.subHistory = histRecs
	mock.mediaInfos[sub.ID] = &MediaInfo{Type: MediaTypeTV, TMDBID: sub.TMDBID, Title: sub.Name, TMDBFound: true}
	p.handleDisappearedSubscribes(ctx, p.cfg,
		map[int64]subWatchSnapshot{sub.ID: {ID: sub.ID, State: "R", Sub: sub}},
		map[int64]*SubscribeRecord{})
	if len(mock.createdPayloads) != 0 || len(p.store.ReadSnapshots(ctx)) != 0 {
		t.Fatalf("fallback timeout archive must not snapshot or recreate best-version: created=%d snaps=%d", len(mock.createdPayloads), len(p.store.ReadSnapshots(ctx)))
	}
}

func TestBridgeConfigCASRetriesAndMergesLatestHostMap(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.cfg = DefaultConfig()
	p.cfg.Enabled = true
	p.cfg.Notify = true

	var mu sync.Mutex
	rev := uint64(10)
	hostCfg := map[string]any{
		"enabled":                   true,
		"notify":                    true,
		"external_unmodeled_key":    "preserve-me",
		"recognition_guard_enabled": true, // retired key must be cleaned
	}
	var ifMatchSeen []string

	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("X-Config-Revision", strconv.FormatUint(rev, 10))
			w.Header().Set("ETag", `"cfg-`+strconv.FormatUint(rev, 10)+`"`)
			_ = json.NewEncoder(w).Encode(hostCfg)
		case http.MethodPut:
			ifMatchSeen = append(ifMatchSeen, r.Header.Get("If-Match"))
			// 模拟第一次 PUT 前外部路径刚写入新配置，导致 If-Match 过期触发 412。
			if len(ifMatchSeen) == 1 {
				rev = 11
				hostCfg["external_concurrent_key"] = "external-write"
				w.Header().Set("X-Config-Revision", "11")
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = w.Write([]byte(`{"success":false,"message":"配置版本冲突","current_revision":"11"}`))
				return
			}
			cond := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
			if cond != strconv.FormatUint(rev, 10) {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = w.Write([]byte(`{"success":false,"message":"配置版本冲突"}`))
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for k := range hostCfg {
				delete(hostCfg, k)
			}
			for k, v := range body {
				hostCfg[k] = v
			}
			rev++
			w.Header().Set("X-Config-Revision", strconv.FormatUint(rev, 10))
			_, _ = w.Write([]byte(`{"success":true}`))
		}
	})

	p.host = newUnixBridgeHostClient(t, mux)
	err := p.saveConfigMap(context.Background(), map[string]any{"notify": false, "onlyonce": true})
	if err != nil {
		t.Fatalf("saveConfigMap with CAS conflict retry failed: %v", err)
	}
	if len(ifMatchSeen) != 2 || ifMatchSeen[0] != "10" || ifMatchSeen[1] != "11" {
		t.Fatalf("expected CAS attempts with If-Match 10 then 11, got %v", ifMatchSeen)
	}
	if hostCfg["external_unmodeled_key"] != "preserve-me" || hostCfg["external_concurrent_key"] != "external-write" {
		t.Fatalf("CAS merge lost unmodeled or concurrent keys: %v", hostCfg)
	}
	if _, exists := hostCfg["recognition_guard_enabled"]; exists {
		t.Fatalf("retired config key must be removed: %v", hostCfg)
	}
	if hostCfg["notify"] != false || hostCfg["enabled"] != true || hostCfg["onlyonce"] != false {
		t.Fatalf("merged modeled values wrong: notify=%v enabled=%v onlyonce=%v", hostCfg["notify"], hostCfg["enabled"], hostCfg["onlyonce"])
	}
	if p.currentConfig().Notify || p.currentConfig().OnlyOnce {
		t.Fatalf("in-memory config should have notify=false and one-shot onlyonce consumed, got %+v", p.currentConfig().OnlyOnce)
	}
}

func TestBridgeConfigMissingRevisionRefusesUnconditionalWrite(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.cfg = DefaultConfig()

	putCount := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": false, "custom_ext": 123})
			return
		}
		putCount++
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	p.host = newUnixBridgeHostClient(t, mux)
	if err := p.saveConfigMap(context.Background(), map[string]any{"notify": false}); err == nil {
		t.Fatal("missing revision must fail closed without non-CAS write")
	}
	if putCount != 0 {
		t.Fatalf("must never issue unconditional PUT when revision is missing, got %d PUTs", putCount)
	}
}

func TestBridgeConfigCASRejectsStatusDoesNotFallback(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.cfg = DefaultConfig()

	putCount := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Config-Revision", "7")
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": false})
			return
		}
		putCount++
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte(`{"success":false,"message":"method not allowed"}`))
	})
	p.host = newUnixBridgeHostClient(t, mux)
	if err := p.saveConfigMap(context.Background(), map[string]any{"notify": false}); err == nil {
		t.Fatal("405 from CAS write must surface error without unconditional overwrite")
	}
	if putCount != 1 {
		t.Fatalf("expected exactly 1 CAS PUT attempt and no non-CAS fallback PUT, got %d", putCount)
	}
}

func TestBridgePerSubHookTTLFallback(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.markRefreshHookSub(101, now)
	p.markSelectionHookSub(202, now)
	if !p.isRefreshHookSubRecent(101, now.Add(time.Minute)) || p.isRefreshHookSubRecent(102, now.Add(time.Minute)) {
		t.Fatal("refresh hook recency must be per-subscribe")
	}
	if !p.isSelectionHookSubRecent(202, now.Add(time.Minute)) || p.isSelectionHookSubRecent(201, now.Add(time.Minute)) {
		t.Fatal("selection hook recency must be per-subscribe")
	}
	if p.isRefreshHookSubRecent(101, now.Add(refreshHookSubTTL+time.Minute)) {
		t.Fatal("refresh hook recency must expire after TTL to restore polling fallback")
	}
	if p.isSelectionHookSubRecent(202, now.Add(selectionHookSubTTL+time.Minute)) {
		t.Fatal("selection hook recency must expire after TTL to restore polling fallback")
	}
}

type convertBridgeSpyAPI struct {
	*mockHostAPI
	mu          sync.Mutex
	patches     []map[string]any
	rollbacks   int
	archivedIFs []bool
}

func (s *convertBridgeSpyAPI) UpdateSubscribe(ctx context.Context, id int64, patch map[string]any) error {
	s.mu.Lock()
	cp := make(map[string]any, len(patch))
	for k, v := range patch {
		cp[k] = v
	}
	s.patches = append(s.patches, cp)
	s.mu.Unlock()
	return s.mockHostAPI.UpdateSubscribe(ctx, id, patch)
}

func (s *convertBridgeSpyAPI) HostMutateBestVersion(_ context.Context, _ int64, action string, _ []int, archiveIfComplete bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if action == "rollback" {
		s.rollbacks++
	}
	s.archivedIFs = append(s.archivedIFs, archiveIfComplete)
	return true, nil
}

func TestBridgeConvertEpisodeToFullDoesNotSendProtectedCurrentPriority(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.BestVersionEpisodeToFull = true
	p.cfg.Notify = false

	sub := &SubscribeRecord{
		ID: 64, Name: "分集洗版剧", Type: MediaTypeTV, TMDBID: 6400, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 2, BestVersion: true, BestVersionFull: false,
		CurrentPriority: 50, EpisodePriority: map[string]int{"1": 80, "2": 80},
		CompletedEpisodes: []int{1, 2}, State: "R",
	}
	mock.subs[sub.ID] = sub
	mock.mediaExists[sub.ID] = []int{1, 2}
	mock.mediaInfos[sub.ID] = &MediaInfo{Type: MediaTypeTV, TMDBID: 6400, Title: sub.Name, TMDBFound: true}
	mock.downloadHistory = []DownloadHistoryRow{
		{TMDBID: 6400, Type: MediaTypeTV, Seasons: "S01", Date: "2026-12-01 00:00:00", TorrentName: "Show.S01E01.1080p"},
		{TMDBID: 6400, Type: MediaTypeTV, Seasons: "S01", Date: "2026-12-02 00:00:00", TorrentName: "Show.S01E02.1080p"},
	}
	spy := &convertBridgeSpyAPI{mockHostAPI: mock}
	p.api = spy

	if !p.convertEpisodeBestVersionToFullIfReady(ctx, p.cfg, sub, "unit-test") {
		t.Fatal("expected conversion to succeed without protected current_priority patch")
	}
	if len(spy.patches) != 1 {
		t.Fatalf("expected 1 UpdateSubscribe call, got %d", len(spy.patches))
	}
	if _, exists := spy.patches[0]["current_priority"]; exists {
		t.Fatalf("patch must not contain protected current_priority: %v", spy.patches[0])
	}
	if spy.rollbacks != 1 {
		t.Fatalf("expected 1 controlled rollback to zero multi-history baseline, got %d", spy.rollbacks)
	}
	for _, aif := range spy.archivedIFs {
		if aif {
			t.Fatal("converter must never request archive_if_complete=true")
		}
	}
	if sub.CurrentPriority != 0 {
		t.Fatalf("expected baseline priority zeroed in memory, got %d", sub.CurrentPriority)
	}
}
