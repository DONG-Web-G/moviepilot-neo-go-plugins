package main

import (
	"context"
	"encoding/json"
	"errors"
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
	pluginID    = "PTDepilerMp"
	pluginName  = "PT 站点保号状态"
	pluginVer   = "1.0.5"
	pluginOrder = 59

	jobRecalcID      = "PTDepilerMpRecalc"
	recalcActionPath = "/ptdepiler_recalc"
)

// hostAPI 是本插件实际使用的宿主能力子集；*pluginsdk.HostClient 天然实现该接口。
// 只读站点快照，绝不使用 SiteFetch/NetFetch，也不访问 PT 站点。
type hostAPI interface {
	ListSites(ctx context.Context) ([]pluginsdk.SiteSummary, error)
	ListSiteUserData(ctx context.Context) (*pluginsdk.SiteUserDataResponse, error)
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	KVDelete(ctx context.Context, key string) error
}

// Plugin 实现 pluginsdk.Plugin / UISchemaPlugin / RuntimeStatusPlugin / CronPlugin / HTTPProxyPlugin。
type Plugin struct {
	mu          sync.RWMutex
	host        hostAPI
	cfg         Config
	repo        *RuleRepository
	rows        []SiteRow
	sites       []pluginsdk.SiteSummary
	filter      string
	sort        string
	lastError   string
	lastRefresh time.Time

	overlayRulesDir string
	now             func() time.Time
	refreshMu       sync.Mutex
	configMu        sync.Mutex

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
)

// NewPlugin 创建 PT 站点保号状态插件实例。
func NewPlugin() *Plugin {
	overlay := ""
	if dataDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDataDir)); dataDir != "" {
		overlay = filepath.Join(dataDir, "site_rules")
	}
	return &Plugin{
		repo:            NewRuleRepository(overlay),
		overlayRulesDir: overlay,
		filter:          filterAll,
		sort:            sortRetention,
		now:             time.Now,
	}
}

func builtinManifest() pluginsdk.Manifest {
	defaultEnabled := true
	m := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVer,
		MinCoreVersion:   "1.0.19-0",
		Description:      "展示PT站点当前等级、保号等级和保号缺口（移植自 zyt0339/MoviePilot-Plugins PTDepilerMp 1.38.18）；只读取宿主站点用户统计快照，不访问 PT 站点。",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins",
		Icon:             "icon.png",
		Label:            "站点,等级,仪表板",
		Order:            pluginOrder,
		AuthLevel:        2,
		Binary:           "ptdepilermp",
		Permissions: []string{
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermSiteRead,
			pluginsdk.PermSiteUserDataRead,
			pluginsdk.PermUIESM,
		},
		Events:    []string{pluginsdk.EventSiteUserDataRefreshed},
		HTTPProxy: pluginsdk.HTTPProxySpec{Enabled: true, MaxBodyMB: 4, MaxConcurrency: 4},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 128},
		SidebarNav: []pluginsdk.SidebarNavItem{
			{NavKey: "main", Title: pluginName, Icon: "database", Section: "automation", Permission: "manage", Order: pluginOrder},
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/index.html",
			MountProtocol: "iframe",
			DashboardWidget: &pluginsdk.DashboardWidgetSpec{
				ID:                 "overview",
				Title:              pluginName,
				Description:        "展示 PT 站点当前等级、保号等级和保号缺口",
				Icon:               "HardDrive",
				Mode:               pluginsdk.DashboardWidgetModeESM,
				IframeEntry:        "ui/dashboard.html",
				MountProtocol:      "iframe",
				RefreshIntervalSec: 60,
				Size:               "full",
				Cols:               12,
				Order:              pluginOrder,
				DefaultEnabled:     &defaultEnabled,
			},
		},
	}
	m.Normalize()
	return m
}

// Manifest 优先读取安装目录/当前目录 manifest.yaml（单源真值），缺失时回退内置清单。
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

func (p *Plugin) currentHost() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

