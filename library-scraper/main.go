package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID          = "LibraryScraper"
	pluginName        = "媒体库刮削"
	pluginVersion     = "3.2.0"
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
// 说明：api_url / api_token 为宿主 v1.0.16+ 之后的必需运行参数。宿主
// 不再向插件进程注入 API_TOKEN / MP_PUBLIC_URL（子进程环境变量有最小白名单），
// 而本地刮削接口 /api/v1/media/scrape/local 需要管理员或全局 API_TOKEN 鉴权；
// 因此由管理员显式配置（或通过 API_TOKEN 环境变量提供 token，主要兼容测试/自建部署）。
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

// ScrapeItem 描述一个待刮削目标及其本地 NFO 身份（若存在）。
type ScrapeItem struct {
	Path        string `json:"path"`
	Type        string `json:"type"`
	TargetType  string `json:"target_type"`
	MediaSource string `json:"media_source,omitempty"`
	MediaID     string `json:"media_id,omitempty"`
}

// hostAPI 抽象插件对宿主的最小依赖，便于测试注入。
type hostAPI interface {
	ConfigSave(ctx context.Context, cfg map[string]any) error
	ConvertMediaIdentity(ctx context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error)
}

// Plugin 实现 pluginsdk.Plugin / UISchemaPlugin / CronPlugin / RuntimeStatusPlugin。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	running atomic.Bool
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

func (p *Plugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   "1.0.17",
		Description:      "定时对媒体库进行刮削，补齐缺失元数据和图片。",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins",
		Label:            "媒体库,刮削",
		Binary:           "libraryscraper",
		Permissions:      []string{"config:read", "config:write", "kv:read", "kv:write", "metadata:read"},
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

	onlyOnce := cfg.OnlyOnce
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
		"api_url": cur.APIURL, "api_token_configured": strings.TrimSpace(cur.APIToken) != "",
	})
	if !cur.Enabled {
		pluginsdk.LogInfo("LibraryScraper 当前为禁用状态", nil)
	}
	return &pluginsdk.InitResponse{OK: true, Enabled: cur.Enabled, CronJobs: p.cronJobsFor(cur)}, nil
}

func (p *Plugin) Stop(context.Context) error { return nil }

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
							{Key: "mode", Label: "覆盖模式", Type: "select", Default: cfg.Mode, Help: "上游 force_all 语义；当前宿主本地刮削按系统「刮削开关」三态策略执行，此字段保留兼容、暂不生效",
								Options: []pluginsdk.UIOption{{Label: "不覆盖已有元数据", Value: ""}, {Label: "覆盖所有元数据和图片", Value: "force_all"}}},
							{Key: "cron", Label: "执行周期", Type: "text", Placeholder: "5位 Vixie cron，留空自动 0 0 */7 * *", Default: cfg.Cron, Help: "标准 5 段 Vixie Cron（分 时 日 月 周）；留空使用默认 0 0 */7 * *"},
							{Key: "scraper_paths", Label: "刮削路径", Type: "textarea", Help: "每一行一个目录；目录后可加 #电影 或 #电视剧", ColSpan: 2, Default: cfg.ScraperPaths},
							{Key: "exclude_paths", Label: "排除路径", Type: "textarea", Help: "每一行一个目录", ColSpan: 2, Default: cfg.ExcludePaths},
							{Key: "err_hosts", Label: "错误主机", Type: "textarea", ColSpan: 2, Default: cfg.ErrHosts, Help: "保留兼容字段，当前本地刮削调用不使用"},
							{Key: "api_url", Label: "宿主 API 地址", Type: "text", ColSpan: 2, Default: cfg.APIURL, Placeholder: defaultAPIURL,
								Help: "宿主 HTTP 基地址（Neo 默认 PORT=3001）；用于调用 /api/v1/media/scrape/local。部署端口不同时请改为实际地址"},
							{Key: "api_token", Label: "宿主 API Token", Type: "password", ColSpan: 2, Default: "",
								Help: "宿主全局 API_TOKEN，用于 X-API-KEY 鉴权。宿主不会向插件注入该环境变量，通常需在此填写；留空时尝试读取 API_TOKEN 环境变量。Token 保存在插件配置中，请仅在受信管理员环境使用"},
						},
					},
					{ID: "results", Kind: pluginsdk.SectionKindAlert, Tone: "info", Title: "运行说明", Description: "刮削需调用宿主本地刮削接口：请先填写刮削路径、宿主 API 地址与 API Token；「扫描目标」仅本地扫描目录与分析 NFO，不访问宿主。"},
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
		for _, w := range warnings {
			pluginsdk.LogWarn("LibraryScraper 配置规范化提示", map[string]any{"warning": w})
		}
		runOnce := next.OnlyOnce
		next.OnlyOnce = false
		p.mu.RLock()
		host := p.host
		p.mu.RUnlock()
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
		msg := fmt.Sprintf("扫描完成：发现 %d 项，成功 %d，失败 %d", len(data["items"].([]ScrapeItem)), okCount, failCount)
		if okCount == 0 && failCount > 0 {
			return pluginsdk.Fail(msg, data)
		}
		return pluginsdk.OK(data, msg)
	case "/status":
		cfg := p.currentConfig()
		return pluginsdk.OK(map[string]any{
			"enabled":              cfg.Enabled,
			"cron":                 cfg.Cron,
			"paths":                cfg.ScraperPaths,
			"api_url":              cfg.APIURL,
			"api_token_configured": strings.TrimSpace(cfg.APIToken) != "" || strings.TrimSpace(os.Getenv("API_TOKEN")) != "",
			"running":              p.running.Load(),
			"targets_configured":   len(splitLines(cfg.ScraperPaths)),
		})
	}
	return pluginsdk.Fail("未知操作")
}

