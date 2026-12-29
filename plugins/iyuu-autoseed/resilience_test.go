package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- 测试环境辅助 ----------------

func saveIYUUResilienceGlobals(t *testing.T) {
	t.Helper()
	oldBase := iyuuBaseURL
	oldTimeout := iyuuHTTPTimeout
	oldRetry := iyuuRetryBackoff
	oldThrottles := append([]time.Duration(nil), iyuuThrottleBackoffs...)
	oldWait := iyuuWait
	t.Cleanup(func() {
		iyuuBaseURL = oldBase
		iyuuHTTPTimeout = oldTimeout
		iyuuRetryBackoff = oldRetry
		iyuuThrottleBackoffs = oldThrottles
		iyuuWait = oldWait
	})
}

// stubIYUUWait 记录退避时长但不真正等待，避免单测被 10/20/30 秒频控退避拖慢。
func stubIYUUWait(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	iyuuWait = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		waits = append(waits, d)
		return nil
	}
	return &waits
}

// ---------------- 请求级重试/退避 ----------------

func TestIYUURequestRetriesTimeoutThenSucceeds(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)
	iyuuRetryBackoff = 7 * time.Millisecond
	// 留足本地服务响应余量，避免 CI 繁忙时第二次请求也被误判超时。
	iyuuHTTPTimeout = 300 * time.Millisecond

	var mu sync.Mutex
	var timestamps []int64
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		attempts++
		n := attempts
		if v, ok := body["timestamp"].(float64); ok {
			timestamps = append(timestamps, int64(v))
		}
		mu.Unlock()
		if n == 1 {
			// 模拟 IYUU 高峰期读超时：不写响应头，等待客户端超时。
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"ok":true}}`))
	}))
	defer srv.Close()
	iyuuBaseURL = srv.URL

	var out map[string]any
	err := iyuuReq(context.Background(), &http.Client{Timeout: iyuuHTTPTimeout}, "token", http.MethodPost,
		"/reseed/index/index", map[string]any{"timestamp": int64(1)}, &out)
	if err != nil {
		t.Fatalf("timeout retry should succeed: %v", err)
	}
	if out["ok"] != true {
		t.Fatalf("response data not decoded: %#v", out)
	}
	mu.Lock()
	gotAttempts := attempts
	gotTS := append([]int64(nil), timestamps...)
	mu.Unlock()
	if gotAttempts != 2 {
		t.Fatalf("expected exactly two attempts (initial + one retry), got %d", gotAttempts)
	}
	if len(gotTS) != 2 || gotTS[0] != 1 || gotTS[1] <= gotTS[0] {
		t.Fatalf("retry must refresh timestamp, got %v", gotTS)
	}
	if len(*waits) != 1 || (*waits)[0] != iyuuRetryBackoff {
		t.Fatalf("expected one %v retry wait, got %v", iyuuRetryBackoff, *waits)
	}
}

func TestIYUURequestRetriesConnectionResetThenSucceeds(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)
	iyuuRetryBackoff = 3 * time.Millisecond

	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "hijack unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer srv.Close()
	iyuuBaseURL = srv.URL

	var out map[string]any
	err := iyuuReq(context.Background(), &http.Client{Timeout: 2 * time.Second}, "token", http.MethodPost,
		"/reseed/index/index", map[string]any{"timestamp": time.Now().Unix()}, &out)
	if err != nil {
		t.Fatalf("connection reset retry should succeed: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Fatalf("expected two attempts after connection reset, got %d", got)
	}
	if len(*waits) != 1 || (*waits)[0] != iyuuRetryBackoff {
		t.Fatalf("expected one %v retry wait, got %v", iyuuRetryBackoff, *waits)
	}
}

func TestIYUURequestNoResponseRetryIsBounded(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)
	iyuuRetryBackoff = 11 * time.Millisecond

	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "hijack unavailable", http.StatusInternalServerError)
	}))
	defer srv.Close()
	iyuuBaseURL = srv.URL

	err := iyuuReq(context.Background(), &http.Client{Timeout: 2 * time.Second}, "token", http.MethodPost,
		"/reseed/index/index", map[string]any{"timestamp": time.Now().Unix()}, nil)
	if err == nil {
		t.Fatal("persistent no-response must return an error")
	}
	if !errors.Is(err, errIYUUNoResponse) {
		t.Fatalf("error must be classified as no-response, got %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Fatalf("no-response retry must be bounded to two attempts, got %d", got)
	}
	if len(*waits) != 1 || (*waits)[0] != iyuuRetryBackoff {
		t.Fatalf("expected one %v retry wait, got %v", iyuuRetryBackoff, *waits)
	}
	if got := classifyIYUUBatchError(err); got != iyuuBatchErrorSoft {
		t.Fatalf("exhausted no-response must be a recoverable batch error, got %q", got)
	}
}

func TestIYUURequestBacksOffOnThrottle(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)
	iyuuRetryBackoff = 2 * time.Second
	iyuuThrottleBackoffs = []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second}

	var mu sync.Mutex
	var timestamps []int64
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		attempts++
		n := attempts
		if v, ok := body["timestamp"].(float64); ok {
			timestamps = append(timestamps, int64(v))
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":429,"msg":"访问频率过快"}`))
		case 2:
			_, _ = w.Write([]byte(`{"code":429,"msg":"访问频率过快"}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{"ok":true}}`))
		}
	}))
	defer srv.Close()
	iyuuBaseURL = srv.URL

	var out map[string]any
	err := iyuuReq(context.Background(), &http.Client{Timeout: 2 * time.Second}, "token", http.MethodPost,
		"/reseed/index/index", map[string]any{"timestamp": int64(1)}, &out)
	if err != nil {
		t.Fatalf("throttle backoff retry should succeed: %v", err)
	}
	mu.Lock()
	gotAttempts := attempts
	gotTS := append([]int64(nil), timestamps...)
	mu.Unlock()
	if gotAttempts != 3 {
		t.Fatalf("throttle retries must not consume regular attempts; want 3 sends, got %d", gotAttempts)
	}
	if len(*waits) != 2 || (*waits)[0] != 10*time.Second || (*waits)[1] != 20*time.Second {
		t.Fatalf("expected 10s then 20s throttle backoff, got %v", *waits)
	}
	if len(gotTS) != 3 || gotTS[0] != 1 || gotTS[1] <= gotTS[0] || gotTS[2] <= gotTS[0] {
		t.Fatalf("throttle retry must refresh timestamp, got %v", gotTS)
	}
}

