package main

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// panelField 描述 iframe 配置表单的一个字段（同时供 /state 与声明式 UISchema 使用）。
type panelField struct {
	Key         string        `json:"key"`
	Label       string        `json:"label"`
	Type        string        `json:"type"` // boolean | text | password | number | select
	Hint        string        `json:"hint,omitempty"`
	Placeholder string        `json:"placeholder,omitempty"`
	Default     any           `json:"default,omitempty"`
	Options     []panelOption `json:"options,omitempty"`
}

type panelOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type panelColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

func panelFields() []panelField {
	return []panelField{
		{Key: "enabled", Label: "启用定时签到", Type: "boolean", Default: false},
		{Key: "notify", Label: "发送结果通知", Type: "boolean", Default: true},
		{Key: "use_proxy", Label: "使用宿主系统代理", Type: "boolean", Default: true,
			Hint: "宿主直连栖影可能被 Cloudflare 拦截，建议保持开启（复用宿主全局代理）。"},
		{Key: "onlyonce", Label: "立即签到一次", Type: "boolean", Default: false,
			Hint: "保存后立即执行一次签到，完成后自动复位。"},
		{Key: "server", Label: "站点地址", Type: "text", Placeholder: DefaultServer, Default: DefaultServer},
		{Key: "cookie", Label: "会话 Cookie", Type: "password", Placeholder: "hdh_session=...",
			Hint: "浏览器登录栖影后，从任意请求的请求头复制 Cookie（含 hdh_session=...）；仅保存在本机插件配置中。已保存的 Cookie 默认只显示掩码，实际内容不会因保存而缩短；需要核对时点击「查看明文」，清空后保存可删除。"},
		{Key: "mode", Label: "签到模式", Type: "select", Default: "normal", Options: []panelOption{
			{Label: "普通签到", Value: "normal"},
			{Label: "赌狗签到", Value: "gambler"},
		}},
		{Key: "cron", Label: "签到时间（Cron）", Type: "text", Placeholder: "30 8 * * *", Default: DefaultCron,
			Hint: "5 段 Vixie Cron（分 时 日 月 周，支持 *、列表、范围、步长及 jan..dec / sun..sat 缩写，如 30 8 * * *、0 8 * * mon-fri；步长不得超过字段跨度），留空关闭定时签到。"},
		{Key: "retry_count", Label: "失败重试次数", Type: "number", Default: 1,
			Hint: "0 表示失败后不自动重试（最多 5 次）。"},
		{Key: "retry_interval_hours", Label: "重试间隔（小时）", Type: "number", Default: 2,
			Hint: "失败后间隔多少小时重试（1~24）。"},
		{Key: "history_days", Label: "签到记录保留天数", Type: "number", Default: 30,
			Hint: "超过天数的签到历史会自动清理（1~365）。"},
	}
}

// uiFormFields 把 panelFields 转换为 SDK 声明式 UI 表单字段。
func uiFormFields() []pluginsdk.UIFormField {
	fields := panelFields()
	out := make([]pluginsdk.UIFormField, 0, len(fields))
	for _, f := range fields {
		ui := pluginsdk.UIFormField{
			Key: f.Key, Label: f.Label, Type: f.Type,
			Placeholder: f.Placeholder, Help: f.Hint, Default: f.Default,
		}
		if len(f.Options) > 0 {
			opts := make([]pluginsdk.UIOption, 0, len(f.Options))
			for _, o := range f.Options {
				opts = append(opts, pluginsdk.UIOption{Label: o.Label, Value: o.Value})
			}
			ui.Options = opts
		}
		out = append(out, ui)
	}
	return out
}

func panelHistoryColumns() []panelColumn {
	return []panelColumn{
		{Key: "date", Label: "时间"},
		{Key: "status", Label: "状态"},
		{Key: "reward", Label: "奖励"},
		{Key: "points_after", Label: "积分"},
		{Key: "mode", Label: "模式"},
		{Key: "trigger", Label: "触发"},
		{Key: "message", Label: "说明"},
	}
}

func panelRunColumns() []panelColumn {
	return []panelColumn{
		{Key: "time", Label: "时间"},
		{Key: "action", Label: "动作"},
		{Key: "trigger", Label: "触发"},
		{Key: "status", Label: "结果"},
		{Key: "summary", Label: "摘要"},
		{Key: "detail", Label: "详情"},
	}
}

func actionLabel(action string) string {
	switch action {
	case "signin":
		return "签到"
	case "refresh":
		return "刷新账号"
	default:
		return action
	}
}

