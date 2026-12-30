package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestCleanupPartialFailureRestoresRemainingSnapshot(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, mock := newTestPlugin(now)
	mock.failDeleteTransferDest = true
	ctx := context.Background()

	key := "themoviedb|600|S01|normal|1,2"
	snap := CleanupSnapshot{
		MediaSource:    "themoviedb",
		MediaID:        "600",
		Type:           MediaTypeTV,
		Season:         "S01",
		Scene:          "normal",
		TargetEpisodes: []int{1, 2},
		Time:           float64(now.Unix()),
		Histories: []TransferHistoryEntry{
			{ID: 1, Episodes: "E01", Dest: "/lib/e1.mkv", Src: "/src/e1.mkv"},
			{ID: 2, Episodes: "E02", Dest: "/lib/e2.mkv", Src: "/src/e2.mkv"},
		},
	}
	if err := p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m[key] = snap
		return true
	}); err != nil {
		t.Fatal(err)
	}

	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 600, MediaTypeTV, intPtr(1), intPtr(1), "/lib/e1.mkv")

	got := p.store.ReadCleanupHistories(ctx)[key]
	if len(got.Histories) != 2 {
		t.Fatalf("expected remaining and failed histories to be preserved, got %d", len(got.Histories))
	}
	seen := map[int64]bool{}
	for _, h := range got.Histories {
		seen[h.ID] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("expected history IDs 1 and 2, got %+v", got.Histories)
	}
}

func TestListAllSubscribesFiltersNilEntries(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	mock.items = []pluginsdk.SubscribeItem{
		{ID: 1, Name: "Show", Type: MediaTypeTV, State: "S"},
	}
	cli := NewMPClient(hc, func() Config { return DefaultConfig() })
	subs, err := cli.ListAllSubscribes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0] == nil || subs[0].ID != 1 || subs[0].State != "S" {
		t.Fatalf("expected native include_inactive list with paused subscribe, got %+v", subs)
	}
	for _, line := range mock.requestLog() {
		if strings.Contains(line, "GET /host/v1/subscribes") && !strings.Contains(line, "include_inactive=true") {
			t.Fatalf("ListAllSubscribes must request include_inactive=true natively, got %q", line)
		}
	}
}

func TestSaveConfigMapConsumesOneShotFlags(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()

	if err := p.saveConfigMap(ctx, map[string]any{"enabled": true, "reset_task": true, "onlyonce": true}); err != nil {
		t.Fatal(err)
	}
	cfg := p.currentConfig()
	if cfg.ResetTask || cfg.OnlyOnce {
		t.Fatalf("one-shot flags must not remain true after save: %+v", cfg)
	}
}

func TestDeleteMediaFileHostStatusClassification(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/storage/delete-file", func(w http.ResponseWriter, r *http.Request) {
		var req pluginsdk.DeleteStorageFileRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Path {
		case "/media/missing.mkv":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "目标存储文件或目录不存在: " + req.Path})
		case "/media/policy-denied.mkv":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "目标路径属于受保护根目录或符号链接"})
		case "/media/bizfail.mkv":
			_ = json.NewEncoder(w).Encode(pluginsdk.StorageDeleteResponse{Success: false, Message: "远端存储删除被拒绝"})
		default:
			_ = json.NewEncoder(w).Encode(pluginsdk.StorageDeleteResponse{Success: true, Deleted: true})
		}
	})
	hc := newUnixBridgeHostClient(t, mux)
	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	ctx := context.Background()

	if ok, err := mp.DeleteMediaFile(ctx, "local", "/media/missing.mkv"); !ok || err != nil {
		t.Fatalf("404 target-not-found must be idempotent success, got ok=%v err=%v", ok, err)
	}
	if ok, err := mp.DeleteMediaFile(ctx, "local", "/media/policy-denied.mkv"); ok || err == nil {
		t.Fatalf("403 policy denial must surface error, got ok=%v err=%v", ok, err)
	}
	if ok, err := mp.DeleteMediaFile(ctx, "local", "/media/bizfail.mkv"); ok || err == nil || !strings.Contains(err.Error(), "远端存储删除被拒绝") {
		t.Fatalf("HTTP 200 Success=false must surface message, got ok=%v err=%v", ok, err)
	}
	if ok, err := mp.DeleteMediaFile(ctx, "local", "/media/ok.mkv"); !ok || err != nil {
		t.Fatalf("normal delete must succeed, got ok=%v err=%v", ok, err)
	}

	// 未注册路由纯文本 404 会被 SDK 包装为 ErrUnsupportedCapability，绝不能当作“目标文件不存在”幂等吞掉。
	unregMux := http.NewServeMux()
	unregMux.HandleFunc("/host/v1/storage/delete-file", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("404 page not found"))
	})
	mp2 := NewMPClient(newUnixBridgeHostClient(t, unregMux), func() Config { return DefaultConfig() })
	if ok, err := mp2.DeleteMediaFile(ctx, "local", "/media/missing.mkv"); ok || err == nil {
		t.Fatalf("unregistered route 404 must not be treated as file-not-found, got ok=%v err=%v", ok, err)
	}
}

func TestCommandReplyBridgePayloadAndFailureAudit(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	p.cfg.PauseEnhancedEnabled = true
	hc, host := newSAEHostClient(t)
	season := 1
	host.items = []pluginsdk.SubscribeItem{{ID: 702, Name: "群命令剧", Type: MediaTypeTV, State: "R", Season: &season}}
	host.notifyResp = pluginsdk.NotifySendResponse{Success: true}
	p.api = NewMPClient(hc, func() Config { return DefaultConfig() })

	ctx := context.Background()
	payload := map[string]any{
		"plugin_id": pluginID, "command": "/subscribe_toggle", "action": "subscribe_toggle",
		"args": "702", "raw_text": "/subscribe_toggle 702", "channel": "telegram",
		"userid": "alice", "chat_id": "-100123",
	}
	p.handleMessageActionCommand(ctx, p.cfg, payload)

	host.mu.Lock()
	reqs := append([]pluginsdk.NotifyMessageRequest(nil), host.notifyReqs...)
	host.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 command reply notify over bridge, got %d", len(reqs))
	}
	r := reqs[0]
	if r.MType != "插件" || r.UserID != "alice" || r.ChatID != "-100123" || r.Channel != "telegram" || r.Title == "" {
		t.Fatalf("command reply payload violates host command-reply contract: %+v", r)
	}

	// 宿主返回 HTTP 200 + Success=false 时，SendNotify 报错并记入审计。
	host.mu.Lock()
	host.notifyResp = pluginsdk.NotifySendResponse{Success: false, Message: "会话授权失败"}
	host.mu.Unlock()
	// 直接重置去重表确保再次执行命令。
	p.cmdDedupeMu.Lock()
	p.recentPluginActions = map[string]int64{}
	p.cmdDedupeMu.Unlock()
	p.handleMessageActionCommand(ctx, p.cfg, payload)
	if !auditHasActionReason(p, ctx, "命令回执发送失败", "会话授权失败") {
		t.Fatalf("notify Success=false must be recorded in audit, got %+v", p.store.ReadAuditHistory(ctx))
	}
}
