package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCleanupPartialFailureRestoresRemainingSnapshot(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, mock := newTestPlugin(now)
	mock.failDeleteTransferDest = true
	ctx := context.Background()

	key := "themoviedb|600|S01|normal|1,2"
	snap := CleanupSnapshot{
		MediaSource:    "themoviedb",
		MediaID:        "600",
		Type:           MediaTypeTV,
		Season:         "S01",
		Scene:          "normal",
		TargetEpisodes: []int{1, 2},
		Time:           float64(now.Unix()),
		Histories: []TransferHistoryEntry{
			{ID: 1, Episodes: "E01", Dest: "/lib/e1.mkv", Src: "/src/e1.mkv"},
			{ID: 2, Episodes: "E02", Dest: "/lib/e2.mkv", Src: "/src/e2.mkv"},
		},
	}
	if err := p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m[key] = snap
		return true
	}); err != nil {
		t.Fatal(err)
	}

	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 600, MediaTypeTV, intPtr(1), intPtr(1), "/lib/e1.mkv")

	got := p.store.ReadCleanupHistories(ctx)[key]
	if len(got.Histories) != 2 {
		t.Fatalf("expected remaining and failed histories to be preserved, got %d", len(got.Histories))
	}
	seen := map[int64]bool{}
	for _, h := range got.Histories {
		seen[h.ID] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("expected history IDs 1 and 2, got %+v", got.Histories)
	}
}

func TestListAllSubscribesFiltersNilEntries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[null, {"id": 1, "name": "Show", "type": "电视剧"}, null]`))
	}))
	defer srv.Close()

	cli := NewMPClient(nil, func() Config {
		return Config{MPAPIURL: srv.URL, MPAPIToken: "test-token"}
	})
	cli.allowLegacyREST = true
	subs, err := cli.ListAllSubscribes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0] == nil || subs[0].ID != 1 {
		t.Fatalf("expected single non-nil subscribe, got %+v", subs)
	}
}

func TestSaveConfigMapConsumesOneShotFlags(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()

	if err := p.saveConfigMap(ctx, map[string]any{"enabled": true, "reset_task": true, "onlyonce": true}); err != nil {
		t.Fatal(err)
	}
	cfg := p.currentConfig()
	if cfg.ResetTask || cfg.OnlyOnce {
		t.Fatalf("one-shot flags must not remain true after save: %+v", cfg)
	}
}
