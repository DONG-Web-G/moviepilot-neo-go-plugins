package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostAPI 是本插件实际使用的宿主能力子集；*pluginsdk.HostClient 天然实现该接口。
type hostAPI interface {
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	KVDelete(ctx context.Context, key string) error
	ListSites(ctx context.Context) ([]pluginsdk.SiteSummary, error)
	ListSiteUserData(ctx context.Context) (*pluginsdk.SiteUserDataResponse, error)
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
}

// Plugin 实现 SiteDailyStatistic：配置/详情页、每日快照落盘、通知、
// 命令、动态 cron 与仪表盘数据。
type Plugin struct {
	mu     sync.RWMutex
	host   hostAPI
	cfg    Config
	timers map[*time.Timer]struct{}

	stopped     bool
	oncePending bool

	// refreshMu 串行化 refresh/save 的读改写；configMu 串行化配置保存与选择清理。
	refreshMu sync.Mutex
	configMu  sync.Mutex
	onceMu    sync.Mutex

	randomCron string

	now       func() time.Time
	onceDelay time.Duration

	evMu       sync.Mutex
	evTimer    *time.Timer
	evDebounce time.Duration

	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

func NewPlugin() *Plugin {
	return &Plugin{
		cfg:       defaultConfig(),
		timers:    map[*time.Timer]struct{}{},
		now:       time.Now,
		onceDelay:  3 * time.Second,
		evDebounce: 15 * time.Second,
	}
}

func (p *Plugin) hostClient() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	cfg := p.cfg
	cfg.StatisticSites = append([]int64(nil), p.cfg.StatisticSites...)
	return cfg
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
		pluginsdk.LogWarn(logTag+"配置项无效，已回退默认值", map[string]any{"warning": w})
	}

	p.mu.Lock()
	if api != nil {
		p.host = api
	}
	p.cfg = cfg
	p.stopped = false
	p.mu.Unlock()

	// 上游 init_plugin 在读取配置后立即按当前站点列表过滤 statistic_sites 并
	// __update_config() 回写；convergence Init 是宿主在插件回写配置后补发的同步
	// 调用，跳过清理以避免重复写配置/重复触发。
	if !convergence {
		// 上游 init_plugin 开头 stop_service()：重新初始化会取消上一轮遗留的
		// onlyonce 一次性任务；convergence 不清，保留本次刚安排的定时器。
		p.resetPendingOnce()
		p.stopEventRefreshTimer()
		cfg = p.cleanupStatisticSitesAtInit(ctx, cfg)
		// 上游每次 init 都会重建 get_service()：留空 cron 时重新生成 0–1 点随机时刻。
		// convergence 保留本次刚生成的随机时刻，避免宿主收敛时改期。
		p.mu.Lock()
		if strings.TrimSpace(cfg.Cron) == "" {
			p.randomCron = ""
		}
		p.mu.Unlock()
	}

	m := p.Manifest()
	if convergence {
		return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled, SidebarNav: m.SidebarNav, CronJobs: p.cronJobs()}, nil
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
				p.mu.Lock()
				p.cfg.OnlyOnce = true
				p.mu.Unlock()
				startOnce = false
				pluginsdk.LogWarn(logTag+"复位一次性开关失败，本次不执行立即刷新", map[string]any{"error": err.Error()})
			}
		}
		if startOnce {
			p.scheduleOnce()
		}
	}

	pluginsdk.LogInfo(logTag+"插件初始化完成", map[string]any{
		"enabled": cfg.Enabled, "cron": cfg.Cron, "only_once": onlyOnce,
		"statistic_type": cfg.StatisticType, "dashboard_type": cfg.DashboardType,
		"reason": req.Reason,
	})
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled, SidebarNav: m.SidebarNav, CronJobs: p.cronJobs()}, nil
}

func (p *Plugin) Stop(context.Context) error {
	p.mu.Lock()
	p.stopped = true
	for t := range p.timers {
		t.Stop()
		delete(p.timers, t)
	}
	p.mu.Unlock()
	p.onceMu.Lock()
	p.oncePending = false
	p.onceMu.Unlock()
	p.stopEventRefreshTimer()
	pluginsdk.LogInfo(logTag+"插件已停止", nil)
	return nil
}