// scheduleOnce 延迟执行一次性刮削；不因宿主补发第二次收敛 Init 而取消（与其它插件 1.1.1 语义一致）。
func (p *Plugin) scheduleOnce() {
	go func() {
		if onceDelay > 0 {
			time.Sleep(onceDelay)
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
	}()
}

// runLibraryScraper 串行执行一轮扫描与刮削（同一时刻只允许一个运行实例）。
func (p *Plugin) runLibraryScraper(ctx context.Context) (map[string]any, error) {
	if !p.running.CompareAndSwap(false, true) {
		return nil, errors.New("已有刮削任务正在运行，请稍后再试")
	}
	defer p.running.Store(false)

	cfg := p.currentConfig()
	items := p.scanWithConfig(cfg)
	if len(items) == 0 {
		pluginsdk.LogInfo("LibraryScraper 未发现待刮削目标", map[string]any{"configured_paths": len(splitLines(cfg.ScraperPaths))})
		return map[string]any{
			"scanned": 0, "ok": 0, "failed": 0,
			"items": []ScrapeItem{}, "results": []scrapeResult{},
			"last_run": time.Now().Format(time.RFC3339),
		}, nil
	}
	apiURL, err := resolveAPIURL(cfg.APIURL)
	if err != nil {
		return nil, err
	}
	token := resolveAPIToken(cfg)
	if token == "" {
		return nil, errors.New("未配置宿主 API Token：请在插件配置填写宿主 API Token（X-API-KEY），或设置 API_TOKEN 环境变量后再运行刮削")
	}

	runCtx, cancel := ensureDeadline(ctx, defaultRunTimeout)
	defer cancel()
	results := p.runScrape(runCtx, items, apiURL, token)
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
	})
	return map[string]any{
		"scanned": len(items), "ok": okCount, "failed": failCount,
		"items": items, "results": results,
		"last_run": time.Now().Format(time.RFC3339),
	}, nil
}

func resultCounts(data map[string]any) (okCount, failCount int) {
	okCount, _ = data["ok"].(int)
	failCount, _ = data["failed"].(int)
	return okCount, failCount
}

func (p *Plugin) scan() []ScrapeItem { return p.scanWithConfig(p.currentConfig()) }

