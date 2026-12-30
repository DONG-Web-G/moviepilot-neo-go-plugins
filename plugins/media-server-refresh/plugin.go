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

// mediaServerSummaryLister 是宿主 #591 ListMediaServers 桥的可选窄接口（能力位 mediaserver.library_media.v1）。
// *pluginsdk.HostClient 实现了该方法；仅实现 hostAPI 的旧测试替身不会触发该路径。
type mediaServerSummaryLister interface {
	ListMediaServers(ctx context.Context) ([]pluginsdk.MediaServerSummary, error)
}

const (
	// serverListCacheTTL 是媒体服概览缓存的有效期。宿主 ListAnnualMediaServers
	// 会为每个已启用 Emby/Jellyfin 额外请求 /Users、为 Plex 请求 /accounts
	// （上游只读本地 settings.MEDIASERVER），因此按短 TTL 复用成功结果。
	serverListCacheTTL = 30 * time.Second
	// serverListRetryBackoff 是媒体服概览读取失败后复用最近缓存、再次重试前的最短间隔。
	serverListRetryBackoff = 10 * time.Second
	// serverListTimeout 是单次媒体服概览读取的超时；超时后仍可用剩余时间执行回退刷新。
	serverListTimeout = 10 * time.Second
	// serverSummaryTimeout 是轻量 ListMediaServers（本地 DB 配置 + 内存客户端清单，无外网请求）的超时。
	serverSummaryTimeout = 5 * time.Second
)

// mediaServerRef 是媒体服概览的最小只读投影：插件只关心名称/类型/启用态，
// 不保留宿主概览附带的用户列表，避免缓存用户信息。
type mediaServerRef struct {
	Name    string
	Type    string
	Enabled bool
}

// refreshMediaItem 对应上游 RefreshMediaItem 的最小桥接视图。
type refreshMediaItem struct {
	Title      string
	Year       string
	MediaType  string
	TargetPath string
}

type refreshPathTarget struct {
	Path      string
	MediaType string
}

// Plugin 实现媒体库服务器刷新：监听 transfer.complete，按上游 v1.3.3 行为
// 仅刷新配置的媒体服务器（mediaservers），支持延迟防抖聚合窗口；
// Emby / Plex 按入库目标路径局部刷新，Jellyfin 对每批聚合触发一次根库刷新。
type Plugin struct {
	mu      sync.RWMutex
	host    hostAPI
	cfg     Config
	stopped bool

	// 上游 1.3.3 延迟防抖聚合状态：每个事件追加 item 并把截止时间顺延为 now+delay；
	// 仅最新一代定时器到期时取出整批 pendingItems 刷新一次（Jellyfin 根库每批一次）。
	debounceTimer *time.Timer
	debounceGen   uint64
	pendingItems  []refreshMediaItem
	afterFunc     func(time.Duration, func()) *time.Timer // 测试可注入；nil 时使用 time.AfterFunc

	// serverListSupported 表示宿主可枚举媒体服清单（stats.annual.v1 或 mediaserver.library_media.v1 任一可用）。
	// 宿主提供了特征列表且两者均不含时直接走已选服务器 by_path 回退，
	// 避免把“能力未装配”误判为“无服务器”；特征列表缺失时仍保守尝试调用。
	serverListSupported bool
	annualListDisabled  bool // InitRequest.HostFeatures 明确不含 stats.annual.v1 时置 true，避免无谓调用 /Users
	serverCache         []mediaServerRef
	serverCacheComplete bool       // 缓存是否已合并 annual（覆盖 Plex 等 ListMediaServers 不返回的实例）
	serverCacheUntil    time.Time  // 缓存新鲜截止时间；失败后表示下次重试时间
	serverListRetryAt   time.Time  // 无缓存且枚举失败后的限频重试时间
	serverListErr       error      // 无缓存枚举失败时在重试窗口内复用的错误
	serverListMu        sync.Mutex // 串行化枚举，合并并发事件对同一份媒体服清单的重复读取
	serverCacheTTL      time.Duration
	serverCacheTimeout  time.Duration
	now                 func() time.Time
}

