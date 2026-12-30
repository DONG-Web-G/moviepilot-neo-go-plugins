package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 第七轮：订阅助手自身前后端与宿主交互审计回归。
func TestAuditPartialConfigSavePreservesRecognition(t *testing.T) {
	base := DefaultConfig()
	base.RecognitionGuardMode = "strict"
	base.RecognitionGuardNotify = "detail"
	base.RecognitionGuardNotifyInterval = 7200
	base.RecognitionGuardTMDBRecheckMode = "all"
	base.RecognitionGuardCacheMaxsize = 5000
	base.RecognitionGuardCustomConfig = "actions:\n  user_block: block\n"

	// UISchema 分组表单只提交当前分组字段（例如仅 enabled），不能重置未提交的识别配置。
	cfg, _ := ParseConfig(base, map[string]any{"enabled": true})
	if !cfg.Enabled || cfg.RecognitionGuardMode != "strict" || cfg.RecognitionGuardNotify != "detail" ||
		cfg.RecognitionGuardNotifyInterval != 7200 || cfg.RecognitionGuardTMDBRecheckMode != "all" ||
		cfg.RecognitionGuardCacheMaxsize != 5000 || cfg.RecognitionGuardCustomConfig != base.RecognitionGuardCustomConfig {
		t.Fatalf("partial save reset recognition fields: %+v", cfg)
	}
	// 显式提交非法值仍回退默认并产生告警。
	cfg2, _ := ParseConfig(base, map[string]any{"recognition_guard_mode": "bogus"})
	if cfg2.RecognitionGuardMode != "off" || len(cfg2.RecognitionConfigWarnings) == 0 {
		t.Fatalf("invalid explicit mode should still fallback with warning: %+v", cfg2.RecognitionConfigWarnings)
	}
	if cfg2.RecognitionGuardNotify != "detail" {
		t.Fatalf("omitted notify field should keep base, got %q", cfg2.RecognitionGuardNotify)
	}
}

