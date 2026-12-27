package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- v1.0.15 新订阅字段承载/透传 ----------------

func TestRound6HostItemMapsV1015SubscriptionFields(t *testing.T) {
	season := 1
	total := 12
	start := 1
	lack := 0
	item := pluginsdk.SubscribeItem{
		ID: 71, Name: "多版本剧", Type: MediaTypeTV, State: "R", TMDBID: 710,
		Season: &season, TotalEpisode: &total, StartEpisode: &start, LackEpisode: &lack,
		UpgradeMinDelta:     25,
		SkipLibraryCheck:    true,
		IncludeVariants:     true,
		IncludeVariantTypes: []string{"Plus", "Special"},
		VersionMode:         "multi",
		Filter:              "filter-a",
		FilterGroups:        []string{"组1"},
		Sites:               []int64{2, 4},
		EpisodeOffset:       "1",
	}
	rec := subscribeRecordFromHostItem(item)
	if rec == nil {
		t.Fatal("subscribeRecordFromHostItem returned nil")
	}
	if rec.UpgradeMinDelta != 25 || !rec.SkipLibraryCheck || !rec.IncludeVariants || rec.VersionMode != "multi" {
		t.Fatalf("v1.0.15 fields not mapped: %#v", rec)
	}
	if len(rec.IncludeVariantTypes) != 2 || rec.IncludeVariantTypes[0] != "Plus" || rec.IncludeVariantTypes[1] != "Special" {
		t.Fatalf("include_variant_types not mapped: %v", rec.IncludeVariantTypes)
	}
	// 防御性拷贝：修改源 item 不得影响 rec。
	item.IncludeVariantTypes[0] = "Pure"
	if rec.IncludeVariantTypes[0] != "Plus" {
		t.Fatalf("include_variant_types must be copied, got %v", rec.IncludeVariantTypes)
	}

	snapCfg := extractSubscribeConfigForSnapshot(rec)
	if snapCfg["upgrade_min_delta"] != 25 || snapCfg["skip_library_check"] != true ||
		snapCfg["include_variants"] != true || snapCfg["version_mode"] != "multi" {
		t.Fatalf("snapshot config missing v1.0.15 fields: %#v", snapCfg)
	}
	vt, ok := snapCfg["include_variant_types"].([]string)
	if !ok || len(vt) != 2 || vt[0] != "Plus" {
		t.Fatalf("snapshot include_variant_types mismatch: %#v", snapCfg["include_variant_types"])
	}
}

func TestRound6EventPayloadTolerantV1015Fields(t *testing.T) {
	payload := map[string]any{
		"subscribe_id":           float64(72),
		"name":                   "事件剧",
		"type":                   MediaTypeTV,
		"season":                 float64(1),
		"upgrade_min_delta":      float64(30),
		"skip_library_check":     true,
		"include_variants":       true,
		"include_variant_types":  []any{"Plus"},
		"version_mode":           "multi",
		"best_version":           true,
		"total_episode":          float64(24),
		"episode_group":          "group-x",
		"filter":                 "f",
		"search_imdbid":          true,
		"hold_for_best_version":  true,
		"replace_old_on_upgrade": true,
	}
	rec := subscribeRecordFromEventPayload(payload, 72)
	if rec == nil {
		t.Fatal("subscribeRecordFromEventPayload returned nil")
	}
	if rec.UpgradeMinDelta != 30 || !rec.SkipLibraryCheck || !rec.IncludeVariants || rec.VersionMode != "multi" {
		t.Fatalf("event payload v1.0.15 fields not mapped: %#v", rec)
	}
	if len(rec.IncludeVariantTypes) != 1 || rec.IncludeVariantTypes[0] != "Plus" {
		t.Fatalf("event include_variant_types mismatch: %v", rec.IncludeVariantTypes)
	}
	if rec.EpisodeGroup == nil || *rec.EpisodeGroup != "group-x" {
		t.Fatalf("event episode_group mismatch: %#v", rec.EpisodeGroup)
	}
}

