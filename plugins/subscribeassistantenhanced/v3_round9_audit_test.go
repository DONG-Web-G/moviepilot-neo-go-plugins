package main

import (
	"context"
	"testing"
)

func TestRound9ToggleFailureIsNotSuccess(t *testing.T) {
	cases := []string{"读取订阅列表失败：timeout", "没有找到符合要求的订阅", "未能获取到订阅信息", "暂停订阅失败：denied", "恢复订阅失败：denied", "未能切换订阅状态"}
	for _, msg := range cases {
		if !isToggleFailureMessage(msg) {
			t.Fatalf("expected failure classification for %q", msg)
		}
	}
	if isToggleFailureMessage("已暂停") {
		t.Fatal("normal toggle message classified as failure")
	}
}

func TestRound9ResetClearsSubscribeEventMarkers(t *testing.T) {
	ctx := context.Background()
	kv := NewMemoryKV()
	s := NewTaskStore(kv)
	if err := s.UpdateSubscribeEventMarkers(ctx, func(m map[string]SubscribeEventMarker) bool {
		m["42"] = SubscribeEventMarker{ID: 42, Event: "complete", At: 1}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.ResetAllDomainBuckets(ctx)
	if got := s.ReadSubscribeEventMarkers(ctx); len(got) != 0 {
		t.Fatalf("markers survived reset: %#v", got)
	}
}
