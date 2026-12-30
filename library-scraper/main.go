package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID          = "LibraryScraper"
	pluginName        = "媒体库刮削"
	pluginVersion     = "3.3.1"
	defaultCron       = "0 0 */7 * *"
	defaultAPIURL     = "http://127.0.0.1:3001"
	scrapeAPIEndpoint = "/api/v1/media/scrape/local"
	cronJobID         = "LibraryScraperJob"
	// defaultRunTimeout 与宿主对 /run 动作及定时任务的 10 分钟预算保持一致。
	defaultRunTimeout = 10 * time.Minute
	maxScrapeBody     = 1 << 20
	maxNFOFileBytes   = 256 << 10
)

// onceDelay 是一次性刮削的延迟（对齐上游 3 秒）；测试可缩短。
var onceDelay = 3 * time.Second

// Config 是插件的强类型配置。
//
// 说明：从宿主下一版本（main 94a9913，PR #579 / Issue #567）起，插件通过受控本地刮削桥
// HostClient.ScrapeLocalMedia 调用宿主（能力 media.scrape.local.v1，复用 storage:write 权限），
// 不再需要 api_url / api_token。api_url / api_token 仅保留为旧宿主（v1.0.17 及以前）回退使用。
type Config struct {
	Enabled      bool   `json:"enabled"`
	OnlyOnce     bool   `json:"onlyonce"`
	Cron         string `json:"cron"`
	Mode         string `json:"mode"`
	ScraperPaths string `json:"scraper_paths"`
	ExcludePaths string `json:"exclude_paths"`
	ErrHosts     string `json:"err_hosts"`
	APIURL       string `json:"api_url"`
	APIToken     string `json:"api_token"`
}

// hostAPI 抽象插件对宿主的最小依赖，便于测试注入。
type hostAPI interface {
	ConfigSave(ctx context.Context, cfg map[string]any) error
	ConvertMediaIdentity(ctx context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error)
	HasHostFeature(ctx context.Context, feature string) bool
	ScrapeLocalMedia(ctx context.Context, req pluginsdk.LocalMediaScrapeRequest) (*pluginsdk.LocalMediaScrapeResponse, error)
	ListTransferHistory(ctx context.Context, req pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error)
}

// Plugin 实现 pluginsdk.Plugin / UISchemaPlugin / CronPlugin / RuntimeStatusPlugin。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	running atomic.Bool

	// lifeMu/onceTimer/runCancel/stopped 对应上游 stop_service 的任务停止语义：Stop 取消待执行 once 与在途刮削。
	lifeMu    sync.Mutex
	onceTimer *time.Timer
	runCancel context.CancelFunc
	stopped   bool

	// convMu/convCache 缓存 NFO/历史非 TMDB 身份到 TMDB 的转换结果（0 表示失败，同样缓存）。
	convMu    sync.Mutex
	convCache map[string]int
}

func defaults() Config {
	return Config{Cron: defaultCron, APIURL: defaultAPIURL}
}

func (c Config) toMap() map[string]any {
	return map[string]any{
		"enabled":       c.Enabled,
		"onlyonce":      c.OnlyOnce,
		"cron":          c.Cron,
		"mode":          c.Mode,
		"scraper_paths": c.ScraperPaths,
		"exclude_paths": c.ExcludePaths,
		"err_hosts":     c.ErrHosts,
		"api_url":       c.APIURL,
		"api_token":     c.APIToken,
	}
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *Plugin) currentHost() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   "1.0.17",
		Description:      "定时对媒体库进行刮削，补齐缺失元数据和图片。优先经宿主受控本地刮削桥执行（media.scrape.local.v1，复用 storage:write），支持请求级 missing_only/force_all、整理历史季级剧集组沿用与单集 NFO；旧宿主回退 REST + API Token。",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins",
		Label:            "媒体库,刮削",
		Binary:           "libraryscraper",
		Permissions: []string{
			"config:read", "config:write", "kv:read", "kv:write", "metadata:read",
			"storage:write", "transfer:read",
		},
	}
}

