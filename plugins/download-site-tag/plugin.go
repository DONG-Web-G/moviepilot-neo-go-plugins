package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
)

// Plugin 是 DownloadSiteTag 的插件实例。
type Plugin struct {
	mu   sync.RWMutex
	cfg  Config
	host hostAPI

	// 生命周期：Stop 时取消在途事件/定时器扫描。
	lifeMu          sync.Mutex
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc

	// 运行串行化。
	runMu   sync.Mutex // _complemented_history
	saveMu  sync.Mutex // saveConfig
	eventMu sync.Mutex // download.added 事件串行

	// 固定间隔模式（上游 interval=固定间隔）在插件进程内按真正 interval 语义触发；
	// 宿主 cron 仅支持 5 段 cron，无法表达任意 N 分钟/小时。
	timerMu     sync.Mutex
	timerCancel chan struct{}

	// MediaTitleCacheV2。
	cacheMu          sync.Mutex
	titleCache       map[string]any
	titleCacheLoaded bool

	// 未使用标签清理（宿主缺口降级 + 未来可选扩展）的基线/告警状态。
	delMu       sync.Mutex
	delSeen     map[string]map[string]struct{}
	delWarnOnce sync.Once

	// 测试可注入。
	onlyOnceDelay time.Duration

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

// NewPlugin 构造插件实例（等价上游类默认属性）。
func NewPlugin() *Plugin {
	ctx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		cfg:             defaultConfig(),
		lifecycleCtx:    ctx,
		lifecycleCancel: cancel,
		titleCache:      map[string]any{},
		delSeen:         map[string]map[string]struct{}{},
		onlyOnceDelay:   3 * time.Second,
	}
}

func builtinManifest() pluginsdk.Manifest {
	m := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   minCoreVer,
		Description:      pluginDesc,
		Author:           pluginAuthor,
		AuthorURL:        authorURL,
		Label:            "下载,标签,分类,站点,做种,PT",
		Order:            52,
		AuthLevel:        1,
		Binary:           pluginBinary,
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermDownloaderRead,
			pluginsdk.PermDownloaderWrite,
			pluginsdk.PermSiteRead,
			pluginsdk.PermMetadataRead,
			pluginsdk.PermMediaRecognize,
			pluginsdk.PermUIESM,
		},
		Events: []string{pluginsdk.EventDownloadAdded},
		UI:     pluginsdk.UISpec{Mode: pluginsdk.RenderModeHybrid, IframeEntry: "ui/index.html", MountProtocol: pluginsdk.MountProtocolIframe},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      4,
			MaxConcurrency: 4,
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 128},
		CronJobs: []pluginsdk.CronJobSpec{
			{ID: jobIDDeleteUnusedTag, Name: taskNameDeleteUnusedTag, Expr: cleanupCronExpr, Action: "/cleanup", Description: "每 5 分钟检查 qBittorrent 标签清册并清理未被任何种子使用的标签（宿主缺口见 Issue #533）"},
			{ID: jobIDDownloadSiteTag, Name: taskNameDownloadSiteTag, Expr: defaultIntervalCron, Action: "/run", Description: "按计划任务补全下载历史缺失的站点标签、剧名标签与分类"},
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

// ==================== 配置/宿主访问辅助 ====================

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

func (p *Plugin) currentConfigAndHost() (Config, hostAPI) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg, p.host
}

func (p *Plugin) ensureLifecycle() context.Context {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()
	if p.lifecycleCtx == nil || p.lifecycleCtx.Err() != nil {
		p.lifecycleCtx, p.lifecycleCancel = context.WithCancel(context.Background())
	}
	return p.lifecycleCtx
}

func (p *Plugin) lifecycleContext() context.Context {
	p.lifeMu.Lock()
	defer p.lifeMu.Unlock()
	if p.lifecycleCtx == nil {
		p.lifecycleCtx, p.lifecycleCancel = context.WithCancel(context.Background())
	}
	return p.lifecycleCtx
}

// ==================== 生命周期 ====================

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	var api hostAPI
	if host != nil {
		api = host
	}
	return p.initWithHost(ctx, api, req)
}

