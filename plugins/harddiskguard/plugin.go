package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type Plugin struct {
	mu                    sync.RWMutex
	persistMu             sync.Mutex
	configMu              sync.Mutex
	runMu                 sync.Mutex
	host                  hostAPI
	cfg                   Config
	states                map[string]TaskState
	history               []RunSummary
	lastRun               time.Time
	lastScheduled         time.Time
	configBackup          ConfigBackup
	handledHistory        map[int64]bool
	hostCapabilitiesKnown bool
	// stateLoaded 标记本进程是否已成功从宿主 KV 加载过任务状态/历史/配置备份。
	// 热更新/收敛 Init 运行在同一进程内，内存状态可能比 KV 更新（在途长任务结束才 flush），
	// 不能再用 KV 旧快照覆盖；首次加载失败时保持 false 以便宿主重试。
	stateLoaded  bool
	manifestOnce sync.Once
	manifest     pluginsdk.Manifest
}

var _ pluginsdk.Plugin = (*Plugin)(nil)
var _ pluginsdk.UISchemaPlugin = (*Plugin)(nil)
var _ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
var _ pluginsdk.CronPlugin = (*Plugin)(nil)
var _ pluginsdk.HTTPProxyPlugin = (*Plugin)(nil)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: defaultConfig(), states: map[string]TaskState{}, handledHistory: map[int64]bool{},
	}
}

func nowText() string { return time.Now().Format("2006-01-02 15:04:05") }

func (p *Plugin) Manifest() pluginsdk.Manifest {
	p.manifestOnce.Do(func() {
		if m, e := pluginsdk.LoadManifestFile("manifest.yaml"); e == nil && m != nil {
			p.manifest = *m
		} else {
			p.manifest = pluginsdk.Manifest{ID: pluginID, StorageNamespace: pluginID, Name: "硬盘守卫", Version: pluginVersion, Binary: "harddiskguard"}
		}
	})
	return p.manifest
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	return p.initWithHost(ctx, host, req)
}

// initWithHost 不获取 runMu（清理/扫描/移动长动作锁），也不消费 run_once：该一次性开关只在
// saveConfig（/config 动作或 iframe 保存）路径复位并持久化后触发一次运行。Init 唯一可能写回配置的
// 路径是“宿主配置被清空但插件 KV 有备份”的恢复分支（复位 enabled/run_once 后经配置 CAS 写回一次）；
// 宿主随后补发的 config_convergence Init 携带恢复后的配置，只会更新备份并 flush 私有 KV，不再写回，
// 因此收敛轮无需额外 reason 分支，也不会误消费/重复回写。
//
// 状态 KV 每进程只在首次 Init 成功加载一次：热更新/收敛 Init 与在途长任务同进程到达时，
// 内存状态可能已更新而 KV 仍是上一轮快照，重载 KV 会吞掉在途进度；跳过重载后，Init 的 flush 与
// 长任务结束时的 flush 都由 persistMu 串行化并以当时内存快照落盘，不会被旧值覆盖。
func (p *Plugin) initWithHost(ctx context.Context, host hostAPI, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	cfg, err := parseConfigMap(req.Config)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	prevHost, prevCfg := p.host, p.cfg
	prevCapsKnown := p.hostCapabilitiesKnown
	p.host = host
	p.cfg = cfg
	// A new handshake must not inherit the result of a previous capability
	// probe. Otherwise a failed probe can accidentally keep stale granted
	// permissions and make the next validation run less conservative.
	p.hostCapabilitiesKnown = false
	p.mu.Unlock()
	// Validate before load/apply backup: a bad enabled config must never poison
	// the last known-good recovery snapshot.
	if cfg.Enabled {
		if err := p.validateEnabledConfig(ctx, cfg); err != nil {
			return nil, err
		}
	}
	// 状态 KV 每进程只在首次 Init 成功加载一次：热更新/收敛 Init 与在途长任务同进程到达时，
	// 内存状态可能已更新（在途任务结束才 flush）而 KV 仍是上一轮快照，重载 KV 会吞掉在途进度；
	// 跳过重载后，Init 与长任务的 flush 都由 persistMu 串行化并以当时内存快照落盘，不会被旧值覆盖。
	p.mu.RLock()
	stateLoaded := p.stateLoaded
	p.mu.RUnlock()
	if !stateLoaded {
		if !p.loadKV(ctx) {
			// 首次加载失败时不能继续初始化：内存是空/旧状态，随后的 flush 会把
			// 未读到的历史、任务状态和配置备份直接覆盖掉。回滚本次 Init 交由宿主重试。
			p.mu.Lock()
			p.host = prevHost
			p.cfg = prevCfg
			p.hostCapabilitiesKnown = prevCapsKnown
			p.mu.Unlock()
			return nil, fmt.Errorf("读取插件状态失败，已暂停初始化以避免覆盖历史与任务状态，请稍后重试")
		}
		if host != nil {
			p.mu.Lock()
			p.stateLoaded = true
			p.mu.Unlock()
		}
	}
	p.applyConfigOnInit(ctx, cfg)
	p.refreshHostCapabilities(ctx)
	p.mu.RLock()
	finalCfg := p.cfg
	p.mu.RUnlock()
	if finalCfg.Enabled {
		if err := p.validateEnabledConfig(ctx, finalCfg); err != nil {
			// Do not overwrite persisted config/backup on a failed post-restore
			// validation. The host rejects this Init and the next start can retry
			// after directory/permission configuration is fixed.
			return nil, err
		}
	}
	p.flush(ctx)

	p.mu.RLock()
	final := p.cfg
	p.mu.RUnlock()
	return &pluginsdk.InitResponse{OK: true, Enabled: final.Enabled, SidebarNav: p.Manifest().SidebarNav, CronJobs: p.cronJobsFor(final)}, nil
}

func (p *Plugin) validateEnabledConfig(ctx context.Context, cfg Config) error {
	dirs, err := parseDirPairs(cfg.DirPairs)
	if err != nil {
		return err
	}
	if len(dirs) == 0 {
		return fmt.Errorf("启用硬盘守卫前至少配置一条目录对应")
	}
	if p.host == nil {
		return fmt.Errorf("宿主未初始化，无法验证目录白名单")
	}
	// 启用前必须具备宿主受控目录读取能力；真实移动在 run 前再做
	// storage.move.v1 与权限 fail-closed 检查。
	if !p.capabilities(ctx).BrowseDirectories.Supported {
		return fmt.Errorf("宿主未提供目录白名单读取能力或 storage:read 权限，无法安全启用")
	}
	hostDirs, err := p.host.ListDirectories(ctx)
	if err != nil {
		return fmt.Errorf("读取宿主目录配置失败: %w", err)
	}
	var roots []string
	for _, d := range hostDirs {
		if strings.EqualFold(strings.TrimSpace(d.Storage), "local") || strings.TrimSpace(d.Storage) == "" {
			roots = append(roots, d.DownloadPath)
		}
		if strings.EqualFold(strings.TrimSpace(d.LibraryStorage), "local") || strings.TrimSpace(d.LibraryStorage) == "" {
			roots = append(roots, d.LibraryPath)
		}
		roots = append(roots, d.StrmPath)
	}
	// 宿主 storage/list 白名单（Issue #510 对齐 storage/move 后）会合并已启用下载器的
	// 本地根，而这些根不一定出现在 /host/v1/directories。对不在 Directories 内的
	// 路径，以宿主 storage/list 的实际授权结果作为补充判据，避免宿主目录选择器
	// （pickDirectory，configured_roots）允许选择、插件却拒绝保存的不一致。
	browseSupported := p.capabilities(ctx).BrowseDirectories.Supported
	for _, pair := range dirs {
		if anyPathWithin(pair.SeedRoot, roots) && anyPathWithin(pair.UploadRoot, roots) {
			continue
		}
		if browseSupported {
			_, seedErr := p.host.ListStorageFiles(ctx, "local", pair.SeedRoot)
			_, uploadErr := p.host.ListStorageFiles(ctx, "local", pair.UploadRoot)
			if seedErr == nil && uploadErr == nil {
				continue
			}
		}
		return fmt.Errorf("目录对应 %q => %q 不在宿主本地下载/整理/监控根白名单内", pair.SeedRoot, pair.UploadRoot)
	}
	return nil
}

func (p *Plugin) validateConfigForSave(ctx context.Context, cfg Config) error {
	if !cfg.Enabled {
		return nil
	}
	return p.validateEnabledConfig(ctx, cfg)
}

func anyPathWithin(path string, roots []string) bool {
	for _, root := range roots {
		if pathWithinPortable(path, root) {
			return true
		}
	}
	return false
}

func (p *Plugin) Stop(context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.Enabled, p.Manifest().SidebarNav, p.cronJobsFor(p.cfg)
}

func (p *Plugin) cronJobsFor(c Config) []pluginsdk.CronJobSpec {
	if !c.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	return []pluginsdk.CronJobSpec{{ID: jobID, Name: "硬盘守卫保种巡检", Expr: "*/1 * * * *", Action: "/run"}}
}

func (p *Plugin) OnCron(ctx context.Context, id string) error {
	if strings.TrimSpace(id) != jobID {
		return nil
	}
	_, err := p.run(ctx, "scheduled", false)
	return err
}

