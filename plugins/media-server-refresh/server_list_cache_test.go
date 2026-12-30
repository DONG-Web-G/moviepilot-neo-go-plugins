package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestRefreshEnumeratesServersWithoutFeatureGate(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	p := NewPlugin()
	if _, err := p.Init(context.Background(), nil, pluginsdk.InitRequest{
		Config:       map[string]any{"enabled": true, "mediaservers": []any{"Emby-A"}},
		HostFeatures: []string{pluginsdk.HostFeatureMediaServerRefresh},
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	p.host = host

	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if got := host.listCallCount(); got != 1 {
		t.Fatalf("应直接调用媒体服清单接口枚举服务器，实际 %d 次", got)
	}
	calls := host.callsSnapshot()
	if len(calls) != 1 || calls[0].req.Server != "Emby-A" || calls[0].req.Mode != pluginsdk.RefreshModeByPath ||
		calls[0].req.Path != "/strm/电影/星际穿越 (2014)/星际穿越.strm" {
		t.Fatalf("按枚举清单刷新参数错误: %+v", calls)
	}
}

func TestMediaServerListCacheAndExpiry(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
	)
	p := newTestPlugin(host, Config{Enabled: true})
	now := time.Unix(1700000000, 0)
	p.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
			t.Fatalf("OnEvent #%d: %v", i, err)
		}
	}
	if got := host.listCallCount(); got != 1 {
		t.Fatalf("TTL 内应只枚举一次媒体服，实际 %d", got)
	}
	calls := host.callsSnapshot()
	if len(calls) != 6 {
		t.Fatalf("3 次事件应各刷新 2 个媒体服，实际 %d", len(calls))
	}
	if calls[0].req.Server != "Jellyfin-B" || calls[0].req.Mode != pluginsdk.RefreshModeLibrary ||
		calls[1].req.Server != "Emby-A" || calls[1].req.Mode != pluginsdk.RefreshModeByPath {
		t.Fatalf("缓存列表刷新映射错误: %+v %+v", calls[0].req, calls[1].req)
	}

	now = now.Add(serverListCacheTTL + time.Second)
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent after TTL: %v", err)
	}
	if got := host.listCallCount(); got != 2 {
		t.Fatalf("TTL 过期后应重新枚举媒体服，实际 %d", got)
	}
	if got := len(host.callsSnapshot()); got != 8 {
		t.Fatalf("TTL 后事件应再刷新 2 个媒体服，实际 %d", got)
	}
}

func TestMediaServerListReusesStaleCacheOnError(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Jellyfin-B", Type: "jellyfin", Enabled: true})
	p := newTestPlugin(host, Config{Enabled: true})
	now := time.Unix(1700000000, 0)
	p.now = func() time.Time { return now }

	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if got := host.listCallCount(); got != 1 {
		t.Fatalf("首次应枚举媒体服，实际 %d", got)
	}
	// 让缓存过期，再制造列表读取失败：必须沿用旧缓存并保留 Jellyfin 根库语义。
	now = now.Add(serverListCacheTTL + time.Second)
	host.listErr = context.DeadlineExceeded
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent stale: %v", err)
	}
	if got := host.listCallCount(); got != 2 {
		t.Fatalf("缓存过期后应尝试重新枚举，实际 %d", got)
	}
	// 重试间隔内不再请求媒体服，继续使用旧缓存。
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent backoff: %v", err)
	}
	if got := host.listCallCount(); got != 2 {
		t.Fatalf("重试间隔内不应重复枚举，实际 %d", got)
	}
	// 间隔过后再重试（仍失败，继续沿用旧缓存）。
	now = now.Add(serverListRetryBackoff + time.Second)
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent retry: %v", err)
	}
	if got := host.listCallCount(); got != 3 {
		t.Fatalf("重试间隔后应再次枚举，实际 %d", got)
	}

	calls := host.callsSnapshot()
	if len(calls) != 4 {
		t.Fatalf("4 次事件均应刷新缓存中的 Jellyfin，实际 %d", len(calls))
	}
	for i, call := range calls {
		if call.err != nil || call.req.Server != "Jellyfin-B" || call.req.Mode != pluginsdk.RefreshModeLibrary {
			t.Fatalf("第 %d 次刷新未沿用旧缓存语义: %+v", i, call)
		}
	}
}