func NewPlugin() *Plugin {
	return &Plugin{
		cfg:                defaultConfig(),
		pendingItems:       []refreshMediaItem{},
		serverCacheTTL:     serverListCacheTTL,
		serverCacheTimeout: serverListTimeout,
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
		Icon:             pluginIcon,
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
	// Init 幂等收敛：不消费一次性动作、不做宿主 IO/长锁；重 Init 丢弃上一代未到期防抖项，
	// 避免跨代（或账号/下载器重配后）把旧 pending 写入新配置的服务器。
	cfg, err := parseConfig(req.Config)
	if err != nil {
		pluginsdk.LogWarn(logTag+"配置解析失败，使用默认配置", map[string]any{"error": err.Error()})
		cfg = defaultConfig()
	}

	p.mu.Lock()
	if host != nil {
		p.host = host
	}
	p.stopped = false
	if p.debounceTimer != nil {
		p.debounceTimer.Stop()
		p.debounceTimer = nil
	}
	p.debounceGen++
	p.pendingItems = nil
	// 宿主显式给出特征列表时才门控；列表为空/缺失时仍尝试调用，
	// 避免旧宿主或未下发特征的宿主被误判为“无媒体服务器”。
	annualSupported := len(req.HostFeatures) == 0 || req.HasHostFeature(pluginsdk.HostFeatureAnnualStats)
	librarySummarySupported := len(req.HostFeatures) == 0 || req.HasHostFeature(pluginsdk.HostFeatureMediaServerLibraryMedia)
	p.serverListSupported = annualSupported || librarySummarySupported
	p.annualListDisabled = len(req.HostFeatures) > 0 && !annualSupported
	p.serverCache = nil
	p.serverCacheComplete = false
	p.serverCacheUntil = time.Time{}
	p.serverListRetryAt = time.Time{}
	p.serverListErr = nil
	p.cfg = cfg
	p.mu.Unlock()
	return &pluginsdk.InitResponse{OK: true, Enabled: cfg.Enabled}, nil
}

// Stop 对应上游 1.3.3 stop_service：上游把 _end_time 置 0 使等待线程立即结束并刷新
// _pending_items（注释掉 pending_items.clear()），因此这里取消等待并异步提交剩余批次，
// 不阻塞宿主退出；缓存与内存状态同时清理。
func (p *Plugin) Stop(context.Context) error {
	p.mu.Lock()
	p.stopped = true
	if p.debounceTimer != nil {
		p.debounceTimer.Stop()
		p.debounceTimer = nil
	}
	p.debounceGen++
	pending := append([]refreshMediaItem(nil), p.pendingItems...)
	p.pendingItems = nil
	cfg, host := p.cfg, p.host
	p.serverCache = nil
	p.serverCacheComplete = false
	p.serverCacheUntil = time.Time{}
	p.serverListRetryAt = time.Time{}
	p.serverListErr = nil
	p.mu.Unlock()

	if cfg.Enabled && host != nil && len(pending) > 0 {
		go p.refreshBatch(host, cfg, pending)
	}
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
// delay>0 时按上游 1.3.3 debounce_delay 语义把条目加入 pending_items 并把截止时间重置为 now+delay，
// 到期后一次性批量处理；使用进程内异步定时器，避免阻塞宿主事件投递（宿主单次事件投递超时 2s）。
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

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if !cfg.Enabled || host == nil {
		return nil
	}
	if len(cfg.MediaServers) == 0 {
		// 上游 service_infos：_mediaservers 为空直接返回 None（不表示全部服务器）。
		pluginsdk.LogWarn(logTag+"尚未配置媒体服务器，请检查配置", map[string]any{"title": data.Title})
		return nil
	}

	target := refreshTargetPath(data)
	if target == "" {
		pluginsdk.LogWarn(logTag+"transfer.complete 缺少可刷新路径，已跳过", map[string]any{"title": data.Title, "transfer_id": data.TransferID})
		return nil
	}

	// 上游 refresh() 在入队前先检查一次 service_infos：无已连接选中服务器时直接丢弃本次事件。
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Delay > 0 && p.serverListSupportedNow() {
		if servers, lerr := p.mediaServerList(ctx, host); lerr == nil && len(selectedActiveServers(servers, cfg.MediaServers)) == 0 {
			pluginsdk.LogWarn(logTag+"没有已连接的已选媒体服务器，跳过本次刷新", map[string]any{"title": data.Title})
			return nil
		}
	}

	item := refreshMediaItem{
		Title:      data.Title,
		Year:       data.Year,
		MediaType:  data.MediaType,
		TargetPath: target,
	}
	if cfg.Delay > 0 {
		d := time.Duration(cfg.Delay * float64(time.Second))
		pluginsdk.LogInfo(logTag+fmt.Sprintf("延迟 %.1f 秒后刷新媒体库", cfg.Delay), map[string]any{"title": data.Title, "transfer_id": data.TransferID})
		p.enqueueDebounced(d, item)
		return nil
	}
	p.refreshBatch(host, cfg, []refreshMediaItem{item})
	return nil
}

func (p *Plugin) serverListSupportedNow() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.serverListSupported
}

