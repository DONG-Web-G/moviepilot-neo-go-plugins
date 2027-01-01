package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/bencode"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/webui"
)

const (
	pluginVersion     = "1.0.51"
	kvHistoryKey      = "history"
	kvPendingRemovals = "pending_removals"
	kvHashAliases     = "hash_aliases"
	maxHistory        = 350
	maxHashAliases    = 4096
	maxTorrentBytes   = 10 << 20
	cronExprCheck     = "*/2 * * * *"
	maxPendingWaits   = 60
	maxPendingMissing = 2
	// 目标下载器快照连续读取失败/源任务连续删除失败达到上限后停止跟踪并记录，避免条目永久滞留队列。
	maxPendingReadErrors  = 20
	maxPendingDeleteFails = 20
)

// errSameDownloader 标记配置校验错误，代理层据此返回 400 而非 500。
var errSameDownloader = errors.New("源下载器与目标下载器不能是同一实例")

type Config struct {
	Enabled            bool   `json:"enabled"`
	Notify             bool   `json:"notify"`
	OnlyOnce           bool   `json:"onlyonce"`
	Cron               string `json:"cron"`
	FromDownloader     string `json:"from_downloader"`
	ToDownloader       string `json:"to_downloader"`
	FromType           string `json:"from_type"` // legacy fallback
	ToType             string `json:"to_type"`   // legacy fallback
	FromHost           string `json:"from_host"` // legacy fallback
	ToHost             string `json:"to_host"`   // legacy fallback
	FromUser           string `json:"from_user"` // legacy fallback
	FromPass           string `json:"from_pass"` // legacy fallback
	ToUser             string `json:"to_user"`   // legacy fallback
	ToPass             string `json:"to_pass"`   // legacy fallback
	FromTorrentPath    string `json:"fromtorrentpath"`
	FromPath           string `json:"frompath"`
	ToPath             string `json:"topath"`
	IncludeLabels      string `json:"includelabels"`
	IncludeCategory    string `json:"includecategory"`
	NoLabels           string `json:"nolabels"`
	TransferEmptyLabel bool   `json:"transferemptylabel"`
	AddTorrentTags     string `json:"add_torrent_tags"`
	AutoStart          bool   `json:"autostart"`
	SkipVerify         bool   `json:"skipverify"`
	DeleteSource       bool   `json:"deletesource"`
	DeleteDuplicate    bool   `json:"deleteduplicate"`
	RemainOldCat       bool   `json:"remainoldcat"`
	RemainOldTag       bool   `json:"remainoldtag"`
	NoPaths            string `json:"nopaths"`
}

type pendingRemoval struct {
	// Schema=1 为旧版仅删源记录（无 DeleteSource 字段）；Schema=2 起显式记录 AutoStart/DeleteSource，
	// 并跟踪等待次数与目标连续缺失次数，以对齐 V3 check_queue 的 waiting/missing/attention 语义。
	Schema            int    `json:"schema,omitempty"`
	Hash              string `json:"hash"`                      // 源下载器 hash（用于删除源任务与 source 去重）
	SourceAddedOn     int64  `json:"source_added_on,omitempty"` // 源任务代际；缺失时禁止 hash-only 删源
	GenerationUnknown bool   `json:"generation_unknown,omitempty"`
	TargetHash        string `json:"target_hash,omitempty"` // 宿主回执的目标下载器实际索引 hash；空时回退 Hash
	Name              string `json:"name"`
	SourceDownloader  string `json:"source_downloader"`
	TargetDownloader  string `json:"target_downloader"`
	AutoStart         bool   `json:"auto_start"`
	DeleteSource      bool   `json:"delete_source"`
	CreatedAt         string `json:"created_at"`
	Waits             int    `json:"waits,omitempty"`
	MissingChecks     int    `json:"missing_checks,omitempty"`
	ReadErrors        int    `json:"read_errors,omitempty"`
	DeleteFails       int    `json:"delete_fails,omitempty"`
}

