package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// fcCASMock 在 hostAPI 之上模拟宿主 /host/v1/config 的 ETag/If-Match CAS 语义。
type fcCASMock struct {
	hostAPI
	mu            sync.Mutex
	cfg           map[string]any
	rev           int
	casOK         int
	plainSaves    int
	conflictFirst bool
}

func (m *fcCASMock) ConfigSave(_ context.Context, cfg map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plainSaves++
	m.cfg = cloneConfigMap(cfg)
	m.rev++
	return nil
}

func (m *fcCASMock) ConfigGetWithRevision(_ context.Context) (map[string]any, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneConfigMap(m.cfg), `"` + strconv.Itoa(m.rev) + `"`, nil
}

func (m *fcCASMock) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conflictFirst {
		m.conflictFirst = false
		m.cfg["concurrent_saved_by_admin"] = true
		m.rev++
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed}
	}
	if strings.Trim(ifMatch, `"`) != strconv.Itoa(m.rev) {
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed}
	}
	m.casOK++
	m.cfg = cloneConfigMap(cfg)
	m.rev++
	return `"` + strconv.Itoa(m.rev) + `"`, nil
}

func TestSaveConfigFromBodyCASPreservesUnknownKeys(t *testing.T) {
	base := newFakeHost()
	p := newTestPlugin(t, base, nil)
	cas := &fcCASMock{hostAPI: base, cfg: map[string]any{"unknown_host_key": "preserve"}, rev: 1, conflictFirst: true}
	p.mu.Lock()
	p.host = cas
	p.mu.Unlock()

	final, err := p.saveConfigFromBody(context.Background(), map[string]any{"history_days": 45})
	if err != nil {
		t.Fatalf("saveConfigFromBody 失败: %v", err)
	}
	if final.HistoryDays != 45 {
		t.Fatalf("已知键未生效: %+v", final)
	}
	cas.mu.Lock()
	defer cas.mu.Unlock()
	if cas.cfg["unknown_host_key"] != "preserve" || cas.cfg["concurrent_saved_by_admin"] != true {
		t.Fatalf("CAS 保存未保留未知键或并发修改键: %+v", cas.cfg)
	}
	if cas.casOK != 1 || cas.plainSaves != 0 {
		t.Fatalf("CAS 统计不符: ok=%d plain=%d", cas.casOK, cas.plainSaves)
	}
}

func TestDoNetFetchFollowRedirectsCapabilityGate(t *testing.T) {
	fh := newFakeHost()
	var seen []pluginsdk.NetFetchRequest
	fh.netHandler = func(_ context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		seen = append(seen, req)
		return &pluginsdk.NetFetchResponse{StatusCode: http.StatusOK, ContentType: "application/json", Body: `{"ok":true}`}, nil
	}
	p := newTestPlugin(t, fh, nil)
	ctx := context.Background()
	req := apiTransportRequest{Method: http.MethodGet, URL: "https://fengchao.test/api/integrations/moviepilot/v1/me"}

	if _, aerr := p.doNetFetch(ctx, fh, req); aerr != nil {
		t.Fatalf("doNetFetch 失败: %v", aerr)
	}
	if len(seen) != 1 || seen[0].FollowRedirects == nil || *seen[0].FollowRedirects {
		t.Fatalf("有能力位时应下发 FollowRedirects=false: %+v", seen)
	}

	p.mu.Lock()
	delete(p.features, strings.ToLower(pluginsdk.HostFeatureNetFetchNoRedirect))
	p.mu.Unlock()
	seen = nil
	if _, aerr := p.doNetFetch(ctx, fh, req); aerr != nil {
		t.Fatalf("doNetFetch 失败: %v", aerr)
	}
	if len(seen) != 1 || seen[0].FollowRedirects != nil {
		t.Fatalf("旧宿主无 net.fetch.no_redirect.v1 时应省略 FollowRedirects: %+v", seen)
	}
}

