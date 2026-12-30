package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestEventMapping(t *testing.T) {
	cases := map[string]string{
		"":                          "",
		"organizer.completed":       pluginsdk.EventTransferComplete,
		"sync.completed":            "",
		"metadata.scrape.completed": pluginsdk.EventMediaScraped,
	}
	for trigger, want := range cases {
		if got := triggerEventToHostEvent(trigger); got != want {
			t.Errorf("trigger %q => %q, want %q", trigger, got, want)
		}
	}
}

func TestOnEventSchedulingDedupeAndUnavailable(t *testing.T) {
	host := newFakeHost()
	host.servers = fixtureServers()
	p := initTestPlugin(t, host, map[string]any{
		"trigger_event": "organizer.completed", "delay": 3600,
		"selected_servers": []any{"s1"},
	})
	ev := pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"transfer_id": float64(42), "title": "测试电影", "year": "2025", "success": true,
		},
	}
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	p.eventMu.Lock()
	timerSet := p.eventTimer != nil
	keyCount := len(p.eventKeys)
	p.eventMu.Unlock()
	if !timerSet || keyCount != 1 {
		t.Fatalf("expected scheduled timer with one key: timer=%v keys=%d", timerSet, keyCount)
	}
	// 重复事件在延迟窗口内合并。
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("duplicate OnEvent: %v", err)
	}
	p.eventMu.Lock()
	keyCount = len(p.eventKeys)
	p.eventMu.Unlock()
	if keyCount != 1 {
		t.Fatalf("duplicate event not deduped: keys=%d", keyCount)
	}
	// 其他事件不应影响窗口。
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"title": "x"}}); err != nil {
		t.Fatalf("unrelated event: %v", err)
	}
	p.eventMu.Lock()
	keyCount = len(p.eventKeys)
	p.eventMu.Unlock()
	if keyCount != 1 {
		t.Fatalf("unrelated event changed queue: keys=%d", keyCount)
	}
	// Stop 清理定时器。
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	p.eventMu.Lock()
	timerSet = p.eventTimer != nil
	p.eventMu.Unlock()
	if timerSet {
		t.Fatalf("timer should be cleared on Stop")
	}
}

func TestOnEventSkipsSyncScrapeNoChangesAndNoServers(t *testing.T) {
	host := newFakeHost()
	host.servers = fixtureServers()

	t.Run("sync.completed unavailable", func(t *testing.T) {
		p := initTestPlugin(t, host, map[string]any{
			"trigger_event": "sync.completed", "selected_servers": []any{"s1"}, "delay": 3600,
		})
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{"title": "x"}}); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		p.eventMu.Lock()
		defer p.eventMu.Unlock()
		if p.eventTimer != nil {
			t.Fatalf("sync.completed has no host event and must not schedule")
		}
	})

	t.Run("scrape without changes", func(t *testing.T) {
		p := initTestPlugin(t, host, map[string]any{
			"trigger_event": "metadata.scrape.completed", "selected_servers": []any{"s1"}, "delay": 3600,
		})
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
			Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"generated_files": float64(0)},
		}); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		p.eventMu.Lock()
		defer p.eventMu.Unlock()
		if p.eventTimer != nil {
			t.Fatalf("zero generated_files must skip scheduling")
		}
	})

	t.Run("no servers selected", func(t *testing.T) {
		p := initTestPlugin(t, host, map[string]any{
			"trigger_event": "organizer.completed", "selected_servers": []any{}, "delay": 3600,
		})
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{"title": "x"}}); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		p.eventMu.Lock()
		defer p.eventMu.Unlock()
		if p.eventTimer != nil {
			t.Fatalf("no servers must skip scheduling")
		}
	})

	t.Run("scrape event without generated_files skips", func(t *testing.T) {
		p := initTestPlugin(t, host, map[string]any{
			"trigger_event": "metadata.scrape.completed", "selected_servers": []any{"s1"}, "delay": 3600,
		})
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
			Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"title": "电影", "target_path": "/media/x"},
		}); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		p.eventMu.Lock()
		defer p.eventMu.Unlock()
		if p.eventTimer != nil {
			t.Fatalf("expected media.scraped without generated_files to skip")
		}
	})

	t.Run("scrape event with generated_files schedules", func(t *testing.T) {
		p := initTestPlugin(t, host, map[string]any{
			"trigger_event": "metadata.scrape.completed", "selected_servers": []any{"s1"}, "delay": 3600,
		})
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
			Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"title": "电影", "target_path": "/media/x", "generated_files": []any{"poster.jpg"}},
		}); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		p.eventMu.Lock()
		defer p.eventMu.Unlock()
		if p.eventTimer == nil {
			t.Fatalf("expected media.scraped with generated_files to schedule")
		}
	})
}

func TestOnEventTriggersGeneration(t *testing.T) {
	host, p := setupGenerationFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 0,
	})
	host.existsFn = func(pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error) {
		return locateResponse("s1", "s1-movies"), nil
	}
	ev := pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: map[string]any{"transfer_id": float64(1), "title": "测试电影", "success": true},
	}
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(host.uploads()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("event-triggered generation did not upload")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// 不等待历史写入完成即可确认上传已发生；再给状态落盘一点时间。
	time.Sleep(200 * time.Millisecond)
	if rec, ok := p.state.Get("s1", "s1-movies"); !ok || rec.Status != "updated" {
		t.Fatalf("event generation state: %+v ok=%v", rec, ok)
	}
}