// applyConfigOnInit 实现上游的“配置备份/恢复”保护：
//   - 当前配置有用户数据 -> 更新备份；
//   - 当前配置为空/被重装清空且有备份 -> 自动恢复（强制保持未启用，避免意外自动运行）；
//   - 备份只写插件自己的 KV，恢复后通过宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）写回插件配置。
func (p *Plugin) applyConfigOnInit(ctx context.Context, cfg Config) {
	if cfg.Meaningful() {
		p.saveConfigBackup(ctx, cfg)
		return
	}
	p.mu.RLock()
	backup := p.configBackup
	p.mu.RUnlock()
	if len(backup.Config) == 0 {
		return
	}
	restored, err := parseConfigMap(backup.Config)
	if err != nil {
		return
	}
	// 自动恢复不启用插件，也不消费 run_once。
	restored.Enabled = false
	restored.RunOnce = false
	p.mu.Lock()
	p.cfg = restored
	p.configBackup.RestoredAt = nowText()
	p.mu.Unlock()
	if h := p.getHost(); h != nil {
		if err := saveConfigPreserving(ctx, h, overlayConfigMap(backup.Config, restored.ToMap())); err != nil {
			pluginsdk.LogWarn("HardDiskGuard 恢复配置写回失败", map[string]any{"error": err.Error()})
		}
	}
	p.flush(ctx)
}

func (p *Plugin) getHost() hostAPI {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.host
}

// loadKV 以事务方式读取全部持久化状态：任一 KV 读取失败都不修改内存并返回 false，
// 由 Init fail-closed，避免用空/旧状态覆盖宿主中仍可恢复的数据。
func (p *Plugin) loadKV(ctx context.Context) bool {
	h := p.getHost()
	if h == nil {
		return true
	}
	var st map[string]TaskState
	stFound, err := h.KVGet(ctx, kvStateKey, &st)
	if err != nil {
		pluginsdk.LogWarn("HardDiskGuard 读取任务状态失败", map[string]any{"error": err.Error()})
		return false
	}
	var clean map[string]TaskState
	if stFound {
		clean = make(map[string]TaskState, len(st))
		for k, v := range st {
			if v.Key == "" {
				v.Key = k
			}
			clean[strings.ToLower(v.Key)] = v
		}
	}
	var hist []RunSummary
	histFound, err := h.KVGet(ctx, kvHistoryKey, &hist)
	if err != nil {
		pluginsdk.LogWarn("HardDiskGuard 读取运行历史失败", map[string]any{"error": err.Error()})
		return false
	}
	if histFound {
		if len(hist) > historyKeepLimit {
			hist = hist[:historyKeepLimit]
		}
	}
	var lr, ls int64
	lrFound, err := h.KVGet(ctx, kvLastRunKey, &lr)
	if err != nil {
		pluginsdk.LogWarn("HardDiskGuard 读取上次运行时间失败", map[string]any{"error": err.Error()})
		return false
	}
	lsFound, err := h.KVGet(ctx, kvLastScheduledKey, &ls)
	if err != nil {
		pluginsdk.LogWarn("HardDiskGuard 读取上次计划时间失败", map[string]any{"error": err.Error()})
		return false
	}
	var backup ConfigBackup
	backupFound, err := h.KVGet(ctx, kvConfigBackupKey, &backup)
	if err != nil {
		pluginsdk.LogWarn("HardDiskGuard 读取配置备份失败", map[string]any{"error": err.Error()})
		return false
	}
	var handled []int64
	handledFound, err := h.KVGet(ctx, kvHandledHistory, &handled)
	if err != nil {
		pluginsdk.LogWarn("HardDiskGuard 读取已处理历史失败", map[string]any{"error": err.Error()})
		return false
	}
	var handledMap map[int64]bool
	if handledFound {
		handledMap = make(map[int64]bool, len(handled))
		for _, id := range handled {
			if id > 0 {
				handledMap[id] = true
			}
		}
	}
	p.mu.Lock()
	if stFound {
		p.states = clean
	}
	if histFound {
		p.history = hist
	}
	if lrFound && lr > 0 {
		p.lastRun = time.Unix(lr, 0)
	}
	if lsFound && ls > 0 {
		p.lastScheduled = time.Unix(ls, 0)
	}
	if backupFound {
		p.configBackup = backup
	}
	if handledFound {
		p.handledHistory = handledMap
	}
	p.mu.Unlock()
	return true
}

func (p *Plugin) saveConfigBackup(ctx context.Context, cfg Config) {
	snapshot := cfg.ToMap()
	snapshot["run_once"] = false
	p.mu.Lock()
	p.configBackup = ConfigBackup{SavedAt: nowText(), Config: snapshot}
	p.mu.Unlock()
	if h := p.getHost(); h != nil {
		_ = h.KVSet(ctx, kvConfigBackupKey, p.configBackupSnapshot())
	}
}

func (p *Plugin) configBackupSnapshot() ConfigBackup {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.configBackup
}

func (p *Plugin) rememberHandled(ids []int64) {
	if len(ids) == 0 {
		return
	}
	p.mu.Lock()
	for _, id := range ids {
		if id > 0 {
			p.handledHistory[id] = true
		}
	}
	// 只保留最近 1000 个已处理 ID，防止 KV 无限增长。map 无顺序，按 ID 倒序保留。
	if len(p.handledHistory) > handledHistoryLimit {
		all := make([]int64, 0, len(p.handledHistory))
		for id := range p.handledHistory {
			all = append(all, id)
		}
		sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
		for _, id := range all[:len(all)-handledHistoryLimit] {
			delete(p.handledHistory, id)
		}
	}
	p.mu.Unlock()
}

