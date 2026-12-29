package main

import (
	"reflect"
	"testing"
	"time"
)

func TestDefaultConfigMatchesUpstreamFormDefaults(t *testing.T) {
	cfg := DefaultConfig()
	checks := map[string]any{
		"enabled": true, "notify": true, "cron": "30 8 * * *",
		"onlyonce": false, "update_info_now": false, "force_refresh": false,
		"api_key": "", "instance_id": "", "history_days": 30,
		"retry_count": 1, "retry_interval": 2,
		"mp_push_enabled": true, "mp_push_interval": 1,
		"use_proxy": false, "timed_update_enabled": true,
		"timed_update_cron":        "0 3 * * *",
		"timed_update_retry_count": 1, "timed_update_retry_interval": 2,
		"webhook_enabled":             false,
		"webhook_system_notification": true,
		"webhook_reply_notification":  true,
		"webhook_private_message":     true,
		"webhook_public_url":          "", "webhook_mp_api_key": "",
		"webhook_test_now": false,
	}
	got := cfg.ToMap()
	if len(got) != len(checks) {
		t.Fatalf("ToMap 字段数量=%d，期望=%d", len(got), len(checks))
	}
	for k, want := range checks {
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("默认值 %s=%#v，期望 %#v", k, got[k], want)
		}
	}
}

func TestParseConfigMapClampsAndFallsBack(t *testing.T) {
	cfg, warnings := parseConfigMap(map[string]any{
		"enabled": "off", "notify": "yes", "cron": "not a cron",
		"onlyonce": "1", "update_info_now": "true", "force_refresh": 1,
		"api_key": "  key-123  ", "instance_id": "  ",
		"history_days": "0", "retry_count": 99, "retry_interval": "abc",
		"mp_push_enabled": "false", "mp_push_interval": 99,
		"use_proxy": "on", "timed_update_enabled": "off",
		"timed_update_cron":        "61 3 * * *",
		"timed_update_retry_count": -2, "timed_update_retry_interval": 100,
		"webhook_enabled": "TRUE", "webhook_system_notification": "0",
		"webhook_reply_notification": "nope", "webhook_private_message": "off",
		"webhook_public_url": "  https://mp.example.com  ", "webhook_mp_api_key": "  mpkey  ",
		"webhook_test_now": "yes",
	})
	if cfg.Enabled {
		t.Error("enabled 应解析为 false")
	}
	if !cfg.Notify {
		t.Error("notify 应解析为 true")
	}
	if cfg.Cron != defaultCron {
		t.Errorf("cron 应回退默认值，实际=%q", cfg.Cron)
	}
	if cfg.TimedUpdateCron != defaultTimedUpdateCron {
		t.Errorf("timed_update_cron 应回退默认值，实际=%q", cfg.TimedUpdateCron)
	}
	if len(warnings) != 2 {
		t.Fatalf("应产生两条 cron 告警，实际=%v", warnings)
	}
	if !cfg.OnlyOnce || !cfg.UpdateInfoNow {
		t.Error("字符串开关解析异常")
	}
	if cfg.ForceRefresh {
		t.Error("整数 1 按上游语义不应解析为 bool")
	}
	if cfg.APIKey != "key-123" {
		t.Errorf("api_key 应去除首尾空白: %q", cfg.APIKey)
	}
	if cfg.InstanceID != "" {
		t.Errorf("instance_id 空白应保留为空: %q", cfg.InstanceID)
	}
	if cfg.HistoryDays != 1 {
		t.Errorf("history_days 应截断到 1，实际=%d", cfg.HistoryDays)
	}
	if cfg.RetryCount != 10 {
		t.Errorf("retry_count 应截断到 10，实际=%d", cfg.RetryCount)
	}
	if cfg.RetryInterval != defaultRetryInterval {
		t.Errorf("retry_interval 非法应回退 2，实际=%d", cfg.RetryInterval)
	}
	if cfg.MPPushEnabled {
		t.Error("mp_push_enabled 应为 false")
	}
	if cfg.MPPushInterval != 7 {
		t.Errorf("mp_push_interval 应截断到 7，实际=%d", cfg.MPPushInterval)
	}
	if !cfg.UseProxy {
		t.Error("use_proxy 应为 true")
	}
	if cfg.TimedUpdateEnabled {
		t.Error("timed_update_enabled 应为 false")
	}
	if cfg.TimedUpdateRetryCount != 0 {
		t.Errorf("timed_update_retry_count 应截断到 0，实际=%d", cfg.TimedUpdateRetryCount)
	}
	if cfg.TimedUpdateRetryInterval != 24 {
		t.Errorf("timed_update_retry_interval 应截断到 24，实际=%d", cfg.TimedUpdateRetryInterval)
	}
	// webhook_reply_notification 的默认值为 true，"nope" 不是可识别布尔串，按上游语义回退默认值 true。
	if !cfg.WebhookEnabled || cfg.WebhookSystemNotify || !cfg.WebhookReplyNotify || cfg.WebhookPrivateMessage {
		t.Errorf("webhook 开关解析异常: %+v", cfg)
	}
	if cfg.WebhookPublicURL != "https://mp.example.com" || cfg.WebhookMPAPIKey != "mpkey" {
		t.Errorf("webhook 字符串字段应去除首尾空白: %q %q", cfg.WebhookPublicURL, cfg.WebhookMPAPIKey)
	}
	if !cfg.WebhookTestNow {
		t.Error("webhook_test_now 应为 true")
	}
}

