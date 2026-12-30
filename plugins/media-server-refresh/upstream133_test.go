package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type fakeTimerHandle struct {
	mu       sync.Mutex
	d        time.Duration
	fn       func()
	t        *time.Timer
	callback func() // 在 afterFunc 内同步捕获，避免闭包外重复赋值
}

func installFakeAfterFunc(p *Plugin) *([]*fakeTimerHandle) {
	handles := &[]*fakeTimerHandle{}
	p.afterFunc = func(d time.Duration, fn func()) *time.Timer {
		h := &fakeTimerHandle{d: d, fn: fn, t: time.NewTimer(time.Hour)}
		h.t.Stop()
		*handles = append(*handles, h)
		return h.t
	}
	return handles
}

func (p *Plugin) currentCfgForTest() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func payloadWithDest(dest string) map[string]any {
	p := basePayload()
	p["strm_path"] = ""
	p["dest_path"] = dest
	return p
}

func TestEmptyMediaServersSelectionSkipsAllRefresh(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	for _, delay := range []float64{0, 0.05} {
		p := newTestPlugin(host, Config{Enabled: true, Delay: delay, MediaServers: []string{}})
		if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(host.callsSnapshot()); n != 0 {
		t.Fatalf("上游 mediaservers 为空时不刷新任何服务器，实际 %d 次调用", n)
	}
	if n := host.listCallCount(); n != 0 {
		t.Fatalf("空 mediaservers 不应枚举媒体服务器，实际 %d", n)
	}
}

func TestMediaServersFilterBySelectedNamesAndEnabled(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-B", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-D", Type: "jellyfin", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-Off", Type: "emby", Enabled: false},
	)
	cfg := Config{Enabled: true, MediaServers: []string{"Emby-B", "Plex-C", "Emby-Off", "NotConfigured"}}
	p := newTestPlugin(host, cfg)
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	calls := host.callsSnapshot()
	if len(calls) != 2 {
		t.Fatalf("只应刷新选中的 Emby-B 与 Plex-C，实际 %+v", calls)
	}
	seen := map[string]bool{}
	for _, c := range calls {
		seen[c.req.Server] = true
		if c.req.Mode != pluginsdk.RefreshModeByPath || c.req.Path != refreshTargetPath(pluginsdk.TransferCompleteEventData{StrmPath: "/strm/电影/星际穿越 (2014)/星际穿越.strm"}) {
			t.Fatalf("非 Jellyfin 应按目标路径刷新: %+v", c.req)
		}
	}
	if !seen["Emby-B"] || !seen["Plex-C"] || len(seen) != 2 {
		t.Fatalf("选中过滤失败: %+v", calls)
	}
}

func TestDebounceSlidingWindowAggregatesAndFlushesBatchOnce(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: true}, // 未选中不应刷新
	)
	p := newTestPlugin(host, Config{Enabled: true, Delay: 10, MediaServers: []string{"Emby-A", "Jellyfin-B"}})
	handles := installFakeAfterFunc(p)

	p1, p2 := "/media/电影/A/A.mkv", "/media/电视剧/B/B.mkv"
	for _, dest := range []string{p1, p2, p1} { // 第 3 个事件重复 p1
		if err := p.OnEvent(context.Background(), transferEvent(payloadWithDest(dest))); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	if n := len(host.callsSnapshot()); n != 0 {
		t.Fatalf("防抖窗口未到期不应刷新: %d", n)
	}
	if len(*handles) != 3 {
		t.Fatalf("每个事件都应顺延截止时间（重置定时器）: %d", len(*handles))
	}
	for _, h := range *handles {
		if h.d != 10*time.Second {
			t.Fatalf("防抖窗口应为 delay=10s，实际 %s", h.d)
		}
	}

	// 旧一代定时器回调迟到不得触发提前刷新。
	(*handles)[0].fn()
	(*handles)[1].fn()
	if n := len(host.callsSnapshot()); n != 0 {
		t.Fatalf("旧防抖定时器回调不应触发刷新: %d", n)
	}

	// 最新一代到期：整批只刷新一轮。
	(*handles)[2].fn()
	calls := host.callsSnapshot()
	var embyPaths []string
	jellyfinCalls := 0
	for _, c := range calls {
		switch c.req.Server {
		case "Emby-A":
			embyPaths = append(embyPaths, c.req.Path)
		case "Jellyfin-B":
			jellyfinCalls++
			if c.req.Mode != pluginsdk.RefreshModeLibrary || c.req.Path != "" {
				t.Fatalf("Jellyfin 应根库刷新: %+v", c.req)
			}
		default:
			t.Fatalf("不应刷新未选中服务器 %s", c.req.Server)
		}
	}
	if len(embyPaths) != 2 || embyPaths[0] != p1 || embyPaths[1] != p2 {
		t.Fatalf("Emby 应按批次内去重后的目标路径提交刷新: %+v", embyPaths)
	}
	if jellyfinCalls != 1 {
		t.Fatalf("上游 Jellyfin 根库刷新每批仅调用一次，实际 %d", jellyfinCalls)
	}

	// pending 已清空：再次调用旧回调不会重复刷新。
	(*handles)[2].fn()
	if n := len(host.callsSnapshot()); n != len(calls) {
		t.Fatalf("批次刷新后重复触发不应再刷新: %d -> %d", len(calls), n)
	}
}