type HistoryItem struct {
	Time   string `json:"time"`
	Name   string `json:"name"`
	Hash   string `json:"hash"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// hashAlias 记录同一内容在不同下载器中的 hash 映射（如 qB 5.x Hybrid 主 hash 为 v2 truncated，
// Transmission/rTorrent 为 v1）。键为 "<sourceHash>|<lower(目标下载器名)>"。
type hashAlias struct {
	TargetHash string `json:"target_hash"`
	UpdatedAt  int64  `json:"updated_at,omitempty"`
}

type Plugin struct {
	mu               sync.RWMutex
	runMu            sync.Mutex
	saveMu           sync.Mutex
	ioMu             sync.Mutex
	host             *pluginsdk.HostClient
	cfg              Config
	history          []HistoryItem
	historyDirty     bool
	lastRun          string
	pendingRemovals  map[string]pendingRemoval
	pendingDirty     bool
	pendingVersion   uint64 // 内存待跟踪队列变更序号，用于防止 Init 写回旧快照清掉并发脏标记
	hashAliases      map[string]hashAlias
	aliasesDirty     bool
	partialSkipNoted map[string]string // 已记录过「部分勾选跳过」的 hash -> 未勾选/总文件数指纹，避免每轮重复刷历史
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		pendingRemovals:  map[string]pendingRemoval{},
		hashAliases:      map[string]hashAlias{},
		partialSkipNoted: map[string]string{},
		cfg: Config{
			Enabled:            false,
			Notify:             false,
			Cron:               "0 2 * * *",
			FromType:           "qbittorrent",
			ToType:             "transmission",
			FromTorrentPath:    "/BT_backup",
			IncludeLabels:      "",
			NoLabels:           "MOVIEPILOT",
			TransferEmptyLabel: false,
			AddTorrentTags:     "转移做种",
			AutoStart:          false,
			SkipVerify:         false,
			DeleteSource:       false,
			DeleteDuplicate:    false,
		},
	}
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
		ID:               "TorrentTransfer",
		StorageNamespace: "TorrentTransfer",
		Name:             "自动转移做种",
		Version:          pluginVersion,
		Binary:           "torrenttransfer",
	}
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	p.cfg.OnlyOnce = webui.AsBool(m, "onlyonce", p.cfg.OnlyOnce)
	// 上游 1.10.5 使用 fromdownloader/todownloader；Neo 保留 from_downloader/to_downloader 并兼容两者。
	// 同时存在时以规范（Neo）键为准，避免仅提交单键的局部保存被旧别名覆盖。
	fromDLKey, toDLKey := "from_downloader", "to_downloader"
	if _, ok := m[fromDLKey]; !ok {
		if _, aliasOK := m["fromdownloader"]; aliasOK {
			fromDLKey = "fromdownloader"
		}
	}
	if _, ok := m[toDLKey]; !ok {
		if _, aliasOK := m["todownloader"]; aliasOK {
			toDLKey = "todownloader"
		}
	}
	p.cfg.FromDownloader = strings.TrimSpace(webui.AsString(m, fromDLKey, p.cfg.FromDownloader))
	p.cfg.ToDownloader = strings.TrimSpace(webui.AsString(m, toDLKey, p.cfg.ToDownloader))
	if _, ok := m["cron"]; ok {
		// 显式清空执行周期允许暂停定时转移（cronJobsLocked 对该 job 返回空 Expr，宿主跳过解析与调度）。
		// 非空时必须为 5 段标准 cron，否则宿主解析失败会静默不调度，这里保留原值避免定时任务意外失效。
		if v := strings.TrimSpace(webui.AsString(m, "cron", "")); v == "" || isValidCronExpr(v) {
			p.cfg.Cron = v
		}
	}
	if v := strings.TrimSpace(webui.AsString(m, "from_type", "")); v != "" {
		p.cfg.FromType = v
	}
	p.cfg.FromHost = strings.TrimSpace(webui.AsString(m, "from_host", p.cfg.FromHost))
	p.cfg.FromUser = strings.TrimSpace(webui.AsString(m, "from_user", p.cfg.FromUser))
	p.cfg.FromPass = strings.TrimSpace(webui.AsString(m, "from_pass", p.cfg.FromPass))
	if v := strings.TrimSpace(webui.AsString(m, "to_type", "")); v != "" {
		p.cfg.ToType = v
	}
	p.cfg.ToHost = strings.TrimSpace(webui.AsString(m, "to_host", p.cfg.ToHost))
	p.cfg.ToUser = strings.TrimSpace(webui.AsString(m, "to_user", p.cfg.ToUser))
	p.cfg.ToPass = strings.TrimSpace(webui.AsString(m, "to_pass", p.cfg.ToPass))
	if _, ok := m["fromtorrentpath"]; ok {
		// 显式携带时允许清空；直连读取原种前会校验路径非空并给出明确错误，避免拼出工作目录相对路径。
		p.cfg.FromTorrentPath = strings.TrimSpace(webui.AsString(m, "fromtorrentpath", ""))
	}
	p.cfg.FromPath = strings.TrimSpace(webui.AsString(m, "frompath", p.cfg.FromPath))
	p.cfg.ToPath = strings.TrimSpace(webui.AsString(m, "topath", p.cfg.ToPath))
	p.cfg.IncludeLabels = strings.TrimSpace(webui.AsString(m, "includelabels", p.cfg.IncludeLabels))
	p.cfg.IncludeCategory = strings.TrimSpace(webui.AsString(m, "includecategory", p.cfg.IncludeCategory))
	p.cfg.NoLabels = strings.TrimSpace(webui.AsString(m, "nolabels", p.cfg.NoLabels))
	p.cfg.TransferEmptyLabel = webui.AsBool(m, "transferemptylabel", p.cfg.TransferEmptyLabel)
	p.cfg.AddTorrentTags = strings.TrimSpace(webui.AsString(m, "add_torrent_tags", p.cfg.AddTorrentTags))
	p.cfg.AutoStart = webui.AsBool(m, "autostart", p.cfg.AutoStart)
	p.cfg.SkipVerify = webui.AsBool(m, "skipverify", p.cfg.SkipVerify)
	p.cfg.DeleteSource = webui.AsBool(m, "deletesource", p.cfg.DeleteSource)
	p.cfg.DeleteDuplicate = webui.AsBool(m, "deleteduplicate", p.cfg.DeleteDuplicate)
	p.cfg.RemainOldCat = webui.AsBool(m, "remainoldcat", p.cfg.RemainOldCat)
	p.cfg.RemainOldTag = webui.AsBool(m, "remainoldtag", p.cfg.RemainOldTag)
	p.cfg.NoPaths = strings.TrimSpace(webui.AsString(m, "nopaths", p.cfg.NoPaths))
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":            p.cfg.Enabled,
		"notify":             p.cfg.Notify,
		"onlyonce":           p.cfg.OnlyOnce,
		"cron":               p.cfg.Cron,
		"from_downloader":    p.cfg.FromDownloader,
		"to_downloader":      p.cfg.ToDownloader,
		"fromdownloader":     p.cfg.FromDownloader,
		"todownloader":       p.cfg.ToDownloader,
		"from_type":          p.cfg.FromType,
		"from_host":          p.cfg.FromHost,
		"from_user":          p.cfg.FromUser,
		"from_pass":          p.cfg.FromPass,
		"to_type":            p.cfg.ToType,
		"to_host":            p.cfg.ToHost,
		"to_user":            p.cfg.ToUser,
		"to_pass":            p.cfg.ToPass,
		"fromtorrentpath":    p.cfg.FromTorrentPath,
		"frompath":           p.cfg.FromPath,
		"topath":             p.cfg.ToPath,
		"includelabels":      p.cfg.IncludeLabels,
		"includecategory":    p.cfg.IncludeCategory,
		"nolabels":           p.cfg.NoLabels,
		"transferemptylabel": p.cfg.TransferEmptyLabel,
		"add_torrent_tags":   p.cfg.AddTorrentTags,
		"autostart":          p.cfg.AutoStart,
		"skipverify":         p.cfg.SkipVerify,
		"deletesource":       p.cfg.DeleteSource,
		"deleteduplicate":    p.cfg.DeleteDuplicate,
		"remainoldcat":       p.cfg.RemainOldCat,
		"remainoldtag":       p.cfg.RemainOldTag,
		"nopaths":            p.cfg.NoPaths,
	}
}

// publicConfigMapLocked 返回给 iframe/动作响应的配置副本：隐藏旧版直连下载器密码，
// 前端不编辑这些键，保存时 applyConfigMap 会保留原值。
func (p *Plugin) publicConfigMapLocked() map[string]any {
	m := p.configMapLocked()
	// 旧版直连下载器凭据（含 from_host/to_host URL 内嵌的用户名密码）一律不下发前端；
	// 前端不编辑这些键，保存时 applyConfigMap 会保留原值。
	for _, k := range []string{"from_pass", "to_pass", "from_user", "to_user", "from_host", "to_host"} {
		delete(m, k)
	}
	return m
}

// isValidCronExpr 校验 5 段标准 Vixie cron（分 时 日 月 周）。
// 宿主 v1.0.17 起统一使用 pluginsdk.ValidateCronExpr（支持 jan..dec / sun..sat 英文缩写、
// 0/7=周日、严格步长 1..字段跨度、禁止名称与数字混用）；插件直接复用同一校验器，
// 避免保存宿主无法调度或与宿主语义不一致的表达式。
func isValidCronExpr(expr string) bool {
	return pluginsdk.ValidateCronExpr(expr) == nil
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	// Neo v1.0.15 起 CronJobs 为三态语义（字段无 omitempty）：nil=保留宿主现有动态 cron，
	// 非 nil 空切片=显式清空全部动态 cron，非空切片=完整替换。禁用时返回空切片即可清空旧 cron，
	// 启用时只返回当前真正需要调度的 job（主周期清空时仅保留队列校验 job）。
	if !p.cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	jobs := make([]pluginsdk.CronJobSpec, 0, 2)
	if cronExpr := strings.TrimSpace(p.cfg.Cron); cronExpr != "" {
		jobs = append(jobs, pluginsdk.CronJobSpec{ID: "TorrentTransferJob", Name: "定时转移做种任务", Expr: cronExpr, Action: "/run"})
	}
	jobs = append(jobs, pluginsdk.CronJobSpec{ID: "TorrentTransferCheckJob", Name: "转移队列校验检查", Expr: cronExprCheck, Action: "/recheck"})
	return jobs
}

// kvGetWithRetry 读取启动态 KV：对瞬时错误重试 3 次，仍失败时返回 loaded=false 保留内存现状，
// 避免启动期网络/宿主波动导致历史与待跟踪队列被当成空值后续覆盖写。
func kvGetWithRetry(ctx context.Context, host *pluginsdk.HostClient, key string, dst any) (found bool, loaded bool) {
	for attempt := 0; attempt < 3; attempt++ {
		found, err := host.KVGet(ctx, key, dst)
		if err == nil {
			return found, true
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return false, false
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	return false, false
}

// hostCallDeadline 仅在调用方 ctx 未设置 Deadline 时补充兜底超时，避免 SDK 常规 RPC 默认 35s
// 上限截断多下载器串行快照等较长操作；cron（10min）等显式上下文预算保持不变。
func hostCallDeadline(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

// Init 实现宿主初始化契约：只做配置应用、KV 回填、一次性开关消费与运行态计算，不获取 runMu
// （在途转移/队列校验的长动作锁）。一次性运行经 runOnceAsync 在后台调用 runTransfer 并排队获取
// runMu，因此长任务执行期间到达的热更新/收敛 Init 可快速返回（宿主固定 30s 预算）。
func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
	// #563：config_convergence 轮只应用最新配置并计算运行态，跳过 onlyonce
	// 消费/ConfigSave/异步启动，避免宿主补发收敛 Init 时重复运行或重复回写；其余非收敛轮次按原语义消费。
	onlyOnce := false
	if strings.TrimSpace(req.Reason) != pluginsdk.InitReasonConfigConvergence {
		// 保存 onlyonce=true 后若在运行完成前重启会留下持久化 true；
		// 启动/保存时消费一次并立即写回 false，再异步触发一次运行，避免开关永久卡住。
		onlyOnce = p.cfg.OnlyOnce
		if onlyOnce {
			p.cfg.OnlyOnce = false
		}
	}
	crons := p.cronJobsLocked()
	cfgMap := p.configMapLocked()
	p.mu.Unlock()
	if host != nil {
		if onlyOnce {
			if err := persistConfigPatch(ctx, host, map[string]any{"onlyonce": false}, cfgMap); err != nil {
				p.mu.Lock()
				p.cfg.OnlyOnce = true
				p.mu.Unlock()
				return nil, fmt.Errorf("消费立即运行开关失败: %w", err)
			}
		}
		var saved []HistoryItem
		if found, loaded := kvGetWithRetry(ctx, host, kvHistoryKey, &saved); loaded {
			if len(saved) > maxHistory {
				saved = saved[:maxHistory]
			}
			p.mu.Lock()
			// 宿主 ConfigSave 热重载会重新派发 Init：内存中尚未落盘的新记录优先，仅首次启动时用 KV 回填。
			if len(p.history) == 0 && !p.historyDirty && found {
				p.history = saved
			}
			p.mu.Unlock()
		}
		var pending map[string]pendingRemoval
		if found, loaded := kvGetWithRetry(ctx, host, kvPendingRemovals, &pending); loaded && found && pending != nil {
			normalized := make(map[string]pendingRemoval, len(pending))
			migrated := false
			for k, pr := range pending {
				pr.Hash = strings.ToLower(strings.TrimSpace(pr.Hash))
				pr.TargetHash = strings.ToLower(strings.TrimSpace(pr.TargetHash))
				if pr.TargetHash != "" && !validTorrentHash(pr.TargetHash) {
					pr.TargetHash = ""
				}
				pr.SourceDownloader = strings.TrimSpace(pr.SourceDownloader)
				pr.TargetDownloader = strings.TrimSpace(pr.TargetDownloader)
				if pr.Hash == "" {
					migrated = true
					continue
				}
				if pr.Schema < 2 {
					// 旧版仅在 DeleteSource=true 时才入队，迁移时补上 DeleteSource=true 保持原语义。
					pr.DeleteSource = true
					pr.Schema = 2
					migrated = true
				}
				if pr.Schema < 3 {
					// 旧待跟踪记录没有源任务 added_on，不能把当前同 hash 任务
					// 自动绑定为同一代际；保留记录但后续删源必须 fail-closed。
					pr.Schema = 3
					pr.GenerationUnknown = true
					migrated = true
				}
				if pr.GenerationUnknown && !pr.DeleteSource {
					// AutoStart-only records can still be finalized; no source deletion is involved.
					pr.GenerationUnknown = false
				}
				nk := pendingRemovalKey(pr)
				if nk != k {
					migrated = true
				}
				normalized[nk] = pr
			}
			p.mu.Lock()
			if p.pendingRemovals == nil {
				p.pendingRemovals = map[string]pendingRemoval{}
			}
			if p.pendingDirty {
				// 内存中已有尚未落盘的变更（含已移除的条目）：以内存为准，不能再合并 KV 旧条目，
				// 否则热重载/运行中 Init 会把已完成的待跟踪项“复活”。
			} else if len(p.pendingRemovals) == 0 {
				p.pendingRemovals = normalized
			} else {
				// 热重载/运行中 Init：合并 KV 旧条目，保留内存中更新（含尚未 flush）的待跟踪项。
				for k, v := range normalized {
					if _, exists := p.pendingRemovals[k]; !exists {
						p.pendingRemovals[k] = v
					}
				}
			}
			writeBack := migrated && !p.pendingDirty
			if migrated {
				p.pendingDirty = true
				p.pendingVersion++
			}
			pendingVer := p.pendingVersion
			merged := make(map[string]pendingRemoval, len(p.pendingRemovals))
			for k, v := range p.pendingRemovals {
				merged[k] = v
			}
			p.mu.Unlock()
			if writeBack {
				p.ioMu.Lock()
				p.mu.RLock()
				stillCurrent := p.pendingVersion == pendingVer
				p.mu.RUnlock()
				if stillCurrent {
					if err := host.KVSet(context.WithoutCancel(ctx), kvPendingRemovals, merged); err == nil {
						p.mu.Lock()
						if p.pendingVersion == pendingVer {
							p.pendingDirty = false
						}
						p.mu.Unlock()
					}
				}
				p.ioMu.Unlock()
			}
		}
		var aliases map[string]hashAlias
		if found, loaded := kvGetWithRetry(ctx, host, kvHashAliases, &aliases); loaded && found && aliases != nil {
			p.mu.Lock()
			if p.hashAliases == nil {
				p.hashAliases = map[string]hashAlias{}
			}
			for k, v := range aliases {
				srcHash, targetName, ok := parseHashAliasKey(k)
				targetHash := strings.ToLower(strings.TrimSpace(v.TargetHash))
				if !ok || srcHash == targetHash || !validTorrentHash(srcHash) || !validTorrentHash(targetHash) {
					continue
				}
				nk := hashAliasKey(srcHash, targetName)
				if existing, exists := p.hashAliases[nk]; exists && existing.UpdatedAt >= v.UpdatedAt {
					continue
				}
				p.hashAliases[nk] = hashAlias{TargetHash: targetHash, UpdatedAt: v.UpdatedAt}
			}
			p.pruneHashAliasesLocked()
			p.mu.Unlock()
		}
	}
	if onlyOnce {
		go p.runOnceAsync()
	}
	p.mu.RLock()
	pend := len(p.pendingRemovals)
	hist := len(p.history)
	from, to := p.cfg.FromDownloader, p.cfg.ToDownloader
	cronExpr := p.cfg.Cron
	p.mu.RUnlock()
	pluginsdk.LogInfo("TorrentTransfer 插件初始化完成", map[string]any{
		"enabled": en, "cron": cronExpr, "from_downloader": from, "to_downloader": to,
		"pending": pend, "history": hist, "only_once": onlyOnce, "reason": req.Reason,
	})
	if !en {
		pluginsdk.LogInfo("TorrentTransfer 当前为禁用状态，定时任务不会执行", nil)
	}
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: crons}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.Manifest()
	// SidebarNav 始终返回完整列表（宿主按 enabled 过滤显示）；CronJobs 遵循 v1.0.15 三态语义：
	// 禁用时返回非 nil 空切片显式清空动态 cron，启用时仅返回当前应调度的 job。
	return p.cfg.Enabled, m.SidebarNav, p.cronJobsLocked()
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	pluginsdk.LogInfo("TorrentTransfer 定时任务触发", map[string]any{"job_id": jobID})
	// 宿主按 job.ID 精确派发（manager.go:3067）；只接受已知任务标识，未知/过期 jobID 直接忽略，
	// 避免拼写变更或历史残留 ID 误触发全量转移。
	switch jobID {
	case "TorrentTransferCheckJob", "/recheck":
		// 队列校验只依赖待跟踪队列与宿主下载器快照，不依赖主执行周期。
		_, err := p.checkPendingQueue(ctx)
		return err
	case "TorrentTransferJob", "/run":
		p.mu.RLock()
		en := p.cfg.Enabled
		cronExpr := strings.TrimSpace(p.cfg.Cron)
		p.mu.RUnlock()
		if !en || cronExpr == "" {
			// 主执行周期已清空（暂停定时转移）或插件禁用时不执行定时转移（手动 /run 不受此限制）。
			return nil
		}
		_, err := p.runTransfer(ctx)
		return err
	default:
		return nil
	}
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	pluginsdk.LogInfo("TorrentTransfer 动作请求", map[string]any{"action": req.Action, "method": req.Method})
	switch req.Action {
	case "/run":
		msg, err := p.runTransfer(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/state":
		return pluginsdk.OK(p.panelStateData(ctx))
	case "/recheck":
		msg, err := p.checkPendingQueue(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			var body map[string]any
			if len(req.Body) == 0 {
				return pluginsdk.Fail("请求体为空")
			}
			if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
				return pluginsdk.Fail("无效 JSON")
			}
			if err := p.saveConfig(ctx, body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			p.mu.RLock()
			m := p.publicConfigMapLocked()
			p.mu.RUnlock()
			return pluginsdk.OK(m, "配置已保存并生效")
		}
		p.mu.RLock()
		m := p.publicConfigMapLocked()
		p.mu.RUnlock()
		return pluginsdk.OK(m)
	case "/clear":
		if err := p.clearHistory(ctx); err != nil {
			return pluginsdk.Fail("清空运行记录失败: " + err.Error())
		}
		return pluginsdk.OK(nil, "已清空运行记录")
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	// 串行化完整 apply→ConfigSave→回滚 流程，避免并发保存（iframe/宿主配置页/动作）顺序倒置或回滚覆盖。
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	if _, ok := body["cron"]; ok {
		if s := strings.TrimSpace(webui.AsString(body, "cron", "")); s != "" && !isValidCronExpr(s) {
			return fmt.Errorf("执行周期格式无效：%q（需要 5 段标准 cron，分 0-59、时 0-23、日 1-31、月 1-12、周 0-7）", s)
		}
	}
	p.mu.Lock()
	oldCfg := p.cfg
	beforeMap := p.configMapLocked()
	p.applyConfigMap(body)
	if sameDownloader(p.cfg) {
		p.cfg = oldCfg
		p.mu.Unlock()
		return errSameDownloader
	}
	// 一次性开关在持久化前即复位，避免运行尚未完成时宿主重启造成 onlyonce 永久为 true。
	onlyOnce := p.cfg.OnlyOnce
	p.cfg.OnlyOnce = false
	nextCfg := p.cfg
	cfgMap := p.configMapLocked()
	patch := diffConfigMaps(beforeMap, cfgMap)
	if onlyOnce {
		// 一次性开关复位必须显式写入 patch（否则 before/after 均为 false 时 diff 为空，CAS 合并会保留宿主侧的 true）。
		patch["onlyonce"] = false
	}
	// 持久化完成前先恢复活内存配置，避免网络等待期间 cron/手动运行读到尚未落盘的配置。
	p.cfg = oldCfg
	host := p.host
	p.mu.Unlock()
	if host != nil {
		// 使用不随客户端断开/请求结束取消的上下文与 CAS 增量合并，避免整表覆盖并发配置修改。
		// 持久化失败时内存 p.cfg 从未被改为新值，无需回滚（也不会误覆盖并发写入）。
		if err := persistConfigPatch(ctx, host, patch, cfgMap); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.cfg = nextCfg
	en, from, to := p.cfg.Enabled, p.cfg.FromDownloader, p.cfg.ToDownloader
	autoStart, delSrc, delDup, notify := p.cfg.AutoStart, p.cfg.DeleteSource, p.cfg.DeleteDuplicate, p.cfg.Notify
	p.mu.Unlock()
	if onlyOnce {
		go p.runOnceAsync()
	}
	pluginsdk.LogInfo("TorrentTransfer 配置已保存", map[string]any{
		"enabled": en, "from_downloader": from, "to_downloader": to,
		"only_once": onlyOnce, "autostart": autoStart, "deletesource": delSrc,
		"deleteduplicate": delDup, "notify": notify,
	})
	return nil
}

func (p *Plugin) runOnceAsync() {
	runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	_, _ = p.runTransfer(runCtx)
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		pluginsdk.LogInfo("TorrentTransfer 代理请求", map[string]any{"path": clean, "method": r.Method})
	}
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		p.serveState(w, r)
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errSameDownloader) {
				status = http.StatusBadRequest
			}
			webui.WriteErr(w, status, err.Error())
			return
		}
		webui.WriteOK(w, nil, "配置已保存")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.runTransfer(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/recheck" && r.Method == http.MethodPost:
		msg, err := p.checkPendingQueue(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		if err := p.clearHistory(r.Context()); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, nil, "已清空历史")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) clearHistory(ctx context.Context) error {
	pluginsdk.LogInfo("TorrentTransfer 清空运行记录", nil)
	// 与 flushHistory 共用 ioMu 串行化：避免清空后仍有在途 flush 把旧快照写回 KV。
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	p.history = nil
	p.historyDirty = false
	host := p.host
	p.mu.Unlock()
	if host != nil {
		if err := host.KVSet(ctx, kvHistoryKey, []HistoryItem{}); err != nil {
			p.mu.Lock()
			p.historyDirty = true
			p.mu.Unlock()
			return err
		}
	}
	return nil
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	return p.buildPanelState(ctx).ToUISchema(), nil
}

func (p *Plugin) panelStateData(ctx context.Context) map[string]any {
	st := p.buildPanelState(ctx)
	opts := []webui.SelectOption(nil)
	for i := range st.Fields {
		if st.Fields[i].Key == "to_downloader" && len(st.Fields[i].Options) > 0 {
			opts = st.Fields[i].Options
			break
		}
	}
	if len(opts) == 0 {
		for i := range st.Fields {
			if st.Fields[i].Key == "from_downloader" && len(st.Fields[i].Options) > 0 {
				opts = st.Fields[i].Options
				break
			}
		}
	}
	return map[string]any{
		"plugin_id":          st.PluginID,
		"title":              st.Title,
		"subtitle":           st.Subtitle,
		"version":            st.Version,
		"enabled":            st.Enabled,
		"can_run":            st.CanRun,
		"run_label":          st.RunLabel,
		"kpis":               st.KPIs,
		"config":             st.Config,
		"fields":             st.Fields,
		"history":            st.History,
		"history_columns":    st.HistoryColumns,
		"downloader_options": opts,
	}
}

func (p *Plugin) serveState(w http.ResponseWriter, r *http.Request) {
	webui.WriteOK(w, p.panelStateData(r.Context()), "ok")
}

func downloaderOptions(ctx context.Context, host *pluginsdk.HostClient) (all []webui.SelectOption, qbitOnly []webui.SelectOption) {
	if host == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	list, err := host.ListDownloaders(callCtx)
	if err != nil {
		return nil, nil
	}
	all = make([]webui.SelectOption, 0, len(list))
	qbitOnly = make([]webui.SelectOption, 0, len(list))
	for _, d := range list {
		label := d.Name
		if label == "" {
			label = d.Type
		}
		opt := webui.SelectOption{Label: label, Value: d.Name}
		all = append(all, opt)
		// 宿主仅 qBittorrent 驱动支持远端导出原始 .torrent（Transmission/rTorrent 返回 ErrTorrentExportUnsupported）。
		if isQBitType(d.Type) {
			qbitOnly = append(qbitOnly, opt)
		}
	}
	return all, qbitOnly
}

func (p *Plugin) buildPanelState(ctx context.Context) webui.PanelState {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.publicConfigMapLocked()
	hist := append([]HistoryItem(nil), p.history...)
	lastRun := p.lastRun
	pendingCount := len(p.pendingRemovals)
	host := p.host
	p.mu.RUnlock()
	opts, sourceOpts := downloaderOptions(ctx, host)

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":   h.Time,
			"name":   h.Name,
			"hash":   h.Hash,
			"status": h.Status,
			"detail": h.Detail,
		})
	}
	return webui.PanelState{
		PluginID: "TorrentTransfer",
		Title:    "自动转移做种",
		Subtitle: "复用宿主下载器配置：从源下载器筛选已完成保种任务，经宿主转种至目标下载器继续做种",
		Version:  pluginVersion,
		Enabled:  cfg.Enabled,
		CanRun:   true,
		RunLabel: "立即执行",
		ExtraActions: []pluginsdk.UIActionButton{
			{ID: "recheck", Label: "校验检查", Variant: "secondary", Icon: "refresh", Action: "/recheck", Method: "POST", RefreshAfter: true},
		},
		KPIs: []webui.KPI{
			{Label: "历史转移数", Value: len(hist)},
			{Label: "待校验/待删源跟踪", Value: pendingCount},
			{Label: "种子备份目录", Value: nonEmptyOr(cfg.FromTorrentPath, "未配置")},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送通知", Type: "boolean", Default: false},
			{Key: "transferemptylabel", Label: "转移无标签种子", Type: "boolean", Default: false},
			{Key: "onlyonce", Label: "立即运行一次", Type: "boolean", Default: false},
			{Key: "cron", Label: "执行周期", Type: "cron", Default: "0 2 * * *"},
			{Key: "add_torrent_tags", Label: "添加种子标签", Type: "text", Default: "转移做种"},
			{Key: "includecategory", Label: "转移种子分类", Type: "text"},
			{Key: "nolabels", Label: "不转移种子标签", Type: "text"},
			{Key: "includelabels", Label: "转移种子标签", Type: "text", Default: ""},
			{Key: "from_downloader", Label: "源下载器", Type: "select", Default: "", Options: sourceOpts},
			{Key: "fromtorrentpath", Label: "源下载器种子文件路径", Type: "text", Default: "/BT_backup"},
			{Key: "frompath", Label: "源数据文件根路径（每行一个目录）", Type: "textarea", Placeholder: "每行一个源目录，与目标目录逐行对应"},
			{Key: "to_downloader", Label: "目的下载器", Type: "select", Default: "", Options: opts},
			{Key: "topath", Label: "目的数据文件根路径（每行一个目录）", Type: "textarea", Placeholder: "每行一个目标目录，与源目录逐行对应"},
			{Key: "nopaths", Label: "不转移数据文件目录（每行一个）", Type: "textarea", Full: true, Placeholder: "每行一个不转移目录"},
			{Key: "autostart", Label: "校验完成后自动开始", Type: "boolean", Default: false},
			{Key: "skipverify", Label: "跳过校验(仅QB有效)", Type: "boolean", Default: false},
			{Key: "deletesource", Label: "删除源种子", Type: "boolean", Default: false},
			{Key: "deleteduplicate", Label: "删除重复种子", Type: "boolean", Default: false},
			{Key: "remainoldcat", Label: "保留原分类", Type: "boolean", Default: false},
			{Key: "remainoldtag", Label: "保留原标签", Type: "boolean", Default: false},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "name", Label: "种子名称"},
			{Key: "hash", Label: "Hash"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "说明"},
		},
		History: rows,
	}
}

func (p *Plugin) runTransfer(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	// 无论正常结束还是中途取消/出错，都一次性把内存历史与待跟踪队列落盘（使用不随 ctx 取消的上下文）。
	defer func() {
		flushCtx := context.WithoutCancel(ctx)
		p.flushHistory(flushCtx)
		p.flushPendingRemovals(flushCtx)
		p.flushHashAliases(flushCtx)
	}()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	if strings.TrimSpace(cfg.FromDownloader) == "" || strings.TrimSpace(cfg.ToDownloader) == "" {
		pluginsdk.LogWarn("TorrentTransfer 跳过运行：未配置源/目标下载器", nil)
		return "", fmt.Errorf("请先选择源下载器与目的下载器")
	}
	pluginsdk.LogInfo("TorrentTransfer 开始转移", map[string]any{
		"from_downloader": cfg.FromDownloader, "to_downloader": cfg.ToDownloader,
		"cron": cfg.Cron, "notify": cfg.Notify,
	})

	var srcList, dstList []downloader.Torrent
	var hostTargets map[string]targetSnapshot
	var fromDL, toDL interface {
		ListTorrents(context.Context) ([]downloader.Torrent, error)
		AddTorrent(context.Context, downloader.AddOptions) error
		DeleteTorrents(context.Context, []string, bool) error
	}
	if host != nil && strings.TrimSpace(cfg.FromDownloader) != "" && strings.TrimSpace(cfg.ToDownloader) != "" {
		fromName := strings.TrimSpace(cfg.FromDownloader)
		toName := strings.TrimSpace(cfg.ToDownloader)
		if strings.EqualFold(fromName, toName) {
			return "", fmt.Errorf("源下载器与目标下载器不能是同一实例")
		}
		listCtx, listCancel := hostCallDeadline(ctx, 2*time.Minute)
		snaps, serr := host.ListDownloaders(listCtx)
		listCancel()
		if serr != nil {
			return "", fmt.Errorf("获取宿主下载器失败: %w", serr)
		}
		hostTargets = buildTargetSnapshots(snaps)
		var fromFound, toFound bool
		var fromSnapErr, toSnapErr string
		for _, snap := range snaps {
			name := strings.TrimSpace(snap.Name)
			if !fromFound && strings.EqualFold(name, fromName) {
				fromFound = true
				fromSnapErr = strings.TrimSpace(snap.Error)
				srcList = torrentsFromSnapshot(snap)
				cfg.FromDownloader = name
				if typ := strings.TrimSpace(snap.Type); typ != "" {
					cfg.FromType = typ
				}
			}
			if !toFound && strings.EqualFold(name, toName) {
				toFound = true
				toSnapErr = strings.TrimSpace(snap.Error)
				dstList = torrentsFromSnapshot(snap)
				cfg.ToDownloader = name
				if typ := strings.TrimSpace(snap.Type); typ != "" {
					cfg.ToType = typ
				}
			}
		}
		if !fromFound {
			return "", fmt.Errorf("未找到源下载器: %s", fromName)
		}
		if !toFound {
			return "", fmt.Errorf("未找到目标下载器: %s", toName)
		}
		// 下载器快照带 Error 时 Torrents 通常为空：必须显式失败，不能当作“没有可转移种子”静默成功。
		if fromSnapErr != "" {
			return "", fmt.Errorf("读取源下载器 %s 失败: %s", cfg.FromDownloader, redactErrorText(fromSnapErr))
		}
		if toSnapErr != "" {
			return "", fmt.Errorf("读取目标下载器 %s 失败: %s", cfg.ToDownloader, redactErrorText(toSnapErr))
		}
		if strings.TrimSpace(cfg.FromType) != "" && !isQBitType(cfg.FromType) {
			return "", fmt.Errorf("源下载器 %s（%s）不支持导出原始 .torrent，仅 qBittorrent 可作为源下载器", cfg.FromDownloader, cfg.FromType)
		}
	} else {
		var err error
		fromDL, err = downloader.New(downloader.Config{Type: cfg.FromType, Host: cfg.FromHost, Username: cfg.FromUser, Password: cfg.FromPass})
		if err != nil {
			return "", fmt.Errorf("初始化源下载器失败: %w", err)
		}
		toDL, err = downloader.New(downloader.Config{Type: cfg.ToType, Host: cfg.ToHost, Username: cfg.ToUser, Password: cfg.ToPass})
		if err != nil {
			return "", fmt.Errorf("初始化目标下载器失败: %w", err)
		}
		srcList, err = fromDL.ListTorrents(ctx)
		if err != nil {
			return "", fmt.Errorf("获取源下载器种子失败: %w", err)
		}
		dstList, err = toDL.ListTorrents(ctx)
		if err != nil {
			return "", fmt.Errorf("获取目标下载器种子失败: %w", err)
		}
	}
	pluginsdk.LogInfo("TorrentTransfer 下载器快照读取完成", map[string]any{
		"from_downloader": cfg.FromDownloader, "to_downloader": cfg.ToDownloader,
		"source_torrents": len(srcList), "target_torrents": len(dstList),
	})
	dstHashes := map[string]bool{}
	dstSeedStates := map[string]torrentState{}
	for _, t := range dstList {
		st := torrentState{progress: t.Progress, state: t.State, amountLeft: t.AmountLeft, errored: t.Errored}
		// 同时按候选 hash（v1/v2/截断形式）索引目标状态，兼容 BEP-52 Hybrid 跨下载器 hash 体系差异。
		for _, h := range torrentHashCandidates(t) {
			dstHashes[h] = true
			dstSeedStates[h] = st
		}
	}

	// V3 check_queue parity: only remove source after the target task is verified complete.
	p.supersedeStalePendingGenerations(ctx, cfg, srcList)
	removedPending, removedHashes := p.reconcilePendingRemovals(ctx, host, cfg, hostTargets, dstSeedStates, fromDL)
	pendingHashes := p.pendingSourceHashSet(cfg, srcList)
	// 复用历史回执记录的源→目标 hash 别名（Hybrid 等），使下一轮预检直接识别目标已存在，
	// 避免默认不删源配置下每个周期重复调用宿主转种或强制重校验。
	if aliases := p.hashAliasSnapshot(); len(aliases) > 0 {
		for _, t := range srcList {
			h := strings.ToLower(strings.TrimSpace(t.Hash))
			if h == "" {
				continue
			}
			alias, ok := aliases[hashAliasKey(h, cfg.ToDownloader)]
			if !ok {
				continue
			}
			if st, exists := dstSeedStates[alias.TargetHash]; exists {
				dstHashes[h] = true
				dstSeedStates[h] = st
			}
		}
	}

	incSet := toLowerSet(webui.SplitCSV(cfg.IncludeLabels))
	incCats := toLowerSet(webui.SplitCSV(cfg.IncludeCategory))
	noSet := toLowerSet(webui.SplitCSV(cfg.NoLabels))
	noPaths := webui.SplitLines(cfg.NoPaths)
	addTags := webui.SplitCSV(cfg.AddTorrentTags)
	mappings, mapErr := compilePathMappings(cfg.FromPath, cfg.ToPath)
	if mapErr != nil {
		return "", mapErr
	}
	useHostTransfer := host != nil && cfg.FromDownloader != "" && cfg.ToDownloader != ""
	// 宿主 #632（downloader.file_selection.v1）起 TransferTorrent 默认继承源端未勾选文件状态，
	// 快照同步暴露 total_size/selected_size/has_unwanted_files/all_files_complete。每次运行仅探测一次能力位。
	inheritUnwantedFiles := useHostTransfer && host.HasHostFeature(ctx, pluginsdk.HostFeatureDownloaderFileSelection)

	transferred, dupRemoved, skippedExists, failed, skippedPartial := 0, 0, 0, 0, 0
	var detailRows [][]string
	for _, t := range srcList {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		st := torrentState{progress: t.Progress, state: t.State, amountLeft: t.AmountLeft, errored: t.Errored}
		if !st.readyToSeed() {
			continue
		}
		// 上游 1.10.5 transfer() 过滤顺序：nopaths → includecategory → 空标签分支
		// （transferemptylabel 开启时空标签不再受 nolabels/includelabels 拦截）→ 非空标签先 nolabels 后 includelabels。
		// 上游不硬编码排除任何业务标签（如“刷流”），仅按用户配置的 nolabels 过滤。
		if matchesExcludePath(t.SavePath, noPaths) {
			continue
		}
		if len(incCats) > 0 && !incCats[strings.ToLower(strings.TrimSpace(t.Category))] {
			continue
		}
		if len(t.Tags) == 0 {
			if !cfg.TransferEmptyLabel {
				continue
			}
		} else {
			if hasAnyTag(t.Tags, noSet) {
				continue
			}
			if len(incSet) > 0 && !hasAllTags(t.Tags, incSet) {
				continue
			}
		}

		// Already in target downloader
		hashKey := strings.ToLower(strings.TrimSpace(t.Hash))
		if !validTorrentHash(hashKey) {
			failed++
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "无效 torrent hash"})
			continue
		}
		if removedHashes[hashKey] {
			// Source was just removed by pending-verification reconciliation; the source snapshot is stale.
			continue
		}
		if pendingHashes[hashKey] {
			// 已在待跟踪队列中（目标 hash 可能与源 hash 不同，如 BEP-52 Hybrid）：由队列完成校验/开始/删源，
			// 避免重复转种；即使目标下载器已切换，旧队列仍负责收尾。
			continue
		}
		if dstHashes[hashKey] {
			target := dstSeedStates[hashKey]
			if target.readyToSeed() && cfg.DeleteDuplicate {
				// 上游 deleteduplicate 仅删除重复源任务（delete_file=False，保留数据文件）。
				// Neo 额外要求目标已就绪且带 added_on 代际校验，避免目标仍在下载/校验时误删源任务。
				if derr := p.deleteSourceOrHost(ctx, host, cfg, fromDL, t.Hash, t.AddedOn); derr == nil {
					dupRemoved++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "已去重删除源", Detail: "目标下载器已存在且完整"})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 去重删源", "目标下载器已存在且完整"})
				} else {
					failed++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "去重删源失败", Detail: redactErrorText(derr.Error())})
				}
			} else if !target.readyToSeed() {
				// 上游未就绪目标同样跳过转移并计入跳过数；Neo 保留目标状态提示。
				skippedExists++
				status := "目标未就绪"
				if target.errored {
					status = "目标异常"
				}
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: status, Detail: "目标下载器已存在，等待校验完成后处理"})
			} else {
				// 上游已存在且未开启 deleteduplicate：skip++，保留源任务。
				skippedExists++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "目标已存在", Detail: "目标下载器已存在，跳过转移"})
				detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 已存在", "目标下载器已存在"})
			}
			continue
		}

		// 部分勾选种子包防护（仅对未支持文件勾选继承的宿主/直连转种启用）：
		// qB 的 progress/completed 仅统计已勾选文件，file_priority=0 的未勾选文件可能完全未下载。
		// 宿主支持 downloader.file_selection.v1（#632）时，TransferTorrent 已默认继承源端未勾选文件，
		// 目标端保持未选文件不下载并在选中文件校验完整后正常做种，此时放行按上游语义转种。
		// 不支持该能力的宿主（或直连模式不经过宿主转种）仍跳过新的转移，避免目标端重下未选文件卡死删源；
		// 目标已存在的种子始终走上方去重/等待逻辑，不受影响。
		if !inheritUnwantedFiles && isQBitType(cfg.FromType) && strings.TrimSpace(cfg.FromTorrentPath) != "" {
			if zeroN, totalN, partial := sourceUnselectedFileCount(cfg.FromTorrentPath, hashKey); partial {
				skippedPartial++
				fp := fmt.Sprintf("%d/%d", zeroN, totalN)
				p.mu.Lock()
				if p.partialSkipNoted == nil {
					p.partialSkipNoted = map[string]string{}
				}
				noted, alreadyNoted := p.partialSkipNoted[hashKey]
				changed := !alreadyNoted || noted != fp
				if changed {
					p.partialSkipNoted[hashKey] = fp
				}
				p.mu.Unlock()
				detail := fmt.Sprintf("源种子含 %d/%d 个未勾选文件（优先级为 0），宿主桥暂不支持透传文件勾选，已保留源任务避免目标端重下未选文件", zeroN, totalN)
				if changed {
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "部分勾选跳过", Detail: detail})
				}
				detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "⏭️ 部分勾选跳过", webui.MDCell(detail, 40)})
				continue
			}
		}

		// 部分勾选包转往非 qBittorrent 目标（Transmission/rTorrent 等）的跨文件分片死锁防护：
		// qB 对部分勾选种子按完整分片统计已选文件进度，跨「未勾选文件/已勾选文件」边界的共享分片
		// 在源端视为完成（qB 可正常做种）；但目标下载器继承未勾选文件后，该边界分片要求整片数据
		// （包含未勾选文件的首/尾字节，源数据目录通常不存在该文件）→ 永远无法凑齐，目标停在 99.x%
		// 且保持暂停，「校验完成后自动开始/删源」永不触发（2026-12-31 TR 实测 99.65%、缺 1 个边界分片）。
		// 因此 downloader.file_selection.v1 的未勾选继承仅对 qB→qB 放行；非 qB 目标仍按部分勾选跳过并保留源任务。
		if inheritUnwantedFiles && isQBitType(cfg.FromType) && !isQBitType(cfg.ToType) && t.HasUnwantedFilesKnown && t.HasUnwantedFiles {
			skippedPartial++
			fp := "partial->" + strings.ToLower(strings.TrimSpace(cfg.ToType))
			p.mu.Lock()
			if p.partialSkipNoted == nil {
				p.partialSkipNoted = map[string]string{}
			}
			noted, alreadyNoted := p.partialSkipNoted[hashKey]
			changed := !alreadyNoted || noted != fp
			if changed {
				p.partialSkipNoted[hashKey] = fp
			}
			p.mu.Unlock()
			detail := fmt.Sprintf("源种子为部分勾选包（含未勾选文件），目标下载器 %s 不支持跨文件边界分片的部分做种，已保留源任务避免目标端卡在暂停未完成", strings.TrimSpace(cfg.ToType))
			if changed {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "部分勾选跳过", Detail: detail})
			}
			detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "⏭️ 部分勾选跳过", webui.MDCell(detail, 40)})
			continue
		}

		hash := hashKey

		// 上游 __convert_save_path：save_path 为空时以目的根目录为准；单侧根目录为空不转换。
		savePath := t.SavePath
		if len(mappings) > 0 {
			if strings.TrimSpace(savePath) == "" {
				savePath = mappings[0].To
			} else {
				var matched *pathMapping
				for i := range mappings {
					if isUnderPath(savePath, mappings[i].From) {
						matched = &mappings[i]
						break
					}
				}
				if matched == nil {
					failed++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "保存目录未命中路径映射: " + savePath})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 失败", "保存目录未命中路径映射"})
					continue
				}
				savePath = applyPathMapping(savePath, *matched)
			}
		}

		// V3 exports via host; direct-client fallback still needs the local .torrent file.
		var tBytes []byte
		if !useHostTransfer {
			if strings.TrimSpace(cfg.FromTorrentPath) == "" {
				failed++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "未配置源种子文件路径"})
				continue
			}
			tPath := filepath.Join(cfg.FromTorrentPath, hash+".torrent")
			fi, serr := os.Stat(tPath)
			if serr != nil || fi.Size() > maxTorrentBytes {
				failed++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: "种子文件不存在或超过大小限制"})
				continue
			}
			rb, rerr := loadTorrentBytes(cfg.FromTorrentPath, hash, isQBitType(cfg.FromType))
			if rerr != nil {
				failed++
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "失败", Detail: rerr.Error()})
				detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 失败", webui.MDCell(rerr.Error(), 24)})
				continue
			}
			tBytes = rb
		}

		tags := addTags
		if cfg.RemainOldTag {
			tags = mergeTags(t.Tags, addTags)
		}
		category := ""
		if cfg.RemainOldCat {
			category = t.Category
		}
		alreadyExists, respTargetHash, transferWarning, aerr := p.transferViaHostDetailed(ctx, hash, host, cfg, toDL, downloader.AddOptions{
			TorrentBytes: tBytes,
			FileName:     hash + ".torrent",
			SavePath:     savePath,
			Category:     category,
			Tags:         tags,
			// V3 always adds the target paused.  AutoStart means "start after
			// verification", not "start before verification"; the queue finalizer
			// issues the start action once the target is complete.
			Paused: true,
			// skip_checking is a qBittorrent-only option in the V3 plugin.  Do not
			// leak it into Transmission/rTorrent transfer requests.
			SkipChecking: cfg.SkipVerify && isQBitType(cfg.ToType),
		})
		if aerr != nil {
			origErrText := aerr.Error()
			// 最新宿主（#609 修复后）的入种后重检失败以 HTTP 200 + Rechecked:false 返回，
			// 由 transferViaHostDetailed 内部补偿并返回 transferWarning；此处 aerr != nil 仅处理
			// 真实入种/传输错误，或旧版 qB 下载器不支持 /export 时回退本地种子文件加种（下载器侧差异）。
			if useHostTransfer && strings.TrimSpace(cfg.FromTorrentPath) != "" && isHostExportFailure(origErrText) {
				// 旧版 qBittorrent（<4.5）没有 /torrents/export 或宿主导出失败时，回退读取源种子备份
				// （缺少 announce 时按 .fastresume 恢复 tracker）并通过宿主受控加种写入目标。
				// 宿主 #632：本地种子回退走 AddTorrent（不支持文件勾选），无法继承源端未勾选文件；
				// 源为部分勾选包时必须放弃回退并保留源任务，否则目标端会按整包全选重新下载未选文件。
				if zeroN, totalN, partial := sourcePartialSelection(cfg, t, hashKey); partial {
					failed++
					detailErr := "宿主导出失败且源种子为部分勾选包（含未勾选文件），本地种子回退无法继承文件勾选，已保留源任务避免目标端重下未选文件: " + redactErrorText(origErrText)
					if zeroN > 0 && totalN > 0 {
						detailErr = fmt.Sprintf("宿主导出失败且源种子含 %d/%d 个未勾选文件，本地种子回退无法继承文件勾选，已保留源任务避免目标端重下未选文件: %s", zeroN, totalN, redactErrorText(origErrText))
					}
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移失败", Detail: detailErr})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 转移失败", webui.MDCell(detailErr, 24)})
					continue
				}
				fbAlready, fbHash, fbErr := p.transferViaLocalTorrent(ctx, host, cfg, hash, downloader.AddOptions{
					FileName:     hash + ".torrent",
					SavePath:     savePath,
					Category:     category,
					Tags:         tags,
					Paused:       true,
					SkipChecking: cfg.SkipVerify && isQBitType(cfg.ToType),
				})
				if fbErr == nil {
					alreadyExists, respTargetHash = fbAlready, fbHash
					transferWarning = "宿主导出失败，已回退本地种子: " + redactErrorText(origErrText)
				} else {
					failed++
					detailErr := redactErrorText(origErrText) + "；本地种子回退失败: " + redactErrorText(fbErr.Error())
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移失败", Detail: detailErr})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 转移失败", webui.MDCell(detailErr, 24)})
					continue
				}
			} else {
				failed++
				detailErr := redactErrorText(origErrText)
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移失败", Detail: detailErr})
				detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "❌ 转移失败", webui.MDCell(detailErr, 24)})
				continue
			}
		}
		p.rememberHashAlias(hashKey, cfg.ToDownloader, respTargetHash)
		if alreadyExists {
			// 宿主 TransferTorrent 在目标已存在时返回 AlreadyExists：若配置了删除重复种子，
			// 应遵循 deleteduplicate 执行去重删源；删除失败时保留现有行为并明确记录失败，不伪造成功。
			if cfg.DeleteDuplicate {
				// 目标 hash 可能与源 hash 不同（Hybrid）；先按源 hash 查，再用宿主回执的目标 hash 覆盖。
				// 无法确认目标已校验/做种就绪时绝不删源（fail-closed），避免误删仍在下载/校验的源任务。
				targetState, targetKnown := dstSeedStates[hashKey]
				if respTargetHash != "" {
					if st, known := dstSeedStates[respTargetHash]; known {
						targetState, targetKnown = st, true
					}
				}
				if !targetKnown || !targetState.readyToSeed() {
					skippedExists++
					status := "目标未就绪"
					detail := "目标下载器已存在但尚未校验/做种就绪，暂不删除源任务"
					if !targetKnown {
						status = "目标状态未知"
						detail = "目标下载器已存在但无法确认校验/做种状态，暂不删除源任务"
					}
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: status, Detail: detail})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 已存在未就绪", "暂不删除源任务"})
					continue
				}
				if derr := p.deleteSourceOrHost(ctx, host, cfg, fromDL, t.Hash, t.AddedOn); derr == nil {
					dupRemoved++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "已去重删除源", Detail: "宿主回执目标已存在且启用删除重复种子"})
					detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 去重删源", "目标下载器已存在"})
					continue
				} else {
					failed++
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "去重删源失败", Detail: redactErrorText(derr.Error())})
					continue
				}
			}
			// 未启用删除重复种子：保留源任务，按已存在跳过。
			skippedExists++
			existsDetail := "宿主回执已存在，跳过转移"
			if transferWarning != "" {
				existsDetail += "（" + transferWarning + "）"
			}
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "目标已存在", Detail: existsDetail})
			detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "♻️ 已存在", "目标下载器已存在"})
			continue
		}

		// 宿主 TransferTorrent 会回传目标下载器实际索引 hash：qB 5.x BEP-52 Hybrid 源（v2 truncated）
		// 转入 Transmission 等目标（v1）时两者不同，目标对账/开始/校验必须使用目标 hash；
		// 源 hash 仍用于删除源任务与 runTransfer 的 removedHashes 去重。
		targetHash := strings.ToLower(strings.TrimSpace(respTargetHash))
		if targetHash == "" || !validTorrentHash(targetHash) {
			targetHash = hashKey
		}
		dstHashes[hashKey] = true
		dstHashes[targetHash] = true
		if cfg.SkipVerify && isQBitType(cfg.ToType) {
			dstSeedStates[hashKey] = torrentState{progress: 1, state: "seeding"}
		} else {
			dstSeedStates[hashKey] = torrentState{progress: 0, state: "checking"}
		}
		dstSeedStates[targetHash] = dstSeedStates[hashKey]
		transferred++
		// 宿主 #632/#635：非原子排除路径（qB/rTorrent/含 .pad 的 Hybrid 目标）在目标文件勾选对齐失败时
		// （warning_code=selection_guard_failed，旧宿主为中文告警文案）仍返回成功回执与目标 hash，
		// 但目标保持暂停且跳过 recheck；此时目标端文件勾选状态未知，不得纳入自动开始/删源队列，
		// 避免 skipverify 等场景下误判就绪后自动开始并删除源任务。
		selectionUncertain := isHostSelectionGuardWarning(transferWarning)
		detail := "已转移至目标下载器"
		if transferWarning != "" {
			detail = "已转移（" + transferWarning + "）"
		}
		// V3 queue(): auto_start 与 remove_source 相互独立，任一需要后续处理都必须纳入跟踪队列。
		if (cfg.DeleteSource || cfg.AutoStart) && !selectionUncertain {
			p.addPendingRemoval(ctx, pendingRemoval{
				Schema:           3,
				Hash:             hash,
				SourceAddedOn:    t.AddedOn,
				TargetHash:       targetHash,
				Name:             t.Name,
				SourceDownloader: cfg.FromDownloader,
				TargetDownloader: cfg.ToDownloader,
				AutoStart:        cfg.AutoStart,
				DeleteSource:     cfg.DeleteSource,
				CreatedAt:        time.Now().Format("2006-01-02 15:04:05"),
			})
			switch {
			case cfg.DeleteSource && cfg.AutoStart:
				detail = "已转移，等待目标校验完成后自动开始并删除源任务"
			case cfg.DeleteSource:
				detail = "已转移，等待目标校验完成后删除源任务"
			default:
				detail = "已转移，等待目标校验完成后自动开始"
			}
			if transferWarning != "" {
				detail = "已转移（" + transferWarning + "），等待校验完成后处理"
			}
		} else if selectionUncertain {
			detail = "已转移但目标文件勾选继承失败，已保留源任务且不自动开始/删源，请人工检查目标下载器（" + transferWarning + "）"
		}
		if inheritUnwantedFiles && t.HasUnwantedFilesKnown && t.HasUnwantedFiles && !selectionUncertain {
			detail += "（已继承源端未勾选文件）"
		}
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: t.Name, Hash: t.Hash, Status: "转移成功", Detail: detail})
		detailRows = append(detailRows, []string{webui.MDCell(t.Name, 30), "✅ 转移成功", webui.MDCell(detail, 24)})
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	pendingLeft := len(p.pendingRemovals)
	p.mu.Unlock()

	msg := fmt.Sprintf("转移做种完成：成功 %d 个，去重删源 %d 个，已存在跳过 %d 个，校验后删源 %d 个，失败 %d 个，待跟踪 %d 个", transferred, dupRemoved, skippedExists, removedPending, failed, pendingLeft)
	if skippedPartial > 0 {
		msg += fmt.Sprintf("，部分勾选跳过 %d 个", skippedPartial)
	}
	fields := map[string]any{
		"transferred": transferred, "dup_removed": dupRemoved,
		"skipped_exists": skippedExists, "removed_pending": removedPending,
		"failed": failed, "pending_left": pendingLeft, "message": msg,
	}
	if failed > 0 {
		pluginsdk.LogWarn("TorrentTransfer 本轮运行完成", fields)
	} else {
		pluginsdk.LogInfo("TorrentTransfer 本轮运行完成", fields)
	}
	if cfg.Notify && host != nil && (transferred > 0 || dupRemoved > 0 || skippedExists > 0 || removedPending > 0 || failed > 0) {
		title := "🚚 自动转移做种完成"
		if failed > 0 {
			title = "⚠️ 自动转移做种完成（存在失败）"
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"✅ 成功转移", "♻️ 去重删源", "❌ 失败"},
			[][]string{{
				fmt.Sprintf("**%d 个**", transferred),
				fmt.Sprintf("%d 个", dupRemoved),
				fmt.Sprintf("%d 个", failed),
			}},
		))
		if len(detailRows) > 0 {
			sb.WriteString("\n")
			show := detailRows
			if len(show) > 15 {
				show = show[:15]
			}
			sb.WriteString(webui.MDTable([]string{"种子名称", "动作", "详情"}, show))
			if len(detailRows) > 15 {
				sb.WriteString(fmt.Sprintf("\n另有 **%d** 条记录未展开，详见插件「运行记录」。", len(detailRows)-15))
			}
		}
		fromLabel := chooseDownloaderLabel(cfg.FromDownloader, cfg.FromType)
		toLabel := chooseDownloaderLabel(cfg.ToDownloader, cfg.ToType)
		sb.WriteString(fmt.Sprintf("\n⏰ %s · 方向 `%s → %s`", nowStr, fromLabel, toLabel))
		// 宿主 v1.0.15 通知分类仅内置「资源下载/整理入库/订阅/站点/…/插件/系统」，旧的自定义 MType「下载器」
		// 会落入 unknown 分类并被默认策略静默丢弃；改为内置「资源下载」并检查投递回执。
		res, nerr := host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "资源下载",
			Title: title,
			Text:  sb.String(),
		})
		if nerr != nil || res == nil || !res.Success {
			detail := "通知渠道未匹配或未启用（请在通知设置中为对应渠道勾选「资源下载」）"
			if nerr != nil {
				detail = "通知发送失败: " + redactErrorText(nerr.Error())
			} else if res != nil && strings.TrimSpace(res.Message) != "" {
				detail = "通知发送失败: " + redactErrorText(res.Message)
			}
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Status: "通知发送失败", Detail: detail})
		}
	}
	return msg, nil
}

// record 仅追加内存运行记录并标记脏状态；由 runTransfer/checkPendingQueue 结束时统一 flush 落盘，
// 避免一次批量转移每条记录都全量 KVSet 历史数组。
func (p *Plugin) record(_ context.Context, item HistoryItem) {
	level := "INFO"
	status := strings.TrimSpace(item.Status)
	if strings.Contains(status, "失败") || strings.Contains(status, "异常") || strings.Contains(status, "未找到") || strings.Contains(status, "无效") {
		level = "WARN"
	}
	fields := map[string]any{"name": item.Name, "hash": item.Hash, "status": item.Status, "detail": item.Detail}
	if level == "WARN" {
		pluginsdk.LogWarn("TorrentTransfer 种子处理结果", fields)
	} else {
		pluginsdk.LogInfo("TorrentTransfer 种子处理结果", fields)
	}
	p.mu.Lock()
	p.history = append([]HistoryItem{item}, p.history...)
	if len(p.history) > maxHistory {
		p.history = p.history[:maxHistory]
	}
	p.historyDirty = true
	p.mu.Unlock()
}

// flushHistory 将内存运行记录一次性落盘；失败时保留脏标记等待下一次刷新重试。
func (p *Plugin) flushHistory(ctx context.Context) {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	if !p.historyDirty {
		p.mu.Unlock()
		return
	}
	cp := append([]HistoryItem(nil), p.history...)
	host := p.host
	if host == nil {
		// 无宿主时不能消费脏标记，否则宿主恢复连接后这次变更永远不会落盘。
		p.mu.Unlock()
		return
	}
	p.historyDirty = false
	p.mu.Unlock()
	if err := host.KVSet(ctx, kvHistoryKey, cp); err != nil {
		p.mu.Lock()
		p.historyDirty = true
		p.mu.Unlock()
	}
}

type targetSnapshot struct {
	states map[string]torrentState
	err    string
	ok     bool
}

// buildTargetSnapshots 将所有宿主下载器快照转换为按下载器名（小写）索引的状态表，
// 供待跟踪队列按条目的目标下载器精确对账（用户切换 to_downloader 后旧队列仍能正确校验）。
func buildTargetSnapshots(snaps []pluginsdk.DownloaderSnapshot) map[string]targetSnapshot {
	out := make(map[string]targetSnapshot, len(snaps))
	for _, snap := range snaps {
		name := strings.ToLower(strings.TrimSpace(snap.Name))
		if name == "" {
			continue
		}
		errText := strings.TrimSpace(snap.Error)
		if errText != "" {
			out[name] = targetSnapshot{err: errText}
			continue
		}
		states := make(map[string]torrentState, len(snap.Torrents))
		for _, t := range torrentsFromSnapshot(snap) {
			st := torrentState{progress: t.Progress, state: t.State, amountLeft: t.AmountLeft, errored: t.Errored}
			for _, h := range torrentHashCandidates(t) {
				states[h] = st
			}
		}
		out[name] = targetSnapshot{states: states, ok: true}
	}
	return out
}

func toLowerSet(items []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range items {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			m[k] = true
		}
	}
	return m
}

func hasAnyTag(tags []string, set map[string]bool) bool {
	for _, t := range tags {
		if set[strings.ToLower(strings.TrimSpace(t))] {
			return true
		}
	}
	return false
}

func hasAllTags(tags []string, set map[string]bool) bool {
	seen := toLowerSet(tags)
	for tag := range set {
		if !seen[tag] {
			return false
		}
	}
	return true
}

func mergeTags(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, t := range list {
			if s := strings.TrimSpace(t); s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// torrentsFromSnapshot 将宿主下载器快照转换为内部 Torrent 结构。
// 快照 trackers 为脱敏 scheme://host[:port]（#537；qB 全量见宿主 main #560/PR #564），不含 announce
// 路径/passkey，无法用于重建 .torrent announce；转移以宿主 TransferTorrent 优先、本地 .torrent +
// .fastresume 兜底（与上游一致），故这里不解析 tracker/trackers。
func torrentsFromSnapshot(snap pluginsdk.DownloaderSnapshot) []downloader.Torrent {
	out := make([]downloader.Torrent, 0, len(snap.Torrents))
	for _, m := range snap.Torrents {
		if m == nil {
			continue
		}
		state := firstString(m, "raw_state", "state")
		// 宿主快照不提供 amount_left/errored 时，用 completed 与错误状态兜底，
		// 避免 100% 但校验中/错误的任务被误判为可做种。
		amountLeft := int64(floatAny(m["amount_left"]))
		if rawCompleted, ok := m["completed"]; ok {
			if !boolAny(rawCompleted) && amountLeft == 0 {
				amountLeft = 1
			}
		}
		lowState := strings.ToLower(strings.TrimSpace(state))
		errored := boolAny(m["errored"]) || strings.Contains(lowState, "error") || strings.Contains(lowState, "missing")
		hasUnwanted, hasUnwantedKnown := m["has_unwanted_files"].(bool)
		out = append(out, downloader.Torrent{
			Hash:                  strings.ToLower(strings.TrimSpace(toStringAny(m["hash"]))),
			AltHashes:             snapshotAltHashes(m),
			AddedOn:               int64(floatAny(m["added_on"])),
			Name:                  toStringAny(m["name"]),
			SavePath:              firstString(m, "save_path", "savePath", "download_dir"),
			State:                 state,
			Progress:              percentAny(m["progress"]),
			Category:              toStringAny(m["category"]),
			Tags:                  tagsAny(m["tags"]),
			AmountLeft:            amountLeft,
			Errored:               errored,
			HasUnwantedFiles:      hasUnwanted,
			HasUnwantedFilesKnown: hasUnwantedKnown,
		})
	}
	return out
}

// isTorrentMissingMessage 判断宿主删种失败原因是否为“源任务已不存在”。
// 源任务已经被用户手动删除时，待删源记录应按完成处理而不是永久保留重试。
func isTorrentMissingMessage(msg string) bool {
	m := strings.ToLower(strings.TrimSpace(msg))
	// 必须只匹配“任务/种子不存在”，绝不能把宿主「未找到下载器: X」误判为源任务已删除，
	// 否则下载器被移除时会清空待删队列并误记删源成功。
	if strings.Contains(m, "未找到下载器") || strings.Contains(m, "下载器不存在") || strings.Contains(m, "downloader not found") {
		return false
	}
	for _, needle := range []string{"下载任务不存在", "任务不存在", "种子不存在", "未找到种子", "torrent not found", "no such torrent", "no such task"} {
		if strings.Contains(m, needle) {
			return true
		}
	}
	return false
}

func (p *Plugin) deleteSourceOrHost(ctx context.Context, host *pluginsdk.HostClient, cfg Config, fallback interface {
	DeleteTorrents(context.Context, []string, bool) error
}, hash string, addedOn int64) error {
	if host != nil && cfg.FromDownloader != "" {
		if addedOn <= 0 {
			return errors.New("缺少源任务 added_on，拒绝按 hash 删除，避免误删复用任务")
		}
		generation := addedOn
		ok, msg, err := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{Downloader: cfg.FromDownloader, Hash: hash, AddedOn: &generation, DeleteFiles: false})
		if err != nil {
			return err
		}
		if !ok {
			if msg == "" {
				msg = "宿主未删除种子"
			}
			if isTorrentMissingMessage(msg) {
				// 幂等：源任务已不存在视为删源目标已达成。
				return nil
			}
			return errors.New(msg)
		}
		return nil
	}
	if fallback == nil {
		return errors.New("缺少可用源下载器")
	}
	return errors.New("直连模式不支持带 added_on 的安全删源")
}

func toStringAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(toStringAny(m[k])); s != "" && s != "<nil>" {
			return s
		}
	}
	return ""
}
func tagsAny(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			out = append(out, toStringAny(e))
		}
		return out
	case string:
		return webui.SplitCSV(x)
	}
	return nil
}
func floatAny(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		var f float64
		_, _ = fmt.Sscanf(strings.TrimSpace(x), "%f", &f)
		return f
	}
	return 0
}

func boolAny(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		l := strings.ToLower(strings.TrimSpace(x))
		return l == "true" || l == "1" || l == "yes"
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return false
}

func percentAny(v any) float64 {
	// 宿主 DownloaderSnapshot.progress 固定为 0-100 百分比，必须无条件除以 100；
	// 若按 >1 才除，1% 会被误判为 100% 已完成。
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case float32:
		f = float64(x)
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err == nil {
			f = parsed
		}
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	f /= 100
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

type torrentState struct {
	progress   float64
	state      string
	amountLeft int64
	errored    bool
}

// V3 complete(): 100% progress, zero left, not errored, not checking, and not Transmission status 1/2.
func (s torrentState) readyToSeed() bool {
	state := strings.ToLower(strings.TrimSpace(s.state))
	return s.progress >= 0.999 && s.amountLeft == 0 && !s.errored &&
		state != "1" && state != "2" && state != "error" && state != "missingfiles" &&
		!strings.HasPrefix(state, "check")
}

// V3 excluded(): nopaths are directory prefixes (boundary-safe), not arbitrary substrings.
func matchesExcludePath(savePath string, excludes []string) bool {
	if strings.TrimSpace(savePath) == "" {
		return false
	}
	for _, ex := range excludes {
		if strings.TrimSpace(ex) != "" && isUnderPath(savePath, ex) {
			return true
		}
	}
	return false
}

func cleanTransferPath(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\\", "/")
	if s == "" {
		return ""
	}
	return path.Clean(s)
}

func isUnderPath(p, prefix string) bool {
	p = cleanTransferPath(p)
	prefix = cleanTransferPath(prefix)
	if p == "." || prefix == "." || p == "" || prefix == "" {
		return false
	}
	if prefix == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

type pathMapping struct {
	From string
	To   string
}

// V3 compile_paths(): newline pairs, equal counts, longest source prefix first.
func compilePathMappings(oldRaw, newRaw string) ([]pathMapping, error) {
	olds := webui.SplitLines(oldRaw)
	news := webui.SplitLines(newRaw)
	if len(olds) == 0 && len(news) == 0 {
		return nil, nil
	}
	// V3 __convert_save_path returns the original save path when either root
	// is unset.  Treat a one-sided configuration as "no conversion" rather
	// than rejecting the whole transfer; only two populated roots are paired.
	if len(olds) == 0 || len(news) == 0 {
		return nil, nil
	}
	if len(olds) != len(news) {
		return nil, fmt.Errorf("源目录和目标目录映射行数不一致")
	}
	out := make([]pathMapping, 0, len(olds))
	for i := range olds {
		out = append(out, pathMapping{From: cleanTransferPath(olds[i]), To: cleanTransferPath(news[i])})
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].From) > len(out[j].From) })
	return out, nil
}

func applyPathMapping(savePath string, m pathMapping) string {
	clean := cleanTransferPath(savePath)
	if clean == m.From {
		return m.To
	}
	var rel string
	if m.From == "/" {
		rel = strings.TrimPrefix(clean, "/")
	} else {
		rel = strings.TrimPrefix(clean, m.From+"/")
	}
	if m.To == "/" {
		return "/" + rel
	}
	return m.To + "/" + rel
}

func pendingRemovalKey(pr pendingRemoval) string {
	return strings.ToLower(strings.TrimSpace(pr.Hash)) + "|" +
		strings.ToLower(strings.TrimSpace(pr.SourceDownloader)) + "|" +
		strings.ToLower(strings.TrimSpace(pr.TargetDownloader))
}

func (p *Plugin) addPendingRemoval(_ context.Context, pr pendingRemoval) {
	if pr.Schema < 3 {
		pr.Schema = 3
	}
	if pr.DeleteSource && pr.SourceAddedOn <= 0 {
		pr.GenerationUnknown = true
	}
	pr.Hash = strings.ToLower(strings.TrimSpace(pr.Hash))
	pr.TargetHash = strings.ToLower(strings.TrimSpace(pr.TargetHash))
	if pr.TargetHash == "" {
		pr.TargetHash = pr.Hash
	}
	pr.SourceDownloader = strings.TrimSpace(pr.SourceDownloader)
	pr.TargetDownloader = strings.TrimSpace(pr.TargetDownloader)
	p.mu.Lock()
	if p.pendingRemovals == nil {
		p.pendingRemovals = map[string]pendingRemoval{}
	}
	p.pendingRemovals[pendingRemovalKey(pr)] = pr
	p.pendingDirty = true
	p.pendingVersion++
	p.mu.Unlock()
}

func (p *Plugin) updatePendingRemoval(key string, pr pendingRemoval) {
	p.mu.Lock()
	if p.pendingRemovals == nil {
		p.pendingRemovals = map[string]pendingRemoval{}
	}
	// 仅更新仍存在于队列中的条目，避免与其它路径的移除操作竞争时把已移除条目写回。
	if _, ok := p.pendingRemovals[key]; ok {
		p.pendingRemovals[key] = pr
		p.pendingDirty = true
		p.pendingVersion++
	}
	p.mu.Unlock()
}

func (p *Plugin) removePendingRemoval(_ context.Context, key string) {
	p.mu.Lock()
	if _, ok := p.pendingRemovals[key]; ok {
		delete(p.pendingRemovals, key)
		p.pendingDirty = true
		p.pendingVersion++
	}
	p.mu.Unlock()
}

// supersedeStalePendingGenerations 在待跟踪对账前清理“同源下载器同 hash 但 added_on 已变化”的
// 旧代际删源记录。必须按来源下载器隔离，不能因为其它下载器存在同 hash 任务就清掉本队列；
// 旧记录只停止跟踪，绝不按新任务的代际删源。
func (p *Plugin) supersedeStalePendingGenerations(ctx context.Context, cfg Config, srcList []downloader.Torrent) int {
	srcName := strings.TrimSpace(cfg.FromDownloader)
	addedOn := make(map[string]int64, len(srcList))
	for _, t := range srcList {
		h := strings.ToLower(strings.TrimSpace(t.Hash))
		if h == "" || t.AddedOn <= 0 {
			continue
		}
		addedOn[h] = t.AddedOn
	}
	if len(addedOn) == 0 {
		return 0
	}
	type removedEntry struct{ pr pendingRemoval }
	var removed []removedEntry
	p.mu.Lock()
	for key, pr := range p.pendingRemovals {
		h := strings.ToLower(strings.TrimSpace(pr.Hash))
		cur, ok := addedOn[h]
		if !ok || !pr.DeleteSource || pr.GenerationUnknown || pr.SourceAddedOn <= 0 || pr.SourceAddedOn == cur {
			continue
		}
		source := strings.TrimSpace(pr.SourceDownloader)
		if source != "" && (srcName == "" || !strings.EqualFold(source, srcName)) {
			continue
		}
		delete(p.pendingRemovals, key)
		p.pendingDirty = true
		p.pendingVersion++
		removed = append(removed, removedEntry{pr: pr})
	}
	p.mu.Unlock()
	for _, entry := range removed {
		pr := entry.pr
		p.record(ctx, HistoryItem{
			Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash,
			Status: "旧代际待跟踪已失效", Detail: "源任务 added_on 已变化，旧队列停止跟踪且不删除源任务",
		})
	}
	if len(removed) > 0 {
		pluginsdk.LogInfo("TorrentTransfer 清理旧代际待跟踪记录", map[string]any{"count": len(removed), "source": cfg.FromDownloader})
	}
	return len(removed)
}

// pendingSourceHashSet 返回待跟踪队列中的源 hash 集合，供 runTransfer 跳过已托管的源，避免重复转种。
// 只统计当前源下载器的记录；同 hash 但 added_on 已变化（旧代际）的记录不再阻塞新任务。
func (p *Plugin) pendingSourceHashSet(cfg Config, srcList []downloader.Torrent) map[string]bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.pendingRemovals) == 0 {
		return nil
	}
	srcName := strings.TrimSpace(cfg.FromDownloader)
	addedOn := make(map[string]int64, len(srcList))
	for _, t := range srcList {
		if h := strings.ToLower(strings.TrimSpace(t.Hash)); h != "" && t.AddedOn > 0 {
			addedOn[h] = t.AddedOn
		}
	}
	out := make(map[string]bool, len(p.pendingRemovals))
	for _, pr := range p.pendingRemovals {
		if h := strings.ToLower(strings.TrimSpace(pr.Hash)); h != "" {
			source := strings.TrimSpace(pr.SourceDownloader)
			if source != "" && (srcName == "" || !strings.EqualFold(source, srcName)) {
				continue
			}
			if pr.GenerationUnknown || (pr.DeleteSource && pr.SourceAddedOn <= 0) {
				continue
			}
			if cur, ok := addedOn[h]; ok && pr.SourceAddedOn > 0 && cur != pr.SourceAddedOn {
				continue
			}
			out[h] = true
		}
	}
	return out
}

func hashAliasKey(sourceHash, targetName string) string {
	return strings.ToLower(strings.TrimSpace(sourceHash)) + "|" + strings.ToLower(strings.TrimSpace(targetName))
}

func parseHashAliasKey(key string) (sourceHash, targetName string, ok bool) {
	idx := strings.IndexByte(key, '|')
	if idx <= 0 || idx == len(key)-1 {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(key[:idx])), strings.TrimSpace(key[idx+1:]), true
}

// pruneHashAliasesLocked 按最近更新时间裁剪别名缓存，避免 KV 无限增长；调用方必须持有 p.mu。
func (p *Plugin) pruneHashAliasesLocked() {
	if len(p.hashAliases) <= maxHashAliases {
		return
	}
	type entry struct {
		key     string
		updated int64
	}
	list := make([]entry, 0, len(p.hashAliases))
	for k, v := range p.hashAliases {
		list = append(list, entry{key: k, updated: v.UpdatedAt})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].updated > list[j].updated })
	for _, e := range list[maxHashAliases:] {
		delete(p.hashAliases, e.key)
	}
}

// rememberHashAlias 记录源 hash 在指定目标下载器上的实际 hash（仅 Hybrid 等 hash 不同场景）。
func (p *Plugin) rememberHashAlias(sourceHash, targetName, targetHash string) {
	src := strings.ToLower(strings.TrimSpace(sourceHash))
	tgt := strings.ToLower(strings.TrimSpace(targetHash))
	name := strings.TrimSpace(targetName)
	if src == "" || tgt == "" || name == "" || src == tgt || !validTorrentHash(src) || !validTorrentHash(tgt) {
		return
	}
	p.mu.Lock()
	if p.hashAliases == nil {
		p.hashAliases = map[string]hashAlias{}
	}
	p.hashAliases[hashAliasKey(src, name)] = hashAlias{TargetHash: tgt, UpdatedAt: time.Now().Unix()}
	p.aliasesDirty = true
	p.pruneHashAliasesLocked()
	p.mu.Unlock()
}

// hashAliasSnapshot 返回别名缓存副本，供 runTransfer 预置目标快照状态。
func (p *Plugin) hashAliasSnapshot() map[string]hashAlias {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.hashAliases) == 0 {
		return nil
	}
	out := make(map[string]hashAlias, len(p.hashAliases))
	for k, v := range p.hashAliases {
		out[k] = v
	}
	return out
}

// flushHashAliases 将别名缓存一次性落盘；失败时保留脏标记等待下一轮重试。
func (p *Plugin) flushHashAliases(ctx context.Context) {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	if !p.aliasesDirty {
		p.mu.Unlock()
		return
	}
	host := p.host
	if host == nil {
		p.mu.Unlock()
		return
	}
	cp := make(map[string]hashAlias, len(p.hashAliases))
	for k, v := range p.hashAliases {
		cp[k] = v
	}
	p.aliasesDirty = false
	p.mu.Unlock()
	if err := host.KVSet(ctx, kvHashAliases, cp); err != nil {
		p.mu.Lock()
		p.aliasesDirty = true
		p.mu.Unlock()
	}
}

// flushPendingRemovals 将待跟踪队列一次性落盘；失败时保留脏标记等待下一次刷新重试。
func (p *Plugin) flushPendingRemovals(ctx context.Context) {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	if !p.pendingDirty {
		p.mu.Unlock()
		return
	}
	host := p.host
	if host == nil {
		p.mu.Unlock()
		return
	}
	cp := make(map[string]pendingRemoval, len(p.pendingRemovals))
	for k, v := range p.pendingRemovals {
		cp[k] = v
	}
	p.pendingDirty = false
	p.mu.Unlock()
	if err := host.KVSet(ctx, kvPendingRemovals, cp); err != nil {
		p.mu.Lock()
		p.pendingDirty = true
		p.mu.Unlock()
	}
}

// reconcilePendingRemovals 对应 V3 check_queue：按条目的目标下载器校验目标是否已完成校验，
// 完成后按 AutoStart/DeleteSource 执行自动开始与删除源任务（保留数据文件）。
// 目标缺失/持续未就绪超时/异常时仅退出跟踪队列并记录运行记录，绝不删除源任务。
func (p *Plugin) reconcilePendingRemovals(ctx context.Context, host *pluginsdk.HostClient, cfg Config, hostTargets map[string]targetSnapshot, dstStates map[string]torrentState, fallback interface {
	DeleteTorrents(context.Context, []string, bool) error
}) (int, map[string]bool) {
	removedHashes := map[string]bool{}
	p.mu.RLock()
	if len(p.pendingRemovals) == 0 {
		p.mu.RUnlock()
		return 0, removedHashes
	}
	snapshot := make(map[string]pendingRemoval, len(p.pendingRemovals))
	for k, v := range p.pendingRemovals {
		snapshot[k] = v
	}
	p.mu.RUnlock()

	if host != nil && len(hostTargets) == 0 {
		// 本轮下载器快照获取失败（无任何目标快照）：保留全部待跟踪条目，避免误判为目标下载器不存在而清空队列。
		return 0, removedHashes
	}
	removed := 0
	for key, pr := range snapshot {
		hashKey := strings.ToLower(strings.TrimSpace(pr.Hash))
		if hashKey == "" {
			p.removePendingRemoval(ctx, key)
			continue
		}
		if !validTorrentHash(hashKey) {
			p.removePendingRemoval(ctx, key)
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "无效Hash停止跟踪", Detail: "待跟踪记录包含无效 torrent hash，已清理且未删除源任务"})
			continue
		}
		pr.Hash = hashKey
		targetHash := strings.ToLower(strings.TrimSpace(pr.TargetHash))
		if targetHash == "" || !validTorrentHash(targetHash) {
			targetHash = hashKey
		}
		pr.TargetHash = targetHash
		target := strings.TrimSpace(pr.TargetDownloader)
		if target == "" {
			target = strings.TrimSpace(cfg.ToDownloader)
		}
		source := strings.TrimSpace(pr.SourceDownloader)
		if source == "" {
			source = strings.TrimSpace(cfg.FromDownloader)
		}

		var (
			st       torrentState
			present  bool
			targetOK bool
		)
		if host != nil {
			ts, ok := hostTargets[strings.ToLower(target)]
			if !ok {
				// 目标下载器已不在宿主配置中：停止跟踪，但绝不删除源任务。
				p.removePendingRemoval(ctx, key)
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "目标下载器不存在停止跟踪", Detail: "未删除源任务"})
				continue
			}
			if ts.err != "" {
				// 目标下载器暂时读取失败：保持队列等待下一轮，不误判为缺失；连续失败过多则停止跟踪（绝不删源）。
				pr.ReadErrors++
				if pr.ReadErrors >= maxPendingReadErrors {
					p.removePendingRemoval(ctx, key)
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "目标读取失败停止跟踪", Detail: fmt.Sprintf("连续 %d 次读取目标下载器失败（%s），已停止跟踪且未删除源任务", pr.ReadErrors, redactErrorText(ts.err))})
					continue
				}
				p.updatePendingRemoval(key, pr)
				continue
			}
			if pr.ReadErrors != 0 {
				pr.ReadErrors = 0
				p.updatePendingRemoval(key, pr)
			}
			targetOK = ts.ok
			st, present = ts.states[targetHash]
		} else {
			if target != "" && strings.TrimSpace(cfg.ToDownloader) != "" && !strings.EqualFold(target, strings.TrimSpace(cfg.ToDownloader)) {
				// 直连模式只掌握当前配置的目标下载器快照，其它目标条目留待宿主模式或配置切回后处理。
				continue
			}
			targetOK = true
			st, present = dstStates[targetHash]
		}
		if !targetOK {
			continue
		}
		if !present {
			// V3 check_row：目标为 None -> missing，退出活动队列且绝不删源。
			// 首次缺失先允许一次重查，避免刚提交后快照短暂未收录造成误判。
			pr.MissingChecks++
			if pr.MissingChecks < maxPendingMissing {
				p.updatePendingRemoval(key, pr)
				continue
			}
			p.removePendingRemoval(ctx, key)
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "目标已缺失停止跟踪", Detail: "目标下载器中未找到该任务，已停止跟踪且未删除源任务"})
			continue
		}
		if pr.MissingChecks != 0 {
			pr.MissingChecks = 0
			p.updatePendingRemoval(key, pr)
		}
		if !st.readyToSeed() {
			if st.errored {
				// V3 attention：目标异常退出活动队列，保留源任务等待人工处理。
				p.removePendingRemoval(ctx, key)
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "目标异常停止跟踪", Detail: "目标任务异常，已停止跟踪且未删除源任务"})
				continue
			}
			pr.Waits++
			if pr.Waits >= maxPendingWaits {
				p.removePendingRemoval(ctx, key)
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "等待超时停止跟踪", Detail: fmt.Sprintf("连续 %d 次检查目标仍未完成校验，已停止跟踪且未删除源任务", pr.Waits)})
				continue
			}
			p.updatePendingRemoval(key, pr)
			continue
		}

		// 目标已校验完成：先按需自动开始（V3 _finalize_checked_seed）。
		if host != nil && pr.AutoStart && target != "" {
			res, serr := host.ControlTorrents(ctx, pluginsdk.ControlTorrentsRequest{
				Downloader: target, Hashes: []string{targetHash}, Action: "start",
			})
			if serr != nil || res == nil || !res.Success {
				// 自动开始失败必须保留待跟踪状态与源任务；记录失败次数并在超出上限后停止跟踪（绝不删源）。
				pr.Waits++
				if pr.Waits >= maxPendingWaits {
					p.removePendingRemoval(ctx, key)
					detail := fmt.Sprintf("连续 %d 次自动开始失败，已停止跟踪且未删除源任务", pr.Waits)
					if serr != nil {
						detail += "：" + redactErrorText(serr.Error())
					} else if res != nil && strings.TrimSpace(res.Message) != "" {
						detail += "：" + redactErrorText(res.Message)
					}
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "自动开始失败停止跟踪", Detail: detail})
					continue
				}
				p.updatePendingRemoval(key, pr)
				continue
			}
		}
		if !pr.DeleteSource {
			// 仅需自动开始：start 成功后完成本条目，不删除源任务。
			p.removePendingRemoval(ctx, key)
			removedHashes[hashKey] = true
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "校验完成自动开始", Detail: "目标下载器校验通过并已开始做种"})
			continue
		}
		if pr.GenerationUnknown {
			p.removePendingRemoval(ctx, key)
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "旧待跟踪记录需人工确认", Detail: "旧记录缺少 source_added_on，已停止自动删源，避免 hash 复用误删"})
			continue
		}

		var derr error
		sourceAlreadyGone := false
		if host != nil && source != "" {
			if pr.SourceAddedOn <= 0 {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "缺少源任务代际，拒绝删源", Detail: "待跟踪记录没有 source_added_on，已保留队列以避免 hash 复用误删"})
				continue
			}
			generation := pr.SourceAddedOn
			okDel, msg, err := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{Downloader: source, Hash: pr.Hash, AddedOn: &generation, DeleteFiles: false})
			if err != nil {
				derr = err
			} else if !okDel {
				if msg == "" {
					msg = "宿主未删除种子"
				}
				if isTorrentMissingMessage(msg) {
					// 源任务已被手动删除：删除目标已达成，清掉待删记录，避免永久残留重试。
					sourceAlreadyGone = true
				} else {
					derr = errors.New(msg)
				}
			}
		} else if host == nil && fallback != nil && (source == "" || strings.TrimSpace(cfg.FromDownloader) == "" || strings.EqualFold(source, strings.TrimSpace(cfg.FromDownloader))) {
			derr = errors.New("直连模式不支持带 added_on 的安全删源")
		} else {
			// 无法确定源下载器或缺少删除通道：保留条目下一轮重试，绝不误删。
			continue
		}
		if derr != nil {
			// 源任务暂时无法删除：保持队列下一轮重试；连续失败过多则停止跟踪并记录（绝不误删其它任务）。
			pr.DeleteFails++
			if pr.DeleteFails >= maxPendingDeleteFails {
				p.removePendingRemoval(ctx, key)
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: "删除源任务失败停止跟踪", Detail: fmt.Sprintf("连续 %d 次删除源任务失败（%s），已停止跟踪，请人工检查源下载器", pr.DeleteFails, redactErrorText(derr.Error()))})
				continue
			}
			p.updatePendingRemoval(key, pr)
			continue
		}
		p.removePendingRemoval(ctx, key)
		removed++
		removedHashes[hashKey] = true
		detail := "目标下载器校验通过并开始做种，已删除源任务（保留数据文件）"
		status := "校验完成删除源"
		if sourceAlreadyGone {
			detail = "目标下载器校验通过，源任务已不存在，已清理待删源记录"
			status = "校验完成清理待删源"
		}
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Name: pr.Name, Hash: pr.Hash, Status: status, Detail: detail})
	}
	return removed, removedHashes
}

// checkPendingQueue 由 /recheck 定时任务与手动动作触发：仅校验待跟踪队列，不执行新的批量转移。
func (p *Plugin) checkPendingQueue(ctx context.Context) (string, error) {
	// 主转移任务执行中时跳过队列检查（每轮转移开始前已执行一次对账），避免 cron/手动触发长时间排队等待。
	if !p.runMu.TryLock() {
		return "转移任务正在执行中，跳过本次队列检查", nil
	}
	defer p.runMu.Unlock()
	defer func() {
		flushCtx := context.WithoutCancel(ctx)
		p.flushHistory(flushCtx)
		p.flushPendingRemovals(flushCtx)
	}()

	p.mu.RLock()
	pendingCount := len(p.pendingRemovals)
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	pluginsdk.LogInfo("TorrentTransfer 开始检查待跟踪队列", map[string]any{"pending": pendingCount})
	if pendingCount == 0 {
		return "没有待跟踪的转移任务", nil
	}

	if host != nil {
		callCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		snaps, err := host.ListDownloaders(callCtx)
		cancel()
		if err != nil {
			return "", fmt.Errorf("获取宿主下载器失败: %w", err)
		}
		hostTargets := buildTargetSnapshots(snaps)
		removed, _ := p.reconcilePendingRemovals(ctx, host, cfg, hostTargets, nil, nil)
		p.mu.RLock()
		left := len(p.pendingRemovals)
		p.mu.RUnlock()
		pluginsdk.LogInfo("TorrentTransfer 待跟踪队列检查完成", map[string]any{
			"pending": pendingCount, "processed": pendingCount - left, "removed": removed, "left": left,
		})
		return fmt.Sprintf("已检查待跟踪任务：处理 %d 个，校验完成删源 %d 个，剩余跟踪 %d 个", pendingCount-left, removed, left), nil
	}

	// 直连模式：按旧版直连下载器配置构造客户端，仅处理属于当前配置的待跟踪条目。
	if strings.TrimSpace(cfg.FromHost) == "" || strings.TrimSpace(cfg.ToHost) == "" {
		return "未配置可用的下载器，跳过待跟踪检查", nil
	}
	fromDL, err := downloader.New(downloader.Config{Type: cfg.FromType, Host: cfg.FromHost, Username: cfg.FromUser, Password: cfg.FromPass})
	if err != nil {
		return "", fmt.Errorf("初始化源下载器失败: %w", err)
	}
	toDL, err := downloader.New(downloader.Config{Type: cfg.ToType, Host: cfg.ToHost, Username: cfg.ToUser, Password: cfg.ToPass})
	if err != nil {
		return "", fmt.Errorf("初始化目标下载器失败: %w", err)
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	dstList, lerr := toDL.ListTorrents(callCtx)
	cancel()
	if lerr != nil {
		return "", fmt.Errorf("获取目标下载器种子失败: %w", lerr)
	}
	dstStates := map[string]torrentState{}
	for _, t := range dstList {
		h := strings.ToLower(strings.TrimSpace(t.Hash))
		if h == "" {
			continue
		}
		dstStates[h] = torrentState{progress: t.Progress, state: t.State, amountLeft: t.AmountLeft, errored: t.Errored}
	}
	removed, _ := p.reconcilePendingRemovals(ctx, nil, cfg, nil, dstStates, fromDL)
	p.mu.RLock()
	left := len(p.pendingRemovals)
	p.mu.RUnlock()
	pluginsdk.LogInfo("TorrentTransfer 待跟踪队列检查完成", map[string]any{
		"pending": pendingCount, "processed": pendingCount - left, "removed": removed, "left": left, "mode": "direct",
	})
	return fmt.Sprintf("已检查待跟踪任务：处理 %d 个，校验完成删源 %d 个，剩余跟踪 %d 个", pendingCount-left, removed, left), nil
}

func (p *Plugin) transferViaHostOrClient(ctx context.Context, hash string, host *pluginsdk.HostClient, cfg Config, fallback interface {
	AddTorrent(context.Context, downloader.AddOptions) error
}, opts downloader.AddOptions) (alreadyExists bool, targetHash string, err error) {
	alreadyExists, targetHash, _, err = p.transferViaHostDetailed(ctx, hash, host, cfg, fallback, opts)
	return alreadyExists, targetHash, err
}

// transferViaHostDetailed 直接面向最新宿主（#609/#632/#635 修复后）的 TransferTorrent 契约：
// 入种成功但显式 recheck 失败返回 HTTP 200 + Success:true + Hash 保留 + Rechecked:false + 告警 Message。
// #635（downloader.transfer.warning_code.v1）起响应可携带结构化 WarningCode：
//
//	selection_guard_failed > already_exists_selection_kept > start_failed > recheck_failed
//
// 有 WarningCode 时优先按其分支判定；缺失时回退既有中文 Message 文本匹配（兼容未宣告该能力位的宿主）。
// 处理原则：不当入种失败重发 TransferTorrent（避免重复入种），也不忽略 Rechecked:false：
//   - Message 为驱动不支持显式 recheck：属正常驱动能力降级，返回成功交由队列按种子实际状态跟踪；
//   - 其它 Rechecked:false（含 warning_code=recheck_failed）：对目标 hash 有界补发一次 ControlTorrents(recheck)；
//     补发仍失败则返回 transferWarning（err 仍为 nil），由上层记录部分成功告警并保留 fail-closed 待跟踪队列。
//   - #632 非原子排除路径（qB/rTorrent/含 .pad Hybrid 目标）文件勾选对齐失败（warning_code=selection_guard_failed）：
//     宿主保持目标暂停、未启动且跳过 recheck，此处不补发重检，透传告警，由上层跳过自动开始/删源队列并保留源任务。
//   - 其余宿主告警（如 already_exists_selection_kept、start_failed、加种告警）脱敏后作为 transferWarning 透传记录。
func (p *Plugin) transferViaHostDetailed(ctx context.Context, hash string, host *pluginsdk.HostClient, cfg Config, fallback interface {
	AddTorrent(context.Context, downloader.AddOptions) error
}, opts downloader.AddOptions) (alreadyExists bool, targetHash, transferWarning string, err error) {
	if host == nil || cfg.FromDownloader == "" || cfg.ToDownloader == "" {
		if fallback == nil {
			return false, "", "", errors.New("缺少可用目标下载器")
		}
		return false, "", "", fallback.AddTorrent(ctx, opts)
	}
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" {
		hash = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(opts.FileName, ".torrent")))
	}
	// skip_checking 仅 qBittorrent 支持；Transmission 添加后会自行校验，其它驱动（qB/rTorrent）在未跳过校验时显式请求 recheck。
	recheck := !opts.SkipChecking && !isTransmissionType(cfg.ToType)
	req := pluginsdk.TransferTorrentRequest{
		SourceDownloader: cfg.FromDownloader,
		TargetDownloader: cfg.ToDownloader,
		Hash:             hash,
		SavePath:         opts.SavePath,
		Paused:           opts.Paused,
		SkipChecking:     opts.SkipChecking,
		Recheck:          recheck,
		Tags:             opts.Tags,
		Category:         opts.Category,
	}
	resp, err := host.TransferTorrent(ctx, req)
	if err != nil {
		// 最新宿主下 TransferTorrent 返回非 2xx/裸错即代表未确认入种成功，不再发送 Recheck=false 探测请求。
		return false, "", "", err
	}
	if resp == nil {
		return false, "", "", errors.New("宿主转种响应为空")
	}
	actualHash := ""
	if h := strings.ToLower(strings.TrimSpace(resp.Hash)); validTorrentHash(h) {
		actualHash = h
	}
	// #635 结构化 warning_code：优先使用稳定告警码分支判定，缺失时回退中文 Message 文本匹配旧宿主。
	warnCode := strings.TrimSpace(resp.WarningCode)
	recheckUnsupported := isExplicitRecheckUnsupported(resp.Message)
	selectionGuardFailed := warnCode == pluginsdk.TransferWarningSelectionGuardFailed ||
		(warnCode == "" && isHostSelectionGuardWarning(resp.Message))
	// 宿主回执 Message 为 "ok"/空 表示无告警；其余告警（如 selection_guard_failed、already_exists_selection_kept、
	// start_failed、加种告警等）必须脱敏后透传给上层记录，不能因重检成功而被丢弃。
	// "不支持显式 recheck" 属正常驱动能力降级：当 warning_code 仅为 recheck_failed 且文案表明驱动不支持时，
	// 不将其作为告警刷历史；若存在更高优先级告警码（如 selection_guard_failed/start_failed）则保留其文案。
	hostWarn := ""
	if msg := strings.TrimSpace(resp.Message); msg != "" && !strings.EqualFold(msg, "ok") {
		dropUnsupported := recheckUnsupported && (warnCode == "" || warnCode == pluginsdk.TransferWarningRecheckFailed)
		if !dropUnsupported {
			hostWarn = redactErrorText(msg)
		}
	}
	if hostWarn == "" && warnCode != "" {
		if !(warnCode == pluginsdk.TransferWarningRecheckFailed && recheckUnsupported) {
			hostWarn = transferWarningFallbackText(warnCode)
		}
	}
	if selectionGuardFailed && !isHostSelectionGuardWarning(hostWarn) {
		// 保证上层 selectionUncertain 判定只依赖稳定标记短语，不受宿主具体文案调整影响。
		base := transferWarningFallbackText(pluginsdk.TransferWarningSelectionGuardFailed)
		if hostWarn != "" {
			base += "：" + hostWarn
		}
		hostWarn = base
	}
	if resp.AlreadyExists {
		return true, actualHash, hostWarn, nil
	}
	if !resp.Success {
		msg := resp.Message
		if msg == "" {
			msg = "宿主转种失败"
		}
		return false, "", "", fmt.Errorf("宿主转种失败: %s", msg)
	}
	// 宿主 #632 非原子排除路径的文件勾选对齐失败（#635 warning_code=selection_guard_failed）：
	// 目标保持暂停、未启动且未触发 recheck；不得补发 recheck，交由上层记录告警并跳过自动开始/删源。
	if selectionGuardFailed {
		return false, actualHash, hostWarn, nil
	}
	if !req.Recheck || resp.Rechecked || recheckUnsupported {
		return false, actualHash, hostWarn, nil
	}
	// 入种已成功（Success:true），仅显式重检触发失败：有界补发一次重检，绝不重复 TransferTorrent/AddTorrent。
	recheckHash := actualHash
	if recheckHash == "" {
		recheckHash = hash
	}
	ctrlCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	_, ctrlErr := host.ControlTorrents(ctrlCtx, pluginsdk.ControlTorrentsRequest{
		Downloader: cfg.ToDownloader, Hashes: []string{recheckHash}, Action: "recheck",
	})
	cancel()
	if ctrlErr == nil {
		// 补发重检成功：宿主原告警（recheck 触发失败）已被补偿闭环，按干净成功处理，避免每次补偿都刷告警。
		return false, actualHash, "", nil
	}
	warn := "入种成功但重检未完成，补发重检仍失败: " + redactErrorText(ctrlErr.Error())
	if hostWarn != "" {
		warn += "（宿主告警: " + hostWarn + "）"
	}
	return false, actualHash, warn, nil
}

func isExplicitRecheckUnsupported(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "不支持显式 recheck")
}

// transferWarningFallbackText 将宿主 #635 结构化 warning_code 映射为内置中文告警文案：
// 宿主回执 Message 为空或省略时作为兜底；未知告警码返回空串（仅透传宿主 Message）。
func transferWarningFallbackText(code string) string {
	switch strings.TrimSpace(code) {
	case pluginsdk.TransferWarningSelectionGuardFailed:
		return "目标种子文件勾选继承失败，目标保持暂停、未自动启动"
	case pluginsdk.TransferWarningAlreadyExistsSelectionKept:
		return "目标种子已存在，未覆盖其现有文件勾选状态"
	case pluginsdk.TransferWarningStartFailed:
		return "目标种子已完成入种与文件勾选继承，但恢复启动失败"
	case pluginsdk.TransferWarningRecheckFailed:
		return "目标种子已入种，但显式重检触发失败"
	default:
		return ""
	}
}

// isHostSelectionGuardWarning 判断宿主 TransferTorrent 成功回执告警是否为 #632 非原子排除路径
// （qB/rTorrent/含 .pad 的 Hybrid 目标）的文件勾选对齐失败：宿主已保持目标暂停、未启动且未触发 recheck。
// 该函数同时用于 #635 warning_code=selection_guard_failed 的统一标记与旧宿主中文文案兜底。
func isHostSelectionGuardWarning(msg string) bool {
	return strings.Contains(msg, "保持暂停、未自动启动")
}

// isHostExportFailure 判断 TransferTorrent 失败是否源于源种子无法由宿主导出（旧版 qBittorrent 无
// /torrents/export 端点、导出失败或导出内容无效）；此类错误可回退读取本地种子备份后经宿主加种。
func isHostExportFailure(errText string) bool {
	low := strings.ToLower(strings.TrimSpace(errText))
	if low == "" {
		return false
	}
	for _, needle := range []string{"导出种子", "不支持远端导出", "torrents/export", "export torrent", "exporting torrent"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// transferViaLocalTorrent 在宿主导出不可用时回退读取本地 .torrent（缺少 announce 时按 qB
// .fastresume 恢复 tracker），再经宿主受控 AddTorrent 写入目标，并按原语义补发 recheck。
func (p *Plugin) transferViaLocalTorrent(ctx context.Context, host *pluginsdk.HostClient, cfg Config, hash string, opts downloader.AddOptions) (alreadyExists bool, targetHash string, err error) {
	if host == nil {
		return false, "", errors.New("宿主桥接不可用")
	}
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" {
		return false, "", errors.New("缺少有效的源种子 hash")
	}
	if strings.TrimSpace(cfg.FromTorrentPath) == "" {
		return false, "", errors.New("未配置源种子文件路径")
	}
	raw, err := loadTorrentBytes(cfg.FromTorrentPath, hash, isQBitType(cfg.FromType))
	if err != nil {
		return false, "", err
	}
	resp, err := host.AddTorrent(ctx, pluginsdk.AddTorrentRequest{
		Downloader:    cfg.ToDownloader,
		TorrentBase64: base64.StdEncoding.EncodeToString(raw),
		FileName:      hash + ".torrent",
		SavePath:      opts.SavePath,
		Category:      opts.Category,
		Tags:          opts.Tags,
		Paused:        opts.Paused,
		SkipChecking:  opts.SkipChecking,
	})
	if err != nil {
		return false, "", err
	}
	if resp == nil {
		return false, "", errors.New("宿主加种响应为空")
	}
	actualHash := ""
	if h := strings.ToLower(strings.TrimSpace(resp.Hash)); validTorrentHash(h) {
		actualHash = h
	}
	if resp.AlreadyExists {
		return true, actualHash, nil
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "宿主加种失败"
		}
		return false, "", errors.New(msg)
	}
	// 与 TransferTorrent 一致：非 Transmission 目标且未跳过校验时补发 recheck；
	// Transmission 入种后自动校验。
	if !opts.SkipChecking && !isTransmissionType(cfg.ToType) && actualHash != "" {
		_, _ = host.ControlTorrents(ctx, pluginsdk.ControlTorrentsRequest{
			Downloader: cfg.ToDownloader, Hashes: []string{actualHash}, Action: "recheck",
		})
	}
	return false, actualHash, nil
}

// V3 error_text(): URLs may contain tracker passkeys; never persist them in history.
func redactErrorText(msg string) string {
	re := regexp.MustCompile(`https?://\S+`)
	s := re.ReplaceAllString(strings.TrimSpace(msg), "[url]")
	if utf8.RuneCountInString(s) > 240 {
		rs := []rune(s)
		s = string(rs[:240])
	}
	return s
}

