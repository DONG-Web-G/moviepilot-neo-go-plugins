package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID        = "FengchaoSignin"
	pluginName      = "蜂巢论坛签到"
	pluginVersion   = "1.1.8"
	pluginBinary    = "fengchaosignin"
	pluginOrder     = 24
	pluginAuthLevel = 2

	// 上游 APScheduler 任务 ID，保持一致以便日志与排障对照。
	jobSigninCron      = "fengchao_signin_cron"
	jobInfoCron        = "fengchao_info_update_cron"
	jobManualRun       = "fengchao_manual_run"
	jobForceRefresh    = "fengchao_force_refresh_info"
	jobWebhookSync     = "fengchao_notification_webhook_sync"
	jobSigninRetry     = "fengchao_signin_retry"
	jobInfoRetry       = "fengchao_info_update_retry"
	jobLocalStatsRetry = "fengchao_local_stats_retry"
	jobSigninJitter    = "fengchao_signin_jitter"
	jobInfoJitter      = "fengchao_info_update_jitter"

	// 论坛 API 端点（与上游一致）。
	pathMe                  = "/api/integrations/moviepilot/v1/me"
	pathCheckIn             = "/api/integrations/moviepilot/v1/check-in"
	pathStatus              = "/api/integrations/moviepilot/v1/status"
	pathSnapshot            = "/api/integrations/moviepilot/v1/pt-life/snapshot"
	pathNotificationWebhook = "/api/integrations/moviepilot/v1/notification-webhook"

	// 上游会自建 APScheduler 随机错峰：签到 30 分钟、PT 人生同步 2 小时。
	signinJitterSeconds = 1800
	infoJitterSeconds   = 7200

	// webhookRoutePath 是 manifest.http_proxy.public_routes 声明的公开回调相对路径；
	// 完整回调路径由宿主 /api/v1/plugin/public/{id}{path} 前缀拼接（见 webhook.go）。
	webhookRoutePath = "/fengchao_webhook"
)

// KV 键与上游 save_data/get_data 使用的键名保持一致。
const (
	kvInstanceID                     = "instance_id"
	kvAPIKeyPrefix                   = "api_key_prefix"
	kvAPIKeyFingerprint              = "api_key_fingerprint"
	kvHistory                        = "history"
	kvLastStatus                     = "last_status"
	kvLastPushTime                   = "last_push_time"
	kvLastPushResult                 = "last_push_result"
	kvLastSyncRequest                = "last_sync_request"
	kvWebhookRegistered              = "webhook_registered"
	kvWebhookRegistrationFingerprint = "webhook_registration_fingerprint"
	kvWebhookVerifiedFingerprint     = "webhook_verified_fingerprint"
	kvWebhookFailureNotice           = "webhook_failure_notice"
	kvWebhookForumUserID             = "webhook_forum_user_id"
	kvWebhookStatus                  = "webhook_status"
	kvWebhookDeliveries              = "webhook_deliveries"
)

// hostAPI 是本插件实际使用的宿主能力桥子集；*pluginsdk.HostClient 天然实现。
// 配置持久化统一经 configCASHost（ConfigGetWithRevision + ConfigSaveIfMatch）完成，
// 刻意不暴露无条件整表覆盖的 ConfigSave，避免回退盲写覆盖并发修改或冲掉宿主未知键。
type hostAPI interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	NetFetch(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
	GetHostCapabilities(ctx context.Context) (*pluginsdk.HostCapabilitiesResponse, error)
	ListSiteUserData(ctx context.Context) (*pluginsdk.SiteUserDataResponse, error)
}

// JobOptions 描述延迟任务的触发来源。
type syncPTOptions struct {
	IsScheduledRun    bool
	IsRetry           bool
	RetryBatchID      string
	LocalRetryAttempt int
}