func (p *Plugin) afterFuncOrDefault(d time.Duration, fn func()) *time.Timer {
	if p.afterFunc != nil {
		return p.afterFunc(d, fn)
	}
	return time.AfterFunc(d, fn)
}

// enqueueDebounced 对应上游：append(_pending_items) 后在锁内把 _end_time 顺延为 now+delay。
// 已在防抖中时不重复启动等待循环，只延长截止时间。
func (p *Plugin) enqueueDebounced(d time.Duration, item refreshMediaItem) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	p.pendingItems = append(p.pendingItems, item)
	if p.debounceTimer != nil {
		p.debounceTimer.Stop()
	}
	p.debounceGen++
	gen := p.debounceGen
	p.debounceTimer = p.afterFuncOrDefault(d, func() { p.flushDebounced(gen) })
}

// flushDebounced 仅允许最新一代防抖定时器到期取走 pending_items；旧一代回调直接忽略。
func (p *Plugin) flushDebounced(gen uint64) {
	p.mu.Lock()
	if p.stopped || p.debounceGen != gen {
		p.mu.Unlock()
		return
	}
	items := append([]refreshMediaItem(nil), p.pendingItems...)
	p.pendingItems = nil
	if p.debounceTimer != nil {
		p.debounceTimer.Stop()
		p.debounceTimer = nil
	}
	p.debounceGen++
	cfg, host := p.cfg, p.host
	p.mu.Unlock()

	if cfg.Enabled && host != nil && len(items) > 0 {
		p.refreshBatch(host, cfg, items)
	}
}

func (p *Plugin) reconcileDebounceAfterSave(oldCfg, newCfg Config) {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	if !newCfg.Enabled || len(newCfg.MediaServers) == 0 {
		if p.debounceTimer != nil {
			p.debounceTimer.Stop()
			p.debounceTimer = nil
		}
		p.debounceGen++
		p.pendingItems = nil
		p.mu.Unlock()
		return
	}
	if newCfg.Delay <= 0 {
		// 关闭延迟：立即取走待刷新批次（由调用方异步提交）。
		items := append([]refreshMediaItem(nil), p.pendingItems...)
		if p.debounceTimer != nil {
			p.debounceTimer.Stop()
			p.debounceTimer = nil
		}
		p.debounceGen++
		p.pendingItems = nil
		cfg, host := p.cfg, p.host
		p.mu.Unlock()
		if len(items) > 0 && host != nil {
			go p.refreshBatch(host, cfg, items)
		}
		return
	}
	if len(p.pendingItems) > 0 && (oldCfg.Delay != newCfg.Delay || oldCfg.Enabled != newCfg.Enabled) {
		if p.debounceTimer != nil {
			p.debounceTimer.Stop()
		}
		p.debounceGen++
		gen := p.debounceGen
		d := time.Duration(newCfg.Delay * float64(time.Second))
		p.debounceTimer = p.afterFuncOrDefault(d, func() { p.flushDebounced(gen) })
	}
	p.mu.Unlock()
}

func (p *Plugin) nowTime() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// peekMediaServerCache 读取缓存快照与限频状态。fresh 仅表示缓存仍在有效期内
// （或旧缓存失败后处于重试间隔内）；无缓存失败状态由 retryAt/lastErr 表达。
func (p *Plugin) peekMediaServerCache(now time.Time) (cached []mediaServerRef, fresh bool, retryAt time.Time, lastErr error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	cached = append([]mediaServerRef(nil), p.serverCache...)
	fresh = len(cached) > 0 && now.Before(p.serverCacheUntil)
	return cached, fresh, p.serverListRetryAt, p.serverListErr
}