// Init 适配 SDK 签名，实际逻辑在 initWithHost 中完成。
func (p *Plugin) Init(ctx context.Context, h *pluginsdk.HostClient, r pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	var api hostAPI
	if h != nil {
		api = h
	}
	return p.initWithHost(ctx, api, r)
}

func (p *Plugin) initWithHost(ctx context.Context, api hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg, warnings, err := parseConfig(defaults(), req.Config, false)
	if err != nil {
		// 非严格模式下理论上不会失败；仍保守回退默认配置。
		pluginsdk.LogWarn("LibraryScraper 配置解析失败，已回退默认配置", map[string]any{"error": err.Error()})
		cfg = defaults()
	}
	for _, w := range warnings {
		pluginsdk.LogWarn("LibraryScraper 配置项无效，已回退默认值", map[string]any{"warning": w})
	}

	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.mu.Unlock()

	// 宿主 §4.0：config_convergence 是插件回写配置后的收敛二次 Init，必须幂等：
	// 不重复消费 onlyonce、不重复 ConfigSave、不误取消/重排同轮已安排的一次性任务。
	// 旧宿主 reason 为空时保留原有行为。
	convergence := req.Reason == pluginsdk.InitReasonConfigConvergence
	p.lifeMu.Lock()
	p.stopped = false
	p.lifeMu.Unlock()
	onlyOnce := cfg.OnlyOnce
	if convergence {
		onlyOnce = false
		if cfg.OnlyOnce {
			pluginsdk.LogWarn("LibraryScraper 配置收敛 Init 忽略 onlyonce=true，避免重复执行", nil)
		}
	}

	if onlyOnce {
		next := cfg
		next.OnlyOnce = false
		saved := true
		if api != nil {
			saveCtx, cancel := ensureDeadline(ctx, 10*time.Second)
			err := api.ConfigSave(saveCtx, next.toMap())
			cancel()
			if err != nil {
				// 开关仍以持久化的 true 为准；不启动一次性任务，等待下次 Init 重试消费。
				saved = false
				pluginsdk.LogWarn("LibraryScraper 复位一次性开关失败", map[string]any{"error": err.Error()})
			}
		}
		if saved {
			p.mu.Lock()
			p.cfg = next
			p.mu.Unlock()
			p.scheduleOnce()
		}
	}

	cur := p.currentConfig()
	pluginsdk.LogInfo("LibraryScraper 插件初始化完成", map[string]any{
		"enabled": cur.Enabled, "only_once": onlyOnce, "cron": cur.Cron, "mode": cur.Mode,
		"init_reason": req.Reason, "convergence": convergence,
		"api_url": cur.APIURL, "api_token_configured": strings.TrimSpace(cur.APIToken) != "",
	})
	if !cur.Enabled {
		pluginsdk.LogInfo("LibraryScraper 当前为禁用状态", nil)
	}
	return &pluginsdk.InitResponse{OK: true, Enabled: cur.Enabled, CronJobs: p.cronJobsFor(cur)}, nil
}

// Stop 对齐上游 stop_service：取消待触发的一次性任务与正在执行的扫描/刮削循环。
func (p *Plugin) Stop(context.Context) error {
	p.lifeMu.Lock()
	p.stopped = true
	if p.onceTimer != nil {
		p.onceTimer.Stop()
		p.onceTimer = nil
	}
	if p.runCancel != nil {
		p.runCancel()
	}
	p.lifeMu.Unlock()
	return nil
}

// RuntimeStatus 向宿主心跳汇报启用态与动态 Cron。
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	cfg := p.currentConfig()
	return cfg.Enabled, nil, p.cronJobsFor(cfg)
}

func (p *Plugin) cronJobsFor(cfg Config) []pluginsdk.CronJobSpec {
	// Neo v1.0.15 起 CronJobs 为三态语义：非 nil 空切片=显式清空全部动态 cron。
	if !cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	expr := strings.TrimSpace(cfg.Cron)
	if expr == "" {
		expr = defaultCron
	}
	if err := pluginsdk.ValidateCronExpr(expr); err != nil {
		expr = defaultCron
	}
	return []pluginsdk.CronJobSpec{{
		ID:          cronJobID,
		Name:        "媒体库刮削",
		Expr:        expr,
		Action:      "/run",
		Description: "定时扫描配置目录并调用宿主本地刮削接口补齐元数据与图片",
	}}
}