// Plugin 实现 pluginsdk.Plugin / CronPlugin / RuntimeStatusPlugin / HTTPProxyPlugin / PublicRoutePlugin。
type Plugin struct {
	mu          sync.RWMutex
	host        hostAPI
	cfg         Config
	features    map[string]bool
	hostVersion string

	// 实例与上游缓存（持久化在 KV，与上游 get_data/save_data 键一致）。
	instanceIDValue     string
	persistedInstanceID string
	apiKeyFingerprint   string
	apiKeyPrefix        string
	history             []map[string]any
	lastStatus          map[string]any
	lastPushTime        string
	lastPushResult      map[string]any
	lastSyncRequest     string

	webhookRegistered              bool
	webhookRegistrationFingerprint string
	webhookVerifiedFingerprint     string
	webhookFailureNotice           map[string]any
	webhookForumUserID             int
	webhookStatus                  map[string]any
	webhookDeliveries              []map[string]any

	scheduler   *taskScheduler
	configMu    sync.Mutex
	signinMu    sync.Mutex
	pushMu      sync.Mutex
	webhookLock sync.Mutex

	currentRetry            int
	timedUpdateCurrentRetry int
	currentBatchID          string

	webhookRateWindowStart time.Time
	webhookRateCount       int

	activeInitialized  bool
	activeEnabled      bool
	activeCron         string
	activeTimedEnabled bool
	activeTimedCron    string

	now             func() time.Time
	loc             *time.Location
	sleepFn         func(time.Duration)
	randFloat       func() float64
	apiBaseOverride string

	manualDelay      time.Duration
	webhookSyncDelay time.Duration
	signinJitterMax  time.Duration
	infoJitterMax    time.Duration

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.PublicRoutePlugin   = (*Plugin)(nil)
)

// NewPlugin 构造蜂巢论坛签到插件实例。
func NewPlugin() *Plugin {
	loc := loadPluginLocation()
	p := &Plugin{
		now:              time.Now,
		loc:              loc,
		apiBaseOverride:  strings.TrimSpace(os.Getenv("FENGCHAO_API_BASE")),
		manualDelay:      3 * time.Second,
		webhookSyncDelay: 5 * time.Second,
		signinJitterMax:  signinJitterSeconds * time.Second,
		infoJitterMax:    infoJitterSeconds * time.Second,
		cfg:              DefaultConfig(),
		features:         map[string]bool{},
	}
	p.scheduler = newTaskScheduler(func() time.Time { return p.timeNow() })
	return p
}

// loadPluginLocation 读取运行环境时区；宿主未注入时回退系统本地时区。
func loadPluginLocation() *time.Location {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			return l
		}
	}
	return time.Local
}

func (p *Plugin) timeNow() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *Plugin) nowLocal() time.Time {
	loc := p.loc
	if loc == nil {
		loc = time.Local
	}
	return p.timeNow().In(loc)
}

func (p *Plugin) nowUTC() time.Time {
	return p.timeNow().UTC()
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *Plugin) hostClient() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

func (p *Plugin) instanceID() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.instanceIDValue
}

// apiBase 返回经过校验的蜂巢 API 地址（支持 FENGCHAO_API_BASE 覆盖）。
func (p *Plugin) apiBase() string {
	return resolveAPIBase(p.apiBaseOverride)
}

func (p *Plugin) hasFeature(name string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.features == nil {
		return false
	}
	return p.features[strings.ToLower(strings.TrimSpace(name))]
}

func (p *Plugin) currentScheduler() *taskScheduler {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.scheduler
}

