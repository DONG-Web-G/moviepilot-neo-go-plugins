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
	// APScheduler 3.x: mon-fri = 0-4（周一至周五），映射到宿主 1=周一…6=周六、0=周日。
	if got := hostCron(cfg.Cron); got != "0 3 * * 1,2,3,4,5" {
		t.Errorf("hostCron 宿主超集表达式=%q，期望 0 3 * * 1,2,3,4,5", got)
	}
	if got := hostCron(cfg.TimedUpdateCron); got != "15 2 * 1,12 *" {
		t.Errorf("hostCron 宿主超集表达式=%q，期望 15 2 * 1,12 *", got)
	}
}

// TestSafeCronUsesAPSchedulerSemantics 覆盖 from_crontab 的数值星期、last、名称/步长校验与回退。
// 注意 APScheduler 3.x 的历史语义：数字星期 0=周一、1=周二 … 6=周日，7 非法。
func TestSafeCronUsesAPSchedulerSemantics(t *testing.T) {
	cases := []struct {
		expr      string
		wantValid bool
	}{
		{"0 8 * * 1", true},
		{"0 8 * * 1-5", true},
		{"0 8 * * 0", true},
		{"0 8 * * 7", false},
		{"0 8 1 * 0", true},
		{"0 8 last * *", true},
		{"0 8 * * sat-sun", true},
		{"0 8 * * */7", false},
		{"*/60 * * * *", false},
		{"0 8 * * mon-5", false},
		{"0 8 * * 1/2", true},
		{"0 3 * * MON-FRI", true},
		{"15 2 * jan,dec *", true},
		{"", false},
		{"0 3 * *", false},
	}
	for _, tc := range cases {
		got, warn := safeCron(tc.expr, defaultCron)
		if tc.wantValid {
			if warn != "" || got != tc.expr {
				t.Errorf("safeCron(%q) 应保留原值且无告警，实际=%q warn=%q", tc.expr, got, warn)
			}
			continue
		}
		if warn == "" || got != defaultCron {
			t.Errorf("safeCron(%q) 应回退默认 %q 并告警，实际=%q warn=%q", tc.expr, defaultCron, got, warn)
		}
	}
}

