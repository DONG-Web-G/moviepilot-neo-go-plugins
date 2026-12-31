package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/subscribeassistantenhanced/internal/webui"
)

type subWatchSnapshot struct {
	ID          int64
	State       string
	BestVersion bool
	Sub         *SubscribeRecord
}

type Plugin struct {
	mu          sync.RWMutex
	runMu       sync.Mutex
	disappearMu sync.Mutex
	cmdDedupeMu sync.Mutex
	// recentPluginActions 记录已处理 plugin.action 的 (channel|规范化命令文本) 与时间，
	// 用于抑制宿主 Web 等入口同时投递 plugin.action + message.action 导致的重复执行。
	recentPluginActions map[string]int64
	watchMu             sync.Mutex
	watchCancel         context.CancelFunc
	watchDone           chan struct{}
	watchWake           chan struct{}

	host     *pluginsdk.HostClient
	api      HostAPI
	store    *TaskStore
	recGuard *RecognitionGuard
	timers   *TimerCoordinator

	cfg         Config
	lastRun     string
	lastSummary string
	knownSubs   map[int64]subWatchSnapshot
	subsSeeded  bool

	nowFunc     func() time.Time
	testNoDelay bool
	// onlyOnceDelay 是 Init 路径一次性全量巡检的延迟（上游 date 触发器为 +3 秒），
	// 独立字段便于测试缩短等待；非正值回退 3 秒。
	onlyOnceDelay time.Duration
	// onlyOnceMu 保护 Init 路径一次性全量巡检的取消句柄。该句柄只在插件 Stop 与
	// plugin.data.reset 时取消；宿主配置追赶触发的重复 Init 绝不取消它（避免 #563 回归）。
	onlyOnceMu   sync.Mutex
	onlyOnceRuns map[*onlyOnceRun]struct{}
	// Phase 3 同步钩子已实际触发标记（保留全局观测位供测试/诊断）；轮询兜底让位按订阅近期时间戳（refreshHookSubs/selectionHookSubs）判断。
	refreshHookSeen   atomic.Bool
	selectionHookSeen atomic.Bool
	refreshHookSubs   sync.Map // map[int64]int64（unix 秒）：最近触发 episodes_refresh 钩子的订阅
	selectionHookSubs sync.Map // map[int64]int64（unix 秒）：最近触发 resource.selection 钩子的订阅

	// 配置保存串行化与配置 CAS 函数接缝（nil 时使用 host 对应方法）。
	configSaveMu        sync.Mutex
	configGetWithRevFn  func(context.Context) (map[string]any, string, error)
	configSaveIfMatchFn func(context.Context, map[string]any, string) (string, error)
}

// onlyOnceRun 是一次性全量巡检的取消令牌；用指针身份区分不同 Init 登记的巡检。
type onlyOnceRun struct {
	cancel context.CancelFunc
}

var (
	_ pluginsdk.Plugin                         = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin                 = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin                = (*Plugin)(nil)
	_ pluginsdk.EventPlugin                    = (*Plugin)(nil)
	_ pluginsdk.CronPlugin                     = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin            = (*Plugin)(nil)
	_ pluginsdk.PluginDataResetPlugin          = (*Plugin)(nil)
	_ pluginsdk.SubscribeCompletionCheckPlugin = (*Plugin)(nil)
	_ pluginsdk.SubscribeEpisodesRefreshPlugin = (*Plugin)(nil)
	_ pluginsdk.ResourceSelectionPlugin        = (*Plugin)(nil)
	_ pluginsdk.ResourceSubmitPlugin           = (*Plugin)(nil)
	_ pluginsdk.ResourceDownloadPlugin         = (*Plugin)(nil)
	_ pluginsdk.TransferInterceptPlugin        = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	p := &Plugin{
		cfg:                 DefaultConfig(),
		store:               NewTaskStore(nil),
		timers:              NewTimerCoordinator(),
		watchWake:           make(chan struct{}, 1),
		knownSubs:           map[int64]subWatchSnapshot{},
		recentPluginActions: map[string]int64{},
		nowFunc:             time.Now,
		onlyOnceDelay:       3 * time.Second,
	}
	mp := NewMPClient(nil, p.currentConfig)
	p.api = mp
	p.recGuard = NewRecognitionGuard(mp, p.cfg.RecognitionGuardCacheMaxsize)
	return p
}

func (p *Plugin) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *Plugin) currentConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *Plugin) currentRecGuard() *RecognitionGuard {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.recGuard
}

func (p *Plugin) recordAudit(ctx context.Context, domain, title, action, reason string) {
	if p.store == nil {
		return
	}
	auditFields := map[string]any{"domain": domain, "title": title, "action": action, "reason": reason}
	if strings.Contains(action, "失败") || strings.Contains(title, "失败") {
		pluginsdk.LogWarn("SubscribeAssistantEnhanced 审计记录", auditFields)
	} else {
		pluginsdk.LogInfo("SubscribeAssistantEnhanced 审计记录", auditFields)
	}
	p.store.AppendAuditHistory(ctx, AuditHistoryItem{
		Time:   p.now().Format("2006-01-02 15:04:05"),
		Domain: domain,
		Title:  title,
		Action: action,
		Reason: reason,
	})
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(exeDir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		Binary:           "subscribeassistantenhanced",
	}
}

// initConfigGetTimeout 是 Init 在请求未携带配置时回退宿主 ConfigGet 的有界预算，
// 避免单次宿主 RPC 耗尽 30s Init 预算；失败时按请求/默认配置继续（不落盘覆盖）。
const initConfigGetTimeout = 10 * time.Second

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	convergence := req.Reason == pluginsdk.InitReasonConfigConvergence
	// #563：收敛 Init 不重建/打扰在途定时器与一次性延迟动作；非收敛 Init 保持原行为。
	if !convergence {
		p.timers.StopAll()
	}

	rawCfg := req.Config
	if len(rawCfg) == 0 && host != nil {
		// 空配置回退宿主 ConfigGet：放在 p.mu 之外并施加有界超时，避免慢 RPC 在持有短锁
		// 期间阻塞运行态读取，也避免耗尽宿主 30s Init 预算。
		cctx, cancel := context.WithTimeout(ctx, initConfigGetTimeout)
		loaded, err := host.ConfigGet(cctx)
		cancel()
		if err == nil && len(loaded) > 0 {
			rawCfg = loaded
		} else if err != nil {
			pluginsdk.LogWarn("SubscribeAssistantEnhanced Init 读取宿主配置失败，按请求/默认配置继续", map[string]any{"error": err.Error()})
		}
	}
	nextCfg, needSave := ParseConfig(DefaultConfig(), rawCfg)

	p.mu.Lock()
	p.host = host
	p.store.SetBackend(host)
	if mp, ok := p.api.(*MPClient); ok {
		mp.SetHost(host)
	}
	p.cfg = nextCfg
	p.recGuard = NewRecognitionGuard(p.api, nextCfg.RecognitionGuardCacheMaxsize)
	p.mu.Unlock()

	if convergence {
		// #563：config_convergence 是宿主在 Init 飞行期间检测到插件回写配置后补发的收敛轮。
		// 只应用最新配置并重建运行态（秒级监听/返回准确 Enabled 与动态 cron）；跳过一次性开关
		// 消费、ConfigSave、任务取消/重排与迁移/租约清理等副作用，保证幂等且不误取消同轮任务。
		p.startWatcherLoop()
		pluginsdk.LogInfo("SubscribeAssistantEnhanced 配置收敛完成", map[string]any{
			"enabled": nextCfg.Enabled, "only_once_pending": nextCfg.OnlyOnce, "reason": req.Reason,
		})
		return &pluginsdk.InitResponse{
			OK:         true,
			Enabled:    nextCfg.Enabled,
			SidebarNav: p.Manifest().SidebarNav,
			CronJobs:   nextCfg.BuildCronJobs(),
		}, nil
	}

	if migrated := migrateSnapshotIdentitiesInStore(ctx, p.store); migrated > 0 {
		p.recordAudit(ctx, "自动纠错", "完成快照迁移", fmt.Sprintf("已迁移 %d 条 V2 完成快照的媒体身份", migrated), "")
	}
	if migrated := migrateCleanupSnapshotIdentitiesInStore(ctx, p.store); migrated > 0 {
		p.recordAudit(ctx, "订阅清理", "清理快照迁移", fmt.Sprintf("已迁移 %d 条 V2 清理快照的媒体身份", migrated), "")
	}

	if !nextCfg.SiteTotalProbeEnabled {
		clearAllSiteLeases(ctx, p.store)
	}

	// Process one-shot switches (aligned with upstream init_plugin)
	resetTask := nextCfg.ResetTask
	backfillNow := nextCfg.BackfillBestVersionNow
	runOnce := nextCfg.OnlyOnce
	oneShotChanged := resetTask || backfillNow || runOnce
	nextCfg.ResetTask = false
	nextCfg.BackfillBestVersionNow = false
	nextCfg.OnlyOnce = false
	if needSave || oneShotChanged {
		p.mu.Lock()
		p.cfg = nextCfg
		p.mu.Unlock()
		if host != nil {
			// 一次性开关复位与配置规范化回写同样走宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch），
			// 以宿主最新落盘配置为基线合并并保留未知键，绝不使用无 If-Match 的整表覆盖写。
			if _, perr := p.persistConfigMap(ctx, host, nil, nextCfg); perr != nil {
				pluginsdk.LogWarn("SubscribeAssistantEnhanced Init 持久化配置失败", map[string]any{
					"error": RedactAuditText(perr.Error()),
				})
			}
		}
	}
	// #569：一次性长动作（重置任务/存量回填）可能涉及大量宿主 RPC，严禁在 Init 内同步执行
	// （否则会耗尽宿主 30s Init 预算）；统一交由后台串行执行，Init 立即返回。
	oneShotDone := p.scheduleInitOneShots(ctx, nextCfg, resetTask, backfillNow)

	if runOnce && nextCfg.Enabled {
		delay := p.onlyOnceDelay
		if delay <= 0 {
			delay = 3 * time.Second
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute+delay)
		run := p.armOnlyOnceRun(cancel)
		go func() {
			defer func() {
				p.disarmOnlyOnceRun(run)
				cancel()
			}()
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
				if bgCtx.Err() != nil {
					return
				}
			case <-bgCtx.Done():
				return
			}
			// 若同轮还安排了重置/回填，等其完成后再执行全量巡检，保持与旧版一致的先后顺序。
			if oneShotDone != nil {
				select {
				case <-oneShotDone:
				case <-bgCtx.Done():
					return
				}
			}
			_, _ = p.runAllChecks(bgCtx)
		}()
	}
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 插件初始化完成", map[string]any{
		"enabled": nextCfg.Enabled, "only_once": runOnce,
		"reason":           req.Reason,
		"site_total_probe": nextCfg.SiteTotalProbeEnabled,
		"download_monitor": nextCfg.DownloadMonitorEnabled,
		"pending_download": nextCfg.PendingDownloadEnabled,
	})
	if !nextCfg.Enabled {
		pluginsdk.LogInfo("SubscribeAssistantEnhanced 当前为禁用状态，定时任务不会执行", nil)
	}

	p.startWatcherLoop()
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    nextCfg.Enabled,
		SidebarNav: p.Manifest().SidebarNav,
		CronJobs:   nextCfg.BuildCronJobs(),
	}, nil
}

func (p *Plugin) Stop(_ context.Context) error {
	p.cancelOnlyOnceRun()
	p.timers.StopAll()
	p.stopWatcherLoop()
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 插件已停止", nil)
	return nil
}

// armOnlyOnceRun 登记本次 Init 启动的一次性全量巡检取消句柄。
func (p *Plugin) armOnlyOnceRun(cancel context.CancelFunc) *onlyOnceRun {
	run := &onlyOnceRun{cancel: cancel}
	p.onlyOnceMu.Lock()
	if p.onlyOnceRuns == nil {
		p.onlyOnceRuns = map[*onlyOnceRun]struct{}{}
	}
	p.onlyOnceRuns[run] = struct{}{}
	p.onlyOnceMu.Unlock()
	return run
}

// disarmOnlyOnceRun 清理已完成巡检的句柄，不影响后续 Init 登记的其它巡检。
func (p *Plugin) disarmOnlyOnceRun(run *onlyOnceRun) {
	p.onlyOnceMu.Lock()
	delete(p.onlyOnceRuns, run)
	p.onlyOnceMu.Unlock()
}

// cancelOnlyOnceRun 取消所有尚未开始或正在执行的一次性全量巡检。
// 只在插件 Stop 与 plugin.data.reset 时调用；重复 Init（配置追加重入）不调用。
func (p *Plugin) cancelOnlyOnceRun() {
	p.onlyOnceMu.Lock()
	runs := p.onlyOnceRuns
	p.onlyOnceRuns = nil
	p.onlyOnceMu.Unlock()
	for run := range runs {
		run.cancel()
	}
}

