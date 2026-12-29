package main

import (
	"fmt"
	"strings"
)

const (
	defaultCron             = "30 8 * * *"
	defaultTimedUpdateCron  = "0 3 * * *"
	defaultHistoryDays      = 30
	defaultRetryCount       = 1
	defaultRetryInterval    = 2
	defaultMPPushInterval   = 1
	defaultTimedRetryCount  = 1
	defaultTimedRetryPeriod = 2

	minHistoryDays      = 1
	maxHistoryDays      = 3650
	minRetryCount       = 0
	maxRetryCount       = 10
	minRetryInterval    = 1
	maxRetryInterval    = 24
	minMPPushInterval   = 1
	maxMPPushInterval   = 7
	minTimedRetryPeriod = 1
	maxTimedRetryPeriod = 24

	webhookPublicURLMinKeyLen = 16
	webhookPublicURLMaxKeyLen = 512
)

// Config 是插件全部配置项，字段名、默认值与上游 get_form()/init_plugin() 保持一致。
type Config struct {
	Enabled                  bool   `json:"enabled"`
	Notify                   bool   `json:"notify"`
	Cron                     string `json:"cron"`
	OnlyOnce                 bool   `json:"onlyonce"`
	UpdateInfoNow            bool   `json:"update_info_now"`
	ForceRefresh             bool   `json:"force_refresh"`
	HistoryDays              int    `json:"history_days"`
	RetryCount               int    `json:"retry_count"`
	RetryInterval            int    `json:"retry_interval"`
	MPPushEnabled            bool   `json:"mp_push_enabled"`
	MPPushInterval           int    `json:"mp_push_interval"`
	APIKey                   string `json:"api_key"`
	InstanceID               string `json:"instance_id"`
	UseProxy                 bool   `json:"use_proxy"`
	TimedUpdateEnabled       bool   `json:"timed_update_enabled"`
	TimedUpdateCron          string `json:"timed_update_cron"`
	TimedUpdateRetryCount    int    `json:"timed_update_retry_count"`
	TimedUpdateRetryInterval int    `json:"timed_update_retry_interval"`
	WebhookEnabled           bool   `json:"webhook_enabled"`
	WebhookSystemNotify      bool   `json:"webhook_system_notification"`
	WebhookReplyNotify       bool   `json:"webhook_reply_notification"`
	WebhookPrivateMessage    bool   `json:"webhook_private_message"`
	WebhookPublicURL         string `json:"webhook_public_url"`
	WebhookMPAPIKey          string `json:"webhook_mp_api_key"`
	WebhookTestNow           bool   `json:"webhook_test_now"`
}

// DefaultConfig 返回上游 get_form() 中的默认配置模型。
func DefaultConfig() Config {
	return Config{
		Enabled:                  true,
		Notify:                   true,
		Cron:                     defaultCron,
		OnlyOnce:                 false,
		UpdateInfoNow:            false,
		ForceRefresh:             false,
		HistoryDays:              defaultHistoryDays,
		RetryCount:               defaultRetryCount,
		RetryInterval:            defaultRetryInterval,
		MPPushEnabled:            true,
		MPPushInterval:           defaultMPPushInterval,
		APIKey:                   "",
		InstanceID:               "",
		UseProxy:                 false,
		TimedUpdateEnabled:       true,
		TimedUpdateCron:          defaultTimedUpdateCron,
		TimedUpdateRetryCount:    defaultTimedRetryCount,
		TimedUpdateRetryInterval: defaultTimedRetryPeriod,
		WebhookEnabled:           false,
		WebhookSystemNotify:      true,
		WebhookReplyNotify:       true,
		WebhookPrivateMessage:    true,
		WebhookPublicURL:         "",
		WebhookMPAPIKey:          "",
		WebhookTestNow:           false,
	}
}

// ToMap 对应上游 get_config_dict()（一次性开关在保存/调度后会被复位）。
func (c Config) ToMap() map[string]any {
	return map[string]any{
		"enabled":                     c.Enabled,
		"notify":                      c.Notify,
		"cron":                        c.Cron,
		"onlyonce":                    c.OnlyOnce,
		"update_info_now":             false,
		"force_refresh":               false,
		"history_days":                c.HistoryDays,
		"retry_count":                 c.RetryCount,
		"retry_interval":              c.RetryInterval,
		"mp_push_enabled":             c.MPPushEnabled,
		"mp_push_interval":            c.MPPushInterval,
		"api_key":                     c.APIKey,
		"instance_id":                 c.InstanceID,
		"use_proxy":                   c.UseProxy,
		"timed_update_enabled":        c.TimedUpdateEnabled,
		"timed_update_cron":           c.TimedUpdateCron,
		"timed_update_retry_count":    c.TimedUpdateRetryCount,
		"timed_update_retry_interval": c.TimedUpdateRetryInterval,
		"webhook_enabled":             c.WebhookEnabled,
		"webhook_system_notification": c.WebhookSystemNotify,
		"webhook_reply_notification":  c.WebhookReplyNotify,
		"webhook_private_message":     c.WebhookPrivateMessage,
		"webhook_public_url":          c.WebhookPublicURL,
		"webhook_mp_api_key":          c.WebhookMPAPIKey,
		"webhook_test_now":            false,
	}
}

