package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func legacyPluginConfig() map[string]any {
	return map[string]any{
		"enabled": true, "onlyonce": false, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}
}

func findInitLog(entries []capturedLog, reason string) *capturedLog {
	for i := range entries {
		entry := entries[i]
		if entry.Level == "INFO" && entry.Msg == "SubscribeReminder 初始化完成" && entry.Fields["init_reason"] == reason {
			return &entries[i]
		}
	}
	return nil
}

// TestInitMigratesLegacyPluginToSubscribeIdempotently covers the core #562/#535
// behavior: a legacy Plugin config is migrated to Subscribe exactly once with
// the internal marker persisted; a marked config is never migrated again and
// an explicit Plugin choice is respected with a WARN.
func TestInitMigratesLegacyPluginToSubscribeIdempotently(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 5 * time.Millisecond
	logs := capturePluginLogs(t)

	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: legacyPluginConfig(),
	}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("遗留 Plugin 配置应迁移并持久化一次，实际 %d 次", len(saved))
	}
	if saved[0]["msgtype"] != "Subscribe" || saved[0][msgTypeMigratedKey] != true {
		t.Fatalf("应写入 msgtype=Subscribe 与迁移标记: %#v", saved[0])
	}
	if got := p.currentConfig().MsgType; got != "Subscribe" {
		t.Fatalf("迁移后内存 msgtype 应为 Subscribe，实际 %#v", got)
	}
	state := p.stateMap()
	if state["msgtype"] != "Subscribe" || state["effective_msgtype"] != "订阅" || state["effective_msgtype_name"] != "Subscribe" {
		t.Fatalf("state 应反映迁移后的订阅类型: %#v", state)
	}
	if logs.has("WARN", "消息类型为「插件」") {
		t.Fatalf("迁移为订阅后不应再 WARN Plugin: %#v", logs.entries())
	}

	// 幂等：再次以持久化配置（含标记）Init，不再写配置、不再迁移。
	persisted := cloneRawConfig(saved[0])
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup,
		Config: persisted,
	}); err != nil {
		t.Fatalf("第二次 Init 返回错误: %v", err)
	}
	if got := len(f.savedConfigs()); got != 1 {
		t.Fatalf("已有迁移标记时不应再次写配置，实际 %d 次", got)
	}
	if got := p.currentConfig().MsgType; got != "Subscribe" {
		t.Fatalf("幂等 Init 后 msgtype 应保持 Subscribe，实际 %#v", got)
	}

	// 已有标记时用户显式选择 Plugin：尊重选择，不迁移、不写配置，并给出 WARN。
	explicit := legacyPluginConfig()
	explicit[msgTypeMigratedKey] = true
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: explicit,
	}); err != nil {
		t.Fatalf("显式 Plugin Init 返回错误: %v", err)
	}
	if got := len(f.savedConfigs()); got != 1 {
		t.Fatalf("显式 Plugin 且有标记时不应写配置，实际 %d 次", got)
	}
	if got := p.currentConfig().MsgType; got != "Plugin" {
		t.Fatalf("已有标记时应尊重显式 Plugin，实际 %#v", got)
	}
	if !logs.has("WARN", "消息类型为「插件」") {
		t.Fatalf("解析到 Plugin 时应给出 WARN: %#v", logs.entries())
	}

	// 运行一次提醒：MType 应原样透传「插件」并在发送前再次 WARN。
	if err := p.sendReminder(context.Background()); err != nil {
		t.Fatalf("sendReminder 返回错误: %v", err)
	}
	sent := f.sentMessages()
	if len(sent) != 1 || sent[0].MType != "插件" {
		t.Fatalf("显式 Plugin 应映射为「插件」发送: %#v", sent)
	}
}

// TestInitMigratesLegacyChinesePluginDisplayValue verifies the legacy display
// value "插件" is normalized to Plugin and migrated the same way.
func TestInitMigratesLegacyChinesePluginDisplayValue(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup,
		Config: map[string]any{"enabled": false, "msgtype": "插件"},
	}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 || saved[0]["msgtype"] != "Subscribe" || saved[0][msgTypeMigratedKey] != true {
		t.Fatalf("中文显示值「插件」也应迁移为 Subscribe 并写标记: %#v", saved)
	}
	if got := p.currentConfig().MsgType; got != "Subscribe" {
		t.Fatalf("迁移后 msgtype 应为 Subscribe，实际 %#v", got)
	}
}

