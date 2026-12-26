package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	manifestID   = "MeowMsg"
	pluginTitle  = "MeoW消息通知"
	pluginVer    = "1.0.0"
	cronJobDaily = "daily_stats"
)

// hostAPI 是本插件实际使用的 HostClient 能力子集；*pluginsdk.HostClient 天然实现该接口。
// 说明：Neo 宿主通知网关（/host/v1/notify/send）只支持 telegram|wechat|apppush|webhook，没有 MeoW 渠道，
// 因此 MeoW 推送经宿主 /host/v1/net/fetch 代发（SSRF 校验 + 可选宿主代理），SendMessage 仅用于失败回退。
type hostAPI interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	KVDelete(ctx context.Context, key string) error
	ConfigSave(ctx context.Context, cfg map[string]any) error
	NetFetch(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
	GetTMDBMetadata(ctx context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
	GetHostCapabilities(ctx context.Context) (*pluginsdk.HostCapabilitiesResponse, error)
}

// knownActions 列出插件声明的全部动作路径（供路由与自检使用）。
var knownActions = []string{
	"/config", "/overview", "/history", "/history/clear", "/history/clear/confirm", "/history/clear/cancel",
	"/stats", "/stats/daily", "/stats/run", "/send", "/send_notice", "/mcp/send_notice", "/workflow/send_notice", "/test",
}

type tmdbCacheEntry struct {
	meta    *pluginsdk.TMDBMetadataResponse
	expires time.Time
}

// Plugin 实现 pluginsdk.Plugin / UISchemaPlugin / EventPlugin / CronPlugin / RuntimeStatusPlugin。
type Plugin struct {
	mu       sync.RWMutex
	host     hostAPI
	cfg      Config
	manifest pluginsdk.Manifest

	// 宿主能力探测结果
	capsKnown   bool
	features    map[string]bool
	granted     map[string]bool
	coreVersion string

	store *Store
	now   func() time.Time

	// 异步事件处理（宿主 /_internal/event 投递硬超时 2s，必须立即返回）
	queue       chan pluginsdk.PluginEvent
	stopCh      chan struct{}
	workerDone  chan struct{}
	workerOnce  sync.Once
	stopOnce    sync.Once
	asyncEvents bool

	// 相同通知去重
	dedupMu sync.Mutex
	recent  map[string]time.Time

	// TMDB 元数据短期缓存
	metaMu    sync.Mutex
	metaCache map[string]tmdbCacheEntry
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func newPlugin() *Plugin {
	now := time.Now
	p := &Plugin{cfg: defaultConfig(), now: now, recent: map[string]time.Time{}, metaCache: map[string]tmdbCacheEntry{}}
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
		MinCoreVersion:   "1.0.0",
		Description:      "参考 MeoW 2.13.0 功能在 Neo SDK 上重新设计的 MeoW 通知插件",
		Author:           "DONG-Web-G",
		AuthorURL:        "https://github.com/DONG-Web-G",
		Label:            "消息,通知,MeoW",
		Order:            40,
		AuthLevel:        1,
		Binary:           "meowmsg",
		Permissions: []string{
			pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite, pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
			pluginsdk.PermNotifyRead, pluginsdk.PermNotifySend, pluginsdk.PermMetadataRead,
		},
		Events: []string{
			pluginsdk.EventNoticeMessage, pluginsdk.EventTransferComplete, pluginsdk.EventSubscribeMatched,
			pluginsdk.EventDownloadAdded, pluginsdk.EventMediaScraped,
		},
		Exports: []string{"send_notice"},
		CronJobs: []pluginsdk.CronJobSpec{
			{ID: cronJobDaily, Name: "每日推送统计", Expr: "0 55 23 * * *", Action: "统计"},
		},
		UI: pluginsdk.UISpec{Mode: pluginsdk.RenderModeJSONSchema},
	}
	cfg.Normalize()
	return cfg
}

// Manifest 优先从同目录 manifest.yaml 读取（运行态与测试单源真值），缺失时回退内置清单。
func (p *Plugin) Manifest() pluginsdk.Manifest {
	if p.manifest.ID != "" {
		return p.manifest
	}
	if dir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); dir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(dir, "manifest.yaml")); err == nil && m != nil {
			p.manifest = *m
			return p.manifest
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		p.manifest = *m
		return p.manifest
	}
	p.manifest = builtinManifest()
	return p.manifest
}

