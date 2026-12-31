package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ==================== 宿主 v1.0.17 + main #560/#561/#564/#565 审计回归 ====================

// saeV1017Host 是覆盖元数据/识别/NetFetch/KV/配置端点的最小 UDS 宿主桥，
// 用于验证插件真实 HostClient 调用路径与错误语义。
type saeV1017Host struct {
	mu          sync.Mutex
	features    []string
	requests    []string
	kv          map[string]json.RawMessage
	emptySets   map[string]int
	config      map[string]any
	configRev   int
	configSaves []map[string]any

	searchFn    func(pluginsdk.MediaSearchRequest) (int, any)
	matchFn     func(pluginsdk.TMDBMatchRequest) (int, any)
	tmdbFn      func(mediaType string, tmdbID int) (int, any)
	episodesFn  func(tmdbID int, season *int, group string) (int, any)
	doubanFn    func(doubanID, mediaType string) (int, any)
	recognizeFn func(pluginsdk.MediaRecognizeRequest) (int, any)
	netFetchFn  func(pluginsdk.NetFetchRequest) (int, any)
}

func newSAEV1017Host(t *testing.T) (*pluginsdk.HostClient, *saeV1017Host) {
	t.Helper()
	h := &saeV1017Host{
		features: []string{
			pluginsdk.HostFeatureCapabilitiesEndpoint,
			pluginsdk.HostFeatureTMDBTVEpisodes,
			pluginsdk.HostFeatureTMDBEpisodeGroup,
			pluginsdk.HostFeatureMetadataReleaseDate,
			pluginsdk.HostFeatureMetadataIdentityConvertSeason,
			pluginsdk.HostFeatureMetadataIdentityConvertDynamic,
			pluginsdk.HostFeatureMediaRecognizeIdentity,
			pluginsdk.HostFeatureNetFetch,
			pluginsdk.HostFeatureHistoryMediaIdentity,
			pluginsdk.HostFeatureEventDownloadAddedContext,
		},
		kv:        map[string]json.RawMessage{},
		emptySets: map[string]int{},
		config:    map[string]any{},
	}
	var sockPath string
	var ln net.Listener
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("sae1017_%d_%d.sock", os.Getpid(), time.Now().UnixNano()%1000000+int64(attempt)))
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
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token"), h
}

func (s *saeV1017Host) requestLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func (s *saeV1017Host) savedConfigs() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0, len(s.configSaves))
	for _, m := range s.configSaves {
		out = append(out, cloneAnyMap(m))
	}
	return out
}

func (s *saeV1017Host) emptySetCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emptySets[key]
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func (s *saeV1017Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rawBody, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
	s.mu.Unlock()

	writeJSON := func(status int, payload any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if payload == nil {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_ = json.NewEncoder(w).Encode(payload)
	}
	writeErr := func(status int, msg string) {
		writeJSON(status, pluginsdk.APIResponse{Success: false, Message: msg})
	}

	switch {
	case r.Method == http.MethodGet && path == "/host/v1/capabilities":
		s.mu.Lock()
		features := append([]string(nil), s.features...)
		s.mu.Unlock()
		if features == nil {
			features = []string{}
		}
		writeJSON(http.StatusOK, pluginsdk.HostCapabilitiesResponse{
			CoreVersion: "1.0.17", APIVersion: pluginsdk.CurrentAPIVersion, Features: features,
		})
	case strings.HasPrefix(path, "/host/v1/kv/"):
		key := strings.TrimPrefix(path, "/host/v1/kv/")
		switch r.Method {
		case http.MethodGet:
			s.mu.Lock()
			raw, ok := s.kv[key]
			s.mu.Unlock()
			if !ok {
				writeJSON(http.StatusOK, map[string]any{"found": false})
				return
			}
			writeJSON(http.StatusOK, map[string]any{"found": true, "value": raw})
		case http.MethodPut:
			var req struct {
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal(rawBody, &req); err != nil {
				writeErr(http.StatusBadRequest, "invalid kv payload")
				return
			}
			s.mu.Lock()
			s.kv[key] = append(json.RawMessage(nil), req.Value...)
			if strings.TrimSpace(string(req.Value)) == "{}" {
				s.emptySets[key]++
			}
			s.mu.Unlock()
			writeJSON(http.StatusOK, map[string]any{"success": true})
		case http.MethodDelete:
			s.mu.Lock()
			delete(s.kv, key)
			s.mu.Unlock()
			writeJSON(http.StatusOK, map[string]any{"success": true})
		default:
			writeErr(http.StatusMethodNotAllowed, "method not allowed")
		}
	case path == "/host/v1/config":
		// 模拟最新宿主配置 CAS 契约：GET 返回 X-Config-Revision/ETag，PUT 必须携带匹配的 If-Match，
		// 否则返回 412 + 当前修订版本；成功写入后修订版本递增。
		switch r.Method {
		case http.MethodGet:
			s.mu.Lock()
			cfg := cloneAnyMap(s.config)
			if s.configRev <= 0 {
				s.configRev = 1
			}
			rev := s.configRev
			s.mu.Unlock()
			if cfg == nil {
				cfg = map[string]any{}
			}
			w.Header().Set("X-Config-Revision", fmt.Sprintf("%d", rev))
			w.Header().Set("ETag", fmt.Sprintf("\"cfg-rev-%d\"", rev))
			writeJSON(http.StatusOK, cfg)
		case http.MethodPut:
			var cfg map[string]any
			if err := json.Unmarshal(rawBody, &cfg); err != nil {
				writeErr(http.StatusBadRequest, "invalid config payload")
				return
			}
			s.mu.Lock()
			if s.configRev <= 0 {
				s.configRev = 1
			}
			rev := s.configRev
			cond := strings.TrimSpace(r.Header.Get("If-Match"))
			valid := cond == fmt.Sprintf("%d", rev) || cond == fmt.Sprintf("\"cfg-rev-%d\"", rev)
			if !valid {
				s.mu.Unlock()
				w.Header().Set("X-Config-Revision", fmt.Sprintf("%d", rev))
				w.Header().Set("ETag", fmt.Sprintf("\"cfg-rev-%d\"", rev))
				writeErr(http.StatusPreconditionFailed, "config revision conflict")
				return
			}
			s.config = cloneAnyMap(cfg)
			s.configSaves = append(s.configSaves, cloneAnyMap(cfg))
			s.configRev = rev + 1
			next := s.configRev
			s.mu.Unlock()
			w.Header().Set("X-Config-Revision", fmt.Sprintf("%d", next))
			w.Header().Set("ETag", fmt.Sprintf("\"cfg-rev-%d\"", next))
			writeJSON(http.StatusOK, map[string]any{"success": true})
		default:
			writeErr(http.StatusMethodNotAllowed, "method not allowed")
		}
	case r.Method == http.MethodPost && path == "/host/v1/metadata/search":
		var req pluginsdk.MediaSearchRequest
		if err := json.Unmarshal(rawBody, &req); err != nil {
			writeErr(http.StatusBadRequest, "invalid search payload")
			return
		}
		if s.searchFn == nil {
			writeErr(http.StatusNotFound, "no search handler")
			return
		}
		status, payload := s.searchFn(req)
		writeJSON(status, payload)
	case r.Method == http.MethodPost && path == "/host/v1/metadata/tmdb/match":
		var req pluginsdk.TMDBMatchRequest
		if err := json.Unmarshal(rawBody, &req); err != nil {
			writeErr(http.StatusBadRequest, "invalid match payload")
			return
		}
		if s.matchFn == nil {
			writeErr(http.StatusNotFound, "no match handler")
			return
		}
		status, payload := s.matchFn(req)
		writeJSON(status, payload)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/host/v1/metadata/tmdb/tv/") && strings.HasSuffix(path, "/episodes"):
		rest := strings.TrimSuffix(strings.TrimPrefix(path, "/host/v1/metadata/tmdb/tv/"), "/episodes")
		id := 0
		_, _ = fmt.Sscanf(strings.Trim(rest, "/"), "%d", &id)
		var season *int
		if raw := strings.TrimSpace(r.URL.Query().Get("season")); raw != "" {
			var v int
			if _, err := fmt.Sscanf(raw, "%d", &v); err == nil {
				season = &v
			}
		}
		if s.episodesFn == nil {
			writeErr(http.StatusNotFound, "no episodes handler")
			return
		}
		status, payload := s.episodesFn(id, season, strings.TrimSpace(r.URL.Query().Get("episode_group")))
		writeJSON(status, payload)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/host/v1/metadata/tmdb/"):
		rest := strings.Trim(strings.TrimPrefix(path, "/host/v1/metadata/tmdb/"), "/")
		parts := strings.Split(rest, "/")
		if len(parts) != 2 {
			writeErr(http.StatusBadRequest, "bad tmdb path")
			return
		}
		id := 0
		_, _ = fmt.Sscanf(parts[1], "%d", &id)
		if s.tmdbFn == nil {
			writeErr(http.StatusNotFound, "no tmdb handler")
			return
		}
		status, payload := s.tmdbFn(parts[0], id)
		writeJSON(status, payload)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/host/v1/metadata/douban/"):
		id := strings.Trim(strings.TrimPrefix(path, "/host/v1/metadata/douban/"), "/")
		if s.doubanFn == nil {
			writeErr(http.StatusNotFound, "no douban handler")
			return
		}
		status, payload := s.doubanFn(id, strings.TrimSpace(r.URL.Query().Get("type")))
		writeJSON(status, payload)
	case r.Method == http.MethodPost && path == "/host/v1/media/recognize":
		var req pluginsdk.MediaRecognizeRequest
		if err := json.Unmarshal(rawBody, &req); err != nil {
			writeErr(http.StatusBadRequest, "invalid recognize payload")
			return
		}
		if s.recognizeFn == nil {
			writeErr(http.StatusNotFound, "no recognize handler")
			return
		}
		status, payload := s.recognizeFn(req)
		writeJSON(status, payload)
	case r.Method == http.MethodPost && path == "/host/v1/net/fetch":
		var req pluginsdk.NetFetchRequest
		if err := json.Unmarshal(rawBody, &req); err != nil {
			writeErr(http.StatusBadRequest, "invalid netfetch payload")
			return
		}
		if s.netFetchFn == nil {
			writeErr(http.StatusNotFound, "no netfetch handler")
			return
		}
		status, payload := s.netFetchFn(req)
		writeJSON(status, payload)
	default:
		writeErr(http.StatusNotFound, "unexpected route "+r.Method+" "+r.URL.RequestURI())
	}
}

// countingListAPI 统计 ListAllSubscribes 调用次数，用于验证一次 Init/巡检不会被重复触发。
type countingListAPI struct {
	*mockHostAPI
	listCalls atomic.Int32
}

func (c *countingListAPI) ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error) {
	c.listCalls.Add(1)
	return c.mockHostAPI.ListAllSubscribes(ctx)
}

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func pluginLastRun(p *Plugin) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastRun
}

