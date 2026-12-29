package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type tmdbEpisodeCall struct {
	ID     int
	Season *int
}

type fakeHost struct {
	mu sync.Mutex

	// config
	saveErr      error
	saveAttempts int
	saved        []map[string]any

	// subscriptions
	listErr   error
	subs      []pluginsdk.SubscribeItem
	listCalls int

	// search
	searchFn    func(req pluginsdk.MediaSearchRequest) (*pluginsdk.MediaSearchResponse, error)
	searchCalls []pluginsdk.MediaSearchRequest

	// season-aware TMDB match fallback
	matchFn    func(req pluginsdk.TMDBMatchRequest) (*pluginsdk.TMDBMetadataResponse, error)
	matchCalls []pluginsdk.TMDBMatchRequest

	// episodes
	episodesFn   func(tmdbID int, season *int) (*pluginsdk.TMDBTVEpisodesResponse, error)
	episodeCalls []tmdbEpisodeCall

	// metadata
	tmdbMetaFn    func(mediaType string, tmdbID int) (*pluginsdk.TMDBMetadataResponse, error)
	tmdbMetaCalls []int
	doubanFn      func(doubanID, mediaType string) (*pluginsdk.DoubanMetadataResponse, error)
	doubanCalls   []string

	// notify
	sendErr    error
	sendResult *pluginsdk.NotifySendResponse
	sendCalls  []pluginsdk.NotifyMessageRequest
	sent       []pluginsdk.NotifyMessageRequest
}

func newFakeHost() *fakeHost {
	return &fakeHost{}
}

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveAttempts++
	if f.saveErr != nil {
		return f.saveErr
	}
	copied := make(map[string]any, len(cfg))
	for k, v := range cfg {
		copied[k] = v
	}
	f.saved = append(f.saved, copied)
	return nil
}

func (f *fakeHost) ListAllSubscribes(_ context.Context, _ string) ([]pluginsdk.SubscribeItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]pluginsdk.SubscribeItem(nil), f.subs...), nil
}

func (f *fakeHost) SearchMedia(_ context.Context, req pluginsdk.MediaSearchRequest) (*pluginsdk.MediaSearchResponse, error) {
	f.mu.Lock()
	f.searchCalls = append(f.searchCalls, req)
	fn := f.searchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return &pluginsdk.MediaSearchResponse{Items: []pluginsdk.MediaCandidate{}}, nil
}

func (f *fakeHost) GetTMDBTVEpisodes(_ context.Context, tmdbID int, season *int) (*pluginsdk.TMDBTVEpisodesResponse, error) {
	f.mu.Lock()
	f.episodeCalls = append(f.episodeCalls, tmdbEpisodeCall{ID: tmdbID, Season: season})
	fn := f.episodesFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tmdbID, season)
	}
	return &pluginsdk.TMDBTVEpisodesResponse{TMDBID: tmdbID}, nil
}

func (f *fakeHost) GetTMDBMetadata(_ context.Context, _ string, tmdbID int, _ string) (*pluginsdk.TMDBMetadataResponse, error) {
	f.mu.Lock()
	f.tmdbMetaCalls = append(f.tmdbMetaCalls, tmdbID)
	fn := f.tmdbMetaFn
	f.mu.Unlock()
	if fn != nil {
		return fn("movie", tmdbID)
	}
	return &pluginsdk.TMDBMetadataResponse{TMDBID: tmdbID}, nil
}

func (f *fakeHost) MatchTMDBMetadata(_ context.Context, req pluginsdk.TMDBMatchRequest) (*pluginsdk.TMDBMetadataResponse, error) {
	f.mu.Lock()
	f.matchCalls = append(f.matchCalls, req)
	fn := f.matchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return &pluginsdk.TMDBMetadataResponse{}, nil
}

func (f *fakeHost) GetDoubanMetadata(_ context.Context, doubanID string, mediaType string) (*pluginsdk.DoubanMetadataResponse, error) {
	f.mu.Lock()
	f.doubanCalls = append(f.doubanCalls, mediaType)
	fn := f.doubanFn
	f.mu.Unlock()
	if fn != nil {
		return fn(doubanID, mediaType)
	}
	return &pluginsdk.DoubanMetadataResponse{DoubanID: doubanID}, nil
}

func (f *fakeHost) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls = append(f.sendCalls, req)
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	if f.sendResult != nil {
		result := *f.sendResult
		return &result, nil
	}
	f.sent = append(f.sent, req)
	return &pluginsdk.NotifySendResponse{Success: true}, nil
}

func (f *fakeHost) sentMessages() []pluginsdk.NotifyMessageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.NotifyMessageRequest(nil), f.sent...)
}

func (f *fakeHost) sendAttempts() []pluginsdk.NotifyMessageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.NotifyMessageRequest(nil), f.sendCalls...)
}

func (f *fakeHost) savedConfigs() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.saved...)
}

func (f *fakeHost) saveAttemptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saveAttempts
}

func (f *fakeHost) listCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeHost) searchRequests() []pluginsdk.MediaSearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.MediaSearchRequest(nil), f.searchCalls...)
}

func (f *fakeHost) matchRequests() []pluginsdk.TMDBMatchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.TMDBMatchRequest(nil), f.matchCalls...)
}

func (f *fakeHost) episodeRequests() []tmdbEpisodeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tmdbEpisodeCall(nil), f.episodeCalls...)
}

func (f *fakeHost) tmdbMetaRequests() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.tmdbMetaCalls...)
}

func (f *fakeHost) doubanRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.doubanCalls...)
}

func intPtr(v int) *int { return &v }

func fixedNow(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

func newTestPlugin(f *fakeHost, now time.Time) *Plugin {
	p := NewPlugin()
	p.host = f
	p.now = fixedNow(now)
	p.loc = time.UTC
	p.onceDelay = 5 * time.Millisecond
	p.randIndex = func(n int) int {
		if n <= 0 {
			return 0
		}
		return 0
	}
	return p
}

func waitFor(t *testing.T, cond func() bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("condition not met within %s", timeout)
	}
}
