package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	manifestID  = "MeowMsg"
	pluginTitle = "MeoW消息通知"
	pluginVer   = "1.0.43"
)

// hostAPI 是本插件实际使用的 HostClient 能力子集；*pluginsdk.HostClient 天然实现该接口。
// 说明：Neo 宿主通知网关（/host/v1/notify/send）只支持 telegram|wechat|apppush|webhook，没有 MeoW 渠道，
// 因此 MeoW 推送经宿主 /host/v1/net/fetch 代发（SSRF 校验，始终直连）。
type hostAPI interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	KVDelete(ctx context.Context, key string) error
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)
	NetFetch(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	GetTMDBMetadata(ctx context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
	GetHostCapabilities(ctx context.Context) (*pluginsdk.HostCapabilitiesResponse, error)
}

// knownActions 列出插件声明的全部动作路径（供路由与自检使用）。
var knownActions = []string{
	"/config", "/overview", "/history", "/history/clear", "/history/clear/confirm", "/history/clear/cancel",
	"/send", "/test",
}

type tmdbCacheEntry struct {
	meta    *pluginsdk.TMDBMetadataResponse
	expires time.Time
}

// Plugin 实现 pluginsdk.Plugin / UISchemaPlugin / EventPlugin / RuntimeStatusPlugin。
type Plugin struct {
	mu           sync.RWMutex
	initMu       sync.Mutex // 串行化 Init/Stop，避免并发热更新启动多个 worker 或 Stop 后重启 worker
	host         hostAPI
	cfg          Config
	manifest     pluginsdk.Manifest
	manifestOnce sync.Once

	// 宿主能力探测结果
	capsKnown   bool
	features    map[string]bool
	granted     map[string]bool
	coreVersion string

	store *Store
	now   func() time.Time

	// 异步事件处理（宿主 /_internal/event 投递硬超时 2s，必须立即返回）
	queue          chan pluginsdk.PluginEvent
	stopCh         chan struct{}
	workerDone     chan struct{}
	workerCancel   context.CancelFunc
	asyncEvents    bool
	workerReady    bool // tests/explicit callers may process synchronously; lifecycle stop keeps it false
	workerStopping bool

	// TMDB 元数据短期缓存
	metaMu    sync.Mutex
	metaCache map[string]tmdbCacheEntry

	// 事件去重登记（内存窗口，窗口大小来自配置 DedupWindow）
	seen *eventSeen
	// 最近已成功发送整理入库卡片的媒体键，用于抑制宿主随后补发的重复入库批次通知
	recentOrganize *recentKeys
	// 已进入整理合并窗口、但卡片尚未成功发出的媒体键（发送成功后转入 recentOrganize，
	// 发送失败则配合 heldNotices 补发被暂存的宿主入库批次通知，避免通知丢失）
	organizePending *recentKeys
	// 整理卡片等待发送期间被暂存的宿主「入库完成」批次通知（按媒体键）
	heldMu      sync.Mutex
	heldNotices map[string]pluginsdk.NoticeMessageEventData
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func newPlugin() *Plugin {
	now := time.Now
	p := &Plugin{cfg: defaultConfig(), now: now, metaCache: map[string]tmdbCacheEntry{}, seen: newEventSeen(), recentOrganize: newRecentKeys(), organizePending: newRecentKeys(), heldNotices: map[string]pluginsdk.NoticeMessageEventData{}}
	// 未调用 Init 前（如测试直接读取 UISchema）也保持空存储可用。
	p.store = newStore(nil, now)
	return p
}

// newTestPlugin 构造使用内存假宿主的测试实例（事件同步处理）。
func newTestPlugin(host hostAPI, cfg Config, now func() time.Time) *Plugin {
	if now == nil {
		now = time.Now
	}
	p := newPlugin()
	p.now = now
	p.host = host
	p.cfg = cfg
	p.store = newStore(host, now)
	p.metaCache = map[string]tmdbCacheEntry{}
	return p
}

func builtinManifest() pluginsdk.Manifest {
	cfg := pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               manifestID,
		StorageNamespace: manifestID,
		Name:             pluginTitle,
		Version:          pluginVer,
		MinCoreVersion:   "1.0.19-0",
		Description:      "参考 MeoW 2.13.0 功能在 Neo SDK 上重新设计的 MeoW 通知插件：富文本/HTTPS 图片卡片、413 分档降级、历史统计、消息类型过滤与测试发送",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G",
		Label:            "消息,通知,MeoW",
		Order:            40,
		AuthLevel:        1,
		Binary:           "meowmsg",
		Permissions: []string{
			pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite, pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
			pluginsdk.PermNotifyRead, pluginsdk.PermMetadataRead, pluginsdk.PermNetFetch, pluginsdk.PermUIESM,
		},
		// /send 与 /config（test_on_save）最坏含去图 full 共 4 次 × 30s ≈ 120s，需显式声明超过宿主默认 60s 的预算。
		ActionRoutes: []pluginsdk.ActionRouteSpec{
			{Prefix: "/send", MinRole: "admin", TimeoutSeconds: 180},
			{Prefix: "/config", MinRole: "admin", TimeoutSeconds: 180},
		},
		UI: pluginsdk.UISpec{Mode: pluginsdk.RenderModeHybrid, IframeEntry: "ui/index.html", MountProtocol: "iframe"},
		Events: []string{
			pluginsdk.EventNoticeMessage, pluginsdk.EventTransferComplete, pluginsdk.EventSubscribeMatched,
			pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete,
			pluginsdk.EventDownloadAdded, pluginsdk.EventMediaScraped,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{Enabled: true, MaxBodyMB: 8, MaxConcurrency: 4},
	}
	cfg.Normalize()
	return cfg
}

// Manifest 优先从同目录 manifest.yaml 读取（运行态与测试单源真值），缺失时回退内置清单。
func (p *Plugin) Manifest() pluginsdk.Manifest {
	p.manifestOnce.Do(func() {
		if p.manifest.ID != "" {
			return
		}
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
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.manifest
}

// Init 初始化插件：解析配置、恢复 KV 状态、探测宿主能力，并启动异步事件 worker。
func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	var api hostAPI
	if host != nil {
		api = host
	}
	return p.initWithHost(ctx, api, req)
}

func (p *Plugin) initWithHost(ctx context.Context, api hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.initMu.Lock()
	defer p.initMu.Unlock()
	// 宿主热更新配置（PUT /api/v1/plugin/{id}）会直接重发 Init 而不调用 Stop；
	// 必须先停止旧 worker，避免旧队列 goroutine 永久泄漏。
	p.stopWorker(1500 * time.Millisecond)
	cfg, err := configFromMap(req.Config)
	if err != nil {
		// 已保存的配置校验失败时回退默认配置并记录告警，保证插件仍可打开配置页修复。
		pluginsdk.LogWarn("MeoW 配置无效，已回退默认配置", map[string]any{"error": err.Error()})
		cfg = defaultConfig()
	}

	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.mu.Unlock()

	store := newStore(api, p.now)
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	lErr := store.Load(loadCtx)
	cancel()
	if lErr != nil {
		// 不对空状态落盘：读取失败时若继续启动，下一次推送会把空 history/stats
		// 写回 KV，永久覆盖宿主中仍可恢复的记录。保持 workerStopping=true，
		// 由 Init 失败交由宿主回滚/重试。
		pluginsdk.LogWarn("MeoW 读取历史数据失败，已暂停初始化", map[string]any{"error": lErr.Error()})
		return nil, fmt.Errorf("读取推送历史与统计失败: %w", lErr)
	}
	p.mu.Lock()
	p.store = store
	p.mu.Unlock()

	p.detectCapabilities(ctx)
	p.startWorker()

	pluginsdk.LogInfo("MeoW 插件初始化完成", map[string]any{
		"enabled": cfg.Enabled, "configured": cfg.Nickname != "", "render_mode": cfg.RenderMode,
		"caps_known": p.capsKnown, "core_version": p.coreVersion,
	})
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled}, nil
}

func (p *Plugin) detectCapabilities(ctx context.Context) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	known := false
	granted := map[string]bool{}
	haveGranted := false
	core := ""

	if host != nil {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		caps, err := host.GetHostCapabilities(cctx)
		cancel()
		if err == nil && caps != nil {
			known = true
			if len(caps.GrantedPermissions) > 0 {
				haveGranted = true
				for _, perm := range caps.GrantedPermissions {
					granted[strings.TrimSpace(perm)] = true
				}
			}
			core = caps.CoreVersion
		} else if err != nil {
			pluginsdk.LogDebug("MeoW 宿主能力查询失败，保留运行期权限探测", map[string]any{"error": err.Error()})
		}
	}

	p.mu.Lock()
	p.capsKnown = known
	p.features = nil
	if haveGranted {
		p.granted = granted
	} else {
		p.granted = nil
	}
	p.coreVersion = core
	p.mu.Unlock()
}

// refreshCapabilities 在运行期重新探测宿主能力与当前已授权权限。
// 宿主的授权弹窗可即时补授权限而不重启插件；仅在探测成功时更新缓存，
// 探测失败保留原快照，避免瞬时网络/宿主波动反而清空已知能力。
func (p *Plugin) refreshCapabilities(ctx context.Context) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	caps, err := host.GetHostCapabilities(cctx)
	cancel()
	if err != nil || caps == nil {
		return
	}
	features := map[string]bool{}
	for _, f := range caps.Features {
		if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
			features[s] = true
		}
	}
	granted := map[string]bool{}
	haveGranted := false
	if len(caps.GrantedPermissions) > 0 {
		haveGranted = true
		for _, perm := range caps.GrantedPermissions {
			if s := strings.TrimSpace(perm); s != "" {
				granted[s] = true
			}
		}
	}
	p.mu.Lock()
	p.capsKnown = true
	p.features = features
	if haveGranted {
		p.granted = granted
	} else {
		p.granted = nil
	}
	if caps.CoreVersion != "" {
		p.coreVersion = caps.CoreVersion
	}
	p.mu.Unlock()
}

func (p *Plugin) Stop(context.Context) error {
	p.initMu.Lock()
	defer p.initMu.Unlock()
	p.stopWorker(1500 * time.Millisecond)
	return nil
}

// stopWorker 幂等地停止当前事件 worker；grace>0 时等待其退出（供 Stop 与热更新 Init 共用）。
func (p *Plugin) stopWorker(grace time.Duration) {
	p.mu.Lock()
	stopCh := p.stopCh
	workerDone := p.workerDone
	cancel := p.workerCancel
	p.stopCh = nil
	p.queue = nil
	p.workerDone = nil
	p.workerCancel = nil
	p.asyncEvents = false
	p.workerReady = false
	p.workerStopping = true
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if stopCh != nil {
		close(stopCh)
	}
	if workerDone != nil && grace > 0 {
		select {
		case <-workerDone:
		case <-time.After(grace):
			pluginsdk.LogWarn("MeoW 停止时事件 worker 未在 1.5 秒内结束，剩余事件将被丢弃", nil)
		}
	}
}

// RuntimeStatus 让宿主在配置保存后立即感知启用态。
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	return p.config().Enabled, nil, nil
}

// ---- 配置与能力快照 ----