// TestCronSpecNextAndDomDowSemantics 验证 APScheduler 语义：
// 数字星期 0=周一、1=周二…6=周日；DOM 与 DOW 同时受限时为 AND；last 仅在月末；步长/范围按 APS 校验。
func TestCronSpecNextAndDomDowSemantics(t *testing.T) {
	utc := time.UTC
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, utc) // 2026-12-29 是周二
	parse := func(expr string) *apsCronSpec {
		t.Helper()
		spec, err := parseAPSCron(expr)
		if err != nil {
			t.Fatalf("parse %q: %v", expr, err)
		}
		return spec
	}
	nextCases := []struct {
		expr string
		want time.Time
	}{
		{"0 8 * * 1", time.Date(2027, 1, 5, 8, 0, 0, 0, utc)},       // APS 1=周二 → 下周二
		{"0 8 * * 1-5", time.Date(2026, 12, 30, 8, 0, 0, 0, utc)},   // 周二至周六 → 周三
		{"0 8 * * 0", time.Date(2027, 1, 4, 8, 0, 0, 0, utc)},       // APS 0=周一
		{"0 8 1 * 0", time.Date(2027, 2, 1, 8, 0, 0, 0, utc)},       // 1 日且周一
		{"0 8 1 * 1", time.Date(2027, 6, 1, 8, 0, 0, 0, utc)},       // 1 日且周二（APS 1=周二）
		{"0 8 last * *", time.Date(2026, 12, 31, 8, 0, 0, 0, utc)},  // 月末
		{"0 8 * * sat-sun", time.Date(2027, 1, 2, 8, 0, 0, 0, utc)}, // 周六
		{"0 8 * * 1/2", time.Date(2026, 12, 31, 8, 0, 0, 0, utc)},   // 周二起每 2 天：周二/四/六
		{"30 8 * * *", time.Date(2026, 12, 30, 8, 30, 0, 0, utc)},
	}
	for _, tc := range nextCases {
		if got := parse(tc.expr).next(base, utc); !got.Equal(tc.want) {
			t.Errorf("next(%q, %v)=%v，期望 %v", tc.expr, base, got, tc.want)
		}
	}

	// LAST 与 1 日 + 周几（AND）的精确命中。
	matches := []struct {
		expr string
		at   time.Time
		want bool
	}{
		{"0 8 1 * 0", time.Date(2026, 12, 1, 8, 0, 0, 0, utc), false}, // 1 日但是周二
		{"0 8 1 * 0", time.Date(2027, 2, 1, 8, 0, 0, 0, utc), true},   // 1 日且周一
		{"0 8 1 * 1", time.Date(2026, 12, 1, 8, 0, 0, 0, utc), true},  // 1 日且周二
		{"0 8 1 * 1", time.Date(2027, 2, 1, 8, 0, 0, 0, utc), false},  // 1 日但周一
		{"0 8 last * *", time.Date(2026, 12, 30, 8, 0, 0, 0, utc), false},
		{"0 8 last * *", time.Date(2026, 12, 31, 8, 0, 0, 0, utc), true},
		{"0 8 last * *", time.Date(2027, 1, 31, 8, 0, 0, 0, utc), true},
		{"0 8 last * *", time.Date(2028, 2, 28, 8, 0, 0, 0, utc), false},
		{"0 8 last * *", time.Date(2028, 2, 29, 8, 0, 0, 0, utc), true},  // 闰年 2 月末
		{"0 8 * * 1/2", time.Date(2026, 12, 29, 8, 0, 0, 0, utc), true},  // 周二
		{"0 8 * * 1/2", time.Date(2026, 12, 30, 8, 0, 0, 0, utc), false}, // 周三
		{"0 8 * * 1/2", time.Date(2026, 12, 31, 8, 0, 0, 0, utc), true},  // 周四
		{"0 8 * * sat-sun", time.Date(2027, 1, 2, 8, 0, 0, 0, utc), true},
		{"0 8 * * sat-sun", time.Date(2027, 1, 3, 8, 0, 0, 0, utc), true},
		{"0 8 * * sat-sun", time.Date(2027, 1, 4, 8, 0, 0, 0, utc), false}, // 周一
		// 旧 Vixie OR 预期：2026-12-15 是周二（15 日）且 1=周二 → APS AND 命中；
		// 2026-12-22 是周二但非 15 日 → 不命中。
		{"0 12 15 * 1", time.Date(2026, 12, 15, 12, 0, 0, 0, utc), true},
		{"0 12 15 * 1", time.Date(2026, 12, 22, 12, 0, 0, 0, utc), false},
		// 1=周二，所以 2026-12-15（周二，15 日）对 DOW=0（周一）的表达式不命中。
		{"0 12 15 * 0", time.Date(2026, 12, 15, 12, 0, 0, 0, utc), false},
		{"0 12 15 * 0", time.Date(2027, 2, 15, 12, 0, 0, 0, utc), true},  // 周一且 15 日
		{"0 12 15 * 0", time.Date(2027, 1, 18, 12, 0, 0, 0, utc), false}, // 周一但非 15 日
	}
	for _, tc := range matches {
		if got := parse(tc.expr).matches(tc.at); got != tc.want {
			t.Errorf("matches(%q, %v)=%v，期望 %v", tc.expr, tc.at, got, tc.want)
		}
	}

	// from_crontab 按空白切 5 段，因此带空格的 "1st mon"、7 等写法会被拒绝。
	for _, bad := range []string{
		"0 8 * * 7", "0 8 * * */7", "*/60 * * * *", "0 8 * * mon-5",
		"0 8 * * sat-sun/2", "0 8 * jan/2 *", "0 8 * * 1st mon", "60 * * * *", "0 3 * *",
	} {
		if _, err := parseAPSCron(bad); err == nil {
			t.Errorf("%q 应被 APScheduler 校验拒绝", bad)
		}
	}
}