func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	m := p.Manifest()
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	return enabled, m.SidebarNav, p.cronJobs()
}

// randomDailyCron 在 cron 留空时生成 0–1 点之间的随机一次触发。
// 上游 TimerUtils.random_scheduler(num_executions=1, begin_hour=0, end_hour=1,
// min_interval=1, max_interval=60) 从 00:00 起加 1..60 分钟，因此区间是
// 00:01–01:00（间隔 60 分钟时为 01:00，即 "0 1 * * *"），不是只到 00:59。
func randomDailyCron() string {
	return dailyCronFromMinutes(rand.Intn(60) + 1)
}

// dailyCronFromMinutes 把 00:00 起的分钟偏移（1..60）映射为 5 段 cron。
func dailyCronFromMinutes(minutes int) string {
	if minutes >= 60 {
		return "0 1 * * *"
	}
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("%d 0 * * *", minutes)
}

// cronJobs 按配置动态返回宿主定时任务；禁用时返回非 nil 空切片显式清空动态 cron。
func (p *Plugin) cronJobs() []pluginsdk.CronJobSpec {
	p.mu.RLock()
	enabled := p.cfg.Enabled
	cfgCron := strings.TrimSpace(p.cfg.Cron)
	randomCron := p.randomCron
	p.mu.RUnlock()
	if !enabled {
		return []pluginsdk.CronJobSpec{}
	}
	expr := cfgCron
	if expr == "" {
		if randomCron == "" {
			randomCron = randomDailyCron()
			p.mu.Lock()
			if p.randomCron == "" {
				p.randomCron = randomCron
			} else {
				randomCron = p.randomCron
			}
			p.mu.Unlock()
		}
		expr = randomCron
	}
	return []pluginsdk.CronJobSpec{
		{
			ID:          jobRefreshID,
			Name:        "站点每日数据统计服务",
			Expr:        expr,
			Action:      "/refresh",
			Description: "按配置周期读取宿主站点快照并保存当日统计数据",
		},
		{
			ID:          jobSaveID,
			Name:        "站点每日数据统计服务",
			Expr:        saveCron,
			Action:      "/save",
			Description: "每日 23:59 保存当日站点数据并推进增量基线",
		},
	}
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	p.mu.RLock()
	enabled := p.cfg.Enabled
	p.mu.RUnlock()
	if !enabled {
		return nil
	}
	switch jobID {
	case jobRefreshID, "/refresh":
		return p.refreshAllSiteData(ctx, false)
	case jobSaveID, "/save":
		return p.refreshAllSiteData(ctx, true)
	default:
		return nil
	}
}

// scheduleOnce 安排一次 onlyonce 刷新（上游为插件初始化后 3 秒）。
func (p *Plugin) scheduleOnce() {
	p.onceMu.Lock()
	if p.oncePending {
		p.onceMu.Unlock()
		return
	}
	p.oncePending = true
	delay := p.onceDelay
	p.onceMu.Unlock()

	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		p.mu.Lock()
		delete(p.timers, timer)
		stopped := p.stopped
		p.mu.Unlock()
		defer func() {
			p.onceMu.Lock()
			p.oncePending = false
			p.onceMu.Unlock()
		}()
		if stopped {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := p.refreshAllSiteData(ctx, false); err != nil {
			pluginsdk.LogWarn(logTag+"立即刷新失败", map[string]any{"error": err.Error()})
		}
	})
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		timer.Stop()
		p.onceMu.Lock()
		p.oncePending = false
		p.onceMu.Unlock()
		return
	}
	p.timers[timer] = struct{}{}
	p.mu.Unlock()
}

// resetPendingOnce 取消尚未触发的 onlyonce 定时器并清除挂起标记（Init/Stop 语义）。
func (p *Plugin) resetPendingOnce() {
	p.mu.Lock()
	for t := range p.timers {
		t.Stop()
		delete(p.timers, t)
	}
	p.mu.Unlock()
	p.onceMu.Lock()
	p.oncePending = false
	p.onceMu.Unlock()
}