func (p *Plugin) scanWithConfig(cfg Config) []ScrapeItem {
	ex := splitLines(cfg.ExcludePaths)
	var out []ScrapeItem
	seen := map[string]bool{}
	for _, line := range splitLines(cfg.ScraperPaths) {
		path := line
		mtype := ""
		if i := strings.LastIndex(line, "#"); i > 0 {
			mtype = strings.TrimSpace(line[i+1:])
			path = strings.TrimSpace(line[:i])
		}
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			pluginsdk.LogWarn("LibraryScraper 配置的刮削路径不可访问", map[string]any{"path": path, "error": err.Error()})
			continue
		}
		walkErr := filepath.WalkDir(path, func(full string, d fs.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			if isExcluded(full, ex) || isTrickplay(full) {
				return nil
			}
			if !isMedia(full) {
				return nil
			}
			m := detectType(full, path, mtype)
			if m == "" {
				return nil
			}
			target := targetPath(full, path, m)
			key := target + "|" + m
			if seen[key] {
				return nil
			}
			seen[key] = true
			src, id := nfoIdentityForTarget(target, m)
			out = append(out, ScrapeItem{
				Path: target, Type: m, TargetType: targetType(full, path, m),
				MediaSource: src, MediaID: id,
			})
			return nil
		})
		if walkErr != nil {
			pluginsdk.LogWarn("LibraryScraper 扫描目录失败", map[string]any{"path": path, "error": walkErr.Error()})
		}
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	for _, v := range strings.Split(s, "\n") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func isExcluded(full string, ex []string) bool {
	for _, e := range ex {
		if e != "" && (full == e || strings.HasPrefix(full, e+string(os.PathSeparator))) {
			return true
		}
	}
	return false
}

func isTrickplay(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.HasSuffix(strings.ToLower(part), ".trickplay") {
			return true
		}
	}
	return false
}

func isMedia(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".wmv", ".ts", ".m2ts", ".rmvb", ".flv", ".webm", ".iso":
		return true
	}
	return false
}

func detectType(path, root, forced string) string {
	switch strings.ToLower(strings.TrimSpace(forced)) {
	case "电影", "movie":
		return "电影"
	case "电视剧", "tv":
		return "电视剧"
	}
	slash := filepath.ToSlash(path)
	if strings.Contains(slash, "电视剧") || strings.Contains(slash, "TV") {
		return "电视剧"
	}
	if strings.Contains(slash, "电影") || strings.Contains(slash, "Movie") {
		return "电影"
	}
	return "电影"
}

func targetPath(path, root, m string) string {
	b := filepath.Base(path)
	l := strings.ToLower(b)
	if m == "电视剧" && (strings.Contains(l, "s0") || strings.Contains(l, "e0") || strings.Contains(l, "第")) {
		p := filepath.Dir(path)
		if strings.Contains(strings.ToLower(filepath.Base(p)), "season") || strings.Contains(strings.ToLower(filepath.Base(p)), "s0") {
			return filepath.Dir(p)
		}
		return p
	}
	return filepath.Dir(path)
}

func targetType(path, root, m string) string {
	return "dir"
}

type scrapeResult struct {
	Path     string `json:"path"`
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
	Response string `json:"response,omitempty"`
}

// scrapeRequestBody 对齐宿主 POST /api/v1/media/scrape/local 的请求字段。
type scrapeRequestBody struct {
	Path        string `json:"path"`
	TypeName    string `json:"type_name,omitempty"`
	MediaSource string `json:"media_source,omitempty"`
	MediaID     string `json:"media_id,omitempty"`
	TMDBID      int    `json:"tmdbid,omitempty"`
}

