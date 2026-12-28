package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID   = "HDHavenSignIn"
	pluginName = "栖影自动签到"
	pluginVer  = "1.2.1"

	kvHistoryKey = "history"
	kvRunsKey    = "runs"
	kvAccountKey = "account"
	kvRetryKey   = "retry"

	maxHistory   = 200
	maxRuns      = 100
	jobDailyID   = "HDHavenSignInJob"
	jobRetryID   = "HDHavenSignInRetryJob"
	retryCronExp = "*/10 * * * *"
)

// hostAPI 是本插件实际使用的宿主能力子集；*pluginsdk.HostClient 天然实现该接口。
type hostAPI interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	ConfigSave(ctx context.Context, cfg map[string]any) error
	NetFetch(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
	GetHostCapabilities(ctx context.Context) (*pluginsdk.HostCapabilitiesResponse, error)
}

// HistoryItem 是一条签到历史记录。
type HistoryItem struct {
	Date         string `json:"date"`
	Day          string `json:"day"`
	Status       string `json:"status"`
	Message      string `json:"message"`
	Reward       int    `json:"reward"`
	PointsAfter  *int   `json:"points_after"`
	Mode         string `json:"mode"`
	Trigger      string `json:"trigger"`
	Already      bool   `json:"already_checked_in"`
	FailureCount int    `json:"failure_count"`
}

