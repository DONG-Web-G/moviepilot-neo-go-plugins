package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestHostRateLimitDoesNotFallbackToDirect(t *testing.T) {
	host, mock := newMockHostClient(t)
	p := NewPlugin()
	hs := &hostSiteInfo{ID: 7, HasCookie: true}
	mock.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return http.StatusTooManyRequests, map[string]any{"success": false, "message": "站点访问频率过快", "retry_after": 1}
	}

	var directHits atomic.Int32
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		_, _ = w.Write([]byte("not a torrent"))
	}))
	defer direct.Close()

	_, _, err := p.downloadTorrentForCandidate(
		context.Background(), direct.Client(), host, hs,
		direct.URL+"/download.torrent", "", false, "", "", strings.Repeat("a", 40), "",
	)
	if err == nil {
		t.Fatal("expected host rate limit error")
	}
	if !strings.Contains(err.Error(), "限流") {
		t.Fatalf("error should mention rate limit: %v", err)
	}
	if directHits.Load() != 0 {
		t.Fatalf("direct fallback must not bypass host rate limit, direct hits=%d", directHits.Load())
	}
}

func TestWaitHostSiteRateHonorsRateLimitCooldown(t *testing.T) {
	p := NewPlugin()
	p.noteHostRateLimited(9, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := p.waitHostSiteRate(ctx, &hostSiteInfo{ID: 9})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cooldown wait should be canceled by ctx deadline, got %v", err)
	}
}
