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
	pluginVersion   = "1.0.1"
	pluginBinary    = "subscribereminder"
	pluginOrder     = 33
	pluginAuthLevel = 1
	minCoreVersion  = "1.0.16"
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
type hostAPI interface {
	ConfigSave(ctx context.Context, cfg map[string]any) error
	ListAllSubscribes(ctx context.Context, username string) ([]pluginsdk.SubscribeItem, error)
	SearchMedia(ctx context.Context, req pluginsdk.MediaSearchRequest) (*pluginsdk.MediaSearchResponse, error)
	GetTMDBTVEpisodes(ctx context.Context, tmdbID int, season *int) (*pluginsdk.TMDBTVEpisodesResponse, error)
	GetTMDBMetadata(ctx context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
	MatchTMDBMetadata(ctx context.Context, req pluginsdk.TMDBMatchRequest) (*pluginsdk.TMDBMetadataResponse, error)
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

	runMu  sync.Mutex
	saveMu sync.Mutex

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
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
	// Upstream init_plugin() calls stop_service() first, cancelling any pending
	// one-time run from a previous configuration.
	p.cancelOnce()

	cfg := parseConfigMap(req.Config)
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false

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
			pluginsdk.LogWarn("订阅提醒一次性任务未执行：宿主未连接", nil)
		default:
			if err := api.ConfigSave(ctx, cfg.ToMap()); err != nil {
				// Upstream init_plugin() persists the reset before starting the
				// scheduler, so a persistence exception aborts the one-time run.
				// Keep the same fail-closed outcome here (and never fail Init).
				// A non-exception false return is not checked upstream, but
				// preserving the flag avoids replaying a run after a restart.
				p.mu.Lock()
				p.cfg.OnlyOnce = true
				p.mu.Unlock()
				pluginsdk.LogWarn("订阅提醒复位一次性开关失败，本次不执行: "+err.Error(), nil)
			} else {
				pluginsdk.LogInfo("订阅提醒服务启动，立即运行一次", nil)
				p.scheduleOnce()
			}
		}
	}

	if cfg.Enabled {
		if _, ok := parseHourValue(cfg.Time); !ok {
			pluginsdk.LogError("订阅提醒时间配置无效："+pyStr(cfg.Time), nil)
		}
	}
	pluginsdk.LogInfo("SubscribeReminder 初始化完成", map[string]any{
		"enabled":    cfg.Enabled,
		"time":       pyStr(cfg.Time),
		"subtype":    pyStr(cfg.Subtype),
		"msgtype":    resolveMessageType(cfg.MsgType).Name,
		"only_once":  onlyOnce,
		"cron_count": len(p.cronJobsFor(cfg)),
	})
	return &pluginsdk.InitResponse{
		OK:       true,
		Enabled:  cfg.Enabled,
		CronJobs: p.cronJobsFor(cfg),
	}, nil
}

// Stop implements pluginsdk.Plugin. A pending one-time timer is cancelled.
func (p *Plugin) Stop(context.Context) error {
	p.cancelOnce()
	pluginsdk.LogInfo("SubscribeReminder 插件已停止", nil)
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
	pluginsdk.LogInfo("SubscribeReminder 定时任务触发", map[string]any{"job_id": jobID})
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	switch jobID {
	case jobDailyID, jobDailyAction:
		if _, ok := parseHourValue(cfg.Time); !ok {
			pluginsdk.LogError("订阅提醒时间配置无效："+pyStr(cfg.Time), nil)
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

func (p *Plugin) scheduleOnce() {
	p.cancelOnce()
	ctx, cancel := context.WithCancel(context.Background())
	p.onceMu.Lock()
	p.onceCancel = cancel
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
		case <-ctx.Done():
			cancel()
			return
		}
		if err := p.runReminder(ctx); err != nil {
			pluginsdk.LogError("订阅提醒一次性执行失败："+err.Error(), nil)
		}
		cancel()
	}()
}

func (p *Plugin) cancelOnce() {
	p.onceMu.Lock()
	cancel := p.onceCancel
	p.onceCancel = nil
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
func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	p.cancelOnce()

	merged := mergeConfigMap(p.currentConfig().ToMap(), body)
	cfg := parseConfigMap(merged)
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false

	host := p.currentHost()
	if host != nil {
		if err := host.ConfigSave(ctx, cfg.ToMap()); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.cfg = cfg.clone()
	p.mu.Unlock()

	if cfg.Enabled {
		if _, ok := parseHourValue(cfg.Time); !ok {
			pluginsdk.LogError("订阅提醒时间配置无效："+pyStr(cfg.Time), nil)
		}
	}
	pluginsdk.LogInfo("SubscribeReminder 配置已保存", map[string]any{
		"enabled":    cfg.Enabled,
		"time":       pyStr(cfg.Time),
		"subtype":    pyStr(cfg.Subtype),
		"msgtype":    resolveMessageType(cfg.MsgType).Name,
		"only_once":  onlyOnce,
		"cron_count": len(p.cronJobsFor(cfg)),
	})
	if onlyOnce {
		if host == nil {
			// Match the Init path: without a connected host there is nowhere to
			// persist the reset, so keep the flag pending and do not schedule.
			p.mu.Lock()
			p.cfg.OnlyOnce = true
			p.mu.Unlock()
			pluginsdk.LogWarn("订阅提醒一次性任务未执行：宿主未连接", nil)
		} else {
			pluginsdk.LogInfo("订阅提醒服务启动，立即运行一次", nil)
			p.scheduleOnce()
		}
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
		pluginsdk.LogInfo("SubscribeReminder 代理请求", map[string]any{"path": clean, "method": r.Method})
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