// parseConfigMap 复刻上游 init_plugin() 的配置读取与安全归一化，返回警告信息（cron 无效时）。
func parseConfigMap(raw map[string]any) (Config, []string) {
	cfg := DefaultConfig()
	if raw == nil {
		return cfg, nil
	}
	var warnings []string
	cfg.Enabled = safeConfigBool(raw["enabled"], cfg.Enabled)
	cfg.Notify = safeConfigBool(raw["notify"], cfg.Notify)
	cronValue, warn := safeCron(raw["cron"], defaultCron)
	cfg.Cron = cronValue
	if warn != "" {
		warnings = append(warnings, warn)
	}
	cfg.OnlyOnce = safeConfigBool(raw["onlyonce"], cfg.OnlyOnce)
	cfg.UpdateInfoNow = safeConfigBool(raw["update_info_now"], cfg.UpdateInfoNow)
	cfg.ForceRefresh = safeConfigBool(raw["force_refresh"], cfg.ForceRefresh)
	cfg.APIKey = strings.TrimSpace(pyStrOrEmpty(raw["api_key"]))
	instanceValue := ""
	if v, ok := raw["instance_id"]; ok && v != nil {
		instanceValue = strings.TrimSpace(pyStr(v))
	}
	cfg.InstanceID = instanceValue
	cfg.HistoryDays = safeConfigInt(raw["history_days"], cfg.HistoryDays, minHistoryDays, maxHistoryDays)
	cfg.RetryCount = safeConfigInt(raw["retry_count"], cfg.RetryCount, minRetryCount, maxRetryCount)
	cfg.RetryInterval = safeConfigInt(raw["retry_interval"], cfg.RetryInterval, minRetryInterval, maxRetryInterval)
	cfg.MPPushEnabled = safeConfigBool(raw["mp_push_enabled"], cfg.MPPushEnabled)
	cfg.MPPushInterval = safeConfigInt(raw["mp_push_interval"], cfg.MPPushInterval, minMPPushInterval, maxMPPushInterval)
	cfg.UseProxy = safeConfigBool(raw["use_proxy"], cfg.UseProxy)
	cfg.TimedUpdateEnabled = safeConfigBool(raw["timed_update_enabled"], cfg.TimedUpdateEnabled)
	timedCronValue, warn2 := safeCron(raw["timed_update_cron"], defaultTimedUpdateCron)
	cfg.TimedUpdateCron = timedCronValue
	if warn2 != "" {
		warnings = append(warnings, warn2)
	}
	cfg.TimedUpdateRetryCount = safeConfigInt(raw["timed_update_retry_count"], cfg.TimedUpdateRetryCount, minRetryCount, maxRetryCount)
	cfg.TimedUpdateRetryInterval = safeConfigInt(raw["timed_update_retry_interval"], cfg.TimedUpdateRetryInterval, minTimedRetryPeriod, maxTimedRetryPeriod)
	cfg.WebhookEnabled = safeConfigBool(raw["webhook_enabled"], cfg.WebhookEnabled)
	cfg.WebhookSystemNotify = safeConfigBool(raw["webhook_system_notification"], cfg.WebhookSystemNotify)
	cfg.WebhookReplyNotify = safeConfigBool(raw["webhook_reply_notification"], cfg.WebhookReplyNotify)
	cfg.WebhookPrivateMessage = safeConfigBool(raw["webhook_private_message"], cfg.WebhookPrivateMessage)
	cfg.WebhookPublicURL = strings.TrimSpace(pyStrOrEmpty(raw["webhook_public_url"]))
	cfg.WebhookMPAPIKey = strings.TrimSpace(pyStrOrEmpty(raw["webhook_mp_api_key"]))
	cfg.WebhookTestNow = safeConfigBool(raw["webhook_test_now"], cfg.WebhookTestNow)
	return cfg, warnings
}

// safeCron 对应上游 _safe_cron：使用 APScheduler CronTrigger.from_crontab 等价校验，
// 空值与非法表达式都回退默认值并给出告警（上游空串同样解析失败并回退）。
func safeCron(value any, def string) (string, string) {
	candidate := strings.TrimSpace(pyStrOrEmpty(value))
	if candidate != "" {
		if _, err := parseAPSCron(candidate); err == nil {
			return candidate, ""
		}
	}
	return def, fmt.Sprintf("无效的 cron 配置 %q，回退到 %s", pyStr(value), def)
}

// effectiveCron 返回配置中的有效表达式；空值/非法值回退默认（与上游 _safe_cron 一致）。
// 配置解析阶段已归一化，这里兜底直接改写内存配置或旧数据的场景。
func effectiveCron(expr, def string) string {
	candidate := strings.TrimSpace(expr)
	if candidate != "" {
		if _, err := parseAPSCron(candidate); err == nil {
			return candidate
		}
	}
	return def
}

// hostCron 返回交给宿主调度的数字 Vixie 超集表达式（只含数字/*/逗号/空格）。
// 宿主 v1.0.17 虽已支持名称与严格校验，但仍按单一 Vixie 语义触发；
// 插件在 OnCron 内按 APScheduler 语义再次过滤。
// 非法表达式返回空串（配置路径已由 safeCron/effectiveCron 保证有效）。
func hostCron(expr string) string {
	spec, err := parseAPSCron(expr)
	if err != nil {
		return ""
	}
	return spec.hostExpr()
}

// mergeConfigMap 将保存请求覆盖到当前配置上，保留请求中未出现的字段。
func mergeConfigMap(current map[string]any, body map[string]any) map[string]any {
	merged := make(map[string]any, len(current)+len(body))
	for k, v := range current {
		merged[k] = v
	}
	for k, v := range body {
		merged[k] = v
	}
	return merged
}