func TestV1017ManifestActionRoutesCoverUIAndHostTimeouts(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest validation failed: %v", err)
	}
	html, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	routes := map[string]pluginsdk.ActionRouteSpec{}
	for _, rt := range m.ActionRoutes {
		prefix, perr := pluginsdk.ValidateActionRoutePrefix(rt.Prefix)
		if perr != nil {
			t.Fatalf("invalid action_route prefix %q: %v", rt.Prefix, perr)
		}
		if rt.MinRole != "admin" {
			t.Errorf("action_route %s min_role = %q, want admin", prefix, rt.MinRole)
		}
		if rt.TimeoutSeconds < 1 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Errorf("action_route %s timeout_seconds = %d, want 1..%d", prefix, rt.TimeoutSeconds, pluginsdk.MaxActionRouteTimeoutSeconds)
		}
		routes[prefix] = rt
	}
	// 宿主内置 10 分钟长动作白名单（见 docs/plugin-sdk/PLUGIN_SDK_SPEC.md 7.3）。
	builtinLong := func(p string) bool {
		p = strings.ToLower(strings.TrimSpace(p))
		switch {
		case p == "/run" || strings.HasPrefix(p, "/run/"),
			p == "/dry-run" || strings.HasPrefix(p, "/dry-run/"),
			strings.HasPrefix(p, "/workflow/"),
			p == "/scan" || strings.HasPrefix(p, "/scan/"),
			p == "/sync" || strings.HasPrefix(p, "/sync/"),
			p == "/backfill" || strings.HasPrefix(p, "/backfill/"),
			p == "/refresh" || strings.HasPrefix(p, "/refresh/"),
			p == "/execute" || strings.HasPrefix(p, "/execute/"),
			p == "/test" || strings.HasPrefix(p, "/test/"),
			p == "/cleanup" || strings.HasPrefix(p, "/cleanup/"),
			p == "/cleanup_history" || strings.HasPrefix(p, "/cleanup_history/"):
			return true
		default:
			return false
		}
	}
	// effectiveTimeoutMs 复刻宿主 ResolveActionTimeout 的段边界最长前缀与内置兜底语义。
	effectiveTimeoutMs := func(path string) (int, bool) {
		bestLen := -1
		best := 0
		for prefix, rt := range routes {
			if rt.TimeoutSeconds <= 0 {
				continue
			}
			if path != prefix && !strings.HasPrefix(path, prefix+"/") {
				continue
			}
			if len(prefix) > bestLen {
				bestLen = len(prefix)
				best = rt.TimeoutSeconds * 1000
			}
		}
		if bestLen >= 0 {
			return best, true
		}
		if builtinLong(path) {
			return 600000, false
		}
		return 60000, false
	}
	reOps := regexp.MustCompile(`\{label:'[^']*', path:'(/[^']+)', timeout:(\d+)`)
	ops := reOps.FindAllStringSubmatch(string(html), -1)
	if len(ops) < 9 {
		t.Fatalf("ui/index.html OPS_ACTIONS not parsed as expected, got %d", len(ops))
	}
	required := map[string]bool{}
	for _, match := range ops {
		path := match[1]
		uiMs, _ := strconv.Atoi(match[2])
		eff, declared := effectiveTimeoutMs(path)
		if eff < uiMs {
			t.Errorf("UI 动作 %s 声明超时 %dms，但宿主有效超时仅 %dms（declared=%v）", path, uiMs, eff, declared)
		}
		if uiMs > 60000 {
			required[path] = true
			if !declared {
				t.Errorf("UI 动作 %s 超过宿主默认 60s，必须在 manifest.action_routes 显式声明", path)
			}
		}
	}
	// 配置保存可触发同步兜底回填，UI 同样给 300s 预算。
	reConfig := regexp.MustCompile(`api\('/config','POST', cfg, (\d+)\)`)
	if m := reConfig.FindStringSubmatch(string(html)); len(m) == 2 {
		uiMs, _ := strconv.Atoi(m[1])
		required["/config"] = true
		eff, declared := effectiveTimeoutMs("/config")
		if !declared || eff < uiMs {
			t.Errorf("UI /config 保存超时 %dms 未获 action_routes 覆盖（eff=%d declared=%v）", uiMs, eff, declared)
		}
	}
	for path := range required {
		if _, ok := routes[path]; !ok {
			t.Errorf("manifest.action_routes 缺少 UI 长动作 %s", path)
		}
	}
	for _, path := range []string{"/meta-check", "/download-check", "/best-version-check", "/verify-check", "/common-check", "/reset-pending", "/reset-tasks"} {
		if _, ok := routes[path]; !ok {
			t.Errorf("manifest.action_routes 缺少 %s（宿主默认 60s 会截断）", path)
		}
	}
}

