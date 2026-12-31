package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	pluginVer  = "1.2.17"
	// cookieMask is returned to the community iframe instead of the real session
	// cookie.  The backend still accepts an omitted cookie field for partial saves.
	cookieMask = "••••••••"

	kvHistoryKey = "history"
	kvRunsKey    = "runs"
	kvAccountKey = "account"
	kvRetryKey   = "retry"
	// kvCookieFPKey 保存当前会话 Cookie 的 SHA-256 指纹，用于在 iframe 保存、
	// 宿主 API 热更新与重启恢复时识别账号切换并清理旧账号状态（不落盘明文 Cookie）。
	kvCookieFPKey = "cookie_fp"
	// kvServerFPKey 保存当前站点地址指纹；同一 Cookie 切换站点时也必须隔离账号状态。
	kvServerFPKey = "server_fp"

	maxHistory      = 200
	maxRuns         = 100
	jobDailyID      = "HDHavenSignInJob"
	jobRetryID      = "HDHavenSignInRetryJob"
	retryCronExp    = "*/10 * * * *"
	retryMaxOverdue = 24 * time.Hour
)

// errConfigChanged 表示签到/刷新请求在途期间 Cookie 或站点已被更换，旧账号响应不得写回新配置。
var errConfigChanged = errors.New("账号配置已变更（Cookie 或站点已更换），本次结果已丢弃")

// hostAPI 是本插件实际使用的宿主能力子集；*pluginsdk.HostClient 天然实现该接口。
// 配置持久化统一经 configCASHost（ConfigGetWithRevision + ConfigSaveIfMatch）完成，
// 刻意不暴露无条件整表覆盖的 ConfigSave，避免回退盲写覆盖并发修改或冲掉宿主未知键。
type hostAPI interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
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
	// cookieFP/cookieFPKnown 记录已绑定账号状态的 Cookie 指纹；accountGen 在
	// Cookie 或站点切换时递增，在途请求返回后若代际不一致则丢弃结果。
	cookieFP      string
	cookieFPKnown bool
	accountGen    uint64
	serverFP      string
	serverFPKnown bool
	// stateLoaded 标记本进程是否已成功从 KV 恢复过账号状态：首次 Init 读取 KV，
	// 之后进程内热更新（user_save/reload）以内存状态为准（所有写入先更新内存再 flush），
	// 因此 Init 无需在长动作在途时重读 KV。
	stateLoaded bool
	now         func() time.Time

	// 会话 Cookie 吸收（对齐上游 client.py _session_cookies / _cookie_header，依托宿主 #614 net.fetch.cookies.v1）：
	// 独立于 p.mu 加锁，避免与 netRequest 的 p.mu.RLock 读写锁升级互斥；scope 绑定当前站点与配置 Cookie，
	// 配置变更即重置，在途旧配置响应若发现 scope 已切换则丢弃吸收结果。
	sessionCookieMu    sync.Mutex
	sessionCookies     map[string]string
	sessionCookieOrder []string
	sessionCookieScope string

	// configMu 串行化配置保存与 Init 的配置应用；运行操作由 runMu 串行化。
	configMu sync.Mutex
	runMu    sync.Mutex
	// ioMu 串行化插件状态持久化（flush / clearHistory），避免旧快照覆盖新记录。
	ioMu sync.Mutex
	// onceMu 保护一次性任务的待执行/执行中标记：已有一次性任务排队或执行时不重复调度，
	// 避免并发 Init/保存触发重复签到请求（#563/#569 后不再需要收敛闸门）。
	onceMu      sync.Mutex
	oncePending bool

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
		MinCoreVersion:   "1.0.19-0",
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
			pluginsdk.PermNotifySend, pluginsdk.PermNetFetch, pluginsdk.PermUIESM,
		},
		// /recheck 最坏约 55s 网络（签到 20s + 账号 20s + 通知 15s）并叠加 KV 落盘（每次上限 8s），
		// 需显式声明超过宿主默认 60s 的预算。
		ActionRoutes: []pluginsdk.ActionRouteSpec{
			{Prefix: "/recheck", MinRole: "admin", TimeoutSeconds: 120},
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
	var api hostAPI
	if host != nil {
		api = host
	}
	return p.initWithHost(ctx, api, req)
}