// builtinManifest 与同目录 manifest.yaml 保持单一真值（文件缺失时兜底）。
func builtinManifest() pluginsdk.Manifest {
	m := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   "1.0.19-0",
		Description:      "蜂巢论坛签到（移植自 madrays/MoviePilot-Plugins V3 插件 FengchaoSignin 3.1.10）：MP 专用 API Key 鉴权、每日签到、PT 人生快照同步、结果通知、论坛站外通知 Webhook、身份卡/能力画像/勋章/签到日历与签到历史。",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins",
		Icon:             "icon.png",
		Label:            "签到,蜂巢,论坛,PT人生,MoviePilot,通知",
		Order:            pluginOrder,
		AuthLevel:        pluginAuthLevel,
		Binary:           pluginBinary,
		Permissions: []string{
			pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
			pluginsdk.PermNotifySend, pluginsdk.PermNetFetch,
			pluginsdk.PermSiteUserDataRead,
			pluginsdk.PermPublicRoute, pluginsdk.PermUIESM,
		},
		UI: pluginsdk.UISpec{Mode: pluginsdk.RenderModeHybrid, IframeEntry: "ui/index.html", MountProtocol: "iframe"},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled: true, MaxBodyMB: 4, MaxConcurrency: 4,
			PublicRoutes: []pluginsdk.PublicRouteSpec{
				{
					Path:           webhookRoutePath,
					Methods:        []string{"POST"},
					MaxBodyBytes:   1048576,
					RateLimit:      &pluginsdk.PublicRouteRateLimitSpec{RequestsPerMinute: 120, Burst: 60},
					AllowedHeaders: []string{"X-Fengchao-Webhook-Token", "Idempotency-Key"},
				},
			},
		},
		ActionRoutes: []pluginsdk.ActionRouteSpec{
			{Prefix: "/fengchao_test", MinRole: "admin", TimeoutSeconds: 120},
			{Prefix: "/fengchao_checkin", MinRole: "admin", TimeoutSeconds: 600},
			{Prefix: "/fengchao_sync", MinRole: "admin", TimeoutSeconds: 600},
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 128},
		CronJobs: []pluginsdk.CronJobSpec{
			{ID: jobSigninCron, Name: "蜂巢签到", Expr: defaultCron, Action: "/" + jobSigninCron, Description: "每日定时执行蜂巢签到（触发后另加 0-30 分钟随机错峰）"},
			{ID: jobInfoCron, Name: "蜂巢 PT 人生快照定时同步", Expr: defaultTimedUpdateCron, Action: "/" + jobInfoCron, Description: "每日定时上传 PT 人生快照（触发后另加 0-2 小时随机错峰）"},
		},
	}
	m.Normalize()
	return m
}

// Manifest 优先读取同目录 manifest.yaml，缺失时回退内置清单。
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

// Init 读取配置、加载 KV 状态并恢复调度（对应上游 init_plugin）。
func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	var api hostAPI
	if host != nil {
		api = host
	}
	return p.initWithHost(ctx, api, req)
}

func (p *Plugin) initWithHost(ctx context.Context, api hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}

	cfg, warnings := parseConfigMap(req.Config)
	for _, warning := range warnings {
		pluginsdk.LogWarn("FengchaoSignin 配置项无效，已回退默认值", map[string]any{"warning": warning})
	}
	reason := strings.TrimSpace(req.Reason)
	// #563：config_convergence 是宿主因插件在 Init/保存期间回写配置而补发的收敛 Init。
	// 它只应用配置并返回准确 Cron：跳过一次性开关消费/重排、随机错峰任务取消、
	// KV 读取与重复 saveKV/persistConfig，也不探测宿主能力（避免 30s Init 预算内不必要 IO）。
	// 空 reason（旧宿主 v1.0.17）及其它 reason 保持原有 init_plugin 语义。
	if reason == pluginsdk.InitReasonConfigConvergence {
		return p.applyConvergenceConfig(api, req, cfg), nil
	}

	features := map[string]bool{}
	for _, f := range req.HostFeatures {
		if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
			features[s] = true
		}
	}
	hostVersion := strings.TrimSpace(req.CoreVersion)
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
			if hostVersion == "" {
				hostVersion = strings.TrimSpace(caps.CoreVersion)
			}
		}
	}

	p.mu.Lock()
	p.host = api
	p.features = features
	p.hostVersion = hostVersion
	p.mu.Unlock()

	p.loadKVState(ctx)

	finalCfg, err := p.activateConfig(ctx, cfg, len(req.Config) > 0, false)
	if err != nil {
		return nil, err
	}
	if finalCfg.APIKey == "" {
		pluginsdk.LogWarn("FengchaoSignin 已启用但尚未配置 MP 专用 API Key，签到与同步不会成功", nil)
	}
	pluginsdk.LogInfo("FengchaoSignin 插件初始化完成", map[string]any{
		"enabled": finalCfg.Enabled, "configured": finalCfg.APIKey != "",
		"cron": finalCfg.Cron, "timed_update_enabled": finalCfg.TimedUpdateEnabled,
		"timed_update_cron": finalCfg.TimedUpdateCron, "mp_push_enabled": finalCfg.MPPushEnabled,
		"webhook_enabled": finalCfg.WebhookEnabled, "history": p.historyCount(),
		"init_reason": reason,
	})
	return &pluginsdk.InitResponse{OK: true, Enabled: finalCfg.Enabled, CronJobs: p.cronJobs()}, nil
}