// Init 实现 pluginsdk.Plugin。上游 get_state() 恒为 True（没有 enabled 配置），
// 因此 InitResponse.Enabled 与 RuntimeStatus 第一个返回值恒为 true。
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
	for _, warning := range warnings {
		pluginsdk.LogWarn("PTDepilerMp 配置项无效，已回退/忽略", map[string]any{"warning": warning})
	}

	p.configMu.Lock()
	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.mu.Unlock()
	p.configMu.Unlock()

	m := p.Manifest()

	// config_convergence 是宿主在 Init 期间检测到插件回写配置（onlyonce true→false）
	// 后补发的收敛轮：只应用最新配置并返回准确 Enabled/SidebarNav/CronJobs，
	// 不重复消费 onlyonce、不再次 ConfigSave、不重置页面筛选/排序。
	if convergence {
		pluginsdk.LogInfo("PTDepilerMp 配置收敛完成", map[string]any{
			"cron": cfg.Cron, "donor_sites": len(cfg.DonorSites), "reason": req.Reason,
		})
		return &pluginsdk.InitResponse{OK: true, Enabled: true, SidebarNav: m.SidebarNav, CronJobs: p.cronJobs()}, nil
	}

	// 上游 init_plugin 在每次（非收敛）加载时重置页面筛选/排序为默认值。
	p.resetPageState(ctx)

	if api != nil {
		if _, err := p.refresh(ctx); err != nil {
			pluginsdk.LogWarn("PTDepilerMp 初始化重算失败（插件仍保持启用，页面取数时会重试）", map[string]any{"error": err.Error()})
		}
	}

	onlyOnce := cfg.OnlyOnce
	if onlyOnce {
		// 消费一次性开关：先重算（上方 refresh），再回写 onlyonce=false。
		// 上游回写会触发插件重载；Neo 中宿主会补发 config_convergence Init，上面的分支已跳过重复消费。
		// 回写经宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）：以最新落盘配置为准，
		// 保留未知/扩展键，仅把 onlyonce 复位为 false；412 冲突时重新读取合并重试。
		p.mu.Lock()
		p.cfg.OnlyOnce = false
		base := req.Config
		cfgToSave := p.cfg
		p.mu.Unlock()
		if api != nil {
			_, saveErr := saveConfigCAS(ctx, api, func(live map[string]any) (map[string]any, error) {
				out := make(map[string]any, len(live)+len(base)+8)
				for k, v := range live {
					out[k] = v
				}
				// 宿主尚未落盘（或缺少部分键）时以本次 Init 收到的配置补齐；已存在的键以宿主最新落盘为准。
				for k, v := range base {
					if _, exists := out[k]; !exists {
						out[k] = v
					}
				}
				for k, v := range cfgToSave.ToMap() {
					if _, exists := out[k]; !exists {
						out[k] = v
					}
				}
				out["onlyonce"] = false
				return out, nil
			})
			if saveErr != nil {
				// 回写失败则保持持久化 true，等待下一次 Init 重试消费。
				p.mu.Lock()
				p.cfg.OnlyOnce = true
				p.mu.Unlock()
				pluginsdk.LogWarn("PTDepilerMp 复位一次性开关失败", map[string]any{"error": saveErr.Error()})
			}
		}
	}

	pluginsdk.LogInfo("PTDepilerMp 插件初始化完成", map[string]any{
		"cron": cfg.Cron, "donor_sites": len(cfg.DonorSites), "only_once": onlyOnce, "reason": req.Reason,
	})
	return &pluginsdk.InitResponse{OK: true, Enabled: true, SidebarNav: m.SidebarNav, CronJobs: p.cronJobs()}, nil
}

func (p *Plugin) Stop(context.Context) error {
	pluginsdk.LogInfo("PTDepilerMp 插件已停止", nil)
	return nil
}