// OnPluginDataReset 实现 Neo v1.0.15 plugin.data.reset 同步前置 Hook：
// 宿主清空配置与 KV 数据并重启插件前，先恢复本插件托管的剧集待定保护与自动暂停状态，
// 避免宿主级“重置插件数据”在订阅侧遗留 locked total_episode / [待定] 备注 / 暂停状态。
func (p *Plugin) OnPluginDataReset(ctx context.Context, req pluginsdk.PluginDataResetRequest) (pluginsdk.PluginDataResetResponse, error) {
	cfg := p.currentConfig()
	// 宿主会在本钩子返回后终止插件子进程；先取消仍在等待/执行的一次性全量巡检，
	// 避免重置窗口内巡检再次改写订阅状态，与下方恢复逻辑相互干扰。
	p.cancelOnlyOnceRun()
	p.timers.StopAll()
	// 宿主默认 plugin.data.reset 同步钩子超时为 5s（fail-open 后仍会清空数据并重启进程）：
	// 内部收紧至 4.2s 并让恢复循环响应 ctx 取消，避免超预算后被宿主强杀在恢复中途。
	resetCtx, cancel := context.WithTimeout(ctx, configResetBudget)
	defer cancel()
	pendingRestored, pauseRestored := p.restoreOwnedStatesBeforeReset(resetCtx, cfg)
	msg := fmt.Sprintf("已恢复待定保护 %d 个、自动暂停 %d 个", pendingRestored, pauseRestored)
	if pendingRestored+pauseRestored > 0 {
		p.recordAudit(ctx, "维护", "宿主清空插件数据前恢复", "已完成", msg)
	}
	return pluginsdk.PluginDataResetResponse{
		OK:            true,
		Message:       msg,
		RestoredCount: pendingRestored + pauseRestored,
	}, nil
}

// OnSubscribeCompletionCheck 实现 Neo v1.0.15 同步链式完成否决钩子：
// 宿主在即将标记订阅完成并归档前同步调用（默认 3s 超时，fail-open）。钩子内只使用请求快照与本地 KV 缓存
// （不发起 TMDB/站点联网），在插件自有巡检之外为“连载中/待定保护/下载在途/总集数波动”提供同步兜底否决，
// 避免宿主在两次巡检间隙提前归档导致完结守卫失效。
func (p *Plugin) OnSubscribeCompletionCheck(ctx context.Context, req pluginsdk.SubscribeCompletionCheckRequest) (pluginsdk.SubscribeCompletionCheckResponse, error) {
	// #603 宿主洗版超时/顶档自动归档已完成「全季集齐 + 剧集确认完结 + 无在途下载/租约 + 有效时限」核验：
	// 插件的连载中/波动守卫不得无限否决宿主超期归档，否则洗版超时机制与宿主归档互相打架。
	switch strings.TrimSpace(req.Trigger) {
	case archiveReasonBestVersionTimeout, "best_version_top_tier":
		return pluginsdk.SubscribeCompletionCheckResponse{}, nil
	}
	cfg := p.currentConfig()
	if !cfg.Enabled || cfg.CompletionGuardMode == "off" {
		return pluginsdk.SubscribeCompletionCheckResponse{}, nil
	}
	// 宿主默认同步完成否决钩子超时 3s（fail-open）；内部收紧至 2.4s，超时自然放行（fail-open）。
	hctx, cancel := context.WithTimeout(ctx, syncHookBudget)
	defer cancel()
	ctx = hctx
	dto := req.Subscribe
	sub := &SubscribeRecord{
		ID: dto.SubscribeID, Name: dto.Name, Year: dto.Year, Type: dto.Type,
		TMDBID: dto.TMDBID, IMDBID: dto.IMDBID, DoubanID: dto.DoubanID, BangumiID: dto.BangumiID,
		MediaSource: dto.MediaSource, MediaID: dto.MediaID, Season: dto.Season,
		BestVersion: dto.BestVersion, BestVersionFull: dto.BestVersionFull,
	}
	if eg := strings.TrimSpace(dto.EpisodeGroup); eg != "" {
		sub.EpisodeGroup = &eg
	}
	if strings.TrimSpace(sub.Type) == "" && req.MediaInfo != nil {
		sub.Type = req.MediaInfo.MediaType
	}
	if req.TotalEpisode > 0 {
		sub.TotalEpisode = req.TotalEpisode
	} else if dto.TotalEpisode != nil {
		sub.TotalEpisode = *dto.TotalEpisode
	}
	if req.StartEpisode > 0 {
		sub.StartEpisode = req.StartEpisode
	} else if dto.StartEpisode != nil {
		sub.StartEpisode = *dto.StartEpisode
	}
	// 完结守卫仅针对电视剧集且非整部洗版订阅（与 evaluateCompletionGuard 策略一致）。
	if sub.ID <= 0 || resolveSubscribeMediaType(sub) != MediaTypeTV || isFullBestVersionSub(sub) {
		return pluginsdk.SubscribeCompletionCheckResponse{}, nil
	}
	if p.hasActivePendingSources(ctx, sub.ID) {
		return pluginsdk.SubscribeCompletionCheckResponse{
			Cancel: true, Source: PendingSourceGuard,
			Reason: "订阅仍处于插件待定保护中，完成前观察未结束，暂缓归档",
		}, nil
	}
	if cfg.PendingDownloadEnabled && p.hasActiveDownloads(ctx, sub.ID) {
		return pluginsdk.SubscribeCompletionCheckResponse{
			Cancel: true, Source: "download_pending",
			Reason: "存在进行中的下载任务，等待下载完成并转移入库后再归档",
		}, nil
	}
	if cfg.VolatilityEnabled {
		if stable, dir, detail := checkVolatilityStable(ctx, p.store, sub, cfg.VolatilityWindowSeconds(), float64(p.now().Unix())); !stable {
			unstableReason := fmt.Sprintf("目标总集数最近 %d 天发生变化", cfg.VolatilityWindowDays)
			if detail != "" {
				unstableReason += "（" + detail + "）"
			}
			if dir == "down" || cfg.CompletionGuardMode == "strict" {
				return pluginsdk.SubscribeCompletionCheckResponse{
					Cancel: true, Source: PendingSourceGuard, Reason: unstableReason + "，暂缓归档",
				}, nil
			}
		}
	}
	if cfg.CompletionGuardMode == "strict" && req.MediaInfo != nil {
		switch strings.ToLower(strings.TrimSpace(req.MediaInfo.SeriesStatus)) {
		case "returning series", "in production", "planned":
			return pluginsdk.SubscribeCompletionCheckResponse{
				Cancel: true, Source: PendingSourceGuard,
				Reason: "TMDB 剧集状态为 " + req.MediaInfo.SeriesStatus + "，严格守卫模式下暂缓归档继续观察后续增集",
			}, nil
		}
	}
	return pluginsdk.SubscribeCompletionCheckResponse{}, nil
}

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	cfg := p.currentConfig()
	m := p.Manifest()
	if !cfg.Enabled {
		// Neo v1.0.15 三态语义：非 nil 空切片显式清空动态 cron；侧栏仍返回完整列表（宿主按 enabled 过滤显示）。
		return false, m.SidebarNav, []pluginsdk.CronJobSpec{}
	}
	return true, m.SidebarNav, cfg.BuildCronJobs()
}

// ==================== Seconds-Level Watcher (MP-Go Event Parity) ====================

func (p *Plugin) startWatcherLoop() {
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	if p.watchCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.watchCancel = cancel
	p.watchDone = done
	go p.watcherLoop(ctx, done)
}

func (p *Plugin) stopWatcherLoop() {
	p.watchMu.Lock()
	cancel := p.watchCancel
	done := p.watchDone
	p.watchCancel = nil
	p.watchDone = nil
	p.watchMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (p *Plugin) triggerWatchWake() {
	select {
	case p.watchWake <- struct{}{}:
	default:
	}
}

func (p *Plugin) watcherLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	// First tick shortly after start so startup never blocks
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-p.watchWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(500 * time.Millisecond)
		case <-timer.C:
			cfg := p.currentConfig()
			interval := cfg.NewSubWatchInterval
			if cfg.Enabled && interval > 0 {
				tickCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				p.runWatchTick(tickCtx, cfg)
				cancel()
			}
			nextDur := time.Duration(max(minWatchSec, interval)) * time.Second
			if !cfg.Enabled || interval == 0 {
				nextDur = 30 * time.Second
			}
			timer.Reset(nextDur)
		}
	}
}

// runWatchTick detects subscribe add/modify/complete/delete & new downloader tasks in seconds.
func (p *Plugin) runWatchTick(ctx context.Context, cfg Config) {
	// Watcher mutations share the same KV/host state machine as cron checks.
	// Serialize the whole tick to prevent duplicate searches, pending locks and
	// host mutations when a timer fires during a manual/cron check.
	p.runMu.Lock()
	defer p.runMu.Unlock()
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return
	}
	curMap := make(map[int64]*SubscribeRecord, len(subs))
	for _, s := range subs {
		if s != nil && s.ID > 0 {
			curMap[s.ID] = s
		}
	}

	p.mu.Lock()
	seeded := p.subsSeeded
	prev := make(map[int64]subWatchSnapshot, len(p.knownSubs))
	for k, v := range p.knownSubs {
		prev[k] = v
	}
	p.mu.Unlock()

	// 宿主列表不包含 S/P 状态；上一轮已知但本轮缺失的订阅先逐条回查，
	// 仍存在（外部暂停/待定）则并入本轮快照，瞬时读取失败则保留上一轮快照避免误判消失。
	for id, old := range prev {
		if _, ok := curMap[id]; ok {
			continue
		}
		if detail, derr := p.api.GetSubscribe(ctx, id); derr == nil && detail != nil && detail.ID > 0 {
			curMap[id] = detail
		} else if derr != nil && old.Sub != nil {
			cp := *old.Sub
			curMap[id] = &cp
		}
	}

	p.mu.Lock()
	nextKnown := make(map[int64]subWatchSnapshot, len(curMap))
	for id, s := range curMap {
		cp := *s
		nextKnown[id] = subWatchSnapshot{
			ID:          id,
			State:       strings.ToUpper(strings.TrimSpace(s.State)),
			BestVersion: s.BestVersion,
			Sub:         &cp,
		}
	}
	p.knownSubs = nextKnown
	p.subsSeeded = true
	p.mu.Unlock()

	if !seeded {
		// 冷启动/重启后先消费上次运行遗留的宿主订阅生命周期事件标记，避免错过完结/删除。
		p.handleDisappearedSubscribes(ctx, cfg, nil, curMap)
		// On cold start, check any newly-added unassessed N/R TV subscriptions immediately
		for _, s := range curMap {
			if !isTVSub(s) || s.BestVersion {
				continue
			}
			st := strings.ToUpper(strings.TrimSpace(s.State))
			if st != "N" && st != "R" {
				continue
			}
			if _, ok := p.store.GetSubscribeTask(ctx, s.ID); !ok {
				if detail, derr := p.api.GetSubscribe(ctx, s.ID); derr == nil && detail != nil {
					mi, _ := p.api.FetchMediaInfo(ctx, detail)
					p.handleSubscribeAdded(ctx, cfg, detail, mi, nil)
				}
			}
		}
		return
	}

	// 1. Detect newly added & modified subscriptions
	for id, s := range curMap {
		old, existed := prev[id]
		if !existed {
			detail, derr := p.api.GetSubscribe(ctx, id)
			if derr != nil || detail == nil {
				detail = s
			}
			if detail.BestVersion && cfg.BestVersionBackfillEnabled && isTVEpisodeBestVersionSub(detail) {
				_, _ = p.backfillExistingEpisodes(ctx, detail)
			}
			mi, _ := p.api.FetchMediaInfo(ctx, detail)
			p.handleSubscribeAdded(ctx, cfg, detail, mi, nil)
			continue
		}
		curState := strings.ToUpper(strings.TrimSpace(s.State))
		if old.State != curState {
			if old.State != "S" && curState == "S" {
				p.adoptExternalPause(ctx, s, "外部暂停")
			} else if old.State == "S" && curState != "S" {
				p.clearPauseRecord(ctx, id, false)
			}
		}
		if !old.BestVersion && s.BestVersion && cfg.BestVersionBackfillEnabled {
			if detail, derr := p.api.GetSubscribe(ctx, id); derr == nil && detail != nil && isTVEpisodeBestVersionSub(detail) {
				_, _ = p.backfillExistingEpisodes(ctx, detail)
			}
		} else if cfg.BestVersionBackfillEnabled && old.BestVersion && s.BestVersion &&
			isTVEpisodeBestVersionSub(s) && subscribeResetFieldsChanged(old.Sub, s) {
			// Neo 不暴露 SubscribeModified(scene=reset) 事件，用字段变化近似补偿：重置进度/优先级后
			// 重新回填已下载/在库集，避免分集洗版重复下载已有集。
			if detail, derr := p.api.GetSubscribe(ctx, id); derr == nil && detail != nil && isTVEpisodeBestVersionSub(detail) {
				_, _ = p.backfillExistingEpisodes(ctx, detail)
			}
		}
	}

	// 2. Detect disappeared subscriptions (completed & archived vs deleted)
	p.handleDisappearedSubscribes(ctx, cfg, prev, curMap)

	// 3. Seconds-level post-download check for any newly added active downloads not yet evaluated
	if shouldSyncRecentDownloads(cfg) {
		p.syncRecentDownloads(ctx, cfg, curMap)
	}
}

