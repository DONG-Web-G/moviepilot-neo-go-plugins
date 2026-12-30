package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostAPI 是插件用到的宿主能力子集，便于单元测试注入内存实现。
type hostAPI interface {
	ConfigSave(ctx context.Context, cfg map[string]any) error
	RefreshMediaServer(ctx context.Context, req pluginsdk.MediaServerRefreshRequest) (*pluginsdk.MediaServerRefreshResponse, error)
	ListAnnualMediaServers(ctx context.Context) ([]pluginsdk.AnnualMediaServerOverview, error)
}

// Plugin 实现媒体库服务器刷新：监听 transfer.complete，按上游 v1.2 行为
// 刷新 Emby / Plex 的入库目标路径，并对 Jellyfin 触发根库刷新。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	timers  map[*time.Timer]struct{}
	stopped bool
}

func NewPlugin() *Plugin {
	return &Plugin{
		cfg:    defaultConfig(),
		timers: map[*time.Timer]struct{}{},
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
		Label:            "媒体库,刷新,Emby,Jellyfin,Plex",
		Order:            57,
		AuthLevel:        1,
		Binary:           pluginBinary,
		Permissions: []string{
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermMediaServerRead,
			pluginsdk.PermMediaServerWrite,
			pluginsdk.PermUIESM,
		},
		Events: []string{pluginsdk.EventTransferComplete},
		Resources: pluginsdk.ResourcesSpec{
			MaxMemoryMB: 128,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      4,
			MaxConcurrency: 4,
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/index.html",
			MountProtocol: "iframe",
		},
	}
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	return builtinManifest()
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	_ = ctx
	_ = req
	p.mu.Lock()
	if host != nil {
		p.host = host
	}
	p.stopped = false
	p.mu.Unlock()

	cfg, err := parseConfig(req.Config)
	if err != nil {
		pluginsdk.LogWarn(logTag+"配置解析失败，使用默认配置", map[string]any{"error": err.Error()})
		cfg = defaultConfig()
	}
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled}, nil
}

func (p *Plugin) Stop(context.Context) error {
	p.mu.Lock()
	p.stopped = true
	for t := range p.timers {
		t.Stop()
		delete(p.timers, t)
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.Enabled, nil, nil
}

func (p *Plugin) configMap() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.ToMap()
}

// OnEvent 处理 transfer.complete。delay<=0 时同步提交刷新（上游同样在事件回调内立即执行）；
// delay>0 时使用异步定时器，避免阻塞宿主事件投递（宿主单次事件投递超时 2s）。
func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type != pluginsdk.EventTransferComplete {
		return nil
	}
	if !eventSuccess(ev.Payload) {
		return nil
	}
	var data pluginsdk.TransferCompleteEventData
	raw, err := json.Marshal(ev.Payload)
	if err != nil {
		pluginsdk.LogWarn(logTag+"解析 transfer.complete 载荷失败", map[string]any{"error": err.Error()})
		return nil
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		pluginsdk.LogWarn(logTag+"解析 transfer.complete 载荷失败", map[string]any{"error": err.Error()})
		return nil
	}
	target := refreshTargetPath(data)
	if target == "" {
		pluginsdk.LogWarn(logTag+"transfer.complete 缺少可刷新路径，已跳过", map[string]any{"title": data.Title, "transfer_id": data.TransferID})
		return nil
	}

	p.mu.RLock()
	enabled := p.cfg.Enabled
	delay := p.cfg.Delay
	host := p.host
	p.mu.RUnlock()
	if !enabled || host == nil {
		return nil
	}

	if delay > 0 {
		d := time.Duration(delay * float64(time.Second))
		pluginsdk.LogInfo(logTag+fmt.Sprintf("延迟 %.1f 秒后刷新媒体库", delay), map[string]any{"title": data.Title, "transfer_id": data.TransferID})
		p.scheduleAfter(d, func() {
			p.refreshForEvent(host, data, target)
		})
		return nil
	}
	p.refreshForEvent(host, data, target)
	return nil
}

func (p *Plugin) scheduleAfter(d time.Duration, fn func()) {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(d, func() {
		p.mu.Lock()
		delete(p.timers, timer)
		p.mu.Unlock()
		fn()
	})
	p.timers[timer] = struct{}{}
	p.mu.Unlock()
}