// OnCron 处理宿主调度；真实刮削耗时较长，宿主已为定时任务提供 10 分钟预算。
func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != cronJobID {
		return nil
	}
	data, err := p.runLibraryScraper(ctx)
	if err != nil {
		pluginsdk.LogWarn("LibraryScraper 定时刮削失败", map[string]any{"error": err.Error()})
		return err
	}
	if okCount, failed := resultCounts(data); failed > 0 && okCount == 0 {
		return fmt.Errorf("LibraryScraper 定时刮削失败：%d 项全部失败", failed)
	}
	return nil
}

func (p *Plugin) UISchema(context.Context) (*pluginsdk.UISchema, error) {
	cfg := p.currentConfig()
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "V3 兼容配置页",
		RenderMode:    pluginsdk.RenderModeJSONSchema,
		HeaderActions: []pluginsdk.UIActionButton{
			{ID: "run", Label: "立即运行一次", Variant: "primary", Action: "/run", RefreshAfter: true},
			{ID: "scan", Label: "扫描目标", Action: "/scan", RefreshAfter: true},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "config",
				Label: "配置",
				Sections: []pluginsdk.UISection{
					{
						ID: "settings", Kind: pluginsdk.SectionKindForm, Title: "刮削设置", DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							{Key: "enabled", Label: "启用插件", Type: "boolean", Default: cfg.Enabled},
							{Key: "onlyonce", Label: "立即运行一次", Type: "boolean", Default: cfg.OnlyOnce},
							{Key: "mode", Label: "覆盖模式", Type: "select", Default: cfg.Mode, Help: "请求级覆盖模式（仅本次请求生效，不改宿主全局刮削设置）：默认仅补齐缺失 NFO/图片（missing_only）；选择「覆盖所有元数据和图片」时为 force_all",
								Options: []pluginsdk.UIOption{{Label: "不覆盖已有元数据（补齐缺失）", Value: ""}, {Label: "覆盖所有元数据和图片", Value: "force_all"}}},
							{Key: "cron", Label: "执行周期", Type: "text", Placeholder: "5位 Vixie cron，留空自动 0 0 */7 * *", Default: cfg.Cron, Help: "标准 5 段 Vixie Cron（分 时 日 月 周）；留空使用默认 0 0 */7 * *"},
							{Key: "scraper_paths", Label: "刮削路径", Type: "textarea", Help: "每一行一个目录；目录后可加 #电影 或 #电视剧", ColSpan: 2, Default: cfg.ScraperPaths},
							{Key: "exclude_paths", Label: "排除路径", Type: "textarea", Help: "每一行一个目录", ColSpan: 2, Default: cfg.ExcludePaths},
							{Key: "err_hosts", Label: "错误主机", Type: "textarea", ColSpan: 2, Default: cfg.ErrHosts, Help: "保留兼容字段，当前本地刮削调用不使用"},
							{Key: "api_url", Label: "宿主 API 地址（旧宿主回退）", Type: "text", ColSpan: 2, Default: cfg.APIURL, Placeholder: defaultAPIURL,
								Help: "仅当宿主未提供受控本地刮削桥（media.scrape.local.v1）时回退使用；Neo 默认 PORT=3001。新宿主无需配置"},
							{Key: "api_token", Label: "宿主 API Token（旧宿主回退）", Type: "password", ColSpan: 2, Default: "",
								Help: "仅旧宿主回退使用；宿主全局 API Token，用于 X-API-KEY 鉴权，留空保持已保存 Token 不变。宿主子进程不继承宿主 API_TOKEN 环境变量，旧宿主请在下方填写。新宿主通过 storage:write 授权桥执行，无需保存该凭据"},
						},
					},
					{ID: "results", Kind: pluginsdk.SectionKindAlert, Tone: "info", Title: "运行说明", Description: "支持宿主下一版本的受控本地刮削桥（media.scrape.local.v1，需授予 storage:write 权限）：按剧集根/季目录沿用整理历史中的季级剧集组，并为单集写入 NFO 与缩略图；读取整理历史剧集组需 transfer:read 权限。旧宿主自动回退 REST，需填写宿主 API 地址与 API Token。"},
				},
			},
		},
	}, nil
}

