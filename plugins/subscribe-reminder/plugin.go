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

const (
	pluginID        = "SubscribeReminder"
	pluginName      = "订阅提醒"
	pluginVersion   = "1.1.10"
	pluginBinary    = "subscribereminder"
	pluginOrder     = 33
	pluginAuthLevel = 1
	minCoreVersion  = "1.0.19-0"
	pluginAuthor    = "DONG-Web-G"
	authorURL       = "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins"
	pluginLabel     = "订阅,提醒,通知,TMDB"
	pluginDesc      = "推送当天订阅更新内容：按订阅类型与消息类型推送当天播出的电视剧集与上映电影；移植自 thsrite/MoviePilot-Plugins 的 SubscribeReminder v2.0.0（上游作者 thsrite）。"

	// Upstream get_service() service id / name and the run action used by Neo cron metadata.
	jobDailyID     = "SubscribeReminder"
	jobDailyName   = "订阅提醒定时服务"
	jobDailyAction = "/run"

	defaultOnceDelay = 3 * time.Second
	maxProxyBody     = 4 << 20
)

// hostAPI is the subset of HostClient used by this plugin.
// 配置持久化统一经 configCASHost（ConfigGetWithRevision + ConfigSaveIfMatch）完成，
// 不暴露无条件整表覆盖的 ConfigSave，避免误用盲写覆盖并发修改或丢失未知键。
type hostAPI interface {
	ListAllSubscribes(ctx context.Context, username string) ([]pluginsdk.SubscribeItem, error)
	ConvertMediaIdentity(ctx context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error)
	GetTMDBTVEpisodesWithOptions(ctx context.Context, tmdbID int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error)
	GetTMDBMetadata(ctx context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
	GetDoubanMetadata(ctx context.Context, doubanID string, mediaType string) (*pluginsdk.DoubanMetadataResponse, error)
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
}

var _ hostAPI = (*pluginsdk.HostClient)(nil)

// Plugin implements pluginsdk.Plugin / CronPlugin / RuntimeStatusPlugin / HTTPProxyPlugin.
type Plugin struct {
	mu sync.RWMutex

	host hostAPI
	cfg  Config

	now       func() time.Time
	loc       *time.Location
	randIndex func(int) int
	onceDelay time.Duration

	onceMu     sync.Mutex
	onceCancel context.CancelFunc
	onceWG     sync.WaitGroup
	onceArmed  *onceArm
	onceSeq    uint64

	runMu  sync.Mutex
	saveMu sync.Mutex

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

// onceArm records the normalized configuration that armed a pending Init-path
// one-time run. The host re-invokes Init once after a plugin rewrites its own
// config during Init (SavePluginConfig catch-up); that single follow-up Init
// must not cancel the run that was just armed.
type onceArm struct {
	configKey string
	converged bool
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
)

// NewPlugin constructs a SubscribeReminder plugin instance.
func NewPlugin() *Plugin {
	p := &Plugin{
		now:       time.Now,
		loc:       loadPluginLocation(),
		onceDelay: defaultOnceDelay,
		cfg:       DefaultConfig(),
	}
	p.randIndex = p.defaultRandIndex
	return p
}

func loadPluginLocation() *time.Location {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.Local
}

func builtinManifest() pluginsdk.Manifest {
	m := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   minCoreVersion,
		Description:      pluginDesc,
		Author:           pluginAuthor,
		AuthorURL:        authorURL,
		Icon:             "icon.png",
		Label:            pluginLabel,
		Order:            pluginOrder,
		AuthLevel:        pluginAuthLevel,
		Binary:           pluginBinary,
		Permissions: []string{
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermSubscribeRead,
			pluginsdk.PermMetadataRead,
			pluginsdk.PermNotifySend,
			pluginsdk.PermUIESM,
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/index.html",
			MountProtocol: pluginsdk.MountProtocolIframe,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      4,
			MaxConcurrency: 4,
		},
		ActionRoutes: []pluginsdk.ActionRouteSpec{
			{
				Prefix:         jobDailyAction,
				MinRole:        "admin",
				TimeoutSeconds: 300,
			},
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 128},
		CronJobs: []pluginsdk.CronJobSpec{
			{
				ID:          jobDailyID,
				Name:        jobDailyName,
				Expr:        "0 9 * * *",
				Action:      jobDailyAction,
				Description: "每日按配置时间推送当天订阅更新内容",
			},
		},
	}
	m.Normalize()
	return m
}

// Manifest prefers the packaged manifest.yaml so runtime and tests share one source of truth.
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

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.clone()
}