func TestRound6CreateFollowUpPatch(t *testing.T) {
	payload := map[string]any{
		"name":                  "重建剧",
		"type":                  MediaTypeTV,
		"tmdbid":                123,
		"season":                1,
		"upgrade_min_delta":     20,
		"include_variants":      true,
		"include_variant_types": []any{"Plus", "Special"},
		"version_mode":          "multi",
		"skip_library_check":    true,
		"best_version":          true,
		"save_path":             "/downloads/tv",
		"media_category":        "anime",
	}
	follow := createSubscribeFollowUpPatch(payload)
	if len(follow) != 5 {
		t.Fatalf("expected 5 follow-up fields (skip_library_check is handled on create), got %#v", follow)
	}
	if follow["upgrade_min_delta"] != 20 || follow["include_variants"] != true || follow["version_mode"] != "multi" || follow["media_category"] != "anime" {
		t.Fatalf("follow-up scalar fields mismatch: %#v", follow)
	}
	vt, ok := follow["include_variant_types"].([]string)
	if !ok || len(vt) != 2 || vt[0] != "Plus" || vt[1] != "Special" {
		t.Fatalf("follow-up include_variant_types mismatch: %#v", follow["include_variant_types"])
	}
	if _, exists := follow["skip_library_check"]; exists {
		t.Fatalf("skip_library_check is supported by AddSubscribeRequest and must not be duplicated: %#v", follow)
	}
	req, supported, unsupported := updateSubscribeRequestFromPatch(9001, follow)
	if supported != 5 || len(unsupported) != 0 || req.ID != 9001 {
		t.Fatalf("follow-up patch must be fully supported by UpdateSubscribe: supported=%d unsupported=%v", supported, unsupported)
	}
	if req.UpgradeMinDelta == nil || *req.UpgradeMinDelta != 20 || req.IncludeVariants == nil || !*req.IncludeVariants ||
		req.VersionMode == nil || *req.VersionMode != "multi" || len(req.IncludeVariantTypes) != 2 ||
		req.MediaCategory == nil || *req.MediaCategory != "anime" {
		t.Fatalf("follow-up update request mismatch: %#v", req)
	}
	if empty := createSubscribeFollowUpPatch(map[string]any{"name": "x", "type": MediaTypeTV}); len(empty) != 0 {
		t.Fatalf("payload without v1.0.15 fields must not produce follow-up patch: %#v", empty)
	}
}

func TestRound6HostCreateAppliesFollowUpUpdate(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	cfg := DefaultConfig()
	cfg.MPAPIURL = "http://127.0.0.1:1"
	mp := NewMPClient(hc, func() Config { return cfg })
	ctx := context.Background()

	newID, err := mp.CreateSubscribe(ctx, map[string]any{
		"name":                  "创建带新字段",
		"type":                  MediaTypeTV,
		"tmdbid":                880,
		"season":                1,
		"upgrade_min_delta":     35,
		"include_variants":      true,
		"include_variant_types": []any{"Plus"},
		"version_mode":          "multi",
		"media_category":        "anime",
	})
	if err != nil || newID != 9001 {
		t.Fatalf("CreateSubscribe failed: id=%d err=%v", newID, err)
	}
	if len(mock.createReqs) != 1 || mock.createReqs[0].Title != "创建带新字段" {
		t.Fatalf("host create request mismatch: %#v", mock.createReqs)
	}
	if len(mock.updateReqs) != 1 {
		t.Fatalf("expected one follow-up UpdateSubscribe after host create, got %d", len(mock.updateReqs))
	}
	up := mock.updateReqs[0]
	if up.ID != 9001 || up.UpgradeMinDelta == nil || *up.UpgradeMinDelta != 35 ||
		up.IncludeVariants == nil || !*up.IncludeVariants ||
		up.VersionMode == nil || *up.VersionMode != "multi" ||
		len(up.IncludeVariantTypes) != 1 || up.IncludeVariantTypes[0] != "Plus" ||
		up.MediaCategory == nil || *up.MediaCategory != "anime" {
		t.Fatalf("follow-up update request mismatch: %#v", up)
	}
}

// ---------------- 通知类型声明与 NoticeType 透传 ----------------

func TestRound6NoticeTypesDeclaredAndForwardedToHost(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest validation failed after notice_types: %v", err)
	}
	declared := map[string]bool{}
	for _, nt := range m.NoticeTypes {
		if !pluginsdk.IsValidPluginNoticeShortType(nt.Type) {
			t.Errorf("invalid notice type %q", nt.Type)
		}
		declared[strings.ToLower(nt.Type)] = true
	}
	for _, want := range []string{
		NoticePending, NoticePause, NoticeNoDownload, NoticeBestVersion, NoticeDownload,
		NoticeCleanup, NoticePostcheck, NoticeRecognition, NoticeMaintenance,
	} {
		if !declared[want] {
			t.Errorf("manifest notice_types missing %q (declared=%v)", want, declared)
		}
	}
	if len(m.NoticeTypes) != 9 {
		t.Errorf("expected 9 declared notice types, got %d", len(m.NoticeTypes))
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.sendStructuredNotify(ctx, notifyPayload{NoticeType: NoticePending, Title: "待定测试"})
	if len(mock.notifies) != 1 || mock.notifies[0].NoticeType != NoticePending {
		t.Fatalf("structured notify must carry NoticeType, got %#v", mock.notifies)
	}
	for _, nt := range []string{NoticePause, NoticeNoDownload, NoticeBestVersion, NoticeDownload, NoticeCleanup, NoticePostcheck, NoticeRecognition, NoticeMaintenance} {
		req := p.buildStructuredNotifyRequest(notifyPayload{NoticeType: nt, Title: "t"})
		if req.NoticeType != nt {
			t.Errorf("NoticeType %q not forwarded: %q", nt, req.NoticeType)
		}
	}
}