// TestInitMigrationPersistFailureKeepsSubscribeAndRetries verifies a failed
// migration write is non-fatal: the current run still uses Subscribe, logs a
// WARN, and the next Init retries the legacy config.
func TestInitMigrationPersistFailureKeepsSubscribeAndRetries(t *testing.T) {
	f := newFakeHost()
	f.saveErr = errors.New("save failed")
	p := newTestPlugin(f, testNow())
	logs := capturePluginLogs(t)

	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: legacyPluginConfig(),
	}); err != nil {
		t.Fatalf("迁移持久化失败不应让 Init 失败: %v", err)
	}
	if f.saveAttemptCount() != 1 || len(f.savedConfigs()) != 0 {
		t.Fatalf("应尝试写回一次且失败: attempts=%d saved=%d", f.saveAttemptCount(), len(f.savedConfigs()))
	}
	if got := p.currentConfig().MsgType; got != "Subscribe" {
		t.Fatalf("迁移写回失败时本次运行仍应按 Subscribe 处理，实际 %#v", got)
	}
	if !logs.has("WARN", "迁移写回配置失败") {
		t.Fatalf("迁移写回失败应记录 WARN: %#v", logs.entries())
	}

	f.saveErr = nil
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: legacyPluginConfig(),
	}); err != nil {
		t.Fatalf("重试 Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 || saved[0]["msgtype"] != "Subscribe" || saved[0][msgTypeMigratedKey] != true {
		t.Fatalf("下次 Init 应重试迁移并成功写回: %#v", saved)
	}
}

// TestSaveConfigExplicitPluginIsMarkedAndRespected verifies a user explicitly
// selecting Plugin through /config persists the marker, so subsequent Init
// calls never migrate that explicit choice back to Subscribe.
func TestSaveConfigExplicitPluginIsMarkedAndRespected(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	logs := capturePluginLogs(t)
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{
		"enabled": true, "onlyonce": false, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}); err != nil {
		t.Fatalf("saveConfig 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 || saved[0]["msgtype"] != "Plugin" || saved[0][msgTypeMigratedKey] != true {
		t.Fatalf("显式保存 Plugin 应保留并写入迁移标记: %#v", saved)
	}
	if !logs.has("WARN", "消息类型为「插件」") {
		t.Fatalf("保存 Plugin 时应给出 WARN: %#v", logs.entries())
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: cloneRawConfig(saved[0]),
	}); err != nil {
		t.Fatalf("再次 Init 返回错误: %v", err)
	}
	if got := len(f.savedConfigs()); got != 1 {
		t.Fatalf("已有标记的显式 Plugin 再次 Init 不应写配置，实际 %d 次", got)
	}
	if got := p.currentConfig().MsgType; got != "Plugin" {
		t.Fatalf("显式 Plugin 应被尊重，实际 %#v", got)
	}
}

// TestInitReasonConfigConvergencePreservesPendingAndSkipsConfigSave covers #563:
// after the user_save Init migrates + resets + arms the one-time run, the host
// config_convergence Init must preserve it and must not write config again.
func TestInitReasonConfigConvergencePreservesPendingAndSkipsConfigSave(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 140 * time.Millisecond
	logs := capturePluginLogs(t)

	first := legacyPluginConfig()
	first["onlyonce"] = true
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: first,
	}); err != nil {
		t.Fatalf("user_save Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("user_save Init 应一次性完成迁移与 onlyonce 复位（1 次写入），实际 %d 次", len(saved))
	}
	if saved[0]["msgtype"] != "Subscribe" || saved[0]["onlyonce"] != false || saved[0][msgTypeMigratedKey] != true {
		t.Fatalf("首次 Init 回写内容不正确: %#v", saved[0])
	}
	time.Sleep(20 * time.Millisecond)

	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence,
		Config: cloneRawConfig(saved[0]),
	}); err != nil {
		t.Fatalf("config_convergence Init 返回错误: %v", err)
	}
	if got := len(f.savedConfigs()); got != 1 {
		t.Fatalf("config_convergence Init 不应再次写配置，实际 %d 次", got)
	}
	p.onceMu.Lock()
	kept := p.onceArmed != nil && p.onceArmed.converged && p.onceCancel != nil
	p.onceMu.Unlock()
	if !kept {
		t.Fatal("config_convergence Init 应保留并标记 armed pending")
	}
	entry := findInitLog(logs.entries(), pluginsdk.InitReasonConfigConvergence)
	if entry == nil || entry.Fields["only_once_kept"] != true {
		t.Fatalf("config_convergence Init 日志应包含 only_once_kept=true: %#v", logs.entries())
	}
	waitFor(t, func() bool { return len(f.sentMessages()) == 1 }, 2*time.Second)
	time.Sleep(120 * time.Millisecond)
	if f.listCallCount() != 1 || len(f.sentMessages()) != 1 {
		t.Fatalf("收敛后一次性任务应只执行一次: lists=%d sent=%d", f.listCallCount(), len(f.sentMessages()))
	}
	if got := logs.countContaining("立即运行一次"); got != 1 {
		t.Fatalf("收敛 Init 不应重复安排立即运行一次（实际 %d 次）: %#v", got, logs.entries())
	}
}