func TestV1017BestVersionCronValidation(t *testing.T) {
	// 非法用户输入：回退默认值、记录告警并要求持久化修正，避免宿主 v1.0.17 拒绝启动。
	cfg, changed := ParseConfig(DefaultConfig(), map[string]any{
		"enabled":           true,
		"best_version_type": "tv",
		"best_version_cron": "not a cron",
	})
	if !changed {
		t.Fatal("invalid best_version_cron must mark config changed for persistence")
	}
	if cfg.BestVersionCron != DefaultConfig().BestVersionCron {
		t.Fatalf("invalid cron should fall back to default %q, got %q", DefaultConfig().BestVersionCron, cfg.BestVersionCron)
	}
	foundWarn := false
	for _, w := range cfg.RecognitionConfigWarnings {
		if w == "invalid_best_version_cron" {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("invalid best_version_cron must add config warning, got %v", cfg.RecognitionConfigWarnings)
	}

	// 空表达式保持上游语义：不注册洗版定时任务，也不告警。
	emptyCfg, _ := ParseConfig(DefaultConfig(), map[string]any{"enabled": true, "best_version_type": "tv", "best_version_cron": "  "})
	if emptyCfg.BestVersionCron != "" {
		t.Fatalf("empty cron must stay empty, got %q", emptyCfg.BestVersionCron)
	}
	for _, job := range emptyCfg.BuildCronJobs() {
		if job.ID == "SubscribeAssistantEnhanced_best_version" {
			t.Fatalf("empty best_version_cron must not register best-version job: %+v", job)
		}
	}

	// 合法自定义表达式应原样保留并注册。
	validCfg, _ := ParseConfig(DefaultConfig(), map[string]any{"enabled": true, "best_version_type": "tv", "best_version_cron": "15 4 * * *"})
	if validCfg.BestVersionCron != "15 4 * * *" {
		t.Fatalf("valid cron changed unexpectedly: %q", validCfg.BestVersionCron)
	}
	hasBest := false
	for _, job := range validCfg.BuildCronJobs() {
		if job.ID == "SubscribeAssistantEnhanced_best_version" {
			hasBest = true
			if job.Expr != "15 4 * * *" {
				t.Fatalf("best-version job expr = %q", job.Expr)
			}
		}
	}
	if !hasBest {
		t.Fatal("valid best_version_cron should register best-version job")
	}

	// 程序化构造的非法 Config 也绝不能让 InitResponse.CronJobs 携带非法表达式（否则宿主拒绝启动）。
	bad := DefaultConfig()
	bad.Enabled = true
	bad.BestVersionType = "tv"
	bad.BestVersionCron = "*/0 * * * *"
	for _, job := range bad.BuildCronJobs() {
		if job.ID == "SubscribeAssistantEnhanced_best_version" {
			t.Fatalf("invalid programmatic best_version_cron must not be emitted: %+v", job)
		}
	}

	// 全部动态生成的 cron 必须通过宿主 v1.0.17 的严格 5 段 Vixie 校验。
	for _, meta := range []int{1, 3, 12, 24} {
		for _, dl := range []int{1, 5, 59, 60, 120, 720} {
			for _, auto := range []int{5, 20, 60, 120, 1440} {
				for _, verify := range []int{1, 12, 24} {
					c := DefaultConfig()
					c.Enabled = true
					c.MetaCheckIntervalHours = meta
					c.DownloadCheckIntervalMinutes = dl
					c.AutoCheckIntervalMinutes = auto
					c.VerifyEnabled = true
					c.VerifyIntervalHours = verify
					c.BestVersionType = "tv"
					c.BestVersionCron = "0 15 * * *"
					for _, job := range c.BuildCronJobs() {
						if err := pluginsdk.ValidateCronExpr(job.Expr); err != nil {
							t.Fatalf("generated cron for job %s invalid: %q (%v)", job.ID, job.Expr, err)
						}
					}
				}
			}
		}
	}
}

func TestV1017FetchMediaInfoUsesCanonicalIdentityAndHostReleaseDate(t *testing.T) {
	hc, host := newSAEV1017Host(t)
	var searchReq pluginsdk.MediaSearchRequest
	host.searchFn = func(req pluginsdk.MediaSearchRequest) (int, any) {
		searchReq = req
		return http.StatusOK, pluginsdk.MediaSearchResponse{Items: []pluginsdk.MediaCandidate{{
			TMDBID: 5001, Type: MediaTypeTV, Title: "转换剧",
		}}}
	}
	var tmdbIDs []int
	host.tmdbFn = func(mediaType string, tmdbID int) (int, any) {
		tmdbIDs = append(tmdbIDs, tmdbID)
		return http.StatusOK, pluginsdk.TMDBMetadataResponse{
			MediaType: "tv", TMDBID: tmdbID, Title: "转换剧", Year: "2027",
			ReleaseDate: "2027-02-01",
			Seasons:     []map[string]any{{"season_number": 1, "episode_count": 12}},
		}
	}
	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	sub := &SubscribeRecord{
		ID: 11, Name: "不应使用的名称", Year: "2027", Type: MediaTypeTV,
		// 非 TMDB 规范身份优先；遗留 tmdbid=9999 绝不能跨源使用。
		MediaSource: "bangumi", MediaID: "425998", TMDBID: 9999, Season: intPtr(1),
	}
	mi, err := mp.FetchMediaInfo(context.Background(), sub)
	if err != nil || mi == nil {
		t.Fatalf("FetchMediaInfo failed: mi=%+v err=%v", mi, err)
	}
	if mi.TMDBID != 5001 || mi.Title != "转换剧" || mi.ReleaseDate != "2027-02-01" {
		t.Fatalf("identity/host ReleaseDate not applied: %+v", mi)
	}
	if mi.FirstAirDate != "2027-02-01" {
		t.Fatalf("TV FirstAirDate should fall back to structured host ReleaseDate, got %q", mi.FirstAirDate)
	}
	if len(mi.Seasons) != 1 || mi.Seasons[0].EpisodeCount != 12 {
		t.Fatalf("host seasons not mapped: %+v", mi.Seasons)
	}
	if searchReq.Source != "bangumi" || searchReq.MediaID != "425998" || searchReq.Type != "tv" || searchReq.Year != "2027" {
		t.Fatalf("identity conversion request mismatch: %+v", searchReq)
	}
	if searchReq.Season == nil || *searchReq.Season != 1 {
		t.Fatalf("identity conversion should carry explicit season: %+v", searchReq)
	}
	if len(tmdbIDs) != 1 || tmdbIDs[0] != 5001 {
		t.Fatalf("must use converted TMDB ID 5001 (not legacy 9999), got %v", tmdbIDs)
	}
	for _, line := range host.requestLog() {
		if strings.Contains(line, "/host/v1/metadata/tmdb/match") {
			t.Fatalf("converted identity must not fall back to name match: %v", host.requestLog())
		}
	}
}

func TestV1017FetchMediaInfoDirectTMDBPreference(t *testing.T) {
	hc, host := newSAEV1017Host(t)
	hostCalled := false
	host.tmdbFn = func(mediaType string, tmdbID int) (int, any) {
		hostCalled = true
		return http.StatusOK, pluginsdk.TMDBMetadataResponse{MediaType: mediaType, TMDBID: tmdbID, Title: "宿主回退"}
	}
	host.netFetchFn = func(req pluginsdk.NetFetchRequest) (int, any) {
		if !strings.Contains(req.URL, "/tv/7001") {
			return http.StatusOK, pluginsdk.NetFetchResponse{StatusCode: http.StatusNotFound, Body: `{}`}
		}
		return http.StatusOK, pluginsdk.NetFetchResponse{
			StatusCode: http.StatusOK,
			Body: `{"id":7001,"name":"直连剧","first_air_date":"2027-06-01","status":"Returning Series",` +
				`"number_of_episodes":12,"next_episode_to_air":{"season_number":1,"episode_number":3,"air_date":"2027-06-08"}}`,
		}
	}
	cfg := DefaultConfig()
	cfg.TMDBAPIKey = "test-key"
	mp := NewMPClient(hc, func() Config { return cfg })
	sub := &SubscribeRecord{
		ID: 41, Type: MediaTypeTV, TMDBID: 7001, MediaSource: "themoviedb", MediaID: "7001", Season: intPtr(1),
	}
	mi, err := mp.FetchMediaInfo(context.Background(), sub)
	if err != nil || mi == nil || mi.Title != "直连剧" || mi.FirstAirDate != "2027-06-01" {
		t.Fatalf("direct TMDB metadata failed: mi=%+v err=%v", mi, err)
	}
	if mi.NextEpisodeToAir == nil || mi.NextEpisodeToAir.EpisodeNumber != 3 {
		t.Fatalf("direct TMDB next_episode_to_air not mapped: %+v", mi.NextEpisodeToAir)
	}
	if hostCalled {
		t.Fatal("direct TMDB success must not call host metadata fallback")
	}
}

func TestV1017FetchMediaInfoErrorSemantics(t *testing.T) {
	cases := []struct {
		name    string
		sub     *SubscribeRecord
		setup   func(*saeV1017Host)
		wantErr bool
	}{
		{
			name: "conversion_name_douban_all_503",
			sub: &SubscribeRecord{
				ID: 21, Name: "测试剧", Type: MediaTypeTV, MediaSource: "bangumi", MediaID: "1", DoubanID: "123",
			},
			setup: func(h *saeV1017Host) {
				h.searchFn = func(pluginsdk.MediaSearchRequest) (int, any) {
					return http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "元数据提供者未配置或暂不可用"}
				}
				h.matchFn = func(pluginsdk.TMDBMatchRequest) (int, any) {
					return http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "TMDB 未配置"}
				}
				h.doubanFn = func(string, string) (int, any) {
					return http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "豆瓣客户端未初始化"}
				}
			},
			wantErr: true,
		},
		{
			name: "conversion_name_douban_all_404",
			sub: &SubscribeRecord{
				ID: 22, Name: "不存在剧", Type: MediaTypeTV, MediaSource: "bangumi", MediaID: "2", DoubanID: "124",
			},
			setup: func(h *saeV1017Host) {
				h.searchFn = func(pluginsdk.MediaSearchRequest) (int, any) {
					return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未找到对应元数据条目"}
				}
				h.matchFn = func(pluginsdk.TMDBMatchRequest) (int, any) {
					return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "未匹配到条目"}
				}
				h.doubanFn = func(string, string) (int, any) {
					return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "豆瓣条目不存在"}
				}
			},
			wantErr: false,
		},
		{
			name: "tmdb_metadata_404_next_host",
			sub:  &SubscribeRecord{ID: 23, Type: MediaTypeMovie, TMDBID: 700},
			setup: func(h *saeV1017Host) {
				h.tmdbFn = func(string, int) (int, any) {
					return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "TMDB movie/700 不存在"}
				}
			},
			wantErr: false,
		},
		{
			name: "tmdb_metadata_v1017_500_notfound_text",
			sub:  &SubscribeRecord{ID: 24, Type: MediaTypeMovie, TMDBID: 701},
			setup: func(h *saeV1017Host) {
				h.tmdbFn = func(string, int) (int, any) {
					return http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "TMDB HTTP 404"}
				}
			},
			wantErr: false,
		},
		{
			name: "tmdb_metadata_500_real_fault",
			sub:  &SubscribeRecord{ID: 25, Type: MediaTypeMovie, TMDBID: 702},
			setup: func(h *saeV1017Host) {
				h.tmdbFn = func(string, int) (int, any) {
					return http.StatusInternalServerError, pluginsdk.APIResponse{Success: false, Message: "TMDB upstream error"}
				}
			},
			wantErr: true,
		},
		{
			name: "tmdb_metadata_503_unavailable",
			sub:  &SubscribeRecord{ID: 26, Type: MediaTypeMovie, TMDBID: 703},
			setup: func(h *saeV1017Host) {
				h.tmdbFn = func(string, int) (int, any) {
					return http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "TMDB 未配置"}
				}
			},
			wantErr: true,
		},
		{
			name: "douban_v1017_200_notfound_error",
			sub:  &SubscribeRecord{ID: 27, Type: MediaTypeMovie, DoubanID: "125"},
			setup: func(h *saeV1017Host) {
				h.doubanFn = func(id, _ string) (int, any) {
					return http.StatusOK, pluginsdk.DoubanMetadataResponse{DoubanID: id, Error: "豆瓣双通道均未找到条目"}
				}
			},
			wantErr: false,
		},
		{
			name: "douban_v1017_200_rate_limited",
			sub:  &SubscribeRecord{ID: 28, Type: MediaTypeMovie, DoubanID: "126"},
			setup: func(h *saeV1017Host) {
				h.doubanFn = func(id, _ string) (int, any) {
					return http.StatusOK, pluginsdk.DoubanMetadataResponse{DoubanID: id, RateLimited: true, Error: "rate_limit"}
				}
			},
			wantErr: true,
		},
		{
			name: "douban_v1017_200_server_error_text",
			sub:  &SubscribeRecord{ID: 29, Type: MediaTypeMovie, DoubanID: "127"},
			setup: func(h *saeV1017Host) {
				h.doubanFn = func(id, _ string) (int, any) {
					return http.StatusOK, pluginsdk.DoubanMetadataResponse{DoubanID: id, Error: "豆瓣请求失败: HTTP 500"}
				}
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hc, host := newSAEV1017Host(t)
			if tc.setup != nil {
				tc.setup(host)
			}
			mp := NewMPClient(hc, func() Config { return DefaultConfig() })
			mi, err := mp.FetchMediaInfo(context.Background(), tc.sub)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("real fault must surface as error, got mi=%+v", mi)
				}
				return
			}
			if err != nil || mi != nil {
				t.Fatalf("definitive no-result should be nil,nil, got mi=%+v err=%v", mi, err)
			}
		})
	}
}