func (p *Plugin) initWithHost(ctx context.Context, api hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	convergence := req.Reason == pluginsdk.InitReasonConfigConvergence
	cfg, warnings := parseConfigMap(req.Config)
	for _, w := range warnings {
		pluginsdk.LogWarn("HDHavenSignIn 配置项无效，已回退默认值", map[string]any{"warning": w})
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

	// #569：Init 只持有配置状态锁（configMu）与短 p.mu，绝不获取/等待在途签到/刷新共享的
	// runMu；在途长动作继续以配置快照 + 账号代际运行，返回后由代际校验丢弃旧账号结果。
	p.configMu.Lock()
	defer p.configMu.Unlock()

	p.mu.Lock()
	prevHost, prevCfg, prevFeatures := p.host, p.cfg, p.features
	p.host = api
	p.cfg = cfg
	p.features = features
	p.mu.Unlock()

	// #563：config_convergence 是宿主在 Init 飞行期间检测到插件回写配置（onlyonce true→false）
	// 或并发配置覆盖后补发的收敛轮。只应用最新配置并返回准确 Enabled/SidebarNav/CronJobs：
	// 跳过 onlyonce 消费、ConfigSave 与一次性任务重排，也不重读 KV（避免覆盖在途签到已写入的内存状态）。
	// 账号指纹仍按新配置校正：Cookie/站点变化时递增代际并丢弃旧账号在途结果。
	if convergence {
		p.bindAccountFingerprint(ctx, cfg.Cookie, cfg.Server, true)
		p.dropStaleRetry(ctx)
		m := p.Manifest()
		pluginsdk.LogInfo("HDHavenSignIn 配置收敛完成", map[string]any{
			"enabled": cfg.Enabled, "cron": cfg.Cron, "only_once_pending": cfg.OnlyOnce,
			"reason": req.Reason,
		})
		return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled, SidebarNav: m.SidebarNav, CronJobs: p.cronJobs()}, nil
	}

	// 非收敛 Init（startup/user_save/reload/旧宿主空 reason）：恢复 KV 状态。
	// 仅本进程首次 Init 读取 KV；之后所有状态修改都先更新内存再 flush，内存状态始终不旧于 KV，
	// 因此进程内热更新不重读 KV：既不会覆盖在途签到已更新的状态，也彻底避免 Init 获取 runMu。
	p.mu.RLock()
	stateLoaded := p.stateLoaded
	p.mu.RUnlock()
	if stateLoaded {
		// 宿主管理 API 热更新配置会再次调用 Init 而不经过 iframe saveConfig；
		// 这里按 Cookie 指纹识别账号切换，确保旧账号缓存/历史/重试不会迁移到新配置。
		p.bindAccountFingerprint(ctx, cfg.Cookie, cfg.Server, true)
		p.dropStaleRetry(ctx)
	} else {
		loaded := p.loadKV(ctx)
		if loaded {
			p.mu.Lock()
			p.stateLoaded = true
			p.mu.Unlock()
			p.bindAccountFingerprint(ctx, cfg.Cookie, cfg.Server, true)
			p.dropStaleRetry(ctx)
		} else if api != nil {
			// KV 读取不完整时不能带着旧内存状态继续初始化：此时 cfg 已切换到新账号，
			// 但旧账号的账号信息/历史/重试仍在内存中，后续 onlyonce、cron 或任何 flush
			// 都可能把旧状态写到新配置下。回滚本次 Init，交由宿主重试/回滚配置。
			p.mu.Lock()
			p.host = prevHost
			p.cfg = prevCfg
			p.features = prevFeatures
			p.mu.Unlock()
			pluginsdk.LogWarn("HDHavenSignIn 初始化中止：读取插件状态失败，避免跨账号覆盖历史与缓存", nil)
			return nil, errors.New("读取插件状态失败，已暂停初始化以避免覆盖签到记录；请稍后重试")
		}
	}

	onlyOnce := cfg.OnlyOnce
	if onlyOnce {
		p.mu.Lock()
		p.cfg.OnlyOnce = false
		saved := p.cfg.ToMap()
		p.mu.Unlock()
		startOnce := true
		if api != nil {
			if err := saveConfigPreserving(ctx, api, saved); err != nil {
				// 开关仍以持久化的 true 为准；不启动一次性任务，等待下次 Init 重试消费。
				p.mu.Lock()
				p.cfg.OnlyOnce = true
				p.mu.Unlock()
				startOnce = false
				pluginsdk.LogWarn("HDHavenSignIn 复位一次性开关失败", map[string]any{"error": err.Error()})
			}
		}
		if startOnce {
			// #569：Init 不再等待 runMu 也不设收敛闸门；一次性签到立即在后台获取 runMu 执行。
			// 宿主收敛 Init 不再获取 runMu，因此不会被在途签到阻塞。
			p.scheduleOnceRun("once")
		}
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
		"reason":    req.Reason,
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
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/ping 仅支持 GET 请求")
		}
		return pluginsdk.OK(map[string]any{"pong": true, "version": pluginVer})
	case "/state":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/state 仅支持 GET 请求")
		}
		return pluginsdk.OK(p.panelStateJSON(ctx))
	case "/config":
		if req.Method == http.MethodGet {
			return pluginsdk.OK(p.publicConfigMap())
		}
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("保存配置仅支持 POST 请求")
		}
		var body map[string]any
		if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
			return pluginsdk.Fail("配置格式错误")
		}
		if err := p.saveConfig(ctx, body); err != nil {
			return pluginsdk.Fail("保存配置失败: " + err.Error())
		}
		return pluginsdk.OK(p.publicConfigMap(), "配置已保存并生效")
	case "/cookie/reveal":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("查看 Cookie 仅支持 POST 请求")
		}
		data, err := p.cookieRevealPayload()
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data, "已返回 Cookie 明文")
	case "/run":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/run 仅支持 POST 请求")
		}
		msg, err := p.runSignIn(ctx, "manual")
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/recheck":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/recheck 仅支持 POST 请求")
		}
		msg, err := p.checkRetry(ctx, true)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/refresh":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/refresh 仅支持 POST 请求")
		}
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
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/clear 仅支持 POST 请求")
		}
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
						// DataAction 供宿主声明式回退界面在 ui:esm 未授权时回填当前配置；
						// 缺少它时回退表单仅显示默认值，保存会把 Cookie 等隐藏字段重置。
						DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST", Fields: uiFormFields(),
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
	case clean == "/cookie/reveal" && r.Method == http.MethodPost:
		data, err := p.cookieRevealPayload()
		if err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeProxyOK(w, data, "ok")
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
	// Keep this limit aligned with manifest.http_proxy.max_body_mb (4 MB), while
	// reading one extra byte so an oversized request is rejected explicitly.
	const maxProxyBody = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxProxyBody+1))
	if err != nil {
		return errors.New("读取请求体失败")
	}
	if len(raw) > maxProxyBody {
		return errors.New("请求体过大")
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

// publicConfigMap 返回展示/编辑用配置。真实 Cookie 不回显到自定义 iframe；
// 仅返回固定掩码，前端在未修改时省略该字段，避免覆盖宿主中已保存的密钥。
func (p *Plugin) publicConfigMap() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return publicConfigMapFor(p.cfg)
}

