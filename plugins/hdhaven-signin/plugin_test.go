package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// fakeHost 是 hostAPI 的内存实现，记录全部宿主调用并按用例注入响应。
type fakeHost struct {
	mu sync.Mutex

	kv          map[string][]byte
	kvGetErr    error
	kvSetErr    error
	savedConfig map[string]any
	saveCount   int
	saveErr     error
	cfgRev      int

	fetchFn   func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	fetches   []pluginsdk.NetFetchRequest
	notifies  []pluginsdk.NotifyMessageRequest
	notifyErr error
	caps      *pluginsdk.HostCapabilitiesResponse
}

func newFakeHost() *fakeHost {
	return &fakeHost{kv: map[string][]byte{}}
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kvGetErr != nil {
		return false, f.kvGetErr
	}
	raw, ok := f.kv[key]
	if !ok {
		return false, nil
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (f *fakeHost) KVSet(_ context.Context, key string, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kvSetErr != nil {
		return f.kvSetErr
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.kv[key] = raw
	return nil
}

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saveCount++
	f.savedConfig = cfg
	f.cfgRev++
	return nil
}

func (f *fakeHost) ConfigGetWithRevision(_ context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfgRev == 0 {
		f.cfgRev = 1
	}
	out := make(map[string]any, len(f.savedConfig))
	for k, v := range f.savedConfig {
		out[k] = v
	}
	return out, `"` + strconv.Itoa(f.cfgRev) + `"`, nil
}

func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return "", f.saveErr
	}
	if f.cfgRev == 0 {
		f.cfgRev = 1
	}
	if strings.Trim(ifMatch, `"`) != strconv.Itoa(f.cfgRev) {
		return "", &pluginsdk.ConfigConflictError{StatusCode: 412}
	}
	f.saveCount++
	f.savedConfig = cloneConfigMap(cfg)
	f.cfgRev++
	return `"` + strconv.Itoa(f.cfgRev) + `"`, nil
}

func (f *fakeHost) NetFetch(_ context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
	f.mu.Lock()
	f.fetches = append(f.fetches, req)
	fn := f.fetchFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return &pluginsdk.NetFetchResponse{StatusCode: 404, ContentType: "application/json", Body: `{"message":"not found"}`}, nil
}

func (f *fakeHost) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	f.mu.Lock()
	f.notifies = append(f.notifies, req)
	err := f.notifyErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &pluginsdk.NotifySendResponse{Success: true}, nil
}

func (f *fakeHost) GetHostCapabilities(_ context.Context) (*pluginsdk.HostCapabilitiesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.caps != nil {
		return f.caps, nil
	}
	return &pluginsdk.HostCapabilitiesResponse{
		CoreVersion: "v1.0.15",
		APIVersion:  1,
		Features:    []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureCapabilitiesEndpoint},
		GrantedPermissions: []string{
			pluginsdk.PermKVRead, pluginsdk.PermKVWrite, pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
			pluginsdk.PermNotifySend, pluginsdk.PermNetFetch,
		},
	}, nil
}

func (f *fakeHost) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.fetches)
}

func (f *fakeHost) lastFetch() pluginsdk.NetFetchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fetches) == 0 {
		return pluginsdk.NetFetchRequest{}
	}
	return f.fetches[len(f.fetches)-1]
}

func (f *fakeHost) notifyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.notifies)
}

// newTestPlugin 构造注入了 fakeHost 与固定时钟的插件。
func newTestPlugin(t *testing.T, cfg map[string]any, now time.Time) (*Plugin, *fakeHost) {
	t.Helper()
	p := NewPlugin()
	p.now = func() time.Time { return now }
	resp, err := p.Init(context.Background(), nil, pluginsdk.InitRequest{Config: cfg})
	if err != nil || resp == nil || !resp.OK {
		t.Fatalf("Init failed: resp=%+v err=%v", resp, err)
	}
	fh := newFakeHost()
	p.mu.Lock()
	p.host = fh
	p.mu.Unlock()
	return p, fh
}