// panelStateJSON 返回 iframe / 声明式 UI 共用的完整状态数据。
func (p *Plugin) panelStateJSON(_ context.Context) map[string]any {
	now := p.now()
	today := now.Format("2006-01-02")

	p.mu.RLock()
	cfg := p.cfg
	hist := append([]HistoryItem(nil), p.history...)
	runs := append([]RunItem(nil), p.runs...)
	acc := p.account
	retry := p.retry
	p.mu.RUnlock()

	lastRefreshError, lastRefreshErrorAt := "", ""
	for _, r := range runs {
		if r.Action != "refresh" {
			continue
		}
		if r.Status == "error" {
			lastRefreshError = firstNonEmpty(r.Detail, r.Summary)
			lastRefreshErrorAt = r.Time
		}
		break
	}

	// 今日签到状态同时参考站点账号接口与本地历史。仅信任在今天刷新得到的
	// checkin_today，避免重启后把昨天缓存的账号状态误判为今天已签到。
	todaySigned := acc.CheckinToday && strings.HasPrefix(strings.TrimSpace(acc.UpdatedAt), today)
	todayStatus := ""
	todayMessage := ""
	todayReward := 0
	if todaySigned {
		todayStatus = "站点已签到"
		todayMessage = "账号接口显示今日已签到"
	}
	for _, h := range hist {
		if h.Day != today {
			continue
		}
		if h.Already || strings.Contains(h.Status, "成功") || strings.Contains(h.Status, "完成") {
			todaySigned = true
			todayStatus = h.Status
			todayMessage = h.Message
			todayReward = h.Reward
			break
		}
	}

	retryView := map[string]any{
		"pending": false, "attempts": 0, "max": cfg.RetryCount,
		"next_retry_at": "", "next_retry_in": "",
	}
	if retry.Pending {
		nextStr, inStr := "", ""
		if retry.NextRetryAt > 0 {
			t := time.Unix(retry.NextRetryAt, 0)
			nextStr = t.Format("2006-01-02 15:04:05")
			if d := t.Sub(now); d > 0 {
				inStr = humanDuration(d)
			} else {
				inStr = "即将重试"
			}
		}
		retryView = map[string]any{
			"pending": true, "attempts": retry.Attempts, "max": cfg.RetryCount,
			"next_retry_at": nextStr, "next_retry_in": inStr,
		}
	}

	accountView := map[string]any{
		"configured": acc.Configured, "name": acc.Name, "username": acc.Username,
		"email": acc.Email, "avatar": acc.Avatar, "points": acc.Points,
		"level": acc.Level, "is_vip": acc.IsVIP, "checkin_today": todaySigned,
		"last_checkin": acc.LastCheckin, "user_number": acc.UserNumber,
		"retention_state": acc.RetentionState, "retention_deadline": acc.RetentionDeadline,
		"updated_at": acc.UpdatedAt,
	}
	if accountView["level"] == "" {
		accountView["level"] = "普通用户"
	}

	histRows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		points := any("")
		if h.PointsAfter != nil {
			points = *h.PointsAfter
		}
		histRows = append(histRows, map[string]any{
			"date": h.Date, "status": h.Status, "reward": h.Reward, "points_after": points,
			"mode": modeLabel(h.Mode), "trigger": triggerLabel(h.Trigger), "message": h.Message,
		})
	}

	runRows := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		runRows = append(runRows, map[string]any{
			"time": r.Time, "action": actionLabel(r.Action), "trigger": triggerLabel(r.Trigger),
			"status": r.Status, "summary": r.Summary, "detail": r.Detail,
		})
	}

	// 顶部 KPI
	todayKPI := "未签到"
	switch {
	case strings.TrimSpace(cfg.Cookie) == "":
		todayKPI = "未配置 Cookie"
	case todaySigned:
		todayKPI = "已签到"
	case !cfg.Enabled:
		todayKPI = "已停用"
	}
	pointsKPI := "—"
	if acc.Configured || acc.Name != "" {
		pointsKPI = strconv.Itoa(acc.Points)
	}
	lastKPI := "暂无"
	if len(hist) > 0 {
		lastKPI = shortDateLabel(hist[0].Date)
	}
	retryKPI := "无"
	if retryView["pending"] == true {
		retryKPI = "待重试 " + strconv.Itoa(retry.Attempts) + "/" + strconv.Itoa(cfg.RetryCount)
	}
	kpis := []map[string]any{
		{"label": "今日签到", "value": todayKPI},
		{"label": "当前积分", "value": pointsKPI},
		{"label": "最近签到", "value": lastKPI},
		{"label": "失败重试", "value": retryKPI},
	}

	cfgMap := publicConfigMapFor(cfg)

	stats := buildStatsView(hist, now)

	return map[string]any{
		"plugin_id":             pluginID,
		"title":                 pluginName,
		"subtitle":              "栖影 HDHaven 每日自动签到：Cookie 鉴权 · 普通/赌狗签到 · 失败重试 · 签到记录",
		"version":               pluginVer,
		"enabled":               cfg.Enabled,
		"can_run":               true,
		"run_label":             "立即签到",
		"configured":            strings.TrimSpace(cfg.Cookie) != "",
		"cookie_chars":          len(cfg.Cookie),
		"cookie_mask":           cookieMask,
		"last_refresh_error":    lastRefreshError,
		"last_refresh_error_at": lastRefreshErrorAt,
		"account":               accountView,
		"today":                 map[string]any{"signed": todaySigned, "status": todayStatus, "message": todayMessage, "reward": todayReward},
		"retry":                 retryView,
		"kpis":                  kpis,
		"fields":                panelFields(),
		"config":                cfgMap,
		"history_columns":       panelHistoryColumns(),
		"history":               histRows,
		"runs_columns":          panelRunColumns(),
		"runs":                  runRows,
		"stats":                 stats,
	}
}

// shortDateLabel 把 "2026-12-28 08:30:00" 压缩为 "12-28 08:30"。
func shortDateLabel(date string) string {
	s := strings.TrimSpace(date)
	if len(s) >= 16 {
		return s[5:16]
	}
	return s
}