func (p *Plugin) serverCacheCompleteNow() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.serverCacheComplete
}

func (p *Plugin) isAnnualListDisabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.annualListDisabled
}

// selectedServerNames 读取当前配置的 mediaservers 选择快照。
func (p *Plugin) selectedServerNames() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]string(nil), p.cfg.MediaServers...)
}

// mediaServerList 返回刷新路径的媒体服清单（最小投影，不保留宿主的用户列表）。
func (p *Plugin) mediaServerList(ctx context.Context, host hostAPI) ([]mediaServerRef, error) {
	return p.mediaServerListMode(ctx, host, false)
}

// mediaServerListMode 返回媒体服清单（最小投影）。
// includeAll=true（UI 配置选项）时尽量补齐 ListMediaServers 不返回的 Plex 实例。
//
// 宿主 ListAnnualMediaServers 会为每个已启用 Emby/Jellyfin 请求 /Users、为 Plex
// 请求 /accounts，而上游只读本地 settings.MEDIASERVER；ListMediaServers（#591）只读
// 本地 DB 配置与内存客户端清单、无外部 HTTP 请求，但仅覆盖 Emby/Jellyfin。因此：
//   - 支持 ListMediaServers 时优先使用它（按 Name 供 RefreshMediaServer 匹配，绝不传 ID）；
//   - 仅当所选服务器有未被覆盖的项（如 Plex）或 UI 选项需要全类型列表，且宿主允许 stats.annual.v1 时，
//     才调用 ListAnnualMediaServers 按 Name 合并补充；
//   - ListMediaServers 失败时回退 ListAnnualMediaServers（若可用），否则走统一缓存/重试降级；
//   - 成功且包含可刷新实例（Emby/Jellyfin/Plex）时缓存短 TTL（默认 30s）；
//   - 并发事件通过 serverListMu 合并为一次枚举，后到者复用结果；
//   - 失败/超时：有旧缓存则沿用旧缓存，并在 10s 后重试；无旧缓存则限频返回同一错误，
//     由调用方回退为已选服务器 by_path，绝不把失败当成“无服务器”；
//   - 成功但无任何可刷新实例时不缓存空结果，保证新启用的媒体服下次事件即可被发现。
func (p *Plugin) mediaServerListMode(ctx context.Context, host hostAPI, includeAll bool) ([]mediaServerRef, error) {
	now := p.nowTime()
	cached, fresh, retryAt, lastErr := p.peekMediaServerCache(now)
	if fresh && (!includeAll || p.serverCacheCompleteNow()) {
		return cached, nil
	}
	if len(cached) == 0 && now.Before(retryAt) && lastErr != nil {
		return nil, lastErr
	}

	p.serverListMu.Lock()
	defer p.serverListMu.Unlock()

	// 等锁期间可能已有并发事件完成枚举/失败，重新检查。
	now = p.nowTime()
	cached, fresh, retryAt, lastErr = p.peekMediaServerCache(now)
	if fresh && (!includeAll || p.serverCacheCompleteNow()) {
		return cached, nil
	}
	if len(cached) == 0 && now.Before(retryAt) && lastErr != nil {
		return nil, lastErr
	}

	p.mu.RLock()
	ttl := p.serverCacheTTL
	timeout := p.serverCacheTimeout
	p.mu.RUnlock()
	if ttl <= 0 {
		ttl = serverListCacheTTL
	}
	if timeout <= 0 {
		timeout = serverListTimeout
	}

	listCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if summaryLister, ok := host.(mediaServerSummaryLister); ok {
		sumCtx, sumCancel := context.WithTimeout(listCtx, serverSummaryTimeout)
		summaries, sErr := summaryLister.ListMediaServers(sumCtx)
		sumCancel()
		if sErr == nil {
			refs := make([]mediaServerRef, 0, len(summaries))
			for _, s := range summaries {
				if strings.TrimSpace(s.Name) == "" {
					continue
				}
				refs = append(refs, mediaServerRef{Name: s.Name, Type: s.Type, Enabled: s.Enabled})
			}
			allTypes := false
			needAnnual := includeAll || len(p.missingSelectedActiveServers(refs, p.selectedServerNames())) > 0
			if needAnnual && !p.isAnnualListDisabled() {
				annual, aErr := host.ListAnnualMediaServers(listCtx)
				if aErr == nil {
					refs = mergeAnnualServerRefs(refs, annual)
					allTypes = true
				} else {
					pluginsdk.LogWarn(logTag+"补充 Plex 等媒体服清单失败，沿用 ListMediaServers 结果", map[string]any{"error": aErr.Error()})
				}
			} else if p.isAnnualListDisabled() {
				// 宿主未宣告 stats.annual.v1：无法再补 Plex，视为已尽力获取全部可得类型，避免 UI 反复重试。
				allTypes = true
			}
			finished := p.nowTime()
			p.storeServerListCache(refs, allTypes, finished.Add(ttl), finished)
			return refs, nil
		}
		if p.isAnnualListDisabled() {
			// annual 不可用且轻量清单也失败：直接走缓存/限频降级。
			return p.handleServerListError(cached, sErr, p.nowTime())
		}
		pluginsdk.LogWarn(logTag+"ListMediaServers 读取失败，回退 ListAnnualMediaServers", map[string]any{"error": sErr.Error()})
	}

	overviews, err := host.ListAnnualMediaServers(listCtx)
	finished := p.nowTime()
	if err != nil {
		return p.handleServerListError(cached, err, finished)
	}

	refs := make([]mediaServerRef, 0, len(overviews))
	for _, s := range overviews {
		refs = append(refs, mediaServerRef{Name: s.Name, Type: s.Type, Enabled: s.Enabled})
	}
	p.storeServerListCache(refs, true, finished.Add(ttl), finished)
	return refs, nil
}