func TestV1017FetchTMDBEpisodesHostFallbackAndDirectPreference(t *testing.T) {
	t.Run("host fallback without plugin TMDB key", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		var gotSeason *int
		host.episodesFn = func(id int, season *int, group string) (int, any) {
			gotSeason = season
			return http.StatusOK, pluginsdk.TMDBTVEpisodesResponse{
				TMDBID: id, Season: season,
				Episodes: []pluginsdk.TMDBEpisodeItem{
					{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2027-01-01", Name: "E1"},
					{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2027-01-08", Name: "E2"},
				},
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		eps, err := mp.FetchTMDBEpisodes(context.Background(), 6001, 1, "")
		if err != nil || len(eps) != 2 || eps[0].EpisodeNumber != 1 || eps[1].AirDate != "2027-01-08" {
			t.Fatalf("host fallback episodes mismatch: eps=%+v err=%v", eps, err)
		}
		if gotSeason == nil || *gotSeason != 1 {
			t.Fatalf("host fallback must pass season=1, got %v", gotSeason)
		}
		logs := strings.Join(host.requestLog(), "\n")
		if !strings.Contains(logs, "/host/v1/metadata/tmdb/tv/6001/episodes") || !strings.Contains(logs, "season=1") {
			t.Fatalf("expected host episodes request with season, got:\n%s", logs)
		}
	})

	t.Run("host fallback episode_group", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		var gotGroup string
		host.episodesFn = func(id int, season *int, group string) (int, any) {
			gotGroup = group
			return http.StatusOK, pluginsdk.TMDBTVEpisodesResponse{
				TMDBID: id, Season: season,
				Episodes: []pluginsdk.TMDBEpisodeItem{{SeasonNumber: 1, EpisodeNumber: 3, AirDate: "2027-02-01", Name: "E3"}},
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		eps, err := mp.FetchTMDBEpisodes(context.Background(), 6001, 1, "grp-1")
		if err != nil || len(eps) != 1 || eps[0].EpisodeNumber != 3 {
			t.Fatalf("host group episodes mismatch: eps=%+v err=%v", eps, err)
		}
		if gotGroup != "grp-1" {
			t.Fatalf("host fallback must pass episode_group, got %q", gotGroup)
		}
		logs := strings.Join(host.requestLog(), "\n")
		if !strings.Contains(logs, "episode_group=grp-1") {
			t.Fatalf("expected episode_group query, got:\n%s", logs)
		}
	})

	t.Run("not found and unavailable mapping", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		host.episodesFn = func(id int, _ *int, _ string) (int, any) {
			if id == 6002 {
				return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "TMDB tv/6002 season 1 不存在"}
			}
			return http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "TMDB 元数据客户端未初始化"}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		if eps, err := mp.FetchTMDBEpisodes(context.Background(), 6002, 1, ""); err != nil || len(eps) != 0 {
			t.Fatalf("404 season should be no-result: eps=%+v err=%v", eps, err)
		}
		if _, err := mp.FetchTMDBEpisodes(context.Background(), 6003, 1, ""); err == nil {
			t.Fatal("503 episodes should stay a real error")
		}
	})

	t.Run("direct TMDB keeps episode_type when plugin key configured", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		hostCalled := false
		host.episodesFn = func(id int, _ *int, _ string) (int, any) {
			hostCalled = true
			return http.StatusOK, pluginsdk.TMDBTVEpisodesResponse{TMDBID: id}
		}
		host.netFetchFn = func(req pluginsdk.NetFetchRequest) (int, any) {
			return http.StatusOK, pluginsdk.NetFetchResponse{
				StatusCode: http.StatusOK,
				Body:       `{"episodes":[{"season_number":1,"episode_number":1,"episode_type":"finale","air_date":"2027-03-01","name":"结局"}]}`,
			}
		}
		cfg := DefaultConfig()
		cfg.TMDBAPIKey = "test-key"
		mp := NewMPClient(hc, func() Config { return cfg })
		eps, err := mp.FetchTMDBEpisodes(context.Background(), 6004, 1, "")
		if err != nil || len(eps) != 1 || eps[0].EpisodeType != "finale" {
			t.Fatalf("direct TMDB episodes mismatch: eps=%+v err=%v", eps, err)
		}
		if hostCalled {
			t.Fatal("direct TMDB success must not call host fallback")
		}
	})

	t.Run("direct TMDB 500 falls back to host", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		hostCalled := false
		host.episodesFn = func(id int, _ *int, _ string) (int, any) {
			hostCalled = true
			return http.StatusOK, pluginsdk.TMDBTVEpisodesResponse{
				TMDBID:   id,
				Episodes: []pluginsdk.TMDBEpisodeItem{{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2027-04-01"}},
			}
		}
		host.netFetchFn = func(pluginsdk.NetFetchRequest) (int, any) {
			return http.StatusOK, pluginsdk.NetFetchResponse{StatusCode: http.StatusInternalServerError, Body: `{}`}
		}
		cfg := DefaultConfig()
		cfg.TMDBAPIKey = "test-key"
		mp := NewMPClient(hc, func() Config { return cfg })
		eps, err := mp.FetchTMDBEpisodes(context.Background(), 6005, 1, "")
		if err != nil || len(eps) != 1 {
			t.Fatalf("host fallback after direct 500 failed: eps=%+v err=%v", eps, err)
		}
		if !hostCalled {
			t.Fatal("direct TMDB 500 should fall back to host metadata")
		}
	})
}

func TestV1017FetchMediaInfoGracefulFallbacks(t *testing.T) {
	t.Run("old host without identity conversion falls back to name match", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		host.features = []string{}
		host.searchFn = func(pluginsdk.MediaSearchRequest) (int, any) {
			return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "unregistered route"}
		}
		matchCalled := false
		host.matchFn = func(req pluginsdk.TMDBMatchRequest) (int, any) {
			matchCalled = true
			return http.StatusOK, pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 9101, Title: "名称匹配剧"}
		}
		host.tmdbFn = func(mediaType string, id int) (int, any) {
			return http.StatusOK, pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: id, Title: "名称匹配剧", ReleaseDate: "2026-01-01",
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		sub := &SubscribeRecord{
			ID: 31, Name: "名称匹配剧", Type: MediaTypeTV, Season: intPtr(1),
			MediaSource: "bangumi", MediaID: "998877",
		}
		mi, err := mp.FetchMediaInfo(context.Background(), sub)
		if err != nil || mi == nil || mi.TMDBID != 9101 {
			t.Fatalf("old-host name fallback failed: mi=%+v err=%v", mi, err)
		}
		if !matchCalled {
			t.Fatal("identity conversion failure should fall back to MatchTMDBMetadata")
		}
	})

	t.Run("douban metadata fallback when converted TMDB entry misses", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		host.searchFn = func(pluginsdk.MediaSearchRequest) (int, any) {
			return http.StatusOK, pluginsdk.MediaSearchResponse{Items: []pluginsdk.MediaCandidate{{
				TMDBID: 8001, Type: MediaTypeMovie, Title: "豆瓣电影",
			}}}
		}
		host.tmdbFn = func(string, int) (int, any) {
			return http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "TMDB movie/8001 不存在"}
		}
		host.doubanFn = func(id, _ string) (int, any) {
			return http.StatusOK, pluginsdk.DoubanMetadataResponse{
				DoubanID: id, Title: "豆瓣电影", ReleaseDate: "2027-05-01",
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		sub := &SubscribeRecord{
			ID: 32, Name: "豆瓣电影", Type: MediaTypeMovie,
			MediaSource: "douban", MediaID: "130", DoubanID: "130",
		}
		mi, err := mp.FetchMediaInfo(context.Background(), sub)
		if err != nil || mi == nil || mi.DoubanID != "130" || mi.ReleaseDate != "2027-05-01" {
			t.Fatalf("douban fallback after TMDB miss failed: mi=%+v err=%v", mi, err)
		}
	})
}