// handleDisappearedSubscribes 处理从活跃订阅列表消失的订阅：优先使用宿主 subscribe.complete /
// subscribe.deleted 事件标记精确区分完结归档与手动删除，无标记时才回退历史归档记录推断。
func (p *Plugin) handleDisappearedSubscribes(ctx context.Context, cfg Config, prev map[int64]subWatchSnapshot, curMap map[int64]*SubscribeRecord) {
	// 秒级监听与元数据巡检都可能消费同一批事件标记；串行化避免同一完结/删除标记被重复处理
	// （重复创建洗版订阅、重复写入完成快照或互相覆盖清理结果）。
	p.disappearMu.Lock()
	defer p.disappearMu.Unlock()
	markers := p.store.ReadSubscribeEventMarkers(ctx)
	removeMarkerAt := map[string]int64{}
	disappearedIDs := make([]int64, 0)
	seenIDs := map[int64]struct{}{}
	for id, old := range prev {
		if _, still := curMap[id]; still || old.Sub == nil {
			continue
		}
		seenIDs[id] = struct{}{}
		disappearedIDs = append(disappearedIDs, id)
	}
	for key, marker := range markers {
		id := marker.ID
		if id <= 0 {
			if parsed, err := strconv.ParseInt(key, 10, 64); err == nil {
				id = parsed
			}
		}
		if id <= 0 {
			continue
		}
		if _, still := curMap[id]; still {
			continue
		}
		if _, seen := seenIDs[id]; seen {
			continue
		}
		if marker.Event == "deleted" || marker.Sub != nil {
			// 冷启动/重启后 prev 为空，仍消费尚未过期的宿主事件标记；
			// 仅删除事件没有订阅快照，也需清理残留任务。
			seenIDs[id] = struct{}{}
			disappearedIDs = append(disappearedIDs, id)
		}
	}
	sort.Slice(disappearedIDs, func(i, j int) bool { return disappearedIDs[i] < disappearedIDs[j] })

	if len(disappearedIDs) > 0 {
		var allHist []*SubscribeRecord
		historyLoaded := false
		for _, id := range disappearedIDs {
			key := strconv.FormatInt(id, 10)
			marker, hasMarker := markers[key]
			var oldSub *SubscribeRecord
			if snap, ok := prev[id]; ok {
				oldSub = snap.Sub
			}
			if oldSub == nil && hasMarker {
				oldSub = marker.Sub
			}
			completed := false
			bestVersionTimeoutArchived := false
			if hasMarker {
				archiveReason := strings.TrimSpace(marker.ArchiveReason)
				if archiveReason == "" && marker.Sub != nil {
					archiveReason = strings.TrimSpace(marker.Sub.ArchiveReason)
				}
				if marker.Event == "complete" && archiveReason == archiveReasonBestVersionTimeout {
					bestVersionTimeoutArchived = true
				}
				completed = marker.Event == "complete" && oldSub != nil && !bestVersionTimeoutArchived
			} else if oldSub != nil {
				if !historyLoaded {
					tvHist, _ := p.api.ListSubscribeHistory(ctx, MediaTypeTV, 30)
					mvHist, _ := p.api.ListSubscribeHistory(ctx, MediaTypeMovie, 30)
					allHist = append(tvHist, mvHist...)
					historyLoaded = true
				}
				for _, h := range allHist {
					if subscribeCompletedByHistory(oldSub, h) {
						if strings.TrimSpace(h.ArchiveReason) == archiveReasonBestVersionTimeout {
							bestVersionTimeoutArchived = true
						} else {
							completed = true
						}
						break
					}
				}
			}
			if completed {
				mi, _ := p.api.FetchMediaInfo(ctx, oldSub)
				saveCompletionSnapshot(ctx, p.store, oldSub, mi, "", p.now())
				p.store.ClearTasks(ctx, id)
				p.startBestVersionOnComplete(ctx, cfg, oldSub, mi)
			} else {
				// 洗版超期归档/普通删除：仅清理本地任务（含 BestVersionAnchor 计时锚点）与运行残留，
				// 不写完结快照、不触发 startBestVersionOnComplete 重建洗版订阅。
				p.store.ClearTasks(ctx, id)
				if bestVersionTimeoutArchived {
					p.recordAudit(ctx, "订阅洗版", formatSubscribe(oldSub), "宿主洗版超时自动归档", "已清理插件洗版计时与任务状态，不重建洗版订阅")
				}
			}
			if hasMarker {
				removeMarkerAt[key] = marker.At
			}
		}
	}

	// 过期事件标记清理：避免事件到达但订阅长期未消失时无限累积。
	markerTTL := int64(6 * 3600)
	nowSec := p.now().Unix()
	for key, marker := range markers {
		if marker.At > 0 && nowSec-marker.At > markerTTL {
			removeMarkerAt[key] = marker.At
		} else if marker.At == 0 {
			removeMarkerAt[key] = 0
		}
	}
	if len(removeMarkerAt) > 0 {
		_ = p.store.UpdateSubscribeEventMarkers(ctx, func(m map[string]SubscribeEventMarker) bool {
			changed := false
			for key, at := range removeMarkerAt {
				if cur, ok := m[key]; ok && cur.At == at {
					delete(m, key)
					changed = true
				}
			}
			return changed
		})
	}
}

// shouldSyncRecentDownloads 判断是否需要轮询补齐 download.added 事件可能遗漏的下载登记。
// 下载监控（超时/Tracker/删种）本身也依赖 torrents 任务表，不能只在删除过滤/识别/下载待定开启时同步。
func shouldSyncRecentDownloads(cfg Config) bool {
	return cfg.SkipDeletion || cfg.RecognitionGuardMode != "off" || cfg.PendingDownloadEnabled || cfg.DownloadMonitorEnabled
}

func subIdentitySimilar(a, b *SubscribeRecord) bool {
	if a == nil || b == nil {
		return false
	}
	if resolveSubscribeMediaType(a) != resolveSubscribeMediaType(b) {
		return false
	}
	srcA, idA := subscribeMediaIdentity(a)
	srcB, idB := subscribeMediaIdentity(b)
	if srcA != "" && srcB != "" && idA != "" && idB != "" {
		return srcA == srcB && idA == idB && subscribeSeasonInt(a) == subscribeSeasonInt(b)
	}
	return strings.EqualFold(strings.TrimSpace(a.Name), strings.TrimSpace(b.Name)) && subscribeSeasonInt(a) == subscribeSeasonInt(b)
}

// subscribeCompletedByHistory 判断消失的订阅是否确实完成了（而不是完成过同作品旧订阅后被手动删除/重建）。
// Neo 缺少 subscribe.complete/deleted 事件，只能靠历史记录推断；历史归档时间早于当前订阅创建/更新时间时，
// 说明匹配到的是上一轮同作品历史，不能登记完成快照或自动创建洗版。
func subscribeCompletedByHistory(sub, history *SubscribeRecord) bool {
	if sub == nil || history == nil || !subIdentitySimilar(sub, history) {
		return false
	}
	histDate, ok := parseDateTimeFlex(history.Date)
	if !ok {
		return true
	}
	for _, raw := range []string{sub.Date, sub.LastUpdate} {
		subDate, has := parseDateTimeFlex(raw)
		if has {
			return !histDate.Before(subDate)
		}
	}
	return true
}

// subscribeResetFieldsChanged 近似订阅重置事件的字段变化（note/lack/priority），
// 不含 state 以避免普通暂停/恢复触发回填。
func subscribeResetFieldsChanged(oldSub, cur *SubscribeRecord) bool {
	if oldSub == nil || cur == nil {
		return false
	}
	if oldSub.LackEpisode != cur.LackEpisode ||
		oldSub.CurrentPriority != cur.CurrentPriority ||
		oldSub.ManualTotalEpisode != cur.ManualTotalEpisode {
		return true
	}
	if len(oldSub.EpisodePriority) != len(cur.EpisodePriority) {
		return true
	}
	for k, v := range oldSub.EpisodePriority {
		if cv, ok := cur.EpisodePriority[k]; !ok || cv != v {
			return true
		}
	}
	if len(oldSub.CompletedEpisodes) != len(cur.CompletedEpisodes) {
		return true
	}
	for i := range oldSub.CompletedEpisodes {
		if oldSub.CompletedEpisodes[i] != cur.CompletedEpisodes[i] {
			return true
		}
	}
	// note 里的 missing_episodes/existing_rel_paths 等运行态键每轮搜索都会变化，
	// 只比较与重置/下载事实相关的键，避免每个 watcher tick 都触发回填。
	for _, k := range []string{"completed_episodes", "manual_total_episode", "user_note"} {
		if fmt.Sprint(oldSub.Note[k]) != fmt.Sprint(cur.Note[k]) {
			return true
		}
	}
	return false
}

func (p *Plugin) syncRecentDownloads(ctx context.Context, cfg Config, activeSubs map[int64]*SubscribeRecord) {
	if len(activeSubs) == 0 {
		return
	}
	torrents := p.store.ReadTorrents(ctx)
	dlSnaps, _ := p.api.ListDownloadersSnapshot(ctx)
	dlHists, _ := p.api.ListDownloadHistory(ctx, 100)
	histByHash := map[string]DownloadHistoryRow{}
	for _, r := range dlHists {
		if nh := strings.ToLower(strings.TrimSpace(r.DownloadHash)); nh != "" {
			histByHash[nh] = r
		}
	}

	for dlName, list := range dlSnaps {
		for _, t := range list {
			if t.Completed {
				continue
			}
			existing, tracked := torrents[t.Hash]
			if tracked && existing.PostCheckEvaluated {
				continue
			}
			// Match torrent to active subscription via download history or title
			var matchedSub *SubscribeRecord
			var histRow DownloadHistoryRow
			if r, ok := histByHash[t.Hash]; ok {
				histRow = r
				if r.SubscribeID > 0 {
					// Neo downloadhistory.subscribe_id is authoritative; never rematch by title/TMDBID.
					matchedSub = activeSubs[r.SubscribeID]
				} else {
					for _, s := range activeSubs {
						if downloadHistoryMatchesSubscribe(&r, s) {
							matchedSub = s
							break
						}
					}
				}
			}
			if matchedSub == nil && tracked && existing.SubscribeID > 0 {
				matchedSub = activeSubs[existing.SubscribeID]
			}
			if matchedSub == nil {
				continue
			}
			if !tracked {
				eps := parseHistoryEpisodes(histRow.Episodes)
				if len(eps) == 0 {
					eps = parseTitleEpisodes(firstNonEmpty(histRow.TorrentName, t.Title))
				}
				p.registerDownloadAdded(ctx, cfg, matchedSub, t.Hash, dlName,
					firstNonEmpty(histRow.TorrentName, t.Title), histRow.TorrentDesc, "", "", histRow.TorrentSite, eps, histRow.VersionRuleID)
				p.handleDownloadAddedResume(ctx, cfg, matchedSub)
				p.handleDownloadStageHistoryCleanup(ctx, cfg, matchedSub, firstNonEmpty(histRow.TorrentName, t.Title), eps)
				if refreshed, ok := p.store.ReadTorrents(ctx)[t.Hash]; ok {
					existing = refreshed
				}
			}
			if !existing.PostCheckEvaluated {
				// 记录快照 added_on 供受控删种代际校验（缺失时删种会被拒绝，见 deleteTorrentWithGuard）。
				if t.AddOn > 0 && existing.AddedOn != t.AddOn {
					p.rememberTorrentAddedOn(ctx, t.Hash, t.AddOn)
					existing.AddedOn = t.AddOn
				}
				p.postCheckNewDownload(ctx, cfg, matchedSub, existing)
			}
		}
	}
}

// downloadHistoryMatchesSubscribe 优先用宿主 #537 投影的规范媒体身份匹配订阅，
// 再回退旧版 TMDBID/标题匹配。显式非 TMDB 身份存在时不再用 TMDBID 跨源猜测，
// 避免旧历史记录或遗留 tmdbid 字段把非 TMDB 订阅错配到其它条目。
func downloadHistoryMatchesSubscribe(row *DownloadHistoryRow, sub *SubscribeRecord) bool {
	if row == nil || sub == nil {
		return false
	}
	rsrc := normalizeMediaSourceKey(row.MediaSource)
	rid := strings.TrimSpace(row.MediaID)
	if rsrc != "" && rid != "" {
		ssrc, sid := subscribeMediaIdentity(sub)
		if strings.TrimSpace(ssrc) != "" && strings.TrimSpace(sid) != "" {
			// 宿主 #537 的显式身份是权威值：双方都有身份时以身份比较为准，
			// 身份不一致不得再用 TMDBID/标题兜底，避免跨媒体错配。
			return normalizeMediaSourceKey(ssrc) == rsrc && strings.TrimSpace(sid) == rid
		}
	}
	if rsrc == "" || rsrc == "tmdb" {
		if stid := subscribeTMDBID(sub); stid > 0 && row.TMDBID == stid {
			return true
		}
	}
	name := strings.TrimSpace(sub.Name)
	return name != "" && strings.EqualFold(strings.TrimSpace(row.Title), name)
}