func (p *Plugin) config() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *Plugin) setConfig(cfg Config) {
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
}

func (p *Plugin) getStore() *Store {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.store
}

// capabilityBlockReason 返回当前无法调用 net/fetch 的运行原因（宿主未初始化或未授予 net:fetch 权限）；为空表示可推送。
func (p *Plugin) capabilityBlockReason() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.host == nil {
		return "宿主未初始化，无法调用宿主能力"
	}
	if len(p.granted) > 0 && !p.granted[pluginsdk.PermNetFetch] {
		return "宿主未授予 net:fetch 权限，无法调用 net/fetch"
	}
	return ""
}

// readyIssues 返回当前配置/环境不满足推送条件的全部提示（为空表示就绪）。
func (p *Plugin) readyIssues(cfg Config) []string {
	var issues []string
	if !cfg.Enabled {
		issues = append(issues, "插件未启用：请打开「启用插件」并保存配置")
	}
	if strings.TrimSpace(cfg.Nickname) == "" {
		issues = append(issues, "未配置 MeoW 昵称：请先在 MeoW App 绑定昵称并填入配置")
	}
	if _, err := meowEndpoint(cfg.Server, cfg.Nickname); err != nil && strings.TrimSpace(cfg.Nickname) != "" {
		issues = append(issues, "服务器地址或昵称不合法："+err.Error())
	}
	if reason := p.capabilityBlockReason(); reason != "" {
		issues = append(issues, reason)
	}
	return issues
}

// checkReadyPush 判断此刻能否向 MeoW 推送（启用 + 地址昵称有效 + 宿主具备 net.fetch 能力）。
func (p *Plugin) checkReadyPush(cfg Config) (bool, string) {
	if !cfg.Enabled {
		return false, "MeoW 插件未启用：请先开启「启用插件」并保存配置"
	}
	if _, err := meowEndpoint(cfg.Server, cfg.Nickname); err != nil {
		return false, "MeoW 未就绪：" + err.Error() + "（请检查服务器地址与昵称）"
	}
	if reason := p.capabilityBlockReason(); reason != "" {
		return false, reason
	}
	return true, ""
}

// ---- 概览 ----

func rateText(success, failed int) string {
	total := success + failed
	if total == 0 {
		return "—"
	}
	if failed == 0 {
		return "100%"
	}
	return fmt.Sprintf("%.1f%%", float64(success)/float64(total)*100)
}

func cardRatio(history []HistoryItem) string {
	if len(history) == 0 {
		return "—"
	}
	card := 0
	for _, it := range history {
		if it.Mode != "纯文本" && it.Mode != "摘要纯文本" {
			card++
		}
	}
	return fmt.Sprintf("%d%%", int(math.Round(float64(card)/float64(len(history))*100)))
}

// Overview 是概览/看板所需的动态指标。
type Overview struct {
	Ready        bool     `json:"ready"`
	Enabled      bool     `json:"enabled"`
	Server       string   `json:"server"`
	Nickname     string   `json:"nickname"`
	Today        int      `json:"today"`
	TodayPartial bool     `json:"today_partial"`
	TodayDisplay string   `json:"today_display"`
	Total        int      `json:"total"`
	Success      int      `json:"success"`
	Failed       int      `json:"failed"`
	Rate         string   `json:"rate"`
	LastTime     string   `json:"last_time"`
	RenderMode   string   `json:"render_mode"`
	LayoutMode   string   `json:"layout_mode"`
	Strategy     string   `json:"strategy"`
	CardRatio    string   `json:"card_ratio"`
	Warnings     []string `json:"warnings"`
}

func (p *Plugin) overview() Overview {
	cfg := p.config()
	ov := Overview{
		Enabled: cfg.Enabled, Server: cfg.Server, Nickname: cfg.Nickname,
		RenderMode: cfg.RenderMode, LayoutMode: cfg.LayoutMode, Strategy: strategyLabel(cfg),
	}
	if store := p.getStore(); store != nil {
		count, partial, stats := store.Today()
		ov.Today, ov.TodayPartial = count, partial
		ov.TodayDisplay = strconv.Itoa(count)
		if partial {
			ov.TodayDisplay = strconv.Itoa(count) + "+"
		}
		ov.Success, ov.Failed = stats.Success, stats.Failed
		ov.Total = stats.Success + stats.Failed
		ov.Rate = rateText(stats.Success, stats.Failed)
		ov.LastTime = stats.LastTime
		history, _, _ := store.Snapshot()
		ov.CardRatio = cardRatio(history)
	}
	ov.Warnings = p.readyIssues(cfg)
	if ov.Warnings == nil {
		ov.Warnings = []string{}
	}
	ov.Ready = len(ov.Warnings) == 0
	return ov
}

// ---- 动作路由 ----

// HandleAction 是插件动作总入口。
func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	// 授权可在宿主运行期被补授/撤销；概览、测试与发送动作前刷新一次权限快照。
	switch req.Action {
	case "/overview", "/history", "/test", "/send":
		p.refreshCapabilities(ctx)
	}
	pluginsdk.LogInfo("MeoW 动作请求", map[string]any{"action": req.Action, "method": req.Method})
	switch req.Action {
	case "/config":
		if req.Method == "GET" {
			return pluginsdk.OK(p.config().ToMap())
		}
		return p.saveConfig(ctx, req.Body)
	case "/overview":
		return pluginsdk.OK(p.overview())
	case "/history":
		return pluginsdk.OK(p.historyData())
	case "/history/clear":
		store := p.getStore()
		if store == nil {
			return pluginsdk.Fail("历史存储未初始化")
		}
		msg, err := store.RequestClear(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		pluginsdk.LogInfo("MeoW 已登记清空请求", nil)
		return pluginsdk.OK(nil, msg)
	case "/history/clear/confirm":
		store := p.getStore()
		if store == nil {
			return pluginsdk.Fail("历史存储未初始化")
		}
		msg, err := store.ConfirmClear(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		pluginsdk.LogInfo("MeoW 推送记录已清空", map[string]any{"message": msg})
		return pluginsdk.OK(nil, msg)
	case "/history/clear/cancel":
		store := p.getStore()
		if store == nil {
			return pluginsdk.Fail("历史存储未初始化")
		}
		if err := store.CancelClear(ctx); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(nil, "已取消清空")
	case "/send":
		return p.handleSend(ctx, req.Body)
	case "/test":
		return p.handleTest(ctx)
	}
	return pluginsdk.Fail("未知操作: " + req.Action)
}

// saveConfig 校验并保存配置；勾选「保存后发送图文测试」时立即推送测试卡片并自动复位开关。
func (p *Plugin) saveConfig(ctx context.Context, body []byte) *pluginsdk.ActionResponse {
	if len(strings.TrimSpace(string(body))) == 0 {
		return pluginsdk.Fail("配置内容为空")
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return pluginsdk.Fail("配置格式错误")
	}
	if raw == nil {
		raw = map[string]any{}
	}
	// iframe 配置页只展示截图中的 20 个字段，避免保存时把隐藏的
	// 通知来源/超时等字段静默重置为默认值。
	merged := p.config().ToMap()
	for k, v := range raw {
		merged[k] = v
	}
	cfg, err := configFromMap(merged)
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	wantTest := cfg.TestOnSave
	cfg.TestOnSave = false

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return pluginsdk.Fail("保存配置失败：宿主未初始化")
	}
	cfg, err = p.saveConfigCAS(ctx, host, raw)
	if err != nil {
		return pluginsdk.Fail("保存配置失败: " + err.Error())
	}
	p.setConfig(cfg)
	pluginsdk.LogInfo("MeoW 配置已保存", map[string]any{"enabled": cfg.Enabled, "nickname_set": cfg.Nickname != "", "render_mode": cfg.RenderMode, "test": wantTest})

	msg := "配置已保存"
	if wantTest {
		msg = "配置已保存；测试开关已自动复位"
	}
	if wantTest {
		if ok, reason := p.checkReadyPush(cfg); !ok {
			msg += "；未发送测试通知：" + reason
		} else {
			card := buildCard(cfg, testInput(cfg, p.now()))
			out := p.deliverCard(ctx, cfg, card, true)
			if !out.OK {
				// 测试失败时也返回已复位后的配置快照，避免前端开关停留在 true；
				// 显式附带 test_failed 标记，供前端区分「已保存但测试失败」与「保存本身失败」。
				failData := cfg.ToMap()
				failData["saved"] = true
				failData["test_failed"] = true
				return pluginsdk.Fail("配置已保存，但测试通知未送达："+out.Message(), failData)
			}
			msg += "；测试通知：" + out.Message()
		}
	}
	return pluginsdk.OK(cfg.ToMap(), msg)
}

// saveConfigCAS 通过宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）保存配置：
//   - 读取宿主最新落盘配置与修订版本，保留宿主侧未知扩展键（仅覆盖本次请求体显式提交的键与强类型配置键）；
//   - 以 If-Match 条件写入，宿主返回 412（ErrConfigConflict）时重新读取最新配置合并后重试，最多 4 次；
//   - 仅面向支持配置 CAS 的最新宿主：读取失败、缺失 revision 或条件写入失败一律直接报错，
//     绝不回退无条件整表 ConfigSave 覆盖并发写入的配置。
func (p *Plugin) saveConfigCAS(ctx context.Context, host hostAPI, raw map[string]any) (Config, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		getCtx, cancelGet := context.WithTimeout(ctx, 15*time.Second)
		live, rev, err := host.ConfigGetWithRevision(getCtx)
		cancelGet()
		if err != nil {
			return Config{}, err
		}
		rev = strings.TrimSpace(rev)
		if rev == "" {
			return Config{}, errors.New("宿主配置接口未返回修订版本号，拒绝执行非 CAS 覆盖保存")
		}
		// 以当前内存配置为底（保留 iframe 未展示的隐藏字段），叠加宿主最新落盘配置与本次提交的字段。
		merged := p.config().ToMap()
		for k, v := range live {
			merged[k] = v
		}
		for k, v := range raw {
			merged[k] = v
		}
		cfg, cfgErr := configFromMap(merged)
		if cfgErr != nil {
			return Config{}, cfgErr
		}
		// test_on_save 是一次性开关，持久化前恒复位为 false（避免重启后再次触发测试）。
		cfg.TestOnSave = false
		out := make(map[string]any, len(live)+len(raw)+len(merged))
		for k, v := range live {
			out[k] = v
		}
		for k, v := range cfg.ToMap() {
			out[k] = v
		}
		for k, v := range raw {
			if _, known := out[k]; !known {
				out[k] = v
			}
		}
		saveCtx, cancelSave := context.WithTimeout(ctx, 15*time.Second)
		_, saveErr := host.ConfigSaveIfMatch(saveCtx, out, rev)
		cancelSave()
		if saveErr == nil {
			return cfg, nil
		}
		lastErr = saveErr
		if errors.Is(saveErr, pluginsdk.ErrConfigConflict) {
			continue
		}
		return Config{}, saveErr
	}
	if lastErr != nil {
		return Config{}, lastErr
	}
	return Config{}, pluginsdk.ErrConfigConflict
}