func (p *Plugin) flush(ctx context.Context) {
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	h := p.getHost()
	if h == nil {
		return
	}
	p.mu.RLock()
	st := make(map[string]TaskState, len(p.states))
	for k, v := range p.states {
		st[k] = v
	}
	hist := append([]RunSummary(nil), p.history...)
	lr, ls := p.lastRun.Unix(), p.lastScheduled.Unix()
	backup := p.configBackup
	handled := make([]int64, 0, len(p.handledHistory))
	for id, ok := range p.handledHistory {
		if ok {
			handled = append(handled, id)
		}
	}
	p.mu.RUnlock()
	sort.Slice(handled, func(i, j int) bool { return handled[i] < handled[j] })
	if lr < 0 {
		lr = 0
	}
	if ls < 0 {
		ls = 0
	}
	items := []struct {
		key string
		val any
	}{
		{kvStateKey, st}, {kvHistoryKey, hist}, {kvLastRunKey, lr},
		{kvLastScheduledKey, ls}, {kvConfigBackupKey, backup}, {kvHandledHistory, handled},
	}
	// 长移动/联动清理可能恰好耗尽宿主 cron/action ctx 的 10 分钟预算；flush 若沿用已取消的
	// 父 ctx 会导致刚完成的 stageMoved / handledHistory 落盘全部失败，下次运行重复处理。
	// 脱离父取消信号但保留 60s 独立上限，确保已产生的状态变更可靠持久化。
	flushCtx := ctx
	if flushCtx == nil {
		flushCtx = context.Background()
	}
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(flushCtx), 60*time.Second)
	defer cancel()
	var failed []string
	for _, item := range items {
		if err := h.KVSet(flushCtx, item.key, item.val); err != nil {
			failed = append(failed, item.key+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		pluginsdk.LogWarn("HardDiskGuard 状态持久化失败", map[string]any{"errors": strings.Join(failed, "; ")})
	}
}

func (p *Plugin) recordRunFailure(ctx context.Context, sum RunSummary) {
	p.mu.Lock()
	p.lastRun = time.Now()
	p.history = append([]RunSummary{sum}, p.history...)
	if len(p.history) > historyKeepLimit {
		p.history = p.history[:historyKeepLimit]
	}
	p.mu.Unlock()
	p.flush(ctx)
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "/state", "/page", "/status":
		return pluginsdk.OK(p.buildState(ctx))
	case "/config":
		if strings.EqualFold(req.Method, "GET") {
			return pluginsdk.OK(p.cfgMap())
		}
		var m map[string]any
		if err := req.DecodeJSON(&m); err != nil {
			return pluginsdk.Fail("配置格式错误")
		}
		if err := p.saveConfig(ctx, m); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(p.cfgMap(), "配置已保存")
	case "/run":
		s, e := p.run(ctx, "manual", false)
		if e != nil {
			return pluginsdk.Fail(e.Error())
		}
		msg := "检查完成"
		if strings.TrimSpace(s.Message) != "" {
			msg = s.Message
		}
		return pluginsdk.OK(s, msg)
	case "/scan":
		s, e := p.run(ctx, "scan", true)
		if e != nil {
			return pluginsdk.Fail(e.Error())
		}
		msg := "预演完成"
		if strings.TrimSpace(s.Message) != "" {
			msg = s.Message
		}
		return pluginsdk.OK(s, msg)
	case "/clear", "/clear_history":
		p.mu.Lock()
		runs := len(p.history)
		cleared := 0
		for _, h := range p.history {
			for _, rec := range h.Records {
				if rec.Stage == stageMoved {
					cleared++
				}
			}
		}
		p.history = nil
		p.mu.Unlock()
		p.flush(ctx)
		return pluginsdk.OK(map[string]any{"cleared": cleared, "runs": runs, "time": nowText()}, "运行记录已清空")
	case "/meta":
		return pluginsdk.OK(p.metaSnapshot(ctx))
	case "/browse_dirs", "/local-folders":
		method := strings.ToUpper(strings.TrimSpace(req.Method))
		if method != "" && method != http.MethodGet && method != http.MethodPost {
			return pluginsdk.Fail("目录浏览仅支持 GET 或 POST 请求")
		}
		raw := strings.TrimSpace(req.Query["path"])
		if method == http.MethodPost {
			var m map[string]any
			if err := req.DecodeJSON(&m); err != nil {
				return pluginsdk.Fail("参数格式错误")
			}
			if v := strings.TrimSpace(mapString(m, "path", "")); v != "" {
				raw = v
			}
		}
		data, err := p.browseDirectories(ctx, raw)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data)
	case "/cleanup_history":
		var payload map[string]any
		_ = req.DecodeJSON(&payload)
		p.mu.RLock()
		c := p.cfg
		p.mu.RUnlock()
		dry := c.DryRun
		if payload != nil {
			if _, ok := payload["dry_run"]; ok {
				// 对齐上游 handle_api("cleanup_history")：全局预演开启时只能保持预演，
				// 请求体 dry_run=false 不能突破全局安全开关执行真实删除。
				dry = dry || mapBool(payload, "dry_run", true)
			}
		}
		p.runMu.Lock()
		defer p.runMu.Unlock()
		res, err := p.cleanupMovedHistories(ctx, dry)
		p.flush(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error(), res)
		}
		msg := res.Message
		if strings.TrimSpace(msg) == "" {
			msg = "联动清理完成"
		}
		return pluginsdk.OK(res, msg)
	case "/force_cleanup", "/cleanup_force":
		marked := 0
		now := nowText()
		p.mu.Lock()
		for key, st := range p.states {
			if st.Stage == stageMoved && st.Cleanup != "done" {
				st.Cleanup = ""
				st.UpdatedAt = now
				p.states[key] = st
				marked++
			}
		}
		p.mu.Unlock()
		p.flush(ctx)
		return pluginsdk.OK(map[string]any{"marked": marked, "time": now}, fmt.Sprintf("已标记 %d 个待联动清理任务", marked))
	case "/restore_config":
		return p.restoreConfigAction(ctx)
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) restoreConfigAction(ctx context.Context) *pluginsdk.ActionResponse {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	p.mu.RLock()
	backup := p.configBackup
	old := p.cfg
	p.mu.RUnlock()
	if len(backup.Config) == 0 {
		return pluginsdk.OK(map[string]any{"restored": false, "config": old.ToMap()}, "没有可恢复的配置备份")
	}
	restored, err := parseConfigMap(backup.Config)
	if err != nil {
		return pluginsdk.Fail("配置备份无效: " + err.Error())
	}
	restored.Enabled = false
	restored.RunOnce = false
	p.mu.Lock()
	p.cfg = restored
	prevRestoredAt := p.configBackup.RestoredAt
	p.configBackup.RestoredAt = nowText()
	p.mu.Unlock()
	if h := p.getHost(); h != nil {
		// 备份中的扩展键与本次恢复的类型化配置一起经 CAS 叠加到宿主最新配置上。
		if err := saveConfigPreserving(ctx, h, overlayConfigMap(backup.Config, restored.ToMap())); err != nil {
			p.mu.Lock()
			p.cfg = old
			p.configBackup.RestoredAt = prevRestoredAt
			p.mu.Unlock()
			return pluginsdk.Fail("恢复配置失败: " + err.Error())
		}
	}
	p.flush(ctx)
	return pluginsdk.OK(map[string]any{"restored": true, "config": restored.ToMap()}, "配置已从插件备份恢复；为安全起见保持未启用，请确认后手动启用")
}

func (p *Plugin) cfgMap() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.ToMap()
}