func (p *Plugin) currentHost() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

// Init implements pluginsdk.Plugin.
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
	rawCfg := req.Config
	cfg := parseConfigMap(rawCfg)
	// 默认消息类型已改为「订阅」；旧配置遗留的 msgtype=Plugin/插件 做一次性迁移。
	// 内部标记键 msgtype_migrated_v2 避免每次 Init 重复覆盖；标记存在后尊重用户显式选择 Plugin。
	migrated, writeMarker := planMsgTypeMigration(rawCfg)
	if migrated {
		cfg.MsgType = defaultMsgTypeName
	}
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false
	cfgKey := onceConfigKey(cfg)

	// #563：宿主显式 reason 优先。
	//   - config_convergence：仅应用配置并返回运行态，保留一次性任务、跳过取消/ConfigSave；直接返回；
	//   - 其它非空 reason（startup/user_save/reload）：按原有语义处理一次性开关，不再使用收敛启发式；
	//   - 空 reason（旧宿主 v1.0.17）：保留 consumeOnceConvergence 启发式兜底。
	reason := strings.TrimSpace(req.Reason)
	convergence := reason == pluginsdk.InitReasonConfigConvergence
	converged := false
	if convergence {
		converged = p.markOnceConverged()
		p.mu.Lock()
		p.host = api
		p.cfg = cfg.clone()
		p.mu.Unlock()
		if migrated {
			logWarn("订阅提醒消息类型迁移：遗留「插件」(Plugin) 将改为「订阅」(Subscribe)；config_convergence Init 不写配置，将在下次真实 Init 时持久化", map[string]any{"init_reason": reason})
		}
		p.logInitComplete(cfg, onlyOnce, reason, converged, migrated)
		return &pluginsdk.InitResponse{
			OK:       true,
			Enabled:  cfg.Enabled,
			CronJobs: p.cronJobsFor(cfg),
		}, nil
	}

	// The host's SavePluginConfig calls Init again after a plugin rewrites its
	// config during Init (e.g. our onlyonce reset). Preserve the freshly armed
	// run for that single convergence Init; any real config change, a third
	// no-op Init, Stop or a cancellation still clears it.
	if reason == "" {
		converged = p.consumeOnceConvergence(onlyOnce, cfgKey)
	}
	if onlyOnce {
		// Upstream init_plugin() calls stop_service() first. A new onlyonce
		// request always replaces an older pending run.
		p.cancelOnce()
	}

	p.mu.Lock()
	p.host = api
	p.cfg = cfg.clone()
	p.mu.Unlock()

	if onlyOnce {
		switch {
		case api == nil:
			p.mu.Lock()
			p.cfg.OnlyOnce = true
			p.mu.Unlock()
			logWarn("订阅提醒一次性任务未执行：宿主未连接", nil)
		default:
			if err := saveConfigPreserving(ctx, api, buildInitConfigForSave(rawCfg, cfg)); err != nil {
				// Upstream init_plugin() persists the reset before starting the
				// scheduler, so a persistence exception aborts the one-time run.
				// Keep the same fail-closed outcome here (and never fail Init).
				// A non-exception false return is not checked upstream, but
				// preserving the flag avoids replaying a run after a restart.
				p.mu.Lock()
				p.cfg.OnlyOnce = true
				p.mu.Unlock()
				logWarn("订阅提醒复位一次性开关失败，本次不执行: "+err.Error(), nil)
			} else {
				logInfo("订阅提醒服务启动，立即运行一次", nil)
				p.scheduleOnceArmed(cfgKey)
			}
		}
	} else {
		// 迁移标记/遗留消息类型回写（仅 onlyonce=false 路径；与 onlyonce 复位共用一次落盘）。
		if writeMarker || migrated {
			if api != nil {
				if err := saveConfigPreserving(ctx, api, buildInitConfigForSave(rawCfg, cfg)); err != nil {
					logWarn("订阅提醒消息类型迁移写回配置失败（本次运行仍按「订阅」处理，下次 Init 重试）: "+err.Error(), nil)
				}
			} else if migrated {
				logWarn("订阅提醒消息类型迁移未持久化：宿主未连接", nil)
			}
		}
		if !converged {
			// Real Init with onlyonce=false (or the second no-op Init after the
			// convergence Init) cancels any stale pending run.
			p.cancelOnce()
		} else {
			logInfo("订阅提醒一次性任务保留：检测到宿主配置收敛（仅 onlyonce 复位）", nil)
		}
	}

	p.logInitComplete(cfg, onlyOnce, reason, converged, migrated)
	return &pluginsdk.InitResponse{
		OK:       true,
		Enabled:  cfg.Enabled,
		CronJobs: p.cronJobsFor(cfg),
	}, nil
}