func TestDoNetFetchUnsupportedAndRateLimitedClassification(t *testing.T) {
	fh := newFakeHost()
	p := newTestPlugin(t, fh, nil)
	req := apiTransportRequest{Method: http.MethodGet, URL: "https://fengchao.test/api/integrations/moviepilot/v1/me"}

	fh.netHandler = func(_ context.Context, _ pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return nil, pluginsdk.ErrUnsupportedCapability
	}
	_, aerr := p.doNetFetch(context.Background(), fh, req)
	if aerr == nil || aerr.Kind != apiKindHost || !strings.Contains(aerr.Message, "升级宿主") {
		t.Fatalf("ErrUnsupportedCapability 应映射为 apiKindHost 并提示升级: %+v", aerr)
	}

	fh.netHandler = func(_ context.Context, _ pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return nil, pluginsdk.ErrRateLimited
	}
	_, aerr = p.doNetFetch(context.Background(), fh, req)
	if aerr == nil || aerr.Kind != apiKindReadTimeout || !strings.Contains(aerr.Message, "限流") {
		t.Fatalf("ErrRateLimited 应映射为可重试限流提示: %+v", aerr)
	}

	fh.netHandler = func(_ context.Context, _ pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return nil, errors.New("解析外网目标域名失败: fengchao.chat")
	}
	proxyReq := req
	proxyReq.UseProxy = true
	// 通过包装 ErrPolicyBlocked 模拟宿主 403 策略拒绝
	fh.netHandler = func(_ context.Context, _ pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return nil, &fcPolicyErr{}
	}
	_, aerr = p.doNetFetch(context.Background(), fh, proxyReq)
	if aerr == nil || aerr.Kind != apiKindHost || !strings.Contains(aerr.Message, "本地 DNS 预解析") {
		t.Fatalf("UseProxy 下本地 DNS 策略拒绝应给出代理无效原因提示: %+v", aerr)
	}
}

type fcPolicyErr struct{}

func (e *fcPolicyErr) Error() string { return "解析外网目标域名失败: fengchao.chat" }
func (e *fcPolicyErr) Is(target error) bool {
	return target == pluginsdk.ErrPolicyBlocked
}

type countingSiteHost struct {
	hostAPI
	mu    sync.Mutex
	calls int
}

func (h *countingSiteHost) ListSiteUserData(ctx context.Context) (*pluginsdk.SiteUserDataResponse, error) {
	h.mu.Lock()
	h.calls++
	h.mu.Unlock()
	return h.hostAPI.ListSiteUserData(ctx)
}

func TestGetSiteStatisticsUnsupportedBridgeNoLocalRetry(t *testing.T) {
	// 场景 1：宿主不宣告 site.userdata.v1 能力位 → 直接返回能力不支持错误且不调用桥接口。
	fh := newFakeHost()
	var filtered []string
	for _, f := range fh.caps.Features {
		if f != pluginsdk.HostFeatureSiteUserData {
			filtered = append(filtered, f)
		}
	}
	fh.caps.Features = filtered
	ch := &countingSiteHost{hostAPI: fh}
	p := newTestPlugin(t, ch, cfgWith(map[string]any{"api_key": "mp-key-123", "mp_push_enabled": true}))

	_, err := p.getSiteStatistics(context.Background())
	var unsup *siteUserDataUnsupportedError
	var notReady *statsNotReadyError
	if !errors.As(err, &unsup) || errors.As(err, &notReady) {
		t.Fatalf("无能力位时应返回 siteUserDataUnsupportedError 且非 statsNotReadyError，实际 %T: %v", err, err)
	}
	if ch.calls != 0 {
		t.Fatalf("已知无 site.userdata.v1 时不应再调用 ListSiteUserData，实际调用 %d 次", ch.calls)
	}

	// 场景 2：能力位存在但宿主返回 503「站点用户统计网关未配置」或 ErrUnsupportedCapability。
	for _, ferr := range []error{
		errors.New("宿主返回错误 (503): 站点用户统计网关未配置"),
		pluginsdk.ErrUnsupportedCapability,
	} {
		fh2 := newFakeHost()
		fh2.siteUserDataErr = ferr
		p2 := newTestPlugin(t, fh2, cfgWith(map[string]any{"api_key": "mp-key-123", "mp_push_enabled": true}))
		_, err2 := p2.getSiteStatistics(context.Background())
		if !errors.As(err2, &unsup) || errors.As(err2, &notReady) {
			t.Fatalf("网关未配置时应返回 siteUserDataUnsupportedError 而非本地未就绪: %v", err2)
		}
	}
}
