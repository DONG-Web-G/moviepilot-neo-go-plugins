package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// stubHostBridge is a minimal Unix-socket host bridge used to exercise real
// HostClient error classification (pluginsdk.IsHostStatus / HTTP status codes)
// for ConvertMediaIdentity. It only serves the metadata endpoints needed here.
type stubHostBridge struct {
	mu       sync.Mutex
	searches []pluginsdk.MediaSearchRequest
	paths    []string
}

func (s *stubHostBridge) searchRequests() []pluginsdk.MediaSearchRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]pluginsdk.MediaSearchRequest(nil), s.searches...)
}

func (s *stubHostBridge) requestPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func (s *stubHostBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.Method+" "+r.URL.RequestURI())
	s.mu.Unlock()

	writeJSON := func(status int, payload any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(payload)
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/host/v1/capabilities":
		writeJSON(http.StatusOK, pluginsdk.HostCapabilitiesResponse{
			CoreVersion: "1.0.17",
			APIVersion:  pluginsdk.CurrentAPIVersion,
			Features: []string{
				pluginsdk.HostFeatureTMDBEpisodeGroup,
				pluginsdk.HostFeatureMetadataReleaseDate,
				pluginsdk.HostFeatureMetadataIdentityConvertSeason,
				pluginsdk.HostFeatureMetadataIdentityConvertDynamic,
			},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/host/v1/metadata/search":
		var req pluginsdk.MediaSearchRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "invalid search payload"})
			return
		}
		s.mu.Lock()
		s.searches = append(s.searches, req)
		s.mu.Unlock()
		switch req.MediaID {
		case "not-found":
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未找到对应元数据条目"})
		case "bad-request":
			writeJSON(http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "元数据查询参数无效"})
		case "unavailable":
			writeJSON(http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "元数据提供者未配置或暂不可用"})
		case "server-error":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "metadata internal error"})
		case "no-match-500":
			// Host v1.0.17: metadata.ErrNoMetadataResult is not mapped by the
			// search bridge and leaks as HTTP 500.
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "所有元数据来源均未返回结果"})
		case "negative-cache-500":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "元数据识别命中负缓存：缓存命中：未匹配到对应影视条目（负缓存剩余 1m0s）"})
		case "wrapped-404":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "所有元数据来源均未返回结果: map[bangumi:Bangumi HTTP 404 (/v0/subjects/500001)]"})
		case "wrapped-not-found":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "所有元数据来源均未返回结果: map[douban:豆瓣双通道均失败 (rexxar: 豆瓣请求失败: HTTP 404; web: 豆瓣条目不存在 (页面不存在 (豆瓣)))]"})
		case "provider-500":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "所有元数据来源均未返回结果: map[douban:豆瓣请求失败: HTTP 500]"})
		case "provider-connection":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: `所有元数据来源均未返回结果: map[tmdb:Get "https://api.example.invalid/v3/search": dial tcp 203.0.113.10:443: connection refused]`})
		case "provider-timeout":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "所有元数据来源均未返回结果: map[tmdb:context deadline exceeded]"})
		case "unsupported":
			// Unstructured 404 looks like an unregistered route to the SDK,
			// which wraps ErrUnsupportedCapability.
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false})
		case "movie-404", "movie-503", "movie-500":
			tmdbID := map[string]int{"movie-404": 404, "movie-503": 503, "movie-500": 500}[req.MediaID]
			writeJSON(http.StatusOK, pluginsdk.MediaSearchResponse{Items: []pluginsdk.MediaCandidate{{
				TMDBID: tmdbID, Type: mediaTypeMovie, Title: "示例电影",
			}}})
		case "ok":
			candidate := pluginsdk.MediaCandidate{TMDBID: 1399, Type: req.Type, Title: "示例"}
			if req.Type == mediaTypeMovie {
				candidate = pluginsdk.MediaCandidate{TMDBID: 603, Type: mediaTypeMovie, Title: "示例电影"}
			}
			writeJSON(http.StatusOK, pluginsdk.MediaSearchResponse{Items: []pluginsdk.MediaCandidate{candidate}})
		default:
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未找到对应元数据条目"})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/host/v1/metadata/tmdb/movie/"):
		id := strings.TrimPrefix(r.URL.Path, "/host/v1/metadata/tmdb/movie/")
		switch id {
		case "603":
			writeJSON(http.StatusOK, pluginsdk.TMDBMetadataResponse{
				MediaType: "movie", TMDBID: 603, Title: "示例电影", ReleaseDate: testDate,
			})
		case "404":
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "TMDB movie/404 不存在"})
		case "503":
			writeJSON(http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "TMDB 元数据客户端未初始化"})
		case "500":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "TMDB upstream error"})
		default:
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "TMDB movie not found"})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/host/v1/metadata/tmdb/tv/") && strings.HasSuffix(r.URL.Path, "/episodes"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/host/v1/metadata/tmdb/tv/"), "/episodes")
		switch id {
		case "404":
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "TMDB tv/404 season 1 不存在"})
			return
		case "503":
			writeJSON(http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "TMDB 元数据客户端未初始化"})
			return
		case "500":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "TMDB upstream error"})
			return
		}
		season := 2
		episodes := []pluginsdk.TMDBEpisodeItem{
			{SeasonNumber: 2, EpisodeNumber: 4, AirDate: testDate},
			{SeasonNumber: 2, EpisodeNumber: 5, AirDate: "2099-01-01"},
		}
		writeJSON(http.StatusOK, pluginsdk.TMDBTVEpisodesResponse{
			TMDBID:   1399,
			Season:   &season,
			Seasons:  []pluginsdk.TMDBSeasonEpisodes{{SeasonNumber: 2, Episodes: episodes}},
			Episodes: episodes,
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/host/v1/metadata/douban/"):
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/host/v1/metadata/douban/"), "/")
		switch id {
		case "404":
			writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "豆瓣条目不存在"})
		case "503":
			writeJSON(http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "豆瓣元数据客户端未初始化"})
		case "500":
			writeJSON(http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "豆瓣 upstream error"})
		default:
			writeJSON(http.StatusOK, pluginsdk.DoubanMetadataResponse{DoubanID: id, ReleaseDate: testDate})
		}
	default:
		writeJSON(http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "unexpected route " + r.Method + " " + r.URL.Path})
	}
}