func (p *Plugin) storeServerListCache(refs []mediaServerRef, allTypes bool, cacheUntil, finished time.Time) {
	p.mu.Lock()
	if hasRefreshableServer(refs) {
		p.serverCache = refs
		p.serverCacheComplete = allTypes
		p.serverCacheUntil = cacheUntil
	} else {
		p.serverCache = nil
		p.serverCacheComplete = false
		p.serverCacheUntil = time.Time{}
	}
	p.serverListRetryAt = time.Time{}
	p.serverListErr = nil
	p.mu.Unlock()
}

func (p *Plugin) handleServerListError(cached []mediaServerRef, err error, finished time.Time) ([]mediaServerRef, error) {
	p.mu.Lock()
	if len(cached) > 0 {
		// 旧缓存降级为过期但保留；在重试间隔内直接复用，避免反复请求媒体服。
		p.serverCacheUntil = finished.Add(serverListRetryBackoff)
		p.serverListRetryAt = time.Time{}
		p.serverListErr = nil
		p.mu.Unlock()
		pluginsdk.LogWarn(logTag+"读取媒体服务器列表失败，沿用最近一次缓存列表", map[string]any{
			"error": err.Error(), "cached": len(cached),
		})
		return cached, nil
	}
	p.serverListRetryAt = finished.Add(serverListRetryBackoff)
	p.serverListErr = err
	p.mu.Unlock()
	return nil, err
}

// mergeAnnualServerRefs 按 Name 合并 ListAnnualMediaServers 中 ListMediaServers 未覆盖的实例（如 Plex）。
func mergeAnnualServerRefs(base []mediaServerRef, annual []pluginsdk.AnnualMediaServerOverview) []mediaServerRef {
	out := append([]mediaServerRef(nil), base...)
	seen := make(map[string]struct{}, len(out))
	for _, r := range out {
		if n := strings.TrimSpace(r.Name); n != "" {
			seen[n] = struct{}{}
		}
	}
	for _, s := range annual {
		n := strings.TrimSpace(s.Name)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, mediaServerRef{Name: s.Name, Type: s.Type, Enabled: s.Enabled})
	}
	return out
}