func isTransmissionType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "tr", "transmission":
		return true
	}
	return false
}

func isQBitType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "qb", "qbittorrent":
		return true
	}
	return false
}

func chooseDownloaderLabel(name, typ string) string {
	if strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if strings.TrimSpace(typ) != "" {
		return strings.TrimSpace(typ)
	}
	return "未知下载器"
}

func validTorrentHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// loadTorrentBytes mirrors the upstream QB path: decode the torrent first and,
// when its announce field is empty, restore tracker metadata from the matching
// qBittorrent .fastresume file before uploading it.  The standalone bencode
// package is the Go equivalent of upstream fast-bencode/torrentool fallback.
func loadTorrentBytes(root, hash string, qbSource bool) ([]byte, error) {
	root = strings.TrimSpace(root)
	hash = strings.TrimSpace(hash)
	if root == "" || hash == "" {
		return nil, errors.New("未配置源种子文件路径或 torrent hash")
	}
	torrentPath := filepath.Join(root, hash+".torrent")
	raw, err := os.ReadFile(torrentPath)
	if err != nil {
		return nil, fmt.Errorf("未找到种子文件: %s", torrentPath)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("读取种子文件失败: %s", torrentPath)
	}
	if len(raw) > maxTorrentBytes {
		return nil, fmt.Errorf("种子文件超过大小限制: %s", torrentPath)
	}
	if !qbSource {
		return raw, nil
	}
	decoded, err := bencode.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("解析种子文件 %s 失败: %w", torrentPath, err)
	}
	torrentMain, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("解析种子文件 %s 失败: 顶层不是字典", torrentPath)
	}
	if announce, _ := torrentMain["announce"].(string); strings.TrimSpace(announce) != "" {
		return raw, nil
	}

	resumePath := filepath.Join(root, hash+".fastresume")
	resumeRaw, err := os.ReadFile(resumePath)
	if err != nil {
		return nil, fmt.Errorf("种子未发现 tracker 且 fastresume 文件不存在: %s", resumePath)
	}
	if len(resumeRaw) == 0 || len(resumeRaw) > maxTorrentBytes {
		return nil, fmt.Errorf("读取 fastresume 文件失败: %s", resumePath)
	}
	resumeDecoded, err := bencode.Decode(resumeRaw)
	if err != nil {
		return nil, fmt.Errorf("解析 fastresume 文件 %s 失败: %w", resumePath, err)
	}
	resume, ok := resumeDecoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("解析 fastresume 文件 %s 失败: 顶层不是字典", resumePath)
	}
	trackers, ok := resume["trackers"].([]any)
	if !ok || len(trackers) == 0 {
		return nil, fmt.Errorf("fastresume 文件缺少 tracker 信息: %s", resumePath)
	}
	first, ok := trackers[0].([]any)
	if !ok || len(first) == 0 {
		return nil, fmt.Errorf("fastresume 文件缺少 tracker 信息: %s", resumePath)
	}
	announce, ok := first[0].(string)
	if !ok || strings.TrimSpace(announce) == "" {
		return nil, fmt.Errorf("fastresume 文件缺少 tracker 信息: %s", resumePath)
	}
	torrentMain["announce"] = announce
	if len(trackers) > 1 || len(first) > 1 {
		torrentMain["announce-list"] = trackers
	}
	out, err := bencode.Encode(torrentMain)
	if err != nil {
		return nil, fmt.Errorf("补充 tracker 后编码种子失败: %w", err)
	}
	return out, nil
}

func sameDownloader(c Config) bool {
	fromName, toName := strings.TrimSpace(c.FromDownloader), strings.TrimSpace(c.ToDownloader)
	if fromName != "" && toName != "" {
		return strings.EqualFold(fromName, toName)
	}
	from, to := strings.TrimRight(strings.TrimSpace(c.FromHost), "/"), strings.TrimRight(strings.TrimSpace(c.ToHost), "/")
	return from != "" && to != "" && strings.EqualFold(strings.TrimSpace(c.FromType), strings.TrimSpace(c.ToType)) && strings.EqualFold(from, to)
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "TorrentTransfer 退出异常: %v\n", err)
		os.Exit(1)
	}
}