// ---------------- 洗版回滚：无基线/受限字段走宿主受控回滚 ----------------

func TestRound6RollbackBestVersionWithoutBaselineUsesHostMutation(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	// v1.0.15 受控 SubscribeItem 不再下发 episode_priority，订阅可能完全没有 SubscribeTask/基线；
	// 分集洗版无已知集号时绝不能把空集传给宿主（空集语义=清空整部优先级），跳过回滚避免误伤。
	sub := &SubscribeRecord{
		ID: 601, Name: "无基线洗版剧", Type: MediaTypeTV, TMDBID: 6010,
		Season: intPtr(1), BestVersion: true, TotalEpisode: 12, StartEpisode: 1,
	}
	mock.hostMutateOK = true
	p.rollbackBestVersionPriority(ctx, sub, "https://example.invalid/1.torrent")
	if len(mock.hostMutateCalls) != 0 {
		t.Fatalf("tv episode no-baseline rollback without episodes must skip host mutation, got %v", mock.hostMutateCalls)
	}
	// 传入本次受影响集号后，只回滚这些集。
	p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, "https://example.invalid/1.torrent", []int{2, 3})
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "601:rollback" {
		t.Fatalf("no-baseline rollback with episodes must call host mutation, got %v", mock.hostMutateCalls)
	}
	found := false
	for _, it := range p.store.ReadAuditHistory(ctx) {
		if it.Action == "洗版优先级回滚" && strings.Contains(it.Reason, "缺少优先级基线") {
			found = true
		}
	}
	if !found {
		t.Fatalf("host rollback should record audit, got %#v", p.store.ReadAuditHistory(ctx))
	}

	// 电影/整部洗版：受控回滚应清除整部优先级（episodes 传 nil）。
	movie := &SubscribeRecord{ID: 602, Name: "无基线洗版电影", Type: MediaTypeMovie, TMDBID: 6020, BestVersion: true}
	mock.hostMutateCalls = nil
	p.rollbackBestVersionPriority(ctx, movie, "")
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "602:rollback" {
		t.Fatalf("movie no-baseline rollback must call host mutation, got %v", mock.hostMutateCalls)
	}

	// 宿主不支持回滚能力时静默跳过，不 panic。
	mock.hostMutateOK = false
	mock.hostMutateCalls = nil
	p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, "", []int{1})
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "601:rollback" {
		t.Fatalf("unexpected rollback attempts: %v", mock.hostMutateCalls)
	}
}

func TestRound6RollbackBestVersionEmptyPatchUsesHostMutation(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	// 基线存在但 episode_priority 为空（宿主路径无法读到优先级），整部洗版 patch 为空时也必须尝试宿主回滚。
	sub := &SubscribeRecord{
		ID: 603, Name: "空补丁洗版剧", Type: MediaTypeTV, TMDBID: 6030,
		Season: intPtr(1), BestVersion: true, BestVersionFull: true, TotalEpisode: 12, StartEpisode: 1,
	}
	if err := p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["603"] = SubscribeTask{PriorityBaselines: map[string]PriorityBaseline{
			"enc-603": {ContributedPriority: 200, CurrentPriorityBaseline: 100},
		}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	mock.hostMutateOK = true
	p.rollbackBestVersionPriority(ctx, sub, "enc-603")
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "603:rollback" {
		t.Fatalf("empty patch rollback must call host mutation, got %v", mock.hostMutateCalls)
	}
}

// ---------------- Web 同一次命令双事件去重 ----------------

func TestRound6PluginActionAndWebMessageActionDeduplicated(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.cfg.PauseEnhancedEnabled = true
	ctx := context.Background()
	mock.subs[801] = &SubscribeRecord{ID: 801, Name: "Web切换剧", Type: MediaTypeTV, TMDBID: 8010, Season: intPtr(1), State: "R"}

	// 宿主 Web 消息入口：先 plugin.action，再 message.action（同一 channel + 同一命令文本）。
	_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventPluginAction, Payload: map[string]any{
		"plugin_id": pluginID, "command": "/subscribe_toggle", "action": "subscribe_toggle",
		"args": "801", "raw_text": "/subscribe_toggle 801", "channel": "web", "userid": "admin", "chat_id": "admin",
	}})
	_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventMessageAction, Payload: map[string]any{
		"channel": "web", "user": "admin", "title": "交互", "text": "/subscribe_toggle 801",
	}})
	if got := mock.subs[801].State; got != "S" {
		t.Fatalf("dual-delivered web command must toggle exactly once (R->S), got %q", got)
	}
	if len(mock.notifies) != 1 {
		t.Fatalf("dual-delivered web command must reply only once, got %d notifies: %#v", len(mock.notifies), mock.notifies)
	}

	// 仅旧 message.action（旧宿主/未声明命令）：同一文本连续两次仍应各自生效。
	mock.subs[802] = &SubscribeRecord{ID: 802, Name: "旧宿主剧", Type: MediaTypeTV, TMDBID: 8020, Season: intPtr(1), State: "R"}
	for i := 0; i < 2; i++ {
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventMessageAction, Payload: map[string]any{
			"channel": "telegram", "user": "alice", "text": "/subscribe_toggle 802",
		}})
	}
	if got := mock.subs[802].State; got != "R" {
		t.Fatalf("legacy message.action twice should toggle S then R, got %q", got)
	}
}