func TestAuditFrontendAndUISchemaCoverAllConfigFields(t *testing.T) {
	cfgSrc, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)type Config struct \{(.*?)\n\}`).FindStringSubmatch(string(cfgSrc))
	if len(block) != 2 {
		t.Fatal("cannot locate Config struct")
	}
	tagRe := regexp.MustCompile(`json:"([a-z0-9_]+)"`)
	tagMatches := tagRe.FindAllStringSubmatch(block[1], -1)
	if len(tagMatches) < 70 {
		t.Fatalf("unexpected config tag count: %d", len(tagMatches))
	}
	html, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlKeys := map[string]bool{}
	for _, m := range regexp.MustCompile(`k:'([a-z0-9_]+)'`).FindAllStringSubmatch(string(html), -1) {
		htmlKeys[m[1]] = true
	}
	uiSrc, err := os.ReadFile("ui.go")
	if err != nil {
		t.Fatal(err)
	}
	schemaKeys := map[string]bool{}
	for _, m := range regexp.MustCompile(`Key: "([a-z0-9_]+)"`).FindAllStringSubmatch(string(uiSrc), -1) {
		schemaKeys[m[1]] = true
	}
	for _, m := range tagMatches {
		key := m[1]
		if !htmlKeys[key] {
			t.Errorf("custom frontend is missing config control for %s", key)
		}
		if !schemaKeys[key] {
			t.Errorf("UISchema is missing config field for %s", key)
		}
	}
	for _, key := range []string{
		"onlyonce", "reset_task", "backfill_best_version_now",
		"new_sub_watch_interval", "pending_lock_episodes", "mark_user_note",
		"mp_api_url", "mp_api_token", "tmdb_api_domain", "tmdb_api_key",
	} {
		if !schemaKeys[key] || !htmlKeys[key] {
			t.Errorf("one-shot/adaptation field %s must exist in custom UI and UISchema", key)
		}
	}
	if !strings.Contains(string(html), "input.type = r.secret ? 'password' : 'text'") {
		t.Error("secret connection fields must render as password inputs")
	}
	// hybrid 下自定义 iframe 是唯一面板，必须暴露与 UISchema/HandleAction 对齐的运维入口和确认弹层。
	for _, marker := range []string{
		"id:'ops'", "/backfill", "/reset-pending", "/reset-tasks", "/clear",
		"confirm-overlay", "backfill_best_version_now=false",
	} {
		if !strings.Contains(string(html), marker) {
			t.Errorf("custom hybrid frontend missing ops linkage marker %q", marker)
		}
	}
	if strings.Contains(string(uiSrc), "v0.8.0") {
		t.Error("UISchema copyright/version notice still references stale v0.8.0")
	}
}

func TestAuditUsernameAutoPauseHonorsPauseSwitch(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID: 501, Name: "用户订阅", Type: MediaTypeTV, TMDBID: 5010, Season: intPtr(1),
		TotalEpisode: 12, State: "R", Username: "alice",
	}
	mock.subs[501] = sub
	cfg := p.cfg
	cfg.AutoPauseUsers = "alice"
	cfg.PauseEnhancedEnabled = false
	res := p.handleSubscribeAdded(ctx, cfg, sub, nil, []TMDBEpisode{})
	if res.State == "S" {
		t.Fatalf("auto pause by username must be disabled when pause_enhanced_enabled=false: %+v", res)
	}
	if task, ok := p.store.GetSubscribeTask(ctx, 501); ok && task.PauseReason != "" {
		t.Fatalf("no pause record should be written while auto pause disabled: %+v", task)
	}
	if mock.subs[501].State != "R" {
		t.Fatalf("subscription state changed while auto pause disabled: %s", mock.subs[501].State)
	}

	cfg.PauseEnhancedEnabled = true
	res = p.handleSubscribeAdded(ctx, cfg, sub, nil, []TMDBEpisode{})
	if !res.Stopped || res.Reason != PauseReasonAutoUser {
		t.Fatalf("auto pause by username should trigger when enabled: %+v", res)
	}
	if mock.subs[501].State != "S" {
		t.Fatalf("expected subscription paused, got %s", mock.subs[501].State)
	}
}

func TestAuditWatcherSyncIncludesDownloadMonitorOnly(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SkipDeletion = false
	cfg.RecognitionGuardMode = "off"
	cfg.PendingDownloadEnabled = false
	cfg.DownloadMonitorEnabled = false
	if shouldSyncRecentDownloads(cfg) {
		t.Fatal("sync must be off when all consumers are off")
	}
	cfg.DownloadMonitorEnabled = true
	if !shouldSyncRecentDownloads(cfg) {
		t.Fatal("download monitor alone must still drive watcher download sync")
	}
}

func TestAuditUnknownActionReturnsFailure(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: "POST", Action: "/definitely-unknown"})
	if resp == nil || resp.StatusCode != 200 || !strings.Contains(string(resp.Body), `"success":false`) {
		t.Fatalf("unknown action must return explicit failure, got %#v body=%s", resp, string(resp.Body))
	}
}

func TestAuditNoDownloadCompleteKeepsSubscribeWhenArchiveFails(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.Notify = false
	cfg.PendingEnhancedEnabled = false
	cfg.VerifyEnabled = false
	cfg.TVNoDownloadDays = 1
	cfg.NoDownloadActions = []string{"complete_tv"}
	p.cfg = cfg
	sub := &SubscribeRecord{
		ID: 601, Name: "无下载剧", Type: MediaTypeTV, TMDBID: 6010, Season: intPtr(1),
		TotalEpisode: 12, State: "R", Date: "2020-01-01 00:00:00",
	}
	mock.subs[601] = sub
	mock.mediaInfos[601] = &MediaInfo{Type: MediaTypeTV, FirstAirDate: "2020-01-01", TMDBFound: true, TMDBID: 6010}
	mock.archiveErr = context.DeadlineExceeded

	if _, err := p.runCommonCheck(ctx); err != nil {
		t.Fatalf("runCommonCheck failed: %v", err)
	}
	if mock.subs[601] == nil {
		t.Fatal("archive failure must abort complete action and keep subscription")
	}
	if len(mock.subHistory) != 0 {
		t.Fatalf("no history should be written on failed archive: %+v", mock.subHistory)
	}

	mock.archiveErr = nil
	if _, err := p.runCommonCheck(ctx); err != nil {
		t.Fatalf("runCommonCheck retry failed: %v", err)
	}
	if mock.subs[601] != nil {
		t.Fatal("complete action should delete subscription after archive succeeds")
	}
	if len(mock.subHistory) != 1 {
		t.Fatalf("archive should record subscription before delete, got %d", len(mock.subHistory))
	}
}

func TestAuditConfigClearableConnectionAndPaths(t *testing.T) {
	base := DefaultConfig()
	base.MPAPIURL = "http://192.168.1.2:3000/"
	base.MPAPIToken = "tok"
	base.TMDBAPIDomain = "api.example.com"
	base.TMDBAPIKey = "key"
	base.BestVersionMovieSavePath = "/downloads/movies"
	base.BestVersionTVSavePath = "/downloads/tv"

	cfg, _ := ParseConfig(base, map[string]any{
		"mp_api_url":                   "",
		"mp_api_token":                 nil,
		"tmdb_api_domain":              "",
		"tmdb_api_key":                 nil,
		"best_version_movie_save_path": nil,
		"best_version_tv_save_path":    "  ",
	})
	if cfg.MPAPIURL != defaultMPAPIURL {
		t.Fatalf("empty mp_api_url should fall back to default, got %q", cfg.MPAPIURL)
	}
	if cfg.MPAPIToken != "" || cfg.TMDBAPIDomain != "" || cfg.TMDBAPIKey != "" {
		t.Fatalf("cleared connection secrets should be empty: %+v", cfg)
	}
	if cfg.BestVersionMovieSavePath != "" || cfg.BestVersionTVSavePath != "" {
		t.Fatalf("cleared best-version save paths should be empty: %q / %q", cfg.BestVersionMovieSavePath, cfg.BestVersionTVSavePath)
	}
	if cleanStrValue("<nil>") != "" || cleanStrValue("  abc  ") != "abc" {
		t.Fatal("cleanStrValue normalization failed")
	}
}

func TestAuditProxyExposesActionRoutesAndKeepsConfigContract(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.RecognitionGuardMode = "strict"
	p.cfg.RecognitionGuardNotify = "detail"
	mock.subs[801] = &SubscribeRecord{ID: 801, Name: "代理测试剧", Type: MediaTypeTV, TMDBID: 8010, Season: intPtr(1), TotalEpisode: 12, State: "R"}

	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		p.ServeProxyHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s returned non-JSON: status=%d body=%s", method, path, rec.Code, rec.Body.String())
		}
		return rec.Code, out
	}

	// GET 不允许触发写操作
	if code, _ := do(http.MethodGet, "/run", ""); code != http.StatusNotFound {
		t.Fatalf("GET /run must be rejected with 404, got %d", code)
	}

	// 配置保存走同一 HandleAction 分发：回包保持完整 76 字段且未提交的识别配置不被重置
	code, resp := do(http.MethodPost, "/config", `{"enabled":true,"notify":false}`)
	if code != http.StatusOK || resp["success"] != true {
		t.Fatalf("POST /config failed: code=%d resp=%v", code, resp)
	}
	data, _ := resp["data"].(map[string]any)
	if len(data) < 76 {
		t.Fatalf("config response should expose full contract, got %d keys", len(data))
	}
	if data["recognition_guard_mode"] != "strict" || data["recognition_guard_notify"] != "detail" {
		t.Fatalf("partial config save reset recognition fields: %v", data)
	}
	if p.currentConfig().Notify {
		t.Fatal("notify=false was not applied")
	}

	// 运维动作在代理路由上与宿主动作对齐
	for _, path := range []string{"/backfill", "/reset-pending", "/reset-tasks", "/clear", "/meta-check", "/download-check", "/common-check", "/best-version-check", "/verify-check"} {
		code, resp := do(http.MethodPost, path, "")
		if code != http.StatusOK || resp["success"] != true {
			t.Fatalf("POST %s failed: code=%d resp=%v", path, code, resp)
		}
	}

	// 状态接口向自定义前端提供清单与运行摘要
	code, resp = do(http.MethodGet, "/state", "")
	if code != http.StatusOK || resp["success"] != true {
		t.Fatalf("GET /state failed: code=%d resp=%v", code, resp)
	}
	st, _ := resp["data"].(map[string]any)
	for _, key := range []string{"config", "last_run", "last_summary", "pending_subscriptions", "paused_subscriptions", "history"} {
		if _, ok := st[key]; !ok {
			t.Fatalf("state payload missing %q: %v", key, st)
		}
	}
}

func TestAuditPanelStateIncludesAcceptanceLists(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["901"] = SubscribeTask{
			State: "P",
			PendingSources: map[string]PendingSourceEntry{
				PendingSourceJudge: {Reason: "测试待定", Since: float64(now.Add(-time.Hour).Unix())},
			},
			LockedTotal: 99, TMDBEpisodes: 12, Name: "待定剧", Season: 1,
			Reason: "测试待定", Since: float64(now.Add(-time.Hour).Unix()),
		}
		m["902"] = SubscribeTask{
			PauseReason: PauseReasonAiringGap, PauseDetail: "下集未播", PauseSince: float64(now.Add(-2 * time.Hour).Unix()),
			Name: "暂停剧", Season: 2,
		}
		return true
	})
	p.setLastRun("元数据巡检 2 项")
	p.recordAudit(ctx, "测试域", "测试订阅", "测试动作", "测试说明")

	st := p.panelStateJSON(ctx)
	if st["last_run"] == "" || st["last_summary"] != "元数据巡检 2 项" {
		t.Fatalf("last run summary missing: %v / %v", st["last_run"], st["last_summary"])
	}
	pending, _ := st["pending_subscriptions"].([]map[string]any)
	pauses, _ := st["paused_subscriptions"].([]map[string]any)
	history, _ := st["history"].([]map[string]any)
	if len(pending) != 1 || pending[0]["sub_id"] != "901" || !strings.Contains(pending[0]["sources"].(string), "剧集待定") {
		t.Fatalf("pending list mismatch: %+v", pending)
	}
	if len(pauses) != 1 || pauses[0]["sub_id"] != "902" {
		t.Fatalf("pause list mismatch: %+v", pauses)
	}
	if len(history) == 0 {
		t.Fatal("history list should include recorded audit entry")
	}
}

func TestAuditMPClientSendNotifyDetectsHTTP200SuccessFalse(t *testing.T) {
	hc, host := newSAEHostClient(t)
	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	host.mu.Lock()
	host.notifyResp = pluginsdk.NotifySendResponse{Success: false, Message: "通知网关未配置"}
	host.mu.Unlock()

	err := mp.SendNotify(context.Background(), pluginsdk.NotifyMessageRequest{MType: "插件", Title: "测试", Channel: "telegram"})
	if err == nil || !strings.Contains(err.Error(), "通知网关未配置") {
		t.Fatalf("HTTP 200 + Success=false must surface business error, got %v", err)
	}

	host.mu.Lock()
	host.notifyResp = pluginsdk.NotifySendResponse{Success: true}
	host.mu.Unlock()
	if err := mp.SendNotify(context.Background(), pluginsdk.NotifyMessageRequest{MType: "插件", Title: "测试"}); err != nil {
		t.Fatalf("Success=true notify should pass: %v", err)
	}
}

func TestAuditDownloadResumeHonorsPauseSwitch(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 951, Name: "暂停剧", Type: MediaTypeTV, TMDBID: 9510, Season: intPtr(1), State: "S"}
	mock.subs[951] = sub
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["951"] = SubscribeTask{PauseReason: PauseReasonAutoUser, PauseDetail: "用户手动暂停"}
		return true
	})
	cfg := p.cfg
	cfg.PauseEnhancedEnabled = false
	res := p.handleDownloadAddedResume(ctx, cfg, sub)
	if res.Changed || mock.subs[951].State != "S" {
		t.Fatalf("download resume must be disabled when pause feature is off: res=%+v state=%s", res, mock.subs[951].State)
	}
	cfg.PauseEnhancedEnabled = true
	res = p.handleDownloadAddedResume(ctx, cfg, sub)
	if !res.Changed || mock.subs[951].State != "R" {
		t.Fatalf("download resume should work when pause feature is on: res=%+v state=%s", res, mock.subs[951].State)
	}
}

func TestAuditMessageActionToggleCaseInsensitive(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.PauseEnhancedEnabled = true
	mock.subs[701] = &SubscribeRecord{ID: 701, Name: "远程切换剧", Type: MediaTypeTV, TMDBID: 7010, Season: intPtr(1), State: "R"}
	p.handleMessageActionCommand(ctx, p.cfg, map[string]any{
		"text": "/Subscribe_Toggle 701", "user": "alice", "channel": "telegram",
	})
	if mock.subs[701].State != "S" {
		t.Fatalf("uppercase /Subscribe_Toggle command should toggle sub 701 to S, got %s", mock.subs[701].State)
	}
	if len(mock.notifies) == 0 || !strings.Contains(mock.notifies[0].Title, "已禁用") {
		t.Fatalf("toggle command should reply via notify, got %+v", mock.notifies)
	}
}
