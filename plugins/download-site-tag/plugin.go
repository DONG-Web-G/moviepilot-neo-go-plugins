package main

import (
	"context"
	"encoding/json"
	"errors"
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
	mu     sync.RWMutex
	cfg    Config
	host   hostAPI
	rawCfg map[string]any // 最近一次收到的原始配置字典（保留未知键/原始值形态，供内部回写）

	// 生命周期：Stop 时取消在途事件/定时器扫描。
	lifeMu          sync.Mutex
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc

	// 运行串行化。
	runMu   sync.Mutex // _complemented_history
	saveMu  sync.Mutex // saveConfig
	eventMu sync.Mutex // download.added 事件串行

	// onlyonce 待执行任务（可通过重初始化/保存/Stop 取消；只保留最新一次请求）。
	onceMu     sync.Mutex
	onceCancel chan struct{}
	// onceArmed 记录最近一次由 Init 路径安排的 onlyonce 待执行快照。
	// 宿主配置 API 保存 onlyonce=true 后，会因插件回写 onlyonce=false 再补发一次 Init；
	// 仅当该次 Init 的已知配置与 armed.normalized 完全一致且尚未收敛时，保留 pending。
	onceArmed *onlyOnceArmed

	// 固定间隔模式（上游 interval=固定间隔）在插件进程内按真正 interval 语义触发；
	// 宿主 cron 仅支持 5 段 cron，无法表达任意 N 分钟/小时。
	timerMu     sync.Mutex
	timerCancel chan struct{}

	// MediaTitleCacheV2。
	cacheMu          sync.Mutex
	titleCache       map[string]any
	titleCacheLoaded bool

	// 未使用标签清理的 qB 增量游标（按下载器记录，对应上游 _del_tags_task_rid）。
	delMu      sync.Mutex
	delCursors map[string]int64

	// 测试可注入。
	onlyOnceDelay time.Duration
	loc           *time.Location // 调度/匹配时区；nil 时使用 time.Local
	nowFunc       func() time.Time

	// interval_cron 非法告警去重（同一表达式只告警一次，修复后再次非法可重新告警）。
	cronWarnMu     sync.Mutex
	cronWarnedExpr string

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

// onlyOnceArmed 是 Init 路径安排的 onlyonce 任务快照，用于识别宿主的配置收敛 Init。
type onlyOnceArmed struct {
	converged bool          // 是否已经由宿主 config_convergence 收敛 Init 确认过一次
	token     chan struct{} // 与 onceCancel 同一通道，用于确认仍是当前任务
}

// NewPlugin 构造插件实例（等价上游类默认属性）。
func NewPlugin() *Plugin {
	ctx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		cfg:             defaultConfig(),
		lifecycleCtx:    ctx,
		lifecycleCancel: cancel,
		titleCache:      map[string]any{},
		delCursors:      map[string]int64{},
		onlyOnceDelay:   3 * time.Second,
		loc:             time.Local,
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
			{ID: jobIDDeleteUnusedTag, Name: taskNameDeleteUnusedTag, Expr: cleanupCronExpr, Action: "/cleanup", Description: "每 5 分钟通过 qBittorrent 增量游标检查种子删除并清理未被任何种子使用的标签"},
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

func (p *Plugin) currentRawConfig() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return cloneConfigMap(p.rawCfg)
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
	// 状态 KV（MediaTitleCacheV2）每进程首次识别时惰性加载一次，之后内存为准；
	// 热更新/收敛 Init 不重置内存缓存（读取失败时保持未加载，不用空缓存覆盖持久缓存）。

	// 读取配置：空配置沿用表单默认值；非空配置缺失布尔键按上游 config.get(key) 为假（enabled_tag 关闭）。
	// config 缺 tracker_mappings_str 时首次植入默认文本（上游兼容迁移）。
	rawConfig := req.Config
	cfg, trackerMappingsPresent := applyInitConfig(rawConfig)
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false
	dirty := onlyOnce
	if len(rawConfig) > 0 && !trackerMappingsPresent {
		cfg.TrackerMappingsStr = trackerMappingsDefault
		dirty = true
	}
	// 最新宿主（#563 起，min_core_version 1.0.19 系列）始终下发显式 InitReason：
	//   - config_convergence：仅应用配置/运行态，保留一次性任务（标记已收敛），不取消/不重排、
	//     不写配置，跳过未使用标签游标重置与清理任务触发；
	//   - 其它 reason（startup/user_save/reload）：按上游 init_plugin 语义取消并替换旧一次性任务调度。
	reason := strings.TrimSpace(req.Reason)
	convergence := reason == pluginsdk.InitReasonConfigConvergence
	preserveOnlyOnce := false
	if convergence {
		preserveOnlyOnce = p.markOnlyOnceConverged()
	} else {
		p.cancelOnlyOnceRun()
	}
	// 初始化时重置未使用标签任务的 RID 游标（对应上游 init_plugin 重置 _del_tags_task_rid）。
	// 收敛 Init 不是真实重初始化，保留游标避免清理任务重扫。
	if !convergence {
		p.resetUnusedTagCursors()
	}

	prevRuntimeCfg := p.currentConfig()
	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.rawCfg = cloneConfigMap(rawConfig)
	p.mu.Unlock()

	if api != nil && dirty && !convergence {
		// 与上游 update_config(config) 一致：在宿主最新落盘配置上只应用本次必要的键变化（保留未知键、
		// 原始 interval_* 形态与其它入口并发写入的键），经宿主配置 CAS（ConfigGetWithRevision +
		// ConfigSaveIfMatch）条件写回；不用仅含已知配置键的规范化表单 map 覆盖宿主配置。
		saved, saveErr := saveConfigCAS(ctx, api, func(live map[string]any) (map[string]any, error) {
			out := cloneConfigMap(live)
			if len(out) == 0 {
				// 宿主尚未落盘（极端兜底）时以本次 Init 收到的原始配置字典为基底。
				if raw := cloneConfigMap(rawConfig); raw != nil {
					out = raw
				} else {
					out = configToMap(cfg)
				}
			}
			if len(rawConfig) > 0 && !trackerMappingsPresent {
				if _, exists := out["tracker_mappings_str"]; !exists || out["tracker_mappings_str"] == nil {
					out["tracker_mappings_str"] = trackerMappingsDefault
				}
			}
			if onlyOnce {
				out["onlyonce"] = false
			}
			return out, nil
		})
		if saveErr != nil {
			// 上游 update_config 不抛出；这里记录告警，不阻塞插件启动。
			pluginsdk.LogWarn(logTag+"初始化时保存配置失败: "+saveErr.Error(), nil)
		} else {
			p.mu.Lock()
			p.rawCfg = cloneConfigMap(saved)
			p.mu.Unlock()
		}
	}

	// 停止旧固定间隔调度并按当前配置启动（上游 init_plugin 会先 stop_service 再重新登记任务）；
	// onlyonce 的取消/保留已在上方决定，restartFixedIntervalScheduler 不再触碰它。
	// 收敛 Init 只在运行态相关配置确实变化时重挂，避免每次收敛都重置固定间隔定时器。
	if !convergence || intervalRuntimeConfigChanged(prevRuntimeCfg, cfg) {
		p.restartFixedIntervalScheduler()
	}
	if cfg.EnabledDelTags && api != nil && !convergence {
		// 上游在 init_plugin 中会同步调用一次 _task_del_unused_tags；这里异步执行避免阻塞 Init 响应。
		go func() {
			runCtx, cancel := context.WithTimeout(p.lifecycleContext(), 2*time.Minute)
			defer cancel()
			p.taskDelUnusedTags(runCtx)
		}()
	}
	if onlyOnce && !convergence {
		// Init 路径的 pending 记录 armed 标记，供宿主 config_convergence Init 保留。
		p.scheduleOnlyOnceRunArmed()
	}

	pluginsdk.LogInfo(logTag+"插件初始化完成", map[string]any{
		"enabled":          cfg.Enabled,
		"downloaders":      len(cfg.Downloaders),
		"interval":         cfg.Interval,
		"interval_time":    cfg.IntervalTime,
		"interval_unit":    cfg.IntervalUnit,
		"enabled_del_tags": cfg.EnabledDelTags,
		"only_once":        onlyOnce,
		"only_once_kept":   preserveOnlyOnce,
		"init_reason":      reason,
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
	p.cancelOnlyOnceRun()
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
//
// 主任务只由宿主计划任务触发：先按 APScheduler 语义判断当前本地分钟是否命中 interval_cron，
// 未命中直接返回（宿主表达式是超集，可能多触发）；命中才执行。手动动作 /run 走 HandleAction，
// 不经过这里，因此不受该过滤影响。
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
		sched, _, err := p.resolveMainCron(cfg)
		if err != nil {
			// 非法表达式的告警由 resolveMainCron 去重记录；不执行（与上游注册失败一致）。
			return nil
		}
		if !sched.Matches(p.nowLocal()) {
			// 宿主数字 Vixie 表达式是超集（例如 DOM/DOW 同时受限时丢弃了宿主星期），这里精确过滤。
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
//   - interval=计划任务：把 interval_cron 按 APScheduler 语义解析并翻译为宿主数字 Vixie 超集；
//     非法/空白表达式记录 ERROR 且不注册主 cron（与上游注册失败一致）；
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
			Description: "每 5 分钟通过 qBittorrent 增量游标检查种子删除并清理未被任何种子使用的标签",
		})
	}
	if cfg.Interval == "计划任务" {
		if _, expr, err := p.resolveMainCron(cfg); err == nil {
			jobs = append(jobs, pluginsdk.CronJobSpec{
				ID:          jobIDDownloadSiteTag,
				Name:        taskNameDownloadSiteTag,
				Expr:        expr,
				Action:      "/run",
				Description: "按计划任务补全下载历史缺失的站点标签、剧名标签与分类（APScheduler interval_cron 语义，经宿主数字 cron 超集 + 插件精确过滤执行）",
			})
		}
	}
	return jobs
}

// resetUnusedTagCursors 清空未使用标签任务的增量游标表（对应上游 init_plugin 重置 _del_tags_task_rid）。
func (p *Plugin) resetUnusedTagCursors() {
	p.delMu.Lock()
	p.delCursors = map[string]int64{}
	p.delMu.Unlock()
}

// markOnlyOnceConverged 记录宿主显式 reason=config_convergence 的收敛 Init 已到达：
// 保留尚未开始的 pending（若存在则标记 converged），返回是否确实存在待执行的一次性任务。
func (p *Plugin) markOnlyOnceConverged() bool {
	p.onceMu.Lock()
	defer p.onceMu.Unlock()
	if p.onceCancel == nil || p.onceArmed == nil {
		return false
	}
	p.onceArmed.converged = true
	return true
}

// intervalRuntimeConfigChanged 判断影响固定间隔定时器的配置是否变化（收敛 Init 仅在变化时重挂定时器）。
func intervalRuntimeConfigChanged(prev, next Config) bool {
	return prev.Enabled != next.Enabled ||
		prev.Interval != next.Interval ||
		prev.IntervalTime != next.IntervalTime ||
		prev.IntervalUnit != next.IntervalUnit
}

// cancelOnlyOnceRun 取消尚未触发的 onlyonce 任务（重复调用安全），并清理 armed 快照。
// 对应上游 init_plugin/stop_service 移除旧的 date 作业；已开始执行的扫描由 lifecycle/ctx 取消。
func (p *Plugin) cancelOnlyOnceRun() {
	p.onceMu.Lock()
	if p.onceCancel != nil {
		close(p.onceCancel)
		p.onceCancel = nil
	}
	p.onceArmed = nil
	p.onceMu.Unlock()
}

// scheduleOnlyOnceRun 对应上游 onlyonce：延迟 3 秒后执行一次补全历史任务（非 Init 路径，不记录 armed）。
// 每次安排都会替换旧任务（旧任务被取消）；只有仍为当前 generation 的定时器才能开始执行。
func (p *Plugin) scheduleOnlyOnceRun() {
	p.scheduleOnlyOnceRunWithArm(false)
}

// scheduleOnlyOnceRunArmed 是 Init 路径的 onlyonce 调度：记录 armed 标记，供宿主 config_convergence Init 保留。
func (p *Plugin) scheduleOnlyOnceRunArmed() {
	p.scheduleOnlyOnceRunWithArm(true)
}

func (p *Plugin) scheduleOnlyOnceRunWithArm(armed bool) {
	p.cancelOnlyOnceRun()
	if p.currentHost() == nil {
		return
	}
	delay := p.onlyOnceDelay
	if delay <= 0 {
		delay = 3 * time.Second
	}
	lifecycle := p.lifecycleContext()
	cancel := make(chan struct{})
	p.onceMu.Lock()
	p.onceCancel = cancel
	if armed {
		p.onceArmed = &onlyOnceArmed{token: cancel}
	} else {
		p.onceArmed = nil
	}
	p.onceMu.Unlock()
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-lifecycle.Done():
			return
		case <-cancel:
			return
		case <-timer.C:
		}
		// 到点后先确认自己仍是最新请求；若期间被新的保存/初始化/Stop 替换则直接退出。
		p.onceMu.Lock()
		if p.onceCancel != cancel {
			p.onceMu.Unlock()
			return
		}
		p.onceCancel = nil
		// 任务开始即清理 armed；只有仍属于本 token 时才清理，避免误清更新一代的 armed。
		if p.onceArmed != nil && p.onceArmed.token == cancel {
			p.onceArmed = nil
		}
		p.onceMu.Unlock()
		runCtx, cancel := context.WithTimeout(lifecycle, 30*time.Minute)
		defer cancel()
		_ = p.runComplementedHistory(runCtx)
	}()
}