func TestIYUURequestThrottleBackoffIsBounded(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)
	iyuuThrottleBackoffs = []time.Duration{1 * time.Second, 2 * time.Second, 3 * time.Second}

	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":429,"msg":"访问频率过快"}`))
	}))
	defer srv.Close()
	iyuuBaseURL = srv.URL

	err := iyuuReq(context.Background(), &http.Client{Timeout: 2 * time.Second}, "token", http.MethodPost,
		"/reseed/index/index", map[string]any{"timestamp": time.Now().Unix()}, nil)
	if err == nil {
		t.Fatal("persistent throttle must return an error")
	}
	if !isIYUUThrottleError(err) {
		t.Fatalf("error should remain recognizable as throttle, got %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 4 {
		t.Fatalf("expected initial + three throttle retries = 4 sends, got %d", got)
	}
	if len(*waits) != 3 {
		t.Fatalf("expected three throttle waits, got %v", *waits)
	}
	if got := classifyIYUUBatchError(err); got != iyuuBatchErrorAPI {
		t.Fatalf("exhausted throttle must abort as API error, got %q", got)
	}
}

func TestIYUURequestDoesNotRetryAuthOrAPIErrors(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)

	cases := []struct {
		name      string
		status    int
		body      string
		wantClass string
	}{
		{"http 401", http.StatusUnauthorized, `{"success":false,"message":"unauthorized"}`, iyuuBatchErrorAuth},
		{"http 403", http.StatusForbidden, `{"success":false,"message":"forbidden"}`, iyuuBatchErrorAuth},
		{"business 403", http.StatusOK, `{"code":403,"msg":"缺少token"}`, iyuuBatchErrorAuth},
		{"http 500", http.StatusInternalServerError, `{"success":false,"message":"internal error"}`, iyuuBatchErrorAPI},
		{"business 400", http.StatusOK, `{"code":400,"msg":"参数错误"}`, iyuuBatchErrorAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&attempts, 1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			iyuuBaseURL = srv.URL
			beforeWaits := len(*waits)

			err := iyuuReq(context.Background(), &http.Client{Timeout: 2 * time.Second}, "token", http.MethodPost,
				"/reseed/index/index", map[string]any{"timestamp": time.Now().Unix()}, nil)
			if err == nil {
				t.Fatal("non-retryable error must be returned")
			}
			if got := atomic.LoadInt32(&attempts); got != 1 {
				t.Fatalf("non-retryable error must not be retried, got %d attempts", got)
			}
			if got := classifyIYUUBatchError(err); got != tc.wantClass {
				t.Fatalf("classify = %q, want %q (err=%v)", got, tc.wantClass, err)
			}
			if len(*waits) != beforeWaits {
				t.Fatalf("non-retryable error must not trigger any backoff wait, got %v", *waits)
			}
		})
	}
}