// testInput 构造测试卡片：字段表格 + 折叠详情 + 纯文本回退，用于验证锁屏摘要、表格与降级。
func testInput(cfg Config, now time.Time) RenderInput {
	pairs := [][2]string{
		{"类别", "电视剧 · 国漫"},
		{"体量", "2.8 GB · 1 个文件"},
		{"排版", fmt.Sprintf("%d px · 宽度 %d%% · 移动端自动适配", cfg.BodyFontSize, cfg.RichWidth)},
		{"状态", "已整理到媒体库"},
	}
	lines := []string{
		fmt.Sprintf("详情字号：%d px", cfg.BodyFontSize),
		"类别：电视剧 · 国漫",
		"状态：已整理到媒体库",
	}
	rich := renderFieldTable(pairs) +
		`<details><summary>查看示例文件名</summary><p>MoviePilot.S01E01.2160p.WEB-DL.H265.mkv</p></details>`
	return RenderInput{
		Title:       "MoviePilot 图文排版测试",
		Text:        strings.Join(lines, "\n"),
		RichMessage: rich,
		RichFormat:  "html",
		Category:    DefaultCategory,
	}
}

func (p *Plugin) handleTest(ctx context.Context) *pluginsdk.ActionResponse {
	cfg := p.config()
	if ok, reason := p.checkReadyPush(cfg); !ok {
		return pluginsdk.Fail(reason)
	}
	card := buildCard(cfg, testInput(cfg, p.now()))
	out := p.deliverCard(ctx, cfg, card, true)
	pluginsdk.LogInfo("MeoW 测试通知已处理", map[string]any{"ok": out.OK, "tier": out.Tier, "detail": out.Detail})
	if out.OK {
		return pluginsdk.OK(out, "测试通知："+out.Message())
	}
	return pluginsdk.Fail("测试通知失败："+out.Message(), out)
}

// sendRequest 是 /send 手动发送（含 UI 表单）的入参。
type sendRequest struct {
	Title             string `json:"title"`
	Text              string `json:"text"`
	RichMessage       string `json:"rich_message"`
	RichMessageFormat string `json:"rich_message_format"`
	Image             string `json:"image"`
	Poster            string `json:"poster"`
	Link              string `json:"link"`
	Category          string `json:"category"`
	RenderMode        string `json:"render_mode"`
	LayoutMode        string `json:"layout_mode"`
}

func (p *Plugin) handleSend(ctx context.Context, body []byte) *pluginsdk.ActionResponse {
	if len(strings.TrimSpace(string(body))) == 0 {
		return pluginsdk.Fail("缺少通知内容")
	}
	// 先解码为 map，兼容 UI 手动发送表单的 send_* 字段与 API 的原始字段。
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return pluginsdk.Fail("请求格式错误")
	}
	req := sendRequest{
		Title:             firstString(m, "title", "send_title"),
		Text:              firstString(m, "text", "send_text"),
		RichMessage:       firstString(m, "rich_message", "send_rich_message"),
		RichMessageFormat: firstString(m, "rich_message_format", "send_rich_message_format"),
		Image:             firstString(m, "image", "poster", "send_image"),
		Link:              firstString(m, "link", "send_link"),
		Category:          firstString(m, "category", "send_category"),
		RenderMode:        strings.ToLower(firstString(m, "send_render_mode", "render_mode")),
		LayoutMode:        strings.ToLower(firstString(m, "send_layout_mode", "layout_mode")),
	}
	if req.RenderMode == "follow" || req.RenderMode == "" {
		req.RenderMode = ""
	}
	if req.LayoutMode == "follow" {
		req.LayoutMode = ""
	}
	if req.RenderMode != "" && !isRenderMode(req.RenderMode) {
		return pluginsdk.Fail("render_mode 仅支持 auto、rich、html、text")
	}
	if req.LayoutMode != "" && !isLayoutMode(req.LayoutMode) {
		return pluginsdk.Fail("layout_mode 仅支持 auto、portrait、landscape")
	}

	cfg := p.config()
	if ok, reason := p.checkReadyPush(cfg); !ok {
		return pluginsdk.Fail(reason)
	}
	title := cleanText(req.Title)
	text := cleanText(req.Text)
	rich := strings.TrimSpace(req.RichMessage)
	img := strings.TrimSpace(req.Image)
	if title == "" && text == "" && rich == "" && img == "" {
		return pluginsdk.Fail("没有可发送的通知内容（标题、正文、富文本、图片至少填写一项）")
	}
	if title == "" {
		title = "MoviePilot"
	}
	// 规范分类归一化与 10 字上限统一在 buildCard 中处理（先归一化再截断），
	// 避免先截断导致 "cloudguangya" 等长别名无法映射到规范分类。
	cat := strings.TrimSpace(req.Category)
	if cat == "" {
		cat = DefaultCategory
	}
	in := RenderInput{
		Title: title, Text: text, RichMessage: rich, RichFormat: req.RichMessageFormat,
		Image: img, Link: strings.TrimSpace(req.Link), Category: cat,
		RenderMode: req.RenderMode, LayoutMode: req.LayoutMode,
	}
	card := buildCard(cfg, in)
	out := p.deliverCard(ctx, cfg, card, true)
	pluginsdk.LogInfo("MeoW 手动发送已处理", map[string]any{"ok": out.OK, "tier": out.Tier, "mode": out.Mode, "detail": out.Detail})
	if out.OK {
		return pluginsdk.OK(out, out.Message())
	}
	return pluginsdk.Fail(out.Message(), out)
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

// panelFieldOrder 固定 iframe 配置页的 20 个可见字段及截图顺序。
var panelFieldOrder = []string{"enabled", "include_directed", "test_on_save", "server", "nickname", "msgtypes", "render_mode", "layout_mode", "image_priority", "card_width", "rich_width", "body_font_size", "html_height", "icon_url", "agent_enabled", "auto_notify", "reply_category", "session_id", "api_key", "manage_server"}

// ServeProxyHTTP 为 MeoW iframe 前端提供与动作 API 一致的代理入口。
// panelState 返回 iframe 面板所需的配置与轻量概览（严格对应配置截图，不新增额外业务面板）。

func (p *Plugin) panelState() map[string]any {
	cfg := p.config()
	ov := p.overview()
	want := make(map[string]bool, len(panelFieldOrder))
	for _, key := range panelFieldOrder {
		want[key] = true
	}
	order := panelFieldOrder
	byKey := map[string]map[string]any{}
	fields := make([]map[string]any, 0, len(want))
	for _, f := range configFieldSpecs() {
		if !want[f.Key] {
			continue
		}
		item := map[string]any{
			"key": f.Key, "label": f.Label, "type": f.Type, "default": f.Default,
			"placeholder": f.Placeholder, "hint": f.Help,
		}
		if f.Key == "enabled" || f.Key == "include_directed" || f.Key == "test_on_save" || f.Key == "agent_enabled" || f.Key == "auto_notify" {
			hint := map[string]string{
				"include_directed": "转发指定其他渠道/用户的普通通知，私聊消息仍留原渠道",
				"test_on_save":     "保存后立即推送测试卡片并自动复位",
			}[f.Key]
			if hint != "" {
				item["hint"] = hint
			}
		}
		if f.Key == "msgtypes" || f.Key == "icon_url" || f.Key == "api_key" || f.Key == "manage_server" {
			item["span"] = 12
		} else {
			item["span"] = 6
		}
		if f.Key == "card_width" || f.Key == "rich_width" || f.Key == "body_font_size" || f.Key == "html_height" {
			if f.Min != nil {
				item["min"] = *f.Min
			}
			if f.Max != nil {
				item["max"] = *f.Max
			}
			if f.Step != nil {
				item["step"] = *f.Step
			}
		}
		if len(f.Options) > 0 {
			opts := make([]map[string]any, 0, len(f.Options))
			for _, o := range f.Options {
				opts = append(opts, map[string]any{"label": o.Label, "value": o.Value})
			}
			item["options"] = opts
		}
		byKey[f.Key] = item
	}
	for _, k := range order {
		if item := byKey[k]; item != nil {
			fields = append(fields, item)
		}
	}
	return map[string]any{
		"plugin_id": manifestID,
		"title":     pluginTitle,
		"version":   pluginVer,
		"enabled":   cfg.Enabled,
		"config":    cfg.ToMap(),
		"fields":    fields,
		"options":   map[string]any{"render_mode": renderOptions(), "layout_mode": layoutOptions(), "image_priority": imagePriorityOptions(), "msgtypes": categoryOptionsMap()},
		"overview":  ov,
		"can_save":  true,
	}
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		pluginsdk.LogInfo("MeoW 代理请求", map[string]any{"path": clean, "method": r.Method})
	}
	switch {
	case clean == "/ping" && r.Method == http.MethodGet:
		writeProxyJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"pong": true, "version": pluginVer}, "message": "ok"})
	case clean == "/state" && r.Method == http.MethodGet:
		p.refreshCapabilities(r.Context())
		writeProxyJSON(w, http.StatusOK, map[string]any{"success": true, "data": p.panelState(), "message": "ok"})
	case clean == "/config" && (r.Method == http.MethodGet || r.Method == http.MethodPost || r.Method == http.MethodPut):
		p.writeProxyAction(w, r, "/config")
	case clean == "/overview" && r.Method == http.MethodGet:
		p.writeProxyAction(w, r, "/overview")
	case clean == "/history" && r.Method == http.MethodGet:
		p.writeProxyAction(w, r, "/history")
	case clean == "/options" && r.Method == http.MethodGet:
		writeProxyJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
			"render_mode":    renderOptions(),
			"layout_mode":    layoutOptions(),
			"image_priority": imagePriorityOptions(),
			"msgtypes":       categoryOptions(),
		}, "message": "ok"})
	default:
		writeProxyJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "未知路径"})
	}
}

func writeProxyJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (p *Plugin) writeProxyAction(w http.ResponseWriter, r *http.Request, action string) {
	var body []byte
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			writeProxyJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "读取请求体失败"})
			return
		}
		body = raw
	}
	resp := p.HandleAction(r.Context(), &pluginsdk.ActionRequest{Method: r.Method, Action: action, Body: body})
	if resp == nil {
		writeProxyJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "空响应"})
		return
	}
	ct := resp.ContentType
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	status := resp.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(resp.Body)
}

func renderOptions() []map[string]any {
	return []map[string]any{
		{"label": "智能适配（富文本 / 图文 / 纯文本）", "value": "auto"},
		{"label": "富文本优先（普通字段转表格）", "value": "rich"},
		{"label": "强制 HTML 卡片", "value": "html"},
		{"label": "始终纯文本（原生自适应）", "value": "text"},
	}
}
func layoutOptions() []map[string]any {
	return []map[string]any{
		{"label": "智能双布局（竖图在左 / 横图在上）", "value": "auto"},
		{"label": "统一左图右文（影院紧凑卡片）", "value": "portrait"},
		{"label": "统一上图下文（宽幅海报卡片）", "value": "landscape"},
	}
}
func imagePriorityOptions() []map[string]any {
	return []map[string]any{
		{"label": "海报优先（副图支持原位切换）", "value": "poster"},
		{"label": "剧照/原图优先（副图支持原位切换）", "value": "image"},
	}
}
func categoryOptionsMap() []map[string]any {
	out := make([]map[string]any, 0, len(MessageCategories))
	for _, c := range MessageCategories {
		out = append(out, map[string]any{"label": c, "value": c})
	}
	return out
}