func (p *Plugin) HandleAction(ctx context.Context, r *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	pluginsdk.LogInfo("LibraryScraper 动作请求", map[string]any{"action": r.Action, "method": r.Method})
	switch r.Action {
	case "/config":
		if r.Method == http.MethodGet {
			return pluginsdk.OK(p.currentConfig().toMap())
		}
		var body map[string]any
		if err := r.DecodeJSON(&body); err != nil {
			return pluginsdk.Fail("配置解析失败: " + err.Error())
		}
		base := p.currentConfig()
		next, warnings, err := parseConfig(base, body, true)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		// password 字段留空或省略时保留已保存 Token，避免声明式表单未回显密码而误清空旧宿主回退凭据。
		if strings.TrimSpace(cfgString(body, "api_token", "")) == "" {
			next.APIToken = base.APIToken
		}
		for _, w := range warnings {
			pluginsdk.LogWarn("LibraryScraper 配置规范化提示", map[string]any{"warning": w})
		}
		runOnce := next.OnlyOnce
		next.OnlyOnce = false
		host := p.currentHost()
		if host != nil {
			saveCtx, cancel := ensureDeadline(ctx, 10*time.Second)
			err := host.ConfigSave(saveCtx, next.toMap())
			cancel()
			if err != nil {
				pluginsdk.LogError("LibraryScraper 保存配置失败", map[string]any{"error": err.Error()})
				return pluginsdk.Fail("配置保存失败: " + err.Error())
			}
		}
		p.mu.Lock()
		p.cfg = next
		p.mu.Unlock()
		if runOnce {
			p.scheduleOnce()
		}
		pluginsdk.LogInfo("LibraryScraper 配置已保存", map[string]any{
			"enabled": next.Enabled, "only_once": runOnce, "cron": next.Cron, "mode": next.Mode,
			"api_url": next.APIURL, "api_token_configured": strings.TrimSpace(next.APIToken) != "",
		})
		return pluginsdk.OK(next.toMap(), "配置已保存")
	case "/scan":
		items := p.scan()
		pluginsdk.LogInfo("LibraryScraper 扫描完成", map[string]any{"count": len(items)})
		return pluginsdk.OK(items)
	case "/run":
		data, err := p.runLibraryScraper(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		okCount, failCount := resultCounts(data)
		scanned, _ := data["scanned"].(int)
		skipped, _ := data["skipped_existing"].(int)
		msg := fmt.Sprintf("扫描完成：发现 %d 项，成功 %d，失败 %d", scanned, okCount, failCount)
		if skipped > 0 {
			msg += fmt.Sprintf("，跳过已完整刮削 %d 项", skipped)
		}
		if okCount == 0 && failCount > 0 {
			return pluginsdk.Fail(msg, data)
		}
		return pluginsdk.OK(data, msg)
	case "/status":
		cfg := p.currentConfig()
		bridge := p.hostSupportsFeature(ctx, pluginsdk.HostFeatureMediaScrapeLocal)
		return pluginsdk.OK(map[string]any{
			"enabled":              cfg.Enabled,
			"cron":                 cfg.Cron,
			"mode":                 cfg.Mode,
			"mode_effective":       effectiveScrapeMode(cfg),
			"paths":                cfg.ScraperPaths,
			"bridge_supported":     bridge,
			"api_url":              cfg.APIURL,
			"api_token_configured": strings.TrimSpace(cfg.APIToken) != "",
			"running":              p.running.Load(),
			"targets_configured":   len(splitLines(cfg.ScraperPaths)),
		})
	}
	return pluginsdk.Fail("未知操作")
}

// scheduleOnce 延迟执行一次性刮削；Init 的配置收敛轮（config_convergence）不会取消或重排它。
// 同一插件重复调度会替换尚未触发的旧 once 定时器（对应上游 init_plugin 先 stop_service 再重建调度）。
func (p *Plugin) scheduleOnce() {
	delay := onceDelay
	if delay < 0 {
		delay = 0
	}
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()
	if p.stopped {
		return
	}
	if p.onceTimer != nil {
		p.onceTimer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		p.lifeMu.Lock()
		if p.onceTimer == t {
			p.onceTimer = nil
		}
		stopped := p.stopped
		p.lifeMu.Unlock()
		if stopped {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), defaultRunTimeout)
		defer cancel()
		data, err := p.runLibraryScraper(ctx)
		if err != nil {
			pluginsdk.LogWarn("LibraryScraper 立即运行失败", map[string]any{"error": err.Error()})
			return
		}
		okCount, failCount := resultCounts(data)
		pluginsdk.LogInfo("LibraryScraper 立即运行完成", map[string]any{"ok": okCount, "failed": failCount})
	})
	p.onceTimer = t
}