func TestConfigNormalize(t *testing.T) {
	cfg, warns := parseConfigMap(nil)
	if len(warns) != 0 || cfg != defaultConfig() {
		t.Fatalf("空配置应等于默认配置: cfg=%+v warns=%v", cfg, warns)
	}

	cfg, warns = parseConfigMap(map[string]any{
		"enabled": "true", "notify": 1, "use_proxy": "false", "onlyonce": true,
		"server": " https://hdhaven.com/// ", "cookie": " hdh_session=abc \n ",
		"mode": "赌狗", "cron": "0 9 * * *", "retry_count": 9, "retry_interval_hours": 0, "history_days": 1000,
	})
	if !cfg.Enabled || !cfg.Notify || cfg.UseProxy || !cfg.OnlyOnce {
		t.Errorf("布尔解析异常: %+v", cfg)
	}
	if cfg.Server != "https://hdhaven.com" {
		t.Errorf("站点地址规范化异常: %q", cfg.Server)
	}
	if cfg.Cookie != "hdh_session=abc" {
		t.Errorf("Cookie 清理异常: %q", cfg.Cookie)
	}
	if cfg.Mode != "gambler" || cfg.Cron != "0 9 * * *" {
		t.Errorf("模式/Cron 解析异常: %+v", cfg)
	}
	if cfg.RetryCount != maxRetryCount || cfg.RetryIntervalHrs != minRetryIntervalHrs || cfg.HistoryDays != maxHistoryDays {
		t.Errorf("数值范围裁剪异常: %+v", cfg)
	}
	if len(warns) != 0 {
		t.Errorf("合法配置不应产生告警: %v", warns)
	}

	_, warns = parseConfigMap(map[string]any{"server": "ftp://x", "cron": "bad cron"})
	if len(warns) != 2 {
		t.Errorf("非法配置应给出 2 条告警，实际 %v", warns)
	}

	if err := validateConfig(defaultConfig()); err != nil {
		t.Errorf("默认配置应通过校验: %v", err)
	}
	bad := []Config{
		{Server: "", Mode: "normal", Cron: DefaultCron, RetryCount: 1, RetryIntervalHrs: 2, HistoryDays: 30},
		{Server: "https://hdhaven.com", Mode: "weird", Cron: DefaultCron, RetryCount: 1, RetryIntervalHrs: 2, HistoryDays: 30},
		{Server: "https://hdhaven.com", Mode: "normal", Cron: "bad", RetryCount: 1, RetryIntervalHrs: 2, HistoryDays: 30},
		{Server: "https://hdhaven.com", Mode: "normal", Cron: DefaultCron, RetryCount: -1, RetryIntervalHrs: 2, HistoryDays: 30},
		{Server: "https://hdhaven.com", Mode: "normal", Cron: DefaultCron, RetryCount: 1, RetryIntervalHrs: 99, HistoryDays: 30},
		{Server: "https://hdhaven.com", Mode: "normal", Cron: DefaultCron, RetryCount: 1, RetryIntervalHrs: 2, HistoryDays: 0},
		{Server: "https://hdhaven.com", Mode: "normal", Cron: DefaultCron, RetryCount: 1, RetryIntervalHrs: 2, HistoryDays: 30, Cookie: "a\nb"},
	}
	for i, c := range bad {
		if err := validateConfig(c); err == nil {
			t.Errorf("非法配置 #%d 应校验失败: %+v", i, c)
		}
	}
}

func TestManifestMatchesPlugin(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	if m.ID != pluginID || m.Version != pluginVer || m.Binary != "hdhavensignin" {
		t.Errorf("manifest 与代码不一致: %+v", m)
	}
	perms := map[string]bool{}
	for _, p := range m.Permissions {
		perms[p] = true
	}
	for _, want := range []string{
		pluginsdk.PermKVRead, pluginsdk.PermKVWrite, pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
		pluginsdk.PermNotifySend, pluginsdk.PermNetFetch, pluginsdk.PermUIESM,
	} {
		if !perms[want] {
			t.Errorf("manifest 缺少权限 %q", want)
		}
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Errorf("manifest UI 声明异常: %+v", m.UI)
	}
	if len(m.CronJobs) == 0 {
		t.Errorf("manifest 应声明默认 cron_jobs")
	}
	// 进程内 Manifest() 也应读取到同一份清单
	p := NewPlugin()
	if in := p.Manifest(); in.ID != m.ID || in.Version != m.Version {
		t.Errorf("Manifest() 与 manifest.yaml 不一致: %+v", in)
	}
}