// overlayConfigMap 以 base 中的扩展/未知键为基础，再用 overlay 的已知类型化配置覆盖。
// 宿主 PUT /host/v1/config（saveConfigBridge）是整表替换而非键级合并，直接提交 c.ToMap()
// 会静默丢弃备份或旧配置中未被当前插件版本识别的键。
func overlayConfigMap(base, overlay map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

func (p *Plugin) saveConfig(ctx context.Context, m map[string]any) error {
	p.configMu.Lock()
	defer p.configMu.Unlock()

	// 以当前生效配置为底，避免部分字段提交（如只改 enabled）把未提交字段重置回出厂默认值。
	p.mu.RLock()
	baseInput := p.cfg.ToMap()
	p.mu.RUnlock()
	_, hasDirPairs := m["dir_pairs"]
	hasLegacyMapping := m["path_mappings"] != nil || m["seed_paths"] != nil || m["upload_paths"] != nil
	if !hasDirPairs && hasLegacyMapping {
		// 请求显式提交旧版迁移字段时，允许 configDirPairs 走旧字段迁移而不是被当前 dir_pairs 挡住。
		delete(baseInput, "dir_pairs")
	}
	mergedInput := overlayConfigMap(baseInput, m)

	c, err := parseConfigMap(mergedInput)
	if err != nil {
		return err
	}
	runOnce := mapBool(m, "run_once", false)
	c.RunOnce = false
	if err := p.validateConfigForSave(ctx, c); err != nil {
		return err
	}
	p.mu.Lock()
	old := p.cfg
	p.cfg = c
	p.mu.Unlock()
	h := p.getHost()
	if h != nil {
		// 宿主 PUT /host/v1/config 为整表替换，且可能被其它入口并发修改：
		// 经 CAS 把「本次请求携带的键（含扩展键）+ 类型化配置」叠加到宿主最新已存配置上，
		// 既保留 live 中的其它扩展键，也不覆盖并发写入；冲突重试耗尽时回滚内存配置。
		if err := saveConfigPreserving(ctx, h, overlayConfigMap(m, c.ToMap())); err != nil {
			p.mu.Lock()
			p.cfg = old
			p.mu.Unlock()
			return err
		}
	}
	if c.Meaningful() {
		p.saveConfigBackup(ctx, c)
	}
	p.flush(ctx)
	if runOnce {
		go func() {
			runCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			_, _ = p.run(runCtx, "once", true)
		}()
	}
	return nil
}

// buildState 提供上游 page/snapshot 等价的状态快照，供原生 UI 动态表格与诊断使用。
func (p *Plugin) buildState(ctx context.Context) map[string]any {
	caps := p.capabilities(ctx)
	p.mu.RLock()
	c := p.cfg
	states := make([]TaskState, 0, len(p.states))
	for _, st := range p.states {
		states = append(states, st)
	}
	hist := append([]RunSummary(nil), p.history...)
	lastRun := p.lastRun
	lastScheduled := p.lastScheduled
	backup := p.configBackup
	p.mu.RUnlock()

	sort.SliceStable(states, func(i, j int) bool { return states[i].UpdatedAt > states[j].UpdatedAt })
	counts := map[string]int{"waiting": 0, "moved": 0, "skipped": 0, "failed": 0, "dry_run": 0, "tracked": len(states)}
	waiting := make([]map[string]any, 0)
	movedTasks := make([]map[string]any, 0)
	cleanupPending := 0
	sourceRemaining := 0
	for _, st := range states {
		counts[st.Stage]++
		if st.Stage == stageMoved && st.Cleanup != "done" {
			cleanupPending++
		}
		row := map[string]any{
			"name": st.Name, "downloader": st.Downloader, "downloader_name": taskDownloaderLabel(st),
			"stage": st.Stage, "hash": st.Hash, "save_path": st.SavePath,
			"source_path": st.SourcePath, "seed_seconds": st.SeedSeconds,
			"seed_text": formatSeedDuration(st.SeedSeconds), "detail": st.Detail,
			"media_type": st.MediaType, "pair_name": st.PairName,
			"pair_media_type": st.PairMediaType, "added_on": st.AddedOn, "completed_on": st.CompletedOn,
		}
		if st.Stage == stageWaiting {
			waiting = append(waiting, row)
		}
		if st.Stage == stageMoved {
			row["destination"] = st.Destination
			row["cleanup"] = st.Cleanup
			row["source_remaining"] = st.SourceRemaining
			row["source_remaining_text"] = boolLabel(st.SourceRemaining, "是（需人工清理源）", "否")
			row["task_deleted"] = st.TaskDeleted
			row["task_delete_error"] = st.TaskDeleteError
			row["cleanup_error"] = st.CleanupError
			row["parent_text"] = taskParentText(st)
			row["time"] = taskMovedTime(st)
			row["moved_at"] = st.MovedAt
			if st.SourceRemaining {
				sourceRemaining++
			}
			movedTasks = append(movedTasks, row)
		}
	}
	counts["source_remaining"] = sourceRemaining
	sort.SliceStable(waiting, func(i, j int) bool {
		return waiting[i]["seed_seconds"].(float64) > waiting[j]["seed_seconds"].(float64)
	})
	if len(waiting) > 30 {
		waiting = waiting[:30]
	}
	if len(movedTasks) > 30 {
		movedTasks = movedTasks[:30]
	}
	if len(states) > 100 {
		states = states[:100]
	}
	if len(hist) > 30 {
		hist = hist[:30]
	}
	dirs, _ := parseDirPairs(c.DirPairs)
	pairs := make([]map[string]any, 0, len(dirs))
	for _, pair := range dirs {
		pairs = append(pairs, map[string]any{
			"name": pair.Name, "media_type": pair.MediaType,
			"seed_dir": pair.SeedRoot, "upload_dir": pair.UploadRoot,
		})
	}
	lastRunSummary := any(nil)
	if len(hist) > 0 {
		lastRunSummary = hist[0]
	}
	lastRunText := ""
	if !lastRun.IsZero() {
		lastRunText = lastRun.Format("2006-01-02 15:04:05")
	}
	lastScheduledText := ""
	if !lastScheduled.IsZero() {
		lastScheduledText = lastScheduled.Format("2006-01-02 15:04:05")
	}
	backupView := map[string]any{"available": len(backup.Config) > 0}
	if len(backup.Config) > 0 {
		backupView["saved_at"] = backup.SavedAt
		backupView["restored_at"] = backup.RestoredAt
		backupView["config"] = backup.Config
	}
	parentWarnings := emptyParentWarningCount(states)
	overviewRows := []OverviewRow{
		{Label: "等待保种任务", Value: fmt.Sprintf("%d", counts["waiting"])},
		{Label: "已移动到上传目录", Value: fmt.Sprintf("%d", counts["moved"])},
		{Label: "已跟踪任务", Value: fmt.Sprintf("%d", counts["tracked"])},
		{Label: "待联动清理任务", Value: fmt.Sprintf("%d", cleanupPending)},
		{Label: "目标已落位但源残留", Value: fmt.Sprintf("%d", sourceRemaining)},
		{Label: "空源目录清理警告", Value: fmt.Sprintf("%d", parentWarnings)},
		{Label: "上次巡检", Value: lastRunText},
		{Label: "上次计划巡检", Value: lastScheduledText},
		{Label: "真实移动能力", Value: capabilityLabel(caps.StorageMove)},
		{Label: "整理历史联动", Value: capabilityLabel(caps.CleanupHistory)},
		{Label: "移动后删任务", Value: capabilityLabel(caps.DeleteTaskAfterMove)},
		{Label: "媒体类型上下文", Value: capabilityLabel(caps.MediaTypeContext)},
		{Label: "主仪表盘组件", Value: capabilityLabel(caps.DashboardWidgets)},
		{Label: "历史空目录清理", Value: capabilityLabel(caps.LegacyEmptyParents)},
	}
	// 将 RunSummary 的 cleanup 结果里的历史计数拍平，便于原生表格展示。
	flatHistory := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		row := map[string]any{
			"time": h.Time, "trigger": h.Trigger, "dry_run": h.DryRun,
			"scanned": h.Scanned, "waiting": h.Waiting, "moved": h.Moved,
			"skipped": h.Skipped, "failed": h.Failed,
			"tasks_deleted": h.TasksDeleted, "stale_tasks_removed": h.StaleTasksRemoved,
			"source_remaining":   h.SourceRemaining,
			"empty_dirs_removed": h.EmptyDirsRemoved, "parent_warnings": h.ParentWarnings,
			"generation_resets": h.GenerationResets,
			"message":           h.Message,
			"downloader_errors": h.DownloaderErrors,
		}
		if h.Cleanup != nil {
			row["cleanup_deleted"] = h.Cleanup.Deleted
			row["cleanup_failed"] = h.Cleanup.Failed
			row["cleanup_marked"] = h.Cleanup.MarkedDone
		}
		flatHistory = append(flatHistory, row)
	}
	// move_records 是逐任务移动记录（参考统计页“移动记录”），由运行历史里的
	// stage=moved 记录展开；/clear_history 清空运行历史后该列表同步清空，但保留
	// tasks/moved_tasks/cleanup_pending 等跟踪状态，避免丢失待清理标记。
	moveRecords := make([]map[string]any, 0, 16)
	for _, h := range hist {
		if len(moveRecords) >= 50 {
			break
		}
		for _, rec := range h.Records {
			if rec.Stage != stageMoved {
				continue
			}
			moveTime := taskMovedTime(rec)
			if moveTime == "" {
				moveTime = h.Time
			}
			moveRecords = append(moveRecords, map[string]any{
				"time": moveTime, "name": rec.Name, "downloader": rec.Downloader,
				"downloader_name": taskDownloaderLabel(rec), "hash": rec.Hash,
				"source_path": rec.SourcePath, "save_path": rec.SavePath,
				"destination": rec.Destination, "stage": rec.Stage, "detail": rec.Detail,
				"cleanup": rec.Cleanup, "cleanup_error": rec.CleanupError,
				"source_remaining": rec.SourceRemaining, "task_deleted": rec.TaskDeleted,
				"task_delete_error": rec.TaskDeleteError, "parent_text": taskParentText(rec),
				"seed_seconds": rec.SeedSeconds, "moved_at": rec.MovedAt,
				"pair_name": rec.PairName, "pair_media_type": rec.PairMediaType,
				"media_type": rec.MediaType,
			})
			if len(moveRecords) >= 50 {
				break
			}
		}
	}
	snapshot := map[string]any{
		"enabled": c.Enabled, "dry_run": c.DryRun, "notification_enabled": c.NotificationEnabled,
		"dashboard_widget": c.DashboardWidget, "downloaders": append([]string(nil), c.Downloaders...),
		"dir_pairs": pairs, "min_seed_hours": c.MinSeedHours, "check_interval_minutes": c.CheckIntervalMin,
		"cleanup_history_enabled": c.CleanupHistoryEnabled, "cleanup_delete_scope": c.CleanupDeleteScope,
		"delete_task_after_move": c.DeleteTaskAfterMove,
		"cleanup_pending":        cleanupPending,
		"parent_warnings":        parentWarnings,
		"counts":                 counts, "waiting": waiting, "moved_tasks": movedTasks, "move_records": moveRecords, "tasks": states,
		"history": flatHistory, "last_run": lastRunSummary, "last_run_at": lastRunText,
		"last_scheduled_at": lastScheduledText, "server_time": nowText(),
		"config": c.ToMap(), "config_backup": backupView,
		"capabilities": caps, "overview_rows": overviewRows,
	}
	return snapshot
}

func capabilityLabel(s CapabilityStatus) string {
	if s.Supported {
		return "已就绪"
	}
	if strings.TrimSpace(s.Reason) != "" {
		return "不可用：" + s.Reason
	}
	return "待宿主支持"
}

func taskDownloaderLabel(st TaskState) string {
	if d := strings.TrimSpace(st.Downloader); d != "" {
		return d
	}
	if i := strings.IndexByte(st.Key, '|'); i > 0 {
		return st.Key[:i]
	}
	return ""
}

func taskMovedTime(st TaskState) string {
	if t := strings.TrimSpace(st.MovedAt); t != "" {
		return t
	}
	return strings.TrimSpace(st.UpdatedAt)
}

func taskParentText(st TaskState) string {
	parentText := ""
	if st.ParentChecked {
		parentText = "无空目录或无需清理"
		if st.ParentRemoved {
			parentText = "已清理空源目录"
		}
	}
	if strings.TrimSpace(st.ParentWarning) != "" {
		parentText = st.ParentWarning
	}
	return parentText
}