func TestV1017RecognizeTitleDegradedAndNoMatch(t *testing.T) {
	newRecognizeClient := func(t *testing.T, resp pluginsdk.MediaRecognizeResponse, features []string) *MPClient {
		t.Helper()
		hc, host := newSAEV1017Host(t)
		if features != nil {
			host.features = features
		}
		host.recognizeFn = func(pluginsdk.MediaRecognizeRequest) (int, any) {
			return http.StatusOK, resp
		}
		return NewMPClient(hc, func() Config { return DefaultConfig() })
	}

	t.Run("degraded is transient error not empty result", func(t *testing.T) {
		mp := newRecognizeClient(t, pluginsdk.MediaRecognizeResponse{
			Recognized: false, Degraded: true, ErrorCode: pluginsdk.MediaRecognizeErrTimeout,
			Title: "本地解析标题", Year: "2027", Type: MediaTypeTV,
		}, nil)
		mi, err := mp.RecognizeTitle(context.Background(), "本地解析标题", "", MediaTypeTV)
		if err == nil || mi != nil {
			t.Fatalf("degraded metadata must be an error (not local-title MediaInfo): mi=%+v err=%v", mi, err)
		}
		if !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("degraded error should expose sanitized error_code: %v", err)
		}
	})

	t.Run("confirmed no match ignores local parsed title", func(t *testing.T) {
		mp := newRecognizeClient(t, pluginsdk.MediaRecognizeResponse{
			Recognized: false, Degraded: false, Title: "本地解析标题", Year: "2027", Type: MediaTypeTV,
		}, nil)
		mi, err := mp.RecognizeTitle(context.Background(), "本地解析标题", "", MediaTypeTV)
		if err != nil || mi != nil {
			t.Fatalf("confirmed no-match must return nil,nil: mi=%+v err=%v", mi, err)
		}
	})

	t.Run("recognized identity fallback fields", func(t *testing.T) {
		mp := newRecognizeClient(t, pluginsdk.MediaRecognizeResponse{
			Recognized: true, MediaSource: "themoviedb", MediaID: "1234", Title: "剧", Type: MediaTypeTV,
		}, nil)
		mi, err := mp.RecognizeTitle(context.Background(), "剧", "", MediaTypeTV)
		if err != nil || mi == nil || mi.TMDBID != 1234 || mi.MediaID != "1234" {
			t.Fatalf("identity fields not consumed: mi=%+v err=%v", mi, err)
		}
	})

	t.Run("recognized=false always means no match regardless of feature advertisement", func(t *testing.T) {
		mp := newRecognizeClient(t, pluginsdk.MediaRecognizeResponse{
			Recognized: false, TMDBID: 0, DoubanID: "456", Title: "未识别",
		}, []string{})
		mi, err := mp.RecognizeTitle(context.Background(), "未识别", "", MediaTypeTV)
		if err != nil || mi != nil {
			t.Fatalf("latest host Recognized=false must return nil,nil without local-title fallback: mi=%+v err=%v", mi, err)
		}
	})

	t.Run("guard treats degraded as failed fail-open, not empty", func(t *testing.T) {
		mp := newRecognizeClient(t, pluginsdk.MediaRecognizeResponse{
			Recognized: false, Degraded: true, ErrorCode: pluginsdk.MediaRecognizeErrUpstreamError,
			Title: "候选", Type: MediaTypeTV,
		}, nil)
		guard := NewRecognitionGuard(mp, 100)
		cfg := DefaultConfig()
		cfg.RecognitionGuardMode = "balanced"
		cfg.RecognitionGuardTMDBRecheckMode = "all"
		sub := &SubscribeRecord{ID: 71, Name: "目标剧", Type: MediaTypeTV, TMDBID: 100, Season: intPtr(1)}
		cand := RecognitionCandidate{Title: "候选", Description: "", MediaType: MediaTypeTV}
		res := guard.runSecondaryDualRoute(context.Background(), cfg, sub, cand)
		if res.Status != "failed" {
			t.Fatalf("degraded recognition must be cached as failed (fail-open), got %+v", res)
		}
		if !strings.Contains(res.Failure, "降级") {
			t.Fatalf("failure reason should mention degraded host recognition: %q", res.Failure)
		}
	})

	t.Run("degraded failure is not negative-cached and retries", func(t *testing.T) {
		hc, host := newSAEV1017Host(t)
		calls := 0
		host.recognizeFn = func(pluginsdk.MediaRecognizeRequest) (int, any) {
			calls++
			if calls == 1 {
				return http.StatusOK, pluginsdk.MediaRecognizeResponse{
					Recognized: false, Degraded: true, ErrorCode: pluginsdk.MediaRecognizeErrUnavailable,
					Title: "目标剧", Type: MediaTypeTV,
				}
			}
			return http.StatusOK, pluginsdk.MediaRecognizeResponse{
				Recognized: true, MediaSource: "themoviedb", MediaID: "200", TMDBID: 200,
				Title: "目标剧", Type: MediaTypeTV,
			}
		}
		mp := NewMPClient(hc, func() Config { return DefaultConfig() })
		guard := NewRecognitionGuard(mp, 100)
		cfg := DefaultConfig()
		cfg.RecognitionGuardMode = "balanced"
		cfg.RecognitionGuardTMDBRecheckMode = "all"
		sub := &SubscribeRecord{ID: 72, Name: "目标剧", Type: MediaTypeTV, TMDBID: 200, Season: intPtr(1)}
		cand := RecognitionCandidate{Title: "目标剧", Description: "", MediaType: MediaTypeTV}
		first := guard.runSecondaryDualRoute(context.Background(), cfg, sub, cand)
		if first.Status != "failed" {
			t.Fatalf("first degraded call should be failed, got %+v", first)
		}
		second := guard.runSecondaryDualRoute(context.Background(), cfg, sub, cand)
		if second.Status != "recognized" || second.TMDBID != 200 {
			t.Fatalf("degraded failure must not be cached; retry should recognize: %+v", second)
		}
		if calls != 2 {
			t.Fatalf("degraded failure should trigger a retry (2 calls), got %d", calls)
		}
	})
}