// ---- 历史 / 统计视图 ----

func (p *Plugin) historyRows() []map[string]any {
	store := p.getStore()
	if store == nil {
		return []map[string]any{}
	}
	history, _, _ := store.Snapshot()
	rows := make([]map[string]any, 0, len(history))
	for _, it := range history {
		rows = append(rows, map[string]any{
			"time": it.Time, "category": it.Category, "title": it.Title, "mode": it.Mode,
			"height": it.Height, "status": it.StatusLabel(), "detail": it.Detail,
			"ok": it.OK, "uncertain": it.Uncertain, "tier": it.Tier,
		})
	}
	return rows
}

func (p *Plugin) historyData() map[string]any {
	cfg := p.config()
	var stats Stats
	var count int
	var partial bool
	if store := p.getStore(); store != nil {
		_, stats, _ = store.Snapshot()
		count, partial, _ = store.Today()
	}
	data := map[string]any{
		"stats": map[string]any{
			"success": stats.Success, "failed": stats.Failed, "today": count, "today_partial": partial,
			"last_time": stats.LastTime, "rate": rateText(stats.Success, stats.Failed),
			"total": stats.Success + stats.Failed,
		},
		"history":     p.historyRows(),
		"ready":       func() bool { ok, _ := p.checkReadyPush(cfg); return ok }(),
		"render_mode": cfg.RenderMode, "layout_mode": cfg.LayoutMode,
		"strategy": strategyLabel(cfg),
	}
	if store := p.getStore(); store != nil {
		if c, secs, active := store.PendingRemaining(); active {
			data["pending_clear"] = map[string]any{"count": c, "expires_in": secs}
		}
	}
	return data
}

// ---- 事件处理 ----

func (p *Plugin) startWorker() {
	queue := make(chan pluginsdk.PluginEvent, 64)
	stopCh := make(chan struct{})
	done := make(chan struct{})
	workerCtx, cancel := context.WithCancel(context.Background())
	p.mu.Lock()
	p.queue = queue
	p.stopCh = stopCh
	p.workerDone = done
	p.workerCancel = cancel
	p.asyncEvents = true
	p.workerReady = true
	p.workerStopping = false
	p.mu.Unlock()
	go func() {
		defer close(done)
		// 快速合并缓冲：订阅命中/添加下载等事件从首条到达起等待 aggregate_window 或达到上限后统一处理。
		var pending []pluginsdk.PluginEvent
		var batchStart time.Time
		var flushTimer *time.Timer
		var flushC <-chan time.Time
		stopFlushTimer := func() {
			if flushTimer != nil {
				flushTimer.Stop()
				flushTimer = nil
			}
			flushC = nil
		}
		flushBatch := func() {
			stopFlushTimer()
			if len(pending) == 0 {
				return
			}
			batch := pending
			pending = nil
			// 每组在 processBatch 内单独按 RequestTimeout×4 预算限时，避免前一组慢请求耗尽整批 90s。
			p.processBatch(workerCtx, batch)
		}
		// 整理合并缓冲：整理入库成功 / 媒体刮削从首条到达起等待 organize_window，
		// 让同一部剧陆续入库的多集（如 E01 先入库、E02-E05 几分钟后入库）合成一张卡片。
		var orgPending []pluginsdk.PluginEvent
		var orgStart time.Time
		var orgTimer *time.Timer
		var orgC <-chan time.Time
		stopOrgTimer := func() {
			if orgTimer != nil {
				orgTimer.Stop()
				orgTimer = nil
			}
			orgC = nil
		}
		flushOrg := func() {
			stopOrgTimer()
			if len(orgPending) == 0 {
				return
			}
			batch := orgPending
			orgPending = nil
			p.processBatch(workerCtx, batch)
		}
		for {
			if workerCtx.Err() != nil {
				stopFlushTimer()
				stopOrgTimer()
				return
			}
			select {
			case <-stopCh:
				if len(pending) > 0 {
					pluginsdk.LogWarn("MeoW 停止时仍有未合并事件被丢弃", map[string]any{"dropped": len(pending)})
				}
				if len(orgPending) > 0 {
					pluginsdk.LogWarn("MeoW 停止时仍有未合并整理事件被丢弃", map[string]any{"dropped": len(orgPending)})
				}
				if n := len(queue); n > 0 {
					pluginsdk.LogWarn("MeoW 停止时仍有未处理事件被丢弃", map[string]any{"dropped": n})
				}
				stopFlushTimer()
				stopOrgTimer()
				return
			case <-flushC:
				flushBatch()
			case <-orgC:
				flushOrg()
			case ev := <-queue:
				cfg := p.config()
				// 整理入库失败不等待合并窗口，也不因冲刷快速缓冲里的网络请求而延后，立即通知。
				failedTransfer := ev.Type == pluginsdk.EventTransferComplete && ev.Payload != nil && !toBoolDefault(ev.Payload["success"], true)
				if failedTransfer {
					ctx, eventCancel := context.WithTimeout(workerCtx, eventProcessTimeout(cfg))
					if err := p.processEvent(ctx, ev); err != nil && workerCtx.Err() == nil {
						pluginsdk.LogWarn("MeoW 事件处理失败", map[string]any{"type": ev.Type, "error": err.Error()})
					}
					eventCancel()
					continue
				}
				if aggregatableEvent(cfg, ev) {
					if delayedOrganizeEvent(ev) {
						window := time.Duration(cfg.OrganizeWindow) * time.Second
						if window <= 0 {
							window = 300 * time.Second
						}
						// 事件到达即登记「待发送」媒体键：宿主随后补发的入库批次通知先暂存，
						// 待整理卡片确认发送成功后再丢弃暂存通知，发送失败则补发暂存通知，避免通知丢失。
						if p.shouldHandleEvent(cfg, ev) {
							p.markOrganizePending([]pluginsdk.PluginEvent{ev})
						}
						if len(orgPending) == 0 {
							orgStart = time.Now()
							if orgTimer == nil {
								orgTimer = time.NewTimer(window)
							} else {
								if !orgTimer.Stop() {
									select {
									case <-orgTimer.C:
									default:
									}
								}
								orgTimer.Reset(window)
							}
							orgC = orgTimer.C
						}
						orgPending = append(orgPending, ev)
						// 上限保护：批量过大或等待满窗口立即合并推送。
						if len(orgPending) >= maxAggregateEvents || time.Since(orgStart) >= window {
							flushOrg()
						}
						continue
					}
					window := time.Duration(cfg.AggregateWindow) * time.Second
					if window <= 0 {
						window = 60 * time.Second
					}
					if len(pending) == 0 {
						batchStart = time.Now()
						if flushTimer == nil {
							flushTimer = time.NewTimer(window)
						} else {
							if !flushTimer.Stop() {
								select {
								case <-flushTimer.C:
								default:
								}
							}
							flushTimer.Reset(window)
						}
						flushC = flushTimer.C
					}
					pending = append(pending, ev)
					// 固定窗口：从首条事件到达起最多等待 window，到期统一合并推送。
					if len(pending) >= maxAggregateEvents || time.Since(batchStart) >= window {
						flushBatch()
					}
					continue
				}
				// 其他非合并事件（如宿主批次通知）：只冲刷快速缓冲；
				// 整理缓冲继续等待长窗口，避免打断多集合并。
				flushBatch()
				ctx, eventCancel := context.WithTimeout(workerCtx, eventProcessTimeout(cfg))
				if err := p.processEvent(ctx, ev); err != nil && workerCtx.Err() == nil {
					pluginsdk.LogWarn("MeoW 事件处理失败", map[string]any{"type": ev.Type, "error": err.Error()})
				}
				eventCancel()
			}
		}
	}()
}

func (p *Plugin) enqueue(ev pluginsdk.PluginEvent) bool {
	p.mu.RLock()
	queue := p.queue
	stopCh := p.stopCh
	p.mu.RUnlock()
	if queue == nil {
		return false
	}
	select {
	case <-stopCh:
		return false
	default:
	}
	select {
	case <-stopCh:
		return false
	case queue <- ev:
		return true
	default:
		return false
	}
}

// OnEvent 由宿主 /_internal/event 调用（宿主投递硬超时 2s），只做快速过滤与入队后立即返回。
func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	switch ev.Type {
	case pluginsdk.EventNoticeMessage, pluginsdk.EventTransferComplete, pluginsdk.EventSubscribeMatched,
		pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete,
		pluginsdk.EventDownloadAdded, pluginsdk.EventMediaScraped:
	default:
		return nil
	}
	cfg := p.config()
	if !cfg.Enabled {
		return nil
	}
	if !p.shouldHandleEvent(cfg, ev) {
		return nil
	}
	p.mu.RLock()
	async := p.asyncEvents && p.queue != nil && p.workerReady
	p.mu.RUnlock()
	if !async {
		// Stop/Init transition: never execute a long network operation inline on
		// the host event RPC (which has a hard ~2s delivery budget).
		p.mu.RLock()
		stopping := p.workerStopping
		p.mu.RUnlock()
		if stopping {
			pluginsdk.LogWarn("MeoW 事件 worker 不可用，丢弃事件", map[string]any{"type": ev.Type})
			return errors.New("MeoW 事件 worker 不可用")
		}
		ctx, cancel := context.WithTimeout(context.Background(), eventProcessTimeout(cfg))
		defer cancel()
		return p.processEvent(ctx, ev)
	}
	if !p.enqueue(ev) {
		pluginsdk.LogWarn("MeoW 事件队列已满或已停止，丢弃事件", map[string]any{"type": ev.Type})
		return errors.New("MeoW 事件队列不可用")
	}
	return nil
}

// categoryAllowed 判断通知分类是否在「接收的通知类型」白名单内（留空表示全部接收）。
// 语义对齐宿主 v1.0.17 channelAllowsCategory（internal/notify/queue.go）：
//   - 命中显式分类即放行；
//   - 「115风控」「插件」「智能体」「手动处理」未单独勾选时回退「系统」开关；
//   - 第三方自定义分类未单独配置时回退「插件」或「系统」开关（Fail-Closed，不会默认放行）。
func categoryAllowed(cfg Config, cat string) bool {
	if len(cfg.MsgTypes) == 0 {
		return true
	}
	norm := normalizeCategory(cat)
	if norm == "" {
		norm = "系统"
	}
	allowed := make(map[string]bool, len(cfg.MsgTypes))
	for _, m := range cfg.MsgTypes {
		if n := normalizeCategory(m); n != "" {
			allowed[n] = true
		}
	}
	if allowed[norm] {
		return true
	}
	switch norm {
	case "115风控", "插件", "智能体", "手动处理":
		if allowed["系统"] {
			return true
		}
	}
	// 未知/自定义分类（常见于第三方插件自定义 MType）依次兼容「插件」与「系统」开关。
	if !isKnownCategory(norm) && (allowed["插件"] || allowed["系统"]) {
		return true
	}
	return false
}