func (p *Plugin) publicConfigMap() map[string]any {
	cfg := p.currentConfig()
	m := cfg.ToMap()
	m["onlyonce"] = false
	return m
}

var configKeys = map[string]bool{
	"enabled": true, "onlyonce": true, "notify": true, "sitemsg": true,
	"cron": true, "queue_cnt": true, "remove_failed": true,
	"statistic_type": true, "statistic_sites": true, "dashboard_type": true,
}

// saveConfig 合并保存配置：仅接受已知配置键；显式提交的字段严格校验。
func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.configMu.Lock()
	defer p.configMu.Unlock()

	old := p.currentConfig()
	merged := old.ToMap()
	for k, v := range body {
		if !configKeys[k] {
			continue
		}
		merged[k] = v
	}
	cfg, warnings := parseConfigMap(merged)
	if len(warnings) > 0 {
		return errors.New(strings.Join(warnings, "；"))
	}
	if err := validateConfig(cfg); err != nil {
		return err
	}
	onlyOnce := cfg.OnlyOnce
	cfg.OnlyOnce = false

	if host := p.hostClient(); host != nil {
		if err := saveConfigPreserving(ctx, host, cfg.ToMap()); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.cfg = cfg
	if cfg.Cron == "" {
		p.randomCron = ""
	}
	p.mu.Unlock()
	pluginsdk.LogInfo(logTag+"配置已保存", map[string]any{
		"enabled": cfg.Enabled, "notify": cfg.Notify, "sitemsg": cfg.SItemMsg,
		"cron": cfg.Cron, "statistic_type": cfg.StatisticType,
		"statistic_sites": cfg.StatisticSites, "dashboard_type": cfg.DashboardType,
		"only_once": onlyOnce,
	})
	if onlyOnce {
		p.scheduleOnce()
	}
	return nil
}

// OnEvent 处理宿主派发的 plugin.action 远程命令事件（manifest.commands 声明
// /site_daily_statistic），复刻上游 @eventmanager.register(PluginAction) 的 refresh：
// 校验 action 后先发“开始刷新站点数据 ...”，刷新完成再发“站点数据刷新完成！”。
// 宿主单次事件投递硬超时 2s，实际刷新与两条消息在后台协程执行，OnEvent 立即返回。
func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type == pluginsdk.EventSiteUserDataRefreshed {
		p.onSiteUserDataRefreshed(ev)
		return nil
	}
	if ev.Type != pluginsdk.EventPluginAction {
		return nil
	}
	payload := ev.Payload
	if payload == nil {
		return nil
	}
	// 兼容 Neo PluginActionEventData 的 action 与 command 字段；其他动作忽略
	// （上游仅在 event_data.get("action") == "site_daily_statistic" 时响应）。
	action := eventPayloadString(payload, "action")
	command := eventPayloadString(payload, "command", "text")
	if action != siteDailyStatisticAction && !strings.EqualFold(command, "/site_daily_statistic") {
		return nil
	}
	channel := eventPayloadString(payload, "channel")
	userID := eventPayloadString(payload, "userid", "user")
	chatID := eventPayloadString(payload, "chat_id")
	pluginsdk.LogInfo(logTag+"收到命令，开始刷新站点数据 ...", map[string]any{
		"channel": channel, "userid": userID, "chat_id": chatID,
	})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		p.sendCommandMessage(ctx, channel, userID, chatID, "开始刷新站点数据 ...")
		if err := p.refreshAllSiteData(ctx, false); err != nil {
			pluginsdk.LogWarn(logTag+"命令刷新失败", map[string]any{"error": err.Error()})
			return
		}
		p.sendCommandMessage(ctx, channel, userID, chatID, "站点数据刷新完成！")
	}()
	return nil
}