func TestPanelFieldsAndState(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "mode": "gambler",
	}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"tester","points":40,"checkin_today":false,"level":{"name":"普通用户"}}}`}, nil
	}

	state := p.panelStateJSON(context.Background())
	fields, _ := state["fields"].([]panelField)
	if len(fields) != 11 {
		t.Fatalf("配置字段数量应为 11，实际 %d", len(fields))
	}
	wantOrder := []string{"enabled", "notify", "use_proxy", "onlyonce", "server", "cookie", "mode", "cron", "retry_count", "retry_interval_hours", "history_days"}
	for i, k := range wantOrder {
		if fields[i].Key != k {
			t.Errorf("字段顺序不符: index %d want %s got %s", i, k, fields[i].Key)
		}
	}
	cfgRows, _ := state["config"].(map[string]any)
	if cfgRows["cookie"] != cookieMask {
		t.Errorf("state.config 应仅返回 Cookie 掩码: %v", cfgRows["cookie"])
	}
	if _, ok := cfgRows["onlyonce"]; !ok {
		t.Errorf("state.config 应包含 onlyonce 键")
	}
	if state["plugin_id"] != pluginID || state["version"] != pluginVer {
		t.Errorf("state 基本字段异常: %v / %v", state["plugin_id"], state["version"])
	}
	today, _ := state["today"].(map[string]any)
	if today["signed"] != false {
		t.Errorf("初始状态不应为已签到: %v", today)
	}
}

func TestSignInSuccessAndIdempotent(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "notify": true, "use_proxy": true,
	}, now)

	checkinCalls := 0
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		switch {
		case req.Method == "GET" && strings.HasSuffix(req.URL, "/api/auth/me"):
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"tester","points":45,"checkin_today":true,"is_member":false,"level":{"name":"普通用户"}}}`}, nil
		case req.Method == "POST" && strings.HasSuffix(req.URL, "/api/account/checkin"):
			checkinCalls++
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"earned":5,"points":45,"outcome":"完成签到"}}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: `{"message":"not found"}`}, nil
	}

	msg, err := p.runSignIn(context.Background(), "manual")
	if err != nil {
		t.Fatalf("签到应成功: %v", err)
	}
	if !strings.Contains(msg, "获得 5 积分") {
		t.Errorf("成功文案异常: %q", msg)
	}
	if checkinCalls != 1 {
		t.Errorf("应只请求一次签到接口，实际 %d", checkinCalls)
	}
	p.mu.RLock()
	hist := append([]HistoryItem(nil), p.history...)
	runs := len(p.runs)
	acc := p.account
	p.mu.RUnlock()
	if len(hist) != 1 || hist[0].Reward != 5 || hist[0].Already || hist[0].Status != "普通签到成功" {
		t.Errorf("签到历史异常: %+v", hist)
	}
	if hist[0].PointsAfter == nil || *hist[0].PointsAfter != 45 {
		t.Errorf("PointsAfter 解析异常: %+v", hist[0])
	}
	if runs == 0 {
		t.Errorf("应记录运行条目")
	}
	if acc.Points != 45 || acc.Name != "tester" {
		t.Errorf("账号信息应刷新: %+v", acc)
	}
	if fh.notifyCount() != 1 {
		t.Errorf("应发送 1 条成功通知，实际 %d", fh.notifyCount())
	}

	// 同日再次签到：应跳过且不再请求签到接口
	msg2, err := p.runSignIn(context.Background(), "manual")
	if err != nil || !strings.Contains(msg2, "无需重复签到") {
		t.Errorf("同日重复签到应跳过: msg=%q err=%v", msg2, err)
	}
	if checkinCalls != 1 {
		t.Errorf("同日重复签到不应再请求签到接口，实际 %d", checkinCalls)
	}
	state := p.panelStateJSON(context.Background())
	if state["today"].(map[string]any)["signed"] != true {
		t.Errorf("今日状态应为已签到")
	}
}