// noticeCategory 返回通知的规范分类；未标明类型按「系统」筛选（对应 Neo 的「其它」兼容分类）。
// 未识别的 MType（含宿主内部使用的「交互」）保持原值作为自定义分类，由 categoryAllowed
// 按「插件/系统」回退策略处理，与宿主 #535 的 Fail-Closed 语义一致。
func noticeCategory(mtype string) string {
	cat := normalizeCategory(mtype)
	if cat == "" {
		return "系统"
	}
	return cat
}

func (p *Plugin) shouldHandleEvent(cfg Config, ev pluginsdk.PluginEvent) bool {
	switch ev.Type {
	case pluginsdk.EventNoticeMessage:
		if !cfg.NoticeEnabled {
			return false
		}
		d := parseNotice(ev.Payload)
		if strings.TrimSpace(d.Title) == "" && strings.TrimSpace(d.Text) == "" {
			return false
		}
		// 定向通知（指定用户或仅管理员范围）默认留在原渠道；对应 MeoW 的「同时转发定向通知」开关。
		if !cfg.IncludeDirected && (strings.TrimSpace(d.UserID) != "" || strings.TrimSpace(d.Username) != "") {
			return false
		}
		return categoryAllowed(cfg, noticeCategory(d.MType))
	case pluginsdk.EventTransferComplete:
		return cfg.EventTransfer && categoryAllowed(cfg, "整理入库")
	case pluginsdk.EventSubscribeMatched, pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete:
		return cfg.EventSubscribe && categoryAllowed(cfg, "订阅")
	case pluginsdk.EventDownloadAdded:
		return cfg.EventDownload && categoryAllowed(cfg, "资源下载")
	case pluginsdk.EventMediaScraped:
		return cfg.EventScraped && categoryAllowed(cfg, "媒体服务器")
	}
	return false
}

// eventProcessTimeout 返回单条事件（含 TMDB 补查与最多 4 次 413 降级请求）的处理预算。
// 旧实现固定 45s，request_timeout=30 时连第 2 档降级都可能被外层 context 提前截断。
func eventProcessTimeout(cfg Config) time.Duration {
	reqTimeout := cfg.RequestTimeout
	if reqTimeout < 3 {
		reqTimeout = 10
	}
	return time.Duration(reqTimeout*4+15) * time.Second
}

// processEvent 是事件的实际处理逻辑（由 worker 或测试同步调用）：
// 先按配置做窗口内去重，再分派到具体事件处理函数。
func (p *Plugin) processEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := p.config()
	if !cfg.Enabled {
		return nil
	}
	if !p.shouldHandleEvent(cfg, ev) {
		return nil
	}
	if cfg.DedupEnabled {
		key := eventDedupKey(ev)
		if !p.seen.claim(key, p.now(), time.Duration(cfg.DedupWindow)*time.Second) {
			pluginsdk.LogInfo("MeoW 重复事件已抑制", map[string]any{"type": ev.Type})
			return nil
		}
		if err := p.dispatchEvent(ctx, cfg, ev); err != nil {
			// 推送失败时撤销去重登记，允许同一事件的后续重投继续尝试。
			p.seen.forget(key)
			return err
		}
		return nil
	}
	return p.dispatchEvent(ctx, cfg, ev)
}

// processBatch 处理同批合并缓冲中的事件：先去重，再按媒体分组；
// 组内只有 1 条时沿用单事件卡片（字段与旧版一致），多条时合并为一张汇总卡片。
func (p *Plugin) processBatch(ctx context.Context, events []pluginsdk.PluginEvent) {
	if len(events) == 0 {
		return
	}
	cfg := p.config()
	if !cfg.Enabled {
		return
	}
	type batchGroup struct {
		aggregate bool
		evs       []pluginsdk.PluginEvent
		keys      []string
	}
	kept := make([]pluginsdk.PluginEvent, 0, len(events))
	keptKeys := make([]string, 0, len(events))
	for _, ev := range events {
		if !p.shouldHandleEvent(cfg, ev) {
			continue
		}
		key := ""
		if cfg.DedupEnabled {
			key = eventDedupKey(ev)
			if !p.seen.claim(key, p.now(), time.Duration(cfg.DedupWindow)*time.Second) {
				pluginsdk.LogInfo("MeoW 重复事件已抑制", map[string]any{"type": ev.Type})
				continue
			}
		}
		kept = append(kept, ev)
		keptKeys = append(keptKeys, key)
	}
	if len(kept) == 0 {
		return
	}
	groups := map[string]*batchGroup{}
	order := make([]string, 0, len(kept))
	for i, ev := range kept {
		gk := eventAggregateGroupKey(cfg, ev)
		aggregate := gk != ""
		if !aggregate {
			gk = fmt.Sprintf("single:%d", i)
		} else {
			gk = "agg:" + gk
		}
		g, ok := groups[gk]
		if !ok {
			g = &batchGroup{aggregate: aggregate}
			groups[gk] = g
			order = append(order, gk)
		}
		g.evs = append(g.evs, ev)
		g.keys = append(g.keys, keptKeys[i])
	}
	for idx, gk := range order {
		if ctx.Err() != nil {
			// 尚未发送的分组撤销预占的去重键，避免取消后重投被静默抑制。
			for _, rest := range order[idx:] {
				for _, k := range groups[rest].keys {
					p.seen.forget(k)
				}
			}
			return
		}
		g := groups[gk]
		var err error
		groupCtx, groupCancel := context.WithTimeout(ctx, eventProcessTimeout(cfg))
		if g.aggregate && len(g.evs) > 1 {
			payloads := make([]map[string]any, 0, len(g.evs))
			for _, ev := range g.evs {
				payloads = append(payloads, ev.Payload)
			}
			var notice eventNotice
			hasTransfer := false
			for _, ev := range g.evs {
				if ev.Type == pluginsdk.EventTransferComplete {
					hasTransfer = true
				}
			}
			switch g.evs[0].Type {
			case pluginsdk.EventTransferComplete:
				notice = mergedTransferNotice(payloads)
			case pluginsdk.EventMediaScraped:
				notice = mergedScrapedNotice(payloads)
			case pluginsdk.EventSubscribeMatched, pluginsdk.EventDownloadAdded:
				// 同组可能混有 subscribe.matched 与 download.added，统一按事件构造合并卡片。
				notice = mergedSubscriptionNotice(g.evs)
			}
			if notice.Title == "" && len(notice.Pairs) == 0 {
				err = p.dispatchEvent(groupCtx, cfg, g.evs[0])
			} else {
				pluginsdk.LogInfo("MeoW 同批事件已合并推送", map[string]any{"type": g.evs[0].Type, "events": len(g.evs)})
				err = p.sendEventWith(groupCtx, cfg, notice)
				if err == nil && hasTransfer {
					p.rememberOrganizeEvents(g.evs)
				}
			}
		} else {
			err = p.dispatchEvent(groupCtx, cfg, g.evs[0])
		}
		groupCancel()
		if err != nil {
			for _, k := range g.keys {
				p.seen.forget(k)
			}
			// 整理卡片发送失败：撤销待发送登记，并补发等待期间被暂存的宿主入库批次通知。
			p.releaseOrganizePending(cfg, g.evs)
			if ctx.Err() == nil {
				pluginsdk.LogWarn("MeoW 事件处理失败", map[string]any{"type": g.evs[0].Type, "count": len(g.evs), "error": err.Error()})
			}
		}
	}
}

// organizeEventKey 返回整理入库成功事件的媒体键（标题|年份）；非整理成功事件返回空串。
func organizeEventKey(ev pluginsdk.PluginEvent) string {
	if ev.Type != pluginsdk.EventTransferComplete || ev.Payload == nil {
		return ""
	}
	if !toBoolDefault(ev.Payload["success"], true) {
		return ""
	}
	title := strings.TrimSpace(toStr(ev.Payload["title"]))
	year := strings.TrimSpace(toStr(ev.Payload["year"]))
	if year == "" {
		title, year = splitTitleYear(title)
	}
	return organizeTitleKey(title, year)
}

// markOrganizePending 登记已进入整理合并窗口、但整理入库卡片尚未成功发出的媒体键。
func (p *Plugin) markOrganizePending(events []pluginsdk.PluginEvent) {
	if p.organizePending == nil {
		return
	}
	now := p.now()
	for _, ev := range events {
		if key := organizeEventKey(ev); key != "" {
			p.organizePending.add(key, now, recentOrganizeWindow)
		}
	}
}

// rememberOrganizeEvents 记录刚成功发出的整理入库卡片的媒体键，供后续宿主批次通知去重；
// 同时清除待发送登记与等待期间暂存的宿主入库通知（卡片已成功发出，不再补发）。
func (p *Plugin) rememberOrganizeEvents(events []pluginsdk.PluginEvent) {
	now := p.now()
	for _, ev := range events {
		key := organizeEventKey(ev)
		if key == "" {
			continue
		}
		if p.organizePending != nil {
			p.organizePending.remove(key)
		}
		if p.dropHeldNotice(key) {
			pluginsdk.LogInfo("MeoW 整理入库卡片已发送，丢弃暂存的宿主入库批次通知", map[string]any{"key": key})
		}
		if p.recentOrganize != nil {
			p.recentOrganize.add(key, now, recentOrganizeWindow)
		}
	}
}

// releaseOrganizePending 在整理卡片发送失败时清除待发送登记，并补发此前暂存的宿主入库通知，
// 避免「宿主入库通知已被暂存、整理卡片又发送失败」导致通知彻底丢失。
func (p *Plugin) releaseOrganizePending(cfg Config, events []pluginsdk.PluginEvent) {
	if p.organizePending == nil {
		return
	}
	for _, ev := range events {
		key := organizeEventKey(ev)
		if key == "" {
			continue
		}
		p.organizePending.remove(key)
		held, ok := p.takeHeldNotice(key)
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), eventProcessTimeout(cfg))
		in := RenderInput{Title: held.Title, Text: held.Text, Image: held.Image, Link: held.Link, Category: noticeCategory(held.MType)}
		_, err := p.sendCard(ctx, cfg, in)
		cancel()
		if err != nil {
			pluginsdk.LogWarn("MeoW 整理入库卡片失败后补发宿主入库通知也失败", map[string]any{"title": held.Title, "error": err.Error()})
		} else {
			pluginsdk.LogInfo("MeoW 整理入库卡片发送失败，已补发宿主入库批次通知", map[string]any{"title": held.Title})
		}
	}
}

func (p *Plugin) dropHeldNotice(key string) bool {
	p.heldMu.Lock()
	defer p.heldMu.Unlock()
	if p.heldNotices == nil {
		return false
	}
	if _, ok := p.heldNotices[key]; ok {
		delete(p.heldNotices, key)
		return true
	}
	return false
}

func (p *Plugin) takeHeldNotice(key string) (pluginsdk.NoticeMessageEventData, bool) {
	p.heldMu.Lock()
	defer p.heldMu.Unlock()
	if p.heldNotices == nil {
		return pluginsdk.NoticeMessageEventData{}, false
	}
	d, ok := p.heldNotices[key]
	if ok {
		delete(p.heldNotices, key)
	}
	return d, ok
}