func TestV1017DownloadHistoryMediaIdentity(t *testing.T) {
	rows := downloadHistoryRowsFromHost([]pluginsdk.DownloadHistoryItem{{
		ID: 1, Title: "下载历史", TMDBID: 100, MediaSource: "bangumi", MediaID: "425998",
		TorrentName: "Torrent.Name", TorrentSite: "站",
	}})
	if len(rows) != 1 || rows[0].MediaSource != "bangumi" || rows[0].MediaID != "425998" {
		t.Fatalf("host history media identity dropped: %+v", rows)
	}
	cases := []struct {
		name string
		row  DownloadHistoryRow
		sub  *SubscribeRecord
		want bool
	}{
		{
			name: "explicit bangumi identity match",
			row:  DownloadHistoryRow{MediaSource: "bangumi", MediaID: "425998", TMDBID: 9999},
			sub:  &SubscribeRecord{MediaSource: "bangumi", MediaID: "425998"},
			want: true,
		},
		{
			name: "tmdb alias identity match",
			row:  DownloadHistoryRow{MediaSource: "tmdb", MediaID: "600"},
			sub:  &SubscribeRecord{MediaSource: "themoviedb", MediaID: "600", TMDBID: 600},
			want: true,
		},
		{
			name: "non-tmdb history must not match different tmdb subscription",
			row:  DownloadHistoryRow{MediaSource: "bangumi", MediaID: "1", TMDBID: 600},
			sub:  &SubscribeRecord{MediaSource: "themoviedb", MediaID: "600", TMDBID: 600},
			want: false,
		},
		{
			name: "legacy history tmdb fallback",
			row:  DownloadHistoryRow{TMDBID: 600},
			sub:  &SubscribeRecord{TMDBID: 600},
			want: true,
		},
		{
			name: "legacy history must not match non-tmdb subscription by tmdbid",
			row:  DownloadHistoryRow{TMDBID: 600},
			sub:  &SubscribeRecord{MediaSource: "bangumi", MediaID: "1", TMDBID: 600},
			want: false,
		},
		{
			name: "title fallback",
			row:  DownloadHistoryRow{Title: "媒体标题"},
			sub:  &SubscribeRecord{Name: "媒体标题"},
			want: true,
		},
		{
			name: "explicit identity mismatch must not fall back to title",
			row:  DownloadHistoryRow{MediaSource: "bangumi", MediaID: "1", Title: "媒体标题"},
			sub:  &SubscribeRecord{Name: "媒体标题", MediaSource: "themoviedb", MediaID: "600", TMDBID: 600},
			want: false,
		},
		{
			name: "explicit history identity may use title fallback for legacy sub without identity",
			row:  DownloadHistoryRow{MediaSource: "bangumi", MediaID: "1", Title: "媒体标题"},
			sub:  &SubscribeRecord{Name: "媒体标题"},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := downloadHistoryMatchesSubscribe(&tc.row, tc.sub); got != tc.want {
				t.Fatalf("match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestV1017DownloadAddedEventUsesTorrentTitleAndMediaIdentity(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.Enabled = true
	subByID := &SubscribeRecord{
		ID: 3001, Name: "媒体标题", Type: MediaTypeTV, TMDBID: 6001,
		MediaSource: "themoviedb", MediaID: "6001", Season: intPtr(1), State: "R",
	}
	subBangumi := &SubscribeRecord{
		ID: 3002, Name: "番剧订阅", Type: MediaTypeTV,
		MediaSource: "bangumi", MediaID: "425998", Season: intPtr(1), State: "R",
	}
	mock.subs[3001] = subByID
	mock.subs[3002] = subBangumi
	ctx := context.Background()

	hashA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventDownloadAdded,
		Payload: map[string]any{
			"subscribe_id":      float64(3001),
			"download_hash":     hashA,
			"downloader":        "qb",
			"title":             "媒体标题",
			"torrent_title":     "Show.S01E02.1080p.WEB-DL",
			"download_episodes": "E02",
			"site_name":         "ExampleSite",
			"media_source":      "tmdb",
			"media_id":          "6001",
			"media_type":        "电视剧",
		},
	}); err != nil {
		t.Fatalf("OnEvent download.added failed: %v", err)
	}
	if !waitForCondition(t, 3*time.Second, func() bool {
		_, ok := p.store.ReadTorrents(ctx)[hashA]
		return ok
	}) {
		t.Fatal("download.added subscribe_id path did not register torrent task")
	}
	taskA := p.store.ReadTorrents(ctx)[hashA]
	if taskA.Title != "Show.S01E02.1080p.WEB-DL" {
		t.Fatalf("torrent task title should use torrent_title, got %q", taskA.Title)
	}
	if taskA.SubscribeID != 3001 || len(taskA.Episodes) != 1 || taskA.Episodes[0] != 2 {
		t.Fatalf("torrent task fields mismatch: %+v", taskA)
	}

	// 无 subscribe_id 时按 #537 透传的规范媒体身份匹配唯一订阅（不再只等轮询）。
	hashB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventDownloadAdded,
		Payload: map[string]any{
			"download_hash":     hashB,
			"downloader":        "qb",
			"title":             "媒体标题",
			"torrent_title":     "Anime.S01E03.1080p",
			"download_episodes": "E03",
			"site_name":         "ExampleSite",
			"media_source":      "bangumi",
			"media_id":          "425998",
			"media_type":        "电视剧",
		},
	}); err != nil {
		t.Fatalf("OnEvent download.added identity fallback failed: %v", err)
	}
	if !waitForCondition(t, 3*time.Second, func() bool {
		_, ok := p.store.ReadTorrents(ctx)[hashB]
		return ok
	}) {
		t.Fatal("download.added media identity fallback did not register torrent task")
	}
	taskB := p.store.ReadTorrents(ctx)[hashB]
	if taskB.SubscribeID != 3002 || taskB.Title != "Anime.S01E03.1080p" {
		t.Fatalf("identity fallback task mismatch: %+v", taskB)
	}

	// 同一媒体身份存在多个订阅时不得猜测归属。
	dup := &SubscribeRecord{
		ID: 3003, Name: "番剧订阅2", Type: MediaTypeTV,
		MediaSource: "bangumi", MediaID: "425998", Season: intPtr(1), State: "R",
	}
	mock.subs[3003] = dup
	hashC := "cccccccccccccccccccccccccccccccccccccccc"
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventDownloadAdded,
		Payload: map[string]any{
			"download_hash": hashC, "title": "媒体标题", "torrent_title": "Anime.S01E04",
			"media_source": "bangumi", "media_id": "425998", "media_type": "电视剧",
		},
	}); err != nil {
		t.Fatalf("OnEvent ambiguous identity failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, ok := p.store.ReadTorrents(ctx)[hashC]; ok {
		t.Fatal("ambiguous media identity must not register a torrent task")
	}
}