func TestSignInAlreadyCheckedIn(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "notify": true,
	}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "GET" {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"nickname":"tester","points":12,"checkin_today":true}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 409, Body: `{"message":"今日已签到"}`}, nil
	}
	msg, err := p.runSignIn(context.Background(), "scheduled")
	if err != nil {
		t.Fatalf("已签到应视为成功: %v", err)
	}
	if !strings.Contains(msg, "无需重复签到") {
		t.Errorf("文案异常: %q", msg)
	}
	p.mu.RLock()
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if len(hist) != 1 || !hist[0].Already || hist[0].Status != "今日已签到" {
		t.Errorf("应记录今日已签到: %+v", hist)
	}
	if fh.notifyCount() != 0 {
		t.Errorf("已签到不应发送通知")
	}
}

func TestSignInFailureRetryFlow(t *testing.T) {
	base := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	cur := base
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "notify": true,
		"retry_count": 1, "retry_interval_hours": 2,
	}, base)
	p.now = func() time.Time { return cur }

	checkinCalls := 0
	failNext := true
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "GET" {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"tester","points":10}}`}, nil
		}
		checkinCalls++
		if failNext {
			return &pluginsdk.NetFetchResponse{StatusCode: 500, Body: `{"message":"服务器开小差了"}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"earned":5,"points":15}}`}, nil
	}

	_, err := p.runSignIn(context.Background(), "scheduled")
	if err == nil {
		t.Fatalf("首次签到应失败")
	}
	p.mu.RLock()
	retry := p.retry
	p.mu.RUnlock()
	if !retry.Pending || retry.Attempts != 1 || retry.NextRetryAt != base.Add(2*time.Hour).Unix() {
		t.Errorf("重试队列状态异常: %+v", retry)
	}
	if fh.notifyCount() != 1 {
		t.Errorf("失败应发送通知，实际 %d", fh.notifyCount())
	}

	// 未到重试时间：跳过
	cur = base.Add(1 * time.Hour)
	msg, err := p.checkRetry(context.Background(), true)
	if err != nil || !strings.Contains(msg, "尚未到时间") {
		t.Errorf("未到重试时间应跳过: msg=%q err=%v", msg, err)
	}
	if checkinCalls != 1 {
		t.Errorf("未到时间不应请求签到接口，实际 %d", checkinCalls)
	}

	// 到点重试并成功
	cur = base.Add(3 * time.Hour)
	failNext = false
	if _, err := p.checkRetry(context.Background(), false); err != nil {
		t.Errorf("到点重试应成功: %v", err)
	}
	if checkinCalls != 2 {
		t.Errorf("应执行第 2 次签到请求，实际 %d", checkinCalls)
	}
	p.mu.RLock()
	retry = p.retry
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if retry.Pending {
		t.Errorf("成功后应清空重试队列: %+v", retry)
	}
	if len(hist) != 2 || hist[0].Status != "普通签到成功" || hist[1].Status != "签到失败" {
		t.Errorf("历史记录异常: %+v", hist)
	}

	// 次日首次失败：新的一天重新获得 1 次重试机会
	cur = time.Date(2026, 12, 29, 8, 30, 0, 0, cur.Location())
	failNext = true
	if _, err := p.runSignIn(context.Background(), "scheduled"); err == nil {
		t.Fatalf("次日首次签到应失败")
	}
	p.mu.RLock()
	retry = p.retry
	p.mu.RUnlock()
	if !retry.Pending || retry.Day != "2026-12-29" || retry.Attempts != 1 {
		t.Errorf("次日首次失败应重新入队一次: %+v", retry)
	}
}

func TestSignInRetryExhausted(t *testing.T) {
	base := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	cur := base
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "notify": false,
		"retry_count": 1, "retry_interval_hours": 2,
	}, base)
	p.now = func() time.Time { return cur }
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "GET" {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"tester"}}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 500, Body: `{"message":"boom"}`}, nil
	}
	if _, err := p.runSignIn(context.Background(), "scheduled"); err == nil {
		t.Fatalf("首次应失败")
	}
	p.mu.RLock()
	retry := p.retry
	p.mu.RUnlock()
	if !retry.Pending || retry.Attempts != 1 {
		t.Fatalf("首次失败应入队: %+v", retry)
	}
	cur = base.Add(3 * time.Hour)
	if _, err := p.checkRetry(context.Background(), false); err == nil {
		t.Fatalf("重试应失败")
	}
	p.mu.RLock()
	retry = p.retry
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if retry.Pending {
		t.Errorf("重试次数用尽后不应再入队: %+v", retry)
	}
	if len(hist) != 2 || hist[0].FailureCount != 2 || hist[0].Trigger != "retry" {
		t.Errorf("重试失败历史异常: %+v", hist)
	}
}

func TestSessionExpiredNotRetryable(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=expired", "notify": false, "retry_count": 3,
	}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 401, Body: `{"message":"请先登录","error":"Unauthorized","statusCode":401}`}, nil
	}
	_, err := p.runSignIn(context.Background(), "manual")
	if err == nil || !strings.Contains(err.Error(), "会话已失效") {
		t.Fatalf("401 应提示会话失效: %v", err)
	}
	p.mu.RLock()
	retry := p.retry
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if retry.Pending {
		t.Errorf("会话失效不应进入重试队列: %+v", retry)
	}
	if len(hist) != 1 || hist[0].Status != "签到失败" || hist[0].FailureCount != 1 {
		t.Errorf("失败历史异常: %+v", hist)
	}
}

func TestBrowserRequiredAndCloudflareErrors(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{403, `{"code":"BROWSER_REQUIRED","message":"网页接口仅供浏览器访问"}`, "BROWSER_REQUIRED"},
		{403, `{"code":"SESSION_VERIFY_REQUIRED","message":"verify"}`, "verify-session"},
		{403, `<!DOCTYPE html><html><head><title>Attention Required! | Cloudflare</title></head></html>`, "Cloudflare"},
		{429, `{"message":"too many"}`, "429"},
	}
	for i, c := range cases {
		p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
		fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: c.status, Body: c.body}, nil
		}
		_, err := p.runSignIn(context.Background(), "manual")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("case %d 错误文案应包含 %q，实际: %v", i, c.want, err)
		}
	}
}

func TestFetchHeadersAndProxyFlag(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc; cf_clearance=zzz", "use_proxy": true,
	}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 401, Body: `{"message":"请先登录"}`}, nil
	}
	_, _ = p.runSignIn(context.Background(), "manual")
	req := fh.lastFetch()
	if req.Method != "POST" || !strings.HasSuffix(req.URL, "/api/account/checkin") {
		t.Errorf("签到请求方法/路径异常: %+v", req)
	}
	if req.Headers["Cookie"] != "hdh_session=abc; cf_clearance=zzz" {
		t.Errorf("Cookie 头异常: %q", req.Headers["Cookie"])
	}
	if req.Headers["sec-ch-ua"] == "" || req.Headers["sec-fetch-mode"] != "cors" || req.Headers["sec-fetch-site"] != "same-origin" {
		t.Errorf("缺少类浏览器请求头: %+v", req.Headers)
	}
	if req.Headers["Referer"] != "https://hdhaven.com/" || req.Headers["Origin"] != "https://hdhaven.com" {
		t.Errorf("Referer/Origin 异常: %+v", req.Headers)
	}
	if !req.UseProxy {
		t.Errorf("use_proxy=true 应透传 UseProxy=true")
	}

	p2, fh2 := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "use_proxy": false,
	}, now)
	fh2.fetchFn = fh.fetchFn
	_, _ = p2.runSignIn(context.Background(), "manual")
	if fh2.lastFetch().UseProxy {
		t.Errorf("use_proxy=false 应透传 UseProxy=false")
	}
}

func TestRuntimeStatusAndCronJobs(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "x", "cron": "0 9 * * *"}, now)
	enabled, nav, crons := p.RuntimeStatus(context.Background())
	if !enabled {
		t.Errorf("应返回 enabled=true")
	}
	if len(nav) == 0 {
		t.Errorf("应返回侧栏导航")
	}
	if len(crons) != 2 || crons[0].ID != jobDailyID || crons[0].Expr != "0 9 * * *" || crons[1].ID != jobRetryID {
		t.Errorf("cron 任务异常: %+v", crons)
	}

	p2, _ := newTestPlugin(t, map[string]any{"enabled": false, "cookie": "x"}, now)
	enabled2, _, crons2 := p2.RuntimeStatus(context.Background())
	if enabled2 || crons2 == nil || len(crons2) != 0 {
		t.Errorf("禁用时应返回非 nil 空 cron 切片: enabled=%v crons=%#v", enabled2, crons2)
	}

	// cron 表达式留空：仅保留重试检查任务
	p3, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "x", "cron": ""}, now)
	_, _, crons3 := p3.RuntimeStatus(context.Background())
	if len(crons3) != 1 || crons3[0].ID != jobRetryID {
		t.Errorf("cron 留空时仅应保留重试任务: %+v", crons3)
	}
}

func TestSaveConfigPartialMerge(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{"enabled": false}, now)
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "cookie": "hdh_session=abc"}); err != nil {
		t.Fatalf("保存配置失败: %v", err)
	}
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if !cfg.Enabled || cfg.Cookie != "hdh_session=abc" || cfg.Cron != DefaultCron || cfg.Mode != "normal" {
		t.Errorf("首次保存结果异常: %+v", cfg)
	}
	if fh.saveCount != 1 || fh.savedConfig["cookie"] != "hdh_session=abc" {
		t.Errorf("应调用宿主 ConfigSave 一次并写入 Cookie: count=%d cfg=%v", fh.saveCount, fh.savedConfig)
	}
	// 局部提交只改 cron，不应清空 cookie
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "15 7 * * *"}); err != nil {
		t.Fatalf("局部保存失败: %v", err)
	}
	p.mu.RLock()
	cfg = p.cfg
	p.mu.RUnlock()
	if cfg.Cookie != "hdh_session=abc" || cfg.Cron != "15 7 * * *" {
		t.Errorf("局部保存清空了隐藏字段: %+v", cfg)
	}
	// 非法配置应拒绝且不改动内存配置
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "bad"}); err == nil {
		t.Errorf("非法 cron 应被拒绝")
	}
	p.mu.RLock()
	cfg = p.cfg
	p.mu.RUnlock()
	if cfg.Cron != "15 7 * * *" {
		t.Errorf("拒绝保存后不应改动内存配置: %+v", cfg)
	}
}

func TestClearAndRefresh(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"data":{"nickname":"tester","points":77,"is_member":true,"checkin_today":true}}`}, nil
	}
	acc, err := p.refreshAccount(context.Background())
	if err != nil || acc.Points != 77 || acc.Level != "VIP" || !acc.IsVIP {
		t.Errorf("刷新账号信息异常: acc=%+v err=%v", acc, err)
	}
	p.mu.Lock()
	p.history = []HistoryItem{{Day: "2026-12-28", Status: "普通签到成功"}}
	p.mu.Unlock()
	if err := p.clearHistory(context.Background()); err != nil {
		t.Fatalf("清空失败: %v", err)
	}
	p.mu.RLock()
	hn, rn := len(p.history), len(p.runs)
	p.mu.RUnlock()
	if hn != 0 || rn != 0 {
		t.Errorf("清空后仍有记录: history=%d runs=%d", hn, rn)
	}
}