// downloadHistoryTitleCandidate 是 download.added 历史匹配的一个标题候选。
// Fallback=true 表示该标题只是资源名/回退标题（#562 title_is_fallback），只能匹配
// 下载历史的 TorrentName，不能当作干净媒体标题匹配 Title；Source 标注候选来源。
type downloadHistoryTitleCandidate struct {
	Title    string
	Fallback bool
	Source   string
}

// downloadHistoryCandidates 按优先级构造历史匹配候选：
// 资源名（torrent_title）→ 干净媒体标题 → title_is_fallback 的回退资源名（仅按 TorrentName 匹配并标注来源）。
func downloadHistoryCandidates(regTitle, cleanTitle, fallbackTitle string, titleIsFallback bool) []downloadHistoryTitleCandidate {
	out := make([]downloadHistoryTitleCandidate, 0, 3)
	add := func(title string, fallback bool, source string) {
		t := strings.TrimSpace(title)
		if t == "" {
			return
		}
		for _, c := range out {
			if strings.EqualFold(c.Title, t) {
				return
			}
		}
		out = append(out, downloadHistoryTitleCandidate{Title: t, Fallback: fallback, Source: source})
	}
	if titleIsFallback {
		add(regTitle, true, "torrent_title")
		add(cleanTitle, false, "clean_title")
		add(fallbackTitle, true, "title_fallback")
	} else {
		add(regTitle, false, "torrent_title")
		add(cleanTitle, false, "title")
	}
	return out
}

// titleBaseWithoutYear 去掉宿主 title_year 形如 "名称 (2026)" / "名称（2026）" 的年份后缀，
// 供 #562 回退标题场景下仍能按干净媒体标题匹配下载历史。
func titleBaseWithoutYear(titleYear string) string {
	s := strings.TrimSpace(titleYear)
	for _, suffix := range []string{")", "）"} {
		if !strings.HasSuffix(s, suffix) {
			continue
		}
		open := "("
		if suffix == "）" {
			open = "（"
		}
		idx := strings.LastIndex(s, open)
		if idx <= 0 {
			continue
		}
		year := strings.TrimSpace(s[idx+len(open) : len(s)-len(suffix)])
		if len(year) == 4 {
			allDigits := true
			for _, r := range year {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return strings.TrimSpace(s[:idx])
			}
		}
	}
	return s
}

// lookupDownloadHistoryForEvent 按下载哈希（若事件携带）或订阅+标题，从下载历史补齐
// download.added 缺失的集数、描述与站点上下文。带 hash 但未命中时不回退，避免拿同标题旧记录污染本轮。
func (p *Plugin) lookupDownloadHistoryForEvent(ctx context.Context, subID int64, hash, title string) *DownloadHistoryRow {
	row, _ := p.lookupDownloadHistoryForEventMatch(ctx, subID, hash, downloadHistoryTitleCandidate{Title: title, Source: "title"})
	return row
}

// lookupDownloadHistoryForEventMatch 是带候选优先级与来源标注的历史匹配实现。
// 返回命中的历史行与匹配来源（download_hash / torrent_title / title / clean_title /
// title_fallback / subscribe_id），供调用方记录与审计。
func (p *Plugin) lookupDownloadHistoryForEventMatch(ctx context.Context, subID int64, hash string, candidates ...downloadHistoryTitleCandidate) (*DownloadHistoryRow, string) {
	if p == nil || p.api == nil {
		return nil, ""
	}
	rows, err := p.api.ListDownloadHistory(ctx, 100)
	if err != nil || len(rows) == 0 {
		return nil, ""
	}
	normHash := strings.ToLower(strings.TrimSpace(hash))
	if normHash != "" {
		for i := range rows {
			if strings.EqualFold(strings.TrimSpace(rows[i].DownloadHash), normHash) {
				cp := rows[i]
				return &cp, "download_hash"
			}
		}
		return nil, ""
	}
	dedup := make([]downloadHistoryTitleCandidate, 0, len(candidates))
	seen := map[string]bool{}
	for _, c := range candidates {
		t := strings.TrimSpace(c.Title)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if seen[key] {
			continue
		}
		seen[key] = true
		c.Title = t
		dedup = append(dedup, c)
	}
	if len(dedup) == 0 {
		// 旧语义：无标题候选时按 subscribe_id 取最新一条。
		for i := range rows {
			r := rows[i]
			if subID <= 0 || r.SubscribeID != subID {
				continue
			}
			cp := r
			return &cp, "subscribe_id"
		}
		return nil, ""
	}
	for _, c := range dedup {
		for i := range rows {
			r := rows[i]
			if subID > 0 && r.SubscribeID > 0 && r.SubscribeID != subID {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(r.TorrentName), c.Title) {
				cp := r
				return &cp, c.Source
			}
			// 回退资源名不是干净媒体标题，只允许匹配 TorrentName，不得匹配 Title。
			if c.Fallback {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(r.Title), c.Title) {
				cp := r
				return &cp, c.Source
			}
		}
	}
	return nil, ""
}

// resolveDownloadEventSubscribe 解析 download.added 事件所属订阅。
// 宿主订阅自动下载会在载荷中给出权威 subscribe_id；缺失时再消费 #537 新增的
// media_source/media_id（及 tmdbid）按规范媒体身份匹配。仅在唯一命中时返回，
// 同名/同媒体多订阅歧义场景回退到秒级监听轮询，绝不猜测归属。
func (p *Plugin) resolveDownloadEventSubscribe(ctx context.Context, subID int64, mediaSource, mediaID, mediaType string, tmdbID int) *SubscribeRecord {
	if p == nil || p.api == nil {
		return nil
	}
	if subID > 0 {
		sub, err := p.api.GetSubscribe(ctx, subID)
		if err != nil || sub == nil {
			return nil
		}
		return sub
	}
	srcKey := normalizeMediaSourceKey(mediaSource)
	mid := strings.TrimSpace(mediaID)
	if mid == "" && tmdbID > 0 && (srcKey == "" || srcKey == "tmdb") {
		srcKey = "tmdb"
		mid = strconv.FormatInt(int64(tmdbID), 10)
	}
	if srcKey == "" || mid == "" {
		return nil
	}
	wantType := normalizeMediaType(mediaType)
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return nil
	}
	var matched *SubscribeRecord
	for _, s := range subs {
		if s == nil {
			continue
		}
		if wantType != MediaTypeUnknown && resolveSubscribeMediaType(s) != wantType {
			continue
		}
		ssrc, sid := subscribeMediaIdentity(s)
		if normalizeMediaSourceKey(ssrc) != srcKey || strings.TrimSpace(sid) != mid {
			continue
		}
		if matched != nil {
			return nil
		}
		matched = s
	}
	return matched
}

// resolveTransferCompleteSubscribe 在 transfer.complete 缺少 subscribe_id 时按规范媒体身份
// （#568 media_source/media_id）与 TMDBID 兜底解析唯一订阅；同时校验季号与剧集组，
// 仅在唯一命中时返回，绝不猜测归属（同名/同媒体多订阅时保持原行为交由其他信号）。
func (p *Plugin) resolveTransferCompleteSubscribe(ctx context.Context, ev transferCompleteContext, tmdbID int, mediaType string, season *int) int64 {
	if p == nil || p.api == nil {
		return 0
	}
	evSource := normalizeMediaSourceKey(ev.MediaSource)
	evID := strings.TrimSpace(ev.MediaID)
	if tmdbID <= 0 && (evSource == "" || evID == "") {
		return 0
	}
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return 0
	}
	wantType := normalizeMediaType(mediaType)
	evGroup := strings.TrimSpace(ev.EpisodeGroup)
	var matched []*SubscribeRecord
	for _, s := range subs {
		if s == nil {
			continue
		}
		if wantType != MediaTypeUnknown && resolveSubscribeMediaType(s) != wantType {
			continue
		}
		if season != nil && subscribeSeasonInt(s) != *season {
			continue
		}
		identityOK := tmdbID > 0 && s.TMDBID == tmdbID
		if !identityOK && evSource != "" && evID != "" {
			subSource, subID := subscribeMediaIdentity(s)
			if normalizeMediaSourceKey(subSource) == evSource && strings.TrimSpace(subID) == evID {
				identityOK = true
			}
		}
		if !identityOK {
			continue
		}
		// 事件与订阅都明确剧集组时要求一致，避免同媒体/同季不同剧集组串订阅。
		if evGroup != "" {
			if subGroup := subscribeEpisodeGroup(s); subGroup != "" && subGroup != evGroup {
				continue
			}
		}
		matched = append(matched, s)
	}
	if len(matched) == 1 {
		return matched[0].ID
	}
	return 0
}

// ==================== Events & Remote Commands ====================