func TestV1017InitConvergenceKeepsOneShotSemantics(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	hc, host := newSAEV1017Host(t)
	p, mock := newTestPlugin(now)
	mock.hostBackfillOK = true
	mock.subs[501] = &SubscribeRecord{
		ID: 501, Name: "洗版剧", Type: MediaTypeTV, TMDBID: 5010,
		Season: intPtr(1), TotalEpisode: 12, State: "R", BestVersion: true,
	}
	mock.mediaExists[501] = []int{1, 2}
	counter := &countingListAPI{mockHostAPI: mock}
	p.api = counter
	p.onlyOnceDelay = 300 * time.Millisecond

	raw := DefaultConfig().ToMap()
	raw["enabled"] = true
	raw["onlyonce"] = true
	raw["reset_task"] = true
	raw["backfill_best_version_now"] = true
	raw["new_sub_watch_interval"] = 0
	raw["best_version_type"] = "no"
	raw["verify_enabled"] = false
	raw["pending_download_enabled"] = false
	raw["download_monitor_enabled"] = false
	raw["pause_enhanced_enabled"] = false
	raw["notify"] = false

	ctx := context.Background()
	if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw}); err != nil {
		t.Fatalf("first Init failed: %v", err)
	}
	saved := host.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("Init should persist one-shot resets once, got %d saves", len(saved))
	}
	for _, key := range []string{"onlyonce", "reset_task", "backfill_best_version_now"} {
		if v, ok := saved[0][key].(bool); !ok || v {
			t.Fatalf("Init must persist %s=false, got %#v", key, saved[0][key])
		}
	}
	// #569：重置/回填在后台执行，Init 不等待；等待后台动作完成后校验执行次数。
	if !waitForCondition(t, 5*time.Second, func() bool {
		mock.mu.Lock()
		backfill := len(mock.hostBackfillCalls)
		mock.mu.Unlock()
		return backfill == 1 && host.emptySetCount("subscribes") == 1
	}) {
		t.Fatal("background one-shot reset/backfill did not run after first Init")
	}
	mock.mu.Lock()
	backfillCalls := len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillCalls != 1 {
		t.Fatalf("backfill_best_version_now should run exactly once during first Init, got %d", backfillCalls)
	}
	if got := host.emptySetCount("subscribes"); got != 1 {
		t.Fatalf("reset_task should clear buckets once during first Init, got %d", got)
	}
	afterFirstInitLists := counter.listCalls.Load()
	// reset_task 的 restoreOwnedStatesBeforeReset 与 backfill 各读取一次订阅列表。
	if afterFirstInitLists != 2 {
		t.Fatalf("first Init should list subscriptions twice (reset restore + backfill), got %d", afterFirstInitLists)
	}

	// 模拟宿主 SavePluginConfig 追赶：用插件刚持久化的配置补发第二次收敛 Init。
	if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: saved[0]}); err != nil {
		t.Fatalf("convergence Init failed: %v", err)
	}
	if got := len(host.savedConfigs()); got != 1 {
		t.Fatalf("convergence Init must not persist again, got %d saves", got)
	}
	mock.mu.Lock()
	backfillCalls = len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillCalls != 1 {
		t.Fatalf("convergence Init must not repeat backfill, got %d calls", backfillCalls)
	}
	if got := host.emptySetCount("subscribes"); got != 1 {
		t.Fatalf("convergence Init must not repeat reset_task, got %d clears", got)
	}
	if got := counter.listCalls.Load(); got != afterFirstInitLists {
		t.Fatalf("convergence Init must not re-run backfill/list, calls %d -> %d", afterFirstInitLists, got)
	}
	if p.currentConfig().OnlyOnce {
		t.Fatal("onlyonce must stay cleared after convergence Init")
	}

	// 一次性全量巡检仍应执行一次（不会被第二次收敛 Init 取消，也不会重复）。
	if !waitForCondition(t, 5*time.Second, func() bool { return pluginLastRun(p) != "" }) {
		t.Fatal("onlyonce full check did not run after convergence Init")
	}
	time.Sleep(200 * time.Millisecond)
	mock.mu.Lock()
	backfillCalls = len(mock.hostBackfillCalls)
	mock.mu.Unlock()
	if backfillCalls != 1 {
		t.Fatalf("onlyonce runAllChecks must not trigger extra backfill, got %d", backfillCalls)
	}
	// reset restore 1 次 + backfill 1 次 + runAllChecks 的 meta/common 各 1 次。
	if got := counter.listCalls.Load(); got != 4 {
		t.Fatalf("expected reset+backfill+one full check (4 list calls), got %d", got)
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}