// sendCommandMessage 复刻上游 post_message(channel=..., title=..., userid=...)：
// 不指定 mtype（宿主将空 mtype 归入“插件”默认分类），仅标题、无正文。
// 只面向最新宿主（#616 PR #625 及之后）：channel="web" 直接调 SendMessage，
// 宿主同步写入 Web 消息中心 message 表（Action=1、Channel="web"，UserID 为空回退 ChatID）
// 并在响应体返回 Success=true、Delivered=1，不走外部通知队列也不触发 OnDispatch 回环。
// 任何发送失败（含 Success=false、写库失败、网络错误）只记日志、绝不回退外推到其他渠道。
//
// 命令回执（#617 PR #623）：命令上下文（DispatchPluginCommand 入队时记录，TTL 15 分钟、
// 非滑动）内、MType 为「插件」类且 ChatID 非空的回执由宿主授权投递回原群 ChatID；本插件
// 两条回执均在后台协程 5 分钟超时预算内发出（远小于 15 分钟 TTL），始终传 UserID 与 ChatID。
func (p *Plugin) sendCommandMessage(ctx context.Context, channel, userID, chatID, title string) {
	host := p.hostClient()
	if host == nil {
		return
	}
	targetChannel := strings.TrimSpace(channel)
	resp, err := host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		Channel: targetChannel,
		Title:   title,
		UserID:  userID,
		ChatID:  chatID,
	})
	if err != nil {
		pluginsdk.LogWarn(logTag+"发送命令通知失败", map[string]any{"title": title, "channel": targetChannel, "error": err.Error()})
		return
	}
	if resp == nil || !resp.Success {
		msg := "宿主返回空响应"
		if resp != nil && strings.TrimSpace(resp.Message) != "" {
			msg = resp.Message
		}
		pluginsdk.LogWarn(logTag+"命令通知未送达", map[string]any{"title": title, "channel": targetChannel, "message": msg})
	}
}

// eventPayloadString 依次取事件载荷中第一个非空字符串字段，避免把 nil 转成 "<nil>"。
func eventPayloadString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		v, ok := payload[key]
		if !ok || v == nil {
			continue
		}
		s := strings.TrimSpace(fmt.Sprint(v))
		if s != "" && s != "<nil>" {
			return s
		}
	}
	return ""
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	pluginsdk.LogInfo(logTag+"动作请求", map[string]any{"action": req.Action, "method": req.Method})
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
		state, err := p.buildState(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(state)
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
	case "/refresh":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/refresh 仅支持 POST 请求")
		}
		if err := p.refreshAllSiteData(ctx, false); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": "站点数据刷新完成"}, "站点数据刷新完成")
	case "/save":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/save 仅支持 POST 请求")
		}
		if err := p.refreshAllSiteData(ctx, true); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": "站点数据已保存"}, "站点数据已保存")
	case "/refresh_by_domain_daily":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/refresh_by_domain_daily 仅支持 GET 请求")
		}
		domain := strings.TrimSpace(req.Query["domain"])
		res, failMsg := p.refreshByDomain(ctx, domain)
		if res == nil {
			return pluginsdk.Fail(failMsg)
		}
		return pluginsdk.OK(res, "站点 "+domain+" 刷新成功")
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		writeProxyOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		state, err := p.buildState(r.Context())
		if err != nil {
			writeProxyErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeProxyOK(w, state, "ok")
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
	case clean == "/refresh" && r.Method == http.MethodPost:
		if err := p.refreshAllSiteData(r.Context(), false); err != nil {
			writeProxyErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeProxyOK(w, map[string]any{"message": "站点数据刷新完成"}, "站点数据刷新完成")
	case clean == "/save" && r.Method == http.MethodPost:
		if err := p.refreshAllSiteData(r.Context(), true); err != nil {
			writeProxyErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeProxyOK(w, map[string]any{"message": "站点数据已保存"}, "站点数据已保存")
	case clean == "/refresh_by_domain_daily" && r.Method == http.MethodGet:
		domain := strings.TrimSpace(r.URL.Query().Get("domain"))
		res, failMsg := p.refreshByDomain(r.Context(), domain)
		if res == nil {
			// 上游 schemas.Response 对业务失败也以 success=false 返回；代理保持同一结构。
			writeProxyJSON(w, http.StatusOK, map[string]any{"success": false, "message": failMsg})
			return
		}
		writeProxyOK(w, res, "站点 "+domain+" 刷新成功")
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