// TestInitReasonConfigConvergenceSkipsMigrationWrite verifies convergence never
// writes config even when the received config still looks like legacy Plugin.
func TestInitReasonConfigConvergenceSkipsMigrationWrite(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence,
		Config: legacyPluginConfig(),
	}); err != nil {
		t.Fatalf("config_convergence Init 返回错误: %v", err)
	}
	if f.saveAttemptCount() != 0 || len(f.savedConfigs()) != 0 {
		t.Fatalf("config_convergence Init 不应写配置: attempts=%d saved=%d", f.saveAttemptCount(), len(f.savedConfigs()))
	}
	if got := p.currentConfig().MsgType; got != "Subscribe" {
		t.Fatalf("收敛 Init 内存中应按迁移后的 Subscribe 生效，实际 %#v", got)
	}
}

// TestInitReasonUserSaveCancelsPending verifies an explicit non-convergence
// reason keeps the old semantics: onlyonce=false Init cancels a pending run
// even when the known config is otherwise identical.
func TestInitReasonUserSaveCancelsPending(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 160 * time.Millisecond
	cfg := map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Subscribe", msgTypeMigratedKey: true,
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: cfg,
	}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	cfg["onlyonce"] = false
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: cfg,
	}); err != nil {
		t.Fatalf("再次 Init 返回错误: %v", err)
	}
	time.Sleep(320 * time.Millisecond)
	if f.listCallCount() != 0 || len(f.sentMessages()) != 0 {
		t.Fatalf("显式 user_save Init 应取消 pending 一次性任务: lists=%d sent=%d", f.listCallCount(), len(f.sentMessages()))
	}
}

// TestSendReminderWarnsWhenPluginMessageTypeResolved verifies the WARN when the
// effective message type resolves to Plugin at send time.
func TestSendReminderWarnsWhenPluginMessageTypeResolved(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.cfg = DefaultConfig()
	p.cfg.MsgType = "Plugin"
	logs := capturePluginLogs(t)
	if err := p.sendReminder(context.Background()); err != nil {
		t.Fatalf("sendReminder 返回错误: %v", err)
	}
	sent := f.sentMessages()
	if len(sent) != 1 || sent[0].MType != "插件" {
		t.Fatalf("显式 Plugin 仍应透传「插件」: %#v", sent)
	}
	if !logs.has("WARN", "消息类型为「插件」") {
		t.Fatalf("解析到 Plugin 时应给出 WARN: %#v", logs.entries())
	}
}

// TestInitDoesNotWaitForRunReminderLock covers #569: Init never acquires runMu
// (held by runReminder for the whole push). A config_convergence Init must
// return promptly while a reminder run is in flight.
func TestInitDoesNotWaitForRunReminderLock(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	cfg := map[string]any{
		"enabled": true, "onlyonce": false, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Subscribe", msgTypeMigratedKey: true,
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup,
		Config: cfg,
	}); err != nil {
		t.Fatalf("基线 Init 返回错误: %v", err)
	}
	p.runMu.Lock() // 模拟在途提醒推送持有 runMu
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.initWithHost(context.Background(), f, pluginsdk.InitRequest{
			Reason: pluginsdk.InitReasonConfigConvergence,
			Config: cfg,
		})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		p.runMu.Unlock()
		t.Fatal("Init 不应等待提醒推送持有的 runMu")
	}
	p.runMu.Unlock()
}