// runLibraryScraper 串行执行一轮扫描与刮削（同一时刻只允许一个运行实例）。
// 优先使用宿主受控本地刮削桥；旧宿主未宣告 media.scrape.local.v1 时回退 REST + API Token。
func (p *Plugin) runLibraryScraper(ctx context.Context) (map[string]any, error) {
	if !p.running.CompareAndSwap(false, true) {
		return nil, errors.New("已有刮削任务正在运行，请稍后再试")
	}
	defer p.running.Store(false)

	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	runCancelCtx, cancelRun := context.WithCancel(baseCtx)
	p.lifeMu.Lock()
	p.runCancel = cancelRun
	stopped := p.stopped
	p.lifeMu.Unlock()
	defer cancelRun()
	if stopped {
		return nil, errors.New("插件已停止，刮削任务未启动")
	}
	ctx = runCancelCtx

	cfg := p.currentConfig()
	allItems := p.scanWithConfig(cfg)
	if len(allItems) == 0 {
		pluginsdk.LogInfo("LibraryScraper 未发现待刮削目标", map[string]any{"configured_paths": len(splitLines(cfg.ScraperPaths))})
		return map[string]any{
			"scanned": 0, "ok": 0, "failed": 0, "skipped_existing": 0,
			"items": []ScrapeItem{}, "results": []scrapeResult{},
			"last_run": time.Now().Format(time.RFC3339),
		}, nil
	}

	runCtx, cancel := ensureDeadline(ctx, defaultRunTimeout)
	defer cancel()

	items := allItems
	skippedExisting := 0
	useBridge := p.currentHost() != nil && p.hostSupportsFeature(runCtx, pluginsdk.HostFeatureMediaScrapeLocal)
	var results []scrapeResult
	if useBridge {
		items = p.applyEpisodeGroups(runCtx, items)
		items, skippedExisting = filterExistingEpisodeTargets(items, cfg.Mode)
		results = p.runScrapeBridge(runCtx, items)
	} else {
		apiURL, err := resolveAPIURL(cfg.APIURL)
		if err != nil {
			return nil, err
		}
		token := resolveAPIToken(cfg)
		if token == "" {
			return nil, errors.New("当前宿主未提供受控本地刮削桥（media.scrape.local.v1）且插件配置中未填写宿主 API Token：请在插件配置「宿主 API Token（旧宿主回退）」中填写全局 API Token（X-API-KEY）后重试；宿主拉起的插件子进程不继承宿主 API_TOKEN 环境变量")
		}
		results = p.runScrape(runCtx, items, apiURL, token)
	}

	okCount, failCount := 0, 0
	for _, res := range results {
		if res.OK {
			okCount++
		} else {
			failCount++
		}
	}
	pluginsdk.LogInfo("LibraryScraper 本轮刮削完成", map[string]any{
		"scanned": len(items), "ok": okCount, "failed": failCount,
		"skipped_existing": skippedExisting, "bridge": useBridge,
	})
	return map[string]any{
		"scanned": len(items), "ok": okCount, "failed": failCount,
		"skipped_existing": skippedExisting, "bridge": useBridge,
		"items": items, "results": results,
		"last_run": time.Now().Format(time.RFC3339),
	}, nil
}

func resultCounts(data map[string]any) (okCount, failCount int) {
	okCount, _ = data["ok"].(int)
	failCount, _ = data["failed"].(int)
	return okCount, failCount
}