// logInitComplete 输出 Init 诊断日志，并在有效消息类型为 Plugin 时给出 WARN。
func (p *Plugin) logInitComplete(cfg Config, onlyOnce bool, reason string, onlyOnceKept, migrated bool) {
	if cfg.Enabled {
		if _, ok := parseHourValue(cfg.Time); !ok {
			logError("订阅提醒时间配置无效："+pyStr(cfg.Time), nil)
		}
	}
	messageType := resolveMessageType(cfg.MsgType)
	p.warnIfPluginMessageType("init", messageType)
	logInfo("SubscribeReminder 初始化完成", map[string]any{
		"enabled":          cfg.Enabled,
		"time":             pyStr(cfg.Time),
		"subtype":          pyStr(cfg.Subtype),
		"msgtype":          messageType.Name,
		"only_once":        onlyOnce,
		"only_once_kept":   onlyOnceKept,
		"msgtype_migrated": migrated,
		"init_reason":      reason,
		"cron_count":       len(p.cronJobsFor(cfg)),
	})
}

// warnIfPluginMessageType 在有效消息类型解析为「插件」(Plugin) 时记录 WARN，
// 说明宿主 Fail-Closed 行为与 MeowMsg 等插件转发的限制。
func (p *Plugin) warnIfPluginMessageType(stage string, messageType messageTypeDef) {
	if messageType.Name != msgTypePluginName {
		return
	}
	logWarn("订阅提醒消息类型为「插件」(Plugin)：宿主「插件」通知分类默认继承「系统」= 仅管理员（Fail-Closed），不会广播 notice.message 给 MeowMsg 等插件转发；如需转发请改选「订阅」，或在宿主通知场景开关/通知渠道中将「插件」显式设为全部范围并开启对应渠道。", map[string]any{
		"stage":   stage,
		"msgtype": messageType.Name,
	})
}

// Stop implements pluginsdk.Plugin. A pending one-time timer is cancelled.
func (p *Plugin) Stop(context.Context) error {
	p.cancelOnce()
	logInfo("SubscribeReminder 插件已停止", nil)
	return nil
}

// RuntimeStatus implements pluginsdk.RuntimeStatusPlugin. The host calls this
// after a bridge ConfigSave so dynamic cron reflects the new enabled/time.
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	cfg := p.currentConfig()
	return cfg.Enabled, nil, p.cronJobsFor(cfg)
}

// cronJobsFor mirrors get_service(): only enabled + valid hour registers
// `0 {hour} * * *` under the upstream service id. A non-nil empty slice clears
// host dynamic cron (disabled or invalid hour).
func (p *Plugin) cronJobsFor(cfg Config) []pluginsdk.CronJobSpec {
	jobs := []pluginsdk.CronJobSpec{}
	if !cfg.Enabled {
		return jobs
	}
	hour, ok := parseHourValue(cfg.Time)
	if !ok {
		return jobs
	}
	jobs = append(jobs, pluginsdk.CronJobSpec{
		ID:          jobDailyID,
		Name:        jobDailyName,
		Expr:        fmt.Sprintf("0 %d * * *", hour),
		Action:      jobDailyAction,
		Description: "每日按配置时间推送当天订阅更新内容",
	})
	return jobs
}

// OnCron implements pluginsdk.CronPlugin. The host invokes OnCron with the job
// id; "/run" is accepted as a fallback for action-based dispatchers.
func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	logInfo("SubscribeReminder 定时任务触发", map[string]any{"job_id": jobID})
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch jobID {
	case jobDailyID, jobDailyAction:
		if _, ok := parseHourValue(cfg.Time); !ok {
			logError("订阅提醒时间配置无效："+pyStr(cfg.Time), nil)
			return nil
		}
		return p.runReminder(ctx)
	default:
		return nil
	}
}

func (p *Plugin) runReminder(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.runMu.Lock()
	defer p.runMu.Unlock()
	return p.sendReminder(ctx)
}