// payloadText returns the first non-empty string value for the given payload keys.
// Neo's pluginhost download.added DTO currently keeps only a subset of the host payload;
// reading all known aliases keeps us aligned once the host forwards them.
func payloadText(payload map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := payload[k]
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

func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 收到事件", map[string]any{"event": ev.Type})
	switch ev.Type {
	case pluginsdk.EventDownloadAdded:
		hash := strings.ToLower(payloadText(ev.Payload, "download_hash", "hash"))
		dlName := payloadText(ev.Payload, "downloader")
		// 宿主 DTO（#537/#562）同时给出媒体标题 title 与种子名 torrent_title：
		// 种子监控/清理沿用上游 torrent_info.title 语义（种子名），媒体标题仅作元数据/回退，
		// 避免宿主 title 回退种子名或使用媒体名时把两者混用。
		rawTitle := payloadText(ev.Payload, "title", "name")
		torrentTitle := firstNonEmpty(payloadText(ev.Payload, "torrent_title", "original_name"), rawTitle)
		titleYear := payloadText(ev.Payload, "title_year")
		titleIsFallback := false
		if v, ok := ev.Payload["title_is_fallback"]; ok && v != nil {
			titleIsFallback = boolFromAny(v)
		}
		// 宿主 #562：title_is_fallback=true 时 title 只是回退资源名（metainfo 干净片名或种子名），
		// 不能当作干净媒体标题参与历史匹配/展示；旧宿主无该字段时保持原语义。
		mediaTitle := payloadText(ev.Payload, "title", "original_name", "torrent_title")
		fallbackTitle := ""
		if titleIsFallback {
			fallbackTitle = rawTitle
			mediaTitle = firstNonEmpty(payloadText(ev.Payload, "original_name"), titleYear)
		}
		desc := payloadText(ev.Payload, "description", "torrent_description")
		siteName := payloadText(ev.Payload, "site_name", "site", "torrent_site")
		pageURL := payloadText(ev.Payload, "page_url")
		enclosure := payloadText(ev.Payload, "enclosure")
		evMediaSource := payloadText(ev.Payload, "media_source")
		evMediaID := payloadText(ev.Payload, "media_id", "mediaid")
		evMediaType := payloadText(ev.Payload, "media_type", "type")
		evTMDBID := int(toInt64Any(ev.Payload["tmdbid"]))
		evEps := parseHistoryEpisodes(payloadText(ev.Payload, "download_episodes", "episodes"))
		if len(evEps) == 0 {
			evEps = parseTitleEpisodes(torrentTitle)
		}
		if len(evEps) == 0 {
			evEps = parseTitleEpisodes(firstNonEmpty(fallbackTitle, mediaTitle))
		}
		subID := toInt64Any(ev.Payload["subscribe_id"])
		go func() {
			defer func() { _ = recover() }()
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			sub := p.resolveDownloadEventSubscribe(bgCtx, subID, evMediaSource, evMediaID, evMediaType, evTMDBID)
			if sub != nil {
				regTitle, regDesc, regSite := torrentTitle, desc, siteName
				versionRuleID := ""
				eps := evEps
				// Neo download.added DTO 不含 episodes/description/site（issue #393），
				// 下载历史已落库时按 hash（无 hash 时按订阅+标题）补齐，避免清理覆盖校验与登记丢集数。
				// #562：候选按优先级尝试；title_is_fallback 的回退资源名只按 TorrentName 匹配并标注来源。
				cleanCandidate := mediaTitle
				if titleIsFallback {
					cleanCandidate = titleBaseWithoutYear(mediaTitle)
				}
				hist, matchedBy := p.lookupDownloadHistoryForEventMatch(bgCtx, sub.ID, hash,
					downloadHistoryCandidates(regTitle, cleanCandidate, fallbackTitle, titleIsFallback)...)
				if hist != nil {
					if matchedBy != "" {
						pluginsdk.LogInfo("SubscribeAssistantEnhanced download.added 历史匹配", map[string]any{
							"subscribe_id": sub.ID, "matched_by": matchedBy, "title_is_fallback": titleIsFallback,
						})
					}
					if len(eps) == 0 {
						eps = parseHistoryEpisodes(hist.Episodes)
					}
					if regDesc == "" {
						regDesc = hist.TorrentDesc
					}
					if regSite == "" {
						regSite = hist.TorrentSite
					}
					if regTitle == "" {
						regTitle = firstNonEmpty(hist.TorrentName, hist.Title)
					}
					versionRuleID = hist.VersionRuleID
				}
				if len(eps) == 0 {
					eps = parseTitleEpisodes(firstNonEmpty(regTitle, fallbackTitle, mediaTitle) + " " + regDesc)
				}
				if cfg.PendingDownloadEnabled || cfg.DownloadMonitorEnabled {
					p.registerDownloadAdded(bgCtx, cfg, sub, hash, dlName, regTitle, regDesc, enclosure, pageURL, regSite, eps, versionRuleID)
				}
				p.handleDownloadAddedResume(bgCtx, cfg, sub)
				p.handleDownloadStageHistoryCleanup(bgCtx, cfg, sub, regTitle, eps)
				if task, ok := p.store.ReadTorrents(bgCtx)[hash]; ok && !task.PostCheckEvaluated {
					p.postCheckNewDownload(bgCtx, cfg, sub, task)
				}
				return
			}
			p.triggerWatchWake()
		}()

	case pluginsdk.EventSubscribeMatched:
		subID := toInt64Any(ev.Payload["subscribe_id"])
		if subID > 0 {
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				if sub, err := p.api.GetSubscribe(bgCtx, subID); err == nil && sub != nil {
					p.handleMetaCheckSubscription(bgCtx, cfg, sub)
				}
			}()
		} else {
			p.triggerWatchWake()
		}

	case pluginsdk.EventTransferComplete:
		// 仅处理成功整理事件；若载荷显式标记失败则跳过清理/待定/订阅联动，避免破坏性误操作。
		if v, ok := ev.Payload["success"]; ok && v != nil {
			if b, ok2 := v.(bool); ok2 && !b {
				return nil
			}
		}
		tmdbID := int(toInt64Any(ev.Payload["tmdb_id"]))
		mediaType := strings.TrimSpace(fmt.Sprint(ev.Payload["media_type"]))
		if mediaType == "<nil>" {
			mediaType = ""
		}
		destPath := strings.TrimSpace(fmt.Sprint(ev.Payload["dest_path"]))
		if destPath == "<nil>" {
			destPath = ""
		}
		var seasonPtr, epPtr *int
		if v, ok := ev.Payload["season"]; ok && v != nil {
			n := int(toInt64Any(v))
			seasonPtr = &n
		}
		if v, ok := ev.Payload["episode"]; ok && v != nil {
			n := int(toInt64Any(v))
			if n > 0 {
				epPtr = &n
			}
		}
		dlHash := strings.ToLower(strings.TrimSpace(fmt.Sprint(ev.Payload["download_hash"])))
		if dlHash == "<nil>" {
			dlHash = ""
		}
		mode := strings.ToLower(strings.TrimSpace(fmt.Sprint(ev.Payload["mode"])))
		if mode == "<nil>" {
			mode = ""
		}
		eventSubID := toInt64Any(ev.Payload["subscribe_id"])
		eventEps := coerceIntSlice(ev.Payload["episodes"])
		if len(eventEps) == 0 && epPtr != nil {
			eventEps = []int{*epPtr}
		}
		if len(eventEps) == 0 && destPath != "" {
			eventEps = parsePathEpisodeNumbers(destPath)
		}
		// 宿主 main #568 (event.transfer_complete.context.v1)：规范媒体身份与剧集组。
		// 旧宿主为空时，下方快照匹配/订阅归属回退到 TMDBID 兼容路径。
		transferCtx := transferCompleteContext{
			MediaSource:  payloadText(ev.Payload, "media_source"),
			MediaID:      payloadText(ev.Payload, "media_id", "mediaid"),
			EpisodeGroup: payloadText(ev.Payload, "episode_group"),
		}
		go func() {
			defer func() { _ = recover() }()
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			// Stage 2 cleanup of old library dest files
			p.handleTransferStageHistoryCleanupWithContext(bgCtx, cfg, transferCtx, tmdbID, mediaType, seasonPtr, epPtr, destPath)

			// Clear download_pending & check airing_gap / episode_to_full.
			// Neo PR #406 已在 transfer.complete DTO 补齐 subscribe_id/download_hash/episodes/mode，
			// 优先直接使用权威 subscribe_id，缺失时才回退本地任务记录与唯一 TMDB 匹配。
			subID := eventSubID
			if dlHash != "" {
				if tt, ok := p.store.ReadTorrents(bgCtx)[dlHash]; ok && subID <= 0 {
					subID = tt.SubscribeID
				}
			}
			if subID <= 0 {
				// 仅在订阅归属唯一时兜底，避免同 TMDB/季多订阅时误触他人待定与转全集。
				// #568：优先使用事件 media_source/media_id 规范身份，其次 TMDBID + 季号。
				subID = p.resolveTransferCompleteSubscribe(bgCtx, transferCtx, tmdbID, mediaType, seasonPtr)
			}
			if subID > 0 && dlHash != "" {
				p.clearDownloadPendingHash(bgCtx, cfg, subID, dlHash)
			}
			if dlHash != "" && mode == "move" {
				// 移动模式下下载源已转走，与上游 TransferComplete 一致：只同步清理插件任务记录，
				// 不调用下载器删除 API，也不影响整理完成后的订阅状态复核。
				p.cleanLocalTorrentTask(bgCtx, cfg, subID, dlHash)
			}
			if subID > 0 {
				if dlHash == "" && len(eventEps) > 0 {
					// 兼容旧 Neo 版本（DTO 缺 download_hash）按整理集数清理同订阅下载待定。
					p.clearDownloadPendingByEpisodes(bgCtx, cfg, subID, eventEps)
				}
				p.handleLibraryUpdated(bgCtx, cfg, subID)
				if sub, err := p.api.GetSubscribe(bgCtx, subID); err == nil && sub != nil {
					p.convertEpisodeBestVersionToFullIfReady(bgCtx, cfg, sub, "TransferComplete")
				}
			}
		}()

	case pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeModified:
		// 新增/修改（含暂停恢复、重置进度、优先级变更）立即唤醒秒级监听，无需等待下一轮定时轮询。
		p.triggerWatchWake()

	case pluginsdk.EventSubscribeComplete:
		p.handleSubscribeLifecycleEvent(ctx, "complete", ev.Payload)

	case pluginsdk.EventSubscribeDeleted:
		p.handleSubscribeLifecycleEvent(ctx, "deleted", ev.Payload)

	case pluginsdk.EventPluginAction, pluginsdk.EventMessageAction:
		// Neo v1.0.15：manifest 声明 commands 后远程命令以 plugin.action 事件精准投递（PluginActionEventData），
		// 同时保留旧 message.action 事件兼容。
		p.handleMessageActionCommand(ctx, cfg, ev.Payload)
	}
	return nil
}

// handleSubscribeLifecycleEvent records a short-lived marker for subscribe.complete / subscribe.deleted.
// The watch tick consumes the marker when the subscription disappears from the active list so that
// completion side effects (snapshot / best-version) only fire for archived subscriptions, never for
// manually deleted ones (even if an older archived history entry matches the same media).
func (p *Plugin) handleSubscribeLifecycleEvent(ctx context.Context, event string, payload map[string]any) {
	if p.store == nil || payload == nil {
		return
	}
	id := toInt64Any(payload["subscribe_id"])
	if id <= 0 {
		id = toInt64Any(payload["id"])
	}
	if id <= 0 {
		return
	}
	marker := SubscribeEventMarker{ID: id, Event: event, At: p.now().Unix()}
	archiveReason := payloadText(payload, "archive_reason")
	if archiveReason == "" {
		if noteMap, ok := payload["note"].(map[string]any); ok {
			archiveReason = payloadText(noteMap, "archive_reason")
		}
	}
	marker.ArchiveReason = archiveReason
	if event == "complete" {
		marker.Sub = subscribeRecordFromEventPayload(payload, id)
		if marker.Sub != nil && marker.Sub.ArchiveReason == "" {
			marker.Sub.ArchiveReason = archiveReason
		}
	}
	p.recordSubscribeEventMarker(ctx, marker)
	p.triggerWatchWake()
}

func boolFromAny(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1" || s == "yes" || s == "on"
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	}
	return false
}

// subscribeRecordFromEventPayload converts a host subscribe.complete payload into the subset of
// fields needed for completion snapshots and best-version subscription creation.
func subscribeRecordFromEventPayload(payload map[string]any, id int64) *SubscribeRecord {
	if payload == nil || id <= 0 {
		return nil
	}
	rec := &SubscribeRecord{
		ID:          id,
		Name:        payloadText(payload, "name", "title"),
		Year:        payloadText(payload, "year"),
		Type:        normalizeMediaType(payloadText(payload, "type", "media_type")),
		Keyword:     payloadText(payload, "keyword"),
		TMDBID:      int(toInt64Any(payload["tmdbid"])),
		IMDBID:      payloadText(payload, "imdbid"),
		DoubanID:    payloadText(payload, "doubanid"),
		BangumiID:   int(toInt64Any(payload["bangumiid"])),
		MediaSource: payloadText(payload, "media_source"),
		// 宿主 SubscribeLifecycleEventData 使用 mediaid（无下划线），旧/自定义载荷使用 media_id；
		// 两者都要兼容，否则事件标记在冷启动重建时丢失非 TMDB 来源的媒体身份。
		MediaID:             payloadText(payload, "media_id", "mediaid"),
		State:               payloadText(payload, "state"),
		Username:            payloadText(payload, "username"),
		SavePath:            payloadText(payload, "save_path"),
		Downloader:          payloadText(payload, "downloader"),
		TargetStorage:       payloadText(payload, "target_storage"),
		Filter:              payloadText(payload, "filter"),
		Include:             payloadText(payload, "include"),
		Exclude:             payloadText(payload, "exclude"),
		Quality:             payloadText(payload, "quality"),
		Resolution:          payloadText(payload, "resolution"),
		Effect:              payloadText(payload, "effect"),
		ReleaseGroup:        payloadText(payload, "release_group"),
		EpisodeOffset:       payloadText(payload, "episode_offset"),
		UpgradeMinDelta:     int(toInt64Any(payload["upgrade_min_delta"])),
		SkipLibraryCheck:    boolFromAny(payload["skip_library_check"]),
		IncludeVariants:     boolFromAny(payload["include_variants"]),
		VersionMode:         payloadText(payload, "version_mode"),
		CustomWords:         payloadText(payload, "custom_words"),
		SearchIMDBID:        boolFromAny(payload["search_imdbid"]),
		Poster:              payloadText(payload, "poster"),
		TotalEpisode:        int(toInt64Any(payload["total_episode"])),
		StartEpisode:        int(toInt64Any(payload["start_episode"])),
		LackEpisode:         int(toInt64Any(payload["lack_episode"])),
		ManualTotalEpisode:  boolFromAny(payload["manual_total_episode"]),
		BestVersion:         boolFromAny(payload["best_version"]),
		BestVersionFull:     boolFromAny(payload["best_version_full"]),
		HoldForBestVersion:  boolFromAny(payload["hold_for_best_version"]),
		ReplaceOldOnUpgrade: boolFromAny(payload["replace_old_on_upgrade"]),
		MediaCategory:       payloadText(payload, "media_category"),
		UserNote:            payloadText(payload, "user_note"),
		Date:                payloadText(payload, "date"),
		LastUpdate:          payloadText(payload, "last_update"),
		ArchiveReason:       payloadText(payload, "archive_reason"),
	}
	if days, ok := bestVersionTimeoutDaysPtr(payload["best_version_timeout_days"]); ok && days != nil {
		rec.BestVersionTimeoutDays = days
	}
	if sites, ok := anyToInt64Slice(payload["sites"]); ok && len(sites) > 0 {
		rec.Sites = sites
	}
	if fg, ok := anyToStringSlice(payload["filter_groups"]); ok && len(fg) > 0 {
		rec.FilterGroups = fg
	}
	if vt, ok := anyToStringSlice(payload["include_variant_types"]); ok && len(vt) > 0 {
		rec.IncludeVariantTypes = vt
	}
	if v, ok := payload["season"]; ok && v != nil {
		// 季号 0（特别篇 S00）是合法值，不能按 >0 过滤；缺省/null 才保持 nil。
		n := int(toInt64Any(v))
		rec.Season = &n
	}
	if eg := payloadText(payload, "episode_group"); eg != "" {
		rec.EpisodeGroup = &eg
	}
	return rec
}

func (p *Plugin) recordSubscribeEventMarker(ctx context.Context, marker SubscribeEventMarker) {
	if p.store == nil || marker.ID <= 0 || marker.Event == "" {
		return
	}
	_ = p.store.UpdateSubscribeEventMarkers(ctx, func(m map[string]SubscribeEventMarker) bool {
		key := strconv.FormatInt(marker.ID, 10)
		if prev, ok := m[key]; ok {
			// complete 优先于 deleted：插件自身“无下载处理→完成归档”会先归档再删除订阅，
			// 随后到达的 subscribe.deleted 不得把已确认的完结覆盖成普通删除。
			if marker.Event == "deleted" && prev.Event == "complete" {
				return false
			}
			if prev.Event == marker.Event && marker.Sub == nil {
				return false
			}
		}
		m[key] = marker
		return true
	})
}