// newStubHostClient starts stubHostBridge on a Unix domain socket and returns a
// real HostClient connected to it. Skips when the environment has no AF_UNIX.
func newStubHostClient(t *testing.T) (*pluginsdk.HostClient, *stubHostBridge) {
	t.Helper()
	var (
		sockPath string
		ln       net.Listener
	)
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("sr_%d_%d_%d.sock", os.Getpid(), time.Now().UnixNano()%1000000, attempt))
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
	bridge := &stubHostBridge{}
	srv := &http.Server{Handler: bridge}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token"), bridge
}

func TestIdentityConversionErrorClassificationThroughRealHostClient(t *testing.T) {
	client, bridge := newStubHostClient(t)
	cases := []struct {
		name     string
		kind     string
		mediaID  string
		wantErr  bool
		wantWarn bool
	}{
		{"tv 404 is invalid identity", "tv", "not-found", false, true},
		{"tv 400 is invalid identity", "tv", "bad-request", false, true},
		{"tv unsupported capability is invalid identity", "tv", "unsupported", false, true},
		{"tv 503 is per-subscription failure", "tv", "unavailable", true, false},
		{"tv 500 is per-subscription failure", "tv", "server-error", true, false},
		{"tv 500 no-metadata-result is invalid identity", "tv", "no-match-500", false, true},
		{"tv 500 negative-cache no-match is invalid identity", "tv", "negative-cache-500", false, true},
		{"tv 500 wrapped 404 with 500-containing id is invalid identity", "tv", "wrapped-404", false, true},
		{"tv 500 wrapped douban not-found is invalid identity", "tv", "wrapped-not-found", false, true},
		{"tv 500 provider error is per-subscription failure", "tv", "provider-500", true, false},
		{"tv 500 connection refused is per-subscription failure", "tv", "provider-connection", true, false},
		{"tv 500 timeout is per-subscription failure", "tv", "provider-timeout", true, false},
		{"movie 404 is a silent no-result", "movie", "not-found", false, false},
		{"movie 400 is a silent no-result", "movie", "bad-request", false, false},
		{"movie unsupported capability is a silent no-result", "movie", "unsupported", false, false},
		{"movie 503 is per-subscription failure", "movie", "unavailable", true, false},
		{"movie 500 is per-subscription failure", "movie", "server-error", true, false},
		{"movie 500 no-metadata-result is a silent no-result", "movie", "no-match-500", false, false},
		{"movie 500 negative-cache no-match is a silent no-result", "movie", "negative-cache-500", false, false},
		{"movie 500 wrapped 404 with 500-containing id is a silent no-result", "movie", "wrapped-404", false, false},
		{"movie 500 wrapped douban not-found is a silent no-result", "movie", "wrapped-not-found", false, false},
		{"movie 500 provider error is per-subscription failure", "movie", "provider-500", true, false},
		{"movie 500 connection refused is per-subscription failure", "movie", "provider-connection", true, false},
		{"movie 500 timeout is per-subscription failure", "movie", "provider-timeout", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := capturePluginLogs(t)
			p := NewPlugin()
			p.now = fixedNow(testNow())
			p.loc = time.UTC
			p.cfg = DefaultConfig()

			ctx := context.Background()
			var (
				item *reminderItem
				err  error
			)
			if tc.kind == "tv" {
				sub := &pluginsdk.SubscribeItem{
					Name: "分类剧", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: tc.mediaID, Season: intPtr(2),
				}
				item, err = p.tvReminder(ctx, client, sub, testDate)
			} else {
				sub := &pluginsdk.SubscribeItem{
					Name: "分类电影", Type: mediaTypeMovie, MediaSource: "tvdb", MediaID: tc.mediaID,
				}
				item, err = p.movieReminder(ctx, client, sub, testDate)
			}

			if tc.wantErr {
				if err == nil || item != nil {
					t.Fatalf("应返回逐条失败: item=%#v err=%v", item, err)
				}
				if !strings.Contains(err.Error(), "媒体身份转换失败") {
					t.Fatalf("转换失败应包含转换上下文: %v", err)
				}
				if logs.has("WARN", "无法转换为有效 TMDB 身份") {
					t.Fatalf("宿主机错误不应归为无效身份 WARN: %#v", logs.entries())
				}
				if len(logs.entries()) != 0 {
					t.Fatalf("返回逐条错误前不应提前记录 WARN/INFO: %#v", logs.entries())
				}
				return
			}

			if err != nil || item != nil {
				t.Fatalf("应按无结果/无效身份跳过: item=%#v err=%v", item, err)
			}
			if got := logs.has("WARN", "无法转换为有效 TMDB 身份"); got != tc.wantWarn {
				t.Fatalf("无效身份 WARN 出现=%v，期望=%v: %#v", got, tc.wantWarn, logs.entries())
			}
			if !tc.wantWarn && len(logs.entries()) != 0 {
				t.Fatalf("电影无结果应静默跳过: %#v", logs.entries())
			}
		})
	}

	// Every conversion went through ConvertMediaIdentity -> SearchMedia with the
	// normalized source/type and, for TV, the subscription season.
	searches := bridge.searchRequests()
	if len(searches) != len(cases) {
		t.Fatalf("应发出 %d 次 SearchMedia 请求，实际 %d", len(cases), len(searches))
	}
	for i, req := range searches {
		tc := cases[i]
		if req.Source != "tvdb" || req.MediaID != tc.mediaID {
			t.Fatalf("第 %d 次转换请求参数不正确: %#v", i, req)
		}
		wantType := mediaTypeTV
		if tc.kind == "movie" {
			wantType = mediaTypeMovie
		}
		if req.Type != wantType {
			t.Fatalf("第 %d 次转换请求类型应为 %s: %#v", i, wantType, req)
		}
		if tc.kind == "tv" {
			if req.Season == nil || *req.Season != 2 {
				t.Fatalf("第 %d 次电视剧转换请求应携带 season=2: %#v", i, req)
			}
		} else if req.Season != nil {
			t.Fatalf("第 %d 次电影转换请求不应携带 season: %#v", i, req)
		}
	}
}