// run 执行一次扫描/移动。触发类型：
//   - scheduled：启用且到检查间隔才执行；
//   - manual：手动“立即检查”，要求启用；
//   - scan/once：显式预演/立即扫描一次，可绕过启用和间隔，但始终 dry-run。
func (p *Plugin) run(ctx context.Context, trigger string, forceDry bool) (RunSummary, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	p.mu.RLock()
	c := p.cfg
	h := p.host
	lastScheduled := p.lastScheduled
	p.mu.RUnlock()
	if h == nil {
		return RunSummary{}, fmt.Errorf("宿主未初始化")
	}
	if trigger == "scheduled" {
		if !c.Enabled {
			return RunSummary{Message: "插件未启用"}, nil
		}
		// 上游预留 10 秒调度容忍，避免宿主每分钟唤醒略早导致多等一个周期。
		interval := time.Duration(c.CheckIntervalMin) * time.Minute
		if !lastScheduled.IsZero() && time.Since(lastScheduled) < interval-10*time.Second {
			return RunSummary{Message: "检查间隔未到"}, nil
		}
	}
	if trigger == "manual" && !c.Enabled {
		return RunSummary{Message: "插件未启用，请先在配置页开启后执行检查（可先用“预演”验证）"}, nil
	}
	dry := c.DryRun || forceDry
	dirs, err := parseDirPairs(c.DirPairs)
	if err != nil {
		return RunSummary{}, err
	}
	caps := p.capabilities(ctx)
	sum := RunSummary{Time: nowText(), Trigger: trigger, DryRun: dry, MinSeedHours: c.MinSeedHours}
	if !c.CleanupHistoryEnabled {
		sum.Cleanup = &CleanupResult{Enabled: false, Supported: caps.CleanupHistory.Supported, Scope: c.CleanupDeleteScope}
	}
	snaps, err := h.ListDownloaders(ctx)
	if err != nil {
		sum.Failed++
		sum.DownloaderErrors = append(sum.DownloaderErrors, "读取全部下载器失败: "+err.Error())
		sum.Message = "读取下载器失败: " + err.Error()
		p.recordRunFailure(ctx, sum)
		return sum, err
	}
	now := time.Now()
	nowUnix := now.Unix()
	readable := map[string]bool{}
	live := map[string]bool{}
	mediaCache := map[string]string{}
	mediaTried := map[string]bool{}
	// scanInterrupted 标记本轮回调上下文被取消/超时中断：部分下载器任务尚未遍历，
	// 不能据此做状态 GC 或自动清理，也不推进 lastScheduled，交由下次巡检继续。
	scanInterrupted := false

downloaderLoop:
	for _, snap := range snaps {
		if ctx.Err() != nil {
			// 外层预算（如 10m cron/action ctx）已耗尽时立即停止，避免用已取消的 ctx
			// 把尚未尝试移动的任务批量误标为 stageFailed。
			scanInterrupted = true
			break
		}
		if !selectedDownloader(c, snap.Name) {
			continue
		}
		dlType := normalizeDownloaderType(snap.Type)
		// 上游 _filter_downloaders 同时接受 qb/tr 简写与缺省 type；非空且非
		// qBittorrent/Transmission 的类型才排除。
		if dlType != "" && dlType != "qbittorrent" && dlType != "transmission" {
			continue
		}
		sum.Downloaders = append(sum.Downloaders, snap.Name)
		if strings.TrimSpace(snap.Error) != "" {
			sum.DownloaderErrors = append(sum.DownloaderErrors, snap.Name+": "+snap.Error)
			sum.Failed++
			continue
		}
		readable[strings.ToLower(snap.Name)] = true
		for _, task := range snap.Torrents {
			if ctx.Err() != nil {
				scanInterrupted = true
				break downloaderLoop
			}
			hash := strings.ToLower(strings.TrimSpace(anyString(task["hash"])))
			if hash == "" {
				continue
			}
			key := taskKey(snap.Name, hash)
			live[strings.ToLower(key)] = true
			sum.Scanned++
			currentAddedOn := addedOn(task)
			p.mu.RLock()
			existing, hasExisting := p.states[key]
			p.mu.RUnlock()
			if hasExisting && existing.AddedOn > 0 && currentAddedOn > 0 && existing.AddedOn != currentAddedOn {
				// 在目录匹配前即处理代际变化：任务被重新添加后即使改存到未映射目录，
				// 也不能继续把旧 moved/等待记录计入跟踪列表与统计。
				p.mu.Lock()
				if cur, ok := p.states[key]; ok && cur.AddedOn == existing.AddedOn {
					delete(p.states, key)
				}
				p.mu.Unlock()
				existing = TaskState{}
				hasExisting = false
				sum.GenerationResets++
			}
			save := portableCleanPath(anyString(task["save_path"]))
			if save == "" {
				continue
			}
			name := anyString(task["name"])
			media := taskMediaType(task)
			completed := isCompleted(task)
			pair := matchPair(dirs, save, media)
			if pair == nil {
				continue
			}
			// Neo 下载器快照本身不含媒体类型；若宿主提供 download.context.v1，按 hash 读取
			// 脱敏下载上下文的 type（电影/电视剧），再按类型重新选择目录行。失败时保持
			// 未知并按上游规则保守放行，不会因为查询失败而误跳过任务。
			if completed && media == "" && caps.MediaTypeContext.Supported && hasTypedPairs(dirs) {
				if !mediaTried[hash] {
					mediaTried[hash] = true
					if ctxResp, ctxErr := h.GetDownloadContext(ctx, hash); ctxErr == nil && ctxResp != nil {
						mediaCache[hash] = normalizeMediaType(ctxResp.Type)
					}
				}
				media = mediaCache[hash]
				if media != "" {
					pair = matchPair(dirs, save, media)
					if pair == nil {
						continue
					}
				}
			}
			if media == "" {
				if inferred := inferMediaTypeFromSavePath(save, dirs); inferred != "" && pair.MediaType != "" && inferred == pair.MediaType {
					media = inferred
				}
			}
			tags := anyStrings(task["tags"])
			if hasExisting && existing.Stage == stageMoved && existing.SourceRemaining {
				// 上游 src_remains 会重试清理源；宿主桥接不允许插件直接删源，改为
				// 只读核对源是否已由外部清走。确认消失后解除 SourceRemaining，
				// 使后续整理历史联动清理与空目录回收能够继续，而不是永久悬挂。
				if present, checked := sourceRemainingPresent(ctx, h, existing.SourcePath); checked && !present {
					existing.SourceRemaining = false
					if existing.Cleanup != "done" {
						existing.Cleanup = ""
					}
					existing.Detail = "源残留已由外部清理，目标此前已落位"
					existing.UpdatedAt = sum.Time
					p.storeState(existing)
				}
			}
			base := existing
			base.Key = key
			base.Name = name
			base.Downloader = snap.Name
			base.Hash = hash
			base.PairName = pair.Name
			base.PairMediaType = pair.MediaType
			base.MediaType = media
			base.SavePath = save
			base.SourcePath = taskSourcePath(task)
			base.SourceRoot = pair.SeedRoot
			base.AddedOn = currentAddedOn
			if base.FirstSeen == 0 {
				base.FirstSeen = nowUnix
			}
			if base.CompletedOn == 0 {
				base.CompletedOn = completedTimestamp(task)
			}
			base.UpdatedAt = sum.Time

			// 媒体类型不匹配：只有已完成且标签允许的任务才记录为 skipped，且绝不覆盖
			// 已 moved 的状态（防止清理/统计丢失）。
			if !mediaTypeAllowed(media, pair.MediaType) {
				if !completed || !tagsAllowed(c, tags) {
					continue
				}
				if hasExisting && existing.Stage == stageMoved {
					continue
				}
				base.Stage = stageSkipped
				base.Detail = fmt.Sprintf("媒体类型不匹配（任务 %s / 行 %s）", mediaOrUnknown(media), pair.MediaType)
				p.storeState(base)
				sum.Skipped++
				sum.Records = append(sum.Records, base)
				continue
			}
			if hasExisting && existing.Stage == stageMoved {
				continue
			}
			if !completed {
				continue
			}
			if !tagsAllowed(c, tags) {
				continue
			}
			seed := resolvedSeedSeconds(task, base.FirstSeen, nowUnix)
			base.SeedSeconds = math.Round(seed*10) / 10
			if seed < float64(c.MinSeedHours)*3600 {
				base.Stage = stageWaiting
				base.Detail = fmt.Sprintf("已保种 %s，等待满 %d 小时", formatSeedDuration(seed), c.MinSeedHours)
				p.storeState(base)
				sum.Waiting++
				continue
			}
			dest, reason := planMove(base.SourcePath, pair.SeedRoot, pair.UploadRoot, save)
			base.Destination = dest
			if reason != "" {
				base.Stage = stageSkipped
				base.Detail = reason
				p.storeState(base)
				sum.Skipped++
				sum.Records = append(sum.Records, base)
				continue
			}
			// TargetPath 设为最终父目录、Name 为单级目标名：既保留保种根下的相对层级，
			// 又符合宿主 storage.move 的“目标父目录 + 单级文件名”契约；缺失父目录由
			// 宿主在通过白名单与符号链接校验后创建。
			moveReq := pluginsdk.StorageMoveRequest{
				Storage: "local",
				Items: []pluginsdk.StorageMoveItem{{
					Path: base.SourcePath, Name: path.Base(dest),
				}},
				TargetPath: path.Dir(dest), SourceRoot: pair.SeedRoot,
				DryRun: false, OnConflict: pluginsdk.StorageMoveConflictSkip,
				CleanupEmptyParents: false,
			}
			if c.CleanupEmptyParents {
				moveReq.CleanupEmptyParents = true
				moveReq.PreserveDirs = []string{pair.SeedRoot, save}
			}
			if dry {
				base.Stage = stageDry
				base.Detail = fmt.Sprintf("预演：已保种 %s，将移动到 %s", formatSeedDuration(seed), dest)
				if caps.StorageMove.Supported {
					// 上游预演会校验源存在性与目标冲突；宿主能力就绪时调用只读 dry_run
					// 做同等预检，但绝不写盘、不创建目录。
					dryReq := moveReq
					dryReq.DryRun = true
					dryRes, dryErr := h.MoveStorage(ctx, dryReq)
					switch {
					case dryErr != nil:
						base.Detail += "；宿主预检失败: " + dryErr.Error()
					case dryRes != nil && dryRes.PlannedCount > 0:
						if pth := firstMovedPath(dryRes, dest); pth != "" {
							base.Destination = pth
						}
						base.Detail += "（宿主 dry_run 校验通过）"
					case dryRes != nil:
						base.Detail += "；宿主预检: " + moveResultDetail(dryRes)
					}
				} else {
					base.Detail += "（宿主受控移动未就绪，仅本地路径预演，未校验源是否真实存在及目标冲突）"
				}
				p.storeState(base)
				sum.Skipped++
				sum.Records = append(sum.Records, base)
				continue
			}
			if !caps.StorageMove.Supported {
				base.Stage = stageFailed
				base.Detail = caps.StorageMove.Reason
				p.storeState(base)
				sum.Failed++
				sum.Records = append(sum.Records, base)
				continue
			}
			res, moveErr := h.MoveStorage(ctx, moveReq)
			switch {
			case moveErr != nil:
				if isMoveSourceMissing(moveErr) {
					base.Stage = stageSkipped
					base.Detail = "本地源文件不存在"
				} else if isMoveConflict(moveErr) {
					base.Stage = stageSkipped
					base.Detail = "目标已存在或发生冲突"
				} else {
					base.Stage = stageFailed
					base.Detail = moveErr.Error()
				}
				sum.SkippedOrFailed(base.Stage)
			case res == nil:
				base.Stage = stageFailed
				base.Detail = "宿主返回空移动结果"
				sum.Failed++
			case res.SourceRemainingCount > 0:
				// 目标已完整落位，仅源文件删除失败（宿主 source_remaining 语义）。
				// 按“已送达”记为 moved，同时明确标记源残留；不降级为失败反复重试，
				// 否则后续会因目标已存在而永远卡在冲突。
				base.Stage = stageMoved
				base.Destination = firstMovedPath(res, dest)
				base.SourceRemaining = true
				base.Detail = "目标已落位但源文件清理失败: " + base.Destination
				if msg := moveFailureDetail(res); strings.TrimSpace(msg) != "" {
					base.Detail += "；" + msg
				}
				base.Cleanup = ""
				base.CleanupError = ""
				base.MovedAt = nowText()
				base.TaskDeleted = false
				base.TaskDeleteError = ""
				sum.Moved++
				sum.SourceRemaining++
				sum.EmptyDirsRemoved += res.CleanedEmptyDirs
				base.ParentChecked, base.ParentRemoved, base.ParentWarning = hostParentCleanup(c, res)
				if base.ParentWarning != "" {
					sum.ParentWarnings++
				}
				if c.DeleteTaskAfterMove {
					ok, msg := p.deleteTaskAfterMoveSafely(ctx, h, snap.Name, hash, base.AddedOn, caps)
					if ok {
						base.TaskDeleted = true
						sum.TasksDeleted++
					} else {
						base.TaskDeleteError = msg
						sum.DeleteFailed++
					}
				}
			case res.MovedCount > 0:
				base.Stage = stageMoved
				base.Destination = firstMovedPath(res, dest)
				base.SourceRemaining = false
				base.Detail = "已移动到 " + base.Destination
				base.Cleanup = ""
				base.CleanupError = ""
				base.MovedAt = nowText()
				base.TaskDeleted = false
				base.TaskDeleteError = ""
				sum.Moved++
				sum.EmptyDirsRemoved += res.CleanedEmptyDirs
				base.ParentChecked, base.ParentRemoved, base.ParentWarning = hostParentCleanup(c, res)
				if base.ParentWarning != "" {
					sum.ParentWarnings++
				}
				if c.DeleteTaskAfterMove {
					ok, msg := p.deleteTaskAfterMoveSafely(ctx, h, snap.Name, hash, base.AddedOn, caps)
					if ok {
						base.TaskDeleted = true
						sum.TasksDeleted++
					} else {
						base.TaskDeleteError = msg
						sum.DeleteFailed++
					}
				}
			case res.ErrorCount > 0:
				base.Detail = moveFailureDetail(res)
				if isMoveSourceMissingText(base.Detail, base.SourcePath) {
					// 源在预检后、复制前被移走/删除时宿主返回 item Error 而非顶层错误，
					// 仍按上游“本地源文件不存在”归为 skipped。
					base.Stage = stageSkipped
					base.Detail = "本地源文件不存在"
					sum.Skipped++
				} else {
					base.Stage = stageFailed
					sum.Failed++
				}
			default:
				base.Stage = stageSkipped
				base.Detail = moveResultDetail(res)
				sum.Skipped++
			}
			p.storeState(base)
			sum.Records = append(sum.Records, base)
		}
	}

	// 自动联动清理：仅真实模式且显式启用；清理失败不会影响本次移动结果，但会记录在
	// RunSummary.Cleanup 中，任务保持 pending 供下次重试。
	if c.CleanupHistoryEnabled && !dry && !scanInterrupted {
		clRes, clErr := p.cleanupMovedHistories(ctx, false)
		clCopy := clRes
		sum.Cleanup = &clCopy
		if clErr != nil {
			sum.Message = strings.TrimSpace(strings.Join([]string{sum.Message, "联动清理异常: " + clErr.Error()}, "；"))
		}
	}
	// 上游会在每次真实巡检后回收此前已移动任务遗留的空文件夹；新移动已由
	// storage.move.cleanup_empty_parents 原生处理，这里只补旧状态（ParentChecked=false）。
	if !dry && !scanInterrupted && c.CleanupEmptyParents {
		legacyRemoved, legacyWarnings := p.cleanupLegacyEmptyParents(ctx, h, c, dirs, caps)
		sum.EmptyDirsRemoved += legacyRemoved
		sum.ParentWarnings += legacyWarnings
	}

	// 清理已从下载器消失的任务状态，仅针对本次完整读取的下载器；扫描被中断时
	// live 只包含已遍历任务，GC 会误删尚未访问任务的状态，因此整轮跳过。
	if !dry && !scanInterrupted && len(readable) > 0 {
		p.mu.Lock()
		sum.StaleTasksRemoved = gcTaskStates(p.states, readable, live)
		p.mu.Unlock()
	}

	if scanInterrupted {
		// 中断轮不标记 scheduled 完成，下一次巡检立即重试；已落盘的移动/等待状态保留。
		sum.Message = strings.TrimSpace(strings.Join([]string{sum.Message, "本次扫描被取消或超时中断，未遍历的任务状态已保留，等待下次巡检继续"}, "；"))
		p.recordRunFailure(ctx, sum)
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		return sum, fmt.Errorf("扫描被中断")
	}

	if len(sum.Records) > 50 {
		sum.Records = sum.Records[:50]
	}
	p.mu.Lock()
	p.lastRun = now
	if trigger == "scheduled" {
		p.lastScheduled = now
	}
	p.history = append([]RunSummary{sum}, p.history...)
	if len(p.history) > historyKeepLimit {
		p.history = p.history[:historyKeepLimit]
	}
	p.mu.Unlock()
	p.flush(ctx)

	if sum.Moved > 0 && c.NotificationEnabled && !dry {
		text := fmt.Sprintf("保种已满，已把 %d 个本地源文件移动到 115 上传目录。", sum.Moved)
		added := 0
		for _, rec := range sum.Records {
			if rec.Stage != stageMoved || added >= 5 {
				continue
			}
			text += "\n• " + rec.Name
			added++
		}
		if sum.Failed > 0 || sum.Skipped > 0 {
			text += fmt.Sprintf("\n本次跳过 %d 个、失败 %d 个，请到硬盘守卫查看详情。", sum.Skipped, sum.Failed)
		}
		if sum.SourceRemaining > 0 {
			text += fmt.Sprintf("\n其中 %d 个目标已落位但源文件残留，请人工清理源文件。", sum.SourceRemaining)
		}
		_, _ = h.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			Source: pluginID, MType: "资源下载", Title: "保种后移动到 115 上传目录", Text: text,
		})
	}
	return sum, nil
}