// Init 初始化插件：解析配置、恢复 KV 状态、探测宿主能力，并启动异步事件 worker。
func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg, err := configFromMap(req.Config)
	if err != nil {
		// 已保存的配置校验失败时回退默认配置并记录告警，保证插件仍可打开配置页修复。
		pluginsdk.LogWarn("MeoW 配置无效，已回退默认配置", map[string]any{"error": err.Error()})
		cfg = defaultConfig()
	}

	// 注意：typed nil *HostClient 转成接口后不为 nil，必须显式判断，避免解引用空指针。
	var api hostAPI
	if host != nil {
		api = host
	}
	p.mu.Lock()
	p.host = api
	p.cfg = cfg
	p.mu.Unlock()

	store := newStore(api, p.now)
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if lErr := store.Load(loadCtx); lErr != nil {
		pluginsdk.LogWarn("MeoW 读取历史数据失败，将以空状态启动", map[string]any{"error": lErr.Error()})
	}
	cancel()
	p.store = store

	p.detectCapabilities(ctx, req.HostFeatures)
	p.asyncEvents = true
	p.startWorker()

	pluginsdk.LogInfo("MeoW 插件初始化完成", map[string]any{
		"enabled": cfg.Enabled, "configured": cfg.Nickname != "", "render_mode": cfg.RenderMode,
		"net_fetch": p.hasFeature(pluginsdk.HostFeatureNetFetch), "caps_known": p.capsKnown,
	})
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled, CronJobs: p.crons()}, nil
}

func (p *Plugin) detectCapabilities(ctx context.Context, initFeatures []string) {
	features := map[string]bool{}
	for _, f := range initFeatures {
		features[strings.ToLower(strings.TrimSpace(f))] = true
	}
	known := len(features) > 0
	granted := map[string]bool{}
	haveGranted := false
	core := ""

	if p.host != nil {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		caps, err := p.host.GetHostCapabilities(cctx)
		cancel()
		if err == nil && caps != nil {
			known = true
			for _, f := range caps.Features {
				features[strings.ToLower(strings.TrimSpace(f))] = true
			}
			if len(caps.GrantedPermissions) > 0 {
				haveGranted = true
				for _, perm := range caps.GrantedPermissions {
					granted[strings.TrimSpace(perm)] = true
				}
			}
			core = caps.CoreVersion
		} else if err != nil && !errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
			pluginsdk.LogDebug("MeoW 宿主能力探测失败，按未知能力降级", map[string]any{"error": err.Error()})
		}
	}

	p.mu.Lock()
	p.capsKnown = known
	p.features = features
	if haveGranted {
		p.granted = granted
	} else {
		p.granted = nil
	}
	p.coreVersion = core
	p.mu.Unlock()
}

func (p *Plugin) Stop(context.Context) error {
	p.stopOnce.Do(func() {
		if p.stopCh != nil {
			close(p.stopCh)
		}
	})
	if p.workerDone != nil {
		select {
		case <-p.workerDone:
		case <-time.After(1500 * time.Millisecond):
			pluginsdk.LogWarn("MeoW 停止时事件 worker 未在 1.5 秒内结束，剩余事件将被丢弃", nil)
		}
	}
	return nil
}

// RuntimeStatus 让宿主在配置保存后立即感知启用态与定时任务。
func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	return p.config().Enabled, nil, p.crons()
}

