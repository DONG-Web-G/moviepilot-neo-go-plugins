package main

import (
	"context"
	"errors"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestStoreLoadIsTransactional(t *testing.T) {
	host := newFakeHost()
	ctx := context.Background()
	if err := host.KVSet(ctx, kvKeyHistory, []HistoryItem{{Time: "2026-12-26 10:00:00", Title: "old", OK: true}}); err != nil {
		t.Fatal(err)
	}
	if err := host.KVSet(ctx, kvKeyStats, Stats{Success: 1, LastTime: "2026-12-26 10:00:00"}); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.kvGetErrs = map[string]error{kvKeyStats: errors.New("stats read failed")}
	host.mu.Unlock()

	store := newStore(host, nil)
	if err := store.Load(ctx); err == nil {
		t.Fatal("Load must fail when stats cannot be read")
	}
	history, stats, pending := store.Snapshot()
	if len(history) != 0 || stats.Success != 0 || pending != nil {
		t.Fatalf("partial load must not apply any state: history=%+v stats=%+v pending=%+v", history, stats, pending)
	}

	// 修复读取后重试应一次恢复全部状态。
	host.mu.Lock()
	host.kvGetErrs = nil
	host.mu.Unlock()
	if err := store.Load(ctx); err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	history, stats, _ = store.Snapshot()
	if len(history) != 1 || stats.Success != 1 {
		t.Fatalf("reload did not restore state: history=%+v stats=%+v", history, stats)
	}
}

func TestInitFailsClosedOnStoreLoadError(t *testing.T) {
	host := newFakeHost()
	host.kvGetErr = errors.New("kv unavailable")
	p := newPlugin()
	beforeStore := p.store

	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
	}})
	if err == nil || resp != nil {
		t.Fatalf("Init must fail when push history cannot be loaded, resp=%+v err=%v", resp, err)
	}
	p.mu.RLock()
	stopping := p.workerStopping
	store := p.store
	queue := p.queue
	p.mu.RUnlock()
	if !stopping {
		t.Fatal("workerStopping must stay true after failed Init")
	}
	if store != beforeStore || queue != nil {
		t.Fatal("failed Init must not replace store or publish event queue")
	}
	host.mu.Lock()
	sets := host.kvSets
	host.mu.Unlock()
	if sets != 0 {
		t.Fatalf("failed Init must not write KV, kvSets=%d", sets)
	}
}