func TestMediaServerListNoCacheFailureSkipsAndRateLimits(t *testing.T) {
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host.listErr = context.DeadlineExceeded
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})
	now := time.Unix(1700000000, 0)
	p.now = func() time.Time { return now }

	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if got := host.listCallCount(); got != 1 {
		t.Fatalf("首次失败应尝试枚举一次，实际 %d", got)
	}
	// 无缓存且仍在限频窗口内：不重复枚举，也不盲刷路径。
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent backoff: %v", err)
	}
	if got := host.listCallCount(); got != 1 {
		t.Fatalf("失败限频窗口内不应重复枚举，实际 %d", got)
	}
	now = now.Add(serverListRetryBackoff + time.Second)
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent retry: %v", err)
	}
	if got := host.listCallCount(); got != 2 {
		t.Fatalf("失败限频窗口后应重新枚举，实际 %d", got)
	}
	if calls := host.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("无缓存枚举持续失败时不应产生刷新调用: %+v", calls)
	}

	// 枚举恢复后按真实服务器清单正常刷新。
	now = now.Add(serverListRetryBackoff + time.Second)
	host.listErr = nil
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent recovered: %v", err)
	}
	calls := host.callsSnapshot()
	if len(calls) != 1 || calls[0].err != nil || calls[0].req.Server != "Emby-A" ||
		calls[0].req.Mode != pluginsdk.RefreshModeByPath || calls[0].req.Path == "" {
		t.Fatalf("恢复后刷新参数错误: %+v", calls)
	}
}

func TestMediaServerListDoesNotCacheEmptyResults(t *testing.T) {
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Ugreen", Type: "ugreen", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-Off", Type: "emby", Enabled: false},
	)
	p := newTestPlugin(host, Config{Enabled: true})

	for i := 0; i < 2; i++ {
		if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
			t.Fatalf("OnEvent #%d: %v", i, err)
		}
	}
	if got := host.listCallCount(); got != 2 {
		t.Fatalf("没有可刷新实例时不应缓存空结果，两次事件应各枚举一次，实际 %d", got)
	}
	if got := len(host.callsSnapshot()); got != 0 {
		t.Fatalf("无 Emby/Jellyfin/Plex 时不应刷新，实际 %d 次", got)
	}
}

func TestMediaServerListCoalescesConcurrentEvents(t *testing.T) {
	const workers = 8
	host := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host.listStarted = make(chan struct{}, 1)
	host.listRelease = make(chan struct{})
	p := newTestPlugin(host, Config{Enabled: true})

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(host.listRelease) }) }
	t.Cleanup(release)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
				t.Errorf("OnEvent: %v", err)
			}
		}()
	}

	select {
	case <-host.listStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("并发事件未触发媒体服枚举")
	}
	release()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("并发事件未在超时内完成")
	}

	if got := host.listCallCount(); got != 1 {
		t.Fatalf("并发事件应合并为一次媒体服枚举，实际 %d", got)
	}
	if got := len(host.callsSnapshot()); got != workers {
		t.Fatalf("每个事件都应完成一次刷新，实际 %d", got)
	}
}

type blockingListHost struct {
	*fakeRefreshHost
}

func (b *blockingListHost) ListAnnualMediaServers(ctx context.Context) ([]pluginsdk.AnnualMediaServerOverview, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestMediaServerListTimeoutSkipsWithoutBlindByPath(t *testing.T) {
	base := newFakeRefreshHost(pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true})
	host := &blockingListHost{fakeRefreshHost: base}
	p := newTestPlugin(host, Config{Enabled: true, MediaServers: []string{"Emby-A"}})
	p.serverCacheTimeout = 25 * time.Millisecond

	start := time.Now()
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("媒体服枚举超时后应及时返回，实际耗时 %s", elapsed)
	}
	if calls := base.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("枚举超时且无缓存时不应盲刷已选服务器: %+v", calls)
	}
}