func TestSafeCronAcceptsNamesAndKeepsOriginalValue(t *testing.T) {
	cfg, warns := parseConfigMap(map[string]any{
		"cron":              "0 3 * * MON-FRI",
		"timed_update_cron": "15 2 * jan,dec *",
	})
	if len(warns) != 0 {
		t.Fatalf("英文月/周缩写应按上游语义接受，warnings=%v", warns)
	}
	if cfg.Cron != "0 3 * * MON-FRI" {
		t.Errorf("cron 应保留用户原始写法: %q", cfg.Cron)
	}
	if got := hostCron(cfg.Cron); got != "0 3 * * 1-5" {
		t.Errorf("hostCron 规范化=%q，期望 0 3 * * 1-5", got)
	}
	if got := hostCron(cfg.TimedUpdateCron); got != "15 2 * 1,12 *" {
		t.Errorf("hostCron 规范化=%q，期望 15 2 * 1,12 *", got)
	}
}

func TestCronSpecNextAndDomDowSemantics(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	spec, err := parseCronExpr("30 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.next(base, time.UTC); !got.Equal(time.Date(2026, 12, 30, 8, 30, 0, 0, time.UTC)) {
		t.Fatalf("next=%v", got)
	}
	// 2026-12-29 是周二；每天 03:00 的下一次是 12-30 03:00。
	spec2, _ := parseCronExpr("0 3 * * *")
	if got := spec2.next(base, time.UTC); !got.Equal(time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("next=%v", got)
	}
	// 日与周同时非通配：按 Vixie Cron 逻辑或。
	spec3, err := parseCronExpr("0 12 15 * 1")
	if err != nil {
		t.Fatal(err)
	}
	if !spec3.matches(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)) { // 15 号周二
		t.Error("dom 命中应匹配")
	}
	if !spec3.matches(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)) { // 周一
		t.Error("dow 命中应匹配")
	}
	if spec3.matches(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)) {
		t.Error("非 15 号且非周一不应匹配")
	}
	if _, err := parseCronExpr("60 * * * *"); err == nil {
		t.Error("非法分钟应被拒绝")
	}
	if _, err := normalizeCronExpr("0 3 * *"); err == nil {
		t.Error("4 段 cron 应被拒绝")
	}
}