// scrapeEnvelope 是宿主 APIResponse 的最小投影。
type scrapeEnvelope struct {
	Success *bool           `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (p *Plugin) runScrape(ctx context.Context, items []ScrapeItem, apiURL, token string) []scrapeResult {
	out := make([]scrapeResult, 0, len(items))
	client := &http.Client{}
	endpoint := strings.TrimRight(apiURL, "/") + scrapeAPIEndpoint
	for _, it := range items {
		res := scrapeResult{Path: it.Path}
		body := p.buildScrapeBody(ctx, it)
		raw, merr := json.Marshal(body)
		if merr != nil {
			res.Message = "构造刮削请求失败: " + merr.Error()
			out = append(out, res)
			continue
		}
		reqCtx, cancel := ensureDeadline(ctx, defaultRunTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			cancel()
			res.Message = err.Error()
			out = append(out, res)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("X-API-KEY", token)
		}
		resp, derr := client.Do(req)
		cancel()
		if derr != nil {
			res.Message = derr.Error()
			pluginsdk.LogWarn("LibraryScraper 刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		rawBody, rerr := io.ReadAll(io.LimitReader(resp.Body, maxScrapeBody))
		_ = resp.Body.Close()
		if rerr != nil {
			res.Message = "读取宿主响应失败: " + rerr.Error()
			pluginsdk.LogWarn("LibraryScraper 刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		res.Response = truncateText(strings.TrimSpace(string(rawBody)), 4096)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			res.Message = fmt.Sprintf("宿主返回 HTTP %d: %s", resp.StatusCode, truncateText(res.Response, 300))
			pluginsdk.LogWarn("LibraryScraper 刮削目标失败", map[string]any{"path": it.Path, "status": resp.StatusCode, "message": res.Message})
			out = append(out, res)
			continue
		}
		var env scrapeEnvelope
		if uerr := json.Unmarshal(rawBody, &env); uerr != nil {
			res.Message = "宿主响应不是有效 JSON: " + truncateText(string(rawBody), 200)
			pluginsdk.LogWarn("LibraryScraper 刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		if env.Success != nil && !*env.Success {
			res.Message = env.Message
			if res.Message == "" {
				res.Message = "宿主刮削失败（未返回原因）"
			}
			pluginsdk.LogWarn("LibraryScraper 刮削目标失败", map[string]any{"path": it.Path, "message": res.Message})
			out = append(out, res)
			continue
		}
		res.OK = true
		res.Message = env.Message
		pluginsdk.LogInfo("LibraryScraper 刮削目标完成", map[string]any{
			"path": it.Path, "type": it.Type, "media_source": body.MediaSource, "media_id": body.MediaID, "ok": true,
		})
		out = append(out, res)
	}
	return out
}

// buildScrapeBody 将本地 NFO 身份映射为宿主刮削请求。
//
// 宿主本地刮削接口支持 tmdb（tmdbid 或 media_source=themoviedb）、douban、bangumi、
// anilist；IMDb/TVDB 通过 v1.0.17 的 ConvertMediaIdentity 跨源转换为 TMDB 后提交；
// 转换失败/未命中时回退不显式传身份（由宿主按路径识别），并记录 WARN 避免静默误刮。
func (p *Plugin) buildScrapeBody(ctx context.Context, it ScrapeItem) scrapeRequestBody {
	body := scrapeRequestBody{Path: it.Path, TypeName: mapTypeName(it.Type)}
	src := normalizeSource(it.MediaSource)
	mid := strings.TrimSpace(it.MediaID)
	if src == "" || mid == "" {
		return body
	}
	switch src {
	case "tmdb":
		if n, err := strconv.Atoi(mid); err == nil && n > 0 {
			body.TMDBID = n
			body.MediaSource = "themoviedb"
			body.MediaID = strconv.Itoa(n)
		}
	case "douban", "bangumi", "anilist":
		if n, err := strconv.Atoi(mid); err == nil && n > 0 {
			body.MediaSource = src
			body.MediaID = strconv.Itoa(n)
		}
	case "imdb", "tvdb":
		if p.host == nil {
			pluginsdk.LogWarn("LibraryScraper 缺少宿主桥，无法转换 NFO 身份，回退路径识别", map[string]any{"path": it.Path, "source": src})
			return body
		}
		convCtx, cancel := ensureDeadline(ctx, 35*time.Second)
		cand, err := p.host.ConvertMediaIdentity(convCtx, pluginsdk.MediaIdentityConvertRequest{
			Source:  src,
			MediaID: mid,
			Type:    it.Type,
		})
		cancel()
		if err != nil {
			pluginsdk.LogWarn("LibraryScraper NFO 身份转换失败，回退路径识别", map[string]any{"path": it.Path, "source": src, "error": err.Error()})
			return body
		}
		if cand == nil || cand.TMDBID <= 0 {
			pluginsdk.LogWarn("LibraryScraper NFO 身份转换未命中，回退路径识别", map[string]any{"path": it.Path, "source": src, "media_id": mid})
			return body
		}
		body.TMDBID = cand.TMDBID
		body.MediaSource = "themoviedb"
		body.MediaID = strconv.Itoa(cand.TMDBID)
	}
	return body
}

func mapTypeName(t string) string {
	if t == "电视剧" {
		return "tv"
	}
	return "movie"
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// nfoIdentityForTarget 读取目标目录 NFO 的身份。
func nfoIdentityForTarget(target, mtype string) (string, string) {
	info, err := os.Stat(target)
	if err != nil {
		return "", ""
	}
	if !info.IsDir() {
		return parseNFOIdentity(strings.TrimSuffix(target, filepath.Ext(target)) + ".nfo")
	}
	var candidates []string
	if mtype == "电视剧" {
		candidates = []string{filepath.Join(target, "tvshow.nfo")}
	} else {
		candidates = []string{
			filepath.Join(target, "movie.nfo"),
			filepath.Join(target, filepath.Base(target)+".nfo"),
		}
	}
	for _, c := range candidates {
		if src, id := parseNFOIdentity(c); src != "" && id != "" {
			return src, id
		}
	}
	return "", ""
}

type nfoUniqueID struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type nfoIdentityDoc struct {
	UniqueIDs []nfoUniqueID `xml:"uniqueid"`
	TMDBID    string        `xml:"tmdbid"`
	IMDBID    string        `xml:"imdbid"`
	TVDBID    string        `xml:"tvdbid"`
	DoubanID  string        `xml:"doubanid"`
	BangumiID string        `xml:"bangumiid"`
	AniListID string        `xml:"anilistid"`
}

// parseNFOIdentity 从 NFO 读取可识别的媒体身份，返回规范化 source（tmdb/imdb/tvdb/douban/bangumi/anilist）与 ID。
func parseNFOIdentity(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxNFOFileBytes))
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return "", ""
	}
	var doc nfoIdentityDoc
	if xml.Unmarshal(data, &doc) != nil {
		return "", ""
	}
	order := []string{"tmdb", "imdb", "tvdb", "douban", "bangumi", "anilist"}
	found := map[string]string{}
	for _, u := range doc.UniqueIDs {
		src, id := normalizeNFOIdentity(u.Type, u.Value)
		if src != "" && found[src] == "" {
			found[src] = id
		}
	}
	legacy := map[string]string{
		"tmdb": doc.TMDBID, "imdb": doc.IMDBID, "tvdb": doc.TVDBID,
		"douban": doc.DoubanID, "bangumi": doc.BangumiID, "anilist": doc.AniListID,
	}
	for _, src := range order {
		if found[src] == "" {
			if _, id := normalizeNFOIdentity(src, legacy[src]); id != "" {
				found[src] = id
			}
		}
	}
	for _, src := range order {
		if id := found[src]; id != "" {
			return src, id
		}
	}
	return "", ""
}

func normalizeSource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tmdb", "themoviedb", "tmdb_id", "themoviedb_id":
		return "tmdb"
	case "imdb", "imdb_id", "imdbid":
		return "imdb"
	case "tvdb", "tvdb_id", "tvdbid":
		return "tvdb"
	case "douban", "douban_id", "doubanid":
		return "douban"
	case "bangumi", "bangumi_id", "bangumiid":
		return "bangumi"
	case "anilist", "anilist_id", "anilistid":
		return "anilist"
	}
	return ""
}

func normalizeNFOIdentity(rawSource, rawID string) (string, string) {
	src := normalizeSource(rawSource)
	id := strings.TrimSpace(rawID)
	if src == "" || id == "" {
		return "", ""
	}
	if src == "imdb" {
		norm, ok := normalizeIMDBID(id)
		if !ok {
			return "", ""
		}
		return src, norm
	}
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return "", ""
	}
	return src, strconv.Itoa(n)
}

func normalizeIMDBID(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "tt") {
		digits := s[2:]
		if digits == "" {
			return "", false
		}
		for _, r := range digits {
			if r < '0' || r > '9' {
				return "", false
			}
		}
		return "tt" + digits, true
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return "tt" + s, true
}

// resolveAPIURL 归一化宿主 HTTP 基地址；空值回退 MP_PUBLIC_URL 环境变量与 Neo 默认端口。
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

func resolveAPIToken(cfg Config) string {
	if v := strings.TrimSpace(cfg.APIToken); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("API_TOKEN"))
}

func ensureDeadline(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

func truncateText(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "…"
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
