package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// summaryFakeHost 在 fakeRefreshHost 之上模拟宿主 #591 ListMediaServers 轻量桥。
type summaryFakeHost struct {
	*fakeRefreshHost
	mu             sync.Mutex
	summaries      []pluginsdk.MediaServerSummary
	summaryErr     error
	summaryCalls   int
	unsuccessCalls map[string]bool
}

func (s *summaryFakeHost) ListMediaServers(ctx context.Context) ([]pluginsdk.MediaServerSummary, error) {
	s.mu.Lock()
	s.summaryCalls++
	err := s.summaryErr
	out := append([]pluginsdk.MediaServerSummary(nil), s.summaries...)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *summaryFakeHost) RefreshMediaServer(ctx context.Context, req pluginsdk.MediaServerRefreshRequest) (*pluginsdk.MediaServerRefreshResponse, error) {
	s.mu.Lock()
	unsuccess := s.unsuccessCalls[req.Server]
	s.mu.Unlock()
	if unsuccess {
		return &pluginsdk.MediaServerRefreshResponse{Success: false, Server: req.Server, Message: "mock failure"}, nil
	}
	return s.fakeRefreshHost.RefreshMediaServer(ctx, req)
}

func (s *summaryFakeHost) summaryCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summaryCalls
}

func TestMSRListMediaServersPreferredAvoidsAnnualUsersCalls(t *testing.T) {
	base := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host := &summaryFakeHost{
		fakeRefreshHost: base,
		summaries: []pluginsdk.MediaServerSummary{
			// ID 故意与 Name 不同：RefreshMediaServer 按 m.clients[cfg.Name] 匹配，必须传 Name。
			{ID: "uuid-emby-001", Name: "Emby-A", Type: "emby", Enabled: true},
			{ID: "uuid-jf-002", Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
		},
	}
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})

	for i := 0; i < 2; i++ {
		if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	if host.listCallCount() != 0 {
		t.Fatalf("所选 Emby 已由 ListMediaServers 覆盖时，不应调用会请求 /Users 的 ListAnnualMediaServers: %d", host.listCallCount())
	}
	if got := host.summaryCallCount(); got != 1 {
		t.Fatalf("TTL 内应只调用一次 ListMediaServers（缓存生效），got=%d", got)
	}
	calls := host.callsSnapshot()
	if len(calls) != 2 {
		t.Fatalf("两次事件应各产生一次刷新，got=%d", len(calls))
	}
	for _, c := range calls {
		if c.req.Server != "Emby-A" || c.req.Mode != pluginsdk.RefreshModeByPath || c.req.Path != "/strm/电影/星际穿越 (2014)/星际穿越.strm" {
			t.Fatalf("刷新请求应按 Name=Emby-A 按路径刷新: %+v", c.req)
		}
	}
}

func TestMSRListMediaServersSupplementsPlexFromAnnual(t *testing.T) {
	base := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: true},
	)
	host := &summaryFakeHost{
		fakeRefreshHost: base,
		summaries: []pluginsdk.MediaServerSummary{
			{ID: "emby-id-9", Name: "Emby-A", Type: "emby", Enabled: true},
		},
	}
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A", "Plex-C"}})
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if host.listCallCount() != 1 {
		t.Fatalf("所选 Plex 不在 ListMediaServers 中时应合并一次 ListAnnualMediaServers，calls=%d", host.listCallCount())
	}
	calls := host.callsSnapshot()
	if len(calls) != 2 {
		t.Fatalf("Emby 与 Plex 应各按 by_path 刷新一次，calls=%+v", calls)
	}
	gotServers := map[string]string{}
	for _, c := range calls {
		gotServers[c.req.Server] = c.req.Mode
	}
	if gotServers["Emby-A"] != pluginsdk.RefreshModeByPath || gotServers["Plex-C"] != pluginsdk.RefreshModeByPath {
		t.Fatalf("Plex/Emby 均应使用 by_path 刷新: %v", gotServers)
	}
}