func TestV1017OnlyOnceCancelledByStopAndReset(t *testing.T) {
	cases := []struct {
		name      string
		trigger   func(t *testing.T, p *Plugin, ctx context.Context)
		wantLists int32
	}{
		{
			name: "Stop cancels pending one-shot",
			trigger: func(t *testing.T, p *Plugin, ctx context.Context) {
				if err := p.Stop(ctx); err != nil {
					t.Fatalf("Stop failed: %v", err)
				}
			},
			wantLists: 0,
		},
		{
			name: "plugin.data.reset cancels pending one-shot",
			trigger: func(t *testing.T, p *Plugin, ctx context.Context) {
				if _, err := p.OnPluginDataReset(ctx, pluginsdk.PluginDataResetRequest{}); err != nil {
					t.Fatalf("OnPluginDataReset failed: %v", err)
				}
			},
			// 仅 reset 钩子的 restoreOwnedStatesBeforeReset 读取一次订阅列表。
			wantLists: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
			hc, _ := newSAEV1017Host(t)
			p, mock := newTestPlugin(now)
			mock.subs[601] = &SubscribeRecord{
				ID: 601, Name: "一次性剧", Type: MediaTypeTV, TMDBID: 6010,
				Season: intPtr(1), TotalEpisode: 12, State: "R",
			}
			counter := &countingListAPI{mockHostAPI: mock}
			p.api = counter
			p.onlyOnceDelay = 250 * time.Millisecond

			raw := DefaultConfig().ToMap()
			raw["enabled"] = true
			raw["onlyonce"] = true
			raw["reset_task"] = false
			raw["backfill_best_version_now"] = false
			raw["new_sub_watch_interval"] = 0
			raw["best_version_type"] = "no"
			raw["verify_enabled"] = false
			raw["pending_download_enabled"] = false
			raw["download_monitor_enabled"] = false
			raw["pause_enhanced_enabled"] = false
			raw["notify"] = false

			ctx := context.Background()
			if _, err := p.Init(ctx, hc, pluginsdk.InitRequest{Config: raw}); err != nil {
				t.Fatalf("Init failed: %v", err)
			}
			tc.trigger(t, p, ctx)

			time.Sleep(700 * time.Millisecond)
			if got := pluginLastRun(p); got != "" {
				t.Fatalf("cancelled one-shot must not run full check, lastRun=%q", got)
			}
			if got := counter.listCalls.Load(); got != tc.wantLists {
				t.Fatalf("list calls = %d, want %d (cancelled one-shot must not enter check)", got, tc.wantLists)
			}
			if err := p.Stop(ctx); err != nil {
				t.Fatalf("second Stop failed: %v", err)
			}
		})
	}
}