// SkippedOrFailed 是给 run 内部用的辅助方法，避免在多分支 switch 中重复计数。
func (s *RunSummary) SkippedOrFailed(stage string) {
	if stage == stageSkipped {
		s.Skipped++
	} else {
		s.Failed++
	}
}

func moveFailureDetail(res *pluginsdk.StorageMoveResponse) string {
	if res == nil {
		return "宿主返回空移动结果"
	}
	for _, r := range res.Items {
		if strings.TrimSpace(r.Error) != "" {
			return r.Error
		}
	}
	if strings.TrimSpace(res.Message) != "" {
		return res.Message
	}
	return "移动失败"
}

// moveSkippedOnly 判断宿主移动响应是否只是 on_conflict=skip 下“目标已存在，跳过”：
// 没有任何实际移动/计划、冲突或错误，只存在无 error 的 skipped 条目。
func moveSkippedOnly(res *pluginsdk.StorageMoveResponse) bool {
	if res == nil {
		return false
	}
	if res.MovedCount > 0 || res.SourceRemainingCount > 0 || res.ConflictCount > 0 || res.ErrorCount > 0 || res.PlannedCount > 0 || res.SkippedCount <= 0 {
		return false
	}
	for _, r := range res.Items {
		if strings.TrimSpace(r.Error) != "" {
			return false
		}
	}
	return true
}

// moveResultDetail 返回移动/预演结果详情；宿主仅跳过既有目标时对齐上游「目标已存在，跳过」
// 文案，避免把跳过误报为“移动失败”。
func moveResultDetail(res *pluginsdk.StorageMoveResponse) string {
	detail := moveFailureDetail(res)
	if moveSkippedOnly(res) && strings.TrimSpace(res.Message) == "" {
		return "目标已存在，跳过"
	}
	return detail
}

