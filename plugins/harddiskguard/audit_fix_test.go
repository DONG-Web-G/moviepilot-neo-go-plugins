package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestInitFailsClosedWithoutOverwritingStateOnKVReadError(t *testing.T) {
	h := newFakeHost()
	// 预置宿主 KV 中可恢复的数据，并让最后一个 key 读取失败。
	if err := h.KVSet(context.Background(), kvStateKey, map[string]TaskState{
		"qb|kv-hash": {Key: "qb|kv-hash", Hash: "kv-hash", Downloader: "qb", Stage: stageWaiting},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.KVSet(context.Background(), kvHistoryKey, []RunSummary{{Time: "2026-12-28 04:00:00", Trigger: "scheduled"}}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.kvGetErrs = map[string]error{kvHandledHistory: errors.New("kv read failed")}
	h.mu.Unlock()

	p := NewPlugin()
	oldState := map[string]TaskState{"qb|memory": {Key: "qb|memory", Stage: stageWaiting, Downloader: "qb"}}
	oldHistory := []RunSummary{{Time: "2026-12-27 04:00:00", Trigger: "scheduled"}}
	p.mu.Lock()
	p.states = oldState
	p.history = oldHistory
	p.mu.Unlock()

	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{})
	if err == nil || resp != nil {
		t.Fatalf("Init must fail when any KV bucket cannot be read, resp=%+v err=%v", resp, err)
	}

	p.mu.RLock()
	_, hasMemory := p.states["qb|memory"]
	_, hasKV := p.states["qb|kv-hash"]
	histLen := len(p.history)
	hostAfter := p.host
	p.mu.RUnlock()
	if !hasMemory || hasKV || histLen != 1 {
		t.Fatalf("failed load must not partially apply KV: states=%+v history=%+v", p.states, p.history)
	}
	if hostAfter != nil {
		t.Fatal("failed Init must roll back the host reference")
	}
	h.mu.Lock()
	sets := h.kvSets
	h.mu.Unlock()
	if sets != 2 { // 仅测试预置时的两次写入
		t.Fatalf("failed Init must not write KV, kvSets=%d", sets)
	}
}

func TestRunGlobalDownloaderErrorCountsFailure(t *testing.T) {
	h := newFakeHost()
	h.downloadersErr = errors.New("host rpc down")
	p := NewPlugin()
	p.host = h
	p.cfg = scanConfig(false)

	sum, err := p.run(context.Background(), "manual", false)
	if err == nil {
		t.Fatal("run must report global downloader failure")
	}
	if sum.Failed != 1 {
		t.Fatalf("global downloader failure must be counted in Failed, got %d (%+v)", sum.Failed, sum)
	}
	if len(sum.DownloaderErrors) != 1 || !strings.Contains(sum.DownloaderErrors[0], "host rpc down") {
		t.Fatalf("downloader error detail missing: %+v", sum.DownloaderErrors)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.history) == 0 || p.history[0].Failed != 1 {
		t.Fatalf("recorded history must expose the failure count: %+v", p.history)
	}
}
