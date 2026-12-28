package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// failingKV wraps MemoryKV to inject read/write failures for resilience tests.
type failingKV struct {
	*MemoryKV
	failGet    bool
	failSetKey string
}

func (f *failingKV) KVGet(ctx context.Context, key string, dst any) (bool, error) {
	if f.failGet {
		return false, errors.New("kv get failed")
	}
	return f.MemoryKV.KVGet(ctx, key, dst)
}

func (f *failingKV) KVSet(ctx context.Context, key string, value any) error {
	if f.failSetKey != "" && f.failSetKey == key {
		return errors.New("kv set failed")
	}
	return f.MemoryKV.KVSet(ctx, key, value)
}

func parseActionEnvelope(t *testing.T, resp *pluginsdk.ActionResponse) (bool, string) {
	t.Helper()
	if resp == nil {
		t.Fatal("nil action response")
	}
	var env struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("invalid action response body: %v (%s)", err, string(resp.Body))
	}
	return env.Success, env.Message
}

func TestRound10KVReadErrorDoesNotWipeBuckets(t *testing.T) {
	ctx := context.Background()
	fkv := &failingKV{MemoryKV: NewMemoryKV()}
	s := NewTaskStore(fkv)

	if err := s.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["1"] = SubscribeTask{Name: "keep"}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return append(list, CompletionSnapshot{MediaID: "keep"}), true
	}); err != nil {
		t.Fatal(err)
	}
	s.AppendAuditHistory(ctx, AuditHistoryItem{Title: "keep"})

	fkv.failGet = true
	if err := s.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["2"] = SubscribeTask{Name: "should-not-persist"}
		return true
	}); err == nil {
		t.Fatal("expected UpdateSubscribes to return KV read error")
	}
	if err := s.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return append(list, CompletionSnapshot{MediaID: "should-not-persist"}), true
	}); err == nil {
		t.Fatal("expected UpdateSnapshots to return KV read error")
	}
	s.AppendAuditHistory(ctx, AuditHistoryItem{Title: "should-not-wipe"})
	fkv.failGet = false

	if subs := s.ReadSubscribes(ctx); len(subs) != 1 || subs["1"].Name != "keep" {
		t.Fatalf("subscribes bucket was corrupted on read error: %#v", subs)
	}
	if snaps := s.ReadSnapshots(ctx); len(snaps) != 1 || snaps[0].MediaID != "keep" {
		t.Fatalf("snapshots bucket was corrupted on read error: %#v", snaps)
	}
	if hist := s.ReadAuditHistory(ctx); len(hist) != 1 || hist[0].Title != "keep" {
		t.Fatalf("audit history was corrupted on read error: %#v", hist)
	}
}

func TestRound10ResetPropagatesKVWriteError(t *testing.T) {
	ctx := context.Background()
	fkv := &failingKV{MemoryKV: NewMemoryKV(), failSetKey: kvTorrents}
	s := NewTaskStore(fkv)
	if err := s.ResetAllDomainBuckets(ctx); err == nil {
		t.Fatal("expected ResetAllDomainBuckets to report KV write error")
	}
}

func TestRound10MetaCheckConsumesCompleteMarkerWithoutWatcher(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.cfg.NewSubWatchInterval = 0
	p.cfg.BestVersionType = "no"
	ctx := context.Background()

	p.recordSubscribeEventMarker(ctx, SubscribeEventMarker{
		ID:    701,
		Event: "complete",
		Sub: &SubscribeRecord{
			ID:           701,
			Name:         "完结剧",
			Type:         MediaTypeTV,
			TMDBID:       7010,
			Season:       intPtr(1),
			TotalEpisode: 12,
		},
		At: now.Unix(),
	})
	if _, err := p.runMetaCheck(ctx); err != nil {
		t.Fatal(err)
	}
	if snaps := p.store.ReadSnapshots(ctx); len(snaps) != 1 {
		t.Fatalf("expected completion snapshot created by meta check, got %#v", snaps)
	}
	if markers := p.store.ReadSubscribeEventMarkers(ctx); len(markers) != 0 {
		t.Fatalf("expected complete marker consumed, got %#v", markers)
	}
}

func TestRound10SubscribeCompletePayloadMatchesHostDTO(t *testing.T) {
	rec := subscribeRecordFromEventPayload(map[string]any{
		"subscribe_id":           float64(88),
		"name":                   "某剧",
		"year":                   "2026",
		"type":                   "电视剧",
		"media_source":           "tvdb",
		"mediaid":                "12345",
		"season":                 float64(0),
		"manual_total_episode":   true,
		"hold_for_best_version":  true,
		"replace_old_on_upgrade": true,
		"downloader":             "qb",
		"media_category":         "anime",
		"target_storage":         "local",
	}, 88)
	if rec == nil {
		t.Fatal("expected parsed record")
	}
	if rec.MediaID != "12345" {
		t.Fatalf("mediaid was not mapped: %#v", rec)
	}
	if rec.Season == nil || *rec.Season != 0 {
		t.Fatalf("season 0 must be preserved, got %#v", rec.Season)
	}
	if !rec.ManualTotalEpisode || !rec.HoldForBestVersion || !rec.ReplaceOldOnUpgrade {
		t.Fatalf("boolean flags lost: %#v", rec)
	}
	if rec.Downloader != "qb" || rec.MediaCategory != "anime" || rec.TargetStorage != "local" {
		t.Fatalf("summary fields lost: %#v", rec)
	}
}