// handleMessageActionCommand supports `/subscribe_toggle <id|name>` remote command.
func (p *Plugin) handleMessageActionCommand(ctx context.Context, cfg Config, payload map[string]any) {
	if payload == nil {
		return
	}
	// 兼容两种载荷：
	// 1) Neo v1.0.15 plugin.action（PluginActionEventData）：command="/subscribe_toggle", action="subscribe_toggle", args, raw_text, userid, chat_id, channel；
	// 2) 旧 message.action：text="/subscribe_toggle <arg>", action, arg_str, user, channel。
	rawCmd := strings.TrimSpace(firstNonEmpty(
		strFromAny(payload["command"]),
		strFromAny(payload["text"]),
	))
	argStr := strings.TrimSpace(firstNonEmpty(
		strFromAny(payload["args"]),
		strFromAny(payload["arg_str"]),
	))
	actionStr := strings.TrimSpace(strFromAny(payload["action"]))
	rawText := strings.TrimSpace(strFromAny(payload["raw_text"]))
	if rawCmd == "" && strings.EqualFold(actionStr, "subscribe_toggle") {
		rawCmd = "/subscribe_toggle"
	}
	if argStr == "" && rawText != "" {
		fields := strings.Fields(rawText)
		if len(fields) >= 2 && strings.EqualFold(strings.TrimPrefix(fields[0], "/"), "subscribe_toggle") {
			argStr = strings.Join(fields[1:], " ")
		}
	}
	lowerCmd := strings.ToLower(rawCmd)
	if strings.HasPrefix(lowerCmd, "/subscribe_toggle") {
		if argStr == "" {
			// 使用长度切片而非大小写敏感的 TrimPrefix，兼容 /Subscribe_Toggle 等写法。
			argStr = strings.TrimSpace(rawCmd[len("/subscribe_toggle"):])
		}
	} else if !strings.EqualFold(rawCmd, "subscribe_toggle") {
		return
	}
	// Neo v1.0.15 Web 消息入口会同时 DispatchPluginCommand（plugin.action）与 Publish(message.action)。
	// 同一次命令若两条事件都消费会把暂停再恢复（净效果未切换）并重复回复；按 channel + 规范化命令文本
	// 短期抑制：plugin.action 正常执行并登记，随后到达的同文本 message.action 跳过；旧宿主仅投递
	// message.action 时无登记记录，照常执行。
	pluginAction := strings.TrimSpace(strFromAny(payload["plugin_id"])) != "" || strings.TrimSpace(strFromAny(payload["command"])) != ""
	dedupeRaw := rawText
	if dedupeRaw == "" {
		// message.action 的 text 可能已带参数（"/subscribe_toggle 701"），不能再重复追加 argStr。
		if len(strings.Fields(rawCmd)) > 1 {
			dedupeRaw = rawCmd
		} else {
			dedupeRaw = rawCmd
			if argStr != "" {
				dedupeRaw += " " + argStr
			}
		}
	}
	dedupeKey := strings.ToLower(strings.TrimSpace(strFromAny(payload["channel"]))) + "|" +
		strings.ToLower(strings.Join(strings.Fields(dedupeRaw), " "))
	if dedupeKey != "|" {
		nowMs := p.now().UnixMilli()
		p.cmdDedupeMu.Lock()
		if p.recentPluginActions == nil {
			p.recentPluginActions = map[string]int64{}
		}
		for k, ts := range p.recentPluginActions {
			if nowMs-ts > 10_000 {
				delete(p.recentPluginActions, k)
			}
		}
		if pluginAction {
			p.recentPluginActions[dedupeKey] = nowMs
		} else if ts, ok := p.recentPluginActions[dedupeKey]; ok && nowMs-ts <= 10_000 {
			delete(p.recentPluginActions, dedupeKey)
			p.cmdDedupeMu.Unlock()
			return
		}
		p.cmdDedupeMu.Unlock()
	}
	reply := p.executeSubscribeToggleCommand(ctx, cfg, argStr)
	if reply != "" {
		userID := payloadText(payload, "userid", "user")
		chatID := payloadText(payload, "chat_id")
		// 命令会话回执契约（宿主 isPluginCommandReplyMType + isAuthorizedCommandReply）：
		// MType 必须是插件消息类（"插件"），UserID 必须是真实发送者而非 chat_id，配合 ChatID/Channel 命中四元组会话授权，
		// 由宿主将回执定向投递回原群会话（原代码把 UserID 填成 chat_id 且 MType="订阅"，导致授权失败、回执外溢）。
		if err := p.api.SendNotify(ctx, pluginsdk.NotifyMessageRequest{
			MType:   "插件",
			Title:   reply,
			UserID:  userID,
			ChatID:  chatID,
			Channel: payloadText(payload, "channel"),
		}); err != nil {
			p.recordAudit(ctx, "远程命令", "subscribe_toggle", "命令回执发送失败", err.Error())
		}
	}
}

func isToggleFailureMessage(msg string) bool {
	msg = strings.TrimSpace(msg)
	for _, prefix := range []string{"读取订阅列表失败：", "没有找到符合要求的订阅", "未能获取到订阅信息", "暂停订阅失败：", "恢复订阅失败：", "未能切换订阅状态"} {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

func (p *Plugin) executeSubscribeToggleCommand(ctx context.Context, cfg Config, keyword string) string {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return "未能获取到订阅信息"
	}
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "读取订阅列表失败：" + err.Error()
	}
	var matched []*SubscribeRecord
	if id, err := strconv.ParseInt(keyword, 10, 64); err == nil && id > 0 {
		for _, s := range subs {
			if s.ID == id {
				matched = append(matched, s)
			}
		}
	} else {
		for _, s := range subs {
			if s.Name == keyword {
				matched = append(matched, s)
			}
		}
	}
	if len(matched) == 0 {
		return "没有找到符合要求的订阅"
	}
	if len(matched) > 1 {
		lines := make([]string, 0, len(matched))
		for _, s := range matched {
			lines = append(lines, fmt.Sprintf("%d. %s", s.ID, s.Name))
		}
		return "回复对应指令切换订阅状态：/subscribe_toggle [id]\n" + strings.Join(lines, "\n")
	}
	res := p.toggleSubscribeByCommand(ctx, cfg, matched[0])
	if strings.TrimSpace(res.Message) != "" {
		return res.Message
	}
	if res.State == "S" {
		return fmt.Sprintf("%s 已禁用", formatSubscribe(matched[0]))
	}
	return fmt.Sprintf("%s 已启用", formatSubscribe(matched[0]))
}

// ==================== Scheduled Jobs & Orchestration ====================

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 定时任务触发", map[string]any{"job_id": jobID})
	cfg := p.currentConfig()
	if !cfg.Enabled {
		return nil
	}
	// 宿主按 job.ID 精确派发（manager.go 的 /_internal/cron/{jobID}）；只接受已知任务标识，
	// 未知/过期 jobID 直接忽略，避免拼写变更或历史残留 ID 误触发全量巡检。
	switch jobID {
	case "SubscribeAssistantEnhanced_meta_check":
		_, err := p.runMetaCheck(ctx)
		return err
	case "SubscribeAssistantEnhanced_download":
		_, err := p.runDownloadCheck(ctx)
		return err
	case "SubscribeAssistantEnhanced_best_version":
		_, err := p.runBestVersionJob(ctx)
		return err
	case "SubscribeAssistantEnhanced_verify":
		_, err := p.runVerifyJob(ctx)
		return err
	case "SubscribeAssistantEnhanced_common_check":
		_, err := p.runCommonCheck(ctx)
		return err
	default:
		return nil
	}
}

func (p *Plugin) runAllChecks(ctx context.Context) (string, error) {
	cfg := p.currentConfig()
	var failures []string
	run := func(name string, fn func() (string, error)) string {
		msg, err := fn()
		if err != nil {
			failures = append(failures, name+"："+err.Error())
			return ""
		}
		return msg
	}
	m1 := run("元数据检查", func() (string, error) { return p.runMetaCheck(ctx) })
	m2 := run("下载检查", func() (string, error) { return p.runDownloadCheck(ctx) })
	m3 := run("洗版检查", func() (string, error) { return p.runBestVersionJob(ctx) })
	m4 := ""
	if cfg.VerifyEnabled {
		m4 = run("自动纠错", func() (string, error) { return p.runVerifyJob(ctx) })
	}
	m5 := run("通用巡检", func() (string, error) { return p.runCommonCheck(ctx) })
	parts := make([]string, 0, 5)
	for _, part := range []string{m1, m2, m3, m4, m5} {
		if strings.TrimSpace(part) != "" {
			parts = append(parts, part)
		}
	}
	summary := strings.Join(parts, "；")
	p.setLastRun(summary)
	if len(failures) > 0 {
		pluginsdk.LogWarn("SubscribeAssistantEnhanced 全量巡检完成（部分失败）", map[string]any{
			"summary": summary, "failures": strings.Join(failures, "；"),
		})
		if summary == "" {
			return "", fmt.Errorf("巡检失败：%s", strings.Join(failures, "；"))
		}
		return summary, fmt.Errorf("巡检部分失败：%s", strings.Join(failures, "；"))
	}
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 全量巡检完成", map[string]any{"summary": summary})
	return summary, nil
}

func (p *Plugin) runMetaCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "", err
	}
	// Prune KV entries for deleted/archived subscriptions
	activeIDs := map[string]bool{}
	activeSubs := make(map[int64]*SubscribeRecord, len(subs))
	for _, s := range subs {
		activeIDs[strconv.FormatInt(s.ID, 10)] = true
		if s != nil && s.ID > 0 {
			activeSubs[s.ID] = s
		}
	}
	// 即使 new_sub_watch_interval=0 关闭了秒级监听，宿主 subscribe.complete/deleted
	// 事件标记也必须有人消费；在清理任务桶之前处理，确保完成快照仍能拿到完整任务上下文。
	p.handleDisappearedSubscribes(ctx, cfg, nil, activeSubs)
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		changed := false
		for k := range m {
			if !activeIDs[k] {
				delete(m, k)
				changed = true
			}
		}
		return changed
	})

	// Use bounded 6-worker concurrency so 160+ subscriptions finish well under MP-Go's 60s action timeout.
	type checkItem struct {
		sub *SubscribeRecord
	}
	workCh := make(chan checkItem, len(subs))
	for _, s := range subs {
		if resolveSubscribeMediaType(s) == MediaTypeUnknown {
			continue
		}
		if !cfg.PauseEnhancedEnabled && (!isTVSub(s) || isFullBestVersionSub(s)) && !strings.EqualFold(s.State, "S") && !strings.EqualFold(s.State, "P") {
			continue
		}
		workCh <- checkItem{sub: s}
	}
	close(workCh)

	var (
		wg      sync.WaitGroup
		countMu sync.Mutex
		checked int
		changed int
		workers = 6
	)
	if len(subs) < workers {
		workers = max(1, len(subs))
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range workCh {
				if ctx.Err() != nil {
					return
				}
				detail, derr := p.api.GetSubscribe(ctx, item.sub.ID)
				if derr != nil || detail == nil {
					detail = item.sub
				}
				res := p.handleMetaCheckSubscription(ctx, cfg, detail)
				countMu.Lock()
				checked++
				if res.Changed {
					changed++
				}
				countMu.Unlock()
			}
		}()
	}
	wg.Wait()
	msg := fmt.Sprintf("元数据巡检 %d 项（变更 %d）", checked, changed)
	p.setLastRun(msg)
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 元数据巡检完成", map[string]any{"checked": checked, "changed": changed, "message": msg})
	return msg, nil
}

func (p *Plugin) runDownloadCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	if !cfg.PendingDownloadEnabled && !cfg.DownloadMonitorEnabled {
		return "下载监控与下载待定均已关闭", nil
	}
	checked, deleted, doneClean := p.runDownloadTimeoutCheck(ctx, cfg)
	msg := fmt.Sprintf("下载巡检 %d 任务（删除 %d，完成清理 %d）", checked, deleted, doneClean)
	p.setLastRun(msg)
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 下载巡检完成", map[string]any{"checked": checked, "deleted": deleted, "done_clean": doneClean, "message": msg})
	return msg, nil
}

func (p *Plugin) runBestVersionJob(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	if cfg.BestVersionType == "no" {
		return "", nil
	}
	checked, converted, completed, err := p.runBestVersionCheck(ctx, cfg)
	if err != nil {
		return "", err
	}
	msg := fmt.Sprintf("洗版巡检 %d 项（转全集 %d，超时完成 %d）", checked, converted, completed)
	p.setLastRun(msg)
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 洗版巡检完成", map[string]any{"checked": checked, "converted": converted, "completed": completed, "message": msg})
	return msg, nil
}