func TestUISchemaHasFields(t *testing.T) {
	p := NewPlugin()
	schema, err := p.UISchema(context.Background())
	if err != nil || schema == nil {
		t.Fatalf("UISchema 失败: %v", err)
	}
	if schema.PluginID != pluginID || len(schema.HeaderActions) < 2 {
		t.Errorf("UISchema 基本字段异常: %+v", schema)
	}
	if len(schema.Tabs) == 0 || len(schema.Tabs[0].Sections) == 0 {
		t.Fatalf("UISchema 缺少 tab/section")
	}
	var formFields int
	for _, sec := range schema.Tabs[0].Sections {
		if sec.Kind == pluginsdk.SectionKindForm {
			formFields = len(sec.Fields)
		}
	}
	if formFields != len(panelFields()) {
		t.Errorf("UISchema 表单字段数 %d != panelFields %d", formFields, len(panelFields()))
	}
}

func TestPanelStateColumnsAndKPI(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	p, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	state := p.panelStateJSON(context.Background())
	cols, _ := state["history_columns"].([]panelColumn)
	if len(cols) < 5 {
		t.Errorf("history_columns 过少: %+v", cols)
	}
	rcols, _ := state["runs_columns"].([]panelColumn)
	if len(rcols) < 4 {
		t.Errorf("runs_columns 过少: %+v", rcols)
	}
	kpis, _ := state["kpis"].([]map[string]any)
	if len(kpis) != 4 {
		t.Errorf("KPI 数量异常: %+v", kpis)
	}
}