func TestTVAndMovieReminderSucceedThroughRealHostClient(t *testing.T) {
	client, bridge := newStubHostClient(t)
	p := NewPlugin()
	p.now = fixedNow(testNow())
	p.loc = time.UTC
	p.cfg = DefaultConfig()
	ctx := context.Background()

	tvSub := &pluginsdk.SubscribeItem{
		Name: "示例剧", Year: "2026", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: "ok",
		Season: intPtr(2), EpisodeGroup: " 5e9f63150020110018a0c7f2 ", Backdrop: "tv.jpg",
	}
	tvItem, err := p.tvReminder(ctx, client, tvSub, testDate)
	if err != nil {
		t.Fatalf("TV 转换与季集查询失败: %v", err)
	}
	if tvItem == nil || tvItem.Season != "S02" || tvItem.Episode != "E04" || tvItem.Image != "tv.jpg" {
		t.Fatalf("TV 提醒项不正确: %#v", tvItem)
	}

	movieSub := &pluginsdk.SubscribeItem{
		Name: "示例电影", Year: "2026", Type: mediaTypeMovie, MediaSource: "tvdb", MediaID: "ok", Poster: "movie.jpg",
	}
	movieItem, err := p.movieReminder(ctx, client, movieSub, testDate)
	if err != nil {
		t.Fatalf("电影转换与元数据查询失败: %v", err)
	}
	if movieItem == nil || movieItem.Name != "示例电影 (2026)" || movieItem.Image != "movie.jpg" {
		t.Fatalf("电影提醒项不正确: %#v", movieItem)
	}

	searches := bridge.searchRequests()
	if len(searches) != 2 {
		t.Fatalf("应发出 2 次转换请求，实际 %d: %#v", len(searches), searches)
	}
	if searches[0].Source != "tvdb" || searches[0].Type != mediaTypeTV || searches[0].Season == nil || *searches[0].Season != 2 {
		t.Fatalf("TV 转换请求不正确: %#v", searches[0])
	}
	if searches[1].Source != "tvdb" || searches[1].Type != mediaTypeMovie || searches[1].Season != nil {
		t.Fatalf("电影转换请求不正确: %#v", searches[1])
	}

	paths := bridge.requestPaths()
	wantPaths := []string{
		"POST /host/v1/metadata/search",
		"GET /host/v1/capabilities",
		"GET /host/v1/metadata/tmdb/tv/1399/episodes?episode_group=5e9f63150020110018a0c7f2&season=2",
		"POST /host/v1/metadata/search",
		"GET /host/v1/metadata/tmdb/movie/603",
	}
	if len(paths) != len(wantPaths) {
		t.Fatalf("宿主桥请求序列不正确:\n got=%v\nwant=%v", paths, wantPaths)
	}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] {
			t.Fatalf("第 %d 个宿主桥请求不正确:\n got=%q\nwant=%q", i, paths[i], wantPaths[i])
		}
	}
}