func TestDebounceRealTimerBatchFlush(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
	)
	p := newTestPlugin(host, Config{Enabled: true, Delay: 0.12, MediaServers: []string{"Emby-A", "Jellyfin-B"}})
	_ = p.OnEvent(context.Background(), transferEvent(payloadWithDest("/media/a.mkv")))
	time.Sleep(40 * time.Millisecond)
	_ = p.OnEvent(context.Background(), transferEvent(payloadWithDest("/media/b.mkv")))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(host.callsSnapshot()) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // 确认原窗口与迟到窗口都不会再补刷
	calls := host.callsSnapshot()
	emby, jelly := 0, 0
	for _, c := range calls {
		if c.req.Server == "Emby-A" {
			emby++
		}
		if c.req.Server == "Jellyfin-B" {
			jelly++
		}
	}
	if emby != 2 || jelly != 1 {
		t.Fatalf("真实定时器防抖聚合应为 Emby 2 路径 + Jellyfin 1 根库，实际 emby=%d jelly=%d (%+v)", emby, jelly, calls)
	}
}

func TestDebouncePreCheckDropsEventWhenSelectedServerInactive(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-Off", Type: "emby", Enabled: false},
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-Other", Type: "emby", Enabled: true},
	)
	p := newTestPlugin(host, Config{Enabled: true, Delay: 10, MediaServers: []string{"Emby-Off"}})
	handles := installFakeAfterFunc(p)
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	p.mu.RLock()
	pendingLen := len(p.pendingItems)
	p.mu.RUnlock()
	if pendingLen != 0 || len(*handles) != 0 {
		t.Fatalf("无已连接选中服务器时上游直接丢弃事件，不应入队 pending=%d timers=%d", pendingLen, len(*handles))
	}
}

func TestReinitDropsOldGenerationPendingDebounce(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	p := NewPlugin()
	p.host = host
	p.serverListSupported = true
	p.cfg = Config{Enabled: true, Delay: 10, MediaServers: []string{"Emby-A"}}
	handles := installFakeAfterFunc(p)
	_ = p.OnEvent(context.Background(), transferEvent(basePayload()))
	if len(*handles) != 1 {
		t.Fatalf("预期 1 个防抖定时器，实际 %d", len(*handles))
	}
	if _, err := p.Init(context.Background(), nil, pluginsdk.InitRequest{
		Config: map[string]any{"enabled": true, "delay": 0, "mediaservers": []any{"Emby-B"}},
	}); err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	// 旧定时器回调迟到：代际已失效，不得向旧配置服务器写入刷新。
	(*handles)[0].fn()
	time.Sleep(30 * time.Millisecond)
	if n := len(host.callsSnapshot()); n != 0 {
		t.Fatalf("重 Init 后旧代防抖任务不应再执行: %+v", host.callsSnapshot())
	}
}

func TestSaveConfigPreservesMediaserversAndServesOptions(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: true},
	)
	p := newTestPlugin(host, Config{Enabled: true, Delay: 7, MediaServers: []string{"Emby-A"}})
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/config", Body: []byte(`{"mediaservers":["Plex-C"]}`),
	})
	if !strings.Contains(string(resp.Body), `"success":true`) {
		t.Fatalf("部分保存 mediaservers 应成功: %s", resp.Body)
	}
	cfg := p.currentCfgForTest()
	if !cfg.Enabled || cfg.Delay != 7 || len(cfg.MediaServers) != 1 || cfg.MediaServers[0] != "Plex-C" {
		t.Fatalf("部分保存后配置合并错误: %+v", cfg)
	}
	saved := host.savedSnapshot()
	if len(saved) != 1 {
		t.Fatalf("应保存一次配置，实际 %d", len(saved))
	}
	rawList, ok := saved[0]["mediaservers"].([]string)
	if !ok || len(rawList) != 1 || rawList[0] != "Plex-C" {
		t.Fatalf("宿主持久化的 mediaservers 错误: %#v", saved[0]["mediaservers"])
	}

	req := httptest.NewRequest(http.MethodGet, "/mediaservers", nil)
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /mediaservers 状态码 %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Success bool `json:"success"`
		Data    struct {
			Servers []pluginsdk.UIOption `json:"servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.Success || len(out.Data.Servers) != 2 {
		t.Fatalf("GET /mediaservers 选项错误: err=%v %+v", err, out)
	}
}