func (p *Plugin) crons() []pluginsdk.CronJobSpec {
	m := p.Manifest()
	if len(m.CronJobs) > 0 {
		return append([]pluginsdk.CronJobSpec(nil), m.CronJobs...)
	}
	return builtinManifest().CronJobs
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

func (p *Plugin) hasFeature(feature string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.features[strings.ToLower(strings.TrimSpace(feature))]
}

// capabilityBlockReason 返回当前宿主能力不足以调用 net/fetch 的原因；为空表示可尝试推送。
func (p *Plugin) capabilityBlockReason() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.host == nil {
		return "宿主未初始化，无法调用宿主能力"
	}
	if !p.capsKnown {
		return ""
	}
	if !p.features[strings.ToLower(pluginsdk.HostFeatureNetFetch)] {
		return "当前宿主不支持 net.fetch.v1 能力，无法推送 MeoW"
	}
	if len(p.granted) > 0 && !p.granted[pluginsdk.PermMetadataRead] {
		return "宿主未授予 metadata:read 权限，无法调用 net/fetch"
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
	if p.store != nil {
		count, partial, stats := p.store.Today()
		ov.Today, ov.TodayPartial = count, partial
		ov.TodayDisplay = strconv.Itoa(count)
		if partial {
			ov.TodayDisplay = strconv.Itoa(count) + "+"
		}
		ov.Success, ov.Failed = stats.Success, stats.Failed
		ov.Total = stats.Success + stats.Failed
		ov.Rate = rateText(stats.Success, stats.Failed)
		ov.LastTime = stats.LastTime
		history, _, _, _ := p.store.Snapshot()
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
		msg, err := p.store.RequestClear(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		pluginsdk.LogInfo("MeoW 已登记清空请求", nil)
		return pluginsdk.OK(nil, msg)
	case "/history/clear/confirm":
		msg, err := p.store.ConfirmClear(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		pluginsdk.LogInfo("MeoW 推送记录已清空", map[string]any{"message": msg})
		return pluginsdk.OK(nil, msg)
	case "/history/clear/cancel":
		if err := p.store.CancelClear(ctx); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(nil, "已取消清空")
	case "/stats":
		return pluginsdk.OK(p.statsData())
	case "/stats/daily":
		return pluginsdk.OK(p.statsData())
	case "/stats/run":
		snap, err := p.runDailyStats(ctx, false)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"snapshot": snap}, "统计已更新")
	case "/send", "/send_notice", "/mcp/send_notice":
		return p.handleSend(ctx, req.Body)
	case "/workflow/send_notice":
		return p.handleWorkflowSend(ctx, req.Body)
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
	cfg, err := configFromMap(raw)
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	wantTest := cfg.TestOnSave
	cfg.TestOnSave = false

	if p.host == nil {
		return pluginsdk.Fail("保存配置失败：宿主未初始化")
	}
	if err := p.host.ConfigSave(ctx, cfg.ToMap()); err != nil {
		return pluginsdk.Fail("保存配置失败: " + err.Error())
	}
	p.setConfig(cfg)
	pluginsdk.LogInfo("MeoW 配置已保存", map[string]any{"enabled": cfg.Enabled, "nickname_set": cfg.Nickname != "", "render_mode": cfg.RenderMode, "test": wantTest})

	msg := "配置已保存"
	if wantTest {
		if ok, reason := p.checkReadyPush(cfg); !ok {
			msg += "；未发送测试通知：" + reason
		} else {
			card := buildCard(cfg, testInput(cfg, p.now()))
			out := p.deliverCard(ctx, cfg, card, true)
			if !out.OK {
				return pluginsdk.Fail("配置已保存，但测试通知未送达："+out.Message(), out)
			}
			msg += "；测试通知：" + out.Message()
		}
	}
	return pluginsdk.OK(cfg.ToMap(), msg)
}

// testInput 构造测试卡片：字段表格 + 折叠详情 + 纯文本回退，用于验证锁屏摘要、表格与降级。
func testInput(cfg Config, now time.Time) RenderInput {
	hostName := "Neo"
	pairs := [][2]string{
		{"状态", "已连接 MeoW 推送服务"},
		{"昵称", cfg.Nickname},
		{"服务器", cfg.Server},
		{"时间", now.Format(timeLayout)},
		{"排版", strategyLabel(cfg)},
		{"宽度", fmt.Sprintf("富文本 %d%% · 校准宽度 %d", cfg.RichWidth, cfg.CardWidth)},
		{"提示", "此卡片用于检查标题、字段表格与折叠详情"},
	}
	lines := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		lines = append(lines, kv[0]+"："+kv[1])
	}
	rich := "<p><b>MeoW 图文排版测试</b></p>" + renderFieldTable(pairs) +
		`<details><summary>查看示例文件名</summary><p>MoviePilot.S01E01.2160p.WEB-DL.H265.mkv</p></details>`
	return RenderInput{
		Title:       "MeoW 通知测试 · " + hostName,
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

// sendRequest 是 /send、MCP 工具与工作流动作共用的手动发送入参。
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
		RenderMode:        strings.ToLower(firstString(m, "render_mode", "send_render_mode")),
		LayoutMode:        strings.ToLower(firstString(m, "layout_mode", "send_layout_mode")),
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
	cat := cleanCategory(req.Category)
	if cat == "" {
		cat = cfg.DefaultCategory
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

// handleWorkflowSend 解包工作流动作信封 {action_id, params, context}，并可从上下文中拾取海报。
func (p *Plugin) handleWorkflowSend(ctx context.Context, body []byte) *pluginsdk.ActionResponse {
	var wrap struct {
		ActionID string          `json:"action_id"`
		Params   json.RawMessage `json:"params"`
		Context  map[string]any  `json:"context"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil || len(wrap.Params) == 0 {
		return pluginsdk.Fail("工作流参数格式错误")
	}
	var params map[string]any
	if err := json.Unmarshal(wrap.Params, &params); err != nil {
		return pluginsdk.Fail("工作流参数格式错误")
	}
	if firstString(params, "image", "poster", "send_image") == "" {
		if img := pickContextImage(wrap.Context); img != "" {
			params["image"] = img
		}
	}
	merged, err := json.Marshal(params)
	if err != nil {
		return pluginsdk.Fail("工作流参数格式错误")
	}
	return p.handleSend(ctx, merged)
}

func pickContextImage(wfCtx map[string]any) string {
	for _, key := range []string{"poster", "backdrop", "image", "still"} {
		if s, ok := wfCtx[key].(string); ok {
			if u, ok := safeURL(strings.TrimSpace(s), true); ok {
				return u
			}
		}
	}
	return ""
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

// ---- 历史 / 统计视图 ----

func (p *Plugin) historyRows() []map[string]any {
	history, _, _, _ := p.store.Snapshot()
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

func (p *Plugin) dailyRows() []map[string]any {
	_, _, _, daily := p.store.Snapshot()
	rows := make([]map[string]any, 0, len(daily))
	for _, d := range daily {
		rows = append(rows, map[string]any{
			"date": d.Date, "total": d.Total, "success": d.Success, "failed": d.Failed,
			"partial": d.Partial, "total_success": d.TotalSuccess, "total_failed": d.TotalFailed, "last_time": d.LastTime,
		})
	}
	return rows
}

func (p *Plugin) historyData() map[string]any {
	cfg := p.config()
	_, stats, _, _ := p.store.Snapshot()
	count, partial, _ := p.store.Today()
	data := map[string]any{
		"stats": map[string]any{
			"success": stats.Success, "failed": stats.Failed, "today": count, "today_partial": partial,
			"last_time": stats.LastTime, "rate": rateText(stats.Success, stats.Failed),
			"total": stats.Success + stats.Failed,
		},
		"history":     p.historyRows(),
		"daily":       p.dailyRows(),
		"ready":       func() bool { ok, _ := p.checkReadyPush(cfg); return ok }(),
		"render_mode": cfg.RenderMode, "layout_mode": cfg.LayoutMode,
		"strategy": strategyLabel(cfg),
	}
	if c, secs, active := p.store.PendingRemaining(); active {
		data["pending_clear"] = map[string]any{"count": c, "expires_in": secs}
	}
	return data
}

func (p *Plugin) statsData() map[string]any {
	_, stats, _, _ := p.store.Snapshot()
	count, partial, _ := p.store.Today()
	return map[string]any{
		"today": count, "today_partial": partial, "success": stats.Success, "failed": stats.Failed,
		"total": stats.Success + stats.Failed, "rate": rateText(stats.Success, stats.Failed),
		"last_time": stats.LastTime, "daily": p.dailyRows(),
	}
}

// ---- 事件处理 ----

func (p *Plugin) startWorker() {
	p.workerOnce.Do(func() {
		p.queue = make(chan pluginsdk.PluginEvent, 64)
		p.stopCh = make(chan struct{})
		p.workerDone = make(chan struct{})
		go func() {
			defer close(p.workerDone)
			for {
				select {
				case <-p.stopCh:
					if n := len(p.queue); n > 0 {
						pluginsdk.LogWarn("MeoW 停止时仍有未处理事件被丢弃", map[string]any{"dropped": n})
					}
					return
				case ev := <-p.queue:
					ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
					if err := p.processEvent(ctx, ev); err != nil {
						pluginsdk.LogWarn("MeoW 事件处理失败", map[string]any{"type": ev.Type, "error": err.Error()})
					}
					cancel()
				}
			}
		}()
	})
}

func (p *Plugin) enqueue(ev pluginsdk.PluginEvent) bool {
	if p.queue == nil {
		return false
	}
	select {
	case p.queue <- ev:
		return true
	default:
		return false
	}
}

// OnEvent 由宿主 /_internal/event 调用（宿主投递硬超时 2s），只做快速过滤与入队后立即返回。
func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	switch ev.Type {
	case pluginsdk.EventNoticeMessage, pluginsdk.EventTransferComplete, pluginsdk.EventSubscribeMatched,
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
	if !p.asyncEvents || p.queue == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return p.processEvent(ctx, ev)
	}
	if !p.enqueue(ev) {
		pluginsdk.LogWarn("MeoW 事件队列已满，丢弃事件", map[string]any{"type": ev.Type})
	}
	return nil
}

// categoryAllowed 判断分类是否在「接收的通知类型」白名单内（留空表示全部接收）。
func categoryAllowed(cfg Config, cat string) bool {
	if len(cfg.MsgTypes) == 0 {
		return true
	}
	for _, m := range cfg.MsgTypes {
		if m == cat {
			return true
		}
	}
	return false
}

// noticeCategory 返回通知的规范分类；未标明类型按「系统」筛选（对应 Neo 的「其它」兼容分类）。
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
	case pluginsdk.EventSubscribeMatched:
		return cfg.EventSubscribe && categoryAllowed(cfg, "订阅")
	case pluginsdk.EventDownloadAdded:
		return cfg.EventDownload && categoryAllowed(cfg, "资源下载")
	case pluginsdk.EventMediaScraped:
		return cfg.EventScraped && categoryAllowed(cfg, "媒体服务器")
	}
	return false
}

// dedupOK 在配置的去重窗口内丢弃标题、正文、图片与链接完全相同的重复通知。
func (p *Plugin) dedupOK(cfg Config, fingerprint string) bool {
	if cfg.DedupSeconds <= 0 {
		return true
	}
	now := p.now()
	p.dedupMu.Lock()
	defer p.dedupMu.Unlock()
	if p.recent == nil {
		p.recent = map[string]time.Time{}
	}
	if len(p.recent) > 256 {
		for k, t := range p.recent {
			if now.Sub(t) > time.Duration(cfg.DedupSeconds)*time.Second {
				delete(p.recent, k)
			}
		}
	}
	if t, ok := p.recent[fingerprint]; ok && now.Sub(t) < time.Duration(cfg.DedupSeconds)*time.Second {
		return false
	}
	p.recent[fingerprint] = now
	return true
}

// processEvent 是事件的实际处理逻辑（由 worker 或测试同步调用）。
func (p *Plugin) processEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	cfg := p.config()
	if !cfg.Enabled {
		return nil
	}
	if !p.shouldHandleEvent(cfg, ev) {
		return nil
	}
	switch ev.Type {
	case pluginsdk.EventNoticeMessage:
		d := parseNotice(ev.Payload)
		fp := "notice\x00" + d.Title + "\x00" + d.Text + "\x00" + d.Image + "\x00" + d.Link
		if !p.dedupOK(cfg, fp) {
			pluginsdk.LogDebug("MeoW 跳过窗口内重复通知", map[string]any{"title": d.Title})
			return nil
		}
		in := RenderInput{Title: d.Title, Text: d.Text, Image: d.Image, Link: d.Link, Category: noticeCategory(d.MType)}
		_, err := p.sendCard(ctx, cfg, in)
		return err
	case pluginsdk.EventTransferComplete:
		return p.handleTransferEvent(ctx, cfg, ev.Payload)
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
	card := buildCard(cfg, in)
	out := p.deliverCard(ctx, cfg, card, true)
	fields := map[string]any{"ok": out.OK, "uncertain": out.Uncertain, "tier": out.Tier, "mode": out.Mode, "category": card.Category, "title": card.Title, "detail": out.Detail}
	if out.OK {
		pluginsdk.LogInfo("MeoW 通知已受理", fields)
	} else {
		pluginsdk.LogWarn("MeoW 通知未送达", fields)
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

func normalizeMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影", "film":
		return "movie"
	case "tv", "电视剧", "剧集", "series":
		return "tv"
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
	_, err := p.sendCard(ctx, cfg, in)
	return err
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
	key := fmt.Sprintf("%s:%d", mediaType, tmdbID)
	now := p.now()
	p.metaMu.Lock()
	if ent, ok := p.metaCache[key]; ok && now.Before(ent.expires) {
		p.metaMu.Unlock()
		return ent.meta
	}
	p.metaMu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	meta, err := p.host.GetTMDBMetadata(cctx, mediaType, tmdbID, "zh-CN")
	cancel()
	if err != nil || meta == nil {
		if err != nil {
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
	d := pluginsdk.TransferCompleteEventData{
		TransferID:  toInt64(payload["transfer_id"]),
		SrcPath:     toStr(payload["src_path"]),
		DestPath:    toStr(payload["dest_path"]),
		DestStorage: toStr(payload["dest_storage"]),
		CloudPath:   toStr(payload["cloud_path"]),
		StrmPath:    toStr(payload["strm_path"]),
		Title:       toStr(payload["title"]),
		Year:        toStr(payload["year"]),
		MediaType:   normalizeMediaType(toStr(payload["media_type"])),
		TMDBID:      int(toInt64(payload["tmdb_id"])),
		Season:      toIntPtr(payload["season"]),
		Episode:     toIntPtr(payload["episode"]),
		Success:     toBoolDefault(payload["success"], true),
	}
	if d.Title == "" && d.DestPath == "" && d.SrcPath == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatEpisode(d.Season, d.Episode))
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
	return p.sendEventWith(ctx, cfg, eventNotice{Title: title, Category: "整理入库", Pairs: pairs, TMDBID: d.TMDBID, MediaType: d.MediaType, Link: tmdbLink(d.MediaType, d.TMDBID)})
}

func (p *Plugin) handleSubscribeEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	d := pluginsdk.SubscribeMatchedEventData{
		SubscribeID:  toInt64(payload["subscribe_id"]),
		Title:        toStr(payload["title"]),
		Year:         toStr(payload["year"]),
		MediaType:    normalizeMediaType(toStr(payload["media_type"])),
		TMDBID:       int(toInt64(payload["tmdb_id"])),
		Season:       toIntPtr(payload["season"]),
		TorrentTitle: toStr(payload["torrent_title"]),
		Site:         toStr(payload["site"]),
	}
	if d.Title == "" && d.TorrentTitle == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "订阅", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatEpisode(d.Season, nil))
	addField(&pairs, "站点", d.Site)
	addField(&pairs, "种子", d.TorrentTitle)
	if d.SubscribeID > 0 {
		addField(&pairs, "订阅 ID", strconv.FormatInt(d.SubscribeID, 10))
	}
	return p.sendEventWith(ctx, cfg, eventNotice{Title: "订阅命中", Category: "订阅", Pairs: pairs, TMDBID: d.TMDBID, MediaType: d.MediaType, Link: tmdbLink(d.MediaType, d.TMDBID)})
}

func (p *Plugin) handleDownloadEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	d := pluginsdk.DownloadAddedEventData{
		DownloadHash: toStr(payload["download_hash"]),
		Downloader:   toStr(payload["downloader"]),
		Title:        toStr(payload["title"]),
		SavePath:     toStr(payload["save_path"]),
		Size:         toInt64(payload["size"]),
		SubscribeID:  toInt64(payload["subscribe_id"]),
	}
	if d.DownloadHash == "" && d.Title == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "任务", d.Title)
	addField(&pairs, "下载器", d.Downloader)
	addField(&pairs, "大小", formatBytes(d.Size))
	addField(&pairs, "保存路径", d.SavePath)
	if d.SubscribeID > 0 {
		addField(&pairs, "订阅 ID", strconv.FormatInt(d.SubscribeID, 10))
	}
	if len(pairs) == 0 {
		return nil
	}
	return p.sendEventWith(ctx, cfg, eventNotice{Title: "已添加下载任务", Category: "资源下载", Pairs: pairs})
}

func (p *Plugin) handleScrapedEvent(ctx context.Context, cfg Config, payload map[string]any) error {
	d := pluginsdk.MediaScrapedEventData{
		TargetPath: toStr(payload["target_path"]),
		Title:      toStr(payload["title"]),
		Year:       toStr(payload["year"]),
		MediaType:  normalizeMediaType(toStr(payload["media_type"])),
		TMDBID:     int(toInt64(payload["tmdb_id"])),
		Season:     toIntPtr(payload["season"]),
		Episode:    toIntPtr(payload["episode"]),
	}
	if d.Title == "" && d.TargetPath == "" {
		return nil
	}
	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(d.Title, d.Year))
	addField(&pairs, "季集", formatEpisode(d.Season, d.Episode))
	addField(&pairs, "目标路径", d.TargetPath)
	if len(pairs) == 0 {
		return nil
	}
	return p.sendEventWith(ctx, cfg, eventNotice{Title: "媒体刮削完成", Category: "媒体服务器", Pairs: pairs, TMDBID: d.TMDBID, MediaType: d.MediaType, Link: tmdbLink(d.MediaType, d.TMDBID)})
}

// parseNotice 从 notice.message 事件载荷解析通知字段。
func parseNotice(payload map[string]any) pluginsdk.NoticeMessageEventData {
	return pluginsdk.NoticeMessageEventData{
		Channel:  toStr(payload["channel"]),
		MType:    toStr(payload["mtype"]),
		Title:    toStr(payload["title"]),
		Text:     toStr(payload["text"]),
		Image:    toStr(payload["image"]),
		Link:     toStr(payload["link"]),
		UserID:   toStr(payload["userid"]),
		Username: toStr(payload["username"]),
	}
}

// ---- 定时统计 ----

// OnCron 由宿主定时触发；jobID 为 manifest 中的 daily_stats（或动作名「统计」）。
func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	if jobID != cronJobDaily && jobID != "统计" {
		return nil
	}
	_, err := p.runDailyStats(ctx, true)
	return err
}

// runDailyStats 汇总当日统计并写入每日快照；allowReport 为 true 且开启每日报告时推送统计卡片。
func (p *Plugin) runDailyStats(ctx context.Context, allowReport bool) (DailyStat, error) {
	if p.store == nil {
		return DailyStat{}, errors.New("存储未初始化")
	}
	cfg := p.config()
	snap, err := p.store.SaveDaily(ctx, cfg.StatsKeepDays)
	if err != nil {
		pluginsdk.LogWarn("MeoW 每日统计保存失败", map[string]any{"error": err.Error()})
		return snap, err
	}
	pluginsdk.LogInfo("MeoW 每日统计已更新", map[string]any{
		"date": snap.Date, "total": snap.Total, "success": snap.Success, "failed": snap.Failed,
		"total_success": snap.TotalSuccess, "total_failed": snap.TotalFailed,
	})
	if !allowReport || !cfg.DailyReportEnabled {
		return snap, nil
	}
	if ok, reason := p.checkReadyPush(cfg); !ok {
		pluginsdk.LogInfo("MeoW 每日报告未发送", map[string]any{"reason": reason})
		return snap, nil
	}
	pairs := [][2]string{
		{"日期", snap.Date},
		{"当日推送", fmt.Sprintf("%d 条", snap.Total)},
		{"当日成功", fmt.Sprintf("%d 条", snap.Success)},
		{"当日失败", fmt.Sprintf("%d 条", snap.Failed)},
		{"累计成功", fmt.Sprintf("%d 条", snap.TotalSuccess)},
		{"累计失败", fmt.Sprintf("%d 条", snap.TotalFailed)},
		{"受理率", rateText(snap.TotalSuccess, snap.TotalFailed)},
		{"最近推送", snap.LastTime},
	}
	if snap.Partial {
		pairs = append(pairs, [2]string{"说明", fmt.Sprintf("当日记录超过 %d 条上限，以上为下限", historyLimit)})
	}
	lines := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		lines = append(lines, kv[0]+"："+kv[1])
	}
	in := RenderInput{
		Title: "MeoW 每日推送统计 · " + snap.Date, Text: strings.Join(lines, "\n"),
		RichMessage: renderFieldTable(pairs), RichFormat: "html", Category: "系统",
	}
	_, sErr := p.sendCard(ctx, cfg, in)
	return snap, sErr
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