func TestIYUURequestStopsOnContextCancel(t *testing.T) {
	saveIYUUResilienceGlobals(t)
	waits := stubIYUUWait(t)

	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	iyuuBaseURL = srv.URL

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := iyuuReq(ctx, &http.Client{Timeout: 5 * time.Second}, "token", http.MethodPost,
		"/reseed/index/index", map[string]any{"timestamp": time.Now().Unix()}, nil)
	if err == nil {
		t.Fatal("canceled request must return an error")
	}
	if ctx.Err() == nil {
		t.Fatal("test context should have expired")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("canceled request took too long: %v", elapsed)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("canceled request must not be retried, got %d attempts", got)
	}
	if len(*waits) != 0 {
		t.Fatalf("canceled request must not wait/retry, got waits %v", *waits)
	}
}

func TestSleepWithContextStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if err := sleepWithContext(ctx, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleep should stop with context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("canceled sleep took too long: %v", elapsed)
	}
	if err := sleepWithContext(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("already-canceled context must fail immediately, got %v", err)
	}
}

func TestClassifyIYUUBatchError(t *testing.T) {
	noResp := fmt.Errorf("%w: %w", errIYUUNoResponse, context.DeadlineExceeded)
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"timestamp code", errors.New("IYUU 接口返回 code=400: 时间戳已过期"), iyuuBatchErrorSoft},
		{"timestamp http", errors.New("IYUU 接口 HTTP 400: 时间戳已过期"), iyuuBatchErrorSoft},
		{"no response", noResp, iyuuBatchErrorSoft},
		{"http 429", errors.New("IYUU 接口 HTTP 429: 访问频率过快"), iyuuBatchErrorAPI},
		{"business 429", errors.New("IYUU 接口返回 code=429: 访问频率过快"), iyuuBatchErrorAPI},
		{"http 401", errors.New("IYUU 接口 HTTP 401: unauthorized"), iyuuBatchErrorAuth},
		{"http 403", errors.New("IYUU 接口 HTTP 403: forbidden"), iyuuBatchErrorAuth},
		{"missing token", errors.New("IYUU 接口返回 code=401: 缺少token"), iyuuBatchErrorAuth},
		{"http 404", errors.New("IYUU 接口 HTTP 404: not found"), iyuuBatchErrorEmpty},
		{"business 404", errors.New("IYUU 接口返回 code=404: 未查询到可辅种数据"), iyuuBatchErrorEmpty},
		{"http 500", errors.New("IYUU 接口 HTTP 500: internal error"), iyuuBatchErrorAPI},
		{"business 500", errors.New("IYUU 接口返回 code=500: server error"), iyuuBatchErrorAPI},
		{"business 400 other", errors.New("IYUU 接口返回 code=400: 参数错误"), iyuuBatchErrorAPI},
		{"json parse", errors.New("IYUU 响应解析失败 (HTTP 200): <html>"), iyuuBatchErrorAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyIYUUBatchError(tc.err); got != tc.want {
				t.Fatalf("classifyIYUUBatchError(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// ---------------- 批次循环 / runReseed 集成测试 ----------------

const iyuuTestBatchSize = 50

func iyuuTestHashes(n int) []string {
	hashes := make([]string, n)
	for i := range hashes {
		hashes[i] = fmt.Sprintf("%040x", i+1)
	}
	return hashes
}

// scriptedIYUUServer 模拟 IYUU API：站点清单、站点上报固定成功，按批次脚本返回响应。
// 行为：ok（空数据）/ empty（404 空批次）/ auth（401）/ api（500）/ reset（连接重置）/
// timeout（读超时）/ throttle（429 频控）。同一批次多次请求时，脚本按序执行，超出后重复最后一个行为。
type scriptedIYUUServer struct {
	mu        sync.Mutex
	calls     map[int]int
	behaviors map[int][]string
	hashBatch map[string]int
	srv       *httptest.Server
}

func newScriptedIYUUServer(t *testing.T, hashes []string, behaviors map[int][]string) *scriptedIYUUServer {
	t.Helper()
	s := &scriptedIYUUServer{
		calls:     map[int]int{},
		behaviors: behaviors,
		hashBatch: map[string]int{},
	}
	for i, h := range hashes {
		s.hashBatch[h] = i/iyuuTestBatchSize + 1
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *scriptedIYUUServer) writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (s *scriptedIYUUServer) nextBehavior(batch int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[batch]++
	n := s.calls[batch]
	list := s.behaviors[batch]
	if len(list) == 0 {
		return "ok"
	}
	if n > len(list) {
		return list[len(list)-1]
	}
	return list[n-1]
}

func (s *scriptedIYUUServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/reseed/sites/index":
		s.writeJSON(w, http.StatusOK, `{"code":0,"data":{"sites":[{"id":1,"site":"pt.example","base_url":"pt.example"}]}}`)
	case "/reseed/sites/reportExisting":
		s.writeJSON(w, http.StatusOK, `{"code":0,"data":{"sid_sha1":"test-sid-sha1"}}`)
	case "/reseed/index/index":
		var payload struct {
			Hash string `json:"hash"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		var hashes []string
		if err := json.Unmarshal([]byte(payload.Hash), &hashes); err != nil || len(hashes) == 0 {
			http.Error(w, "bad hash list", http.StatusBadRequest)
			return
		}
		batch := s.hashBatch[hashes[0]]
		switch s.nextBehavior(batch) {
		case "ok":
			s.writeJSON(w, http.StatusOK, `{"code":0,"data":{}}`)
		case "empty":
			s.writeJSON(w, http.StatusOK, `{"code":404,"msg":"未查询到可辅种数据"}`)
		case "auth":
			s.writeJSON(w, http.StatusUnauthorized, `{"code":401,"msg":"缺少token"}`)
		case "api":
			s.writeJSON(w, http.StatusInternalServerError, `{"code":500,"msg":"internal error"}`)
		case "throttle":
			s.writeJSON(w, http.StatusTooManyRequests, `{"code":429,"msg":"访问频率过快"}`)
		case "reset":
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "hijack unavailable", http.StatusInternalServerError)
		case "timeout":
			// 不写响应头，等待客户端超时或连接关闭。
			select {
			case <-r.Context().Done():
			case <-time.After(1500 * time.Millisecond):
			}
		default:
			s.writeJSON(w, http.StatusInternalServerError, `{"code":500,"msg":"unknown scripted behavior"}`)
		}
	default:
		http.NotFound(w, r)
	}
}

func (s *scriptedIYUUServer) callCounts() map[int]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int]int, len(s.calls))
	for k, v := range s.calls {
		out[k] = v
	}
	return out
}

func (s *scriptedIYUUServer) totalCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, v := range s.calls {
		total += v
	}
	return total
}

type iyuuReseedRun struct {
	plugin *Plugin
	mock   *mockHostBridge
	server *scriptedIYUUServer
	msg    string
	err    error
}

func prepareIYUUIntegrationGlobals(t *testing.T) {
	t.Helper()
	saveIYUUResilienceGlobals(t)
	iyuuHTTPTimeout = 300 * time.Millisecond
	iyuuRetryBackoff = 5 * time.Millisecond
	iyuuThrottleBackoffs = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
}

// startIYUUReseedRun 构造带宿主 mock 与脚本化 IYUU API 的单下载器运行环境，并执行一轮 runReseed。
// pausedHash 非空时，该种子在宿主快照中为暂停且已完成，并预先登记到待校验队列。
func startIYUUReseedRun(t *testing.T, hashes []string, behaviors map[int][]string, pausedHash string, hostSites ...pluginsdk.SiteSummary) *iyuuReseedRun {
	t.Helper()
	prepareIYUUIntegrationGlobals(t)

	torrents := make([]map[string]any, 0, len(hashes))
	for _, h := range hashes {
		state := "uploading"
		if pausedHash != "" && h == pausedHash {
			state = "paused"
		}
		torrents = append(torrents, map[string]any{
			"hash": h, "name": "t-" + h[:8], "progress": 100.0, "state": state,
			"save_path": "/downloads", "size": int64(2 * 1024 * 1024 * 1024),
		})
	}

	cliHost, mock := newMockHostClient(t)
	mock.mu.Lock()
	mock.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent", Torrents: torrents}}
	mock.sites = hostSites
	mock.mu.Unlock()

	server := newScriptedIYUUServer(t, hashes, behaviors)
	iyuuBaseURL = server.srv.URL

	p := NewPlugin()
	p.mu.Lock()
	p.host = cliHost
	p.cfg.Enabled = true
	p.cfg.Token = "iyuu-token"
	p.cfg.Notify = true
	p.cfg.HostDownloaders = "qb"
	if pausedHash != "" {
		ck := recheckCompositeKey("qb", pausedHash)
		p.recheckSet[ck] = true
		p.recheckOwner[ck] = "qb"
	}
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	msg, err := p.runReseed(ctx)
	return &iyuuReseedRun{plugin: p, mock: mock, server: server, msg: msg, err: err}
}

func (r *iyuuReseedRun) history() []HistoryItem {
	r.plugin.mu.RLock()
	defer r.plugin.mu.RUnlock()
	return append([]HistoryItem(nil), r.plugin.history...)
}

func (r *iyuuReseedRun) historyBySite(site string) []HistoryItem {
	var out []HistoryItem
	for _, h := range r.history() {
		if h.Site == site {
			out = append(out, h)
		}
	}
	return out
}

func (r *iyuuReseedRun) notifications() []pluginsdk.NotifyMessageRequest {
	r.mock.mu.Lock()
	defer r.mock.mu.Unlock()
	return append([]pluginsdk.NotifyMessageRequest(nil), r.mock.notifyReqs...)
}

func (r *iyuuReseedRun) controlCalls() int {
	r.mock.mu.Lock()
	defer r.mock.mu.Unlock()
	return len(r.mock.controlReqs)
}

func (r *iyuuReseedRun) recheckPending() int {
	r.plugin.mu.RLock()
	defer r.plugin.mu.RUnlock()
	return len(r.plugin.recheckSet)
}

func assertIYUUBatchCalls(t *testing.T, got map[int]int, want map[int]int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("batch call map = %v, want %v", got, want)
	}
	for batch, n := range want {
		if got[batch] != n {
			t.Fatalf("batch %d requests = %d, want %d (all=%v)", batch, got[batch], n, got)
		}
	}
}

func TestRunReseedRetriesTransientTimeoutOnce(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize)
	run := startIYUUReseedRun(t, hashes, map[int][]string{1: {"timeout", "ok"}}, "")
	if run.err != nil {
		t.Fatalf("runReseed failed: %v", run.err)
	}
	if !strings.Contains(run.msg, "IYUU 辅种完成") || strings.Contains(run.msg, "接口失败") || strings.Contains(run.msg, "中止") {
		t.Fatalf("transient timeout recovered by one retry must look successful, msg=%q", run.msg)
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 2})
	if rows := run.historyBySite("IYUU API"); len(rows) != 0 {
		t.Fatalf("recovered retry must not leave API failure history, got %+v", rows)
	}
	if n := len(run.notifications()); n != 0 {
		t.Fatalf("recovered retry without results must not notify, got %d", n)
	}
}

func TestRunReseedToleratesTwoSoftFailuresAndContinues(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize*3 + 1) // 4 批
	pausedHash := hashes[10]                          // 抖动被容忍时应继续执行本轮校验检查
	behaviors := map[int][]string{
		1: {"reset"},   // 2 次尝试均失败 -> 抖动 1
		2: {"timeout"}, // 2 次尝试均超时 -> 抖动 2
		3: {"ok"},      // 继续处理
		4: {"empty"},   // 空批次 404 不得记为接口失败
	}
	run := startIYUUReseedRun(t, hashes, behaviors, pausedHash)
	if run.err != nil {
		t.Fatalf("runReseed failed: %v", run.err)
	}
	if !strings.Contains(run.msg, "IYUU 辅种完成") ||
		!strings.Contains(run.msg, "接口失败 2 批") ||
		!strings.Contains(run.msg, "接口抖动 2 次已跳过对应批次") ||
		!strings.Contains(run.msg, "空批次 1 批") ||
		strings.Contains(run.msg, "中止") {
		t.Fatalf("two soft failures should be tolerated and reported, msg=%q", run.msg)
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 2, 2: 2, 3: 1, 4: 1})
	if got := run.server.totalCalls(); got != 6 {
		t.Fatalf("total batch requests = %d, want 6", got)
	}

	apiRows := run.historyBySite("IYUU API")
	if len(apiRows) != 2 {
		t.Fatalf("want 2 API failure rows (empty batch is not a failure), got %+v", apiRows)
	}
	// 历史记录按时间倒序（最新在前），这里按内容集合断言。
	joinedStatus := ""
	for _, row := range apiRows {
		if !strings.Contains(row.Status, "查询失败") {
			t.Fatalf("unexpected soft failure row: %+v", row)
		}
		joinedStatus += row.Status + "\n"
	}
	for _, want := range []string{"接口抖动 1/2", "接口抖动 2/2"} {
		if !strings.Contains(joinedStatus, want) {
			t.Fatalf("soft failure history missing %q: %s", want, joinedStatus)
		}
	}
	if n := run.controlCalls(); n != 1 {
		t.Fatalf("tolerated soft failures must still run checkRecheck, want 1 start call, got %d", n)
	}
	if pending := run.recheckPending(); pending != 0 {
		t.Fatalf("checkRecheck should clear the completed paused torrent, pending=%d", pending)
	}
	if rows := run.historyBySite("校验检查"); len(rows) != 0 {
		t.Fatalf("tolerated soft failures must not skip recheck, got %+v", rows)
	}

	notes := run.notifications()
	if len(notes) != 1 {
		t.Fatalf("expected one completion notification, got %d", len(notes))
	}
	if notes[0].Title != "🌱 IYUU 自动辅种完成" {
		t.Fatalf("notification title = %q", notes[0].Title)
	}
	if !strings.Contains(notes[0].Text, "接口抖动 2 次") || !strings.Contains(notes[0].Text, "接口请求失败 **2** 批") {
		t.Fatalf("notification text missing soft-failure summary: %s", notes[0].Text)
	}
	if strings.Contains(notes[0].Text, "中止") {
		t.Fatalf("tolerated soft failures must not be reported as aborted: %s", notes[0].Text)
	}
}

func TestRunReseedAbortsAfterSoftFailureLimitAndSkipsRecheck(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize*3 + 1) // 4 批
	pausedHash := hashes[120]                         // 位于第 3 批，待校验队列中应被本轮跳过
	behaviors := map[int][]string{
		1: {"reset"},   // 抖动 1
		2: {"timeout"}, // 抖动 2
		3: {"reset"},   // 抖动 3 -> 超过容忍次数 2，中止
		4: {"ok"},      // 不应再请求
	}
	run := startIYUUReseedRun(t, hashes, behaviors, pausedHash)
	if run.err != nil {
		t.Fatalf("aborted run should still complete normally, err=%v", run.err)
	}
	for _, want := range []string{
		"IYUU 辅种中止", "接口失败 3 批", "接口连续抖动超过容忍次数", "下一轮将重试", "剩余 1 批本轮跳过",
	} {
		if !strings.Contains(run.msg, want) {
			t.Fatalf("abort message missing %q: %s", want, run.msg)
		}
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 2, 2: 2, 3: 2})
	if got := run.server.totalCalls(); got != 6 {
		t.Fatalf("aborted run should stop after 6 batch requests, got %d", got)
	}

	apiRows := run.historyBySite("IYUU API")
	if len(apiRows) != 3 {
		t.Fatalf("want 3 API failure rows, got %+v", apiRows)
	}
	// 历史记录按时间倒序：最新一条即第 3 次抖动触发中止的记录。
	if !strings.Contains(apiRows[0].Status, "接口连续抖动超过容忍次数（2 次），中止本轮") ||
		!strings.Contains(apiRows[0].Torrent, "批次 3/4") {
		t.Fatalf("third soft failure should abort the run, got %+v", apiRows[0])
	}
	checkRows := run.historyBySite("校验检查")
	if len(checkRows) != 1 || !strings.Contains(checkRows[0].Status, "跳过校验检查") {
		t.Fatalf("aborted run must skip recheck and record it, got %+v", checkRows)
	}
	if pending := run.recheckPending(); pending != 1 {
		t.Fatalf("pending recheck queue must be preserved on abort, got %d", pending)
	}
	if n := run.controlCalls(); n != 0 {
		t.Fatalf("aborted run must not start/control torrents via checkRecheck, got %d calls", n)
	}

	notes := run.notifications()
	if len(notes) != 1 {
		t.Fatalf("expected one abort notification, got %d", len(notes))
	}
	if notes[0].Title != "⚠️ IYUU 自动辅种中止" {
		t.Fatalf("notification title = %q", notes[0].Title)
	}
	for _, want := range []string{
		"接口请求失败 **3** 批（剩余 **1** 批本轮跳过）",
		"本轮因 IYUU 接口连续抖动超过容忍次数（2 次）中止，下一轮会重试",
	} {
		if !strings.Contains(notes[0].Text, want) {
			t.Fatalf("abort notification missing %q: %s", want, notes[0].Text)
		}
	}
}

func TestRunReseedAbortsImmediatelyOnAuthFailure(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize*2 + 1) // 3 批
	run := startIYUUReseedRun(t, hashes, map[int][]string{1: {"auth"}}, "")
	if run.err != nil {
		t.Fatalf("auth abort should still complete normally, err=%v", run.err)
	}
	for _, want := range []string{
		"IYUU 辅种中止", "接口失败 1 批", "因 IYUU 鉴权失败中止（请检查 Token）", "剩余 2 批本轮跳过",
	} {
		if !strings.Contains(run.msg, want) {
			t.Fatalf("auth abort message missing %q: %s", want, run.msg)
		}
	}
	if strings.Contains(run.msg, "下一轮将重试") {
		t.Fatalf("auth abort must not promise automatic retry: %s", run.msg)
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 1})
	apiRows := run.historyBySite("IYUU API")
	if len(apiRows) != 1 || !strings.Contains(apiRows[0].Status, "IYUU 鉴权失败，中止本轮") {
		t.Fatalf("unexpected auth failure history: %+v", apiRows)
	}
	notes := run.notifications()
	if len(notes) != 1 || notes[0].Title != "⚠️ IYUU 自动辅种中止" {
		t.Fatalf("unexpected abort notification: %+v", notes)
	}
	if !strings.Contains(notes[0].Text, "鉴权失败中止，请检查插件内的 IYUU 令牌") ||
		!strings.Contains(notes[0].Text, "剩余 **2** 批本轮跳过") {
		t.Fatalf("auth notification missing reason/skip count: %s", notes[0].Text)
	}
}

func TestRunReseedAbortsImmediatelyOnAPIError(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize*2 + 1) // 3 批
	run := startIYUUReseedRun(t, hashes, map[int][]string{1: {"api"}}, "")
	if run.err != nil {
		t.Fatalf("API abort should still complete normally, err=%v", run.err)
	}
	for _, want := range []string{
		"IYUU 辅种中止", "接口失败 1 批", "因 IYUU 接口异常中止，下一轮将重试", "剩余 2 批本轮跳过",
	} {
		if !strings.Contains(run.msg, want) {
			t.Fatalf("API abort message missing %q: %s", want, run.msg)
		}
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 1})
	apiRows := run.historyBySite("IYUU API")
	if len(apiRows) != 1 || !strings.Contains(apiRows[0].Status, "查询失败，中止本轮") {
		t.Fatalf("unexpected API failure history: %+v", apiRows)
	}
	notes := run.notifications()
	if len(notes) != 1 || !strings.Contains(notes[0].Text, "本轮因 IYUU 接口异常中止，下一轮会重试") {
		t.Fatalf("unexpected API abort notification: %+v", notes)
	}
}

func TestRunReseedSoftFailureBudgetIsCumulativeAcrossRun(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize*3 + 1) // 4 批
	behaviors := map[int][]string{
		1: {"reset"}, // 抖动 1
		2: {"ok"},    // 成功批次不重置整轮容忍计数
		3: {"reset"}, // 抖动 2
		4: {"reset"}, // 抖动 3 -> 最后一批中止，无剩余批次
	}
	run := startIYUUReseedRun(t, hashes, behaviors, "")
	if run.err != nil {
		t.Fatalf("aborted run should still complete normally, err=%v", run.err)
	}
	for _, want := range []string{
		"IYUU 辅种中止", "接口失败 3 批", "因 IYUU 接口连续抖动超过容忍次数中止，下一轮将重试",
	} {
		if !strings.Contains(run.msg, want) {
			t.Fatalf("cumulative abort message missing %q: %s", want, run.msg)
		}
	}
	if strings.Contains(run.msg, "本轮跳过") {
		t.Fatalf("abort on the last batch must not claim skipped batches: %s", run.msg)
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 2, 2: 1, 3: 2, 4: 2})
	if got := run.server.totalCalls(); got != 7 {
		t.Fatalf("total batch requests = %d, want 7", got)
	}
	apiRows := run.historyBySite("IYUU API")
	if len(apiRows) != 3 {
		t.Fatalf("want 3 API failure rows, got %+v", apiRows)
	}
	if !strings.Contains(apiRows[0].Status, "接口连续抖动超过容忍次数（2 次），中止本轮") ||
		!strings.Contains(apiRows[0].Torrent, "批次 4/4") {
		t.Fatalf("last-batch abort history unexpected: %+v", apiRows[0])
	}
	notes := run.notifications()
	if len(notes) != 1 || notes[0].Title != "⚠️ IYUU 自动辅种中止" {
		t.Fatalf("unexpected abort notification: %+v", notes)
	}
	if !strings.Contains(notes[0].Text, "接口请求失败 **3** 批") ||
		strings.Contains(notes[0].Text, "剩余 **0**") {
		t.Fatalf("last-batch abort notification should omit zero skipped batches: %s", notes[0].Text)
	}
}

func TestRunReseedTreatsEmptyBatchesAsNonFailure(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize*2 + 1) // 3 批
	behaviors := map[int][]string{1: {"empty"}, 2: {"empty"}, 3: {"empty"}}
	run := startIYUUReseedRun(t, hashes, behaviors, "")
	if run.err != nil {
		t.Fatalf("runReseed failed: %v", run.err)
	}
	if !strings.Contains(run.msg, "IYUU 辅种完成") || strings.Contains(run.msg, "接口失败") || strings.Contains(run.msg, "中止") {
		t.Fatalf("404 empty batches must not be reported as failures, msg=%q", run.msg)
	}
	if !strings.Contains(run.msg, "空批次 3 批") {
		t.Fatalf("empty batches should be summarized for observability, msg=%q", run.msg)
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 1, 2: 1, 3: 1})
	if got := run.server.totalCalls(); got != 3 {
		t.Fatalf("total batch requests = %d, want 3", got)
	}
	if rows := run.historyBySite("IYUU API"); len(rows) != 0 {
		t.Fatalf("empty batches must not create API failure history, got %+v", rows)
	}
	if n := len(run.notifications()); n != 0 {
		t.Fatalf("empty batches without results must not notify, got %d", n)
	}
}

func TestRunReseedRetriesThrottledBatch(t *testing.T) {
	hashes := iyuuTestHashes(iyuuTestBatchSize)
	run := startIYUUReseedRun(t, hashes, map[int][]string{1: {"throttle", "throttle", "ok"}}, "")
	if run.err != nil {
		t.Fatalf("runReseed failed: %v", run.err)
	}
	if !strings.Contains(run.msg, "IYUU 辅种完成") || strings.Contains(run.msg, "接口失败") || strings.Contains(run.msg, "中止") {
		t.Fatalf("throttled batch recovered by backoff retries must look successful, msg=%q", run.msg)
	}
	assertIYUUBatchCalls(t, run.server.callCounts(), map[int]int{1: 3})
	if got := run.server.totalCalls(); got != 3 {
		t.Fatalf("total batch requests = %d, want 3", got)
	}
	if rows := run.historyBySite("IYUU API"); len(rows) != 0 {
		t.Fatalf("recovered throttle must not leave API failure history, got %+v", rows)
	}
	if n := len(run.notifications()); n != 0 {
		t.Fatalf("recovered throttle without results must not notify, got %d", n)
	}
}