func isMoveConflict(err error) bool {
	if err == nil {
		return false
	}
	t := strings.ToLower(err.Error())
	return strings.Contains(t, "已存在") || strings.Contains(t, "exists") ||
		strings.Contains(t, "相同") || strings.Contains(t, "conflict") || strings.Contains(t, "冲突")
}

func isMoveSourceMissing(err error) bool {
	if err == nil {
		return false
	}
	if pluginsdk.IsHostStatus(err, http.StatusNotFound) {
		return true
	}
	return isMoveSourceMissingText(err.Error(), "")
}

func isMoveSourceMissingText(raw, sourcePath string) bool {
	text := strings.ToLower(raw)
	if strings.Contains(text, "本地源文件不存在") || strings.Contains(text, "源文件不存在") ||
		strings.Contains(text, "源路径不存在") || (strings.Contains(text, "源路径") && strings.Contains(text, "not found")) {
		return true
	}
	// 宿主 MoveStorage 预检将 Lstat 失败包装为“无法访问源路径: lstat ...: no such file or directory”，
	// 且经桥接返回 403 而非 404；必须识别底层缺失原因，避免把源缺失记成移动失败。
	if strings.Contains(text, "no such file") || strings.Contains(text, "not exist") || strings.Contains(text, "cannot find") {
		if strings.Contains(text, "源路径") || strings.Contains(text, "源文件") ||
			(sourcePath != "" && strings.Contains(text, strings.ToLower(sourcePath))) {
			return true
		}
	}
	return false
}

// sourceRemainingPresent 通过宿主 storage/list 只读核对残留源是否仍在原父目录。
// 第二个返回值为是否获得了确定结论；权限/网络失败保持原标记，绝不误清除。
func sourceRemainingPresent(ctx context.Context, h hostAPI, sourcePath string) (present, checked bool) {
	source := portableCleanPath(sourcePath)
	if h == nil || source == "" {
		return false, false
	}
	parent, baseName := path.Dir(source), path.Base(source)
	entries, err := h.ListStorageFiles(ctx, "local", parent)
	if err != nil {
		if isStoragePathGone(err) {
			return false, true
		}
		return false, false
	}
	for _, entry := range entries {
		if entry.Name == baseName || pathEqualPortable(portableCleanPath(entry.Path), source) {
			return true, true
		}
	}
	return false, true
}

func firstMovedPath(res *pluginsdk.StorageMoveResponse, fallback string) string {
	if res != nil {
		for _, r := range res.Items {
			if (r.Status == pluginsdk.StorageMoveStatusMoved || r.Status == pluginsdk.StorageMoveStatusSourceRemaining || r.Status == pluginsdk.StorageMoveStatusPlanned) &&
				strings.TrimSpace(r.TargetPath) != "" {
				return r.TargetPath
			}
		}
	}
	return fallback
}

func mediaOrUnknown(media string) string {
	if media == "" {
		return "未知"
	}
	return media
}

func (p *Plugin) storeState(s TaskState) {
	p.mu.Lock()
	if p.states == nil {
		p.states = map[string]TaskState{}
	}
	p.states[strings.ToLower(s.Key)] = s
	p.mu.Unlock()
}

func normalizeDownloaderType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "qb", "qbittorrent":
		return "qbittorrent"
	case "tr", "transmission":
		return "transmission"
	default:
		return strings.ToLower(strings.TrimSpace(t))
	}
}

func selectedDownloader(c Config, n string) bool {
	if len(c.Downloaders) == 0 {
		return true
	}
	for _, x := range c.Downloaders {
		if strings.EqualFold(strings.TrimSpace(x), n) {
			return true
		}
	}
	return false
}

func anyString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func anyFloat(v any) float64 {
	if f, ok := parseFloatOK(v); ok {
		return f
	}
	return 0
}

func anyBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	}
	return false
}

func anyStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		o := make([]string, 0, len(x))
		for _, i := range x {
			if s := strings.TrimSpace(anyString(i)); s != "" {
				o = append(o, s)
			}
		}
		return o
	case string:
		return splitTagValues(x)
	}
	return nil
}