// holdOrganizeNoticeIfPending 在整理卡片仍处于合并窗口（尚未发送）时暂存宿主入库批次通知；
// 返回 true 表示已暂存并应由调用方跳过即时发送。
func (p *Plugin) holdOrganizeNoticeIfPending(d pluginsdk.NoticeMessageEventData) bool {
	if p.organizePending == nil {
		return false
	}
	key := hostNoticeTitleKey(d.Title)
	if key == "" || !p.organizePending.has(key, p.now(), recentOrganizeWindow) {
		return false
	}
	p.heldMu.Lock()
	if p.heldNotices == nil {
		p.heldNotices = map[string]pluginsdk.NoticeMessageEventData{}
	}
	p.heldNotices[key] = d
	p.heldMu.Unlock()
	return true
}

// hostOrganizeNoticeDuplicate 判断宿主补发的「🎬 入库完成」批次通知是否与本插件刚成功发出的整理入库卡片重复。
func (p *Plugin) hostOrganizeNoticeDuplicate(d pluginsdk.NoticeMessageEventData) bool {
	if p.recentOrganize == nil {
		return false
	}
	key := hostNoticeTitleKey(d.Title)
	if key == "" {
		return false
	}
	return p.recentOrganize.has(key, p.now(), recentOrganizeWindow)
}

// dispatchEvent 按事件类型生成卡片并推送（不含去重与合并）。
func (p *Plugin) dispatchEvent(ctx context.Context, cfg Config, ev pluginsdk.PluginEvent) error {
	if !cfg.Enabled {
		return nil
	}
	if !p.shouldHandleEvent(cfg, ev) {
		return nil
	}
	switch ev.Type {
	case pluginsdk.EventNoticeMessage:
		d := parseNotice(ev.Payload)
		if cfg.DedupEnabled {
			if p.hostOrganizeNoticeDuplicate(d) {
				pluginsdk.LogInfo("MeoW 宿主入库批次通知与已发送的整理入库卡片重复，已抑制", map[string]any{"title": d.Title})
				return nil
			}
			if p.holdOrganizeNoticeIfPending(d) {
				pluginsdk.LogInfo("MeoW 宿主入库批次通知暂存，待整理入库卡片发送结果确认", map[string]any{"title": d.Title})
				return nil
			}
		}
		in := RenderInput{Title: d.Title, Text: d.Text, Image: d.Image, Link: d.Link, Category: noticeCategory(d.MType)}
		_, err := p.sendCard(ctx, cfg, in)
		return err
	case pluginsdk.EventTransferComplete:
		err := p.handleTransferEvent(ctx, cfg, ev.Payload)
		if err == nil {
			p.rememberOrganizeEvents([]pluginsdk.PluginEvent{ev})
		}
		return err
	case pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete:
		return p.handleSubscribeLifecycleEvent(ctx, cfg, ev.Type, ev.Payload)
	case pluginsdk.EventSubscribeMatched:
		return p.handleSubscribeEvent(ctx, cfg, ev.Payload)
	case pluginsdk.EventDownloadAdded:
		return p.handleDownloadEvent(ctx, cfg, ev.Payload)
	case pluginsdk.EventMediaScraped:
		return p.handleScrapedEvent(ctx, cfg, ev.Payload)
	}
	return nil
}

// sendCard 构建卡片并推送（记录历史）；返回的 outcome 仅在未配置地址昵称时可能未记录。
func (p *Plugin) sendCard(ctx context.Context, cfg Config, in RenderInput) (*pushOutcome, error) {
	return p.sendCardWithOutcome(ctx, cfg, in)
}

func (p *Plugin) sendCardWithOutcome(ctx context.Context, cfg Config, in RenderInput) (*pushOutcome, error) {
	card := buildCard(cfg, in)
	out := p.deliverCard(ctx, cfg, card, true)
	fields := map[string]any{"ok": out.OK, "uncertain": out.Uncertain, "tier": out.Tier, "mode": out.Mode, "category": card.Category, "title": card.Title, "detail": out.Detail}
	if out.OK {
		pluginsdk.LogInfo("MeoW 通知已受理", fields)
	} else {
		pluginsdk.LogWarn("MeoW 通知未送达", fields)
	}
	if !out.OK {
		return &out, errors.New("MeoW 通知未送达")
	}
	return &out, nil
}

// ---- 业务事件 → 通知卡片 ----

type eventNotice struct {
	Title     string
	Category  string
	Pairs     [][2]string
	TMDBID    int
	MediaType string // movie | tv
	Link      string
	Image     string
}

func addField(pairs *[][2]string, key, value string) {
	v := strings.TrimSpace(value)
	if v == "" {
		return
	}
	*pairs = append(*pairs, [2]string{key, v})
}

func joinTitleYear(title, year string) string {
	t := strings.TrimSpace(title)
	y := strings.TrimSpace(year)
	if t == "" {
		return y
	}
	if y == "" || strings.Contains(t, y) {
		return t
	}
	return t + "（" + y + "）"
}

func formatEpisode(season, episode *int) string {
	if season == nil && episode == nil {
		return ""
	}
	if season != nil && episode != nil {
		return fmt.Sprintf("S%02dE%02d", *season, *episode)
	}
	if season != nil {
		return fmt.Sprintf("S%02d", *season)
	}
	return fmt.Sprintf("E%02d", *episode)
}

// formatTransferEpisode 仅为电视剧展示季集：宿主 transfer.complete 对电影也会携带
// season=0 的零值（明确保留的 S00 语义），直接格式化会把电影显示成「S00」；
// 同时读取宿主提供的 episodes 数组，避免多集包只显示季号。
func formatTransferEpisode(mediaType string, season, episode *int, episodes []int) string {
	if mediaType != "tv" {
		return ""
	}
	if len(episodes) == 0 {
		return formatEpisode(season, episode)
	}
	sorted := make([]int, 0, len(episodes))
	seen := map[int]bool{}
	for _, ep := range episodes {
		if ep < 0 || seen[ep] {
			continue
		}
		seen[ep] = true
		sorted = append(sorted, ep)
	}
	if len(sorted) == 0 {
		return formatEpisode(season, episode)
	}
	sort.Ints(sorted)
	epText := ""
	if len(sorted) == 1 {
		epText = fmt.Sprintf("E%02d", sorted[0])
	} else if sorted[len(sorted)-1]-sorted[0] == len(sorted)-1 {
		epText = fmt.Sprintf("E%02d-E%02d", sorted[0], sorted[len(sorted)-1])
	} else {
		parts := make([]string, 0, len(sorted))
		for _, ep := range sorted {
			parts = append(parts, fmt.Sprintf("E%02d", ep))
		}
		epText = strings.Join(parts, "、")
	}
	if season != nil {
		return fmt.Sprintf("S%02d%s", *season, epText)
	}
	return epText
}

// formatEventSeasonEpisode 统一订阅/刮削事件的季集展示：电影不展示宿主零值 S00，
// 有集号/多集范围时展示完整区间，缺集号时退化为季号。
func formatEventSeasonEpisode(mediaType string, p map[string]any) string {
	if mediaType == "movie" {
		return ""
	}
	season := payloadSeason(p)
	if eps := payloadEpisodeNumbers(p); len(eps) > 0 {
		return formatTransferEpisode("tv", season, nil, eps)
	}
	return formatEpisode(season, nil)
}

func normalizeMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影", "film":
		return "movie"
	case "tv", "电视剧", "剧集", "series":
		return "tv"
	}
	return ""
}

func mediaTypeLabel(mediaType string) string {
	switch mediaType {
	case "movie":
		return "电影"
	case "tv":
		return "电视剧"
	}
	return ""
}

func tmdbLink(mediaType string, tmdbID int) string {
	if tmdbID <= 0 || (mediaType != "movie" && mediaType != "tv") {
		return ""
	}
	return fmt.Sprintf("https://www.themoviedb.org/%s/%d", mediaType, tmdbID)
}

func formatBytes(n int64) string {
	if n <= 0 {
		return ""
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(n)/float64(div), "KMGTP"[exp])
}

func (p *Plugin) sendEventWith(ctx context.Context, cfg Config, en eventNotice) error {
	_, err := p.sendEventWithOutcome(ctx, cfg, en)
	return err
}

func (p *Plugin) sendEventWithOutcome(ctx context.Context, cfg Config, en eventNotice) (*pushOutcome, error) {
	pairs := append([][2]string(nil), en.Pairs...)
	image := en.Image
	if cfg.EnrichMetadata && en.TMDBID > 0 && en.MediaType != "" {
		if meta := p.fetchTMDB(ctx, en.MediaType, en.TMDBID); meta != nil {
			if meta.VoteAverage > 0 {
				pairs = append(pairs, [2]string{"评分", fmt.Sprintf("%.1f/10", meta.VoteAverage)})
			}
			if len(meta.Genres) > 0 {
				pairs = append(pairs, [2]string{"类型", strings.Join(meta.Genres, " / ")})
			}
			if ov := clipRunes(collapseWhitespace(meta.Overview), 120); ov != "" {
				pairs = append(pairs, [2]string{"简介", ov})
			}
			if poster := tmdbPoster(meta.PosterPath); poster != "" {
				image = poster
			}
			// 宿主 main #570：消费结构化 Status / NextEpisodeToAir / LastEpisodeToAir。
			// 宿主未提供这些字段（空/缺省）时不新增对应行，其余卡片内容保持不变。
			if meta.MediaType == "tv" || en.MediaType == "tv" {
				if st := tmdbTVStatusLabel(meta.Status); st != "" {
					pairs = append(pairs, [2]string{"连载状态", st})
				}
				if meta.NextEpisodeToAir != nil {
					if brief := formatTMDBEpisodeBrief(meta.NextEpisodeToAir); brief != "" {
						pairs = append(pairs, [2]string{"下集", brief})
					}
				} else if meta.LastEpisodeToAir != nil {
					if brief := formatTMDBEpisodeBrief(meta.LastEpisodeToAir); brief != "" {
						pairs = append(pairs, [2]string{"最新集", brief})
					}
				}
			}
		}
	}
	lines := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		lines = append(lines, kv[0]+"："+kv[1])
	}
	in := RenderInput{
		Title: en.Title, Text: strings.Join(lines, "\n"),
		RichMessage: renderFieldTable(pairs), RichFormat: "html",
		Image: image, Link: en.Link, Category: en.Category,
	}
	return p.sendCardWithOutcome(ctx, cfg, in)
}

// tmdbTVStatusLabel 将宿主 TMDBMetadataResponse.Status 常见取值本地化；未知值原样保留。
func tmdbTVStatusLabel(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "":
		return ""
	case "ended":
		return "已完结"
	case "canceled", "cancelled":
		return "已取消"
	case "returning series":
		return "连载中"
	case "in production":
		return "制作中"
	case "planned":
		return "计划中"
	case "pilot":
		return "试播集"
	default:
		return clipRunes(s, 40)
	}
}