// refreshForEvent 复刻上游 refresh 监听器：只刷新已启用的 Emby/Jellyfin/Plex；
// Emby/Plex 按入库目标路径局部刷新，Jellyfin 触发根库刷新（上游 FIXME：Jellyfin 无单条刷新 API）。
func (p *Plugin) refreshForEvent(host hostAPI, data pluginsdk.TransferCompleteEventData, target string) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	servers, err := host.ListAnnualMediaServers(ctx)
	if err != nil {
		// 宿主未提供媒体服概览（或声明权限不足）时，退化为按路径刷新全部已启用媒体服。
		pluginsdk.LogWarn(logTag+"读取媒体服务器列表失败，回退为全部媒体服务器路径刷新", map[string]any{"error": err.Error()})
		res, rerr := host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
			Mode:      pluginsdk.RefreshModeByPath,
			Path:      target,
			MediaType: data.MediaType,
		})
		reportRefresh(data, target, "all", res, rerr)
		return
	}

	matched := false
	failures := 0
	for _, server := range servers {
		if !server.Enabled {
			continue
		}
		name := strings.TrimSpace(server.Name)
		if name == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(server.Type)) {
		case "emby", "plex":
			matched = true
			res, rerr := host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
				Server:    name,
				Mode:      pluginsdk.RefreshModeByPath,
				Path:      target,
				MediaType: data.MediaType,
			})
			reportRefresh(data, target, server.Type, res, rerr)
			if rerr != nil {
				failures++
			}
		case "jellyfin":
			matched = true
			res, rerr := host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
				Server: name,
				Mode:   pluginsdk.RefreshModeLibrary,
			})
			reportRefresh(data, target, server.Type, res, rerr)
			if rerr != nil {
				failures++
			}
		}
	}
	if !matched {
		pluginsdk.LogWarn(logTag+"未发现已启用的 Emby/Jellyfin/Plex 媒体服务器，跳过刷新", map[string]any{"title": data.Title})
		return
	}
	if failures > 0 {
		pluginsdk.LogWarn(logTag+"部分媒体服务器刷新失败", map[string]any{"title": data.Title, "failures": failures})
	}
}

func reportRefresh(data pluginsdk.TransferCompleteEventData, target, serverType string, res *pluginsdk.MediaServerRefreshResponse, err error) {
	if err != nil {
		pluginsdk.LogWarn(logTag+"媒体库服务器刷新失败", map[string]any{
			"title": data.Title, "transfer_id": data.TransferID, "server_type": serverType, "error": err.Error(),
		})
		return
	}
	message := ""
	server := ""
	mode := ""
	if res != nil {
		message = res.Message
		server = res.Server
		mode = res.Mode
	}
	pluginsdk.LogInfo(logTag+"已提交媒体库服务器刷新", map[string]any{
		"title": data.Title, "transfer_id": data.TransferID, "server_type": serverType,
		"server": server, "mode": mode, "message": message, "target_path": target,
	})
}

func eventSuccess(payload map[string]any) bool {
	v, ok := payload["success"]
	if !ok || v == nil {
		return true
	}
	b, err := parseBoolStrict(v)
	if err != nil {
		return true
	}
	return b
}

// refreshTargetPath 与宿主自身整理链路的刷新目标口径一致：优先 STRM 路径，
// 其次整理目标路径，最后回退云端路径。
func refreshTargetPath(data pluginsdk.TransferCompleteEventData) string {
	for _, candidate := range []string{data.StrmPath, data.DestPath, data.CloudPath} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
}

func (p *Plugin) saveConfig(ctx context.Context, raw map[string]any) error {
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return errors.New("宿主尚未就绪")
	}
	if err := host.ConfigSave(ctx, cfg.ToMap()); err != nil {
		return fmt.Errorf("保存配置失败: %w", err)
	}
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
	return nil
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	switch req.Action {
	case "/config":
		if req.Method == http.MethodGet {
			return pluginsdk.OK(p.configMap())
		}
		if req.Method != http.MethodPost && req.Method != http.MethodPut {
			return pluginsdk.Fail("不支持的请求方法")
		}
		var body map[string]any
		if err := req.DecodeJSON(&body); err != nil {
			return pluginsdk.Fail("配置格式不正确: " + err.Error())
		}
		if err := p.saveConfig(ctx, body); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(p.configMap(), "配置已保存并生效")
	case "/state":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("不支持的请求方法")
		}
		return pluginsdk.OK(p.configMap())
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	_ = ctx
	minDelay := 0.0
	maxDelay := float64(maxDelaySeconds)
	step := 1.0
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "入库后自动刷新 Emby/Jellyfin/Plex 服务器海报墙",
		RenderMode:    pluginsdk.RenderModeHybrid,
		Tabs: []pluginsdk.UITab{
			{
				ID:    "config",
				Label: "配置",
				Sections: []pluginsdk.UISection{
					{
						ID:           "settings",
						Kind:         pluginsdk.SectionKindForm,
						DataAction:   "/config",
						SubmitAction: "/config",
						SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false, ColSpan: 1},
							{Key: "delay", Label: "延迟时间（秒）", Type: "number", Placeholder: "0", Default: 0, Min: &minDelay, Max: &maxDelay, Step: &step, ColSpan: 2},
						},
					},
				},
			},
		},
	}, nil
}

// ServeProxyHTTP 处理宿主 http_proxy 透传的 iframe 请求（路径已剥离 /_proxy 前缀）。
func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping" && r.Method == http.MethodGet:
		writeProxyOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case (clean == "/state" || clean == "/config") && r.Method == http.MethodGet:
		writeProxyOK(w, p.configMap(), "ok")
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := decodeProxyBody(r, &body); err != nil {
			writeProxyErr(w, http.StatusBadRequest, "配置格式不正确: "+err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeProxyOK(w, p.configMap(), "配置已保存并生效")
	default:
		writeProxyErr(w, http.StatusNotFound, "未知路径")
	}
}

func writeProxyJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeProxyOK(w http.ResponseWriter, data any, msg string) {
	writeProxyJSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true, Message: msg, Data: data})
}

func writeProxyErr(w http.ResponseWriter, status int, msg string) {
	writeProxyJSON(w, status, pluginsdk.APIResponse{Success: false, Message: msg})
}

func decodeProxyBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("请求体为空")
	}
	defer r.Body.Close()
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
	return nil
}