// onceConfigKey renders the normalized known config used to recognize the
// host's convergence Init. Unknown raw keys are ignored and onlyonce is fixed
// to false so JSON number shape differences do not break the comparison.
func onceConfigKey(cfg Config) string {
	m := cfg.ToMap()
	m["onlyonce"] = false
	raw, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(raw)
}

// consumeOnceConvergence marks the single host catch-up Init (onlyonce reset
// from true to false, all other normalized keys unchanged) and reports whether
// the pending run must be preserved.
func (p *Plugin) consumeOnceConvergence(onlyOnce bool, cfgKey string) bool {
	if onlyOnce || cfgKey == "" {
		return false
	}
	p.onceMu.Lock()
	defer p.onceMu.Unlock()
	if p.onceArmed == nil || p.onceArmed.converged || p.onceCancel == nil || p.onceArmed.configKey != cfgKey {
		return false
	}
	p.onceArmed.converged = true
	return true
}

// markOnceConverged 记录显式 reason=config_convergence 的收敛 Init 已到达：
// 保留刚安排的一次性任务并标记已收敛；返回是否存在待执行的一次性任务。
func (p *Plugin) markOnceConverged() bool {
	p.onceMu.Lock()
	defer p.onceMu.Unlock()
	if p.onceArmed == nil || p.onceCancel == nil {
		return false
	}
	p.onceArmed.converged = true
	return true
}

func (p *Plugin) scheduleOnce() {
	p.scheduleOnceWithArm("")
}

// scheduleOnceArmed schedules an Init-path one-time run and records the config
// snapshot used to recognize the host's single convergence Init.
func (p *Plugin) scheduleOnceArmed(cfgKey string) {
	p.scheduleOnceWithArm(cfgKey)
}

func (p *Plugin) scheduleOnceWithArm(cfgKey string) {
	p.cancelOnce()
	ctx, cancel := context.WithCancel(context.Background())
	p.onceMu.Lock()
	p.onceSeq++
	seq := p.onceSeq
	p.onceCancel = cancel
	if cfgKey != "" {
		p.onceArmed = &onceArm{configKey: cfgKey}
	} else {
		p.onceArmed = nil
	}
	p.onceWG.Add(1)
	p.onceMu.Unlock()

	delay := p.onceDelay
	if delay <= 0 {
		delay = defaultOnceDelay
	}
	go func() {
		defer p.onceWG.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			p.markOnceStarted(seq)
		case <-ctx.Done():
			p.finishOnce(seq)
			cancel()
			return
		}
		if err := p.runReminder(ctx); err != nil {
			logError("订阅提醒一次性执行失败："+err.Error(), nil)
		}
		cancel()
		p.finishOnce(seq)
	}()
}

// markOnceStarted clears the pending arm when the timer actually fires. A run
// that has started is no longer a pending one-time task and must not be
// preserved by a convergence Init.
func (p *Plugin) markOnceStarted(seq uint64) {
	p.onceMu.Lock()
	if p.onceSeq == seq {
		p.onceArmed = nil
	}
	p.onceMu.Unlock()
}

// finishOnce clears the run handle only when it still belongs to this goroutine,
// so a completed older run can never clear a newer armed schedule.
func (p *Plugin) finishOnce(seq uint64) {
	p.onceMu.Lock()
	if p.onceSeq == seq {
		p.onceArmed = nil
		p.onceCancel = nil
	}
	p.onceMu.Unlock()
}

func (p *Plugin) cancelOnce() {
	p.onceMu.Lock()
	cancel := p.onceCancel
	p.onceCancel = nil
	p.onceArmed = nil
	p.onceSeq++
	p.onceMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *Plugin) stateMap() map[string]any {
	cfg := p.currentConfig()
	out := cfg.ToMap()
	hour, valid := parseHourValue(cfg.Time)
	selected := selectedTypes(cfg.Subtype)
	effective := make([]string, 0, 2)
	if selected["movie"] {
		effective = append(effective, "movie")
	}
	if selected["tv"] {
		effective = append(effective, "tv")
	}
	messageType := resolveMessageType(cfg.MsgType)
	out["version"] = pluginVersion
	out["hour_valid"] = valid
	out["effective_subtype"] = effective
	out["effective_msgtype"] = messageType.Value
	out["effective_msgtype_name"] = messageType.Name
	if valid {
		out["cron"] = fmt.Sprintf("0 %d * * *", hour)
	} else {
		out["cron"] = ""
	}
	return out
}