// formatTMDBEpisodeBrief 将宿主结构化 TMDBEpisodeItem 格式化为「SxxExx（播出日期）」。
func formatTMDBEpisodeBrief(ep *pluginsdk.TMDBEpisodeItem) string {
	if ep == nil {
		return ""
	}
	label := ""
	switch {
	case ep.SeasonNumber > 0 && ep.EpisodeNumber > 0:
		label = fmt.Sprintf("S%02dE%02d", ep.SeasonNumber, ep.EpisodeNumber)
	case ep.SeasonNumber > 0:
		label = fmt.Sprintf("S%02d", ep.SeasonNumber)
	case ep.EpisodeNumber > 0:
		label = fmt.Sprintf("E%02d", ep.EpisodeNumber)
	}
	air := clipRunes(strings.TrimSpace(ep.AirDate), 32)
	switch {
	case label != "" && air != "":
		return label + "（" + air + "）"
	case label != "":
		return label
	default:
		return air
	}
}

// tmdbIDFromMediaIdentity 在 tmdbid 缺省时安全推导 TMDB ID：仅当规范媒体来源为 TMDB
// 且 media_id 为纯数字时成立；douban/bangumi 等来源无法在 metadata:read 权限内安全映射，
// 保持不推导（避免把非 TMDB ID 当 TMDB ID 查询）。
func tmdbIDFromMediaIdentity(tmdbID int, mediaSource, mediaID string) int {
	if tmdbID > 0 {
		return tmdbID
	}
	src := strings.ToLower(strings.TrimSpace(mediaSource))
	if src != "tmdb" && src != "themoviedb" {
		return 0
	}
	id := strings.TrimSpace(mediaID)
	if id == "" {
		return 0
	}
	n := 0
	for _, r := range id {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
		if n > 1<<31-1 {
			return 0
		}
	}
	return n
}

func tmdbPoster(posterPath string) string {
	path := strings.TrimSpace(posterPath)
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "https://") || strings.HasPrefix(path, "http://") {
		u, ok := safeURL(path, true)
		if !ok {
			return ""
		}
		return u
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return TMDBImageOrigin + "/t/p/w500" + path
}

// fetchTMDB 调用宿主 TMDB 元数据能力（metadata:read），带 10 分钟内存缓存；失败返回 nil（静默降级）。
func (p *Plugin) fetchTMDB(ctx context.Context, mediaType string, tmdbID int) *pluginsdk.TMDBMetadataResponse {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return nil
	}
	metadataGranted := func() bool {
		p.mu.RLock()
		defer p.mu.RUnlock()
		return p.granted == nil || p.granted[pluginsdk.PermMetadataRead]
	}
	if !metadataGranted() {
		// 授权可能在运行期补授；显式缺失 metadata:read 时先刷新权限快照再决定是否跳过。
		p.refreshCapabilities(ctx)
		if !metadataGranted() {
			return nil
		}
	}
	key := fmt.Sprintf("%s:%d", mediaType, tmdbID)
	now := p.now()
	p.metaMu.Lock()
	if ent, ok := p.metaCache[key]; ok && now.Before(ent.expires) {
		p.metaMu.Unlock()
		return ent.meta
	}
	p.metaMu.Unlock()

	fetch := func() (*pluginsdk.TMDBMetadataResponse, error) {
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		return host.GetTMDBMetadata(cctx, mediaType, tmdbID, "zh-CN")
	}
	meta, err := fetch()
	if errors.Is(err, pluginsdk.ErrForbidden) {
		// 快照过期或服务端返回授权拒绝时复查一次权限，补授后立即生效。
		p.refreshCapabilities(ctx)
		if metadataGranted() && ctx.Err() == nil {
			meta, err = fetch()
		}
	}
	if err != nil || meta == nil {
		if err != nil && ctx.Err() == nil {
			pluginsdk.LogDebug("MeoW 补查 TMDB 元数据失败，已跳过海报与简介", map[string]any{"tmdb_id": tmdbID, "error": err.Error()})
		}
		return nil
	}
	p.metaMu.Lock()
	if len(p.metaCache) > 128 {
		p.metaCache = map[string]tmdbCacheEntry{}
	}
	p.metaCache[key] = tmdbCacheEntry{meta: meta, expires: now.Add(10 * time.Minute)}
	p.metaMu.Unlock()
	return meta
}

func (p *Plugin) handleTransferEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	// 宿主 transfer.complete 规范媒体身份与剧集组：仅 TMDB 身份可安全推导 tmdb_id（其余来源无法在 metadata:read 下映射）。
	mediaSource := firstString(payload, "media_source")
	mediaID := firstString(payload, "media_id")
	episodeGroup := firstString(payload, "episode_group")
	rawTMDBID := int(toInt64(payload["tmdb_id"]))
	tmdbID := tmdbIDFromMediaIdentity(rawTMDBID, mediaSource, mediaID)
	d := pluginsdk.TransferCompleteEventData{
		TransferID:   toInt64(payload["transfer_id"]),
		SrcPath:      toStr(payload["src_path"]),
		DestPath:     toStr(payload["dest_path"]),
		DestStorage:  toStr(payload["dest_storage"]),
		CloudPath:    toStr(payload["cloud_path"]),
		StrmPath:     toStr(payload["strm_path"]),
		Title:        toStr(payload["title"]),
		Year:         toStr(payload["year"]),
		MediaType:    normalizeMediaType(toStr(payload["media_type"])),
		TMDBID:       rawTMDBID,
		MediaSource:  mediaSource,
		MediaID:      mediaID,
		Season:       toIntPtr(payload["season"]),
		Episode:      toIntPtr(payload["episode"]),
		Episodes:     toIntSlice(payload["episodes"]),
		EpisodeGroup: episodeGroup,
		Success:      toBoolDefault(payload["success"], true),
	}
	if d.Title == "" && d.DestPath == "" && d.SrcPath == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatTransferEpisode(d.MediaType, d.Season, d.Episode, d.Episodes))
	// 剧集组在宿主提供时展示；非 TMDB 主身份展示为「来源:ID」。
	addField(&pairs, "剧集组", d.EpisodeGroup)
	if d.MediaSource != "" && d.MediaID != "" {
		if src := strings.ToLower(strings.TrimSpace(d.MediaSource)); src != "tmdb" && src != "themoviedb" {
			addField(&pairs, "媒体标识", d.MediaSource+":"+d.MediaID)
		}
	}
	if d.Success {
		addField(&pairs, "状态", "入库成功")
	} else {
		addField(&pairs, "状态", "入库失败")
	}
	addField(&pairs, "存储", d.DestStorage)
	addField(&pairs, "入库路径", d.DestPath)
	addField(&pairs, "云端路径", d.CloudPath)
	addField(&pairs, "STRM", d.StrmPath)
	if len(pairs) == 0 {
		return nil
	}
	title := "整理入库完成"
	if !d.Success {
		title = "整理入库异常"
	}
	return p.sendEventWith(ctx, cfg, eventNotice{Title: title, Category: "整理入库", Pairs: pairs, TMDBID: tmdbID, MediaType: d.MediaType, Link: tmdbLink(d.MediaType, tmdbID)})
}

func (p *Plugin) handleSubscribeEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	tmdbID := int(toInt64(payload["tmdb_id"]))
	d := pluginsdk.SubscribeMatchedEventData{
		SubscribeID:  toInt64(payload["subscribe_id"]),
		Title:        toStr(payload["title"]),
		Year:         toStr(payload["year"]),
		MediaType:    normalizeMediaType(toStr(payload["media_type"])),
		TMDBID:       tmdbID,
		Season:       payloadSeason(payload),
		TorrentTitle: toStr(payload["torrent_title"]),
		Site:         toStr(payload["site"]),
	}
	if d.Title == "" && d.TorrentTitle == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "订阅", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatEventSeasonEpisode(d.MediaType, payload))
	addField(&pairs, "站点", d.Site)
	addField(&pairs, "种子", d.TorrentTitle)
	if d.SubscribeID > 0 {
		addField(&pairs, "订阅 ID", strconv.FormatInt(d.SubscribeID, 10))
	}
	return p.sendEventWith(ctx, cfg, eventNotice{Title: "订阅命中", Category: "订阅", Pairs: pairs, TMDBID: d.TMDBID, MediaType: d.MediaType, Link: tmdbLink(d.MediaType, d.TMDBID)})
}

func (p *Plugin) handleSubscribeLifecycleEvent(ctx context.Context, cfg Config, eventType string, payload map[string]any) error {
	// SubscribeLifecycleEventData 原生字段：name/type/tmdbid/subscribe_id/state/sites/poster/archive_reason。
	name := toStr(payload["name"])
	year := toStr(payload["year"])
	state := toStr(payload["state"])
	mediaType := toStr(payload["type"])
	mediaSource := firstString(payload, "media_source")
	mediaID := firstString(payload, "media_id")
	tmdbID := tmdbIDFromMediaIdentity(int(toInt64(payload["tmdbid"])), mediaSource, mediaID)
	d := pluginsdk.SubscribeMatchedEventData{
		SubscribeID: toInt64(payload["subscribe_id"]),
		Title:       name,
		Year:        year,
		MediaType:   normalizeMediaType(mediaType),
		TMDBID:      tmdbID,
		Season:      payloadSeason(payload),
	}
	if d.Title == "" {
		return nil
	}
	// 宿主 SubscribeLifecycleEventData.state 为订阅状态码（N/R/P/S/H），archive_reason 来自 #603 生命周期归档原因。
	stateLabel := subscribeStateLabel(state)
	archiveReason := subscribeArchiveReasonLabel(firstString(payload, "archive_reason"))
	pairs := [][2]string{}
	addField(&pairs, "订阅", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatEventSeasonEpisode(d.MediaType, payload))
	addField(&pairs, "媒体类型", mediaTypeLabel(d.MediaType))
	if eventType != pluginsdk.EventSubscribeComplete {
		addField(&pairs, "状态", stateLabel)
	} else {
		// 订阅完成事件本身即代表归档完成：有归档原因时优先展示具体原因，避免暴露 R/N 等内部码。
		addField(&pairs, "状态", firstNonEmptyString(archiveReason, "已完成归档"))
	}
	if d.SubscribeID > 0 {
		addField(&pairs, "订阅 ID", strconv.FormatInt(d.SubscribeID, 10))
	}
	if len(pairs) == 0 {
		return nil
	}
	cardTitle := "新增订阅"
	switch eventType {
	case pluginsdk.EventSubscribeComplete:
		cardTitle = "订阅已完成"
	case pluginsdk.EventSubscribeAdded:
		cardTitle = "新增订阅"
	default:
		cardTitle = "订阅命中"
	}
	return p.sendEventWith(ctx, cfg, eventNotice{
		Title: cardTitle, Category: "订阅", Pairs: pairs, TMDBID: d.TMDBID, MediaType: d.MediaType,
		Link: tmdbLink(d.MediaType, d.TMDBID), Image: subscribePosterImageURL(payload["poster"]),
	})
}

// subscribePosterImageURL 将宿主 sanitizeSubscribePoster 放行的海报值归一化为 HTTPS 图片 URL。
// 宿主脱敏允许公网 http(s) 绝对地址或相对 TMDB 路径（/abc.jpg、/t/p/w500/abc.jpg）；
// 卡片 normalizePicture 仅接受 HTTPS 绝对地址，因此相对路径需补全域名与尺寸前缀，避免未开启
// EnrichMetadata 或 TMDB 补查失败时海报被静默丢弃。
func subscribePosterImageURL(raw any) string {
	p := strings.TrimSpace(toStr(raw))
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "https://") || strings.HasPrefix(p, "http://") {
		return tmdbPoster(p)
	}
	if strings.HasPrefix(p, "/t/p/") {
		u := TMDBImageOrigin + p
		if v, ok := safeURL(u, true); ok {
			return v
		}
		return ""
	}
	if strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") {
		return tmdbPoster(p)
	}
	return ""
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// subscribeStateLabel 将宿主订阅状态码映射为中文；非内置编码（如宿主已返回中文描述）原样保留。
func subscribeStateLabel(state string) string {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "N":
		return "新建"
	case "R":
		return "订阅中"
	case "P":
		return "待定"
	case "S":
		return "暂停"
	case "H":
		return "洗版待机"
	}
	return state
}