func TestMSRServerUIOptionsCompletesPlexAfterRefreshCachedSubset(t *testing.T) {
	base := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: true},
	)
	host := &summaryFakeHost{
		fakeRefreshHost: base,
		summaries: []pluginsdk.MediaServerSummary{
			{ID: "id1", Name: "Emby-A", Type: "emby", Enabled: true},
		},
	}
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if host.listCallCount() != 0 {
		t.Fatalf("刷新路径不应触发 annual: %d", host.listCallCount())
	}
	opts := p.serverUIOptions(context.Background())
	if len(opts) != 2 || opts[0].Value != "Emby-A" || opts[1].Value != "Plex-C" {
		t.Fatalf("UI 选项应补齐 Plex-C: %+v", opts)
	}
}

func TestMSRListMediaServersFallbackAndAnnualDisabledGate(t *testing.T) {
	// 1. ListMediaServers 报错（如网关未装配返回 503）：回退 ListAnnualMediaServers。
	base := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host := &summaryFakeHost{
		fakeRefreshHost: base,
		summaryErr:      errors.New("503 媒体服务器能力网关未配置"),
	}
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if host.listCallCount() != 1 || len(host.callsSnapshot()) != 1 {
		t.Fatalf("ListMediaServers 失败应回退 annual 并正常刷新: listCalls=%d refresh=%+v", host.listCallCount(), host.callsSnapshot())
	}

	// 2. 宿主仅有 mediaserver.library_media.v1 而无 stats.annual.v1：门控开启、annual 禁用，失败时不调 annual。
	p2 := NewPlugin()
	if _, err := p2.Init(context.Background(), nil, pluginsdk.InitRequest{
		Config:       map[string]any{"enabled": true, "mediaservers": []string{"Emby-A"}},
		HostFeatures: []string{pluginsdk.HostFeatureMediaServerLibraryMedia},
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if !p2.serverListSupported || !p2.annualListDisabled {
		t.Fatalf("仅 library_media 能力时 serverListSupported 应为 true 且 annualListDisabled 为 true: %+v", p2)
	}
	host2 := &summaryFakeHost{
		fakeRefreshHost: newFakeRefreshHost(),
		summaryErr:      errors.New("temporary failure"),
	}
	p2.host = host2
	p2.refreshBatch(host2, p2.cfg, []refreshMediaItem{{TargetPath: "/m/a.mkv"}})
	if host2.listCallCount() != 0 {
		t.Fatalf("annualListDisabled 时不应回退调用 ListAnnualMediaServers: %d", host2.listCallCount())
	}
	// 无缓存失败回退：只对已选服务器发 by_path，绝不发空 Server。
	calls := host2.callsSnapshot()
	if len(calls) != 1 || calls[0].req.Server != "Emby-A" {
		t.Fatalf("无清单时应只对已选服务器做安全 by_path 回退: %+v", calls)
	}
}

func TestMSRReportRefreshHandlesSuccessFalse(t *testing.T) {
	if reportRefresh("/p", "Emby-A", "emby", &pluginsdk.MediaServerRefreshResponse{Success: false, Message: "fail"}, nil) {
		t.Fatal("Success=false 且 err=nil 时应判定为失败")
	}
	if !reportRefresh("/p", "Emby-A", "emby", &pluginsdk.MediaServerRefreshResponse{Success: true}, nil) {
		t.Fatal("Success=true 应判定为成功")
	}
}

func TestMSRMediaServerListCacheDoesNotDeadlock(t *testing.T) {
	// 并发事件与 UI 拉取共享缓存与锁，确认无死锁。
	base := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host := &summaryFakeHost{
		fakeRefreshHost: base,
		summaries:       []pluginsdk.MediaServerSummary{{Name: "Emby-A", Type: "emby", Enabled: true}},
	}
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if i%2 == 0 {
					_, _ = p.mediaServerList(context.Background(), host)
				} else {
					_ = p.serverUIOptions(context.Background())
				}
			}(i)
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("并发枚举媒体服清单发生死锁")
	}
}