func TestRound10BestVersionInheritsSearchFilters(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.BestVersionType = "all"
	sub := &SubscribeRecord{
		ID:            1,
		Name:          "某剧",
		Type:          MediaTypeTV,
		TMDBID:        100,
		Season:        intPtr(1),
		Include:       "中字",
		Exclude:       "TS",
		Quality:       "WEB-DL",
		Resolution:    "2160p",
		Effect:        "HDR",
		Keyword:       "keyword",
		CustomWords:   "custom",
		SearchIMDBID:  true,
		MediaCategory: "anime",
		EpisodeOffset: "1",
		Downloader:    "qb",
	}
	p.startBestVersionOnComplete(context.Background(), p.cfg, sub, &MediaInfo{Type: MediaTypeTV, TMDBID: 100, Title: "某剧"})
	if len(mock.createdPayloads) != 1 {
		t.Fatalf("expected one created best-version subscription, got %d", len(mock.createdPayloads))
	}
	got := mock.createdPayloads[0]
	want := map[string]any{
		"keyword":        "keyword",
		"downloader":     "qb",
		"include":        "中字",
		"exclude":        "TS",
		"quality":        "WEB-DL",
		"resolution":     "2160p",
		"effect":         "HDR",
		"custom_words":   "custom",
		"search_imdbid":  true,
		"media_category": "anime",
		"episode_offset": "1",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("best-version payload[%s] = %#v, want %#v", k, got[k], v)
		}
	}
}

func TestRound10VerifyRebuildSkipsWhenFullBestVersionDeleteFails(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	eps := make([]TMDBEpisode, 4)
	for i := 0; i < 4; i++ {
		eps[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-12-01"}
	}
	mock.tmdbEpisodes["777:1:"] = eps
	mock.subs[900] = &SubscribeRecord{
		ID: 900, Name: "连载剧", Type: MediaTypeTV, TMDBID: 777, Season: intPtr(1),
		BestVersion: true, BestVersionFull: true, TotalEpisode: 2, State: "R",
	}
	if err := p.store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return append(list, CompletionSnapshot{
			MediaSource: "themoviedb", MediaID: "777", Season: intPtr(1),
			TotalAtCompletion: 2, CompletedAt: float64(now.Unix()),
			SubscribeConfig: map[string]any{"name": "连载剧", "type": MediaTypeTV},
		}), true
	}); err != nil {
		t.Fatal(err)
	}
	mock.deleteErr = errors.New("delete rejected")
	_, rebuilt := p.runCompletionVerifyAll(ctx, p.cfg)
	if rebuilt != 0 {
		t.Fatalf("must not rebuild when old full best-version delete fails, rebuilt=%d", rebuilt)
	}
	if len(mock.subs) != 1 || mock.subs[900] == nil {
		t.Fatalf("existing full best-version must be preserved, got %#v", mock.subs)
	}
	if len(mock.createdPayloads) != 0 {
		t.Fatalf("must not create duplicate subscription, got %#v", mock.createdPayloads)
	}
	if len(p.store.ReadSnapshots(ctx)) != 1 {
		t.Fatal("snapshot must be kept for retry")
	}
}

func TestRound10GetSubscribeParsesEnvelopeAndRaw(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/subscribe/42":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":42,"name":"Envelope Show","type":"电视剧","state":"R","tmdbid":99,"season":1}}`))
		case "/api/v1/subscribe/43":
			_, _ = w.Write([]byte(`{"id":43,"name":"Raw Show","type":"电影","state":"R","tmdbid":98}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.MPAPIURL = srv.URL
	cfg.MPAPIToken = "test-token"
	mp := NewMPClient(nil, func() Config { return cfg })
	mp.allowLegacyREST = true

	got, err := mp.GetSubscribe(context.Background(), 42)
	if err != nil || got == nil || got.ID != 42 || got.Name != "Envelope Show" {
		t.Fatalf("envelope response not parsed: got=%#v err=%v", got, err)
	}
	got, err = mp.GetSubscribe(context.Background(), 43)
	if err != nil || got == nil || got.ID != 43 || got.Name != "Raw Show" {
		t.Fatalf("raw response not parsed: got=%#v err=%v", got, err)
	}
}

func TestRound10ActionFailuresReturnSuccessFalse(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ctx := context.Background()
	p, _ := newTestPlugin(now)

	resp := p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Action: "/toggle",
		Method: http.MethodPost,
		Body:   []byte(`{"keyword":"999"}`),
	})
	if ok, msg := parseActionEnvelope(t, resp); ok || msg == "" {
		t.Fatalf("expected toggle failure envelope, got ok=%v msg=%q", ok, msg)
	}

	fkv := &failingKV{MemoryKV: NewMemoryKV(), failSetKey: kvAuditHistory}
	p.store = NewTaskStore(fkv)
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/clear", Method: http.MethodPost})
	if ok, _ := parseActionEnvelope(t, resp); ok {
		t.Fatal("expected /clear failure when KV write fails")
	}
}