func (p *Plugin) initWithHost(ctx context.Context, api hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p.ensureLifecycle()

	// 读取配置：base 为上游默认值；config 缺 tracker_mappings_str 时首次植入默认文本（上游兼容迁移）。
	rawConfig := req.Config
	cfg, trackerMappingsPresent := applyConfigMap(defaultConfig(), rawConfig)
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false
	dirty := onlyOnce
	if len(rawConfig) > 0 && !trackerMappingsPresent {
		cfg.TrackerMappingsStr = trackerMappingsDefault
		dirty = true
	}
	// 初始化时重置未使用标签任务的 RID 基线（对应上游 init_plugin 重置 _del_tags_task_rid）。
	p.resetUnusedTagBaseline()

	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.mu.Unlock()

	if api != nil && dirty {
		if err := api.ConfigSave(ctx, configToMap(cfg)); err != nil {
			// 上游 update_config 不抛出；这里记录告警，不阻塞插件启动。
			pluginsdk.LogWarn(logTag+"初始化时保存配置失败: "+err.Error(), nil)
		}
	}

	// 停止旧调度并按当前配置启动（上游 init_plugin 会先 stop_service 再重新登记任务）。
	p.restartFixedIntervalScheduler()
	if cfg.EnabledDelTags && api != nil {
		// 上游在 init_plugin 中会同步调用一次 _task_del_unused_tags；这里异步执行避免阻塞 Init 响应。
		go func() {
			runCtx, cancel := context.WithTimeout(p.lifecycleContext(), 2*time.Minute)
			defer cancel()
			p.taskDelUnusedTags(runCtx)
		}()
	}
	if onlyOnce {
		p.scheduleOnlyOnceRun()
	}

	pluginsdk.LogInfo(logTag+"插件初始化完成", map[string]any{
		"enabled":          cfg.Enabled,
		"downloaders":      len(cfg.Downloaders),
		"interval":         cfg.Interval,
		"interval_time":    cfg.IntervalTime,
		"interval_unit":    cfg.IntervalUnit,
		"enabled_del_tags": cfg.EnabledDelTags,
		"only_once":        onlyOnce,
	})
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    cfg.Enabled,
		SidebarNav: p.Manifest().SidebarNav,
		CronJobs:   p.cronJobs(),
	}, nil
}

// Stop 对应上游 stop_service + 进程退出：停止固定间隔定时器并取消在途任务上下文。
func (p *Plugin) Stop(context.Context) error {
	p.stopFixedIntervalScheduler()
	p.lifeMu.Lock()
	cancel := p.lifecycleCancel
	p.lifeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	pluginsdk.LogInfo(logTag+"插件已停止", nil)
	return nil
}

// RuntimeStatus 向宿主心跳汇报启用态、侧栏与动态 Cron（三态：禁用时返回非 nil 空切片清空动态 cron）。
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	cfg := p.currentConfig()
	// 上游 get_page() 返回 None，没有详情页/侧栏入口。
	return cfg.Enabled, p.Manifest().SidebarNav, p.cronJobs()
}

// OnCron 处理宿主动态 cron（按 job ID 精确派发）。
func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch jobID {
	case jobIDDeleteUnusedTag, "/cleanup":
		if !cfg.EnabledDelTags {
			return nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		p.taskDelUnusedTags(ctx)
		return nil
	case jobIDDownloadSiteTag, "/run":
		// 仅计划任务模式由宿主 cron 触发；固定间隔由进程内定时器触发，禁用了主任务。
		if cfg.Interval != "计划任务" {
			return nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		return p.runComplementedHistory(ctx)
	default:
		return nil
	}
}

// cronJobs 按配置生成宿主动态 cron：
//   - enabled_del_tags：每 5 分钟清理未使用标签（上游 interval=5 分钟）；
//   - interval=计划任务：按 interval_cron 执行补全；
//   - 固定间隔：由插件进程内定时器执行（宿主 cron 无法表达任意间隔），不注册主 cron；
//   - 禁用/未知间隔：不注册主 cron。
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	jobs := make([]pluginsdk.CronJobSpec, 0, 2)
	if cfg.EnabledDelTags {
		jobs = append(jobs, pluginsdk.CronJobSpec{
			ID:          jobIDDeleteUnusedTag,
			Name:        taskNameDeleteUnusedTag,
			Expr:        cleanupCronExpr,
			Action:      "/cleanup",
			Description: "每 5 分钟检查 qBittorrent 标签清册并清理未被任何种子使用的标签（宿主缺口见 Issue #533）",
		})
	}
	if cfg.Interval == "计划任务" {
		expr := strings.TrimSpace(cfg.IntervalCron)
		if expr != "" {
			jobs = append(jobs, pluginsdk.CronJobSpec{
				ID:          jobIDDownloadSiteTag,
				Name:        taskNameDownloadSiteTag,
				Expr:        expr,
				Action:      "/run",
				Description: "按计划任务补全下载历史缺失的站点标签、剧名标签与分类",
			})
		}
	}
	return jobs
}

