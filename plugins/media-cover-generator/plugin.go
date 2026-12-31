package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	defaultCronExpr = "0 0 * * *"
	jobGenerateID   = "MediaCoverGenerator"
	// configSaveCASAttempts 是配置 CAS 保存遇到 412 版本冲突时重新读取最新配置并重试的最大轮数。
	configSaveCASAttempts = 4
)

// Plugin 实现媒体库视觉封面插件。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	rawCfg  map[string]any
	dataDir string
	tempDir string

	state   *stateStore
	genMu   sync.Mutex
	preview *previewManager

	wedgeSampleMu   sync.Mutex
	wedgeSampleData []byte
	wedgeSampleAt   time.Time

	eventMu          sync.Mutex
	eventTimer       *time.Timer
	eventKeys        map[string]struct{}
	eventItems       []eventMediaTarget
	eventItemKeys    map[string]struct{}
	eventFullRefresh bool
	eventOverflow    bool
	stopped          bool

	now func() time.Time
}

func NewPlugin() *Plugin {
	return &Plugin{
		cfg:           defaultConfig(),
		preview:       newPreviewManager(),
		eventKeys:     map[string]struct{}{},
		eventItemKeys: map[string]struct{}{},
		now:           time.Now,
	}
}

func builtinManifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       1,
		Runtime:          "binary",
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   minCoreVer,
		Description:      pluginDesc,
		Author:           pluginAuthor,
		AuthorURL:        authorURL,
		Label:            "媒体库,封面,海报,Emby,Jellyfin,视觉",
		Icon:             "icon.png",
		Order:            pluginOrder,
		AuthLevel:        1,
		Binary:           pluginBinary,
		Permissions: []string{
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermMediaServerRead,
			pluginsdk.PermMediaServerWrite,
			pluginsdk.PermUIESM,
		},
		Events: []string{
			pluginsdk.EventTransferComplete,
			pluginsdk.EventMediaScraped,
		},
		Requires: pluginsdk.RequiresSpec{Binaries: []string{"ffmpeg"}},
		Resources: pluginsdk.ResourcesSpec{
			MaxMemoryMB: 1024,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      4,
			MaxConcurrency: 4,
		},
		ActionRoutes: []pluginsdk.ActionRouteSpec{
			{Prefix: "/generate", MinRole: "admin", TimeoutSeconds: 600},
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/index.html",
			MountProtocol: "iframe",
		},
	}
}

func (p *Plugin) Manifest() pluginsdk.Manifest { return builtinManifest() }

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	var api hostAPI
	if host != nil {
		api = host
	}
	return p.initWithAPI(ctx, api, req)
}

// initWithAPI 供真实宿主与契约测试共用。
func (p *Plugin) initWithAPI(ctx context.Context, api hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	dataDir := strings.TrimSpace(req.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv("MP_PLUGIN_DATA_DIR"))
	}
	tempDir := strings.TrimSpace(req.TempDir)
	if tempDir == "" {
		tempDir = strings.TrimSpace(os.Getenv("MP_PLUGIN_TEMP_DIR"))
	}
	if dataDir == "" {
		return nil, errors.New("插件数据目录未配置")
	}
	if tempDir == "" {
		tempDir = filepath.Join(dataDir, "tmp")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建插件数据目录失败: %w", err)
	}
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建插件临时目录失败: %w", err)
	}
	raw := req.Config
	if raw == nil && api != nil {
		gctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if got, err := api.ConfigGet(gctx); err == nil {
			raw = got
		}
		cancel()
	}
	cfg, warnings := parseConfig(raw)
	for _, w := range warnings {
		pluginsdk.LogWarn(logTag+"配置解析告警", map[string]any{"warning": w})
	}
	state, err := newStateStore(dataDir)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if api != nil {
		p.host = api
	}
	p.stopped = false
	p.cfg = cfg
	p.rawCfg = cfg.ToMap()
	if p.state == nil || p.dataDir != dataDir {
		p.state = state
	}
	p.dataDir = dataDir
	p.tempDir = tempDir
	if p.preview == nil {
		p.preview = newPreviewManager()
	}
	preview := p.preview
	p.mu.Unlock()

	preview.setDirs(dataDir, tempDir)
	// 热更新/重载 Init 时取消旧事件延迟计时器并清空旧触发条件累积的媒体集合，
	// 防止旧窗口以新 trigger_event 配置触发非预期生成（config_convergence 同样安全幂等）。
	p.eventMu.Lock()
	if p.eventTimer != nil {
		p.eventTimer.Stop()
		p.eventTimer = nil
	}
	p.eventKeys = map[string]struct{}{}
	p.eventItems = nil
	p.eventItemKeys = map[string]struct{}{}
	p.eventFullRefresh = false
	p.eventOverflow = false
	p.eventMu.Unlock()
	pluginsdk.LogInfo(logTag+"初始化完成", map[string]any{
		"reason": req.Reason, "enabled": cfg.Enabled, "cron": cfg.Cron,
		"trigger_event": cfg.TriggerEvent, "selected_servers": len(cfg.SelectedServers),
		"library_targets": len(cfg.LibraryTargets),
	})
	return &pluginsdk.InitResponse{
		OK:       true,
		Enabled:  true, // 插件进程始终运行；enabled 配置只控制定时生成
		Message:  "",
		CronJobs: p.cronJobs(),
	}, nil
}