// saveConfig applies a config save: merges partial updates, persists the five
// upstream keys (onlyonce always reset), and schedules the one-time run when
// requested. The reset is persisted before any run, mirroring init_plugin().
// Pending runs are only cancelled after a successful save; a failed save keeps
// the old config and the old pending run intact.
func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}

	merged := mergeConfigMap(p.currentConfig().ToMap(), body)
	cfg := parseConfigMap(merged)
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false

	host := p.currentHost()
	if host == nil {
		// A save without a host cannot be persisted. Fail closed instead of
		// scheduling a run against a configuration that was never stored, and
		// leave any old pending run untouched.
		logWarn("订阅提醒配置保存失败：宿主未连接，保留当前配置与待执行任务", nil)
		return errors.New("宿主未连接，无法保存配置")
	}
	// saveConfig 是用户显式保存：尊重用户选择的 msgtype（包括 Plugin），并写入迁移标记，
	// 使后续 Init 不再把显式 Plugin 当作遗留配置迁移。
	toSave := cfg.ToMap()
	toSave[msgTypeMigratedKey] = true
	// 只面向最新宿主：ConfigGetWithRevision + ConfigSaveIfMatch（If-Match CAS），
	// 在宿主持久化表最新内容之上叠加已知键，保留未知键且不覆盖并发修改。
	if err := saveConfigPreserving(ctx, host, toSave); err != nil {
		return err
	}
	p.mu.Lock()
	p.cfg = cfg.clone()
	p.mu.Unlock()

	if cfg.Enabled {
		if _, ok := parseHourValue(cfg.Time); !ok {
			logError("订阅提醒时间配置无效："+pyStr(cfg.Time), nil)
		}
	}
	messageType := resolveMessageType(cfg.MsgType)
	p.warnIfPluginMessageType("save", messageType)
	logInfo("SubscribeReminder 配置已保存", map[string]any{
		"enabled":    cfg.Enabled,
		"time":       pyStr(cfg.Time),
		"subtype":    pyStr(cfg.Subtype),
		"msgtype":    messageType.Name,
		"only_once":  onlyOnce,
		"cron_count": len(p.cronJobsFor(cfg)),
	})
	if onlyOnce {
		logInfo("订阅提醒服务启动，立即运行一次", nil)
		p.scheduleOnce()
	} else {
		// A successful save with onlyonce=false clears any pending run (including
		// one armed by an earlier Init convergence).
		p.cancelOnce()
	}
	return nil
}

// HandleAction implements pluginsdk.Plugin. There is no upstream get_api; the
// action surface is limited to Neo runtime/UI compatibility endpoints.
func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	switch req.Action {
	case "/ping":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/ping 仅支持 GET 请求")
		}
		return pluginsdk.OK(map[string]any{"pong": true, "version": pluginVersion})
	case "/state":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/state 仅支持 GET 请求")
		}
		return pluginsdk.OK(p.stateMap())
	case "/config":
		if req.Method == http.MethodGet {
			return pluginsdk.OK(p.currentConfig().ToMap())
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
		return pluginsdk.OK(p.stateMap(), "配置已保存并生效")
	case jobDailyAction:
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/run 仅支持 POST 请求")
		}
		if err := p.runReminder(ctx); err != nil {
			return pluginsdk.Fail("执行订阅提醒失败: " + err.Error())
		}
		return pluginsdk.OK(nil, "订阅提醒已执行")
	default:
		return pluginsdk.Fail("未知动作")
	}
}

// ServeProxyHTTP handles host http_proxy iframe requests (path stripped of /_proxy).
func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		logInfo("SubscribeReminder 代理请求", map[string]any{"path": clean, "method": r.Method})
	}
	switch {
	case clean == "/ping" && r.Method == http.MethodGet:
		writeProxyOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		writeProxyOK(w, p.stateMap(), "ok")
	case clean == "/config" && r.Method == http.MethodGet:
		writeProxyOK(w, p.currentConfig().ToMap(), "ok")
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
		writeProxyOK(w, p.stateMap(), "配置已保存并生效")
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
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxProxyBody+1))
	if err != nil {
		return errors.New("读取请求体失败")
	}
	if len(raw) > maxProxyBody {
		return errors.New("请求体超过 4 MB 限制")
	}
	if strings.TrimSpace(string(raw)) == "" {
		return errors.New("请求体为空")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("请求体 JSON 格式错误: %w", err)
	}
	return nil
}