// OnEvent 对应上游 on_all_sites_refreshed：宿主站点用户数据刷新事件载荷经宿主
// sanitizeSiteUserDataRefreshedPayload 白名单投影（pluginsdk.SiteUserDataRefreshedEventData）：
// scope ∈ {"all","site","sites"}，另有 site_id、site_ids、succeeded_count、failed_count、trigger、refreshed_at。
// scope=="all"（全量刷新汇总事件，对应上游 SiteRefreshed 的 site_id=="*"）及多站批量刷新 scope=="sites"
// 时用最新快照重算保号缓存；scope=="site"（单站刷新）按上游口径跳过一次性的全量缓存重算（页面/仪表盘读取仍会重算）。
// 重算只读宿主本地 ListSites / ListSiteUserData 快照，绝不连接 PT 站点；宿主对每批刷新仅投递一条汇总事件，
// refreshMu 串行防重入，不存在事件风暴打爆站点接口的风险。
func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type != pluginsdk.EventSiteUserDataRefreshed {
		return nil
	}
	// 最新宿主 events.go sanitizeSiteUserDataRefreshedPayload 固定输出顶层 scope（all|site|sites）：
	// 仅全量刷新（all）与多站聚合刷新（sites）触发离线快照重算；单站刷新（site）不触发全量重算。
	// 不读取 site_ids/site_id 的具体数值类型，不受 UseNumber 或 UDS float64 差异影响。
	scope := strings.ToLower(strings.TrimSpace(mapString(ev.Payload, "scope", "")))
	if scope != "all" && scope != "sites" {
		return nil
	}
	if _, err := p.refresh(ctx); err != nil {
		pluginsdk.LogWarn("PTDepilerMp 站点刷新事件后重算失败", map[string]any{"error": err.Error()})
	}
	return nil
}

// RuntimeStatus 始终返回启用（上游 get_state 恒 True）；仅 cron 为空时返回空调度列表。
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	m := p.Manifest()
	return true, m.SidebarNav, p.cronJobs()
}

// cronJobs 按配置动态生成宿主定时任务：cron 为空返回非 nil 空切片（显式清空动态 cron），
// 非法表达式跳过（插件在保存时已校验，Init 读取外部配置时再做防御）。
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	cfg := p.currentConfig()
	expr := strings.TrimSpace(cfg.Cron)
	if expr == "" || pluginsdk.ValidateCronExpr(expr) != nil {
		return []pluginsdk.CronJobSpec{}
	}
	return []pluginsdk.CronJobSpec{{
		ID:          jobRecalcID,
		Name:        "PT站点保号数据定时重算",
		Expr:        expr,
		Action:      recalcActionPath,
		Description: "只读取宿主已保存的站点用户统计快照并重算保号结果，不访问 PT 站点",
	}}
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	cfg := p.currentConfig()
	if strings.TrimSpace(cfg.Cron) == "" || pluginsdk.ValidateCronExpr(cfg.Cron) != nil {
		return nil
	}
	if jobID != "" && jobID != jobRecalcID && jobID != recalcActionPath && jobID != "/refresh" {
		return nil
	}
	_, err := p.refresh(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	pluginsdk.LogInfo("PTDepilerMp 动作请求", map[string]any{"action": req.Action, "method": req.Method})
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
		payload, err := p.buildState(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(payload)
	case "/dashboard":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/dashboard 仅支持 GET 请求")
		}
		return pluginsdk.OK(p.buildDashboard(ctx))
	case "/config":
		if req.Method == http.MethodGet {
			return pluginsdk.OK(configDisplayMap(p.currentConfig()))
		}
		if req.Method != http.MethodPost && req.Method != http.MethodPut {
			return pluginsdk.Fail("保存配置仅支持 POST 请求")
		}
		var body map[string]any
		if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
			return pluginsdk.Fail("配置格式错误")
		}
		if err := p.saveConfig(ctx, body); err != nil {
			return pluginsdk.Fail("保存配置失败: " + err.Error())
		}
		return pluginsdk.OK(configDisplayMap(p.currentConfig()), "配置已保存并生效")
	case "/refresh", recalcActionPath:
		if req.Method != http.MethodPost {
			return pluginsdk.Fail(req.Action + " 仅支持 POST 请求")
		}
		if _, err := p.refresh(ctx); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(p.detailPayload(), "保号数据已重新计算")
	case "/page_filter":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/page_filter 仅支持 GET 请求")
		}
		status := strings.ToLower(strings.TrimSpace(req.Query["status"]))
		sortKey := strings.ToLower(strings.TrimSpace(req.Query["sort"]))
		// 上游 set_page_filter(status: str = "all", sort: str = "retention")：缺省/空值取默认。
		if status == "" {
			status = filterAll
		}
		if sortKey == "" {
			sortKey = sortRetention
		}
		if !validFilter(status) {
			return pluginsdk.Fail("不支持的筛选状态")
		}
		if !validSort(sortKey) {
			sortKey = sortRetention
		}
		if err := p.setPageFilterState(ctx, status, sortKey); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"status": status})
	case "/page_sort":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/page_sort 仅支持 GET 请求")
		}
		sortKey := strings.ToLower(strings.TrimSpace(req.Query["sort"]))
		status := strings.ToLower(strings.TrimSpace(req.Query["status"]))
		// 上游 set_page_sort(sort: str = "retention", status: str = "all")：缺省/空值取默认。
		if sortKey == "" {
			sortKey = sortRetention
		}
		if status == "" {
			status = filterAll
		}
		if !validSort(sortKey) {
			return pluginsdk.Fail("不支持的排序方式")
		}
		if !validFilter(status) {
			status = filterAll
		}
		if err := p.setPageSortState(ctx, sortKey, status); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"sort": sortKey})
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	return p.buildUISchema(), nil
}