// missingSelectedActiveServers 返回所选服务器中未出现在启用且可刷新的 refs 里的名称。
func (p *Plugin) missingSelectedActiveServers(refs []mediaServerRef, selected []string) []string {
	if len(selected) == 0 {
		return nil
	}
	active := selectedActiveServers(refs, selected)
	have := make(map[string]struct{}, len(active))
	for _, s := range active {
		have[strings.TrimSpace(s.Name)] = struct{}{}
	}
	var missing []string
	for _, raw := range selected {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, ok := have[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing
}

func hasRefreshableServer(servers []mediaServerRef) bool {
	for _, server := range servers {
		if !server.Enabled || strings.TrimSpace(server.Name) == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(server.Type)) {
		case "emby", "jellyfin", "plex":
			return true
		}
	}
	return false
}

func selectedActiveServers(servers []mediaServerRef, selected []string) []mediaServerRef {
	if len(selected) == 0 {
		return nil
	}
	want := make(map[string]struct{}, len(selected))
	for _, name := range selected {
		name = strings.TrimSpace(name)
		if name != "" {
			want[name] = struct{}{}
		}
	}
	out := make([]mediaServerRef, 0, len(want))
	for _, server := range servers {
		name := strings.TrimSpace(server.Name)
		if !server.Enabled || name == "" {
			continue
		}
		if _, ok := want[name]; !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(server.Type)) {
		case "emby", "jellyfin", "plex":
			out = append(out, server)
		}
	}
	return out
}

func batchPathTargets(items []refreshMediaItem) []refreshPathTarget {
	out := make([]refreshPathTarget, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		p := strings.TrimSpace(item.TargetPath)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, refreshPathTarget{Path: p, MediaType: item.MediaType})
	}
	return out
}

// refreshSelectedByPathFallback 在宿主未宣告可用媒体服清单能力或枚举失败无缓存时，
// 仍只针对用户显式选中的服务器名按路径刷新（绝不使用 Server="" 波及未选中的服务器）。
func (p *Plugin) refreshSelectedByPathFallback(ctx context.Context, host hostAPI, cfg Config, targets []refreshPathTarget) {
	seen := map[string]struct{}{}
	failures := 0
	for _, rawName := range cfg.MediaServers {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		for _, target := range targets {
			res, rerr := host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
				Server:    name,
				Mode:      pluginsdk.RefreshModeByPath,
				Path:      target.Path,
				MediaType: target.MediaType,
			})
			if !reportRefresh(target.Path, name, "by_path", res, rerr) {
				failures++
			}
		}
	}
	if failures > 0 {
		pluginsdk.LogWarn(logTag+"部分媒体服务器回退刷新失败", map[string]any{"failures": failures})
	}
}

// refreshBatch 复刻上游 1.3.3 防抖批次刷新：
//   - 只遍历 service_infos（已配置 mediaservers 中已启用/已连接的 Emby/Jellyfin/Plex）；
//   - 具备 refresh_library_by_items 的服务（Emby/Plex）：上游按批次传入 items，
//     宿主桥无批量 item 接口，按批内去重后的目标路径逐个提交 by_path；
//   - 仅支持 refresh_root_library 的服务（Jellyfin）：上游对整批只调用一次根库刷新，故每服每批一次 library。
func (p *Plugin) refreshBatch(host hostAPI, cfg Config, items []refreshMediaItem) {
	if host == nil || len(items) == 0 || len(cfg.MediaServers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	targets := batchPathTargets(items)

	p.mu.RLock()
	serverListSupported := p.serverListSupported
	p.mu.RUnlock()
	if !serverListSupported {
		pluginsdk.LogWarn(logTag+"宿主未宣告可用的媒体服清单枚举能力（stats.annual.v1 / mediaserver.library_media.v1），跳过枚举并按已选服务器回退为路径刷新", nil)
		p.refreshSelectedByPathFallback(ctx, host, cfg, targets)
		return
	}

	servers, err := p.mediaServerList(ctx, host)
	if err != nil {
		pluginsdk.LogWarn(logTag+"读取媒体服务器列表失败，按已选服务器回退为路径刷新", map[string]any{"error": err.Error()})
		p.refreshSelectedByPathFallback(ctx, host, cfg, targets)
		return
	}

	active := selectedActiveServers(servers, cfg.MediaServers)
	if len(active) == 0 {
		pluginsdk.LogWarn(logTag+"没有已连接的已选 Emby/Jellyfin/Plex 媒体服务器，跳过刷新", nil)
		return
	}

	failures := 0
	for _, server := range active {
		name := strings.TrimSpace(server.Name)
		serverType := strings.ToLower(strings.TrimSpace(server.Type))
		switch serverType {
		case "emby", "plex":
			for _, target := range targets {
				res, rerr := host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
					Server:    name,
					Mode:      pluginsdk.RefreshModeByPath,
					Path:      target.Path,
					MediaType: target.MediaType,
				})
				if !reportRefresh(target.Path, name, serverType, res, rerr) {
					failures++
				}
			}
		case "jellyfin":
			// 上游 FIXME：Jellyfin 无单条刷新 API，整批仅触发一次根库刷新。
			res, rerr := host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
				Server: name,
				Mode:   pluginsdk.RefreshModeLibrary,
			})
			if !reportRefresh("", name, serverType, res, rerr) {
				failures++
			}
		}
	}
	if failures > 0 {
		pluginsdk.LogWarn(logTag+"部分媒体服务器刷新失败", map[string]any{"failures": failures})
	}
}

