package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// casMockHost 模拟宿主真实 /host/v1/config（ETag + If-Match + 412）与 NetFetch 行为。
type casMockHost struct {
	mu             sync.Mutex
	cfg            map[string]any
	rev            int
	plainSaves     int
	casSaves       int
	conflictFirst  bool
	unsupportedCAS bool
	noRevision     bool
	alwaysConflict bool
	readErr        error
	netResp        *pluginsdk.NetFetchResponse
	netErr         error
	lastNetReq     pluginsdk.NetFetchRequest
}

func newCASMockHost(initial map[string]any) *casMockHost {
	return &casMockHost{cfg: cloneConfigMap(initial), rev: 1}
}

func (m *casMockHost) KVGet(_ context.Context, _ string, _ any) (bool, error) { return false, nil }
func (m *casMockHost) KVSet(_ context.Context, _ string, _ any) error         { return nil }

func (m *casMockHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plainSaves++
	m.cfg = cloneConfigMap(cfg)
	m.rev++
	return nil
}

func (m *casMockHost) ConfigGetWithRevision(_ context.Context) (map[string]any, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return nil, "", m.readErr
	}
	if m.noRevision {
		return cloneConfigMap(m.cfg), "", nil
	}
	return cloneConfigMap(m.cfg), `"` + strconv.Itoa(m.rev) + `"`, nil
}

func (m *casMockHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unsupportedCAS {
		return "", pluginsdk.ErrUnsupportedCapability
	}
	if m.alwaysConflict {
		m.rev++
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed}
	}
	if m.conflictFirst {
		// 模拟读取与写入之间宿主管理 API 并发修改了配置，旧 If-Match 必须收到 412。
		m.conflictFirst = false
		m.cfg["external_concurrent_key"] = "kept"
		m.rev++
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed, CurrentRevision: strconv.Itoa(m.rev)}
	}
	if strings.Trim(ifMatch, `"`) != strconv.Itoa(m.rev) {
		return "", &pluginsdk.ConfigConflictError{StatusCode: http.StatusPreconditionFailed, CurrentRevision: strconv.Itoa(m.rev)}
	}
	m.casSaves++
	m.cfg = cloneConfigMap(cfg)
	m.rev++
	return `"` + strconv.Itoa(m.rev) + `"`, nil
}

func (m *casMockHost) NetFetch(_ context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastNetReq = req
	if m.netErr != nil {
		return nil, m.netErr
	}
	return m.netResp, nil
}

func (m *casMockHost) SendMessage(_ context.Context, _ pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	return &pluginsdk.NotifySendResponse{Success: true}, nil
}

func (m *casMockHost) GetHostCapabilities(_ context.Context) (*pluginsdk.HostCapabilitiesResponse, error) {
	return &pluginsdk.HostCapabilitiesResponse{CoreVersion: "v1.0.18", APIVersion: 1, Features: []string{pluginsdk.HostFeatureNetFetch}}, nil
}

func TestSaveConfigCASPreservesUnknownKeysAndConcurrentWrites(t *testing.T) {
	p, _ := newTestPlugin(t, map[string]any{"cookie": "hdh_session=abc", "server": "https://hdhaven.com"}, time.Now())
	mock := newCASMockHost(map[string]any{"custom_host_key": "keep-me", "mode": "normal"})
	mock.conflictFirst = true
	p.mu.Lock()
	p.host = mock
	p.mu.Unlock()

	if err := p.saveConfig(context.Background(), map[string]any{"mode": "gambler", "onlyonce": false}); err != nil {
		t.Fatalf("saveConfig 失败: %v", err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.cfg["custom_host_key"] != "keep-me" {
		t.Fatalf("未知宿主配置键丢失: %+v", mock.cfg)
	}
	if mock.cfg["external_concurrent_key"] != "kept" {
		t.Fatalf("CAS 冲突重试后未保留并发写入键: %+v", mock.cfg)
	}
	if mock.cfg["mode"] != "gambler" {
		t.Fatalf("本次提交的已知键未生效: %+v", mock.cfg)
	}
	if mock.casSaves != 1 {
		t.Fatalf("期望第 2 次 CAS 成功（成功写入 1 次），实际成功次数=%d", mock.casSaves)
	}
	if mock.plainSaves != 0 {
		t.Fatalf("支持 CAS 时不应回退无条件 ConfigSave，实际 %d 次", mock.plainSaves)
	}
}

func TestSaveConfigNeverFallsBackToUnconditionalSave(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*casMockHost)
	}{
		{"cas_unsupported", func(m *casMockHost) { m.unsupportedCAS = true }},
		{"empty_revision", func(m *casMockHost) { m.noRevision = true }},
		{"persistent_conflict", func(m *casMockHost) { m.alwaysConflict = true }},
		{"read_error", func(m *casMockHost) { m.readErr = errors.New("宿主 500 读取失败") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := newTestPlugin(t, map[string]any{"cookie": "hdh_session=abc", "server": "https://hdhaven.com"}, time.Now())
			mock := newCASMockHost(map[string]any{"custom_host_key": "keep-me", "mode": "normal"})
			tc.mutate(mock)
			p.mu.Lock()
			p.host = mock
			p.mu.Unlock()

			if err := p.saveConfig(context.Background(), map[string]any{"mode": "gambler"}); err == nil {
				t.Fatal("CAS 失败/冲突耗尽时必须返回错误，不得盲写")
			}
			mock.mu.Lock()
			defer mock.mu.Unlock()
			if mock.plainSaves != 0 || mock.casSaves != 0 {
				t.Fatalf("不得发生任何无条件 ConfigSave 覆盖或成功 CAS 写: plain=%d casOK=%d", mock.plainSaves, mock.casSaves)
			}
			if mock.cfg["mode"] != "normal" || mock.cfg["custom_host_key"] != "keep-me" {
				t.Fatalf("原有配置与未知键必须保持不变: %+v", mock.cfg)
			}
		})
	}
}