// RunItem 是一条运行记录（签到/刷新账号等动作）。
type RunItem struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Trigger string `json:"trigger"`
	Status  string `json:"status"`
	Time    string `json:"time"`
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
	Reward  int    `json:"reward,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

// AccountInfo 是最近一次获取到的栖影账号信息。
type AccountInfo struct {
	Configured        bool   `json:"configured"`
	Name              string `json:"name"`
	Username          string `json:"username"`
	Email             string `json:"email"`
	Avatar            string `json:"avatar"`
	Points            int    `json:"points"`
	Level             string `json:"level"`
	IsVIP             bool   `json:"is_vip"`
	CheckinToday      bool   `json:"checkin_today"`
	LastCheckin       string `json:"last_checkin"`
	UserNumber        string `json:"user_number"`
	RetentionState    string `json:"retention_state"`
	RetentionDeadline string `json:"retention_deadline"`
	UpdatedAt         string `json:"updated_at"`
}

// RetryState 是失败重试队列状态。
type RetryState struct {
	Pending     bool   `json:"pending"`
	Day         string `json:"day"`
	Attempts    int    `json:"attempts"`
	NextRetryAt int64  `json:"next_retry_at"`
}

// Plugin 实现 pluginsdk.Plugin / UISchemaPlugin / RuntimeStatusPlugin / CronPlugin / HTTPProxyPlugin。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	history []HistoryItem
	runs    []RunItem
	account AccountInfo
	retry   RetryState
	now     func() time.Time

	runMu sync.Mutex
	// ioMu 串行化插件状态持久化（flush / clearHistory），避免旧快照覆盖新记录。
	ioMu sync.Mutex

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest

	features map[string]bool
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
)

// NewPlugin 创建栖影自动签到插件实例。
func NewPlugin() *Plugin {
	return &Plugin{now: time.Now}
}

func builtinManifest() pluginsdk.Manifest {
	m := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVer,
		MinCoreVersion:   "1.0.0",
		Description:      "栖影 HDHaven（hdhaven.com）每日自动签到：Cookie 鉴权、普通/赌狗签到、失败重试、账号信息、签到记录与数据统计；支持复用宿主代理通过 Cloudflare 校验。",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins",
		Label:            "签到,栖影,HDHaven,PT",
		Order:            51,
		AuthLevel:        1,
		Binary:           "hdhavensignin",
		Permissions: []string{
			pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
			pluginsdk.PermNotifySend, pluginsdk.PermMetadataRead, pluginsdk.PermUIESM,
		},
		UI:        pluginsdk.UISpec{Mode: pluginsdk.RenderModeHybrid, IframeEntry: "ui/index.html", MountProtocol: "iframe"},
		HTTPProxy: pluginsdk.HTTPProxySpec{Enabled: true, MaxBodyMB: 4, MaxConcurrency: 4},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 128},
		SidebarNav: []pluginsdk.SidebarNavItem{
			{NavKey: "main", Title: pluginName, Icon: "calendar-check", Section: "automation", Permission: "manage", Order: 51},
		},
		CronJobs: []pluginsdk.CronJobSpec{
			{ID: jobDailyID, Name: "栖影每日签到", Expr: DefaultCron, Action: "/run", Description: "每日定时执行栖影签到（普通签到或赌狗签到按配置）"},
			{ID: jobRetryID, Name: "栖影签到失败重试", Expr: retryCronExp, Action: "/recheck", Description: "检查失败重试队列，到达重试时间后自动再次签到"},
		},
	}
	m.Normalize()
	return m
}

// Manifest 优先从同目录 manifest.yaml 读取（运行态与测试单源真值），缺失时回退内置清单。
func (p *Plugin) Manifest() pluginsdk.Manifest {
	p.manifestOnce.Do(func() {
		if dir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); dir != "" {
			if m, err := pluginsdk.LoadManifestFile(filepath.Join(dir, "manifest.yaml")); err == nil && m != nil {
				p.manifest = *m
				return
			}
		}
		if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
			p.manifest = *m
			return
		}
		p.manifest = builtinManifest()
	})
	return p.manifest
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg, warnings := parseConfigMap(req.Config)
	for _, w := range warnings {
		pluginsdk.LogWarn("HDHavenSignIn 配置项无效，已回退默认值", map[string]any{"warning": w})
	}

	var api hostAPI
	if host != nil {
		api = host
	}

	features := map[string]bool{}
	for _, f := range req.HostFeatures {
		if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
			features[s] = true
		}
	}
	if api != nil {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		caps, cerr := api.GetHostCapabilities(cctx)
		cancel()
		if cerr == nil && caps != nil {
			for _, f := range caps.Features {
				if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
					features[s] = true
				}
			}
		}
	}

	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.features = features
	p.mu.Unlock()

	p.loadKV(ctx)
	p.dropStaleRetry(ctx)

	onlyOnce := cfg.OnlyOnce
	if onlyOnce {
		p.mu.Lock()
		p.cfg.OnlyOnce = false
		saved := p.cfg.ToMap()
		p.mu.Unlock()
		if api != nil {
			if err := api.ConfigSave(ctx, saved); err != nil {
				pluginsdk.LogWarn("HDHavenSignIn 复位一次性开关失败", map[string]any{"error": err.Error()})
			}
		}
		go p.runOnceAsync("once")
	}

	m := p.Manifest()
	p.mu.RLock()
	enabled := p.cfg.Enabled
	configured := strings.TrimSpace(p.cfg.Cookie) != ""
	cronExpr := p.cfg.Cron
	historyCount := len(p.history)
	retryPending := p.retry.Pending
	p.mu.RUnlock()
	pluginsdk.LogInfo("HDHavenSignIn 插件初始化完成", map[string]any{
		"enabled": enabled, "configured": configured, "cron": cronExpr,
		"mode": normalizeMode(p.currentConfig().Mode), "history": historyCount,
		"retry_pending": retryPending, "only_once": onlyOnce,
		"net_fetch": p.hasFeature(pluginsdk.HostFeatureNetFetch),
	})
	if enabled && !configured {
		pluginsdk.LogWarn("HDHavenSignIn 已启用但尚未配置会话 Cookie，签到不会执行", nil)
	}
	return &pluginsdk.InitResponse{OK: true, Enabled: enabled, SidebarNav: m.SidebarNav, CronJobs: p.cronJobs()}, nil
}

func (p *Plugin) Stop(context.Context) error {
	pluginsdk.LogInfo("HDHavenSignIn 插件已停止", nil)
	return nil
}

func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	m := p.Manifest()
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	return enabled, m.SidebarNav, p.cronJobs()
}

// cronJobs 按配置动态生成宿主定时任务：禁用时返回非 nil 空切片显式清空动态 cron。
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if !cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	jobs := make([]pluginsdk.CronJobSpec, 0, 2)
	if expr := strings.TrimSpace(cfg.Cron); expr != "" {
		jobs = append(jobs, pluginsdk.CronJobSpec{
			ID: jobDailyID, Name: "栖影每日签到", Expr: expr, Action: "/run",
		})
	}
	jobs = append(jobs, pluginsdk.CronJobSpec{
		ID: jobRetryID, Name: "栖影签到失败重试", Expr: retryCronExp, Action: "/recheck",
	})
	return jobs
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	pluginsdk.LogInfo("HDHavenSignIn 定时任务触发", map[string]any{"job_id": jobID})
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch jobID {
	case jobDailyID, "/run":
		if strings.TrimSpace(cfg.Cron) == "" {
			return nil
		}
		if strings.TrimSpace(cfg.Cookie) == "" {
			pluginsdk.LogWarn("HDHavenSignIn 跳过定时签到：未配置会话 Cookie", nil)
			return nil
		}
		_, err := p.runSignIn(ctx, "scheduled")
		return err
	case jobRetryID, "/recheck":
		_, err := p.checkRetry(ctx, false)
		return err
	default:
		return nil
	}
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	pluginsdk.LogInfo("HDHavenSignIn 动作请求", map[string]any{"action": req.Action, "method": req.Method})
	switch req.Action {
	case "/ping":
		return pluginsdk.OK(map[string]any{"pong": true, "version": pluginVer})
	case "/state":
		return pluginsdk.OK(p.panelStateJSON(ctx))
	case "/config":
		if req.Method == http.MethodGet || len(req.Body) == 0 {
			return pluginsdk.OK(p.publicConfigMap())
		}
		var body map[string]any
		if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
			return pluginsdk.Fail("配置格式错误")
		}
		if err := p.saveConfig(ctx, body); err != nil {
			return pluginsdk.Fail("保存配置失败: " + err.Error())
		}
		return pluginsdk.OK(p.publicConfigMap(), "配置已保存并生效")
	case "/run":
		msg, err := p.runSignIn(ctx, "manual")
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/recheck":
		msg, err := p.checkRetry(ctx, true)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/refresh":
		acc, err := p.refreshAccount(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		msg := "账号信息已刷新"
		if acc.Name != "" {
			msg = fmt.Sprintf("账号信息已刷新：%s · %d 积分", acc.Name, acc.Points)
		}
		return pluginsdk.OK(map[string]any{"message": msg, "account": acc}, msg)
	case "/clear":
		if err := p.clearHistory(ctx); err != nil {
			return pluginsdk.Fail("清空记录失败: " + err.Error())
		}
		return pluginsdk.OK(nil, "已清空签到记录")
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	return p.buildUISchema(), nil
}

// buildUISchema 构造声明式回退界面（manifest 为 hybrid iframe 时宿主优先加载 ui/index.html）。
func (p *Plugin) buildUISchema() *pluginsdk.UISchema {
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "栖影 HDHaven 每日自动签到（Cookie 鉴权 · 普通/赌狗签到 · 失败重试）",
		RenderMode:    pluginsdk.RenderModeHybrid,
		HeaderActions: []pluginsdk.UIActionButton{
			{ID: "run", Label: "立即签到", Variant: "primary", Action: "/run", Method: "POST", RefreshAfter: true},
			{ID: "refresh", Label: "刷新账号", Variant: "secondary", Action: "/refresh", Method: "POST", RefreshAfter: true},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "config",
				Label: "配置",
				Sections: []pluginsdk.UISection{
					{
						ID: "settings", Kind: pluginsdk.SectionKindForm, Title: "栖影签到设置",
						SubmitAction: "/config", SubmitMethod: "POST", Fields: uiFormFields(),
					},
					{ID: "logs", Kind: pluginsdk.SectionKindLogStream, Title: "栖影签到运行日志", LogScope: "plugin:" + pluginID},
				},
			},
		},
	}
}

// ==================== HTTP Proxy ====================

// ServeProxyHTTP 处理宿主 http_proxy 透传的 iframe 请求（路径已剥离 /_proxy 前缀）。
func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		pluginsdk.LogInfo("HDHavenSignIn 代理请求", map[string]any{"path": clean, "method": r.Method})
	}
	switch {
	case clean == "/ping":
		writeProxyOK(w, map[string]any{"pong": true, "version": pluginVer}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		writeProxyOK(w, p.panelStateJSON(r.Context()), "ok")
	case clean == "/config" && r.Method == http.MethodGet:
		writeProxyOK(w, p.publicConfigMap(), "ok")
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := decodeProxyBody(r, &body); err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeProxyOK(w, p.publicConfigMap(), "配置已保存并生效")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.runSignIn(r.Context(), "manual")
		if err != nil {
			writeProxyErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeProxyOK(w, map[string]any{"message": msg}, msg)
	case clean == "/recheck" && r.Method == http.MethodPost:
		msg, err := p.checkRetry(r.Context(), true)
		if err != nil {
			writeProxyErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeProxyOK(w, map[string]any{"message": msg}, msg)
	case clean == "/refresh" && r.Method == http.MethodPost:
		acc, err := p.refreshAccount(r.Context())
		if err != nil {
			writeProxyErr(w, http.StatusBadGateway, err.Error())
			return
		}
		msg := "账号信息已刷新"
		if acc.Name != "" {
			msg = fmt.Sprintf("账号信息已刷新：%s · %d 积分", acc.Name, acc.Points)
		}
		writeProxyOK(w, map[string]any{"message": msg, "account": acc}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		if err := p.clearHistory(r.Context()); err != nil {
			writeProxyErr(w, http.StatusInternalServerError, "清空记录失败: "+err.Error())
			return
		}
		writeProxyOK(w, nil, "已清空签到记录")
	default:
		writeProxyErr(w, http.StatusNotFound, "未知路径")
	}
}

func writeProxyJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeProxyOK(w http.ResponseWriter, data any, msg string) {
	writeProxyJSON(w, http.StatusOK, map[string]any{"success": true, "message": msg, "data": data})
}

func writeProxyErr(w http.ResponseWriter, status int, msg string) {
	writeProxyJSON(w, status, map[string]any{"success": false, "message": msg})
}

func decodeProxyBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("请求体为空")
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return errors.New("读取请求体失败")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("请求体为空")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errors.New("请求体不是合法 JSON")
	}
	if m, ok := dst.(*map[string]any); ok && (m == nil || *m == nil) {
		return errors.New("请求体不能为空")
	}
	return nil
}

// ==================== 配置 ====================

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

// publicConfigMap 返回展示/编辑用配置（含 Cookie，供 iframe 密码框回显）。
func (p *Plugin) publicConfigMap() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.cfg.ToMap()
	m["onlyonce"] = false
	return m
}

// saveConfig 合并保存配置：只覆盖请求体中出现的字段，避免 iframe 部分提交清空隐藏字段。
// 请求体中出现的字段做严格校验（非法值直接拒绝），未出现的字段沿用当前已保存配置。
func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.mu.RLock()
	old := p.cfg
	p.mu.RUnlock()

	merged := old.ToMap()
	merged["onlyonce"] = false
	for k, v := range body {
		merged[k] = v
	}

	// 严格校验请求体中显式提交的字段
	if _, ok := body["server"]; ok {
		s, err := normalizeServer(mapString(body, "server", ""))
		if err != nil {
			return err
		}
		merged["server"] = s
	}
	if _, ok := body["mode"]; ok {
		m := strings.ToLower(strings.TrimSpace(mapString(body, "mode", "")))
		if m != "normal" && m != "gambler" {
			return errors.New("签到模式无效（仅支持 normal 普通签到 / gambler 赌狗签到）")
		}
		merged["mode"] = m
	}
	if _, ok := body["cron"]; ok {
		c := strings.TrimSpace(mapString(body, "cron", ""))
		if c != "" && !isValidCronExpr(c) {
			return errors.New("签到时间需要 5 段 Cron 表达式（例如 30 8 * * *），留空可关闭定时签到")
		}
		merged["cron"] = c
	}
	if _, ok := body["retry_count"]; ok {
		n, ok2 := anyToInt(body["retry_count"])
		if !ok2 || n < minRetryCount || n > maxRetryCount {
			return fmt.Errorf("失败重试次数需在 %d~%d 之间", minRetryCount, maxRetryCount)
		}
		merged["retry_count"] = n
	}
	if _, ok := body["retry_interval_hours"]; ok {
		n, ok2 := anyToInt(body["retry_interval_hours"])
		if !ok2 || n < minRetryIntervalHrs || n > maxRetryIntervalHrs {
			return fmt.Errorf("重试间隔需在 %d~%d 小时之间", minRetryIntervalHrs, maxRetryIntervalHrs)
		}
		merged["retry_interval_hours"] = n
	}
	if _, ok := body["history_days"]; ok {
		n, ok2 := anyToInt(body["history_days"])
		if !ok2 || n < minHistoryDays || n > maxHistoryDays {
			return fmt.Errorf("签到记录保留天数需在 %d~%d 之间", minHistoryDays, maxHistoryDays)
		}
		merged["history_days"] = n
	}

	cfg, _ := parseConfigMap(merged)
	cfg.OnlyOnce = false
	if err := validateConfig(cfg); err != nil {
		return err
	}
	onlyOnce := mapBool(body, "onlyonce", false)
	if onlyOnce && strings.TrimSpace(cfg.Cookie) == "" {
		return errors.New("「立即签到一次」前请先填写会话 Cookie")
	}

	if p.host != nil {
		if err := p.host.ConfigSave(ctx, cfg.ToMap()); err != nil {
			return err
		}
	}
	cookieChanged := old.Cookie != cfg.Cookie
	p.mu.Lock()
	p.cfg = cfg
	if cookieChanged {
		// 会话 Cookie 变化后旧账号缓存不再可信，清空后由用户刷新或下次签到重新获取。
		p.account = AccountInfo{}
	}
	p.mu.Unlock()
	if cookieChanged {
		p.flush(ctx)
	}

	pluginsdk.LogInfo("HDHavenSignIn 配置已保存", map[string]any{
		"enabled": cfg.Enabled, "notify": cfg.Notify, "use_proxy": cfg.UseProxy,
		"mode": cfg.Mode, "cron": cfg.Cron, "retry_count": cfg.RetryCount,
		"retry_interval_hours": cfg.RetryIntervalHrs, "history_days": cfg.HistoryDays,
		"configured": strings.TrimSpace(cfg.Cookie) != "", "only_once": onlyOnce,
	})
	if onlyOnce {
		go p.runOnceAsync("once")
	}
	return nil
}

func (p *Plugin) runOnceAsync(trigger string) {
	runCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	_, _ = p.runSignIn(runCtx, trigger)
}

// ==================== 签到核心 ====================

// runSignIn 串行执行一次签到（手动/定时/一次性）。
func (p *Plugin) runSignIn(ctx context.Context, trigger string) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	return p.signInLocked(ctx, p.currentConfig(), trigger)
}

// checkRetry 检查失败重试队列；manual=true 时总是返回说明文案。
func (p *Plugin) checkRetry(ctx context.Context, manual bool) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	now := p.now()
	today := now.Format("2006-01-02")
	p.mu.RLock()
	retry := p.retry
	p.mu.RUnlock()
	if retry.Pending && retry.Day != today {
		// 跨天后旧的重试任务自动失效，清理持久化状态。
		p.mu.Lock()
		p.retry = RetryState{}
		p.mu.Unlock()
		p.flush(ctx)
		retry = RetryState{}
	}
	if !retry.Pending {
		if manual {
			return "没有待重试的签到任务", nil
		}
		return "", nil
	}
	if strings.TrimSpace(cfg.Cookie) == "" {
		p.mu.Lock()
		p.retry = RetryState{}
		p.mu.Unlock()
		p.flush(ctx)
		pluginsdk.LogWarn("HDHavenSignIn 取消待重试签到：未配置会话 Cookie", nil)
		if manual {
			return "未配置会话 Cookie，已取消待重试任务", nil
		}
		return "", nil
	}
	if retry.NextRetryAt > now.Unix() {
		if manual {
			return "签到重试尚未到时间（" + humanDuration(time.Unix(retry.NextRetryAt, 0).Sub(now)) + "后）", nil
		}
		return "", nil
	}
	pluginsdk.LogInfo("HDHavenSignIn 开始执行失败重试", map[string]any{"attempt": retry.Attempts + 1, "max": cfg.RetryCount})
	return p.signInLocked(ctx, cfg, "retry")
}

// signInLocked 在 runMu 已持有的前提下执行一次签到。
func (p *Plugin) signInLocked(ctx context.Context, cfg Config, trigger string) (string, error) {
	now := p.now()
	today := now.Format("2006-01-02")
	stamp := now.Format("2006-01-02 15:04:05")

	if strings.TrimSpace(cfg.Cookie) == "" {
		msg := "未配置栖影会话 Cookie：请在浏览器登录栖影后复制请求头 Cookie 粘贴到插件配置"
		p.appendRun(RunItem{Action: "signin", Trigger: trigger, Status: "error", Time: stamp, Summary: "未配置会话 Cookie"})
		p.flush(ctx)
		return "", errors.New(msg)
	}

	// 当日已经签到成功/已签到 → 跳过，不重复请求签到接口。
	if status, ok := p.signedToday(today); ok {
		msg := "今日已签到（" + status + "），无需重复签到"
		pluginsdk.LogInfo("HDHavenSignIn 今日已签到，跳过重复请求", map[string]any{"trigger": trigger})
		return msg, nil
	}

	mode := normalizeMode(cfg.Mode)
	res, aerr := p.checkin(ctx, cfg, mode)
	if aerr != nil {
		return p.handleSignInFailure(ctx, cfg, trigger, mode, today, now, aerr)
	}

	// 成功（含「今日已签到」）
	hist := HistoryItem{
		Date: stamp, Day: today, Status: res.Status, Message: res.Message,
		Reward: res.Reward, PointsAfter: res.PointsAfter, Mode: mode,
		Trigger: trigger, Already: res.Already, FailureCount: 0,
	}
	runStatus := "ok"
	runSummary := res.Status
	if res.Already {
		runSummary = "今日已签到，无需重复签到"
	}
	p.mu.Lock()
	p.history = append([]HistoryItem{hist}, p.history...)
	p.trimHistoryLocked(now)
	p.runs = append([]RunItem{{
		ID: newRunID(now), Action: "signin", Trigger: trigger, Status: runStatus, Time: stamp,
		Summary: runSummary, Detail: res.Message, Reward: res.Reward, Mode: mode,
	}}, p.runs...)
	if len(p.runs) > maxRuns {
		p.runs = p.runs[:maxRuns]
	}
	p.retry = RetryState{}
	if p.account.Configured {
		p.account.CheckinToday = true
		p.account.UpdatedAt = stamp
		if res.PointsAfter != nil {
			p.account.Points = *res.PointsAfter
		}
	}
	p.mu.Unlock()
	p.flush(ctx)

	// 刷新账号信息（失败不影响签到结果）。
	if acc, rerr := p.getAccount(ctx, cfg); rerr == nil {
		p.mu.Lock()
		p.account = acc
		p.mu.Unlock()
		p.flush(ctx)
	}

	if cfg.Notify && !res.Already {
		p.sendResultNotify(ctx, cfg, true, mode, res.Reward, res.Message)
	}
	fields := map[string]any{
		"trigger": trigger, "mode": mode, "already": res.Already, "reward": res.Reward, "message": res.Message,
	}
	if res.PointsAfter != nil {
		fields["points"] = *res.PointsAfter
	}
	pluginsdk.LogInfo("HDHavenSignIn 签到完成", fields)
	return res.Message, nil
}

// handleSignInFailure 记录失败、安排重试并发送通知。
func (p *Plugin) handleSignInFailure(ctx context.Context, cfg Config, trigger, mode, today string, now time.Time, aerr *apiError) (string, error) {
	stamp := now.Format("2006-01-02 15:04:05")

	p.mu.Lock()
	failCount := 1
	for _, h := range p.history {
		if h.Day == today && !h.Already && strings.Contains(h.Status, "失败") {
			failCount++
		}
	}
	retryScheduled := false
	if aerr.isRetryable() && cfg.RetryCount > 0 && failCount <= cfg.RetryCount {
		interval := time.Duration(cfg.RetryIntervalHrs) * time.Hour
		if interval <= 0 {
			interval = 2 * time.Hour
		}
		p.retry = RetryState{Pending: true, Day: today, Attempts: failCount, NextRetryAt: now.Add(interval).Unix()}
		retryScheduled = true
	} else {
		p.retry = RetryState{}
	}
	message := aerr.Error()
	if retryScheduled {
		message += fmt.Sprintf("（将在 %d 小时后重试，第 %d/%d 次）", cfg.RetryIntervalHrs, failCount, cfg.RetryCount)
	}
	p.history = append([]HistoryItem{{
		Date: stamp, Day: today, Status: "签到失败", Message: message,
		Mode: mode, Trigger: trigger, FailureCount: failCount,
	}}, p.history...)
	p.trimHistoryLocked(now)
	p.runs = append([]RunItem{{
		ID: newRunID(now), Action: "signin", Trigger: trigger, Status: "error", Time: stamp,
		Summary: "签到失败", Detail: message, Mode: mode,
	}}, p.runs...)
	if len(p.runs) > maxRuns {
		p.runs = p.runs[:maxRuns]
	}
	p.mu.Unlock()
	p.flush(ctx)

	pluginsdk.LogWarn("HDHavenSignIn 签到失败", map[string]any{
		"trigger": trigger, "kind": string(aerr.Kind), "status": aerr.Status,
		"retry_scheduled": retryScheduled, "fail_count": failCount, "error": aerr.Error(),
	})
	if cfg.Notify {
		p.sendResultNotify(ctx, cfg, false, mode, 0, message)
	}
	return "", errors.New(message)
}

// signedToday 判断今天是否已有成功/已签到的历史记录。
func (p *Plugin) signedToday(today string) (string, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, h := range p.history {
		if h.Day != today {
			continue
		}
		if h.Already || strings.Contains(h.Status, "成功") || strings.Contains(h.Status, "完成") {
			return h.Status, true
		}
	}
	return "", false
}

func (p *Plugin) trimHistoryLocked(now time.Time) {
	cutoff := now.AddDate(0, 0, -clampInt(p.cfg.HistoryDays, minHistoryDays, maxHistoryDays)).Format("2006-01-02")
	kept := p.history[:0]
	for _, h := range p.history {
		if h.Day >= cutoff {
			kept = append(kept, h)
		}
	}
	if len(kept) > maxHistory {
		kept = kept[:maxHistory]
	}
	p.history = kept
}

// refreshAccount 拉取账号信息并写入缓存（/refresh）。
func (p *Plugin) refreshAccount(ctx context.Context) (AccountInfo, error) {
	cfg := p.currentConfig()
	if strings.TrimSpace(cfg.Cookie) == "" {
		return AccountInfo{}, errors.New("未配置栖影会话 Cookie")
	}
	acc, aerr := p.getAccount(ctx, cfg)
	if aerr != nil {
		p.appendRun(RunItem{
			Action: "refresh", Trigger: "manual", Status: "error",
			Time: p.now().Format("2006-01-02 15:04:05"), Summary: "刷新账号信息失败", Detail: aerr.Error(),
		})
		p.flush(ctx)
		pluginsdk.LogWarn("HDHavenSignIn 刷新账号信息失败", map[string]any{"kind": string(aerr.Kind), "error": aerr.Error()})
		return AccountInfo{}, errors.New(aerr.Error())
	}
	p.mu.Lock()
	p.account = acc
	p.runs = append([]RunItem{{
		ID: newRunID(p.now()), Action: "refresh", Trigger: "manual", Status: "ok",
		Time:    p.now().Format("2006-01-02 15:04:05"),
		Summary: fmt.Sprintf("刷新账号信息：%s · %d 积分", firstNonEmpty(acc.Name, "未知用户"), acc.Points),
	}}, p.runs...)
	if len(p.runs) > maxRuns {
		p.runs = p.runs[:maxRuns]
	}
	p.mu.Unlock()
	p.flush(ctx)
	pluginsdk.LogInfo("HDHavenSignIn 账号信息已刷新", map[string]any{
		"name": acc.Name, "points": acc.Points, "level": acc.Level, "checkin_today": acc.CheckinToday,
	})
	return acc, nil
}

func (p *Plugin) clearHistory(ctx context.Context) error {
	pluginsdk.LogInfo("HDHavenSignIn 清空签到记录", nil)
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	p.history = []HistoryItem{}
	p.runs = []RunItem{}
	p.retry = RetryState{}
	p.mu.Unlock()
	p.flushLocked(ctx)
	return nil
}

// dropStaleRetry 清理非当日遗留的重试状态（重启/跨天后自动失效）。
func (p *Plugin) dropStaleRetry(ctx context.Context) {
	today := p.now().Format("2006-01-02")
	p.mu.Lock()
	stale := p.retry.Pending && p.retry.Day != today
	if stale {
		p.retry = RetryState{}
	}
	p.mu.Unlock()
	if stale {
		pluginsdk.LogInfo("HDHavenSignIn 清理过期重试状态", map[string]any{"day": today})
		p.flush(ctx)
	}
}

func (p *Plugin) appendRun(item RunItem) {
	if item.ID == "" {
		item.ID = newRunID(p.now())
	}
	p.mu.Lock()
	p.runs = append([]RunItem{item}, p.runs...)
	if len(p.runs) > maxRuns {
		p.runs = p.runs[:maxRuns]
	}
	p.mu.Unlock()
}

// ==================== 持久化 ====================

func (p *Plugin) loadKV(ctx context.Context) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var hist []HistoryItem
	if found, err := host.KVGet(lctx, kvHistoryKey, &hist); err == nil && found {
		if len(hist) > maxHistory {
			hist = hist[:maxHistory]
		}
		p.mu.Lock()
		p.history = hist
		p.mu.Unlock()
	} else if err != nil {
		pluginsdk.LogWarn("HDHavenSignIn 读取签到记录失败", map[string]any{"error": err.Error()})
	}

	var runs []RunItem
	if found, err := host.KVGet(lctx, kvRunsKey, &runs); err == nil && found {
		if len(runs) > maxRuns {
			runs = runs[:maxRuns]
		}
		p.mu.Lock()
		p.runs = runs
		p.mu.Unlock()
	} else if err != nil {
		pluginsdk.LogWarn("HDHavenSignIn 读取运行记录失败", map[string]any{"error": err.Error()})
	}

	var acc AccountInfo
	if found, err := host.KVGet(lctx, kvAccountKey, &acc); err == nil && found {
		p.mu.Lock()
		p.account = acc
		p.mu.Unlock()
	}

	var retry RetryState
	if found, err := host.KVGet(lctx, kvRetryKey, &retry); err == nil && found {
		p.mu.Lock()
		p.retry = retry
		p.mu.Unlock()
	}
}

func (p *Plugin) flush(ctx context.Context) {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.flushLocked(ctx)
}

// flushLocked 在 ioMu 已持有的前提下持久化当前状态快照。
func (p *Plugin) flushLocked(ctx context.Context) {
	p.mu.RLock()
	host := p.host
	hist := append([]HistoryItem(nil), p.history...)
	runs := append([]RunItem(nil), p.runs...)
	acc := p.account
	retry := p.retry
	p.mu.RUnlock()
	if host == nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	for _, kv := range []struct {
		key string
		val any
	}{
		{kvHistoryKey, hist},
		{kvRunsKey, runs},
		{kvAccountKey, acc},
		{kvRetryKey, retry},
	} {
		if err := host.KVSet(wctx, kv.key, kv.val); err != nil {
			pluginsdk.LogWarn("HDHavenSignIn 写入插件数据失败", map[string]any{"key": kv.key, "error": err.Error()})
		}
	}
}

// ==================== 通知与辅助 ====================

func (p *Plugin) sendResultNotify(ctx context.Context, cfg Config, success bool, mode string, reward int, detail string) {
	p.mu.RLock()
	host := p.host
	acc := p.account
	p.mu.RUnlock()
	if host == nil {
		return
	}
	title := "🌱 栖影签到成功"
	if !success {
		title = "⚠️ 栖影签到失败"
	}
	var sb strings.Builder
	label := modeLabel(mode)
	if success {
		if reward < 0 {
			sb.WriteString(fmt.Sprintf("- 签到模式：%s\n- 积分变化：%d\n", label, reward))
		} else {
			sb.WriteString(fmt.Sprintf("- 签到模式：%s\n- 获得积分：%d\n", label, reward))
		}
		if acc.Points > 0 {
			sb.WriteString(fmt.Sprintf("- 当前积分：%d\n", acc.Points))
		}
		if acc.Name != "" {
			sb.WriteString(fmt.Sprintf("- 账号：%s\n", acc.Name))
		}
	} else {
		sb.WriteString(fmt.Sprintf("- 签到模式：%s\n- 失败原因：%s\n", label, detail))
	}
	sb.WriteString(fmt.Sprintf("- 时间：%s\n", p.now().Format("2006-01-02 15:04:05")))
	nctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := host.SendMessage(nctx, pluginsdk.NotifyMessageRequest{
		MType: "站点",
		Title: title,
		Text:  sb.String(),
	})
	if err != nil || res == nil || !res.Success {
		msg := "通知渠道未匹配或未启用"
		if err != nil {
			msg = err.Error()
		} else if res != nil && strings.TrimSpace(res.Message) != "" {
			msg = res.Message
		}
		pluginsdk.LogWarn("HDHavenSignIn 通知发送失败", map[string]any{"error": msg})
	}
}

func (p *Plugin) hasFeature(name string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.features == nil {
		return false
	}
	return p.features[strings.ToLower(strings.TrimSpace(name))]
}

func newRunID(now time.Time) string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err == nil {
		return strconv.FormatInt(now.Unix(), 10) + "-" + hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(now.UnixNano(), 10)
}

func triggerLabel(trigger string) string {
	switch trigger {
	case "scheduled":
		return "定时"
	case "manual":
		return "手动"
	case "retry":
		return "重试"
	case "once":
		return "保存后立即执行"
	default:
		return trigger
	}
}

func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "即将"
	}
	if d < time.Minute {
		return "不到 1 分钟"
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if m == 0 {
		return fmt.Sprintf("%d 小时", h)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", h, m)
}
