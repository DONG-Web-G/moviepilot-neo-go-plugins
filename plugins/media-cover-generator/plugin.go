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
)

// Plugin 实现媒体库视觉封面插件。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	rawCfg  map[string]any
	dataDir string
	tempDir string

	libraryMediaSupported    bool
	artworkWriteSupported    bool
	eventDetailsSupported    bool
	locateLibrariesSupported bool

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
		cfg:                   defaultConfig(),
		libraryMediaSupported: true,
		artworkWriteSupported: true,
		preview:               newPreviewManager(),
		eventKeys:             map[string]struct{}{},
		eventItemKeys:         map[string]struct{}{},
		now:                   time.Now,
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
	mediaOK := len(req.HostFeatures) == 0 || req.HasHostFeature(pluginsdk.HostFeatureMediaServerLibraryMedia)
	artworkOK := len(req.HostFeatures) == 0 || req.HasHostFeature(pluginsdk.HostFeatureMediaServerLibraryArtworkWrite)
	// #592 能力只在宿主显式宣告时启用；旧宿主或缺少特性清单时退回 V1 的事件全量刷新。
	eventDetailsOK := len(req.HostFeatures) > 0 && req.HasHostFeature(pluginsdk.HostFeatureEventMediaScrapedDetails)
	locateOK := len(req.HostFeatures) > 0 && req.HasHostFeature(pluginsdk.HostFeatureMediaExistsLibraries)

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
	p.libraryMediaSupported = mediaOK
	p.artworkWriteSupported = artworkOK
	p.eventDetailsSupported = eventDetailsOK
	p.locateLibrariesSupported = locateOK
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
		"library_targets": len(cfg.LibraryTargets), "media_bridge": mediaOK, "artwork_write": artworkOK,
		"event_details": eventDetailsOK, "locate_libraries": locateOK,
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

func (p *Plugin) supportsMediaBridge() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.libraryMediaSupported
}

func (p *Plugin) supportsArtworkWrite() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.artworkWriteSupported
}

// supportsEventDetails 表示宿主 media.scraped 事件携带 #592 的脱敏扩展字段。
func (p *Plugin) supportsEventDetails() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.eventDetailsSupported
}

// supportsLocateLibraries 表示宿主 /host/v1/media/exists 支持返回媒体库定位结果。
func (p *Plugin) supportsLocateLibraries() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.locateLibrariesSupported
}

func (p *Plugin) saveConfig(ctx context.Context, raw map[string]any) error {
	// 部分提交（如声明式 UISchema 表单只包含 configFormFields 字段）只覆盖显式给出的非 nil 键，
	// 保留当前配置中的 image_sources/include_types/title_map/style/extra(library_names) 等字段，
	// 避免宿主 ConfigSave 整表覆盖时把未出现在表单里的配置重置为默认值。
	merged := p.configMap()
	for k, v := range raw {
		if v == nil {
			continue
		}
		merged[k] = v
	}
	cfg, warnings := parseConfig(merged)
	if v, ok := raw["library_targets"]; !ok || v == nil {
		p.mu.RLock()
		cfg.libraryTargetsPresent = p.cfg.libraryTargetsPresent
		p.mu.RUnlock()
	}
	for _, w := range warnings {
		pluginsdk.LogWarn(logTag+"配置解析告警", map[string]any{"warning": w})
	}
	if err := cfg.ValidateForSave(); err != nil {
		return err
	}
	api := p.hostAPI()
	if api == nil {
		return errors.New("宿主尚未就绪")
	}
	if err := api.ConfigSave(ctx, cfg.ToMap()); err != nil {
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