// resolveAPIURL 归一化宿主 HTTP 基地址；空值回退 MP_PUBLIC_URL 环境变量（仅手动独立运行时可能注入）与 Neo 默认端口。
// 宿主通过 process.go 环境白名单拉起插件时不会传入 MP_PUBLIC_URL，回退地址默认 http://127.0.0.1:3001。
func resolveAPIURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		v = strings.TrimSpace(os.Getenv("MP_PUBLIC_URL"))
	}
	if v == "" {
		v = defaultAPIURL
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("宿主 API 地址无效：%q（需要 http(s)://host[:port]）", v)
	}
	return strings.TrimRight(strings.TrimSpace(v), "/"), nil
}

// resolveAPIToken 优先返回插件配置中的 api_token；环境变量 API_TOKEN 仅在插件脱离宿主手动运行时有效（宿主白名单不会下发）。
func resolveAPIToken(cfg Config) string {
	if v := strings.TrimSpace(cfg.APIToken); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("API_TOKEN"))
}

func cfgBool(m map[string]any, key string, cur bool) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return cur
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "on", "yes":
			return true
		case "false", "0", "off", "no":
			return false
		}
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	}
	return cur
}

func cfgString(m map[string]any, key, cur string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return cur
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// parseConfig 将宿主配置合并到 base（Init 用 defaults()，/config 用当前配置）。
// strict=false 时非法值回退默认并返回 warnings；strict=true 时返回错误拒绝保存。
func parseConfig(base Config, m map[string]any, strict bool) (Config, []string, error) {
	cfg := base
	var warnings []string
	if m == nil {
		m = map[string]any{}
	}
	cfg.Enabled = cfgBool(m, "enabled", cfg.Enabled)
	cfg.OnlyOnce = cfgBool(m, "onlyonce", cfg.OnlyOnce)
	if _, ok := m["cron"]; ok {
		cfg.Cron = strings.TrimSpace(cfgString(m, "cron", cfg.Cron))
	}
	if _, ok := m["mode"]; ok {
		cfg.Mode = strings.ToLower(strings.TrimSpace(cfgString(m, "mode", cfg.Mode)))
	}
	if _, ok := m["scraper_paths"]; ok {
		cfg.ScraperPaths = cfgString(m, "scraper_paths", cfg.ScraperPaths)
	}
	if _, ok := m["exclude_paths"]; ok {
		cfg.ExcludePaths = cfgString(m, "exclude_paths", cfg.ExcludePaths)
	}
	if _, ok := m["err_hosts"]; ok {
		cfg.ErrHosts = cfgString(m, "err_hosts", cfg.ErrHosts)
	}
	if _, ok := m["api_url"]; ok {
		cfg.APIURL = strings.TrimSpace(cfgString(m, "api_url", cfg.APIURL))
	}
	if _, ok := m["api_token"]; ok {
		cfg.APIToken = strings.TrimSpace(cfgString(m, "api_token", cfg.APIToken))
	}

	if cfg.Mode != "" && cfg.Mode != "force_all" {
		warnings = append(warnings, fmt.Sprintf("覆盖模式 %q 无效，已回退为空（不覆盖）", cfg.Mode))
		cfg.Mode = ""
	}
	if strings.TrimSpace(cfg.Cron) == "" {
		cfg.Cron = defaultCron
	} else if err := pluginsdk.ValidateCronExpr(cfg.Cron); err != nil {
		if strict {
			return cfg, warnings, fmt.Errorf("执行周期格式无效：%q（需要标准 5 段 Vixie cron 表达式）: %w", cfg.Cron, err)
		}
		warnings = append(warnings, fmt.Sprintf("执行周期 %q 无效，已回退默认 %s：%v", cfg.Cron, defaultCron, err))
		cfg.Cron = defaultCron
	}
	resolvedURL, uerr := resolveAPIURL(cfg.APIURL)
	if uerr != nil {
		if strict {
			return cfg, warnings, uerr
		}
		warnings = append(warnings, fmt.Sprintf("%v；已回退默认 %s", uerr, defaultAPIURL))
		resolvedURL = defaultAPIURL
	}
	cfg.APIURL = resolvedURL
	return cfg, warnings, nil
}

func main() {
	if err := pluginsdk.Serve(&Plugin{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