func (p *Plugin) runVerifyJob(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	checked, rebuilt := p.runCompletionVerifyAll(ctx, cfg)
	msg := fmt.Sprintf("自动纠错复核 %d 快照（重建 %d）", checked, rebuilt)
	p.setLastRun(msg)
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 自动纠错复核完成", map[string]any{"checked": checked, "rebuilt": rebuilt, "message": msg})
	return msg, nil
}

// runCommonCheck executes all 8 isolated upstream common-check sub-tasks in exact sequence.
func (p *Plugin) runCommonCheck(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	now := p.now()

	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "", err
	}
	subByID := map[int64]*SubscribeRecord{}
	for _, s := range subs {
		subByID[s.ID] = s
	}

	// 1. 待定释放 (run_pending_release) + orphan blocks GC (bounded 6-worker concurrency)
	released := 0
	var relCandidates []*SubscribeRecord
	for _, s := range subs {
		if resolveSubscribeMediaType(s) == MediaTypeUnknown {
			continue
		}
		if !p.hasActivePendingSources(ctx, s.ID) && !strings.EqualFold(s.State, "P") {
			continue
		}
		relCandidates = append(relCandidates, s)
	}
	if len(relCandidates) > 0 {
		relCh := make(chan *SubscribeRecord, len(relCandidates))
		for _, s := range relCandidates {
			relCh <- s
		}
		close(relCh)
		var rwg sync.WaitGroup
		var rmu sync.Mutex
		for i := 0; i < min(6, len(relCandidates)); i++ {
			rwg.Add(1)
			go func() {
				defer rwg.Done()
				for s := range relCh {
					if ctx.Err() != nil {
						return
					}
					_ = p.hasActiveDownloads(ctx, s.ID)
					mi, _ := p.api.FetchMediaInfo(ctx, s)
					sources := p.activePendingSources(ctx, s.ID)
					for _, src := range []string{PendingSourceJudge, PendingSourceGuard} {
						if _, ok := sources[src]; ok {
							if p.checkPendingExit(ctx, cfg, s, mi, nil, src) {
								rmu.Lock()
								released++
								rmu.Unlock()
							}
						}
					}
				}
			}()
		}
		rwg.Wait()
	}
	for sid := range p.store.ReadBlocks(ctx) {
		id, _ := strconv.ParseInt(sid, 10, 64)
		sub := subByID[id]
		sources := p.activePendingSources(ctx, id)
		if sub == nil || len(sources) == 0 || sources[PendingSourceGuard].Since == 0 {
			clearObservation(ctx, p.store, id)
			clearReleaseToken(ctx, p.store, id)
		}
	}

	// 2. 待定状态一致性检查 (run_pending_state_reconcile)
	reconciled := 0
	for _, s := range subs {
		if resolveSubscribeMediaType(s) == MediaTypeUnknown {
			continue
		}
		task, hasTask := p.store.GetSubscribeTask(ctx, s.ID)
		if (strings.EqualFold(s.State, "P") || (hasTask && task.State == "P")) &&
			!p.hasActiveDownloads(ctx, s.ID) && !p.hasActivePendingSources(ctx, s.ID) {
			if ok, _ := p.clearAllOwnedPending(ctx, cfg, s, "待定状态一致性检查", 0); ok {
				clearObservation(ctx, p.store, s.ID)
				clearReleaseToken(ctx, p.store, s.ID)
				reconciled++
			}
		}
	}

	// 3. 无下载处理 (run_no_download_check) — only query TMDB when actions are configured
	noDLHandled := 0
	if len(cfg.NoDownloadActions) > 0 && (cfg.MovieNoDownloadDays > 0 || cfg.TVNoDownloadDays > 0) {
		for _, s := range subs {
			st := strings.ToUpper(strings.TrimSpace(s.State))
			if (st != "N" && st != "R" && st != "P") || resolveSubscribeMediaType(s) == MediaTypeUnknown {
				continue
			}
			mi, _ := p.api.FetchMediaInfo(ctx, s)
			lastDL := p.findLastDownloadDate(ctx, s)
			dec := evaluateNoDownloadPolicy(s, mi, lastDL, cfg, todayDate(now))
			if dec == nil {
				continue
			}
			switch dec.Action {
			case "pause":
				changed, err := p.pauseSubscribe(ctx, cfg, s, mi, PauseRecord{Reason: PauseReasonNoDownload, Detail: dec.Reason}, false)
				if err != nil || !changed {
					continue
				}
				p.store.ClearTasksForPause(ctx, s.ID)
			case "complete":
				task, hasTask := p.store.GetSubscribeTask(ctx, s.ID)
				alreadyArchived := hasTask && task.NoDownloadArchived
				if !alreadyArchived {
					if err := p.api.ArchiveSubscribeHistory(ctx, s); err != nil {
						// 归档失败时必须保留订阅，避免既丢历史又删订阅。
						p.recordAudit(ctx, "无下载处理", formatSubscribe(s), "完成归档失败", err.Error())
						continue
					}
					sid := strconv.FormatInt(s.ID, 10)
					_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
						t := m[sid]
						t.NoDownloadArchived = true
						m[sid] = t
						return true
					})
				}
				if err := p.api.DeleteSubscribe(ctx, s.ID); err != nil {
					p.recordAudit(ctx, "无下载处理", formatSubscribe(s), "删除失败", err.Error())
					continue
				}
				subCopy := *s
				p.recordSubscribeEventMarker(ctx, SubscribeEventMarker{ID: s.ID, Event: "complete", Sub: &subCopy, At: p.now().Unix()})
				p.triggerWatchWake()
				p.store.ClearTasks(ctx, s.ID)
			case "delete":
				if err := p.api.DeleteSubscribe(ctx, s.ID); err != nil {
					p.recordAudit(ctx, "无下载处理", formatSubscribe(s), "删除失败", err.Error())
					continue
				}
				p.recordSubscribeEventMarker(ctx, SubscribeEventMarker{ID: s.ID, Event: "deleted", At: p.now().Unix()})
				p.triggerWatchWake()
				p.store.ClearTasks(ctx, s.ID)
			}
			noDLHandled++
			p.recordAudit(ctx, "无下载处理", formatSubscribe(s), "标记"+dec.Action, dec.Reason)
			if cfg.Notify {
				p.notifyNoDownload(ctx, s, mi, dec)
			}
		}
	}

	// 4. 暂停订阅低频补搜 (run_paused_probe_check)
	probed := p.runPausedProbeCheck(ctx, cfg)

	// 5. 站点证据采样 (run_site_evidence_scan) — resource.selection 钩子已按订阅实时采样时不再用决策轮次近似覆盖
	siteScanned := 0
	if cfg.SiteTotalProbeEnabled || cfg.SiteCompletionEvidenceEnable {
		for _, s := range subs {
			// resource.selection 钩子只覆盖进入候选评估的订阅；仅跳过近期已由钩子实时采样的订阅。
			if p.isSelectionHookSubRecent(s.ID, now) {
				continue
			}
			task, _ := p.store.GetSubscribeTask(ctx, s.ID)
			if !eligibleSiteEvidenceSubscribe(s, &task) {
				continue
			}
			decSum, _ := p.api.GetSubscribeDecisions(ctx, s.ID)
			var cands []DecisionCandidateBrief
			if decSum != nil {
				for _, r := range decSum.Rounds {
					cands = append(cands, r.Candidates...)
				}
			}
			if len(cands) == 0 {
				continue
			}
			targetTotal := s.TotalEpisode
			if task.LockedTotal > 0 && s.TotalEpisode == task.LockedTotal && task.TMDBEpisodes > 0 {
				targetTotal = task.TMDBEpisodes
			}
			snap := classifySiteCandidates(s, cands, targetTotal, now)
			saveSiteEvidenceSnapshot(ctx, p.store, s, snap)
			siteScanned++
		}
	}

	// 6. 删除记录清理（删除指纹也服务于独立的 skip_deletion / 识别增强拦截，不受下载监控开关限制）
	cleanupExpiredDeletes(ctx, p.store, cfg.DeleteRecordRetentionHours, now)
	// 7. 完成快照清理
	cleanupExpiredSnapshots(ctx, p.store, cfg.VerifyRetentionDays, now)
	// 8. 订阅清理事务快照清理 (36h TTL)
	cleanupExpiredHistorySnapshots(ctx, p.store, now)

	msg := fmt.Sprintf("通用巡检完成：释放待定 %d，对账 %d，无下载处理 %d，补搜排程 %d，站点采样 %d",
		released, reconciled, noDLHandled, probed, siteScanned)
	p.setLastRun(msg)
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 通用巡检完成", map[string]any{
		"released_pending": released, "reconciled": reconciled, "no_download": noDLHandled,
		"probed": probed, "site_scanned": siteScanned, "message": msg,
	})
	return msg, nil
}

func (p *Plugin) executeResetTasks(ctx context.Context, cfg Config) (string, error) {
	// 与定时巡检串行，避免重置 9 个 KV 桶时后台巡检仍在校写任务状态。
	p.runMu.Lock()
	defer p.runMu.Unlock()
	return p.executeResetTasksLocked(ctx, cfg)
}

// executeResetTasksLocked 在 p.runMu 已持有的前提下重置全部任务数据。
func (p *Plugin) executeResetTasksLocked(ctx context.Context, cfg Config) (string, error) {
	p.timers.StopAll()
	pRestored, sRestored := p.restoreOwnedStatesBeforeReset(ctx, cfg)
	resetErr := p.store.ResetAllDomainBuckets(ctx)
	if (pRestored > 0 || sRestored > 0) && cfg.Notify {
		p.notifyMaintenanceReset(ctx, pRestored, sRestored)
	}
	msg := fmt.Sprintf("已重置全部任务数据（恢复待定 %d、恢复自动暂停 %d）", pRestored, sRestored)
	if resetErr != nil {
		p.recordAudit(ctx, "维护", "重置任务数据", "部分失败", resetErr.Error())
		return msg, fmt.Errorf("重置任务数据失败: %w", resetErr)
	}
	p.recordAudit(ctx, "维护", "重置任务数据", "已完成", msg)
	return msg, nil
}