func subscribeArchiveReasonLabel(reason string) string {
	switch strings.TrimSpace(reason) {
	case "":
		return ""
	case "best_version_timeout":
		return "洗版超时自动归档"
	case "manual":
		return "手动归档"
	default:
		return "归档原因：" + strings.TrimSpace(reason)
	}
}

func (p *Plugin) handleDownloadEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	// download.added 原生 DTO 字段：title/title_year/torrent_title/site_name/media_type/tmdbid/season_episode/
	// download_episodes/genre_ids 等；标题优先使用带年份的 title_year，种子标题单独展示。genre_ids 不消费（见下方说明）。
	// title_is_fallback=true 时 title 只是回退资源名（种子名），不能当作干净媒体标题；此时优先展示 title_year，
	// 资源名只以「种子」展示一次，避免重复/误标。
	rawTitle := toStr(payload["title"])
	titleYear := toStr(payload["title_year"])
	rawTorrentTitle := toStr(payload["torrent_title"])
	titleIsFallback := toBoolDefault(payload["title_is_fallback"], false)
	mediaSource := firstString(payload, "media_source")
	mediaID := firstString(payload, "media_id")

	title := firstString(payload, "title_year", "title")
	torrentTitle := rawTorrentTitle
	if title == "" {
		title = torrentTitle
		torrentTitle = ""
	}
	mediaType := normalizeMediaType(toStr(payload["media_type"]))
	rawTMDBID := int(toInt64(payload["tmdbid"]))
	tmdbID := tmdbIDFromMediaIdentity(rawTMDBID, mediaSource, mediaID)
	d := pluginsdk.DownloadAddedEventData{
		DownloadHash:     toStr(payload["download_hash"]),
		Downloader:       toStr(payload["downloader"]),
		SiteName:         toStr(payload["site_name"]),
		Title:            title,
		TitleIsFallback:  titleIsFallback,
		TitleYear:        titleYear,
		MediaType:        toStr(payload["media_type"]),
		MediaSource:      mediaSource,
		MediaID:          mediaID,
		TorrentTitle:     torrentTitle,
		SeasonEpisode:    toStr(payload["season_episode"]),
		DownloadEpisodes: toStr(payload["download_episodes"]),
		TMDBID:           rawTMDBID,
		SavePath:         toStr(payload["save_path"]),
		Size:             toInt64(payload["size"]),
		SubscribeID:      toInt64(payload["subscribe_id"]),
	}
	if d.DownloadHash == "" && d.Title == "" {
		return nil
	}
	pairs := [][2]string{}
	if titleIsFallback {
		// title_is_fallback=true：title 只是资源名。干净标题优先取 title_year；
		// 资源名（torrent_title，缺省时回退 title）只展示一次，避免「任务」「种子」两行重复。
		cleanTitle := titleYear
		resourceTitle := rawTorrentTitle
		if strings.TrimSpace(resourceTitle) == "" {
			resourceTitle = rawTitle
		}
		if cleanTitle != "" && !strings.EqualFold(cleanTitle, resourceTitle) {
			addField(&pairs, "任务", cleanTitle)
		}
		addField(&pairs, "种子", resourceTitle)
	} else {
		// 常规：title_year > title > 种子名兜底。
		addField(&pairs, "任务", d.Title)
		addField(&pairs, "种子", d.TorrentTitle)
	}
	addField(&pairs, "季集", firstString(payload, "season_episode", "download_episodes"))
	addField(&pairs, "媒体类型", mediaTypeLabel(mediaType))
	addField(&pairs, "站点", d.SiteName)
	addField(&pairs, "下载器", d.Downloader)
	addField(&pairs, "大小", formatBytes(d.Size))
	addField(&pairs, "保存路径", d.SavePath)
	if d.SubscribeID > 0 {
		addField(&pairs, "订阅 ID", strconv.FormatInt(d.SubscribeID, 10))
	}
	if len(pairs) == 0 {
		return nil
	}
	// 宿主 main #561 的 genre_ids 为三态题材 ID（缺失=未知、显式 []=已判定无题材、非空=题材 ID）。
	// 本插件不按题材分类，也不直接展示数字题材 ID；卡片「类型」由 TMDB 元数据（tmdbid/media_type）
	// 补全，因此不消费 genre_ids，三态变化不影响过滤与卡片内容。
	return p.sendEventWith(ctx, cfg, eventNotice{
		Title: "已添加下载任务", Category: "资源下载", Pairs: pairs,
		TMDBID: tmdbID, MediaType: mediaType, Link: tmdbLink(mediaType, tmdbID),
	})
}

func (p *Plugin) handleScrapedEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	mediaSource := firstString(payload, "media_source")
	mediaID := firstString(payload, "media_id")
	tmdbID := tmdbIDFromMediaIdentity(int(toInt64(payload["tmdb_id"])), mediaSource, mediaID)
	d := pluginsdk.MediaScrapedEventData{
		TargetPath:  toStr(payload["target_path"]),
		Title:       toStr(payload["title"]),
		Year:        toStr(payload["year"]),
		MediaType:   normalizeMediaType(toStr(payload["media_type"])),
		TMDBID:      tmdbID,
		MediaSource: mediaSource,
		MediaID:     mediaID,
		Season:      payloadSeason(payload),
		Episode:     toIntPtr(payload["episode"]),
	}
	if d.Title == "" && d.TargetPath == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatEventSeasonEpisode(d.MediaType, payload))
	if mediaSource != "" && mediaID != "" {
		if src := strings.ToLower(strings.TrimSpace(mediaSource)); src != "tmdb" && src != "themoviedb" {
			addField(&pairs, "媒体标识", mediaSource+":"+mediaID)
		}
	}
	addField(&pairs, "目标路径", d.TargetPath)
	if len(pairs) == 0 {
		return nil
	}
	return p.sendEventWith(ctx, cfg, eventNotice{Title: "媒体刮削完成", Category: "媒体服务器", Pairs: pairs, TMDBID: d.TMDBID, MediaType: d.MediaType, Link: tmdbLink(d.MediaType, d.TMDBID)})
}

// parseNotice 从 notice.message 事件载荷解析通知字段（原生 DTO 键）。
// 宿主同时附带结构化 content（title/subtitle/summary/fields/blocks/links）时；
// 顶层 title/text 为空可回退到结构化内容，避免纯结构化通知被静默跳过。
func parseNotice(payload map[string]any) pluginsdk.NoticeMessageEventData {
	d := pluginsdk.NoticeMessageEventData{
		Channel:  toStr(payload["channel"]),
		MType:    toStr(payload["mtype"]),
		Title:    toStr(payload["title"]),
		Text:     toStr(payload["text"]),
		Image:    toStr(payload["image"]),
		Link:     toStr(payload["link"]),
		UserID:   toStr(payload["userid"]),
		Username: toStr(payload["username"]),
	}
	if content, ok := payload["content"].(map[string]any); ok && content != nil {
		if strings.TrimSpace(d.Title) == "" {
			d.Title = firstNonEmptyNoticeText(toStr(content["title"]), toStr(content["subtitle"]))
		}
		if strings.TrimSpace(d.Text) == "" {
			d.Text = noticeContentText(d.Title, content)
		}
		if strings.TrimSpace(d.Link) == "" {
			if links, ok := content["links"].([]any); ok {
				for _, item := range links {
					if m, ok := item.(map[string]any); ok {
						if link := strings.TrimSpace(toStr(m["url"])); link != "" {
							d.Link = link
							break
						}
					}
				}
			}
		}
	}
	return d
}

func firstNonEmptyNoticeText(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func noticeContentText(title string, content map[string]any) string {
	var parts []string
	if s := strings.TrimSpace(toStr(content["subtitle"])); s != "" && s != strings.TrimSpace(title) {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(toStr(content["summary"])); s != "" {
		parts = append(parts, s)
	}
	if fields, ok := content["fields"].([]any); ok {
		for _, item := range fields {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			label := strings.TrimSpace(toStr(m["label"]))
			value := strings.TrimSpace(toStr(m["value"]))
			switch {
			case label != "" && value != "":
				parts = append(parts, label+"："+value)
			case label != "":
				parts = append(parts, label)
			case value != "":
				parts = append(parts, value)
			}
		}
	}
	if blocks, ok := content["blocks"].([]any); ok {
		for _, item := range blocks {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			blockTitle := strings.TrimSpace(toStr(m["title"]))
			blockBody := strings.TrimSpace(toStr(m["text"]))
			if lines, ok := m["lines"].([]any); ok {
				var lineTexts []string
				for _, line := range lines {
					if s := strings.TrimSpace(toStr(line)); s != "" {
						lineTexts = append(lineTexts, s)
					}
				}
				if len(lineTexts) > 0 {
					if blockBody != "" {
						blockBody += "\n"
					}
					blockBody += strings.Join(lineTexts, "\n")
				}
			}
			switch {
			case blockTitle != "" && blockBody != "":
				parts = append(parts, blockTitle+"：\n"+blockBody)
			case blockTitle != "":
				parts = append(parts, blockTitle)
			case blockBody != "":
				parts = append(parts, blockBody)
			}
		}
	}
	if s := strings.TrimSpace(toStr(content["footer"])); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n")
}

// ---- 事件载荷类型转换（宿主事件载荷为 JSON 解码后的 map[string]any） ----

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0
		}
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return i
		}
	}
	return 0
}

func toIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		n := int(x)
		return &n
	case int:
		n := x
		return &n
	case int64:
		n := int(x)
		return &n
	case json.Number:
		if i, err := x.Int64(); err == nil {
			n := int(i)
			return &n
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		if i, err := strconv.Atoi(s); err == nil {
			return &i
		}
	}
	return nil
}

// toIntSlice 解析宿主事件中的 episodes 数组（[]any / []int / JSON 数字）。
func toIntSlice(v any) []int {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []int:
		return append([]int(nil), x...)
	case []int64:
		out := make([]int, 0, len(x))
		for _, n := range x {
			out = append(out, int(n))
		}
		return out
	case []float64:
		out := make([]int, 0, len(x))
		for _, n := range x {
			if math.IsNaN(n) || math.IsInf(n, 0) {
				continue
			}
			out = append(out, int(n))
		}
		return out
	case []any:
		out := make([]int, 0, len(x))
		for _, item := range x {
			if p := toIntPtr(item); p != nil {
				out = append(out, *p)
			}
		}
		return out
	}
	return nil
}

func toBoolDefault(v any, def bool) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes":
			return true
		case "false", "0", "no":
			return false
		}
	case float64:
		return x != 0
	}
	return def
}