func (p *Plugin) Stop(context.Context) error {
	p.mu.Lock()
	wasStopped := p.stopped
	p.stopped = true
	p.mu.Unlock()
	p.eventMu.Lock()
	if p.eventTimer != nil {
		p.eventTimer.Stop()
		p.eventTimer = nil
	}
	p.eventKeys = map[string]struct{}{}
	p.eventItems = nil
	p.eventItemKeys = map[string]struct{}{}
	p.eventFullRefresh = false
	p.eventOverflow = false
	p.eventMu.Unlock()
	if p.preview != nil {
		p.preview.cancelAll()
	}
	if !wasStopped {
		pluginsdk.LogInfo(logTag+"插件已停止", nil)
	}
	return nil
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *Plugin) configMap() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.rawCfg != nil {
		return cloneMap(p.rawCfg)
	}
	return p.cfg.ToMap()
}

func (p *Plugin) hostAPI() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

func (p *Plugin) dataPaths() (dataDir, tempDir string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.dataDir, p.tempDir
}

// saveConfig 使用宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）保存配置：
//   - 以宿主当前最新配置为基线合并本次提交（部分提交只覆盖显式给出的非 nil 键，保留
//     image_sources/include_types/title_map/style/extra 等未出现在表单里的字段）；
//   - 遇到 412 版本冲突时重新读取最新配置并重放本次提交（最多 configSaveCASAttempts 轮）；
//   - 仅面向最新宿主：绝不回退无条件整表覆盖的 ConfigSave，读取失败或缺少 revision 直接报错且不改内存配置。
func (p *Plugin) saveConfig(ctx context.Context, raw map[string]any) error {
	api := p.hostAPI()
	if api == nil {
		return errors.New("宿主尚未就绪")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for attempt := 0; attempt < configSaveCASAttempts; attempt++ {
		cfg, rev, err := p.prepareConfigSave(ctx, api, raw)
		if err != nil {
			return err
		}
		if _, err := api.ConfigSaveIfMatch(ctx, cfg.ToMap(), rev); err != nil {
			if pluginsdk.IsConfigConflict(err) {
				// 宿主侧其它入口（配置页/并发保存）已推进修订版本：重新读取最新配置作为基线再合并。
				continue
			}
			return fmt.Errorf("保存配置失败: %w", err)
		}
		p.mu.Lock()
		p.cfg = cfg
		p.rawCfg = cfg.ToMap()
		p.mu.Unlock()
		pluginsdk.LogInfo(logTag+"配置已保存", map[string]any{
			"enabled": cfg.Enabled, "cron": cfg.Cron, "trigger_event": cfg.TriggerEvent,
		})
		return nil
	}
	return errors.New("配置已被其他会话频繁修改，请重新加载页面后再保存")
}

// prepareConfigSave 读取宿主最新配置与配置修订版本，把本次提交叠加到最新配置后解析校验。
func (p *Plugin) prepareConfigSave(ctx context.Context, api hostAPI, raw map[string]any) (Config, string, error) {
	latest, rev, err := api.ConfigGetWithRevision(ctx)
	if err != nil {
		return Config{}, "", fmt.Errorf("读取最新配置失败: %w", err)
	}
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return Config{}, "", errors.New("宿主配置接口未返回修订版本号，拒绝非 CAS 覆盖保存")
	}
	merged := cloneMap(latest)
	if merged == nil {
		merged = p.configMap()
	}
	for k, v := range raw {
		if v == nil {
			continue
		}
		merged[k] = v
	}
	cfg, warnings := parseConfig(merged)
	if _, present := merged["library_targets"]; !present {
		// 配置中尚无 library_targets 键（旧版 include_libraries/library_ids 配置）：沿用当前运行态标记，
		// 不把历史配置误切到新的 library_targets 选择器模式。
		p.mu.RLock()
		cfg.libraryTargetsPresent = p.cfg.libraryTargetsPresent
		p.mu.RUnlock()
	}
	for _, w := range warnings {
		pluginsdk.LogWarn(logTag+"配置解析告警", map[string]any{"warning": w})
	}
	if err := cfg.ValidateForSave(); err != nil {
		return Config{}, "", err
	}
	return cfg, rev, nil
}

// cronJobs 返回动态定时任务；enabled=false 时返回非 nil 空切片清空宿主调度。
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()
	if !cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	expr := strings.TrimSpace(cfg.Cron)
	if expr == "" {
		expr = defaultCronExpr
	}
	if err := pluginsdk.ValidateCronExpr(expr); err != nil {
		pluginsdk.LogWarn(logTag+"定时 cron 无效，使用每日 00:00", map[string]any{"cron": expr, "error": err.Error()})
		expr = defaultCronExpr
	}
	return []pluginsdk.CronJobSpec{
		{
			ID:          jobGenerateID,
			Name:        "媒体库视觉封面定时生成",
			Expr:        expr,
			Action:      "/generate",
			Description: "按配置周期为所选媒体库生成并上传封面",
		},
	}
}

func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	return true, nil, p.cronJobs()
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	id := strings.TrimSpace(jobID)
	if id != jobGenerateID && id != "/generate" {
		return nil
	}
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		pluginsdk.LogInfo(logTag+"定时生成未启用，跳过", map[string]any{"job_id": id})
		return nil
	}
	_, err := p.runGeneration(ctx, "scheduled", nil)
	return err
}

func (p *Plugin) nextEventKey(ev pluginsdk.PluginEvent) string {
	// 事件 payload 经 JSON 规范序列化后做 sha256，用于延迟窗口内去重。
	sum := sha256.Sum256([]byte(ev.Type + "\x00" + stableJSON(ev.Payload)))
	return hex.EncodeToString(sum[:])
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