func (p *Plugin) resetUnusedTagBaseline() {
	p.delMu.Lock()
	p.delSeen = map[string]map[string]struct{}{}
	p.delMu.Unlock()
}

// scheduleOnlyOnceRun 对应上游 onlyonce：延迟 3 秒后执行一次补全历史任务。
func (p *Plugin) scheduleOnlyOnceRun() {
	if p.currentHost() == nil {
		return
	}
	delay := p.onlyOnceDelay
	if delay <= 0 {
		delay = 3 * time.Second
	}
	lifecycle := p.lifecycleContext()
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-lifecycle.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(lifecycle, 30*time.Minute)
		defer cancel()
		_ = p.runComplementedHistory(runCtx)
	}()
}

// ==================== 固定间隔调度 ====================

// intervalDuration 计算上游“固定间隔”模式的实际间隔：
//   - 单位=小时：直接按小时；<=0 时上游 APScheduler 会拒绝，本插件告警并跳过；
//   - 其它单位（含“分钟”）：不足 5 分钟按 5 分钟并记录上游同款日志。
func intervalDuration(cfg Config) (duration time.Duration, valid bool, clamped bool) {
	if cfg.IntervalUnit == "小时" {
		if cfg.IntervalTime <= 0 {
			return 0, false, false
		}
		return time.Duration(cfg.IntervalTime) * time.Hour, true, false
	}
	minutes := cfg.IntervalTime
	if minutes < minFixedIntervalMinutes {
		minutes = minFixedIntervalMinutes
		clamped = true
	}
	return time.Duration(minutes) * time.Minute, true, clamped
}

func (p *Plugin) stopFixedIntervalScheduler() {
	p.timerMu.Lock()
	if p.timerCancel != nil {
		close(p.timerCancel)
		p.timerCancel = nil
	}
	p.timerMu.Unlock()
}

// restartFixedIntervalScheduler 按当前配置重置固定间隔定时器（首次等待一个完整间隔，与 APScheduler interval 一致）。
func (p *Plugin) restartFixedIntervalScheduler() {
	p.stopFixedIntervalScheduler()
	cfg := p.currentConfig()
	if !cfg.Enabled || cfg.Interval != "固定间隔" {
		return
	}
	duration, valid, clamped := intervalDuration(cfg)
	if !valid {
		pluginsdk.LogWarn(logTag+"固定间隔设置无效（小时数必须大于 0），未启动定时任务", map[string]any{
			"interval_time": cfg.IntervalTime,
			"interval_unit": cfg.IntervalUnit,
		})
		return
	}
	// 与上游 get_service 相同文案：分钟不足 5 时钳制并记录。
	if clamped {
		pluginsdk.LogInfo(logTag+"启动定时服务: 最小不少于5分钟, 防止执行间隔太短任务冲突", nil)
	}
	cancel := make(chan struct{})
	p.timerMu.Lock()
	p.timerCancel = cancel
	p.timerMu.Unlock()
	lifecycle := p.lifecycleContext()
	go func() {
		for {
			timer := time.NewTimer(duration)
			select {
			case <-lifecycle.Done():
				timer.Stop()
				return
			case <-cancel:
				timer.Stop()
				return
			case <-timer.C:
			}
			runCtx, runCancel := context.WithTimeout(lifecycle, 30*time.Minute)
			_ = p.runComplementedHistory(runCtx)
			runCancel()
			if lifecycle.Err() != nil {
				return
			}
			select {
			case <-cancel:
				return
			default:
			}
		}
	}()
}

// ==================== 配置保存 ====================