// buildUISchema 是 ui:esm 未授权时宿主声明式回退界面；完整布局由 ui/index.html 提供。
func (p *Plugin) buildUISchema() *pluginsdk.UISchema {
	info := "立即重算和 cron 只读取 MoviePilot 已保存的站点快照并重新计算保号结果，不会连接 PT 站点；cron 留空时不创建定时任务。"
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "展示PT站点当前等级、保号等级和保号缺口",
		RenderMode:    pluginsdk.RenderModeHybrid,
		Tabs: []pluginsdk.UITab{{
			ID:    "config",
			Label: "配置",
			Sections: []pluginsdk.UISection{
				{
					ID: "settings", Kind: pluginsdk.SectionKindForm, Title: "PT 站点保号状态",
					DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST",
					Fields: []pluginsdk.UIFormField{
						{Key: "onlyonce", Label: "立即重新计算一次", Type: "boolean", Default: false, ColSpan: 1},
						{Key: "cron", Label: "保号数据重算周期", Type: "cron", Help: "标准 5 段 Vixie Cron（分 时 日 月 周）；留空不创建定时任务", ColSpan: 2},
						{Key: "donor_sites", Label: "黄星/捐赠者特殊保号站点", Type: "multiselect", Help: "选项来自宿主启用站点列表（含公开站点，与上游 list_active 一致）；按站点名称匹配", ColSpan: 2, Options: p.donorSiteUIOptions()},
					},
				},
				{ID: "note1", Kind: pluginsdk.SectionKindAlert, Tone: "info", Description: info},
				{ID: "note2", Kind: pluginsdk.SectionKindAlert, Tone: "info", Description: "等级配置来自插件 site_rules 目录。上方可从全部启用站点中选择当前拥有黄星或捐赠者身份的站点；黄星失效后请及时取消。修改规则后请执行一次立即重算或重新加载插件。"},
			},
		}},
	}
}

// ==================== 内部状态操作 ====================

// donorSiteUIOptions 为原生声明式回退 UI 的 multiselect 提供启用站点选项（与 iframe 表单同源）。
func (p *Plugin) donorSiteUIOptions() []pluginsdk.UIOption {
	p.mu.RLock()
	sites := append([]pluginsdk.SiteSummary(nil), p.sites...)
	p.mu.RUnlock()
	names := donorSiteNames(sites)
	opts := make([]pluginsdk.UIOption, 0, len(names))
	for _, name := range names {
		opts = append(opts, pluginsdk.UIOption{Label: name, Value: name})
	}
	return opts
}