// ---------------- subscribe.completion_check 同步钩子 ----------------

func TestRound6CompletionCheckHookManifestAndDecisions(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	if !m.HasHook(pluginsdk.HookSubscribeCompletionCheck) {
		t.Fatalf("manifest must declare %q hook: %v", pluginsdk.HookSubscribeCompletionCheck, m.Hooks)
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	baseReq := pluginsdk.SubscribeCompletionCheckRequest{
		Subscribe: pluginsdk.SubscribeLifecycleEventData{
			SubscribeID: 901, Name: "守卫剧", Type: MediaTypeTV, TMDBID: 9010, MediaSource: "themoviedb", MediaID: "9010",
			Season: intPtr(1),
		},
		TotalEpisode:    12,
		StartEpisode:    1,
		AllCollected:    true,
		MissingEpisodes: nil,
		BestVersion:     false,
	}

	// 1) 守卫关闭：放行。
	p.cfg.CompletionGuardMode = "off"
	if resp, _ := p.OnSubscribeCompletionCheck(ctx, baseReq); resp.Cancel {
		t.Fatalf("guard off must allow completion, got %+v", resp)
	}
	p.cfg.CompletionGuardMode = "balanced"

	// 2) 插件处于待定保护：同步否决且不切状态（保持插件自有 pending 状态机）。
	if err := p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["901"] = SubscribeTask{PendingSources: map[string]PendingSourceEntry{
			PendingSourceGuard: {Since: float64(now.Unix()), Reason: "观察中"},
		}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	resp, _ := p.OnSubscribeCompletionCheck(ctx, baseReq)
	if !resp.Cancel || resp.Source != PendingSourceGuard || !strings.Contains(resp.Reason, "待定") {
		t.Fatalf("pending guard must veto completion, got %+v", resp)
	}
	if resp.NextState != "" {
		t.Fatalf("pending guard veto must not override state, got next_state=%q", resp.NextState)
	}

	// 3) 清除待定后存在下载在途（PendingDownloadEnabled）：否决。
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		delete(m, "901")
		return true
	})
	p.cfg.PendingDownloadEnabled = true
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m["901"]
		t.DownloadPending = map[string]DownloadPendingEntry{"h1": {Hash: "h1", StartedAt: float64(now.Unix())}}
		m["901"] = t
		return true
	})
	resp, _ = p.OnSubscribeCompletionCheck(ctx, baseReq)
	if !resp.Cancel || !strings.Contains(resp.Reason, "下载") {
		t.Fatalf("active download must veto completion, got %+v", resp)
	}
	p.cfg.PendingDownloadEnabled = false
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		delete(m, "901")
		return true
	})

	// 4) 严格模式 + TMDB 连载状态：否决；均衡模式：放行。
	withStatus := baseReq
	withStatus.MediaInfo = &pluginsdk.SubscribeCompletionMediaSummary{SeriesStatus: "Returning Series"}
	p.cfg.CompletionGuardMode = "balanced"
	if resp, _ := p.OnSubscribeCompletionCheck(ctx, withStatus); resp.Cancel {
		t.Fatalf("balanced mode should allow returning-series completion without extra signals, got %+v", resp)
	}
	p.cfg.CompletionGuardMode = "strict"
	resp, _ = p.OnSubscribeCompletionCheck(ctx, withStatus)
	if !resp.Cancel || !strings.Contains(resp.Reason, "Returning Series") {
		t.Fatalf("strict mode returning-series must veto completion, got %+v", resp)
	}

	// 5) 整部洗版订阅不参与 TV 完结守卫：放行。
	p.cfg.CompletionGuardMode = "balanced"
	fullBV := baseReq
	fullBV.BestVersion = true
	fullBV.Subscribe.BestVersion = true
	fullBV.Subscribe.BestVersionFull = true
	if resp, _ := p.OnSubscribeCompletionCheck(ctx, fullBV); resp.Cancel {
		t.Fatalf("full best-version subscription must be exempt from completion guard, got %+v", resp)
	}
}