// cookieRevealPayload 仅在用户显式请求时返回真实 Cookie 明文；
// /state 与 /config 始终只返回掩码，避免页面加载或轮询自动把密钥写入 DOM。
func (p *Plugin) cookieRevealPayload() (map[string]any, error) {
	cfg := p.currentConfig()
	if strings.TrimSpace(cfg.Cookie) == "" {
		return nil, errors.New("尚未配置会话 Cookie")
	}
	return map[string]any{
		"cookie":       cfg.Cookie,
		"cookie_chars": len(cfg.Cookie),
		"cookie_mask":  cookieMask,
	}, nil
}

func publicConfigMapFor(cfg Config) map[string]any {
	m := cfg.ToMap()
	m["onlyonce"] = false
	if strings.TrimSpace(cfg.Cookie) != "" {
		m["cookie"] = cookieMask
	} else {
		m["cookie"] = ""
	}
	return m
}

// cookieFingerprint 计算规范化会话 Cookie 的 SHA-256 指纹；空 Cookie 返回空串。
func cookieFingerprint(raw string) string {
	normalized := normalizeCookie(raw)
	if normalized == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// serverFingerprint 计算规范化站点地址的 SHA-256 指纹；站点地址变化时
// 必须与 Cookie 变化一样隔离账号缓存、历史记录和重试队列。
func serverFingerprint(raw string) string {
	normalized, err := normalizeServer(raw)
	if err != nil {
		normalized = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	normalized = strings.ToLower(strings.TrimSpace(normalized))
	if normalized == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// configSnapshot 原子读取配置与账号代际，供请求在完成时判断结果是否仍属于当前账号配置。
func (p *Plugin) configSnapshot() (Config, uint64) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg, p.accountGen
}

// accountGenMatches 判断请求发起后账号配置代际是否保持不变。
func (p *Plugin) accountGenMatches(gen uint64) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.accountGen == gen
}

// clearAccountScopedStateLocked 清理与当前会话 Cookie 绑定的全部状态；调用方必须持有 p.mu 写锁。
// 历史/运行记录、账号缓存与待重试任务均只属于单一账号，切换账号后继续沿用会导致
// 新账号被错误判定为「今日已签到」、继承旧失败次数或把旧账号记录展示给新账号。
func (p *Plugin) clearAccountScopedStateLocked() {
	p.history = []HistoryItem{}
	p.runs = []RunItem{}
	p.account = AccountInfo{}
	p.retry = RetryState{}
	p.accountGen++
}

// retryOverdue 判断待重试任务是否已过期：跨午夜但仍在 24 小时宽限内应保留，
// 以便 23:30 失败后按配置的 1~24 小时间隔在次日继续重试。
func retryOverdue(now time.Time, retry RetryState) bool {
	if !retry.Pending {
		return false
	}
	if retry.NextRetryAt <= 0 {
		return true
	}
	return now.Unix()-retry.NextRetryAt > int64(retryMaxOverdue/time.Second)
}

// saveConfig 合并保存配置：只覆盖请求体中出现的字段，避免 iframe 部分提交清空隐藏字段。
// 请求体中出现的字段做严格校验（非法值直接拒绝），未出现的字段沿用当前已保存配置。
func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	p.mu.RLock()
	old := p.cfg
	p.mu.RUnlock()

	merged := old.ToMap()
	merged["onlyonce"] = false
	for k, v := range body {
		// publicConfigMap exposes a fixed mask for an existing Cookie. Treat an
		// unchanged mask as an omitted field so legacy iframe clients cannot
		// overwrite the real session with the placeholder.
		if k == "cookie" && strings.TrimSpace(mapString(body, "cookie", "")) == cookieMask && !mapBool(body, "cookie_changed", false) {
			continue
		}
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
			return errors.New("签到时间需要合法的 5 段 Vixie Cron 表达式（分 时 日 月 周，支持 *、列表、范围、步长及 jan..dec/sun..sat 缩写，例如 30 8 * * * 或 0 8 * * mon-fri；步长不得超过字段跨度，留空可关闭定时签到）")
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

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host != nil {
		if err := saveConfigPreserving(ctx, host, cfg.ToMap()); err != nil {
			return err
		}
	}
	cookieChanged := normalizeCookie(old.Cookie) != normalizeCookie(cfg.Cookie)
	accountChanged := cookieChanged || old.Server != cfg.Server
	disabledNow := old.Enabled && !cfg.Enabled
	stateChanged := accountChanged
	p.mu.Lock()
	p.cfg = cfg
	if accountChanged {
		// 会话 Cookie 或站点变化后旧账号状态不再可信：账号缓存、历史/运行记录与
		// 待重试任务全部清空并递增账号代际，在途旧请求返回后会被丢弃。
		p.cookieFP = cookieFingerprint(cfg.Cookie)
		p.cookieFPKnown = true
		p.serverFP = serverFingerprint(cfg.Server)
		p.serverFPKnown = true
		p.clearAccountScopedStateLocked()
	}
	if cfg.HistoryDays != old.HistoryDays {
		p.trimHistoryLocked(p.now())
		stateChanged = true
	}
	if p.retry.Pending && (cfg.RetryCount <= 0 || cfg.RetryCount < p.retry.Attempts) {
		p.retry = RetryState{}
		stateChanged = true
	}
	if disabledNow && p.retry.Pending {
		// 禁用后宿主会清空动态 cron，不再存在重试任务，避免界面继续承诺“待重试”。
		p.retry = RetryState{}
		stateChanged = true
	}
	p.mu.Unlock()
	if stateChanged {
		p.flush(ctx)
	}

	pluginsdk.LogInfo("HDHavenSignIn 配置已保存", map[string]any{
		"enabled": cfg.Enabled, "notify": cfg.Notify, "use_proxy": cfg.UseProxy,
		"mode": cfg.Mode, "cron": cfg.Cron, "retry_count": cfg.RetryCount,
		"retry_interval_hours": cfg.RetryIntervalHrs, "history_days": cfg.HistoryDays,
		"configured": strings.TrimSpace(cfg.Cookie) != "", "only_once": onlyOnce,
	})
	if onlyOnce {
		// iframe 保存经 ServeProxyHTTP /config 走 saveConfigPreserving 的 CAS 桥
		//（不会触发宿主再次 Init），保存成功后直接安排一次性任务。
		p.scheduleOnceRun("once")
	}
	return nil
}

// scheduleOnceRun 安排一次后台签到任务。已有排队中/执行中的一次性任务时不重复调度，
// 避免并发 Init/保存触发重复签到请求；任务完成后释放标记，允许后续显式再次触发。
// #569 起 Init 不再等待 runMu，也不再设「等待宿主收敛 Init」闸门：一次性任务直接在后台
// 获取 runMu 执行，而收敛 Init 已不获取 runMu，因此两者不会互相阻塞。
func (p *Plugin) scheduleOnceRun(trigger string) {
	p.onceMu.Lock()
	if p.oncePending {
		p.onceMu.Unlock()
		return
	}
	p.oncePending = true
	p.onceMu.Unlock()
	go func() {
		defer func() {
			p.onceMu.Lock()
			p.oncePending = false
			p.onceMu.Unlock()
		}()
		p.runOnceAsync(trigger)
	}()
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
	return p.signInLocked(ctx, trigger)
}

// checkRetry 检查失败重试队列；manual=true 时总是返回说明文案。
func (p *Plugin) checkRetry(ctx context.Context, manual bool) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg, gen := p.configSnapshot()
	now := p.now()
	p.mu.RLock()
	retry := p.retry
	p.mu.RUnlock()
	if retry.Pending && retryOverdue(now, retry) {
		// 仅清理真正过期的任务（超过计划时间 24 小时）；跨午夜但在宽限期内的
		// 重试任务必须保留，否则 23:30 失败、间隔 2 小时的任务会在 00:00 被丢弃。
		p.mu.Lock()
		if p.retry.Pending && retryOverdue(now, p.retry) {
			p.retry = RetryState{}
		}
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
	return p.signInLockedWith(ctx, cfg, gen, "retry")
}

// signInLocked 在 runMu 已持有的前提下执行一次签到。
func (p *Plugin) signInLocked(ctx context.Context, trigger string) (string, error) {
	cfg, gen := p.configSnapshot()
	return p.signInLockedWith(ctx, cfg, gen, trigger)
}

// signInLockedWith 使用调用时捕获的配置与账号代际执行签到；若请求在途期间
// Cookie/站点被更换（代际变化），旧账号响应一律丢弃，不写入历史、重试或账号缓存。
func (p *Plugin) signInLockedWith(ctx context.Context, cfg Config, gen uint64, trigger string) (string, error) {
	now := p.now()
	today := now.Format("2006-01-02")
	stamp := now.Format("2006-01-02 15:04:05")

	if strings.TrimSpace(cfg.Cookie) == "" {
		msg := "未配置栖影会话 Cookie：请在浏览器登录栖影后复制请求头 Cookie 粘贴到插件配置"
		if !p.appendRunIfGen(gen, RunItem{Action: "signin", Trigger: trigger, Status: "error", Time: stamp, Summary: "未配置会话 Cookie"}) {
			return "", errConfigChanged
		}
		p.flush(ctx)
		return "", errors.New(msg)
	}

	// 当日已经签到成功/已签到 → 跳过，不重复请求签到接口。
	if status, ok := p.signedToday(today); ok {
		msg := "今日已签到（" + status + "），无需重复签到"
		// 记录一条跳过运行记录，使「立即签到一次」后台轮询能检测到状态变化并给出完成反馈。
		p.mu.Lock()
		if p.accountGen != gen {
			p.mu.Unlock()
			return "", errConfigChanged
		}
		p.runs = append([]RunItem{{
			ID: newRunID(now), Action: "signin", Trigger: trigger, Status: "ok", Time: stamp,
			Summary: "今日已签到，跳过重复签到", Detail: msg,
		}}, p.runs...)
		if len(p.runs) > maxRuns {
			p.runs = p.runs[:maxRuns]
		}
		p.mu.Unlock()
		p.flush(ctx)
		pluginsdk.LogInfo("HDHavenSignIn 今日已签到，跳过重复请求", map[string]any{"trigger": trigger})
		return msg, nil
	}

	mode := normalizeMode(cfg.Mode)
	res, aerr := p.checkin(ctx, cfg, mode)
	if !p.accountGenMatches(gen) {
		pluginsdk.LogWarn("HDHavenSignIn 丢弃旧账号的签到响应：配置已变更", map[string]any{"trigger": trigger})
		return "", errConfigChanged
	}
	if aerr != nil {
		return p.handleSignInFailure(ctx, cfg, gen, trigger, mode, today, now, aerr)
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
	if p.accountGen != gen {
		p.mu.Unlock()
		return "", errConfigChanged
	}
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
		if p.accountGen == gen {
			p.account = acc
			p.mu.Unlock()
			p.flush(ctx)
		} else {
			p.mu.Unlock()
		}
	}
	if !p.accountGenMatches(gen) {
		pluginsdk.LogWarn("HDHavenSignIn 丢弃旧账号的签到后刷新结果：配置已变更", map[string]any{"trigger": trigger})
		return "", errConfigChanged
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
func (p *Plugin) handleSignInFailure(ctx context.Context, cfg Config, gen uint64, trigger, mode, today string, now time.Time, aerr *apiError) (string, error) {
	stamp := now.Format("2006-01-02 15:04:05")

	p.mu.Lock()
	if p.accountGen != gen {
		p.mu.Unlock()
		return "", errConfigChanged
	}
	// priorAttempts 保留跨午夜重试链的累计次数：若旧失败记录在昨天，仍按连续尝试计数。
	priorAttempts := 0
	if p.retry.Pending {
		priorAttempts = p.retry.Attempts
	}
	failCount := 1
	for _, h := range p.history {
		if h.Day == today && !h.Already && strings.Contains(h.Status, "失败") {
			failCount++
		}
	}
	if priorAttempts+1 > failCount {
		failCount = priorAttempts + 1
	}
	retryScheduled := false
	// 禁用态不会上报重试 cron 且 OnCron 直接返回，因此绝不能在禁用时承诺自动重试。
	if aerr.isRetryable() && cfg.Enabled && cfg.RetryCount > 0 && failCount <= cfg.RetryCount {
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
	if cfg.Notify && p.accountGenMatches(gen) {
		p.sendResultNotify(ctx, cfg, false, mode, 0, message)
	}
	return "", errors.New(message)
}

// signedToday 判断今天是否已有成功/已签到的历史记录。
func (p *Plugin) signedToday(today string) (string, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.account.CheckinToday && strings.HasPrefix(strings.TrimSpace(p.account.UpdatedAt), today) {
		return "站点已签到", true
	}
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
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg, gen := p.configSnapshot()
	if strings.TrimSpace(cfg.Cookie) == "" {
		return AccountInfo{}, errors.New("未配置栖影会话 Cookie")
	}
	acc, aerr := p.getAccount(ctx, cfg)
	if !p.accountGenMatches(gen) {
		pluginsdk.LogWarn("HDHavenSignIn 丢弃旧账号的刷新响应：配置已变更", nil)
		return AccountInfo{}, errConfigChanged
	}
	if aerr != nil {
		if !p.appendRunIfGen(gen, RunItem{
			Action: "refresh", Trigger: "manual", Status: "error",
			Time: p.now().Format("2006-01-02 15:04:05"), Summary: "刷新账号信息失败", Detail: aerr.Error(),
		}) {
			return AccountInfo{}, errConfigChanged
		}
		p.flush(ctx)
		pluginsdk.LogWarn("HDHavenSignIn 刷新账号信息失败", map[string]any{"kind": string(aerr.Kind), "error": aerr.Error()})
		return AccountInfo{}, errors.New(aerr.Error())
	}
	now := p.now()
	p.mu.Lock()
	if p.accountGen != gen {
		p.mu.Unlock()
		return AccountInfo{}, errConfigChanged
	}
	p.account = acc
	p.runs = append([]RunItem{{
		ID: newRunID(now), Action: "refresh", Trigger: "manual", Status: "ok",
		Time:    now.Format("2006-01-02 15:04:05"),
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
	p.runMu.Lock()
	defer p.runMu.Unlock()
	pluginsdk.LogInfo("HDHavenSignIn 清空签到记录", nil)
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	p.history = []HistoryItem{}
	p.runs = []RunItem{}
	p.retry = RetryState{}
	p.mu.Unlock()
	return p.flushLocked(ctx)
}

// dropStaleRetry 清理过期或禁用态遗留的重试状态（重启后）。
func (p *Plugin) dropStaleRetry(ctx context.Context) {
	now := p.now()
	p.mu.Lock()
	enabled := p.cfg.Enabled
	stale := p.retry.Pending && (!enabled || retryOverdue(now, p.retry))
	if stale {
		p.retry = RetryState{}
	}
	p.mu.Unlock()
	if stale {
		pluginsdk.LogInfo("HDHavenSignIn 清理过期或禁用态重试状态", map[string]any{"enabled": enabled})
		p.flush(ctx)
	}
}

// appendRunIfGen 仅在账号代际仍一致时追加运行记录，避免旧账号响应写入新账号状态。
func (p *Plugin) appendRunIfGen(gen uint64, item RunItem) bool {
	if item.ID == "" {
		item.ID = newRunID(p.now())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.accountGen != gen {
		return false
	}
	p.runs = append([]RunItem{item}, p.runs...)
	if len(p.runs) > maxRuns {
		p.runs = p.runs[:maxRuns]
	}
	return true
}

// ==================== 持久化 ====================

func (p *Plugin) loadKV(ctx context.Context) bool {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return false
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ok := true
	var hist []HistoryItem
	var runs []RunItem
	var acc AccountInfo
	var retry RetryState
	var fp, serverFP string
	var histFound, runsFound, accFound, retryFound, fpFound, serverFPFound bool

	if found, err := host.KVGet(lctx, kvHistoryKey, &hist); err == nil && found {
		histFound = true
		if len(hist) > maxHistory {
			hist = hist[:maxHistory]
		}
	} else if err != nil {
		ok = false
		pluginsdk.LogWarn("HDHavenSignIn 读取签到记录失败", map[string]any{"error": err.Error()})
	}

	if found, err := host.KVGet(lctx, kvRunsKey, &runs); err == nil && found {
		runsFound = true
		if len(runs) > maxRuns {
			runs = runs[:maxRuns]
		}
	} else if err != nil {
		ok = false
		pluginsdk.LogWarn("HDHavenSignIn 读取运行记录失败", map[string]any{"error": err.Error()})
	}

	if found, err := host.KVGet(lctx, kvAccountKey, &acc); err == nil && found {
		accFound = true
	} else if err != nil {
		ok = false
	}

	if found, err := host.KVGet(lctx, kvRetryKey, &retry); err == nil && found {
		retryFound = true
	} else if err != nil {
		ok = false
	}

	if found, err := host.KVGet(lctx, kvCookieFPKey, &fp); err == nil && found {
		fpFound = true
	} else if err != nil {
		ok = false
		pluginsdk.LogWarn("HDHavenSignIn 读取账号绑定指纹失败", map[string]any{"error": err.Error()})
	}
	if found, err := host.KVGet(lctx, kvServerFPKey, &serverFP); err == nil && found {
		serverFPFound = true
	} else if err != nil {
		ok = false
		pluginsdk.LogWarn("HDHavenSignIn 读取站点绑定指纹失败", map[string]any{"error": err.Error()})
	}
	if !ok {
		// Fail closed: preserve the in-memory snapshot and never write an empty
		// state back over a potentially recoverable KV read failure.
		return false
	}
	p.mu.Lock()
	p.history = nil
	p.runs = nil
	p.account = AccountInfo{}
	p.retry = RetryState{}
	p.cookieFP = ""
	p.cookieFPKnown = false
	p.serverFP = ""
	p.serverFPKnown = false
	if histFound {
		p.history = hist
	}
	if runsFound {
		p.runs = runs
	}
	if accFound {
		p.account = acc
	}
	if retryFound {
		p.retry = retry
	}
	if fpFound {
		p.cookieFP, p.cookieFPKnown = fp, true
	}
	if serverFPFound {
		p.serverFP, p.serverFPKnown = serverFP, true
	}
	p.mu.Unlock()
	return ok
}

// bindCookieFingerprint 将当前 Cookie 与账号状态绑定：指纹变化时清空旧账号状态，
// 首次升级（尚无指纹）时仅记录当前指纹、保留历史。仅在全部 KV 读取成功时落盘，
// 避免读取失败后把空状态写回覆盖旧数据。
func (p *Plugin) bindAccountFingerprint(ctx context.Context, cookie, server string, stateAvailable bool) bool {
	fp := cookieFingerprint(cookie)
	sfp := serverFingerprint(server)
	p.mu.Lock()
	wasCookieKnown := p.cookieFPKnown
	wasServerKnown := p.serverFPKnown
	changed := (wasCookieKnown && p.cookieFP != fp) || (wasServerKnown && p.serverFP != sfp)
	wasKnown := wasCookieKnown && wasServerKnown
	p.cookieFP = fp
	p.cookieFPKnown = true
	p.serverFP = sfp
	p.serverFPKnown = true
	if changed {
		p.clearAccountScopedStateLocked()
	}
	p.mu.Unlock()
	if changed {
		pluginsdk.LogInfo("HDHavenSignIn 检测到会话 Cookie 变更，已清理旧账号缓存、记录与待重试任务", nil)
	}
	if changed || !wasKnown || !stateAvailable {
		p.flush(ctx)
	}
	return changed
}

// bindCookieFingerprint 保留旧测试/调用方兼容，默认站点地址不参与旧式调用。
func (p *Plugin) bindCookieFingerprint(ctx context.Context, cookie string, stateAvailable bool) bool {
	return p.bindAccountFingerprint(ctx, cookie, DefaultServer, stateAvailable)
}

func (p *Plugin) flush(ctx context.Context) error {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	return p.flushLocked(ctx)
}

// flushLocked 在 ioMu 已持有的前提下持久化当前状态快照。
func (p *Plugin) flushLocked(ctx context.Context) error {
	p.mu.RLock()
	host := p.host
	hist := append([]HistoryItem(nil), p.history...)
	runs := append([]RunItem(nil), p.runs...)
	acc := p.account
	retry := p.retry
	// 指纹与状态必须在同一把锁下取快照，否则账号切换时可能把旧账号的
	// history/account 与新账号指纹拼在一次写入里。
	cookieFP := p.cookieFP
	serverFP := p.serverFP
	p.mu.RUnlock()
	if host == nil {
		return nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	var errs []error
	for _, kv := range []struct {
		key string
		val any
	}{
		{kvHistoryKey, hist},
		{kvRunsKey, runs},
		{kvAccountKey, acc},
		{kvRetryKey, retry},
		{kvCookieFPKey, cookieFP},
		{kvServerFPKey, serverFP},
	} {
		if err := host.KVSet(wctx, kv.key, kv.val); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", kv.key, err))
			pluginsdk.LogWarn("HDHavenSignIn 写入插件数据失败", map[string]any{"key": kv.key, "error": err.Error()})
		}
	}
	return errors.Join(errs...)
}

func (p *Plugin) cookieFingerprintValue() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cookieFP
}

func (p *Plugin) serverFingerprintValue() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.serverFP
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
