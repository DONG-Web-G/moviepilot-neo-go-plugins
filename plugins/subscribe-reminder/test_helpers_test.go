package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type tmdbEpisodeCall struct {
	ID           int
	Season       *int
	EpisodeGroup string
}

type fakeHost struct {
	mu sync.Mutex

	// config（宿主 /host/v1/config：ETag + If-Match CAS 语义，与最新宿主 c89204b 一致）
	hostCfg      map[string]any
	rev          int
	saveErr      error
	saveAttempts int
	saved        []map[string]any
	// 冲突注入：为 true 时下一次 ConfigSaveIfMatch 以 412 拒绝并模拟宿主管理员并发写入。
	conflictOnce bool
	readErr      error

	// subscriptions
	listErr   error
	subs      []pluginsdk.SubscribeItem
	listCalls int

	// identity conversion (ConvertMediaIdentity)
	convertFn    func(req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error)
	convertCalls []pluginsdk.MediaIdentityConvertRequest

	// episodes
	episodesFn   func(tmdbID int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error)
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

	// host capabilities（coreVersion 为空时返回 nil，模拟不支持/未探测）
	coreVersion string
}

func newFakeHost() *fakeHost {
	return &fakeHost{}
}

// ConfigGetWithRevision 模拟宿主 GET /host/v1/config 返回当前配置与 ETag 修订号。
func (f *fakeHost) ConfigGetWithRevision(_ context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, "", f.readErr
	}
	if f.rev == 0 {
		f.rev = 1
	}
	out := make(map[string]any, len(f.hostCfg))
	for k, v := range f.hostCfg {
		out[k] = v
	}
	return out, `"` + strconv.Itoa(f.rev) + `"`, nil
}

// ConfigSaveIfMatch 模拟宿主 PUT /host/v1/config 的 If-Match 乐观锁：
// 修订号不匹配返回 412 ConfigConflictError；成功后记录被写入的完整配置（overlay 结果）。
func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveAttempts++
	if f.rev == 0 {
		f.rev = 1
	}
	if f.conflictOnce {
		f.conflictOnce = false
		if f.hostCfg == nil {
			f.hostCfg = map[string]any{}
		}
		f.hostCfg["concurrent_admin_key"] = "kept"
		f.rev++
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed}
	}
	if strings.Trim(ifMatch, `"`) != strconv.Itoa(f.rev) {
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed}
	}
	if f.saveErr != nil {
		return "", f.saveErr
	}
	copied := make(map[string]any, len(cfg))
	for k, v := range cfg {
		copied[k] = v
	}
	f.saved = append(f.saved, copied)
	f.hostCfg = copied
	f.rev++
	return `"` + strconv.Itoa(f.rev) + `"`, nil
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

func (f *fakeHost) ConvertMediaIdentity(_ context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
	f.mu.Lock()
	f.convertCalls = append(f.convertCalls, req)
	fn := f.convertFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return nil, nil
}

func (f *fakeHost) GetTMDBTVEpisodesWithOptions(_ context.Context, tmdbID int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
	f.mu.Lock()
	f.episodeCalls = append(f.episodeCalls, tmdbEpisodeCall{ID: tmdbID, Season: opts.Season, EpisodeGroup: opts.EpisodeGroup})
	fn := f.episodesFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tmdbID, opts)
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

func (f *fakeHost) GetHostCapabilities(_ context.Context) (*pluginsdk.HostCapabilitiesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.TrimSpace(f.coreVersion) == "" {
		return nil, nil
	}
	return &pluginsdk.HostCapabilitiesResponse{CoreVersion: f.coreVersion, APIVersion: 1}, nil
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

func (f *fakeHost) convertRequests() []pluginsdk.MediaIdentityConvertRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginsdk.MediaIdentityConvertRequest(nil), f.convertCalls...)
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

// capturedLog records one structured plugin log line emitted through the
// logInfo/logWarn/logError indirection.
type capturedLog struct {
	Level  string
	Msg    string
	Fields map[string]any
}

// logCapture swaps the plugin log sinks for in-memory collectors so tests can
// assert WARN ("无法转换为有效 TMDB 身份") vs ERROR ("订阅 X 更新查询失败")
// classification.
type logCapture struct {
	mu   sync.Mutex
	logs []capturedLog
}

func capturePluginLogs(t *testing.T) *logCapture {
	t.Helper()
	cap := &logCapture{}
	record := func(level string) func(string, ...map[string]any) {
		return func(msg string, fields ...map[string]any) {
			var merged map[string]any
			if len(fields) > 0 && fields[0] != nil {
				merged = make(map[string]any, len(fields[0]))
				for k, v := range fields[0] {
					merged[k] = v
				}
			}
			cap.mu.Lock()
			cap.logs = append(cap.logs, capturedLog{Level: level, Msg: msg, Fields: merged})
			cap.mu.Unlock()
		}
	}
	origInfo, origWarn, origError := logInfo, logWarn, logError
	logInfo, logWarn, logError = record("INFO"), record("WARN"), record("ERROR")
	t.Cleanup(func() {
		logInfo, logWarn, logError = origInfo, origWarn, origError
	})
	return cap
}

func (c *logCapture) entries() []capturedLog {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedLog(nil), c.logs...)
}

// has reports whether any captured log at the given level contains substr.
func (c *logCapture) has(level, substr string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.logs {
		if entry.Level == level && strings.Contains(entry.Msg, substr) {
			return true
		}
	}
	return false
}

// anyMessageContaining reports whether any level logged substr.
func (c *logCapture) anyMessageContaining(substr string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.logs {
		if strings.Contains(entry.Msg, substr) {
			return true
		}
	}
	return false
}

// countContaining reports how many captured log lines contain substr at any level.
func (c *logCapture) countContaining(substr string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, entry := range c.logs {
		if strings.Contains(entry.Msg, substr) {
			count++
		}
	}
	return count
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