// scheduleInitOneShots 在后台执行 Init 触发的一次性长动作（重置任务/存量回填），不阻塞 Init。
// #569：这些动作与在途巡检/秒级监听共享 p.runMu，且可能产生大量宿主 RPC；在 Init 内同步执行
// 或等待 p.runMu 都可能导致热更新/收敛 Init 超出宿主 30s 预算。始终后台排队，按本次 Init 的
// 配置快照执行；返回的 channel 在动作完成后关闭，供同轮一次性全量巡检等待先后顺序。
func (p *Plugin) scheduleInitOneShots(ctx context.Context, cfg Config, resetTask, backfillNow bool) <-chan struct{} {
	if !resetTask && !backfillNow {
		return nil
	}
	run := func(runCtx context.Context) {
		if resetTask {
			if _, err := p.executeResetTasksLocked(runCtx, cfg); err != nil {
				p.recordAudit(runCtx, "维护", "重置任务数据", "失败", err.Error())
			}
		}
		if backfillNow {
			if _, _, _, _, err := p.runBackfillNowLocked(runCtx, cfg); err != nil {
				p.recordAudit(runCtx, "订阅洗版", "启动触发存量回填", "失败", err.Error())
			}
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		p.runMu.Lock()
		defer p.runMu.Unlock()
		run(bgCtx)
	}()
	return done
}

func (p *Plugin) resetAllPendingAction(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	cfg := p.currentConfig()
	subs, err := p.api.ListAllSubscribes(ctx)
	if err != nil {
		return "", err
	}
	count := 0
	for _, s := range subs {
		if p.hasActivePendingSources(ctx, s.ID) || strings.EqualFold(s.State, "P") || hasPendingNoteTag(s.UserNote) {
			if ok, _ := p.clearAllOwnedPending(ctx, cfg, s, "手动释放全部待定", 0); ok {
				clearObservation(ctx, p.store, s.ID)
				clearReleaseToken(ctx, p.store, s.ID)
				count++
			}
		}
	}
	msg := fmt.Sprintf("已释放 %d 个待定保护订阅", count)
	p.recordAudit(ctx, "维护", "手动释放待定", "已完成", msg)
	return msg, nil
}

func (p *Plugin) buildSummaryPayload(ctx context.Context) map[string]any {
	cfg := p.currentConfig()
	subs := p.store.ReadSubscribes(ctx)
	pendingCnt := 0
	for _, t := range subs {
		if t.State == "P" || len(normalizePendingSources(t)) > 0 {
			pendingCnt++
		}
	}
	torrents := p.store.ReadTorrents(ctx)
	return map[string]any{
		"domains": map[string]any{
			"完结守卫模式": cfg.CompletionGuardMode,
			"待定增强":   cfg.PendingEnhancedEnabled,
			"暂停优化":   cfg.PauseEnhancedEnabled,
			"自动洗版":   cfg.BestVersionType != "no",
			"下载管理":   cfg.DownloadMonitorEnabled,
			"完成后验证":  cfg.VerifyEnabled,
			"站点集数探测": cfg.SiteTotalProbeEnabled,
			"站点完结信号": cfg.SiteCompletionEvidenceEnable,
			"识别增强":   cfg.RecognitionGuardMode,
		},
		"pending_count":      pendingCnt,
		"monitored_torrents": len(torrents),
	}
}

func (p *Plugin) panelStateJSON(ctx context.Context) map[string]any {
	cfg := p.currentConfig()
	summary := p.buildSummaryPayload(ctx)
	enabledCaps := 0
	if domains, ok := summary["domains"].(map[string]any); ok {
		for _, v := range domains {
			switch x := v.(type) {
			case bool:
				if x {
					enabledCaps++
				}
			case string:
				l := strings.ToLower(strings.TrimSpace(x))
				if l != "" && l != "off" && l != "no" && l != "false" && l != "关闭" {
					enabledCaps++
				}
			}
		}
	}
	downloadDirs := []DownloadDirectory{}
	if dirs, err := p.api.DownloadDirectories(ctx); err == nil && len(dirs) > 0 {
		downloadDirs = dirs
	}
	p.mu.RLock()
	lastRun := p.lastRun
	lastSummary := p.lastSummary
	p.mu.RUnlock()

	// hybrid 模式下自定义 iframe 是唯一可见面板，需与 UISchema 对齐暴露待定/暂停清单与最近运行记录，
	// 否则声明式页面里的运维可见信息在自定义前端中不可达。
	subTasks := p.store.ReadSubscribes(ctx)
	blocks := p.store.ReadBlocks(ctx)
	pendingRows := make([]map[string]any, 0)
	pauseRows := make([]map[string]any, 0)
	for sid, t := range subTasks {
		sources := normalizePendingSources(t)
		if t.State == "P" || len(sources) > 0 {
			labels := make([]string, 0, len(sources))
			for k := range sources {
				switch k {
				case PendingSourceJudge:
					labels = append(labels, "剧集待定")
				case PendingSourceGuard:
					labels = append(labels, "完成前观察")
				case PendingSourceDownload:
					labels = append(labels, "下载待定")
				default:
					labels = append(labels, k)
				}
			}
			sort.Strings(labels)
			epDesc := "-"
			if t.LockedTotal > 0 {
				tmdbStr := "未知"
				if t.TMDBEpisodes > 0 {
					tmdbStr = strconv.Itoa(t.TMDBEpisodes)
				} else if t.UnindexedPending {
					tmdbStr = "未收录"
				}
				epDesc = fmt.Sprintf("TMDB %s → 锁 %d", tmdbStr, t.LockedTotal)
			}
			obsInfo := "-"
			if b, ok := blocks[sid]; ok {
				obsInfo = fmt.Sprintf("%s (%s)", b.ObservationKind, formatUnixTime(b.BlockedAt))
			}
			pendingRows = append(pendingRows, map[string]any{
				"sub_id":   sid,
				"title":    formatTaskTitle(t, sid),
				"sources":  strings.Join(labels, " + "),
				"episodes": epDesc,
				"obs":      obsInfo,
				"reason":   nonEmptyOr(t.Reason, "-"),
				"since":    formatUnixTime(t.Since),
			})
		}
		if t.PauseReason != "" {
			probeDesc := "-"
			if t.PausedProbeScheduledRunAt > 0 {
				probeDesc = "计划 " + formatUnixTime(t.PausedProbeScheduledRunAt)
			} else if t.PausedProbeLastScheduledAt > 0 {
				probeDesc = "上次 " + formatUnixTime(t.PausedProbeLastScheduledAt)
			}
			guardDesc := "-"
			if t.PausedProbeResumeGuardUntil > float64(p.now().Unix()) {
				guardDesc = fmt.Sprintf("%s至%s", pauseReasonLabel(t.PausedProbeResumeGuardReason), formatUnixTime(t.PausedProbeResumeGuardUntil))
			}
			pauseRows = append(pauseRows, map[string]any{
				"sub_id": sid,
				"title":  formatTaskTitle(t, sid),
				"reason": pauseReasonLabel(t.PauseReason),
				"detail": nonEmptyOr(t.PauseDetail, "-"),
				"since":  formatUnixTime(t.PauseSince),
				"probe":  probeDesc,
				"guard":  guardDesc,
			})
		}
	}
	sort.Slice(pendingRows, func(i, j int) bool {
		return fmt.Sprint(pendingRows[i]["sub_id"]) > fmt.Sprint(pendingRows[j]["sub_id"])
	})
	sort.Slice(pauseRows, func(i, j int) bool {
		return fmt.Sprint(pauseRows[i]["sub_id"]) > fmt.Sprint(pauseRows[j]["sub_id"])
	})

	historyRows := make([]map[string]any, 0)
	hist := p.store.ReadAuditHistory(ctx)
	for i, item := range hist {
		if i >= 40 {
			break
		}
		historyRows = append(historyRows, map[string]any{
			"time":   item.Time,
			"domain": item.Domain,
			"title":  item.Title,
			"action": item.Action,
			"reason": item.Reason,
		})
	}
	return map[string]any{
		"plugin_id":             pluginID,
		"name":                  pluginName,
		"version":               pluginVersion,
		"config":                cfg.ToMap(),
		"config_warnings":       append([]string{}, cfg.RecognitionConfigWarnings...),
		"download_directories":  downloadDirs,
		"last_run":              lastRun,
		"last_summary":          lastSummary,
		"pending_subscriptions": pendingRows,
		"paused_subscriptions":  pauseRows,
		"history":               historyRows,
		"overview": map[string]any{
			"pending_count":        summary["pending_count"],
			"monitored_torrents":   summary["monitored_torrents"],
			"enabled_capabilities": fmt.Sprintf("%d/9", enabledCaps),
		},
	}
}

// recognitionGuardNeedsRebuild 仅在影响守卫内部缓存的配置变化时重建实例，
// 避免保存无关配置（如通知/周期）时清空二次识别 LRU 缓存与通知限频状态。
func recognitionGuardNeedsRebuild(oldCfg, nextCfg Config) bool {
	return oldCfg.RecognitionGuardCacheMaxsize != nextCfg.RecognitionGuardCacheMaxsize
}

func (p *Plugin) saveConfigMap(ctx context.Context, body map[string]any) error {
	p.mu.RLock()
	oldCfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	// 串行化本插件内的配置保存；CAS 循环内每次基于宿主最新 map 合并本次局部 body，
	// 避免整表覆盖冲掉 UI 未提交字段或外部路径刚修改的配置/未建模键。
	p.configSaveMu.Lock()
	plan, err := p.persistConfigMap(ctx, host, body, oldCfg)
	p.configSaveMu.Unlock()
	if err != nil {
		// Persistence failed: keep memory state consistent with the host snapshot.
		return err
	}
	nextCfg := plan.Next
	resetTask := plan.ResetTask
	backfillNow := plan.BackfillNow
	runOnce := plan.OnlyOnce

	p.mu.Lock()
	p.cfg = nextCfg
	if p.recGuard == nil || recognitionGuardNeedsRebuild(oldCfg, nextCfg) {
		p.recGuard = NewRecognitionGuard(p.api, nextCfg.RecognitionGuardCacheMaxsize)
	}
	p.mu.Unlock()

	if !nextCfg.SiteTotalProbeEnabled {
		clearAllSiteLeases(ctx, p.store)
	}
	if resetTask {
		p.executeResetTasks(ctx, nextCfg)
	}
	if backfillNow {
		if _, _, _, _, err := p.runBackfillNow(ctx, nextCfg); err != nil {
			p.recordAudit(ctx, "订阅洗版", "保存配置触发存量回填", "失败", err.Error())
		}
	}
	p.triggerWatchWake()
	if runOnce && nextCfg.Enabled {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, _ = p.runAllChecks(bgCtx)
		}()
	}
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 配置已保存", map[string]any{
		"enabled": nextCfg.Enabled, "reset_task": resetTask, "backfill_now": backfillNow, "only_once": runOnce,
	})
	return nil
}

func (p *Plugin) setLastRun(summary string) {
	p.mu.Lock()
	p.lastRun = p.now().Format("01-02 15:04:05")
	p.lastSummary = summary
	p.mu.Unlock()
}

// ==================== Action & HTTP Proxy Handlers ====================

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	pluginsdk.LogInfo("SubscribeAssistantEnhanced 动作请求", map[string]any{"action": req.Action, "method": req.Method})
	// 禁用插件时只允许读取状态/配置与探活；所有巡检、回填、重置、切换和清理动作统一拒绝，
	// 避免通过宿主 proxy/action 绕过 enabled 开关执行破坏性操作。
	if req.Action != "/ping" && req.Action != "/state" && req.Action != "/summary" && req.Action != "/config" && !p.currentConfig().Enabled {
		return pluginsdk.Fail("插件已禁用，当前动作不可用")
	}
	switch req.Action {
	case "/ping":
		return pluginsdk.OK(map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case "/summary":
		return pluginsdk.OK(p.buildSummaryPayload(ctx))
	case "/state":
		return pluginsdk.OK(p.panelStateJSON(ctx))
	case "/run":
		msg, err := p.runAllChecks(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/meta-check":
		msg, err := p.runMetaCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/download-check":
		msg, err := p.runDownloadCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/common-check":
		msg, err := p.runCommonCheck(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/best-version-check":
		msg, err := p.runBestVersionJob(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/verify-check":
		msg, err := p.runVerifyJob(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/backfill":
		sc, up, sk, fl, err := p.runBackfillNow(ctx, p.currentConfig())
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		msg := fmt.Sprintf("存量回填完成：扫描 %d、更新 %d、跳过 %d、补写 %d 集", sc, up, sk, fl)
		return pluginsdk.OK(map[string]any{"message": msg, "scanned": sc, "updated": up, "skipped": sk, "filled": fl}, msg)
	case "/reset-pending":
		msg, err := p.resetAllPendingAction(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/reset-tasks":
		msg, err := p.executeResetTasks(ctx, p.currentConfig())
		if err != nil {
			return pluginsdk.Fail(err.Error(), map[string]any{"message": msg})
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/toggle":
		var body struct {
			Keyword string `json:"keyword"`
		}
		_ = req.DecodeJSON(&body)
		msg := p.executeSubscribeToggleCommand(ctx, p.currentConfig(), body.Keyword)
		// Toggle failures are returned as an explicit failed action, not a successful
		// HTTP 200 carrying an error-looking message. This keeps iframe callers and
		// host action clients consistent and prevents false success toasts.
		if isToggleFailureMessage(msg) {
			return pluginsdk.Fail(msg)
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/clear":
		if err := p.store.ClearAuditHistory(ctx); err != nil {
			return pluginsdk.Fail("清空运行记录失败: " + err.Error())
		}
		return pluginsdk.OK(nil, "已清空运行记录")
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			var body map[string]any
			if len(req.Body) == 0 {
				return pluginsdk.Fail("请求体为空")
			}
			if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
				return pluginsdk.Fail("无效 JSON")
			}
			if err := p.saveConfigMap(ctx, body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			msg := "配置已保存并生效"
			if warnings := p.currentConfig().RecognitionConfigWarnings; len(warnings) > 0 {
				msg += "（配置告警：" + strings.Join(warnings, "；") + "）"
			}
			return pluginsdk.OK(p.currentConfig().ToMap(), msg)
		}
		return pluginsdk.OK(p.currentConfig().ToMap())
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		pluginsdk.LogInfo("SubscribeAssistantEnhanced 代理请求", map[string]any{"path": clean, "method": r.Method})
	}
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true, "version": pluginVersion}, "ok")
	case clean == "/summary" && r.Method == http.MethodGet:
		p.writeProxyAction(w, r, "/summary")
	case clean == "/state" && r.Method == http.MethodGet:
		p.writeProxyAction(w, r, "/state")
	case clean == "/config" && r.Method == http.MethodGet:
		p.writeProxyAction(w, r, "/config")
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		p.writeProxyAction(w, r, "/config")
	case r.Method == http.MethodPost && isProxyPostAction(clean):
		p.writeProxyAction(w, r, clean)
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

// isProxyPostAction 列出供 iframe 自定义前端经代理调用的写操作，确保与 HandleAction 能力一致。
func isProxyPostAction(path string) bool {
	switch path {
	case "/run", "/meta-check", "/download-check", "/common-check",
		"/best-version-check", "/verify-check", "/backfill",
		"/reset-pending", "/reset-tasks", "/toggle", "/clear":
		return true
	default:
		return false
	}
}

// writeProxyAction 将代理请求转发到统一动作分发，避免代理路由与宿主动作路由的行为/响应格式分叉。
func (p *Plugin) writeProxyAction(w http.ResponseWriter, r *http.Request, action string) {
	var body []byte
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			webui.WriteErr(w, http.StatusBadRequest, "读取请求体失败")
			return
		}
		body = raw
	}
	resp := p.HandleAction(r.Context(), &pluginsdk.ActionRequest{
		Method: r.Method,
		Action: action,
		Body:   body,
	})
	if resp == nil {
		webui.WriteErr(w, http.StatusInternalServerError, "空响应")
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

func toInt64Any(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
			return i
		}
	}
	return 0
}

func strFromAny(v any) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] exited: %v\n", pluginID, err)
		os.Exit(1)
	}
}