// saveConfig 合并保存 iframe/动作提交的部分配置（只覆盖出现的键），持久化到宿主后生效。
// onlyonce 在持久化前复位，避免运行未完成时重启造成 onlyonce 永久为 true；为 true 时异步执行一次。
func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	if body == nil {
		return fmt.Errorf("配置不能为空")
	}
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}

	oldCfg, api := p.currentConfigAndHost()
	newCfg, _ := applyConfigMap(oldCfg, body)
	onlyOnce := newCfg.OnlyOnce
	newCfg.OnlyOnce = false

	// 先更新内存配置再持久化：宿主在 /host/v1/config 返回后可能立即拉取 /_internal/health，
	// 必须在同步运行态之前让 RuntimeStatus/cronJobs 看到新配置；失败则回滚。
	p.mu.Lock()
	p.cfg = newCfg
	p.mu.Unlock()
	if api != nil {
		if err := api.ConfigSave(ctx, configToMap(newCfg)); err != nil {
			p.mu.Lock()
			p.cfg = oldCfg
			p.mu.Unlock()
			return err
		}
	}

	// 重新安排定时/一次性/标签清理基线（等价上游配置保存后重新 init_plugin 的安排）。
	p.restartFixedIntervalScheduler()
	if newCfg.EnabledDelTags {
		p.resetUnusedTagBaseline()
		if api != nil {
			go func() {
				runCtx, cancel := context.WithTimeout(p.lifecycleContext(), 2*time.Minute)
				defer cancel()
				p.taskDelUnusedTags(runCtx)
			}()
		}
	}
	if onlyOnce {
		p.scheduleOnlyOnceRun()
	}
	pluginsdk.LogInfo(logTag+"配置已保存", map[string]any{
		"enabled":          newCfg.Enabled,
		"downloaders":      len(newCfg.Downloaders),
		"interval":         newCfg.Interval,
		"interval_time":    newCfg.IntervalTime,
		"interval_unit":    newCfg.IntervalUnit,
		"enabled_del_tags": newCfg.EnabledDelTags,
		"only_once":        onlyOnce,
	})
	return nil
}

// ==================== iframe / 动作接口 ====================

func (p *Plugin) downloaderOptions(ctx context.Context) []string {
	api := p.currentHost()
	if api == nil {
		return []string{}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	opts, err := api.GetMetadataOptions(cctx)
	if err != nil {
		pluginsdk.LogWarn(logTag+"获取下载器选项失败: "+err.Error(), nil)
		return []string{}
	}
	if opts == nil {
		return []string{}
	}
	return uniqueNonEmpty(opts.Downloaders...)
}

func (p *Plugin) panelState(ctx context.Context) map[string]any {
	return map[string]any{
		"plugin_id":   pluginID,
		"name":        pluginName,
		"version":     pluginVersion,
		"config":      configToMap(p.currentConfig()),
		"downloaders": p.downloaderOptions(ctx),
	}
}

// HandleAction 实现插件动作（供宿主 API/调试使用；与上游 get_api=None 不冲突，UI 走 HTTP proxy）。
func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	switch req.Action {
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			if len(req.Body) == 0 {
				return pluginsdk.Fail("请求体为空")
			}
			var body map[string]any
			if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
				return pluginsdk.Fail("无效 JSON")
			}
			if err := p.saveConfig(context.WithoutCancel(ctx), body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			return pluginsdk.OK(configToMap(p.currentConfig()), "配置已保存并生效")
		}
		return pluginsdk.OK(configToMap(p.currentConfig()))
	case "/state":
		return pluginsdk.OK(p.panelState(ctx))
	case "/options":
		return pluginsdk.OK(map[string]any{"downloaders": p.downloaderOptions(ctx)})
	case "/ping":
		return pluginsdk.OK(map[string]any{"pong": true, "version": pluginVersion}, "ok")
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

// ServeProxyHTTP 处理宿主 http_proxy 透传的 iframe 请求（路径已剥离 /_proxy 前缀）。
func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		writeProxyJSON(w, http.StatusOK, true, "ok", map[string]any{"pong": true, "version": pluginVersion})
	case clean == "/state" && r.Method == http.MethodGet:
		writeProxyJSON(w, http.StatusOK, true, "ok", p.panelState(r.Context()))
	case clean == "/options" && r.Method == http.MethodGet:
		writeProxyJSON(w, http.StatusOK, true, "ok", map[string]any{"downloaders": p.downloaderOptions(r.Context())})
	case clean == "/config" && r.Method == http.MethodGet:
		writeProxyJSON(w, http.StatusOK, true, "ok", configToMap(p.currentConfig()))
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := decodeProxyBody(r, &body); err != nil {
			writeProxyJSON(w, http.StatusBadRequest, false, err.Error(), nil)
			return
		}
		if err := p.saveConfig(context.WithoutCancel(r.Context()), body); err != nil {
			writeProxyJSON(w, http.StatusBadRequest, false, "保存配置失败: "+err.Error(), nil)
			return
		}
		writeProxyJSON(w, http.StatusOK, true, "配置已保存并生效", configToMap(p.currentConfig()))
	default:
		writeProxyJSON(w, http.StatusNotFound, false, "未知路径", nil)
	}
}

func decodeProxyBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return fmt.Errorf("请求体为空")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("读取请求体失败: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return fmt.Errorf("请求体为空")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("无效 JSON")
	}
	return nil
}

func writeProxyJSON(w http.ResponseWriter, status int, success bool, message string, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": success,
		"message": message,
		"data":    data,
	})
}