// applyConvergenceConfig 处理宿主显式 reason=config_convergence 的 Init（#563）：
//   - 只应用最新配置（内存 cfg + active* 运行态）并返回准确 Cron；
//   - 不加载 KV、不探测宿主能力、不消费 onlyonce/update_info_now/force_refresh/webhook_test_now、
//     不取消/重排随机错峰任务、不 saveKV、不 persistConfig；
//   - 一次性开关若出现在收敛配置中则保持未消费状态，记录 WARN 等待后续真实 Init 处理。
func (p *Plugin) applyConvergenceConfig(api hostAPI, req pluginsdk.InitRequest, cfg Config) *pluginsdk.InitResponse {
	// 合并已有 features 与请求声明（不调用 GetHostCapabilities，避免额外宿主桥 IO）。
	features := map[string]bool{}
	p.mu.RLock()
	for name := range p.features {
		features[name] = true
	}
	hostVersion := p.hostVersion
	p.mu.RUnlock()
	for _, f := range req.HostFeatures {
		if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
			features[s] = true
		}
	}
	if hostVersion == "" {
		hostVersion = strings.TrimSpace(req.CoreVersion)
	}

	p.mu.Lock()
	p.host = api
	p.features = features
	p.hostVersion = hostVersion
	p.cfg = cfg
	// 运行态与配置保持一致，避免后续真实 Init 把收敛后的配置误判为变更。
	p.activeInitialized = true
	p.activeEnabled = cfg.Enabled
	p.activeCron = cfg.Cron
	p.activeTimedEnabled = cfg.TimedUpdateEnabled
	p.activeTimedCron = cfg.TimedUpdateCron
	p.mu.Unlock()

	if cfg.OnlyOnce || cfg.UpdateInfoNow || cfg.ForceRefresh || cfg.WebhookTestNow {
		pluginsdk.LogWarn("FengchaoSignin 收到 config_convergence Init 且含一次性开关；按 #563 跳过消费/重排与落盘，等待后续真实 Init 处理", map[string]any{
			"onlyonce":         cfg.OnlyOnce,
			"update_info_now":  cfg.UpdateInfoNow,
			"force_refresh":    cfg.ForceRefresh,
			"webhook_test_now": cfg.WebhookTestNow,
		})
	}
	if cfg.Enabled && cfg.APIKey == "" {
		pluginsdk.LogWarn("FengchaoSignin 已启用但尚未配置 MP 专用 API Key，签到与同步不会成功", nil)
	}
	pluginsdk.LogInfo("FengchaoSignin 初始化完成", map[string]any{
		"enabled": cfg.Enabled, "configured": cfg.APIKey != "",
		"cron": cfg.Cron, "timed_update_enabled": cfg.TimedUpdateEnabled,
		"timed_update_cron": cfg.TimedUpdateCron, "mp_push_enabled": cfg.MPPushEnabled,
		"webhook_enabled": cfg.WebhookEnabled, "history": p.historyCount(),
		"init_reason": req.Reason, "config_convergence": true,
	})
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled, CronJobs: p.cronJobs()}
}

func (p *Plugin) historyCount() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.history)
}

// Stop 取消全部延迟任务（对应上游 stop_service）。
func (p *Plugin) Stop(context.Context) error {
	p.mu.Lock()
	scheduler := p.scheduler
	p.scheduler = nil
	p.mu.Unlock()
	if scheduler != nil {
		scheduler.close()
	}
	pluginsdk.LogInfo("FengchaoSignin 插件已停止", nil)
	return nil
}