func (p *Plugin) refresh(ctx context.Context) ([]SiteRow, error) {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()

	host := p.currentHost()
	if host == nil {
		return nil, errors.New("宿主能力未就绪")
	}
	p.mu.RLock()
	cfg := p.cfg
	overlay := p.overlayRulesDir
	now := p.nowTime()
	p.mu.RUnlock()

	repo := NewRuleRepository(overlay)
	rows, sites, err := collectRows(ctx, host, repo, cfg.DonorSites, now)

	p.mu.Lock()
	p.repo = repo
	if sites != nil {
		p.sites = sites
	}
	if rows != nil {
		p.rows = rows
	}
	p.lastRefresh = now
	if err != nil {
		p.lastError = err.Error()
	} else {
		p.lastError = ""
	}
	p.mu.Unlock()
	return rows, err
}

func (p *Plugin) resetPageState(ctx context.Context) {
	p.mu.Lock()
	p.filter = filterAll
	p.sort = sortRetention
	p.mu.Unlock()
	host := p.currentHost()
	if host == nil {
		return
	}
	if err := host.KVSet(ctx, kvPageFilter, filterAll); err != nil {
		pluginsdk.LogWarn("PTDepilerMp 重置页面筛选状态失败", map[string]any{"error": err.Error()})
	}
	if err := host.KVSet(ctx, kvPageSort, sortRetention); err != nil {
		pluginsdk.LogWarn("PTDepilerMp 重置页面排序状态失败", map[string]any{"error": err.Error()})
	}
}

func (p *Plugin) storePageState(ctx context.Context, filter, sortKey string) {
	host := p.currentHost()
	if host == nil {
		return
	}
	// 上游 page_filter/page_sort 用 PluginData 保存两个值；Neo 用 KV 并在读取后消费。
	if err := host.KVSet(ctx, kvPageFilter, filter); err != nil {
		pluginsdk.LogWarn("PTDepilerMp 保存页面筛选状态失败", map[string]any{"error": err.Error()})
	}
	if err := host.KVSet(ctx, kvPageSort, sortKey); err != nil {
		pluginsdk.LogWarn("PTDepilerMp 保存页面排序状态失败", map[string]any{"error": err.Error()})
	}
}

func (p *Plugin) setPageFilterState(ctx context.Context, status, sortKey string) error {
	if !validFilter(status) {
		return errors.New("不支持的筛选状态")
	}
	if !validSort(sortKey) {
		sortKey = sortRetention
	}
	p.mu.Lock()
	p.filter = status
	p.sort = sortKey
	p.mu.Unlock()
	p.storePageState(ctx, status, sortKey)
	return nil
}

func (p *Plugin) setPageSortState(ctx context.Context, sortKey, status string) error {
	if !validSort(sortKey) {
		return errors.New("不支持的排序方式")
	}
	if !validFilter(status) {
		status = filterAll
	}
	p.mu.Lock()
	p.sort = sortKey
	p.filter = status
	p.mu.Unlock()
	p.storePageState(ctx, status, sortKey)
	return nil
}

