package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const (
	// DefaultServer 是栖影 HDHaven 站点默认地址。
	DefaultServer = "https://hdhaven.com"
	// DefaultCron 是默认签到时间（每天 08:30）。
	DefaultCron = "30 8 * * *"

	minRetryCount       = 0
	maxRetryCount       = 5
	minRetryIntervalHrs = 1
	maxRetryIntervalHrs = 24
	minHistoryDays      = 1
	maxHistoryDays      = 365
)

// Config 是栖影自动签到的强类型配置（键名与 /state.config 及 ToMap 保持一致）。
type Config struct {
	Enabled          bool   `json:"enabled"`
	Notify           bool   `json:"notify"`
	UseProxy         bool   `json:"use_proxy"`
	Server           string `json:"server"`
	Cookie           string `json:"cookie"`
	Mode             string `json:"mode"`
	Cron             string `json:"cron"`
	RetryCount       int    `json:"retry_count"`
	RetryIntervalHrs int    `json:"retry_interval_hours"`
	HistoryDays      int    `json:"history_days"`
	OnlyOnce         bool   `json:"onlyonce"`
}

func defaultConfig() Config {
	return Config{
		Enabled:          false,
		Notify:           true,
		UseProxy:         true,
		Server:           DefaultServer,
		Cookie:           "",
		Mode:             "normal",
		Cron:             DefaultCron,
		RetryCount:       1,
		RetryIntervalHrs: 2,
		HistoryDays:      30,
	}
}

// ToMap 输出可持久化的配置映射。
func (c Config) ToMap() map[string]any {
	return map[string]any{
		"enabled":              c.Enabled,
		"notify":               c.Notify,
		"use_proxy":            c.UseProxy,
		"server":               c.Server,
		"cookie":               c.Cookie,
		"mode":                 c.Mode,
		"cron":                 c.Cron,
		"retry_count":          c.RetryCount,
		"retry_interval_hours": c.RetryIntervalHrs,
		"history_days":         c.HistoryDays,
		"onlyonce":             c.OnlyOnce,
	}
}

// normalizeServer 校验并规范化站点地址：仅允许 http/https，禁止账号信息/查询/锚点，去掉末尾斜杠。
func normalizeServer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultServer, nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("站点地址格式无效")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("站点地址仅支持 http/https")
	}
	if u.Host == "" {
		return "", errors.New("站点地址缺少主机名")
	}
	if u.User != nil {
		return "", errors.New("站点地址不能包含账号信息")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("站点地址不能包含查询参数或锚点")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+strings.TrimRight(u.Path, "/"), "/"), nil
}

// normalizeCookie 清理会话 Cookie 文本（去首尾空白、折叠换行）。
// 只处理首尾空白与换行，不折叠 Cookie 内部的分号、等号或空格，
// 避免保存后看似“变短”或破坏带空白的 Cookie 值。
func normalizeCookie(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// normalizeMode 归一化签到模式：normal（普通签到）或 gambler（赌狗签到）。
func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "gambler", "gamble", "赌狗", "赌狗签到", "赌":
		return "gambler"
	case "", "normal", "普通", "普通签到", "standard":
		return "normal"
	default:
		return "normal"
	}
}

// isValidCronExpr 校验 5 段标准 cron（分 时 日 月 周），范围/步长语义与宿主
// internal/pluginhost/cron.go 的 parseCronExpr 保持一致，避免保存宿主无法解析的
// 表达式后定时任务被静默跳过。
func isValidCronExpr(expr string) bool {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return false
	}
	limits := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, raw := range fields {
		if !validCronField(raw, limits[i][0], limits[i][1]) {
			return false
		}
	}
	return true
}

func validCronField(raw string, minVal, maxVal int) bool {
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			if idx == 0 || idx == len(part)-1 {
				return false
			}
			rangePart = part[:idx]
			st, err := strconv.Atoi(part[idx+1:])
			if err != nil || st <= 0 {
				return false
			}
		}
		if rangePart == "*" {
			continue
		}
		if idx := strings.IndexByte(rangePart, '-'); idx >= 0 {
			a, err1 := strconv.Atoi(rangePart[:idx])
			b, err2 := strconv.Atoi(rangePart[idx+1:])
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return false
			}
			continue
		}
		v, err := strconv.Atoi(rangePart)
		if err != nil || v < minVal || v > maxVal {
			return false
		}
	}
	return true
}