func floatPtr(v float64) *float64 { return &v }

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	p.mu.RLock()
	c := p.cfg
	p.mu.RUnlock()
	caps := p.capabilities(ctx)
	mode := "预演"
	if !c.DryRun {
		mode = "真实移动"
	}
	moveLabel := "待宿主支持"
	if caps.StorageMove.Supported {
		moveLabel = "已就绪"
	}
	cleanupLabel := "待宿主支持"
	if caps.CleanupHistory.Supported {
		cleanupLabel = "已就绪（默认关闭）"
	}
	kpis := []pluginsdk.KPICard{
		{ID: "enabled_state", Label: "插件状态", Value: boolLabel(c.Enabled, "已启用", "未启用"), Hint: "保存配置后生效", Tone: toneFor(c.Enabled, "success", "neutral")},
		{ID: "mode", Label: "当前模式", Value: mode, Hint: "默认仅预演；关闭预演且宿主 2.0.0+ 受控移动就绪后才会真实移动", Tone: toneFor(c.DryRun, "warning", "info")},
		{ID: "move_capability", Label: "真实移动能力", Value: moveLabel, Hint: caps.StorageMove.Reason, Tone: toneFor(caps.StorageMove.Supported, "success", "warning")},
		{ID: "cleanup_capability", Label: "整理历史联动", Value: cleanupLabel, Hint: caps.CleanupHistory.Reason, Tone: toneFor(caps.CleanupHistory.Supported, "success", "warning")},
	}
	fields := []pluginsdk.UIFormField{
		{Key: "enabled", Label: "启用硬盘守卫", Type: "boolean", Default: false, Help: "启用后才执行定时巡检；手动“立即检查”也要求已启用"},
		{Key: "dry_run", Label: "仅预演不实际移动", Type: "boolean", Default: true, Help: "建议先预演确认目录映射和路径；默认开启"},
		{Key: "notification_enabled", Label: "移动后发送通知", Type: "boolean", Default: false},
		{Key: "cleanup_empty_parents", Label: "移动后清理空源任务目录", Type: "boolean", Default: true, Help: "对齐上游：仅删除严格为空的任务专属父目录，绝不删除保种根/任务保存目录。新移动由宿主 storage.move 清理，历史遗留目录由受控 storage 列表+非递归删除清理"},
		{Key: "dashboard_widget", Label: "启用主仪表盘组件", Type: "boolean", Default: false, Help: "开启后在宿主主仪表盘显示硬盘守卫组件（等待/已移动/待清理/能力状态与等待列表）；需要宿主支持 ui.dashboard_widgets.v1"},
		{Key: "downloaders", Label: "监控下载器", Type: "multiselect", Default: []string{}, Options: downloaderUIOptions(p), Help: "留空表示监控全部 qBittorrent / Transmission 下载器；宿主未提供枚举时可手动填写名称"},
		{Key: "dir_pairs", Label: "目录对应（保种目录 => 115 上传监控目录）", Type: "textarea", ColSpan: 2, Default: defaultDirPairs, Help: "每行：名称 | movie/tv | 保种目录 => 上传目录；旧格式 名称 | 保种目录 => 上传目录 或 保种目录 => 上传目录 也兼容。目标上传根与保种根都必须位于 Neo 已配置的本地下载/整理/监控目录白名单内；移动会保留相对保种根的层级"},
		{Key: "min_seed_hours", Label: "最短保种时间（小时）", Type: "number", Default: 72, Min: floatPtr(1)},
		{Key: "check_interval_minutes", Label: "检查间隔（分钟）", Type: "number", Default: 30, Min: floatPtr(5), Help: "每分钟唤醒一次，内部按该间隔节流"},
		{Key: "required_tags", Label: "仅处理包含标签（逗号分隔）", Type: "text", Help: "任务必须同时包含全部标签"},
		{Key: "exclude_tags", Label: "排除标签（逗号分隔）", Type: "text"},
		{Key: "cleanup_history_enabled", Label: "移动后联动清理整理历史", Type: "boolean", Default: false, Help: "默认关闭；启用后按下方范围删除已移动任务的本地硬链接整理记录。需要宿主 transfer.history_delete_guard.v1（Neo 1.0.16+）：源文件档不会隐式删种，关联 STRM 需显式删除（高危）"},
		{Key: "cleanup_delete_scope", Label: "整理历史删除范围", Type: "select", Default: "history_media", ColSpan: 2, Options: []pluginsdk.UIOption{
			{Label: "仅整理历史记录（不删除任何文件）", Value: "history", Description: "只删除 transferhistory 记录"},
			{Label: "历史记录 + 入库媒体目标（默认）", Value: "history_media", Description: "删除记录及宿主关联的入库目标文件与 STRM（显式 delete_strm），不删保种源"},
			{Label: "源文件 + 入库目标（不删任务/不删 STRM）", Value: "history_source_media", Description: "删除记录、保种源文件与入库目标；宿主安全契约下不隐式删种，也不删除 STRM"},
			{Label: "源文件 + 入库目标 + STRM 联动", Value: "history_source_media_strm", Description: "删除记录、保种源文件、入库目标与关联 STRM；不隐式删种"},
		}},
		{Key: "delete_task_after_move", Label: "移动完成后删除下载器任务（保留文件）", Type: "boolean", Default: false, ColSpan: 2, Help: "高风险，默认关闭。仅在宿主支持 downloader.delete_guard.v1 且任务 added_on>0 时按代际校验删除（delete_files=false，不删磁盘文件）；校验不通过会拒绝，绝不降级为 hash-only"},
		{Key: "run_once", Label: "保存后立即预演扫描一次", Type: "boolean", Default: false},
	}
	form := pluginsdk.UISection{
		ID: "form", Kind: pluginsdk.SectionKindForm, DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST", Fields: fields,
	}
	capabilityAlert := pluginsdk.UISection{
		ID: "capability_notice", Kind: pluginsdk.SectionKindAlert, Tone: "warning",
		Title:       "宿主能力与安全边界",
		Description: "真实移动由宿主 storage.move.v1 执行（独立高危 storage:move 权限）；目标父目录自动创建并做白名单/符号链接/包含关系二次校验，跨盘使用受控复制校验替换。空源任务目录默认清理：新移动走宿主 cleanup_empty_parents，历史遗留走受控列表+非递归删除。联动清理默认关闭，依赖宿主 transfer.history_delete_guard.v1 安全契约（delete_src 不隐式删种、delete_strm 显式删除）；宿主未宣告该能力位时按删除范围 fail-closed。移动后删任务仅在 added_on 代际校验可用时执行。目标已落位但源清理失败会标记 source_remaining。",
	}
	overview := pluginsdk.UISection{
		ID: "overview_table", Title: "运行概览", Kind: pluginsdk.SectionKindDataTable,
		DataAction: "/state", DataPath: "overview_rows",
		Columns:   []pluginsdk.UITableColumn{{Key: "label", Label: "项目"}, {Key: "value", Label: "当前值"}},
		EmptyText: "暂无状态",
	}
	waitingTable := pluginsdk.UISection{
		ID: "waiting_table", Title: "保种等待中", Kind: pluginsdk.SectionKindDataTable,
		DataAction: "/state", DataPath: "waiting",
		Columns: []pluginsdk.UITableColumn{
			{Key: "name", Label: "任务名"}, {Key: "downloader", Label: "下载器"},
			{Key: "seed_text", Label: "已保种"}, {Key: "save_path", Label: "保存目录"},
		},
		EmptyText: "暂无等待保种的任务",
	}
	overviewActions := pluginsdk.UISection{
		ID: "overview_actions", Kind: pluginsdk.SectionKindActionBar,
		Actions: []pluginsdk.UIActionButton{
			{ID: "cleanup_history", Label: "联动清理整理历史", Variant: "secondary", Action: "/cleanup_history", Method: "POST", RefreshAfter: true,
				ConfirmTitle: "联动清理整理历史", ConfirmMessage: "将按当前删除范围处理已移动任务对应的本地硬链接整理记录。若配置为真实模式且范围包含文件，会删除源/入库媒体/STRM 文件。是否继续？"},
			{ID: "force_cleanup", Label: "重置待清理标记", Variant: "ghost", Action: "/force_cleanup", Method: "POST", RefreshAfter: true,
				ConfirmTitle: "重置待清理标记", ConfirmMessage: "将把未完成的已移动任务重新标记为待联动清理，下次扫描或手动清理会重新匹配。不会立即删除任何记录。"},
		},
	}
	historyTable := pluginsdk.UISection{
		ID: "history_table", Title: "运行记录", Kind: pluginsdk.SectionKindDataTable,
		DataAction: "/state", DataPath: "history",
		Columns: []pluginsdk.UITableColumn{
			{Key: "time", Label: "时间"}, {Key: "trigger", Label: "触发"},
			{Key: "scanned", Label: "扫描", Type: "number"}, {Key: "waiting", Label: "等待", Type: "number"},
			{Key: "moved", Label: "移动", Type: "number"}, {Key: "skipped", Label: "跳过", Type: "number"},
			{Key: "failed", Label: "失败", Type: "number"}, {Key: "tasks_deleted", Label: "删任务", Type: "number"},
			{Key: "source_remaining", Label: "源残留", Type: "number"},
			{Key: "empty_dirs_removed", Label: "空目录", Type: "number"},
			{Key: "generation_resets", Label: "代际重置", Type: "number"},
			{Key: "cleanup_deleted", Label: "清理历史", Type: "number"}, {Key: "message", Label: "说明"},
		},
		EmptyText: "暂无运行记录",
	}
	movedTable := pluginsdk.UISection{
		ID: "moved_table", Title: "已移动到上传目录", Kind: pluginsdk.SectionKindDataTable,
		DataAction: "/state", DataPath: "moved_tasks",
		Columns: []pluginsdk.UITableColumn{
			{Key: "name", Label: "任务名"}, {Key: "downloader", Label: "下载器"},
			{Key: "destination", Label: "已移动到"}, {Key: "cleanup", Label: "联动清理"},
			{Key: "source_remaining_text", Label: "源残留"},
			{Key: "parent_text", Label: "空源目录"},
			{Key: "cleanup_error", Label: "清理告警"},
			{Key: "task_delete_error", Label: "删任务状态"},
		},
		EmptyText: "尚未移动任何任务",
	}
	historyActions := pluginsdk.UISection{
		ID: "history_actions", Kind: pluginsdk.SectionKindActionBar,
		Actions: []pluginsdk.UIActionButton{
			{ID: "clear_history", Label: "清空运行记录", Variant: "ghost", Action: "/clear_history", Method: "POST", RefreshAfter: true,
				ConfirmTitle: "清空运行记录", ConfirmMessage: "仅清空运行历史与本次运行记录，不会删除任务跟踪状态、已移动状态、配置或任何文件。"},
			{ID: "restore_config", Label: "从备份恢复配置", Variant: "secondary", Action: "/restore_config", Method: "POST", RefreshAfter: true,
				ConfirmTitle: "恢复配置备份", ConfirmMessage: "将用插件 KV 中最近一次有效配置备份覆盖当前配置；恢复后保持未启用，请检查后再手动启用。"},
		},
	}
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion, PluginID: pluginID,
		Title: "硬盘守卫", Subtitle: "保种到期后将本地源文件移动到 115 上传监控目录（默认预演）",
		RenderMode: pluginsdk.RenderModeJSONSchema, KPIs: kpis,
		HeaderActions: []pluginsdk.UIActionButton{
			{ID: "run", Label: "立即检查", Variant: "primary", Icon: "play", Action: "/run", Method: "POST", RefreshAfter: true},
			{ID: "scan", Label: "预演", Variant: "secondary", Icon: "eye", Action: "/scan", Method: "POST", RefreshAfter: true},
		},
		Tabs: []pluginsdk.UITab{
			{ID: "overview", Label: "概览", Sections: []pluginsdk.UISection{capabilityAlert, overview, waitingTable, movedTable, overviewActions}},
			{ID: "config", Label: "配置", Sections: []pluginsdk.UISection{form}},
			{ID: "history", Label: "运行记录", Sections: []pluginsdk.UISection{historyTable, historyActions}},
		},
	}, nil
}

func downloaderUIOptions(p *Plugin) []pluginsdk.UIOption {
	h := p.getHost()
	if h == nil {
		return nil
	}
	snaps, err := h.ListDownloaders(context.Background())
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	options := make([]pluginsdk.UIOption, 0, len(snaps))
	for _, snap := range snaps {
		typ := normalizeDownloaderType(snap.Type)
		if typ != "" && typ != "qbittorrent" && typ != "transmission" {
			continue
		}
		name := strings.TrimSpace(snap.Name)
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		options = append(options, pluginsdk.UIOption{Label: name, Value: name, Description: snap.Type})
	}
	return options
}

// metaSnapshot 提供配置页所需的动态元数据（下载器候选）。仅在打开配置页/初始化时
// 调用一次，避免 /state 轮询每次触发宿主 ListDownloaders。读取失败时保持 success
// 并给出 warning，不阻断配置页渲染或保存。
func (p *Plugin) metaSnapshot(ctx context.Context) map[string]any {
	out := map[string]any{
		"plugin_id": pluginID, "version": pluginVersion,
		"downloaders": []map[string]any{}, "downloader_options": []map[string]any{}, "warning": "",
	}
	h := p.getHost()
	if h == nil {
		out["warning"] = "宿主未初始化，无法读取下载器列表"
		return out
	}
	snaps, err := h.ListDownloaders(ctx)
	if err != nil {
		out["warning"] = "读取下载器列表失败: " + err.Error()
		return out
	}
	seen := map[string]bool{}
	downloaders := make([]map[string]any, 0, len(snaps))
	options := make([]map[string]any, 0, len(snaps))
	for _, snap := range snaps {
		typ := normalizeDownloaderType(snap.Type)
		if typ != "" && typ != "qbittorrent" && typ != "transmission" {
			continue
		}
		name := strings.TrimSpace(snap.Name)
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		downloaders = append(downloaders, map[string]any{"name": name, "type": typ})
		options = append(options, map[string]any{"label": name, "value": name, "description": typ})
	}
	out["downloaders"] = downloaders
	out["downloader_options"] = options
	return out
}

func boolLabel(v bool, yes, no string) string {
	if v {
		return yes
	}
	return no
}

func toneFor(v bool, yes, no string) string {
	if v {
		return yes
	}
	return no
}