// saveConfig 合并保存配置：只覆盖请求体出现的字段，避免 iframe 部分提交清空隐藏字段。
// 只有 onlyonce 真正被消费时才回写 onlyonce=false（调用方已 ConfigSave），不产生收敛回路。
// mergeExtraConfigKeys 用 overlay 覆盖 base，同时保留 base 中未被 overlay 列出的扩展键。
func mergeExtraConfigKeys(base, overlay map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

// saveConfigCAS 通过宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）保存配置：
//   - 读取宿主最新落盘配置与修订版本，由 build 基于最新配置生成完整待保存字典；
//   - 以 If-Match 条件写入，宿主返回 412（ErrConfigConflict）时重新读取合并后重试，最多 4 次；
//   - 仅面向支持配置 CAS 的最新宿主：读取失败、缺失修订版本或条件写入失败均直接报错，
//     绝不回退无条件整表 ConfigSave 覆盖并发写入的配置。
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

func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.configMu.Lock()
	old := p.currentConfig()
	host := p.currentHost()
	onlyOnce := mapBool(body, "onlyonce", false)
	var savedCfg Config
	// build 基于宿主最新落盘配置生成待保存字典：内存快照兜底 → 宿主最新落盘 → 本次请求体 → 强类型配置。
	build := func(live map[string]any) (map[string]any, error) {
		merged := old.ToMap()
		for k, v := range live {
			merged[k] = v
		}
		for key, value := range body {
			if key == "onlyonce" {
				continue
			}
			merged[key] = value
		}
		if _, ok := body["cron"]; ok {
			merged["cron"] = strings.TrimSpace(mapString(body, "cron", ""))
		}
		cfg, _ := parseConfigMap(merged)
		cfg.OnlyOnce = false
		if _, ok := body["donor_sites"]; ok {
			cfg.DonorSites = normalizeDonorSites(parseDonorSites(body["donor_sites"]))
		}
		if err := validateConfig(cfg); err != nil {
			return nil, err
		}
		savedCfg = cfg
		// 保留宿主当前已存配置中的未知/扩展键与请求体携带的扩展键，避免 iframe 只提交 3 个表单键时
		// 把宿主配置中的其它键冲掉；强类型配置键以本次校验后的值为准。
		out := mergeExtraConfigKeys(live, body)
		out = mergeExtraConfigKeys(out, cfg.ToMap())
		return out, nil
	}
	if host != nil {
		if _, err := saveConfigCAS(ctx, host, build); err != nil {
			p.configMu.Unlock()
			return err
		}
	} else if _, err := build(nil); err != nil {
		p.configMu.Unlock()
		return err
	}
	p.mu.Lock()
	p.cfg = savedCfg
	p.mu.Unlock()
	p.configMu.Unlock()

	pluginsdk.LogInfo("PTDepilerMp 配置已保存", map[string]any{
		"cron": savedCfg.Cron, "donor_sites": len(savedCfg.DonorSites), "only_once": onlyOnce,
	})
	if onlyOnce {
		// iframe 保存走配置 CAS 桥；此处直接重算消费一次性动作。
		if _, err := p.refresh(ctx); err != nil {
			pluginsdk.LogWarn("PTDepilerMp 立即重算失败", map[string]any{"error": err.Error()})
		}
	}
	return nil
}

// ==================== HTTP Proxy ====================

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		writeProxyOK(w, map[string]any{"pong": true, "version": pluginVer}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		payload, err := p.buildState(r.Context())
		if err != nil {
			writeProxyErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeProxyOK(w, payload, "ok")
	case clean == "/dashboard" && r.Method == http.MethodGet:
		writeProxyOK(w, p.buildDashboard(r.Context()), "ok")
	case clean == "/config" && r.Method == http.MethodGet:
		writeProxyOK(w, configDisplayMap(p.currentConfig()), "ok")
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
		writeProxyOK(w, configDisplayMap(p.currentConfig()), "配置已保存并生效")
	case clean == "/refresh" && r.Method == http.MethodPost:
		if _, err := p.refresh(r.Context()); err != nil {
			writeProxyErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeProxyOK(w, p.detailPayload(), "保号数据已重新计算")
	case clean == "/page_filter" && r.Method == http.MethodGet:
		query := r.URL.Query()
		status := strings.ToLower(strings.TrimSpace(query.Get("status")))
		sortKey := strings.ToLower(strings.TrimSpace(query.Get("sort")))
		if status == "" {
			status = filterAll
		}
		if sortKey == "" {
			sortKey = sortRetention
		}
		if !validFilter(status) {
			writeProxyErr(w, http.StatusBadRequest, "不支持的筛选状态")
			return
		}
		if !validSort(sortKey) {
			sortKey = sortRetention
		}
		if err := p.setPageFilterState(r.Context(), status, sortKey); err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeProxyOK(w, map[string]any{"status": status}, "ok")
	case clean == "/page_sort" && r.Method == http.MethodGet:
		query := r.URL.Query()
		sortKey := strings.ToLower(strings.TrimSpace(query.Get("sort")))
		status := strings.ToLower(strings.TrimSpace(query.Get("status")))
		if sortKey == "" {
			sortKey = sortRetention
		}
		if status == "" {
			status = filterAll
		}
		if !validSort(sortKey) {
			writeProxyErr(w, http.StatusBadRequest, "不支持的排序方式")
			return
		}
		if !validFilter(status) {
			status = filterAll
		}
		if err := p.setPageSortState(r.Context(), sortKey, status); err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeProxyOK(w, map[string]any{"sort": sortKey}, "ok")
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