// parseConfigMap 宽松解析宿主保存的配置：非法值回退默认值并返回告警文案，保证插件始终可打开配置页。
func parseConfigMap(m map[string]any) (Config, []string) {
	cfg := defaultConfig()
	if m == nil {
		return cfg, nil
	}
	var warnings []string
	cfg.Enabled = mapBool(m, "enabled", cfg.Enabled)
	cfg.Notify = mapBool(m, "notify", cfg.Notify)
	cfg.UseProxy = mapBool(m, "use_proxy", cfg.UseProxy)
	cfg.OnlyOnce = mapBool(m, "onlyonce", cfg.OnlyOnce)
	cfg.Cookie = normalizeCookie(mapString(m, "cookie", cfg.Cookie))

	if raw := mapString(m, "server", cfg.Server); strings.TrimSpace(raw) != "" {
		if s, err := normalizeServer(raw); err != nil {
			warnings = append(warnings, "站点地址无效，已回退默认地址: "+err.Error())
		} else {
			cfg.Server = s
		}
	}
	cfg.Mode = normalizeMode(mapString(m, "mode", cfg.Mode))

	cfg.Cron = strings.TrimSpace(mapString(m, "cron", cfg.Cron))
	if cfg.Cron != "" && !isValidCronExpr(cfg.Cron) {
		warnings = append(warnings, `签到时间不是合法的 5 段 Cron 表达式（分 时 日 月 周，支持 *、列表、范围与步长），已回退默认 "`+DefaultCron+`"`)
		cfg.Cron = DefaultCron
	}

	cfg.RetryCount = clampInt(mapInt(m, "retry_count", cfg.RetryCount), minRetryCount, maxRetryCount)
	cfg.RetryIntervalHrs = clampInt(mapInt(m, "retry_interval_hours", cfg.RetryIntervalHrs), minRetryIntervalHrs, maxRetryIntervalHrs)
	cfg.HistoryDays = clampInt(mapInt(m, "history_days", cfg.HistoryDays), minHistoryDays, maxHistoryDays)
	return cfg, warnings
}

// validateConfig 严格校验用户提交的配置（/config 保存前调用）。
func validateConfig(cfg Config) error {
	if strings.TrimSpace(cfg.Server) == "" {
		return errors.New("站点地址不能为空")
	}
	if _, err := normalizeServer(cfg.Server); err != nil {
		return err
	}
	if cfg.Mode != "normal" && cfg.Mode != "gambler" {
		return errors.New("签到模式无效")
	}
	if strings.TrimSpace(cfg.Cron) != "" && !isValidCronExpr(cfg.Cron) {
		return errors.New("签到时间需要合法的 5 段 Cron 表达式（分 时 日 月 周，支持 *、列表、范围与步长，例如 30 8 * * *），留空可关闭定时签到")
	}
	if cfg.RetryCount < minRetryCount || cfg.RetryCount > maxRetryCount {
		return fmt.Errorf("失败重试次数需在 %d~%d 之间", minRetryCount, maxRetryCount)
	}
	if cfg.RetryIntervalHrs < minRetryIntervalHrs || cfg.RetryIntervalHrs > maxRetryIntervalHrs {
		return fmt.Errorf("重试间隔需在 %d~%d 小时之间", minRetryIntervalHrs, maxRetryIntervalHrs)
	}
	if cfg.HistoryDays < minHistoryDays || cfg.HistoryDays > maxHistoryDays {
		return fmt.Errorf("签到记录保留天数需在 %d~%d 之间", minHistoryDays, maxHistoryDays)
	}
	if strings.ContainsAny(cfg.Cookie, "\r\n") {
		return errors.New("会话 Cookie 不能包含换行")
	}
	for _, r := range cfg.Cookie {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return errors.New("会话 Cookie 包含非法控制字符")
		}
	}
	if len(cfg.Cookie) > 8192 {
		return errors.New("会话 Cookie 过长")
	}
	return nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func mapString(m map[string]any, key, def string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch s := v.(type) {
	case string:
		return s
	case json.Number:
		return s.String()
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	default:
		return fmt.Sprint(v)
	}
}

func mapBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	case float64:
		return b != 0
	case int:
		return b != 0
	case int64:
		return b != 0
	}
	return def
}

func mapInt(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i
		}
	}
	return def
}