// RuntimeStatus 向宿主心跳汇报启用态与动态 Cron（本插件无侧栏导航）。
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	cfg := p.currentConfig()
	return cfg.Enabled, nil, p.cronJobs()
}

// cronJobs 按配置动态生成宿主定时任务；禁用时返回非 nil 空切片显式清空动态 Cron。
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	jobs := make([]pluginsdk.CronJobSpec, 0, 2)
	// 空值/非法值由 effectiveCron 回退默认（上游 _safe_cron 同样回退），因此始终注册。
	jobs = append(jobs, pluginsdk.CronJobSpec{
		ID: jobSigninCron, Name: "蜂巢签到", Expr: hostCron(effectiveCron(cfg.Cron, defaultCron)), Action: "/" + jobSigninCron,
		Description: "每日定时执行蜂巢签到（触发后另加 0-30 分钟随机错峰）",
	})
	if cfg.TimedUpdateEnabled {
		jobs = append(jobs, pluginsdk.CronJobSpec{
			ID: jobInfoCron, Name: "蜂巢 PT 人生快照定时同步", Expr: hostCron(effectiveCron(cfg.TimedUpdateCron, defaultTimedUpdateCron)), Action: "/" + jobInfoCron,
			Description: "每日定时上传 PT 人生快照（触发后另加 0-2 小时随机错峰）",
		})
	}
	return jobs
}

// cronTriggerOutcome 描述一次 Cron 触发/手动触发是否实际安排了错峰任务及未安排原因。
// OnCron 只关心错误；管理动作据此返回准确结果，避免“未安排却提示已安排”。
type cronTriggerOutcome struct {
	Scheduled bool
	Reason    string
}

// OnCron 处理宿主按“数字 Vixie 超集表达式”触发的签到/PT 人生周期任务。
// 宿主 v1.0.17 虽已补齐英文名称、严格校验与错误可见性，但仍坚持单一 Vixie 语义
// （0/7=周日、DOM/DOW 为 OR），不提供 APScheduler 数字星期、DOM/DOW AND 与 last；
// 因此这里先按当前配置的 APScheduler 语义判断当前分钟是否真正命中，
// 不命中直接跳过，命中后才按上游 jitter 语义延迟随机时间再执行。
func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	_, err := p.handleCronTrigger(ctx, jobID, false)
	return err
}

// triggerCronManually 处理管理员手动触发的 Cron 动作（/fengchao_signin_cron、
// /fengchao_info_update_cron）：绕过“当前分钟是否命中”的到期检查，其余语义与 OnCron 一致。
func (p *Plugin) triggerCronManually(ctx context.Context, jobID string) (cronTriggerOutcome, error) {
	return p.handleCronTrigger(ctx, jobID, true)
}