func TestSaveConfigCASConflictExhaustionKeepsIsConfigConflict(t *testing.T) {
	mock := newCASMockHost(map[string]any{"custom_host_key": "keep-me"})
	mock.alwaysConflict = true
	if err := saveConfigPreserving(context.Background(), mock, map[string]any{"mode": "gambler"}); !pluginsdk.IsConfigConflict(err) {
		t.Fatalf("重试耗尽错误应保留 ErrConfigConflict 语义，实际: %v", err)
	}
}

func TestInitOnlyOnceResetUsesCASAndPreservesUnknownKeys(t *testing.T) {
	mock := newCASMockHost(map[string]any{"custom_host_key": "keep-me", "onlyonce": true, "cookie": "hdh_session=abc"})
	p := NewPlugin()
	p.now = func() time.Time { return time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC) }
	resp, err := p.initWithHost(context.Background(), mock, pluginsdk.InitRequest{
		Config:       map[string]any{"cookie": "hdh_session=abc", "onlyonce": true},
		HostFeatures: []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureNetFetchNoRedirect},
	})
	if err != nil || resp == nil || !resp.OK {
		t.Fatalf("initWithHost 失败: resp=%+v err=%v", resp, err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.cfg["onlyonce"] != false || mock.cfg["custom_host_key"] != "keep-me" {
		t.Fatalf("onlyonce 复位未保留未知键或未复位开关: %+v", mock.cfg)
	}
}

func TestNetRequestFollowRedirectsGateAnd3xxDiagnostics(t *testing.T) {
	// 模拟宿主 NetFetch 真实白名单响应：302 但 Headers 仅有 Content-Type，无 Location/Set-Cookie。
	mock := newCASMockHost(map[string]any{})
	mock.netResp = &pluginsdk.NetFetchResponse{
		StatusCode:  http.StatusFound,
		ContentType: "text/html; charset=utf-8",
		Headers:     map[string]string{"Content-Type": "text/html; charset=utf-8", "CF-Ray": "abc-SIN"},
		Body:        "",
	}
	p, _ := newTestPlugin(t, map[string]any{"cookie": "hdh_session=abc", "server": "https://hdhaven.com"}, time.Now())
	p.mu.Lock()
	p.host = mock
	p.mu.Unlock()
	cfg := p.cfg

	// 最新宿主原生支持请求级关闭重定向：即使能力表为空也固定下发 FollowRedirects=false。
	p.mu.Lock()
	p.features = map[string]bool{}
	p.mu.Unlock()
	_, aerr := p.getAccount(context.Background(), cfg)
	if aerr == nil {
		t.Fatal("3xx 应判定为失败")
	}
	if !strings.Contains(aerr.Msg, "HTTP 302") || !strings.Contains(aerr.Msg, "Location") {
		t.Fatalf("3xx 错误提示应明确说明未返回 Location: %s", aerr.Msg)
	}
	if aerr.isRetryable() {
		t.Fatal("3xx 重定向地址缺失不应进入盲目重试")
	}
	if mock.lastNetReq.FollowRedirects == nil || *mock.lastNetReq.FollowRedirects {
		t.Fatal("必须固定下发 FollowRedirects=false")
	}
}

func TestNetFetchHostBridgeUnavailableErrorsAreNonRetryable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"bridge_503_not_configured", errors.New("宿主返回错误 (503): 外网代发网关未配置"), "外网代发网关未配置"},
		{"unsupported_capability", fmt.Errorf("net fetch: %w", pluginsdk.ErrUnsupportedCapability), "不支持 NetFetch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := newCASMockHost(map[string]any{})
			mock.netErr = tc.err
			p, _ := newTestPlugin(t, map[string]any{"cookie": "hdh_session=abc", "use_proxy": false}, time.Now())
			p.mu.Lock()
			p.host = mock
			p.mu.Unlock()

			_, aerr := p.getAccount(context.Background(), p.cfg)
			if aerr == nil || aerr.Kind != errKindPolicyBlocked {
				t.Fatalf("应归类为非重试 policy_blocked，实际 %+v", aerr)
			}
			if aerr.isRetryable() || strings.Contains(aerr.Msg, "建议开启「使用宿主系统代理」") {
				t.Fatalf("宿主桥未装配不应建议开代理或重试: %s", aerr.Msg)
			}
			if !strings.Contains(aerr.Msg, tc.want) {
				t.Fatalf("错误提示应包含 %q，实际 %s", tc.want, aerr.Msg)
			}
		})
	}
}