// TestNextHostNotFoundStatusesSkipAndServerErrorsFail exercises the next host
// version's 404/503/500 mapping through a real HostClient: a missing TMDB
// movie, missing season/episode group or missing douban entry is a silent
// no-result; 503/500 stay per-subscription failures.
func TestNextHostNotFoundStatusesSkipAndServerErrorsFail(t *testing.T) {
	client, _ := newStubHostClient(t)
	ctx := context.Background()
	newPlugin := func() *Plugin {
		p := NewPlugin()
		p.now = fixedNow(testNow())
		p.loc = time.UTC
		p.cfg = DefaultConfig()
		return p
	}

	runCase := func(t *testing.T, kind, mediaSource, mediaID string, wantErr bool) {
		t.Helper()
		logs := capturePluginLogs(t)
		p := newPlugin()
		sub := &pluginsdk.SubscribeItem{Name: "示例", Type: mediaTypeTV, MediaSource: mediaSource, MediaID: mediaID, Season: intPtr(1)}
		if kind == "movie" {
			sub.Type = mediaTypeMovie
			sub.Season = nil
		}
		var (
			item *reminderItem
			err  error
		)
		if kind == "tv" {
			item, err = p.tvReminder(ctx, client, sub, testDate)
		} else {
			item, err = p.movieReminder(ctx, client, sub, testDate)
		}
		if wantErr {
			if err == nil || item != nil {
				t.Fatalf("503/500 应逐条失败: item=%#v err=%v", item, err)
			}
			return
		}
		if err != nil || item != nil {
			t.Fatalf("404 应静默跳过: item=%#v err=%v", item, err)
		}
		if len(logs.entries()) != 0 {
			t.Fatalf("404 静默跳过不应输出日志: %#v", logs.entries())
		}
	}

	for _, tc := range []struct {
		id      string
		wantErr bool
	}{
		{"404", false},
		{"503", true},
		{"500", true},
	} {
		t.Run("tv episodes "+tc.id, func(t *testing.T) {
			runCase(t, "tv", "themoviedb", tc.id, tc.wantErr)
		})
		t.Run("tmdb movie direct "+tc.id, func(t *testing.T) {
			runCase(t, "movie", "themoviedb", tc.id, tc.wantErr)
		})
		t.Run("douban movie "+tc.id, func(t *testing.T) {
			runCase(t, "movie", "douban", tc.id, tc.wantErr)
		})
	}
	for _, tc := range []struct {
		id      string
		wantErr bool
	}{
		{"movie-404", false},
		{"movie-503", true},
		{"movie-500", true},
	} {
		t.Run("tmdb movie after conversion "+tc.id, func(t *testing.T) {
			runCase(t, "movie", "tvdb", tc.id, tc.wantErr)
		})
	}
}