func (p *Plugin) handleCronTrigger(ctx context.Context, jobID string, manual bool) (cronTriggerOutcome, error) {
	jobID = strings.TrimSpace(jobID)
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return cronTriggerOutcome{Reason: "插件已禁用"}, nil
	}
	scheduler := p.currentScheduler()
	if scheduler == nil {
		return cronTriggerOutcome{Reason: "调度器不可用"}, nil
	}
	switch jobID {
	case jobSigninCron, "/" + jobSigninCron:
		expr := effectiveCron(cfg.Cron, defaultCron)
		spec, err := parseAPSCron(expr)
		if err != nil {
			pluginsdk.LogWarn("蜂巢签到 Cron 解析失败，跳过本次触发", map[string]any{"cron": expr, "error": err.Error()})
			return cronTriggerOutcome{Reason: "Cron 解析失败"}, nil
		}
		if !manual && !spec.matches(p.nowLocal()) {
			pluginsdk.LogInfo("[蜂巢任务] 当前分钟未命中 APScheduler 规则，跳过签到", map[string]any{
				"cron": expr, "now": p.nowLocal().Format("2006-01-02 15:04"),
			})
			return cronTriggerOutcome{Reason: "当前分钟未命中 APScheduler 规则"}, nil
		}
		// 上游 CronTrigger(jitter=1800) 在每次触发时加入 0~30 分钟随机延迟。
		if _, pending := scheduler.nextRun(jobSigninJitter); pending {
			pluginsdk.LogInfo("蜂巢签到随机错峰任务尚未执行，跳过本次重复触发", nil)
			return cronTriggerOutcome{Reason: "随机错峰任务尚未执行，跳过重复触发"}, nil
		}
		delay := p.jitterDelay(p.signinJitterMax)
		scheduler.scheduleIn(jobSigninJitter, "蜂巢签到（随机错峰）", delay, func(runCtx context.Context) {
			p.runBackground(runCtx, 10*time.Minute, func(workCtx context.Context) {
				p.runSignin(workCtx, "定时任务", false)
			})
		})
		pluginsdk.LogInfo("[蜂巢任务] 已安排随机错峰签到", map[string]any{"delay_seconds": int(delay.Seconds())})
		return cronTriggerOutcome{Scheduled: true}, nil
	case jobInfoCron, "/" + jobInfoCron:
		if !cfg.TimedUpdateEnabled {
			return cronTriggerOutcome{Reason: "独立同步任务已关闭"}, nil
		}
		expr := effectiveCron(cfg.TimedUpdateCron, defaultTimedUpdateCron)
		spec, err := parseAPSCron(expr)
		if err != nil {
			pluginsdk.LogWarn("蜂巢 PT 人生同步 Cron 解析失败，跳过本次触发", map[string]any{"cron": expr, "error": err.Error()})
			return cronTriggerOutcome{Reason: "Cron 解析失败"}, nil
		}
		if !manual && !spec.matches(p.nowLocal()) {
			pluginsdk.LogInfo("[蜂巢任务] 当前分钟未命中 APScheduler 规则，跳过 PT 人生同步", map[string]any{
				"cron": expr, "now": p.nowLocal().Format("2006-01-02 15:04"),
			})
			return cronTriggerOutcome{Reason: "当前分钟未命中 APScheduler 规则"}, nil
		}
		if _, pending := scheduler.nextRun(jobInfoJitter); pending {
			pluginsdk.LogInfo("蜂巢 PT 人生同步随机错峰任务尚未执行，跳过本次重复触发", nil)
			return cronTriggerOutcome{Reason: "随机错峰任务尚未执行，跳过重复触发"}, nil
		}
		delay := p.jitterDelay(p.infoJitterMax)
		scheduler.scheduleIn(jobInfoJitter, "蜂巢 PT 人生快照定时同步（随机错峰）", delay, func(runCtx context.Context) {
			p.runBackground(runCtx, 20*time.Minute, func(workCtx context.Context) {
				p.syncPTLife(workCtx, syncPTOptions{IsScheduledRun: true})
			})
		})
		pluginsdk.LogInfo("[蜂巢任务] 已安排随机错峰 PT 人生同步", map[string]any{"delay_seconds": int(delay.Seconds())})
		return cronTriggerOutcome{Scheduled: true}, nil
	default:
		return cronTriggerOutcome{Reason: "未知 Cron 任务"}, nil
	}
}

// jitterDelay 返回 [0, max] 的随机错峰延迟。
func (p *Plugin) jitterDelay(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	unit := p.randomUnit()
	if unit < 0 {
		unit = 0
	}
	if unit >= 1 {
		unit = 0.999999
	}
	return time.Duration(unit * float64(max))
}

// runBackground 为延迟任务提供独立超时上下文；上游 APScheduler 无该超时，这里做安全上界。
func (p *Plugin) runBackground(parent context.Context, timeout time.Duration, fn func(context.Context)) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	fn(ctx)
}

// sha256Hex 计算字符串的 SHA-256 十六进制摘要。
func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// marshalCompact 生成与 Python json.dumps(..., separators=(",", ":"), sort_keys=True) 等价的紧凑 JSON。
func marshalCompact(v any) (string, error) {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