// nowLocal 返回调度匹配使用的本地时间（秒忽略）；loc/nowFunc 可由测试注入，默认进程本地时区。
func (p *Plugin) nowLocal() time.Time {
	now := time.Now()
	if p.nowFunc != nil {
		now = p.nowFunc()
	}
	loc := p.loc
	if loc == nil {
		loc = time.Local
	}
	return now.In(loc)
}

// resolveMainCron 解析 interval_cron（APScheduler from_crontab 语义）并生成宿主数字 Vixie 超集。
// 非法/空白表达式记录一次 ERROR 并返回错误，调用方不注册/不执行主任务。
func (p *Plugin) resolveMainCron(cfg Config) (*apsCronSchedule, string, error) {
	sched, err := parseAPSCronFromCrontab(cfg.IntervalCron)
	if err != nil {
		p.warnInvalidCronOnce(cfg.IntervalCron, err)
		return nil, "", err
	}
	p.clearCronWarn()
	return sched, sched.hostVixieExpr(), nil
}

// warnInvalidCronOnce 对同一非法 interval_cron 只告警一次（RuntimeStatus 心跳会反复调用 cronJobs）。
func (p *Plugin) warnInvalidCronOnce(expr string, err error) {
	p.cronWarnMu.Lock()
	if p.cronWarnedExpr == expr {
		p.cronWarnMu.Unlock()
		return
	}
	p.cronWarnedExpr = expr
	p.cronWarnMu.Unlock()
	pluginsdk.LogError(logTag+"interval_cron 非法，未注册主定时任务（与上游注册失败一致）: "+err.Error(), map[string]any{
		"interval_cron": expr,
	})
}