func reportRefresh(target, serverName, serverType string, res *pluginsdk.MediaServerRefreshResponse, err error) bool {
	if err != nil {
		pluginsdk.LogWarn(logTag+"媒体库服务器刷新失败", map[string]any{
			"target_path": target, "server": serverName, "server_type": serverType, "error": err.Error(),
		})
		return false
	}
	if res != nil && !res.Success {
		pluginsdk.LogWarn(logTag+"媒体库服务器刷新返回未成功（success=false）", map[string]any{
			"target_path": target, "server": serverName, "server_type": serverType, "message": res.Message,
		})
		return false
	}
	message := ""
	resServer := ""
	mode := ""
	if res != nil {
		message = res.Message
		resServer = res.Server
		mode = res.Mode
	}
	if resServer == "" {
		resServer = serverName
	}
	pluginsdk.LogInfo(logTag+"已提交媒体库服务器刷新", map[string]any{
		"server_type": serverType,
		"server":      resServer, "mode": mode, "message": message, "target_path": target,
	})
	return true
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
	// 合并当前配置，支持部分字段提交（与上游表单提交全量兼容）。
	base := p.configMap()
	for k, v := range raw {
		base[k] = v
	}
	cfg, err := parseConfig(base)
	if err != nil {
		return err
	}
	p.mu.RLock()
	host := p.host
	oldCfg := p.cfg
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
	p.reconcileDebounceAfterSave(oldCfg, cfg)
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
	case "/mediaservers":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("不支持的请求方法")
		}
		return pluginsdk.OK(map[string]any{"servers": p.serverUIOptions(ctx)})
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

// serverUIOptions 获取上游 get_form() VSelect 的可选媒体服务器列表（title/value 均为服务器名）。
// 优先用轻量 ListMediaServers 补充并合并 ListAnnualMediaServers 以覆盖 Plex；枚举失败或宿主不支持任一清单桥时返回空数组，
// 前端保留已保存的选中名称不丢失。
func (p *Plugin) serverUIOptions(ctx context.Context) []pluginsdk.UIOption {
	out := []pluginsdk.UIOption{}
	p.mu.RLock()
	host := p.host
	supported := p.serverListSupported
	p.mu.RUnlock()
	if host == nil || !supported {
		return out
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	servers, err := p.mediaServerListMode(cctx, host, true)
	if err != nil {
		pluginsdk.LogWarn(logTag+"获取媒体服务器选项失败: "+err.Error(), nil)
		return out
	}
	seen := map[string]struct{}{}
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, pluginsdk.UIOption{Label: name, Value: name})
	}
	return out
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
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
							{Key: "mediaservers", Label: "媒体服务器", Type: "multiselect", Default: []string{}, Options: p.serverUIOptions(ctx), ColSpan: 2, Help: "仅刷新所选媒体服务器；未选择时不刷新任何服务器（与上游一致）"},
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
	case clean == "/mediaservers" && r.Method == http.MethodGet:
		writeProxyOK(w, map[string]any{"servers": p.serverUIOptions(r.Context())}, "ok")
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