func (p *Plugin) clearCronWarn() {
	p.cronWarnMu.Lock()
	p.cronWarnedExpr = ""
	p.cronWarnMu.Unlock()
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
// 它不再取消 onlyonce：Init 需要保留宿主收敛的 pending，saveConfig 会在调用前显式取消旧任务。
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
	oldRaw := p.currentRawConfig()
	newCfg, _ := applyConfigMap(oldCfg, body)
	onlyOnce := newCfg.OnlyOnce
	newCfg.OnlyOnce = false

	// 持久化时尽量保留收到的原始配置字典：未知键、原始 interval_time/unit/cron 形态与未出现的键都不丢；
	// 只覆盖 body 中出现的键，并把 onlyonce 复位为 false。响应/表单返回已知键规范化配置（见 README）。
	// 先以内存快照兜底，再合入宿主当前最新配置（宿主 ConfigSave 为整表覆盖，降低旧快照冲掉外部刚写入键的风险）。
	build := func(live map[string]any) (map[string]any, error) {
		merged := cloneConfigMap(live)
		if len(merged) == 0 {
			// 宿主尚未落盘任何配置时以本进程收到的原始配置字典/内存快照兜底。
			if snap := cloneConfigMap(oldRaw); snap != nil {
				merged = snap
			} else {
				merged = configToMap(oldCfg)
			}
		}
		for k, v := range body {
			merged[k] = v
		}
		merged["onlyonce"] = false
		return merged, nil
	}

	// 先更新内存配置再持久化：宿主在 /host/v1/config 返回后可能立即拉取 /_internal/health，
	// 必须在同步运行态之前让 RuntimeStatus/cronJobs 看到新配置；失败则回滚。
	p.mu.Lock()
	p.cfg = newCfg
	p.mu.Unlock()
	var newRaw map[string]any
	if api != nil {
		saved, saveErr := saveConfigCAS(ctx, api, build)
		if saveErr != nil {
			p.mu.Lock()
			p.cfg = oldCfg
			p.mu.Unlock()
			return saveErr
		}
		newRaw = saved
	} else {
		newRaw, _ = build(nil)
	}
	p.mu.Lock()
	p.rawCfg = cloneConfigMap(newRaw)
	p.mu.Unlock()

	// 重新安排定时/一次性/标签清理基线（等价上游配置保存后重新 init_plugin 的安排）。
	// 保存路径（iframe/动作）不参与宿主 Init 收敛：显式取消旧 onlyonce；本次 onlyonce=true 才重新安排。
	p.cancelOnlyOnceRun()
	p.restartFixedIntervalScheduler()
	// 保存配置等价上游重新 init_plugin：无论是否启用清理任务都先清空游标表。
	p.resetUnusedTagCursors()
	if newCfg.EnabledDelTags {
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

// saveConfigCAS 通过宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）执行配置保存：
//   - 读取宿主最新落盘配置与修订版本，由 build 基于最新配置生成待保存字典；
//   - 以 If-Match 条件写入，宿主返回 412（ErrConfigConflict）时重新读取合并重试，最多 4 次；
//   - 仅面向支持配置 CAS 的最新宿主：读取失败、缺失修订版本或条件写入失败均直接报错，
//     绝不回退无条件整表 ConfigSave 冲掉并发写入的键。
func saveConfigCAS(ctx context.Context, api hostAPI, build func(live map[string]any) (map[string]any, error)) (map[string]any, error) {
	if api == nil {
		return nil, errors.New("宿主能力不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		getCtx, cancelGet := context.WithTimeout(ctx, 15*time.Second)
		live, rev, err := api.ConfigGetWithRevision(getCtx)
		cancelGet()
		if err != nil {
			return nil, err
		}
		rev = strings.TrimSpace(rev)
		if rev == "" {
			return nil, errors.New("宿主配置接口未返回修订版本号，拒绝执行非 CAS 覆盖保存")
		}
		out, buildErr := build(live)
		if buildErr != nil {
			return nil, buildErr
		}
		saveCtx, cancelSave := context.WithTimeout(ctx, 15*time.Second)
		_, saveErr := api.ConfigSaveIfMatch(saveCtx, out, rev)
		cancelSave()
		if saveErr == nil {
			return out, nil
		}
		lastErr = saveErr
		if errors.Is(saveErr, pluginsdk.ErrConfigConflict) {
			continue
		}
		return nil, saveErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, pluginsdk.ErrConfigConflict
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
	case "/run":
		// 手动动作直接执行补全，不经 OnCron 的 APScheduler 命中过滤（与上游无计划任务也允许手动补全一致）。
		if err := p.runComplementedHistory(ctx); err != nil {
			return pluginsdk.Fail("执行补全下载历史失败: " + err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": "补全下载历史已完成"}, "补全下载历史已完成")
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
