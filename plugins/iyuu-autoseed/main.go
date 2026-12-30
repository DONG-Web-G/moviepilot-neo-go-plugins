package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	htmlpkg "html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/bencode"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/cookiecloud"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/downloader"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/webui"
)

const (
	pluginVersion = "1.0.44"
	iyuuVersion   = "8.2.0"
	kvHistoryKey  = "history"
	kvLastRunKey  = "last_run_stats"
	kvCacheKey    = "reseed_done_hashes"
	kvErrKey      = "reseed_error_hashes"      // 临时失败缓存（可重试）
	kvPermErrKey  = "reseed_perm_error_hashes" // 永久失败缓存（种子不存在等，不再重试）
	kvRateKey     = "site_rate_times"          // 单站取种限频：各站最近 24h 取种时间戳
	kvHostRateKey = "host_site_rate_times"     // 宿主站点访问频率流控窗口：各宿主站点最近窗口内请求时间戳
	kvRecheckKey  = "recheck_state"            // 待校验队列与已补发记录（重启后继续自动开始）
	maxHistory    = 200
	maxDoneSet    = 10000 // 已辅种缓存上限，避免 KV 无限膨胀
	maxErrCache   = 2000  // 失败缓存上限
	maxDetail     = 200   // 单次运行明细行上限
	// siteRequestGap 同一站点的候选下载最小间隔，降低被站点流控的概率。
	siteRequestGap = 1200 * time.Millisecond
	// maxTorrentBytes 单个 .torrent 允许的最大体积（与宿主 /downloaders/add 的 10 MiB 上限一致）。
	maxTorrentBytes = 10 << 20
	// iyuuRequestAttempts IYUU API 单次调用的常规尝试次数（含首发），对齐上游 V3 的 attempts=2。
	iyuuRequestAttempts = 2
)

var iyuuBaseURL = "https://2025.iyuu.cn"

// IYUU API 容错参数（对齐上游 V3 iyuu_helper）：
//   - 显式 60 秒超时，避免整点高峰期被宿主默认 20 秒超时误杀；
//   - 完全无响应（读超时/连接重置）时等待 2 秒补打一次；
//   - 频控按 10/20/30 秒退避，且不占用常规重试次数；
//   - 独立成变量便于离线单测注入短超时，生产默认值不变。
var (
	iyuuHTTPTimeout      = 60 * time.Second
	iyuuRetryBackoff     = 2 * time.Second
	iyuuThrottleBackoffs = []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second}
	iyuuWait             = sleepWithContext

	// errIYUUNoResponse 标记请求完全未拿到响应（超时、连接重置/拒绝、响应体读取中断）。
	errIYUUNoResponse = errors.New("IYUU 请求未获取到响应")
)

type Config struct {
	Enabled         bool   `json:"enabled"`
	Notify          bool   `json:"notify"`
	Cron            string `json:"cron"`
	Token           string `json:"token"`
	SkipVerify      bool   `json:"skipverify"`
	AutoStart       bool   `json:"auto_start"`
	ReuseSavePath   bool   `json:"reuse_save_path"`
	AddHostToTag    bool   `json:"addhosttotag"`
	LabelsAfterSeed string `json:"labelsafterseed"`
	NoLabels        string `json:"nolabels"`
	NoPaths         string `json:"nopaths"` // 不辅种数据文件目录，每行一个（V3 语义）
	Size            string `json:"size"`    // 辅种体积大于(GB)，空为不限（V3 语义）
	// V3 配置项（与截图布局一致）
	ClearCache     bool   `json:"clearcache"`            // 清除缓存后运行（一次性）
	OnlyOnce       bool   `json:"onlyonce"`              // 立即运行一次（一次性）
	DeleteMissing  bool   `json:"delete_missing_seeds"`  // 清理本地文件缺失的死辅种(保留文件)
	MissingProtect string `json:"missing_protect_hours"` // 死辅种清理保护期(小时)
	SeparateDown   string `json:"separate_downloader"`   // 主辅分离：单独指定辅种下载器
	SiteRateLimit  string `json:"site_rate_limit"`       // 单站取种限频
	CategoryAfter  string `json:"categoryafterseed"`     // 辅种后增加分类
	CategoryReuse  bool   `json:"category_reuse"`        // 分类复用(仅QB有效)
	// 始终复用 Neo 宿主已配置的下载器与站点（宿主桥接），插件内不再提供地址/账号/密码。
	HostDownloaders string `json:"host_downloaders"` // 可选：选中的宿主下载器名称（逗号分隔，空=全部）
	HostSites       string `json:"host_sites"`       // 可选：选中的宿主站点 ID（逗号分隔，空=全部）
	// 以下为旧版隐藏配置，仅作运行时兼容回退（UI 不再提供入口）；保存配置时若未提交则保留原值。
	CookieCloudURL      string `json:"cookiecloud_url"`
	CookieCloudUUID     string `json:"cookiecloud_uuid"`
	CookieCloudPassword string `json:"cookiecloud_password"`
	SitePasskeys        string `json:"site_passkeys"` // 每行: 域名|passkey
}

type HistoryItem struct {
	Time     string `json:"time"`
	Site     string `json:"site"`
	Torrent  string `json:"torrent"`
	InfoHash string `json:"info_hash"`
	Status   string `json:"status"`
}

// recheckState 持久化待校验队列：宿主重启/插件更新后仍能在校验完成时自动开始做种。
// 新格式 Owners 的键为复合键 "<lower(下载器名)>\n<lower(hash)>"（值为下载器显示名），Auto 的键同为复合键；
// 加载时兼容旧版以裸 hash 为键的格式并自动迁移。
type recheckState struct {
	Owners map[string]string `json:"owners,omitempty"`
	Auto   map[string]bool   `json:"auto,omitempty"`
}

type Plugin struct {
	mu         sync.RWMutex
	cfgMu      sync.Mutex // 串行化 saveConfig/consumeOneShot，保证一次性开关消费与 ConfigSave 原子一致
	runMu      sync.Mutex
	recheckMu  sync.Mutex // checkRecheck 串行化（对应 V3 的 _is_recheck_running）
	persistMu  sync.Mutex // 串行化 flushCaches/persistRecheckState/clearHistory 的快照+KV 写入，避免旧快照后写覆盖新状态
	host       *pluginsdk.HostClient
	cfg        Config
	history    []HistoryItem
	doneSet    map[string]bool
	errSet     map[string]bool // 临时失败缓存（可重试）
	permErrSet map[string]bool // 永久失败缓存（种子不存在等，不再重试）
	recheckSet map[string]bool // V3: _recheck_torrents 待校验种子
	// recheckSet / recheckOwner / autoRechecked 统一以复合键 "<lower(下载器名)>\n<lower(hash)>" 为键，
	// 使同一 info_hash 在不同下载器中的待校验任务相互隔离（对齐 V3 按下载器维护的 _recheck_torrents[downloader]）。
	recheckOwner map[string]string
	// autoRechecked 对应 V3 的 _auto_rechecked：键为复合键，已补发过 recheck 的种子避免每个周期重复补发。
	autoRechecked map[string]bool
	// recheckDirty 标记待校验队列/补发去重状态相对已落盘 KV 有变更，避免每个 cron 周期无变更也全量写 KV。
	recheckDirty bool
	// hostFeatures 记录宿主 InitRequest.HostFeatures 宣告的能力特性，用于对新增宿主桥能力做兼容性门控。
	hostFeatures map[string]bool
	// kvLoaded 标记本进程是否已成功加载启动态 KV（历史/缓存/统计/待校验队列）。
	// 在途辅种/校验任务只在结束时落盘，热更新/收敛 Init 不得用 KV 旧快照覆盖内存中更新的状态。
	kvLoaded bool
	hostRate *siteHostRateLimiter
	// hostRateBlocked 记录宿主明确返回 429/ErrRateLimited 后的站点冷却截止时间，
	// 避免插件在宿主冷却期内经直连回退绕过限流。
	hostRateBlocked map[int64]time.Time
	lastRun         string

	// 运行期计数（对齐 V3 auto_seed 的 total/realtotal/exist/success/fail/cached）
	runStats runStats
}

// runStats 对应 V3 的六个统计字段。
type runStats struct {
	Total     int // 服务器返回可辅种总数（候选总数）
	RealTotal int // 实际可辅种数（通过站点/范围检查后进入下载的）
	Exist     int // 已存在
	Success   int // 成功
	Fail      int // 失败
	Cached    int // 加入失败缓存的数量
}

type lastRunStats struct {
	LastRun string   `json:"last_run"`
	Stats   runStats `json:"stats"`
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
		cfg: Config{
			Enabled:         false,
			Notify:          true,
			Cron:            "23 4 * * *",
			SkipVerify:      false,
			AutoStart:       false,
			ReuseSavePath:   true,
			AddHostToTag:    true,
			LabelsAfterSeed: "已整理,辅种",
			MissingProtect:  "6",
			CookieCloudURL:  "http://127.0.0.1:13000/cookiecloud",
		},
		doneSet:       map[string]bool{},
		errSet:        map[string]bool{},
		permErrSet:    map[string]bool{},
		recheckSet:    map[string]bool{},
		recheckOwner:  map[string]string{},
		autoRechecked: map[string]bool{},
		hostFeatures:  map[string]bool{},
	}
}

func (p *Plugin) hostFeature(name string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.hostFeatures) == 0 {
		return false
	}
	return p.hostFeatures[strings.ToLower(strings.TrimSpace(name))]
}

// hostCallDeadline 仅在调用方 ctx 未设置 Deadline 时补充兜底超时：SDK 常规 RPC 默认 35s，
// 会截断宿主允许 60s 的 FetchSiteTorrent，也可能短于多下载器串行快照耗时；cron 的 10min
// 等显式上下文预算保持不变。
func hostCallDeadline(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

// isValidCronExpr 校验 5 段标准 Vixie cron（分 时 日 月 周）。
// 宿主 v1.0.17 起统一使用 pluginsdk.ValidateCronExpr（支持 jan..dec / sun..sat 英文缩写、
// 0/7=周日、严格步长 1..字段跨度、禁止名称与数字混用）；插件直接复用同一校验器，
// 避免保存宿主无法调度或与宿主语义不一致的表达式。
func isValidCronExpr(expr string) bool {
	return pluginsdk.ValidateCronExpr(expr) == nil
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
		ID:               "IYUUAutoSeed",
		StorageNamespace: "IYUUAutoSeed",
		Name:             "IYUU自动辅种",
		Version:          pluginVersion,
		Binary:           "iyuuautoseed",
		Permissions: []string{
			"kv:read", "kv:write", "config:read", "config:write", "notify:send",
			"downloader:read", "downloader:write", "site:read", "site:fetch", "ui:esm",
		},
	}
}

// configTextIfPresent 仅当配置键显式存在时更新文本值，保证声明式分组保存/API 局部提交
// 不会把未提交的字段重置为空或默认值；显式传空串仍可清空可清空字段。
func configTextIfPresent(m map[string]any, key, current string) string {
	if m == nil {
		return current
	}
	if _, ok := m[key]; !ok {
		return current
	}
	return strings.TrimSpace(webui.AsString(m, key, current))
}

func configTextOrIfPresent(m map[string]any, key, current, fallbackIfEmpty string) string {
	if m == nil {
		return current
	}
	if _, ok := m[key]; !ok {
		return current
	}
	v := strings.TrimSpace(webui.AsString(m, key, ""))
	if v == "" {
		return fallbackIfEmpty
	}
	return v
}

func configCSVIfPresent(m map[string]any, key, current string) string {
	if m == nil {
		return current
	}
	if _, ok := m[key]; !ok {
		return current
	}
	return csvNorm(webui.AsString(m, key, ""))
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	// 用默认值兜底：设置为空时回退默认值，避免"清空后配置不生效"
	def := NewPlugin().cfg
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	if v := configTextIfPresent(m, "cron", p.cfg.Cron); v == "" || isValidCronExpr(v) {
		p.cfg.Cron = v
	}
	p.cfg.Token = configTextIfPresent(m, "token", p.cfg.Token)
	p.cfg.SkipVerify = webui.AsBool(m, "skipverify", p.cfg.SkipVerify)
	p.cfg.AutoStart = webui.AsBool(m, "auto_start", p.cfg.AutoStart)
	p.cfg.ReuseSavePath = webui.AsBool(m, "reuse_save_path", p.cfg.ReuseSavePath)
	p.cfg.AddHostToTag = webui.AsBool(m, "addhosttotag", p.cfg.AddHostToTag)
	p.cfg.LabelsAfterSeed = configTextOrIfPresent(m, "labelsafterseed", p.cfg.LabelsAfterSeed, def.LabelsAfterSeed)
	p.cfg.NoLabels = configTextIfPresent(m, "nolabels", p.cfg.NoLabels)
	p.cfg.NoPaths = configTextIfPresent(m, "nopaths", p.cfg.NoPaths)
	p.cfg.Size = configTextIfPresent(m, "size", p.cfg.Size)
	p.cfg.ClearCache = webui.AsBool(m, "clearcache", p.cfg.ClearCache)
	p.cfg.OnlyOnce = webui.AsBool(m, "onlyonce", p.cfg.OnlyOnce)
	p.cfg.DeleteMissing = webui.AsBool(m, "delete_missing_seeds", p.cfg.DeleteMissing)
	p.cfg.MissingProtect = configTextOrIfPresent(m, "missing_protect_hours", p.cfg.MissingProtect, def.MissingProtect)
	p.cfg.SeparateDown = configCSVIfPresent(m, "separate_downloader", p.cfg.SeparateDown)
	p.cfg.SiteRateLimit = configTextIfPresent(m, "site_rate_limit", p.cfg.SiteRateLimit)
	p.cfg.CategoryAfter = configTextIfPresent(m, "categoryafterseed", p.cfg.CategoryAfter)
	p.cfg.CategoryReuse = webui.AsBool(m, "category_reuse", p.cfg.CategoryReuse)
	p.cfg.HostDownloaders = configCSVIfPresent(m, "host_downloaders", p.cfg.HostDownloaders)
	p.cfg.HostSites = configCSVIfPresent(m, "host_sites", p.cfg.HostSites)
	// 隐藏的旧版兼容配置：仅当请求中显式携带时才更新，避免前端保存配置时把旧值清空。
	if _, ok := m["cookiecloud_url"]; ok {
		p.cfg.CookieCloudURL = nonEmptyOr(strings.TrimSpace(webui.AsString(m, "cookiecloud_url", "")), def.CookieCloudURL)
	}
	if _, ok := m["cookiecloud_uuid"]; ok {
		p.cfg.CookieCloudUUID = strings.TrimSpace(webui.AsString(m, "cookiecloud_uuid", ""))
	}
	if _, ok := m["cookiecloud_password"]; ok {
		p.cfg.CookieCloudPassword = strings.TrimSpace(webui.AsString(m, "cookiecloud_password", ""))
	}
	if _, ok := m["site_passkeys"]; ok {
		p.cfg.SitePasskeys = strings.TrimSpace(webui.AsString(m, "site_passkeys", ""))
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":               p.cfg.Enabled,
		"notify":                p.cfg.Notify,
		"cron":                  p.cfg.Cron,
		"token":                 p.cfg.Token,
		"skipverify":            p.cfg.SkipVerify,
		"auto_start":            p.cfg.AutoStart,
		"reuse_save_path":       p.cfg.ReuseSavePath,
		"addhosttotag":          p.cfg.AddHostToTag,
		"labelsafterseed":       p.cfg.LabelsAfterSeed,
		"nolabels":              p.cfg.NoLabels,
		"nopaths":               p.cfg.NoPaths,
		"size":                  p.cfg.Size,
		"clearcache":            p.cfg.ClearCache,
		"onlyonce":              p.cfg.OnlyOnce,
		"delete_missing_seeds":  p.cfg.DeleteMissing,
		"missing_protect_hours": p.cfg.MissingProtect,
		"separate_downloader":   splitCSVList(p.cfg.SeparateDown),
		"site_rate_limit":       p.cfg.SiteRateLimit,
		"categoryafterseed":     p.cfg.CategoryAfter,
		"category_reuse":        p.cfg.CategoryReuse,
		"host_downloaders":      splitCSVList(p.cfg.HostDownloaders),
		"host_sites":            splitCSVList(p.cfg.HostSites),
		"cookiecloud_url":       p.cfg.CookieCloudURL,
		"cookiecloud_uuid":      p.cfg.CookieCloudUUID,
		"cookiecloud_password":  p.cfg.CookieCloudPassword,
		"site_passkeys":         p.cfg.SitePasskeys,
	}
}

// publicConfigMapLocked 返回可下发给前端/动作响应的配置副本：保留可见字段（含 Token 密码框回显），
// 隐藏的旧版 CookieCloud/Passkey 凭据不出现在 iframe state 或 /config 动作响应中。
func (p *Plugin) publicConfigMapLocked() map[string]any {
	m := p.configMapLocked()
	delete(m, "cookiecloud_url")
	delete(m, "cookiecloud_uuid")
	delete(m, "cookiecloud_password")
	delete(m, "site_passkeys")
	return m
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	// Neo v1.0.15 起 CronJobs 为三态语义（字段无 omitempty）：nil=保留宿主现有动态 cron，
	// 非 nil 空切片=显式清空全部动态 cron，非空切片=完整替换。因此禁用时返回空切片即可清空旧 cron，
	// 启用时只返回当前真正需要调度的 job（不再返回带空 Expr 的占位 job）。
	if !p.cfg.Enabled {
		return []pluginsdk.CronJobSpec{}
	}
	jobs := make([]pluginsdk.CronJobSpec, 0, 2)
	// 对齐 V3 get_state：启用、执行周期与 Token 均配置后才启用主定时任务。
	if mainExpr := strings.TrimSpace(p.cfg.Cron); mainExpr != "" && strings.TrimSpace(p.cfg.Token) != "" {
		jobs = append(jobs, pluginsdk.CronJobSpec{ID: "IYUUAutoSeedJob", Name: "IYUU 定时自动辅种", Expr: mainExpr, Action: "/run"})
	}
	// 主 cron 清空或 Token 暂缺时仍保留每 3 分钟一次的校验完成检查（无待校验任务时立即返回），
	// 避免已经入队的种子永远无法自动开始做种。
	jobs = append(jobs, pluginsdk.CronJobSpec{ID: "IYUUAutoSeedRecheckJob", Name: "IYUU 校验完成检查", Expr: "*/3 * * * *", Action: "/recheck"})
	return jobs
}

// Init 实现宿主初始化契约：只做配置应用、能力/KV 读取、一次性开关消费与运行态计算。
// 不获取 runMu/recheckMu（在途辅种与待校验任务的长动作锁）：一次性运行经 runOnceAsync 在后台
// 排队获取 runMu，因此长任务执行期间到达的热更新/收敛 Init 可快速返回（宿主固定 30s 预算）。
func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	feats := make(map[string]bool, len(req.HostFeatures))
	for _, f := range req.HostFeatures {
		if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
			feats[s] = true
		}
	}
	p.hostFeatures = feats
	p.applyConfigMap(req.Config)
	en := p.cfg.Enabled
	crons := p.cronJobsLocked()
	p.mu.Unlock()
	if host != nil {
		capCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if caps, err := host.GetHostCapabilities(capCtx); err == nil && caps != nil {
			p.mu.Lock()
			p.hostFeatures = map[string]bool{}
			for _, f := range caps.Features {
				if s := strings.ToLower(strings.TrimSpace(f)); s != "" {
					p.hostFeatures[s] = true
				}
			}
			p.mu.Unlock()
		} else if err != nil {
			pluginsdk.LogWarn("IYUUAutoSeed 读取宿主能力失败，继续按握手能力安全降级", map[string]any{"error": err.Error()})
		}
		cancel()
	}
	// #569（宿主 main 94a9913）：Init 可能在在途辅种/校验任务期间到达。启动态 KV（历史、成功/失败
	// 缓存、最近统计、待校验队列）每进程只在全部读取成功后加载一次：热更新/收敛 Init 与在途长任务
	// 同进程到达时，内存状态可能比 KV 更新（runReseed/checkRecheck 结束才落盘），重载 KV 会吞掉
	// 在途缓存与记录。首次读取部分失败时保持 kvLoaded=false，下一次 Init 继续重试，回退到旧行为。
	p.mu.RLock()
	kvLoaded := p.kvLoaded
	p.mu.RUnlock()
	if host != nil && !kvLoaded {
		loadFailed := false
		readKV := func(key string, dst any) (bool, error) {
			found, err := host.KVGet(ctx, key, dst)
			if err != nil {
				loadFailed = true
				pluginsdk.LogWarn("IYUUAutoSeed 读取启动态 KV 失败，保留内存状态", map[string]any{"key": key, "error": err.Error()})
			}
			return found, err
		}
		var saved []HistoryItem
		if found, err := readKV(kvHistoryKey, &saved); err == nil && found {
			if len(saved) > maxHistory {
				saved = saved[:maxHistory]
			}
			p.mu.Lock()
			p.history = saved
			p.mu.Unlock()
		}
		var cache map[string]bool
		if found, err := readKV(kvCacheKey, &cache); err == nil && found && cache != nil {
			p.mu.Lock()
			p.doneSet = cache
			trimBoolSet(p.doneSet, maxDoneSet)
			p.mu.Unlock()
		}
		var errCache map[string]bool
		if found, err := readKV(kvErrKey, &errCache); err == nil && found && errCache != nil {
			p.mu.Lock()
			p.errSet = errCache
			trimBoolSet(p.errSet, maxErrCache)
			p.mu.Unlock()
		}
		var permCache map[string]bool
		if found, err := readKV(kvPermErrKey, &permCache); err == nil && found && permCache != nil {
			p.mu.Lock()
			p.permErrSet = permCache
			trimBoolSet(p.permErrSet, maxErrCache)
			p.mu.Unlock()
		}
		var lr lastRunStats
		if found, err := readKV(kvLastRunKey, &lr); err == nil && found {
			p.mu.Lock()
			p.lastRun = lr.LastRun
			p.runStats = lr.Stats
			p.mu.Unlock()
		}
		var rq recheckState
		if found, err := readKV(kvRecheckKey, &rq); err == nil && found {
			p.mu.Lock()
			if p.recheckSet == nil {
				p.recheckSet = map[string]bool{}
			}
			if p.recheckOwner == nil {
				p.recheckOwner = map[string]string{}
			}
			if p.autoRechecked == nil {
				p.autoRechecked = map[string]bool{}
			}
			recheckLoadedChanged := false
			for k, owner := range rq.Owners {
				var hash, dlName, ck string
				legacyKey := false
				if idx := strings.Index(k, "\n"); idx >= 0 {
					// 新版复合键格式："<lower(dl)>\n<lower(hash)>"
					dlName = strings.TrimSpace(owner)
					if dlName == "" {
						dlName = strings.TrimSpace(k[:idx])
					}
					hash = strings.ToLower(strings.TrimSpace(k[idx+1:]))
					ck = recheckCompositeKey(dlName, hash)
				} else {
					// 旧版裸 hash 键格式：迁移为按下载器隔离的复合键。
					legacyKey = true
					hash = strings.ToLower(strings.TrimSpace(k))
					dlName = strings.TrimSpace(owner)
					ck = recheckCompositeKey(dlName, hash)
				}
				if hash == "" {
					recheckLoadedChanged = true
					continue
				}
				if dlName == "" {
					// 旧格式空 owner 键无法确定归属下载器，checkRecheck 永远无法安全处理会成为僵尸条目，迁移时直接丢弃。
					recheckLoadedChanged = true
					continue
				}
				if legacyKey || ck != k {
					recheckLoadedChanged = true
				}
				p.recheckSet[ck] = true
				p.recheckOwner[ck] = dlName
				if v, ok := rq.Auto[ck]; ok {
					p.autoRechecked[ck] = v
				} else if v, ok := rq.Auto[strings.ToLower(strings.TrimSpace(k))]; ok {
					p.autoRechecked[ck] = v
					recheckLoadedChanged = true
				}
			}
			if recheckLoadedChanged {
				p.recheckDirty = true
			}
			p.mu.Unlock()
		}
		if !loadFailed {
			p.mu.Lock()
			p.kvLoaded = true
			p.mu.Unlock()
		}
	}
	// #563（宿主 main 94a9913）：config_convergence 轮只应用最新配置并计算运行态，
	// 跳过一次性开关消费（不清缓存、不 ConfigSave、不启动一次性运行），避免宿主补发收敛 Init 时
	// 重复运行或重复回写；startup/user_save/reload 仍按原语义消费；旧宿主 reason 为空时保留原逻辑。
	// 本插件不登记可被后续 Init 取消的 pending 定时器，收敛轮不会取消或重复启动异步一次性运行。
	if strings.TrimSpace(req.Reason) == pluginsdk.InitReasonConfigConvergence {
		pluginsdk.LogInfo("IYUUAutoSeed 收敛初始化：跳过一次性开关消费与配置回写", map[string]any{"reason": req.Reason})
	} else if runOnce, err := p.consumeOneShot(ctx); err != nil {
		pluginsdk.LogWarn("IYUUAutoSeed 一次性运行开关消费失败，本轮不启动", map[string]any{"error": err.Error()})
	} else if runOnce {
		p.runOnceAsync()
	}
	p.mu.RLock()
	pendRecheck := len(p.recheckSet)
	histN := len(p.history)
	tokenSet := strings.TrimSpace(p.cfg.Token) != ""
	cronExpr := p.cfg.Cron
	p.mu.RUnlock()
	pluginsdk.LogInfo("IYUUAutoSeed 插件初始化完成", map[string]any{
		"enabled": en, "cron": cronExpr, "token_configured": tokenSet,
		"recheck_pending": pendRecheck, "history": histN, "reason": req.Reason,
	})
	if !en {
		pluginsdk.LogInfo("IYUUAutoSeed 当前为禁用状态，定时任务不会执行", nil)
	} else if !tokenSet {
		pluginsdk.LogWarn("IYUUAutoSeed 未配置 IYUU Token，定时辅种不会执行", nil)
	}
	m := p.Manifest()
	return &pluginsdk.InitResponse{OK: true, Enabled: en, SidebarNav: m.SidebarNav, CronJobs: crons}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.Manifest()
	// Enabled 仅反映插件总开关 p.cfg.Enabled：宿主 mp.enabled 同时控制 Cron、事件与 GetSidebarNav 侧栏可见性，
	// 因此仅清空执行周期或未填 Token 时不能把 Enabled 置 false（否则侧栏入口消失且手动配置状态异常）。
	// SidebarNav 始终返回完整列表（宿主按 enabled 过滤显示）；CronJobs 遵循 v1.0.15 三态语义：
	// 禁用时返回非 nil 空切片显式清空动态 cron，启用时仅返回当前应调度的 job。
	return p.cfg.Enabled, m.SidebarNav, p.cronJobsLocked()
}

func (p *Plugin) OnCron(ctx context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	pluginsdk.LogInfo("IYUUAutoSeed 定时任务触发", map[string]any{"job_id": jobID})
	// 宿主按 job.ID 精确派发（manager.go:3067）；只接受已知任务标识，未知/过期 jobID 直接忽略，
	// 避免拼写变更或历史残留 ID 误触发全量辅种。
	switch jobID {
	case "IYUUAutoSeedRecheckJob", "/recheck":
		// 校验检查任务只依赖插件总开关（mp.enabled 已由宿主过滤）与内存队列，不依赖主执行周期或 Token。
		return p.checkRecheck(ctx)
	case "IYUUAutoSeedJob", "/run":
		p.mu.RLock()
		en := p.cfg.Enabled
		cronExpr := strings.TrimSpace(p.cfg.Cron)
		token := strings.TrimSpace(p.cfg.Token)
		p.mu.RUnlock()
		if !en || cronExpr == "" || token == "" {
			// 主执行周期已清空（暂停定时辅种）或未配置 Token 时不执行主辅种（手动 /run 不受此限制）。
			return nil
		}
		_, err := p.runReseed(ctx)
		return err
	default:
		return nil
	}
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	pluginsdk.LogInfo("IYUUAutoSeed 动作请求", map[string]any{"action": req.Action, "method": req.Method})
	switch req.Action {
	case "/run":
		msg, err := p.runReseed(ctx)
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
	case "/recheck":
		if err := p.checkRecheck(ctx); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(nil, "已检查待校验任务")
	case "/diag":
		info, derr := p.collectDiag(ctx)
		if derr != nil {
			return pluginsdk.Fail(derr.Error())
		}
		return pluginsdk.OK(info, "下载器诊断完成")
	default:
		return pluginsdk.Fail("未知操作: " + req.Action)
	}
}

func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.cfgMu.Lock()
	defer p.cfgMu.Unlock()
	if _, ok := body["cron"]; ok {
		if s := strings.TrimSpace(webui.AsString(body, "cron", "")); s != "" && !isValidCronExpr(s) {
			return fmt.Errorf("执行周期格式无效：%q（需要 5 段标准 cron，分 0-59、时 0-23、日 1-31、月 1-12、周 0-7）", s)
		}
	}

	p.mu.Lock()
	oldCfg := p.cfg
	p.applyConfigMap(body)
	// 「清除缓存后运行 / 立即运行一次」为一次性开关：在持久化前复位并只发起一次 ConfigSave，
	// 避免旧版先写 true、触发 consumeOneShot 再写 false 的两次全量覆盖造成的竞态与冗余请求。
	clear := p.cfg.ClearCache
	once := p.cfg.OnlyOnce
	if clear || once {
		p.cfg.ClearCache = false
		p.cfg.OnlyOnce = false
	}
	cfgMap := p.configMapLocked()
	host := p.host
	p.mu.Unlock()

	if host != nil {
		if err := host.ConfigSave(context.WithoutCancel(ctx), cfgMap); err != nil {
			// 持久化失败时回滚内存配置，避免出现“界面报错但运行期配置已变”的不一致状态。
			p.mu.Lock()
			p.cfg = oldCfg
			p.mu.Unlock()
			return err
		}
	}
	if clear {
		if cerr := p.clearCachesNow(context.WithoutCancel(ctx), host); cerr != nil {
			return fmt.Errorf("配置已保存，但清空缓存落盘失败: %w", cerr)
		}
	}
	if clear || once {
		p.runOnceAsync()
	}
	p.mu.RLock()
	tokenSet := strings.TrimSpace(p.cfg.Token) != ""
	cronExpr := p.cfg.Cron
	p.mu.RUnlock()
	pluginsdk.LogInfo("IYUUAutoSeed 配置已保存", map[string]any{
		"enabled": p.cfg.Enabled, "cron": cronExpr, "token_configured": tokenSet,
		"clear_cache": clear, "only_once": once,
	})
	return nil
}

// clearCachesNow 清空内存成功/临时失败/永久失败缓存及对应 KV（含限频时间戳），不影响待校验队列与历史。
// 与 flushCaches 共用 persistMu，避免在途的旧快照写入把刚清空的缓存“复活”。
func (p *Plugin) clearCachesNow(ctx context.Context, host *pluginsdk.HostClient) error {
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	p.doneSet = map[string]bool{}
	p.errSet = map[string]bool{}
	p.permErrSet = map[string]bool{}
	p.mu.Unlock()
	if host == nil {
		return nil
	}
	var firstErr error
	for _, kv := range []struct {
		key string
		val any
	}{
		{kvCacheKey, map[string]bool{}},
		{kvErrKey, map[string]bool{}},
		{kvPermErrKey, map[string]bool{}},
		{kvRateKey, map[string][]int64{}},
	} {
		if err := host.KVSet(ctx, kv.key, kv.val); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		pluginsdk.LogInfo("IYUUAutoSeed 代理请求", map[string]any{"path": clean, "method": r.Method})
	}
	switch {
	case clean == "/ping" && r.Method == http.MethodGet:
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
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, nil, "配置已保存")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.runReseed(r.Context())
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
	case clean == "/recheck" && r.Method == http.MethodPost:
		if err := p.checkRecheck(r.Context()); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, nil, "已检查待校验任务")
	case clean == "/diag" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		info, derr := p.collectDiag(r.Context())
		if derr != nil {
			webui.WriteErr(w, http.StatusInternalServerError, derr.Error())
			return
		}
		webui.WriteOK(w, info, "下载器诊断完成")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

func (p *Plugin) clearHistory(ctx context.Context) error {
	// 仅清空展示用运行记录；成功/失败缓存与待校验队列由「清除缓存后运行」或各自流程管理，
	// 避免用户点击“清空记录”后意外重置辅种缓存导致重复查询/重复辅种。
	// 不再抢占 runMu（主任务可持锁数分钟）：仅用 persistMu 与 flushCaches 串行化快照+写入，
	// 防止运行结束 flush 的旧快照在清空之后回写把已清空记录复活。
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.Lock()
	p.history = nil
	p.runStats = runStats{}
	p.lastRun = ""
	host := p.host
	p.mu.Unlock()
	if host != nil {
		if err := host.KVSet(ctx, kvHistoryKey, []HistoryItem{}); err != nil {
			return err
		}
		_ = host.KVSet(ctx, kvLastRunKey, lastRunStats{})
	}
	return nil
}

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	return p.buildPanelState(ctx).ToUISchema(), nil
}

func (p *Plugin) serveState(w http.ResponseWriter, r *http.Request) {
	webui.WriteOK(w, p.buildPanelState(r.Context()), "ok")
}

func (p *Plugin) buildPanelState(ctx context.Context) webui.PanelState {
	p.mu.RLock()
	cfg := p.cfg
	// 隐藏的旧版兼容凭据不下发给前端（前端也不编辑这些键，保存时后端会保留原值）。
	cfgMap := p.publicConfigMapLocked()
	host := p.host
	hist := append([]HistoryItem(nil), p.history...)
	cacheCnt := len(p.doneSet)
	stats := p.runStats
	pendingRecheck := len(p.recheckSet)
	lastRun := p.lastRun
	p.mu.RUnlock()

	// 动态选项：下载器来自宿主下载器列表，辅种站点来自宿主站点列表（脱敏名称/ID）。
	var dlOptions []webui.SelectOption
	var siteOptions []webui.SelectOption
	if host != nil {
		dlCtx, dlCancel := hostCallDeadline(ctx, 45*time.Second)
		snaps, derr := host.ListDownloaders(dlCtx)
		dlCancel()
		if derr == nil {
			for _, s := range snaps {
				name := strings.TrimSpace(s.Name)
				if name == "" {
					continue
				}
				label := name
				if typ := strings.TrimSpace(s.Type); typ != "" {
					label = fmt.Sprintf("%s (%s)", name, typ)
				}
				dlOptions = append(dlOptions, webui.SelectOption{Label: label, Value: name})
			}
			sort.Slice(dlOptions, func(i, j int) bool { return dlOptions[i].Value < dlOptions[j].Value })
		}
		siteCtx, siteCancel := hostCallDeadline(ctx, 30*time.Second)
		sites, serr := host.ListSites(siteCtx)
		siteCancel()
		if serr == nil {
			for _, s := range sites {
				if !s.Enabled {
					continue
				}
				siteOptions = append(siteOptions, webui.SelectOption{
					Label: fmt.Sprintf("%s (%d)", s.Name, s.ID),
					Value: strconv.FormatInt(s.ID, 10),
				})
			}
			sort.Slice(siteOptions, func(i, j int) bool {
				a, _ := strconv.ParseInt(siteOptions[i].Value, 10, 64)
				b, _ := strconv.ParseInt(siteOptions[j].Value, 10, 64)
				return a < b
			})
		}
	}

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":      h.Time,
			"site":      h.Site,
			"torrent":   h.Torrent,
			"info_hash": h.InfoHash,
			"status":    h.Status,
		})
	}
	return webui.PanelState{
		PluginID: "IYUUAutoSeed",
		Title:    "IYUU自动辅种",
		Subtitle: "对接新版 2025.iyuu.cn API，批量匹配下载器做种 info_hash 并执行跨站自动辅种",
		Version:  pluginVersion,
		Enabled:  cfg.Enabled,
		Notice:   "注意：详细配置说明和注意事项请参考：README",
		CanRun:   true,
		ExtraActions: []pluginsdk.UIActionButton{
			{ID: "recheck", Label: "检查待校验", Variant: "secondary", Icon: "refresh", Action: "/recheck", Method: "POST", RefreshAfter: true},
		},
		KPIs: []webui.KPI{
			{Label: "历史辅种缓存", Value: cacheCnt},
			{Label: "历史记录", Value: len(hist)},
			{Label: "待校验任务", Value: pendingRecheck},
			{Label: "上次成功 / 失败", Value: fmt.Sprintf("%d / %d", stats.Success, stats.Fail)},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		// 字段顺序、标签与分栏严格对齐 V3 配置弹窗截图（12 列栅格）：
		// 开关行 → Token/执行周期 → 死辅种清理 → 下载器/主辅分离/体积 → 辅种站点 →
		// 单站取种限频 → 标签/分类 → 不辅种目录 → 开关组 → 沿用原种路径。
		// Passkey 与 CookieCloud 入口已移除（运行时仍兼容旧配置）。
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false, Span: 3},
			{Key: "notify", Label: "发送通知", Type: "boolean", Default: true, Span: 3},
			{Key: "clearcache", Label: "清除缓存后运行", Type: "boolean", Default: false, Span: 3},
			{Key: "onlyonce", Label: "立即运行一次", Type: "boolean", Default: false, Span: 3},
			{Key: "token", Label: "IYUU Token", Type: "password", Span: 7},
			{Key: "cron", Label: "执行周期", Type: "cron", Default: "23 4 * * *", Placeholder: "分 时 日 月 周，如 37 0 * * *", Span: 5},
			{Key: "delete_missing_seeds", Label: "清理本地文件缺失的死辅种(保留文件)", Type: "boolean", Default: false, Span: 6},
			{Key: "missing_protect_hours", Label: "死辅种清理保护期(小时)", Type: "text", Default: "6", Span: 6},
			{Key: "host_downloaders", Label: "下载器", Type: "multiselect", Full: true, Span: 4, Options: dlOptions},
			{Key: "separate_downloader", Label: "主辅分离", Type: "multiselect", Full: true, Span: 4, Options: dlOptions, Placeholder: "不启用"},
			{Key: "size", Label: "辅种体积大于(GB)", Type: "text", Placeholder: "0", Span: 4},
			{Key: "host_sites", Label: "辅种站点", Type: "multiselect", Full: true, Span: 12, Options: siteOptions},
			{Key: "site_rate_limit", Label: "单站取种限频", Type: "textarea", Full: true, Span: 12,
				Hint: "每行：站点ID或* 最小间隔秒数 每轮上限 滚动24小时上限。留空沿用原策略。达限跳过，规则错误暂停取种。宿主 v1.0.16+ 站点访问频率流控（limit_interval/count/seconds）会自动叠加执行，详见 README。"},
			{Key: "nolabels", Label: "不辅种标签", Type: "text", Span: 4},
			{Key: "labelsafterseed", Label: "辅种后增加标签", Type: "text", Default: "已整理,辅种", Span: 4},
			{Key: "categoryafterseed", Label: "辅种后增加分类", Type: "text", Span: 4},
			{Key: "nopaths", Label: "不辅种数据文件目录", Type: "textarea", Full: true, Span: 12},
			{Key: "addhosttotag", Label: "将站点名添加到标签中", Type: "boolean", Default: true, Span: 3},
			{Key: "skipverify", Label: "跳过校验(仅QB有效)", Type: "boolean", Default: false, Span: 3},
			{Key: "auto_start", Label: "自动开始(跳过校验有效)", Type: "boolean", Default: false, Span: 3},
			{Key: "category_reuse", Label: "分类复用(仅QB有效)", Type: "boolean", Default: false, Span: 3},
			{Key: "reuse_save_path", Label: "沿用原种路径(仅QB有效)", Type: "boolean", Default: true, Span: 3},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "site", Label: "目标站点"},
			{Key: "torrent", Label: "种子"},
			{Key: "info_hash", Label: "InfoHash"},
			{Key: "status", Label: "状态"},
		},
		History: rows,
	}
}

type iyuuSite struct {
	ID           int    `json:"id"`
	Site         string `json:"site"`
	Nickname     string `json:"nickname"`
	BaseURL      string `json:"base_url"`
	DownloadPage string `json:"download_page"`
	APIKey       string `json:"apikey"`
	RSS          string `json:"rss"`
	Cookie       string `json:"cookie"`
	// IsHTTPS 兼容 0/1 与 true/false 两种上游表示；null 视为未提供。
	IsHTTPS json.RawMessage `json:"is_https"`

	httpsFlag int8 // 0=未提供 1=false 2=true，解析后缓存
}

// torrentCandidate 是 IYUU 查询返回的单个可辅种候选。
type torrentCandidate struct {
	SID       int        `json:"sid"`
	TorrentID flexString `json:"torrent_id"`
	InfoHash  string     `json:"info_hash"`
}

// torrentCandidateList 兼容上游 torrent 字段为数组或单个对象的两种形式。
type torrentCandidateList []torrentCandidate

func (l *torrentCandidateList) UnmarshalJSON(data []byte) error {
	raw := bytes.TrimSpace(data)
	if len(raw) == 0 || string(raw) == "null" {
		*l = nil
		return nil
	}
	switch raw[0] {
	case '[':
		var arr []torrentCandidate
		if err := json.Unmarshal(raw, &arr); err != nil {
			return err
		}
		*l = arr
		return nil
	case '{':
		var one torrentCandidate
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		*l = torrentCandidateList{one}
		return nil
	default:
		return fmt.Errorf("无效的 torrent 字段: %s", truncateForLog(string(raw), 80))
	}
}

// parseHTTPS 返回 (是否 https, 是否有显式值)。
func (s *iyuuSite) parseHTTPS() (bool, bool) {
	if s.httpsFlag == 0 {
		raw := strings.TrimSpace(string(s.IsHTTPS))
		// JSON 字符串形式（"1" / "true"）先脱引号再判断
		if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
			raw = raw[1 : len(raw)-1]
		}
		switch strings.ToLower(raw) {
		case "", "null":
			s.httpsFlag = 0
		case "true", "1":
			s.httpsFlag = 2
		case "false", "0":
			s.httpsFlag = 1
		default:
			// 数字字符串，非 0 视为 true
			if n, err := strconv.Atoi(raw); err == nil {
				if n != 0 {
					s.httpsFlag = 2
				} else {
					s.httpsFlag = 1
				}
			} else {
				s.httpsFlag = 0
			}
		}
	}
	switch s.httpsFlag {
	case 2:
		return true, true
	case 1:
		return false, true
	default:
		return false, false
	}
}

// iyuuReq 发送 IYUU API 请求，并按上游 V3 的容错规则做有界重试：
//   - 时间戳过期（HTTP/业务 400）：刷新 timestamp 后立即补打一次；
//   - 完全未拿到响应（读超时、连接重置/拒绝、响应体读取中断）：等待 2 秒后补打一次；
//   - 频控（HTTP 429 / code=429 / “访问频率过快”）：按 10/20/30 秒退避，且不占用常规尝试次数；
//   - 鉴权失败与其它业务错误不重试，交给批次循环立即中止本轮。
//
// 常规尝试次数与上游 attempts=2 对齐；重试只修改请求体副本并刷新 timestamp，
// 不影响调用方持有的原始参数。
func iyuuReq(ctx context.Context, cli *http.Client, token, method, path string, body any, out any) error {
	var requestBody any = body
	attemptsLeft := iyuuRequestAttempts
	throttleWaits := append([]time.Duration(nil), iyuuThrottleBackoffs...)
	for {
		err := iyuuReqOnce(ctx, cli, token, method, path, requestBody, out)
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return err
		}
		// 频控退避不占常规尝试次数；退避耗尽后按普通 API 错误返回。
		if isIYUUThrottleError(err) && len(throttleWaits) > 0 {
			wait := throttleWaits[0]
			throttleWaits = throttleWaits[1:]
			pluginsdk.LogWarn("IYUU 接口频控，退避后重试", map[string]any{
				"path": path, "wait": wait.String(), "error": truncateForLog(err.Error(), 160),
			})
			if werr := iyuuWait(ctx, wait); werr != nil {
				return werr
			}
			requestBody = refreshIYUUTimestamp(requestBody)
			continue
		}
		attemptsLeft--
		if attemptsLeft <= 0 {
			return err
		}
		switch {
		case isIYUUExpiredTimestampError(err):
			pluginsdk.LogWarn("IYUU 时间戳已过期，刷新后重试一次", map[string]any{"path": path})
			requestBody = refreshIYUUTimestamp(requestBody)
		case isIYUURequestNoResponseError(err):
			pluginsdk.LogWarn("IYUU 请求未获取到响应，补打一次", map[string]any{
				"path": path, "wait": iyuuRetryBackoff.String(), "error": truncateForLog(err.Error(), 160),
			})
			if werr := iyuuWait(ctx, iyuuRetryBackoff); werr != nil {
				return werr
			}
			requestBody = refreshIYUUTimestamp(requestBody)
		default:
			return err
		}
	}
}

// refreshIYUUTimestamp 返回带最新 timestamp 的请求体副本；请求体不含 timestamp 时原样返回。
func refreshIYUUTimestamp(body any) any {
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	if _, has := m["timestamp"]; !has {
		return body
	}
	clone := cloneAnyMap(m)
	clone["timestamp"] = time.Now().Unix()
	return clone
}

// sleepWithContext 等待指定时长，期间响应上下文取消（便于中止本轮请求）。
func sleepWithContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func iyuuReqOnce(ctx context.Context, cli *http.Client, token, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, merr := json.Marshal(body)
		if merr != nil {
			return fmt.Errorf("编码 IYUU 请求体失败: %w", merr)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, iyuuBaseURL+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("token", token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// IYUU API 请求携带 token，禁止跨域重定向，避免凭据被转发到非官方主机；同域重定向也不自动跟随，
	// 由上层按原始 API 错误处理，避免重定向页面被误当作接口响应。
	apiCli := *cli
	apiCli.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := apiCli.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", errIYUUNoResponse, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%w: %w", errIYUUNoResponse, err)
	}
	// HTTP 状态码先判：5xx/4xx 直接返回，避免把网关卡页当 JSON 解析报误导性错误。
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("IYUU 接口 HTTP %d: %s", resp.StatusCode, truncateForLog(string(raw), 200))
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("IYUU 响应解析失败 (HTTP %d): %s", resp.StatusCode, truncateForLog(string(raw), 200))
	}
	if env.Code != 0 {
		return fmt.Errorf("IYUU 接口返回 code=%d: %s", env.Code, env.Msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func isIYUUExpiredTimestampError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "时间戳") || strings.Contains(s, "timestamp") || strings.Contains(s, "timestamp expired")
}

// isIYUURequestNoResponseError 判断请求是否完全未拿到响应（读超时、连接重置、响应体中断等）。
func isIYUURequestNoResponseError(err error) bool {
	return err != nil && errors.Is(err, errIYUUNoResponse)
}

// isIYUUThrottleError 判断是否为 IYUU 频控（HTTP 429、业务码 429 或“访问频率过快”）。
func isIYUUThrottleError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "访问频率过快") || strings.Contains(s, "too many requests") {
		return true
	}
	return strings.Contains(s, "http 429") || strings.Contains(s, "code=429")
}

// isIYUUAuthError 判断是否为 IYUU 鉴权/令牌失败（应中止本轮而非继续请求）。
func isIYUUAuthError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, p := range []string{
		"http 401", "http 403", "code=401", "code=403",
		"缺少token", "缺少 token", "token无效", "token 无效", "token失效", "token 失效",
		"token错误", "token 错误", "鉴权失败", "鉴权错误", "未授权", "unauthorized", "forbidden",
	} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// isIYUUEmptyBatchError 判断是否为“本批没有可辅种数据”（业务 404 或空批次文案）。
func isIYUUEmptyBatchError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "code=404") || strings.Contains(s, "http 404") || strings.Contains(s, "未查询到可辅种数据")
}

// isIYUUSiteHashError 判断是否需要刷新 sid_sha1 后重试当前批次。
func isIYUUSiteHashError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "站点哈希值") || strings.Contains(s, "sid_sha1")
}

const (
	iyuuBatchErrorAuth  = "auth"
	iyuuBatchErrorEmpty = "empty"
	iyuuBatchErrorSoft  = "soft"
	iyuuBatchErrorAPI   = "api"

	// iyuuSoftFailTolerance 同一轮可恢复抖动（读超时/时间戳过期）的容忍次数；
	// 超过该次数即中止剩余批次（对齐上游 fails > 2）。
	iyuuSoftFailTolerance = 2
)

// classifyIYUUBatchError 把批次查询错误分为鉴权中止、空批次跳过、可恢复抖动与 API 故障，
// 对齐上游 V3 的 __seed_torrents 判定顺序。
func classifyIYUUBatchError(err error) string {
	switch {
	case err == nil:
		return ""
	case isIYUUAuthError(err):
		return iyuuBatchErrorAuth
	case isIYUUEmptyBatchError(err):
		return iyuuBatchErrorEmpty
	case isIYUUExpiredTimestampError(err) || isIYUURequestNoResponseError(err):
		return iyuuBatchErrorSoft
	default:
		return iyuuBatchErrorAPI
	}
}

var (
	reLogURL         = regexp.MustCompile(`https?://[^\s"'<>]+`)
	reLogSecretParam = regexp.MustCompile(`(?i)\b(passkey|authkey|rsskey|token|apikey|api_key|password)=([^&\s"'<>]+)`)
)

// redactLogSecrets 脱敏错误文本中的完整 URL 与常见凭据查询参数，避免下载 URL 的 passkey/token
// 通过历史记录、状态或错误信息泄露。
func redactLogSecrets(s string) string {
	s = reLogURL.ReplaceAllString(s, "[url]")
	s = reLogSecretParam.ReplaceAllString(s, "$1=***")
	return s
}

// truncateForLog 截断字符串用于日志/错误信息（按 rune 安全截断）。
func truncateForLog(s string, maxRunes int) string {
	s = redactLogSecrets(s)
	if maxRunes <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes])
}

// ---------------- 下载器目标抽象（宿主桥接 / 直连） ----------------

// targetDownloader 封装宿主已配置的下载器（通过 HostClient 桥接）：
// 列出种子、添加种子、重检、开始做种全部由宿主完成，插件不接触下载器地址/账号/密码，
// 也不直接访问下载器 Web API。
type targetDownloader struct {
	Name string
	Type string // qbittorrent | transmission
	host *pluginsdk.HostClient
	// Torrents 列表快照已包含种子，缓存于此避免重复拉取。
	Torrents []downloader.Torrent
	// Err 宿主读取该下载器快照失败时的错误；保留目标以便诊断与保护待校验队列。
	Err string
}

func (t *targetDownloader) displayName() string {
	if t.Name != "" {
		return t.Name
	}
	if t.Type != "" {
		return t.Type
	}
	return "downloader"
}

// validTorrentHash 校验下载器回执的 info_hash（40 位 SHA-1 或 64 位 SHA-256）。
func validTorrentHash(raw string) bool {
	h := strings.ToLower(strings.TrimSpace(raw))
	if len(h) != 40 && len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}

// addTorrent 返回 (added, already, targetHash, err)。
// targetHash 为宿主 AddTorrent 回执中的目标下载器实际索引 hash；BEP-52 Hybrid/v2 等场景下
// 可能与候选 info_hash 不同，调用方必须优先用它做目标侧对账、校验与开始操作。
func (t *targetDownloader) addTorrent(ctx context.Context, opts downloader.AddOptions) (bool, bool, string, error) {
	resp, err := t.host.AddTorrent(ctx, pluginsdk.AddTorrentRequest{
		Downloader:    t.Name,
		TorrentBase64: base64.StdEncoding.EncodeToString(opts.TorrentBytes),
		FileName:      opts.FileName,
		SavePath:      opts.SavePath,
		Category:      opts.Category,
		Tags:          opts.Tags,
		Paused:        opts.Paused,
		SkipChecking:  opts.SkipChecking,
	})
	if err != nil {
		return false, false, "", err
	}
	if resp == nil {
		return false, false, "", errors.New("宿主未返回添加结果")
	}
	targetHash := ""
	if h := strings.ToLower(strings.TrimSpace(resp.Hash)); validTorrentHash(h) {
		targetHash = h
	}
	if resp.AlreadyExists {
		return false, true, targetHash, nil
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "宿主返回添加失败"
		}
		return false, false, "", errors.New(msg)
	}
	return true, false, targetHash, nil
}

// maxControlBatchHashes 与宿主桥 host_bridge.go 的 MaxDownloaderControlHashes=200 保持一致：
// 单次 ControlTorrents 的 hashes 超过 200 会被宿主直接拒绝（HTTP 400），必须分片调用。
const maxControlBatchHashes = 200

func (t *targetDownloader) recheck(ctx context.Context, hashes []string) error {
	return t.control(ctx, pluginsdk.DownloaderActionRecheck, hashes, "宿主未确认重检操作")
}

func (t *targetDownloader) start(ctx context.Context, hashes []string) error {
	return t.control(ctx, pluginsdk.DownloaderActionStart, hashes, "宿主未确认开始操作")
}

func (t *targetDownloader) control(ctx context.Context, action string, hashes []string, failMsg string) error {
	if len(hashes) == 0 {
		return nil
	}
	if t.host == nil {
		return errors.New("宿主桥接不可用")
	}
	seen := make(map[string]bool, len(hashes))
	clean := make([]string, 0, len(hashes))
	for _, h := range hashes {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		clean = append(clean, h)
	}
	if len(clean) == 0 {
		return nil
	}
	var errs []string
	for i := 0; i < len(clean); i += maxControlBatchHashes {
		end := i + maxControlBatchHashes
		if end > len(clean) {
			end = len(clean)
		}
		res, err := t.host.ControlTorrents(ctx, pluginsdk.ControlTorrentsRequest{
			Downloader: t.Name,
			Hashes:     clean[i:end],
			Action:     action,
		})
		if err != nil {
			errs = append(errs, truncateForLog(err.Error(), 160))
			continue
		}
		if res == nil {
			errs = append(errs, failMsg)
			continue
		}
		if !res.Success {
			msg := strings.TrimSpace(res.Message)
			if msg == "" {
				msg = failMsg
			}
			errs = append(errs, truncateForLog(msg, 160))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// reseedAddedTarget 记录本次新加入的目标下载器与宿主回执的目标实际索引 hash。
type reseedAddedTarget struct {
	target *targetDownloader
	hash   string
}

// queueReseedRechecks 在未跳过校验时登记待校验队列；qBittorrent 与 rTorrent 需要立即显式触发
// recheck（Transmission 入种后自动校验），其余驱动交由 checkRecheck 轮询。
// 必须使用宿主回执的实际目标 hash，避免 BEP-52 Hybrid/v2 的候选 hash 与目标索引 hash 不一致。
func (p *Plugin) queueReseedRechecks(ctx context.Context, cfg Config, added []reseedAddedTarget, siteName, nameForLog string) {
	if cfg.SkipVerify {
		return
	}
	for _, item := range added {
		if item.target == nil {
			continue
		}
		h := strings.ToLower(strings.TrimSpace(item.hash))
		if h == "" {
			continue
		}
		p.addRecheck(ctx, item.target.displayName(), h)
		if downloader.IsQBit(item.target.Type) || downloader.IsRTorrent(item.target.Type) {
			if rerr := item.target.recheck(ctx, []string{h}); rerr != nil {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: nameForLog, InfoHash: h, Status: "校验请求失败: " + truncateForLog(rerr.Error(), 100)})
			}
		}
	}
}

// hostDownloaderAllowed 判断宿主下载器是否在用户限定的名称列表中（空=全部允许）。
func hostDownloaderAllowed(filter, name string) bool {
	names := webui.SplitCSV(filter)
	if len(names) == 0 {
		return true
	}
	for _, n := range names {
		if strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

// addPaused 决定新辅种任务添加时是否暂停：
// 对齐 V3 默认暂停并校验；仅当「跳过校验」且「自动开始」同时开启时不暂停。
func addPaused(cfg Config) bool {
	return !(cfg.SkipVerify && cfg.AutoStart)
}

var torrentFileNameReplacer = strings.NewReplacer(
	"/", "_", "\\", "_", ":", "_", "*", "_", "?", "_",
	"\"", "_", "<", "_", ">", "_", "|", "_", " ", "_",
)

// torrentFileName 生成安全的 .torrent 文件名（去除路径分隔符与控制字符）。
func torrentFileName(siteKey, tid string) string {
	site := strings.TrimSpace(torrentFileNameReplacer.Replace(siteKey))
	if site == "" {
		site = "site"
	}
	id := strings.TrimSpace(torrentFileNameReplacer.Replace(tid))
	if id == "" {
		id = "unknown"
	}
	return fmt.Sprintf("iyuu_%s_%s.torrent", site, id)
}

// flexString 兼容上游 JSON 中数字或字符串两种 ID 表示，保留原始数字文本，
// 避免大整数经 float64 解析后被科学计数法截断（如 torrent_id）。
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		*f = flexString(strings.TrimSpace(v))
		return nil
	}
	*f = flexString(s)
	return nil
}

func anyToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func anyToFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	}
	return 0
}

func anyToInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// hostTorrentFromMap 将宿主下载器快照中的 torrent map 转成内部 Torrent 结构。
// 宿主快照的 progress 固定为 0-100 百分比（见 Neo pluginDownloaderAdapter），必须无条件除以 100；
// 不能再按 >1 猜测比例，否则 0.5%/1% 会被误判为 50%/100% 已完成种子。
// 同时优先使用 raw_state（qBittorrent checkingUP/pausedUP/error/missingFiles 等原始状态），
// 宿主归一化后的 state 会丢失 checking/error 语义。
// 宿主快照的 tracker/trackers 不参与本站点匹配：目标站点由 IYUU API 返回的站点域名与宿主站点列表匹配
// （上游同样不使用 tracker）；#537 快照 trackers（qB 全量见宿主 main #560/PR #564）仅为脱敏
// scheme://host[:port]，因此这里不解析 tracker 字段。
func hostTorrentFromMap(m map[string]any) (downloader.Torrent, bool) {
	if m == nil {
		return downloader.Torrent{}, false
	}
	hash := strings.ToLower(strings.TrimSpace(anyToString(m["hash"])))
	if hash == "" {
		return downloader.Torrent{}, false
	}
	progress := anyToFloat(m["progress"]) / 100
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	state := strings.ToLower(strings.TrimSpace(anyToString(m["raw_state"])))
	if state == "" {
		state = strings.ToLower(strings.TrimSpace(anyToString(m["state"])))
	}
	t := downloader.Torrent{
		Hash:        hash,
		Name:        anyToString(m["name"]),
		SavePath:    anyToString(m["save_path"]),
		ContentPath: anyToString(m["content_path"]),
		Category:    anyToString(m["category"]),
		Size:        anyToInt64(m["size"]),
		Progress:    progress,
		State:       state,
		AddedOn:     anyToInt64(m["added_on"]),
	}
	switch tv := m["tags"].(type) {
	case []any:
		for _, x := range tv {
			if s := strings.TrimSpace(anyToString(x)); s != "" {
				t.Tags = append(t.Tags, s)
			}
		}
	case []string:
		for _, s := range tv {
			if s = strings.TrimSpace(s); s != "" {
				t.Tags = append(t.Tags, s)
			}
		}
	case string:
		t.Tags = webui.SplitCSV(tv)
	}
	return t, true
}

// isPausedTorrentState 统一判断种子是否处于暂停态：
// 宿主快照归一化为 paused；直连模式 qB 为 pausedUP/stoppedUP/pausedDL/stoppedDL，TR 为 stopped。
func isPausedTorrentState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "paused", "stopped", "pausedup", "pauseddl", "stoppedup", "stoppeddl":
		return true
	}
	return false
}

// resolveTargets 解析宿主全部下载器目标（不过滤选择项）。
// 是否参与扫描/辅种由调用方按 host_downloaders 选择决定；这样主辅分离与待校验队列
// 仍能找到未勾选但明确指定/已登记的下载器。读取失败的下载器保留 Err 供诊断与保护逻辑使用。
func (p *Plugin) resolveTargets(ctx context.Context, host *pluginsdk.HostClient) ([]*targetDownloader, error) {
	if host == nil {
		return nil, errors.New("宿主桥接不可用，无法读取宿主下载器")
	}
	listCtx, listCancel := hostCallDeadline(ctx, 90*time.Second)
	snaps, err := host.ListDownloaders(listCtx)
	listCancel()
	if err != nil {
		return nil, fmt.Errorf("读取宿主下载器失败（需 downloader:read 权限）: %w", err)
	}
	var targets []*targetDownloader
	for _, s := range snaps {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		tgt := &targetDownloader{
			Name: name,
			Type: downloader.NormalizeType(s.Type),
			host: host,
			Err:  strings.TrimSpace(s.Error),
		}
		if tgt.Err == "" {
			for _, tm := range s.Torrents {
				if tv, ok := hostTorrentFromMap(tm); ok {
					tgt.Torrents = append(tgt.Torrents, tv)
				}
			}
		}
		targets = append(targets, tgt)
	}
	if len(targets) == 0 {
		return nil, errors.New("宿主没有可用的下载器：请先在 Neo 中配置并启用 qBittorrent/Transmission")
	}
	return targets, nil
}

// collectDiag 返回当前宿主下载器/站点解析结果（只读，不添加/不修改任何种子），用于排查宿主资源复用是否生效。
func (p *Plugin) collectDiag(ctx context.Context) (map[string]any, error) {
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()
	targets, err := p.resolveTargets(ctx, host)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(targets))
	for _, tgt := range targets {
		item := map[string]any{"name": tgt.displayName(), "type": tgt.Type}
		if tgt.Err != "" {
			item["error"] = tgt.Err
		} else {
			completed := 0
			for _, tr := range tgt.Torrents {
				if tr.Progress >= 0.999 {
					completed++
				}
			}
			item["count"] = len(tgt.Torrents)
			item["completed"] = completed
		}
		items = append(items, item)
	}
	info := map[string]any{
		"mode":                 "host",
		"targets":              items,
		"selected_downloaders": splitCSVList(cfg.HostDownloaders),
		"selected_sites":       splitCSVList(cfg.HostSites),
	}
	if host != nil {
		siteCtx, siteCancel := hostCallDeadline(ctx, 30*time.Second)
		sites, serr := host.ListSites(siteCtx)
		siteCancel()
		if serr != nil {
			info["sites_error"] = serr.Error()
		} else {
			enabled, cookie, apiKey, rss, supportsAPI := 0, 0, 0, 0, 0
			for _, s := range sites {
				if !s.Enabled {
					continue
				}
				enabled++
				if s.HasCookie {
					cookie++
				}
				if s.HasAPIKey {
					apiKey++
				}
				if s.RSS {
					rss++
				}
				if s.SupportsAPI {
					supportsAPI++
				}
			}
			info["host_sites"] = map[string]any{
				"total": len(sites), "enabled": enabled,
				"with_cookie": cookie, "with_apikey": apiKey,
				"with_rss": rss, "supports_api": supportsAPI,
				"with_rate_limit": len(buildHostSiteRateRules(sites)),
			}
			info["host_features"] = map[string]any{
				"site_fetch_torrent": p.hostFeature(pluginsdk.HostFeatureSiteFetchTorrent),
				"site_fetch_api":     p.hostFeature(pluginsdk.HostFeatureSiteFetchAPI),
				"site_rate_limit":    p.hostFeature(pluginsdk.HostFeatureSiteRateLimit),
			}
		}
	}
	return info, nil
}

// consumeOneShot 处理一次性开关「清除缓存后运行 / 立即运行一次」：
// 清除缓存后运行 → 清空成功/临时失败/永久失败缓存；两个开关都会被重置为 false 并写回配置。
// 返回 true 表示需要立即执行一次辅种。
func (p *Plugin) consumeOneShot(ctx context.Context) (bool, error) {
	p.cfgMu.Lock()
	defer p.cfgMu.Unlock()

	p.mu.Lock()
	clear := p.cfg.ClearCache
	once := p.cfg.OnlyOnce
	if !clear && !once {
		p.mu.Unlock()
		return false, nil
	}
	p.cfg.ClearCache = false
	p.cfg.OnlyOnce = false
	cfgMap := p.configMapLocked()
	host := p.host
	p.mu.Unlock()

	if host != nil {
		saveCtx := context.WithoutCancel(ctx)
		if err := host.ConfigSave(saveCtx, cfgMap); err != nil {
			// 持久化失败时不消费开关、不清空缓存，避免重启后开关与缓存状态不一致。
			p.mu.Lock()
			p.cfg.ClearCache = clear
			p.cfg.OnlyOnce = once
			p.mu.Unlock()
			return false, err
		}
		if clear {
			if err := p.clearCachesNow(saveCtx, host); err != nil {
				p.mu.Lock()
				p.cfg.ClearCache = clear
				p.cfg.OnlyOnce = once
				p.mu.Unlock()
				return false, fmt.Errorf("清除缓存失败: %w", err)
			}
		}
		return clear || once, nil
	}
	if clear {
		if err := p.clearCachesNow(ctx, nil); err != nil {
			return false, err
		}
	}
	return clear || once, nil
}

func (p *Plugin) runOnceAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		_, _ = p.runReseed(ctx)
	}()
}

// siteRateRule 单站取种限频规则：最小间隔 / 每轮上限 / 滚动 24 小时上限；<=0 表示不限制。
type siteRateRule struct {
	Interval time.Duration
	PerRun   int
	Daily    int
}

// parseSiteRateRules 解析「单站取种限频」配置：
// 每行：站点ID或* 最小间隔秒数 每轮上限 滚动24小时上限。
// 规则格式错误的站点记入 bad（暂停该站点取种）；"*" 表示默认规则。
func parseSiteRateRules(raw string) (rules map[string]siteRateRule, bad map[string]bool) {
	rules = map[string]siteRateRule{}
	bad = map[string]bool{}
	for _, line := range webui.SplitLines(raw) {
		fields := strings.Fields(strings.ReplaceAll(line, ",", " "))
		if len(fields) == 0 {
			continue
		}
		id := strings.TrimSpace(fields[0])
		if id == "" {
			continue
		}
		if len(fields) != 4 {
			bad[id] = true
			continue
		}
		iv, e1 := strconv.Atoi(fields[1])
		pr, e2 := strconv.Atoi(fields[2])
		dl, e3 := strconv.Atoi(fields[3])
		if e1 != nil || e2 != nil || e3 != nil || iv < 0 || pr < 0 || dl < 0 {
			bad[id] = true
			continue
		}
		rules[id] = siteRateRule{Interval: time.Duration(iv) * time.Second, PerRun: pr, Daily: dl}
	}
	return rules, bad
}

// siteRuleFor 取站点生效规则：站点专属规则优先，缺失时退回 "*" 默认规则。
func siteRuleFor(rules map[string]siteRateRule, sid int) (siteRateRule, bool) {
	if r, ok := rules[strconv.Itoa(sid)]; ok {
		return r, true
	}
	if r, ok := rules["*"]; ok {
		return r, true
	}
	return siteRateRule{}, false
}

// isPluginReseedTorrent 判断任务是否为本插件的辅种产物：
// hash 在成功辅种缓存 doneSet 中，或同时带有 LabelsAfterSeed 配置的全部标签。
func isPluginReseedTorrent(tr downloader.Torrent, labels map[string]bool, done map[string]bool) bool {
	h := strings.ToLower(strings.TrimSpace(tr.Hash))
	if h != "" && done[h] {
		return true
	}
	if len(labels) == 0 {
		return false
	}
	have := make(map[string]bool, len(tr.Tags))
	for _, t := range tr.Tags {
		if s := strings.ToLower(strings.TrimSpace(t)); s != "" {
			have[s] = true
		}
	}
	for l := range labels {
		if !have[l] {
			return false
		}
	}
	return true
}

// cleanupDeadSeeds 清理本地文件缺失的死辅种（仅移除下载器任务，保留文件）。
// 安全保护：仅当下载器保存根目录在本进程可见（os.Stat 成功）时才检查缺失，
// 避免插件容器看不到下载目录时误删全部任务；保护期内新加入的种子不处理。
func (p *Plugin) cleanupDeadSeeds(ctx context.Context, host *pluginsdk.HostClient, targets []*targetDownloader, protectHours int) {
	if host == nil {
		return
	}
	if protectHours < 0 {
		protectHours = 0
	}
	protectSec := int64(protectHours) * 3600
	now := time.Now().Unix()
	visible := map[string]bool{}
	p.mu.RLock()
	labelSet := map[string]bool{}
	for _, l := range webui.SplitCSV(p.cfg.LabelsAfterSeed) {
		if s := strings.ToLower(strings.TrimSpace(l)); s != "" {
			labelSet[s] = true
		}
	}
	doneSnap := make(map[string]bool, len(p.doneSet))
	for h := range p.doneSet {
		doneSnap[strings.ToLower(strings.TrimSpace(h))] = true
	}
	p.mu.RUnlock()
	for _, tgt := range targets {
		if ctx.Err() != nil {
			return
		}
		if tgt.Err != "" {
			continue
		}
		for _, tr := range tgt.Torrents {
			if ctx.Err() != nil {
				return
			}
			if tr.Progress < 0.999 {
				continue
			}
			// 范围保护：只清理本插件产生的辅种（带全部辅种标签或命中成功缓存），绝不触碰用户原始源种。
			if !isPluginReseedTorrent(tr, labelSet, doneSnap) {
				continue
			}
			if tr.SavePath == "" || !filepath.IsAbs(tr.SavePath) {
				continue
			}
			canSee, seen := visible[tr.SavePath]
			if !seen {
				if st, serr := os.Stat(tr.SavePath); serr == nil && st.IsDir() {
					canSee = true
				}
				visible[tr.SavePath] = canSee
			}
			if !canSee {
				// 保存根目录本身不可见：大概率是插件与下载器不在同一文件系统命名空间，跳过以保证安全。
				continue
			}
			checkPath := strings.TrimSpace(tr.ContentPath)
			if checkPath == "" && strings.TrimSpace(tr.Name) != "" {
				checkPath = path.Join(tr.SavePath, tr.Name)
			}
			if checkPath == "" || !filepath.IsAbs(checkPath) {
				continue
			}
			if _, serr := os.Stat(checkPath); serr == nil || !os.IsNotExist(serr) {
				continue
			}
			// 文件缺失 → 死辅种；保护期内不处理（AddedOn 未知时同样跳过）。
			if tr.AddedOn <= 0 || now-tr.AddedOn < protectSec {
				continue
			}
			if !p.hostFeature(pluginsdk.HostFeatureDownloaderDeleteGuard) {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: tr.Name, InfoHash: tr.Hash, Status: "跳过清理死辅种：宿主不支持 added_on 代际保护"})
				continue
			}
			addedOn := tr.AddedOn
			ok, _, derr := host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{
				Downloader:  tgt.displayName(),
				Hash:        tr.Hash,
				AddedOn:     &addedOn,
				DeleteFiles: false,
			})
			if derr != nil {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: tr.Name, InfoHash: tr.Hash, Status: "清理死辅种失败: " + truncateForLog(derr.Error(), 100)})
				continue
			}
			if ok {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: tr.Name, InfoHash: tr.Hash, Status: "已清理死辅种(保留文件)"})
			}
		}
	}
}

func (p *Plugin) runReseed(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()
	// 无论正常结束还是中途取消/出错，都尽力把历史与缓存落盘（使用不随 ctx 取消的上下文）。
	defer func() { _ = p.flushCaches(context.WithoutCancel(ctx)) }()

	if err := ctx.Err(); err != nil {
		return "", err
	}

	// 「清除缓存后运行 / 立即运行一次」为一次性开关，运行时先消费掉。
	if _, err := p.consumeOneShot(ctx); err != nil {
		return "", fmt.Errorf("一次性运行开关未能持久化，已中止本轮: %w", err)
	}
	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	if cfg.Token == "" {
		pluginsdk.LogWarn("IYUUAutoSeed 跳过运行：未配置 IYUU Token", nil)
		return "", fmt.Errorf("未配置 IYUU Token")
	}
	pluginsdk.LogInfo("IYUUAutoSeed 开始辅种", map[string]any{
		"cron": cfg.Cron, "notify": cfg.Notify, "host_downloaders": cfg.HostDownloaders,
		"delete_missing": cfg.DeleteMissing,
	})

	allTargets, err := p.resolveTargets(ctx, host)
	if err != nil {
		return "", err
	}
	// 下载器选择：host_downloaders 为空表示全部；勾选后仅使用勾选的下载器（读取失败的目标跳过）。
	var managedTargets []*targetDownloader
	for _, tgt := range allTargets {
		if !hostDownloaderAllowed(cfg.HostDownloaders, tgt.displayName()) {
			continue
		}
		if tgt.Err != "" {
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: tgt.displayName(), InfoHash: "", Status: "读取种子列表失败: " + truncateForLog(tgt.Err, 100)})
			continue
		}
		managedTargets = append(managedTargets, tgt)
	}
	if len(managedTargets) == 0 {
		pluginsdk.LogWarn("IYUUAutoSeed 跳过运行：所选下载器不存在或不可用", map[string]any{"host_downloaders": cfg.HostDownloaders})
		return "", fmt.Errorf("所选下载器不存在或不可用，请重新选择下载器")
	}
	pluginsdk.LogInfo("IYUUAutoSeed 下载器目标就绪", map[string]any{
		"target_count": len(managedTargets), "host_downloaders": cfg.HostDownloaders,
	})
	scanTargets := append([]*targetDownloader(nil), managedTargets...)
	// 主辅分离：可多选「辅种下载器」，新辅种统一加入这些下载器；它们不参与来源扫描
	// （若排除后没有其它来源下载器，则来源扫描回退为原勾选，允许辅种下载器同时作为来源）。
	var separateTargets []*targetDownloader
	if raw := strings.TrimSpace(cfg.SeparateDown); raw != "" {
		seenSep := map[*targetDownloader]bool{}
		for _, name := range webui.SplitCSV(raw) {
			var found *targetDownloader
			for _, tgt := range allTargets {
				if strings.EqualFold(tgt.displayName(), name) {
					found = tgt
					break
				}
			}
			if found == nil {
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: name, InfoHash: "", Status: "主辅分离下载器不存在，已忽略该配置"})
				continue
			}
			if !seenSep[found] {
				seenSep[found] = true
				separateTargets = append(separateTargets, found)
			}
		}
		if len(separateTargets) > 0 {
			filtered := make([]*targetDownloader, 0, len(scanTargets))
			for _, tgt := range scanTargets {
				if !seenSep[tgt] {
					filtered = append(filtered, tgt)
				}
			}
			if len(filtered) > 0 {
				scanTargets = filtered
			}
		}
	}
	scanSet := make(map[*targetDownloader]bool, len(scanTargets))
	for _, tgt := range scanTargets {
		scanSet[tgt] = true
	}
	// 死辅种清理范围：勾选的下载器（含主辅分离下载器，去重）。
	cleanupTargets := append([]*targetDownloader(nil), managedTargets...)
	for _, tgt := range separateTargets {
		if !hostDownloaderAllowed(cfg.HostDownloaders, tgt.displayName()) {
			cleanupTargets = append(cleanupTargets, tgt)
		}
	}

	// 清理本地文件缺失的死辅种（仅删除任务，保留文件）。
	if cfg.DeleteMissing {
		protectHours := 6
		if v, perr := strconv.Atoi(strings.TrimSpace(cfg.MissingProtect)); perr == nil && v >= 0 {
			protectHours = v
		}
		p.cleanupDeadSeeds(ctx, host, cleanupTargets, protectHours)
	}

	noLabels := map[string]bool{}
	for _, l := range webui.SplitCSV(cfg.NoLabels) {
		noLabels[strings.ToLower(l)] = true
	}
	// V3: 体积过滤（GB），辅种体积小于设定值则跳过
	var minSizeGB float64
	if s := strings.TrimSpace(cfg.Size); s != "" {
		if f, ferr := strconv.ParseFloat(s, 64); ferr == nil && f > 0 {
			minSizeGB = f
		}
	}
	// V3: 不辅种数据文件目录（每行一个），保存路径前缀命中则跳过
	var noPaths []string
	if np := strings.TrimSpace(cfg.NoPaths); np != "" {
		for _, line := range webui.SplitLines(np) {
			if l := strings.TrimSpace(line); l != "" {
				noPaths = append(noPaths, l)
			}
		}
	}

	// V3 在扫描阶段会跳过已有失败缓存的源种子，减少无谓的 API 查询。
	p.mu.RLock()
	srcErrCached := make(map[string]bool)
	for h := range p.errSet {
		srcErrCached[h] = true
	}
	for h := range p.permErrSet {
		srcErrCached[h] = true
	}
	p.mu.RUnlock()

	// V3 auto_seed(): 每个来源下载器独立扫描并独立判断“已存在”，
	// 同一 hash 出现在多个下载器时各下载器保留自己的保存路径与候选。
	existingByTarget := make(map[*targetDownloader]map[string]bool, len(allTargets))
	for _, target := range allTargets {
		if target.Err != "" {
			continue
		}
		set := make(map[string]bool, len(target.Torrents))
		for _, tr := range target.Torrents {
			th := strings.ToLower(strings.TrimSpace(tr.Hash))
			if th != "" {
				set[th] = true
			}
		}
		existingByTarget[target] = set
	}
	type sourceRef struct {
		target  *targetDownloader
		torrent downloader.Torrent
	}
	querySource := map[string][]sourceRef{}
	seenPerTarget := make(map[*targetDownloader]map[string]bool, len(scanTargets))
	seenAny := map[string]bool{}
	var queryHashes []string
	for _, target := range scanTargets {
		seenTarget := make(map[string]bool)
		seenPerTarget[target] = seenTarget
		for _, tr := range target.Torrents {
			th := strings.ToLower(strings.TrimSpace(tr.Hash))
			if th == "" || seenTarget[th] {
				continue
			}
			// V3：已有失败缓存的源种子不参与本次 IYUU 查询。
			if srcErrCached[th] {
				continue
			}
			if tr.Progress < 0.999 {
				continue
			}
			// 校验中/错误/文件缺失的种子不算已完成做种来源，避免把未校验完成的任务送去辅种查询。
			lowState := strings.ToLower(strings.TrimSpace(tr.State))
			if strings.Contains(lowState, "check") || strings.Contains(lowState, "verif") ||
				strings.Contains(lowState, "error") || strings.Contains(lowState, "missing") {
				continue
			}
			skip := false
			for _, tg := range tr.Tags {
				if noLabels[strings.ToLower(tg)] {
					skip = true
					break
				}
			}
			if skip {
				continue
			}
			// V3: 保存路径过滤
			if len(noPaths) > 0 && tr.SavePath != "" {
				for _, np := range noPaths {
					if pathWithin(tr.SavePath, np) {
						skip = true
						break
					}
				}
				if skip {
					continue
				}
			}
			// V3: 体积过滤（t.Size 字节）
			if minSizeGB > 0 {
				if float64(tr.Size)/1024/1024/1024 < minSizeGB {
					continue
				}
			}
			tr.Hash = th
			seenTarget[th] = true
			querySource[th] = append(querySource[th], sourceRef{target: target, torrent: tr})
			if !seenAny[th] {
				seenAny[th] = true
				queryHashes = append(queryHashes, th)
			}
		}
	}
	if len(queryHashes) == 0 {
		nowStr := time.Now().Format("2006-01-02 15:04:05")
		p.mu.Lock()
		p.lastRun = nowStr
		p.runStats = runStats{}
		p.mu.Unlock()
		return "下载器中无满足条件的已完成种子", nil
	}

	cli := &http.Client{Timeout: iyuuHTTPTimeout}
	var sitesResp struct {
		Sites []iyuuSite `json:"sites"`
	}
	if err := iyuuReq(ctx, cli, cfg.Token, http.MethodGet, "/reseed/sites/index", nil, &sitesResp); err != nil {
		return "", fmt.Errorf("拉取 IYUU 站点清单失败: %w", err)
	}
	if len(sitesResp.Sites) == 0 {
		// 上游异常返回空清单时直接中止，避免把全部候选误记为“站点信息缺失”并写入失败缓存。
		return "", fmt.Errorf("IYUU 返回的站点清单为空，已中止本次辅种")
	}
	siteMap := map[int]iyuuSite{}
	var allSids []int
	for _, s := range sitesResp.Sites {
		siteMap[s.ID] = s
		allSids = append(allSids, s.ID)
	}

	var reportResp struct {
		SidSHA1 string `json:"sid_sha1"`
	}
	if err := iyuuReq(ctx, cli, cfg.Token, http.MethodPost, "/reseed/sites/reportExisting", map[string]any{"sid_list": allSids}, &reportResp); err != nil {
		return "", fmt.Errorf("IYUU 汇报站点失败: %w", err)
	}

	// Parse passkeys & optional CookieCloud
	passkeys := map[string]string{}
	for _, line := range webui.SplitLines(cfg.SitePasskeys) {
		parts := strings.Split(line, "|")
		if len(parts) >= 2 {
			passkeys[strings.ToLower(strings.TrimSpace(parts[0]))] = strings.TrimSpace(parts[1])
		}
	}
	var ccPayload *cookiecloud.Payload
	ccErrMsg := ""
	if cfg.CookieCloudUUID != "" && cfg.CookieCloudPassword != "" {
		cc := cookiecloud.NewClient(cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
		if pl, cerr := cc.Fetch(ctx); cerr == nil {
			ccPayload = pl
		} else {
			ccErrMsg = cerr.Error()
		}
	}
	// 复用宿主站点配置：始终读取脱敏元数据（域名/是否启用/是否配置 Cookie/API Key），凭据不离开宿主。
	var hostSites []pluginsdk.SiteSummary
	hostSiteErr := ""
	if host != nil {
		listCtx, listCancel := hostCallDeadline(ctx, 45*time.Second)
		listed, lerr := host.ListSites(listCtx)
		listCancel()
		if lerr != nil {
			hostSiteErr = lerr.Error()
		} else {
			hostSites = listed
		}
	}
	// 用户勾选的辅种站点（宿主站点 ID）；为空表示不限制。
	selectedSiteIDs := parseIDSetCSV(cfg.HostSites)
	if hostSiteErr != "" && len(selectedSiteIDs) > 0 {
		// 已显式勾选宿主站点但读取宿主站点列表失败：无法做站点归属判断，直接失败中止，
		// 避免跳过所有候选却显示“辅种完成 0 条”造成误以为站点无幼苗。
		msg := "读取宿主站点失败，无法按所选辅种站点过滤: " + truncateForLog(hostSiteErr, 120)
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "宿主站点", Torrent: "-", InfoHash: "", Status: msg})
		return "", errors.New(msg)
	}
	// 宿主 v1.0.16+ 的 SiteSummary 暴露站点访问频率流控字段（limit_interval/limit_count/limit_seconds），
	// 且宿主 SiteFetch/FetchSiteTorrent 自身也会执行共享限流；插件在每轮读取这些字段，在每次站点请求前
	// 按同一窗口/最小间隔等待（直连回退同样受约束），与插件自有 site_rate_limit 叠加，较严格者生效。
	// 旧宿主不返回这些字段（全为 0）时规则为空，自动跳过，行为与之前一致。
	if limiter := p.initHostSiteRateLimiter(ctx, host, hostSites); limiter != nil {
		pluginsdk.LogInfo("IYUUAutoSeed 已启用宿主站点限流", map[string]any{"site_rules": len(limiter.rules)})
		// 每次请求记录后都会保存；这里兜底保存一次，避免本轮最终状态未落盘。
		defer limiter.save(context.WithoutCancel(ctx))
	}

	// Query in batches of 50（对齐上游 V3.2.37：降低高峰期 IYUU 读超时风险）。
	// 宿主下载器 ControlTorrents 仍使用独立的 200 条硬上限；这里是 IYUU API 批次。
	addedCnt := 0
	matchedCnt := 0 // V3 realtotal：通过站点/凭证校验后进入下载的候选数
	totalCnt := 0   // V3 total：进入下载尝试阶段的候选数（过滤掉已存在/已缓存后）
	cachedCnt := 0  // V3 cached：本次加入失败缓存的条数
	failedCnt := 0
	apiFailedCnt := 0
	existCnt := 0
	var detailRows [][]string
	baseTags := webui.SplitCSV(cfg.LabelsAfterSeed)
	lastSiteReq := map[int]time.Time{} // 按站点限速
	// 单站取种限频：规则来自「单站取种限频」配置；空=沿用默认固定间隔。
	rateRules, rateBad := parseSiteRateRules(cfg.SiteRateLimit)
	// 宿主站点访问频率流控（limit_interval/limit_count/limit_seconds）由 siteHostRateLimiter 在每次实际外发前统一执行，
	// 这里仍保留插件既有「单站取种限频」（每轮/24h）兼容配置；两者叠加时更严格的一方生效。
	var rateTimes map[string][]int64
	if len(rateRules) > 0 && host != nil {
		saved := map[string][]int64{}
		if found, kerr := host.KVGet(ctx, kvRateKey, &saved); kerr == nil && found && saved != nil {
			rateTimes = saved
		}
	}
	if rateTimes == nil {
		rateTimes = map[string][]int64{}
	}
	// 清理超过 24h 的滚动计数
	pruneNow := time.Now().Unix()
	for k, arr := range rateTimes {
		kept := make([]int64, 0, len(arr))
		for _, ts := range arr {
			if pruneNow-ts < 86400 {
				kept = append(kept, ts)
			}
		}
		if len(kept) == 0 {
			delete(rateTimes, k)
		} else {
			rateTimes[k] = kept
		}
	}
	rateRun := map[string]int{} // 本轮各站点已取种次数
	// 限频计数在每次取种前就扣减；无论本轮正常结束、取消还是中途报错都必须落盘，
	// 否则中断的运行会丢掉已消耗的每日额度（defer 使用不可取消上下文）。
	if len(rateRules) > 0 && host != nil {
		defer func() {
			_ = host.KVSet(context.WithoutCancel(ctx), kvRateKey, rateTimes)
		}()
	}
	const batchSize = 50
	totalBatches := (len(queryHashes) + batchSize - 1) / batchSize
	// 接口抖动容忍（对齐上游 V3）：同一轮最多容忍 iyuuSoftFailTolerance 次可恢复失败
	// （时间戳过期/无响应），超过后即中止剩余批次，避免 IYUU 整体不可用时每批都白等一个超时窗口。
	softFails := 0
	emptyBatches := 0
	aborted := false
	abortReason := ""
	skippedBatches := 0

	// 对齐 V3：sid_sha1 过期（站点哈希值 require）时重新上报站点并重试一次。
	refreshSidSHA1 := func() error {
		var rr struct {
			SidSHA1 string `json:"sid_sha1"`
		}
		if err := iyuuReq(ctx, cli, cfg.Token, http.MethodPost, "/reseed/sites/reportExisting", map[string]any{"sid_list": allSids}, &rr); err != nil {
			return err
		}
		if strings.TrimSpace(rr.SidSHA1) != "" {
			reportResp.SidSHA1 = rr.SidSHA1
		}
		return nil
	}

	for i := 0; i < len(queryHashes); i += batchSize {
		batchNo := i/batchSize + 1
		end := i + batchSize
		if end > len(queryHashes) {
			end = len(queryHashes)
		}
		batch := append([]string(nil), queryHashes[i:end]...)
		sort.Strings(batch)
		jsonBytes, _ := json.Marshal(batch)
		sum := sha1.Sum(jsonBytes)
		var reseedData map[string]struct {
			Torrent torrentCandidateList `json:"torrent"`
		}
		queryBatch := func() error {
			reseedData = nil
			return iyuuReq(ctx, cli, cfg.Token, http.MethodPost, "/reseed/index/index", map[string]any{
				"hash":      string(jsonBytes),
				"sha1":      hex.EncodeToString(sum[:]),
				"sid_sha1":  reportResp.SidSHA1,
				"timestamp": time.Now().Unix(),
				"version":   iyuuVersion,
			}, &reseedData)
		}
		err := queryBatch()
		if err != nil && isIYUUSiteHashError(err) {
			if rerr := refreshSidSHA1(); rerr == nil {
				err = queryBatch()
			} else {
				// 重报站点失败时沿用其真实原因（读超时/鉴权失败等），交给下方统一归类。
				err = rerr
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			errKind := classifyIYUUBatchError(err)
			if errKind == iyuuBatchErrorEmpty {
				// 业务 404 / “未查询到可辅种数据”：按批查询时空批次很常见，跳过该批继续，不记为接口失败。
				emptyBatches++
				continue
			}
			// 不再静默吞掉：记入 apiFailedCnt 并写入一条历史记录
			apiFailedCnt++
			batchLabel := fmt.Sprintf("批次 %d/%d", batchNo, totalBatches)
			truncatedErr := truncateForLog(err.Error(), 120)
			switch errKind {
			case iyuuBatchErrorAuth:
				aborted = true
				abortReason = iyuuBatchErrorAuth
				skippedBatches = totalBatches - batchNo
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "IYUU API", Torrent: batchLabel, InfoHash: "", Status: "IYUU 鉴权失败，中止本轮: " + truncatedErr})
				pluginsdk.LogWarn("IYUU 鉴权失败，本轮辅种中止", map[string]any{
					"batch": batchNo, "total_batches": totalBatches, "error": truncateForLog(err.Error(), 160),
				})
			case iyuuBatchErrorSoft:
				softFails++
				if softFails > iyuuSoftFailTolerance {
					aborted = true
					abortReason = iyuuBatchErrorSoft
					skippedBatches = totalBatches - batchNo
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "IYUU API", Torrent: batchLabel, InfoHash: "", Status: fmt.Sprintf("接口连续抖动超过容忍次数（%d 次），中止本轮: %s", iyuuSoftFailTolerance, truncatedErr)})
					pluginsdk.LogWarn("IYUU 接口连续抖动超过容忍次数，中止本轮", map[string]any{
						"batch": batchNo, "total_batches": totalBatches, "soft_fails": softFails, "error": truncateForLog(err.Error(), 160),
					})
				} else {
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "IYUU API", Torrent: batchLabel, InfoHash: "", Status: fmt.Sprintf("查询失败（接口抖动 %d/%d，已跳过该批）: %s", softFails, iyuuSoftFailTolerance, truncatedErr)})
					pluginsdk.LogWarn("IYUU 接口临时失败，本批跳过，下一批继续", map[string]any{
						"batch": batchNo, "total_batches": totalBatches, "soft_fails": softFails, "error": truncateForLog(err.Error(), 160),
					})
				}
			default:
				aborted = true
				abortReason = iyuuBatchErrorAPI
				skippedBatches = totalBatches - batchNo
				p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "IYUU API", Torrent: batchLabel, InfoHash: "", Status: "查询失败，中止本轮: " + truncatedErr})
				pluginsdk.LogWarn("IYUU 接口异常，中止本轮剩余批次", map[string]any{
					"batch": batchNo, "total_batches": totalBatches, "error": truncateForLog(err.Error(), 160),
				})
			}
			if aborted {
				break
			}
			continue
		}
		for srcHash, item := range reseedData {
			srcKey := strings.ToLower(strings.TrimSpace(srcHash))
			refs := querySource[srcKey]
			if len(refs) == 0 {
				// 上游返回了本轮未查询的 hash，忽略以避免使用错误的下载器或空保存路径。
				continue
			}
			srcT := refs[0].torrent // 仅用于站点/日志展示；各下载器保存路径在添加阶段按 ref 取值

			for _, cand := range item.Torrent {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				nh := strings.ToLower(strings.TrimSpace(cand.InfoHash))
				if nh == "" || cand.SID <= 0 {
					continue
				}
				p.mu.RLock()
				alreadyDone := p.doneSet[nh]
				alreadyErr := p.errSet[nh]
				alreadyPermErr := p.permErrSet[nh]
				p.mu.RUnlock()
				// 成功/失败缓存检查在 V3 中位于进入 __download_torrent 之前，不计入 total。
				if alreadyDone || alreadyErr || alreadyPermErr {
					continue
				}
				// V3：进入 __download_torrent 即计入 total。
				totalCnt++
				site, ok := siteMap[cand.SID]
				if !ok {
					// V3：站点/下载页信息缺失 → 临时失败缓存。
					failedCnt++
					cachedCnt++
					p.recordErr(ctx, nh)
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "IYUU API", Torrent: srcT.Name, InfoHash: nh, Status: fmt.Sprintf("站点信息缺失 (sid=%d)", cand.SID)})
					continue
				}
				// 站点地址解析：优先 base_url，缺失时退回 site 字段（兼容上游只有 site 的场景）
				dom := strings.ToLower(strings.TrimSpace(site.BaseURL))
				if dom == "" {
					dom = strings.ToLower(strings.TrimSpace(site.Site))
				}
				if dom == "" {
					failedCnt++
					cachedCnt++
					p.recordErr(ctx, nh)
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "IYUU API", Torrent: srcT.Name, InfoHash: nh, Status: fmt.Sprintf("站点地址缺失 (sid=%d)", cand.SID)})
					continue
				}
				pk := matchPasskey(dom, passkeys)
				ck := ""
				if ccPayload != nil {
					ck = cookiecloud.ExtractDomainCookieString(ccPayload, dom)
				}
				// CookieCloud cookie 只允许发送到 IYUU 站点域名及其子域，禁止
				// IYUU 返回的绝对 CDN/镜像下载链接意外携带站点 Cookie。
				if !urlHostMatchesDomain(siteBaseURL(site), dom) {
					ck = ""
				}
				var hs *hostSiteInfo
				if len(hostSites) > 0 {
					hs = matchHostSite(dom, hostSites)
				}
				// 勾选了辅种站点时，仅对选中的宿主站点辅种。
				if hs == nil {
					if len(selectedSiteIDs) > 0 {
						continue
					}
				} else if !siteSelectionAllows(selectedSiteIDs, hs.ID) {
					continue
				}
				specialKind := specialSiteKind(site)
				hostCookie := hs != nil && hs.HasCookie
				hostAPIKey := hs != nil && hs.HasAPIKey
				// Neo v1.0.15：宿主匹配到站点且具备 FetchSiteTorrent 能力时，可由宿主统一完成
				// RSS rsskey/Passkey/Cookie/API 换票并 base64 无损取种，不再要求插件本地持有凭据。
				hostTorrentCapable := p.hostTorrentFetchCapable(host, hs)
				// M-Team(MTorrent) 的宿主取种固定走 API 换票（需宿主站点已配置 API Key/Token），
				// 宿主站点仅有 Cookie/RSS 时不能视为可统一取种，否则会跳过插件侧专用链接回退导致必然失败。
				hostMTeamCapable := hostTorrentCapable && hostAPIKey
				// 通用模板若不依赖 passkey/uid 占位符（公共站点或模板已内置凭据），无凭据也可尝试下载；
				// 显式依赖占位符时必须有 passkey、CookieCloud Cookie 或宿主统一取种能力。
				canGeneric := pk != "" || ck != "" || !genericDownloadNeedsAuth(site) || hostTorrentCapable
				canSpecial := false
				switch specialKind {
				case "mteam":
					canSpecial = strings.TrimSpace(site.APIKey) != "" || hostAPIKey || hostMTeamCapable
				case "monika":
					canSpecial = strings.TrimSpace(site.RSS) != "" || hostTorrentCapable || (hs != nil && hs.RSS)
				case "gpw", "detail":
					canSpecial = ck != "" || hostCookie || hostTorrentCapable
				}
				if !canGeneric && !canSpecial {
					continue
				}
				// V3 realtotal：通过站点/凭证校验后进入辅种流程（位于已存在检查之前）。
				matchedCnt++
				// 配置了主辅分离时加入全部辅种下载器；否则按 V3 每个来源下载器分别判断已存在。
				activeRefs := refs
				if len(separateTargets) == 0 {
					missing := make([]sourceRef, 0, len(refs))
					for _, ref := range refs {
						if existingByTarget[ref.target][nh] {
							existCnt++
							continue
						}
						missing = append(missing, ref)
					}
					activeRefs = missing
					if len(activeRefs) == 0 {
						continue
					}
				}
				tid := strings.TrimSpace(string(cand.TorrentID))
				if tid == "" || tid == "null" {
					failedCnt++
					cachedCnt++
					p.recordErr(ctx, nh)
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: srcT.Name, InfoHash: nh, Status: "缺少 torrent_id，无法构造下载链接"})
					continue
				}
				// 单站取种限频：规则错误的站点暂停取种；达限（每轮/滚动24h）直接跳过。
				sidKey := strconv.Itoa(cand.SID)
				if rateBad["*"] || rateBad[sidKey] {
					continue
				}
				rateRule, hasRateRule := siteRuleFor(rateRules, cand.SID)
				if hasRateRule {
					if rateRule.PerRun > 0 && rateRun[sidKey] >= rateRule.PerRun {
						continue
					}
					if rateRule.Daily > 0 && len(rateTimes[sidKey]) >= rateRule.Daily {
						continue
					}
				}
				// 站点请求间隔/限频计数放在所有站点请求（专用页面抓取、通用种子下载）之前执行，
				// 避免详情页/API 请求绕过间隔与计数。
				gap := siteRequestGap
				if hasRateRule && rateRule.Interval > 0 {
					gap = rateRule.Interval
				}
				if gap > 0 {
					if last, ok := lastSiteReq[cand.SID]; ok {
						if wait := gap - time.Since(last); wait > 0 {
							select {
							case <-time.After(wait):
							case <-ctx.Done():
								return "", ctx.Err()
							}
						}
					}
				}
				nowReq := time.Now()
				lastSiteReq[cand.SID] = nowReq
				if hasRateRule {
					rateRun[sidKey]++
					if rateRule.Daily > 0 {
						rateTimes[sidKey] = append(rateTimes[sidKey], nowReq.Unix())
					}
				}
				dlURL := ""
				specialBuilt := false
				var specialErr error
				// M-Team 在具备宿主 FetchSiteTorrent 能力时直接传 torrent_id 交给宿主完成 API 换票+取种，
				// 避免插件侧重复换取一次性下载链接。
				if !(specialKind == "mteam" && hostMTeamCapable) {
					dlURL = buildIYUUDownloadURL(site, tid, pk)
					// 专用站点下载链接（对齐 V3）：M-Team API、Monika RSS、GPW、特殊站点详情页。
					if special, serr := p.buildSpecialDownloadURL(ctx, cli, host, hs, site, tid, ck, specialKind); serr != nil {
						if ctx.Err() != nil {
							return "", ctx.Err()
						}
						if !hostTorrentCapable {
							failedCnt++
							cachedCnt++
							p.recordErr(ctx, nh)
							p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: srcT.Name, InfoHash: nh, Status: "专用下载链接失败: " + truncateForLog(serr.Error(), 120)})
							continue
						}
						// 宿主可统一取种时容忍插件侧专用链接失败：Monika 交由宿主 Unit3D rsskey 模板构造，
						// 其它站点保留通用下载链接作为宿主取种的 download_url。
						specialErr = serr
						if specialKind == "monika" {
							dlURL = ""
						}
					} else if special != "" {
						dlURL = special
						specialBuilt = true
					}
				}
				if dlURL == "" && !hostTorrentCapable && !hostMTeamCapable {
					failedCnt++
					cachedCnt++
					p.recordErr(ctx, nh)
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: srcT.Name, InfoHash: nh, Status: "无法构造下载链接"})
					continue
				}
				// 统一追加 https=1（hdsky.me 除外）。
				if dlURL != "" {
					dlURL = applyHTTPSParam(dlURL)
				}
				candidateCookie := ck
				if candidateCookie != "" && !urlHostMatchesDomain(dlURL, dom) {
					candidateCookie = ""
				}

				tBytes, lastStatus, derr := p.downloadTorrentForCandidate(ctx, cli, host, hs, dlURL, tid, specialBuilt, candidateCookie, pk, nh, specialKind)
				if (derr != nil || len(tBytes) == 0) && specialKind == "mteam" && hostMTeamCapable && strings.TrimSpace(site.APIKey) != "" {
					// 宿主 M-Team 换票取种失败时，若插件侧配置了 API Key，回退本地直连 API 换票再取种（校验 info_hash）。
					if werr := p.waitHostSiteRate(ctx, hs); werr == nil {
						if fbURL, fbErr := mteamDirectURL(ctx, cli, site, siteBaseURL(site), tid); fbErr == nil {
							if fbBytes, code, ferr := fetchTorrentDirect(ctx, cli, applyHTTPSParam(fbURL), candidateCookie); ferr == nil && len(fbBytes) > 0 && len(fbBytes) <= maxTorrentBytes {
								if v1, v2, ok := torrentInfoHashes(fbBytes); ok && (strings.EqualFold(v1, nh) || (v2 != "" && strings.EqualFold(v2, nh))) {
									tBytes, derr = fbBytes, nil
									if code != 0 {
										lastStatus = code
									}
								}
							}
						}
					}
				}
				if (derr != nil || len(tBytes) == 0) && specialErr != nil {
					if derr == nil {
						derr = specialErr
					} else {
						derr = fmt.Errorf("%v；专用下载链接失败: %v", derr, specialErr)
					}
				}
				if derr != nil || len(tBytes) == 0 {
					if ctx.Err() != nil {
						return "", ctx.Err()
					}
					failedCnt++
					cachedCnt++
					status := describeTorrentDownloadFailure(derr, lastStatus)
					// 仅明确的种子超限永久缓存；404/410 以及详情页解析失败/网络/鉴权错误都可能由
					// 站点临时反爬、Cookie 过期、页面模板变化或种子延迟发布引起，必须按临时失败处理以便下次重试。
					if lastStatus == statusTorrentTooLarge {
						p.recordPermErr(ctx, nh)
					} else {
						p.recordErr(ctx, nh)
					}
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: srcT.Name, InfoHash: nh, Status: status})
					continue
				}
				tags := append([]string(nil), baseTags...)
				if cfg.AddHostToTag {
					// 对齐 V3：标签中追加的是站点名称（优先宿主站点名称）。
					siteName := strings.TrimSpace(site.Nickname)
					if hs != nil && strings.TrimSpace(hs.Name) != "" {
						siteName = strings.TrimSpace(hs.Name)
					}
					if siteName != "" {
						tags = append(tags, siteName)
					}
				}
				nameForLog := srcT.Name
				for _, ref := range activeRefs {
					owner := ref.target
					if owner == nil {
						owner = scanTargets[0]
					}
					srcTRef := ref.torrent
					if strings.TrimSpace(srcTRef.Name) != "" {
						nameForLog = srcTRef.Name
					}
					savePath := ""
					if cfg.ReuseSavePath {
						savePath = srcTRef.SavePath
					}
					// 辅种后增加分类；开启「分类复用(仅QB有效)」时优先沿用该来源种子的分类。
					category := strings.TrimSpace(cfg.CategoryAfter)
					// 加入目标：配置了主辅分离时加入全部选中的辅种下载器；否则加入该来源种子所在下载器。
					addTargets := separateTargets
					if len(addTargets) == 0 {
						addTargets = []*targetDownloader{owner}
					}
					addedTargets := make([]reseedAddedTarget, 0, len(addTargets))
					alreadyAll := true
					attempted := false
					ctxCanceled := false
					var lastErr error
					for _, tgt := range addTargets {
						if ctx.Err() != nil {
							ctxCanceled = true
							break
						}
						categoryTgt := category
						if cfg.CategoryReuse && downloader.IsQBit(tgt.Type) && strings.TrimSpace(srcTRef.Category) != "" {
							categoryTgt = strings.TrimSpace(srcTRef.Category)
						}
						added, already, targetHash, aerr := tgt.addTorrent(ctx, downloader.AddOptions{
							TorrentBytes: tBytes,
							FileName:     torrentFileName(site.Site, tid),
							SavePath:     savePath,
							Category:     categoryTgt,
							Tags:         tags,
							Paused:       addPaused(cfg),
							SkipChecking: cfg.SkipVerify,
						})
						if aerr != nil {
							if ctx.Err() != nil {
								ctxCanceled = true
								break
							}
							lastErr = aerr
							alreadyAll = false
							continue
						}
						attempted = true
						if added {
							alreadyAll = false
							if targetHash == "" {
								targetHash = nh
							}
							addedTargets = append(addedTargets, reseedAddedTarget{target: tgt, hash: targetHash})
						} else if already {
							// 目标下载器已存在该 hash
						} else {
							alreadyAll = false
						}
						if added || already {
							if existingByTarget[tgt] == nil {
								existingByTarget[tgt] = map[string]bool{}
							}
							existingByTarget[tgt][nh] = true
						}
					}
					if len(addedTargets) == 0 {
						if ctxCanceled {
							// 任务取消/超时：不把种子记入失败缓存，直接结束本轮。
							return "", ctx.Err()
						}
						if attempted && alreadyAll {
							p.markDone(ctx, nh)
							existCnt++
							continue
						}
						failedCnt++
						cachedCnt++
						// V3：添加失败 → 临时缓存
						p.recordErr(ctx, nh)
						status := "添加失败"
						if lastErr != nil {
							status = "添加失败: " + truncateForLog(lastErr.Error(), 120)
						}
						p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: nameForLog, InfoHash: nh, Status: status})
						if len(detailRows) < maxDetail {
							detailRows = append(detailRows, []string{
								webui.MDCell(site.Nickname, 12),
								webui.MDCell(nameForLog, 32),
								"❌ 失败",
							})
						}
						continue
					}
					addedCnt++
					// 仅当全部目标下载器添加/已存在成功时才写入成功缓存；
					// 主辅分离场景部分失败时保留重试机会，下次运行补齐失败的目标。
					if lastErr == nil && !ctxCanceled {
						p.markDone(ctx, nh)
					}
					// V3：_skipverify=true 时故意不自动开始（由用户二次确认）；
					// _skipverify=false 时追加校验任务，qB 立即 recheck，由 check_recheck 完成后开始做种。
					p.queueReseedRechecks(ctx, cfg, addedTargets, site.Nickname, nameForLog)
					if lastErr != nil {
						p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: nameForLog, InfoHash: nh, Status: "部分下载器添加失败: " + truncateForLog(lastErr.Error(), 100)})
					}
					if ctxCanceled {
						p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: nameForLog, InfoHash: nh, Status: "任务已取消，部分辅种下载器未添加，将在下次运行重试"})
						return "", ctx.Err()
					}
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: site.Nickname, Torrent: nameForLog, InfoHash: nh, Status: "辅种成功"})
					if len(detailRows) < maxDetail {
						detailRows = append(detailRows, []string{
							webui.MDCell(site.Nickname, 12),
							webui.MDCell(nameForLog, 32),
							"✅ 辅种成功",
						})
					}
				}
			}
		}
	}

	if ccErrMsg != "" {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "CookieCloud", Torrent: "-", InfoHash: "", Status: "CookieCloud 获取失败: " + truncateForLog(ccErrMsg, 120)})
	}
	if hostSiteErr != "" {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "宿主站点", Torrent: "-", InfoHash: "", Status: "读取宿主站点失败: " + truncateForLog(hostSiteErr, 120)})
	}

	// V3: auto_seed 结束前触发一次校验检查（补发 recheck / 校验完成自动开始）。
	// 接口异常中止时不再补发校验，交给下一轮，避免在 IYUU 不可用时继续触发下载器操作。
	if aborted {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "校验检查", Torrent: "-", InfoHash: "", Status: "IYUU 接口异常中止，本轮跳过校验检查，下一轮重试"})
	} else if cerr := p.checkRecheck(ctx); cerr != nil {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: "-", InfoHash: "", Status: "校验检查失败: " + truncateForLog(cerr.Error(), 120)})
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastRun = nowStr
	p.runStats = runStats{
		Total:     totalCnt,
		RealTotal: matchedCnt,
		Exist:     existCnt,
		Success:   addedCnt,
		Fail:      failedCnt,
		Cached:    cachedCnt,
	}
	p.mu.Unlock()

	resultLabel := "完成"
	if aborted {
		resultLabel = "中止"
	}
	msg := fmt.Sprintf("IYUU 辅种%s：扫描 %d 种子，返回可辅种 %d 条，实际辅种 %d 条，成功 %d 条，失败 %d 条", resultLabel, len(queryHashes), totalCnt, matchedCnt, addedCnt, failedCnt)
	if existCnt > 0 {
		msg += fmt.Sprintf("，已存在 %d 条", existCnt)
	}
	if apiFailedCnt > 0 {
		msg += fmt.Sprintf("，接口失败 %d 批", apiFailedCnt)
	}
	if emptyBatches > 0 {
		msg += fmt.Sprintf("，空批次 %d 批", emptyBatches)
	}
	if aborted {
		switch abortReason {
		case iyuuBatchErrorAuth:
			msg += "，因 IYUU 鉴权失败中止（请检查 Token）"
		case iyuuBatchErrorSoft:
			msg += "，因 IYUU 接口连续抖动超过容忍次数中止，下一轮将重试"
		default:
			msg += "，因 IYUU 接口异常中止，下一轮将重试"
		}
		if skippedBatches > 0 {
			msg += fmt.Sprintf("，剩余 %d 批本轮跳过", skippedBatches)
		}
	} else if softFails > 0 {
		msg += fmt.Sprintf("，接口抖动 %d 次已跳过对应批次", softFails)
	}
	sumFields := map[string]any{
		"scanned": len(queryHashes), "total": totalCnt, "matched": matchedCnt,
		"added": addedCnt, "failed": failedCnt, "exist": existCnt,
		"api_failed": apiFailedCnt, "cached": cachedCnt, "message": msg,
		"soft_fails": softFails, "aborted": aborted, "abort_reason": abortReason,
		"skipped_batches": skippedBatches, "empty_batches": emptyBatches,
	}
	if aborted {
		pluginsdk.LogWarn("IYUUAutoSeed 本轮辅种中止", sumFields)
	} else if failedCnt > 0 || apiFailedCnt > 0 {
		pluginsdk.LogWarn("IYUUAutoSeed 本轮辅种完成", sumFields)
	} else {
		pluginsdk.LogInfo("IYUUAutoSeed 本轮辅种完成", sumFields)
	}
	// 单次运行明细行上限，避免大库时内存堆积
	if len(detailRows) > maxDetail {
		detailRows = detailRows[:maxDetail]
	}
	// V3 的通知条件：success 或 fail 任一非零即发（这里失败含接口失败）
	if cfg.Notify && host != nil && (addedCnt > 0 || failedCnt > 0 || apiFailedCnt > 0) {
		dlLabel := ""
		names := make([]string, 0, len(allTargets))
		for _, tgt := range allTargets {
			names = append(names, tgt.displayName())
		}
		sort.Strings(names)
		if len(names) > 0 {
			dlLabel = "宿主下载器: " + strings.Join(names, ", ")
		}
		var sb strings.Builder
		sb.WriteString(webui.MDTable(
			[]string{"服务器返回可辅种总数", "实际可辅种数", "已存在", "成功", "失败"},
			[][]string{{
				fmt.Sprintf("**%d 条**", totalCnt),
				fmt.Sprintf("%d 条", matchedCnt),
				fmt.Sprintf("%d 条", existCnt),
				fmt.Sprintf("%d 条", addedCnt),
				fmt.Sprintf("%d 条", failedCnt),
			}},
		))
		if cachedCnt > 0 {
			sb.WriteString(fmt.Sprintf("\n%d 条失败记录已加入缓存", cachedCnt))
		}
		if aborted {
			if skippedBatches > 0 {
				sb.WriteString(fmt.Sprintf("\n⚠️ IYUU 接口请求失败 **%d** 批（剩余 **%d** 批本轮跳过）", apiFailedCnt, skippedBatches))
			} else {
				sb.WriteString(fmt.Sprintf("\n⚠️ IYUU 接口请求失败 **%d** 批", apiFailedCnt))
			}
		} else if apiFailedCnt > 0 {
			sb.WriteString(fmt.Sprintf("\n⚠️ IYUU 接口请求失败 **%d** 批（已跳过该批）", apiFailedCnt))
		}
		if aborted {
			switch abortReason {
			case iyuuBatchErrorAuth:
				sb.WriteString("\n❌ 本轮因 IYUU 鉴权失败中止，请检查插件内的 IYUU 令牌")
			case iyuuBatchErrorSoft:
				sb.WriteString(fmt.Sprintf("\n❌ 本轮因 IYUU 接口连续抖动超过容忍次数（%d 次）中止，下一轮会重试", iyuuSoftFailTolerance))
			default:
				sb.WriteString("\n❌ 本轮因 IYUU 接口异常中止，下一轮会重试")
			}
		} else if softFails > 0 {
			sb.WriteString(fmt.Sprintf("\n⚠️ IYUU 接口抖动 %d 次，已跳过对应批次，本轮其余批次继续", softFails))
		}
		if ccErrMsg != "" {
			sb.WriteString(fmt.Sprintf("\n⚠️ CookieCloud 获取失败：%s", webui.MDCell(ccErrMsg, 120)))
		}
		if len(detailRows) > 0 {
			sb.WriteString("\n")
			show := detailRows
			if len(show) > 15 {
				show = show[:15]
			}
			sb.WriteString(webui.MDTable([]string{"辅种站点", "种子名称", "状态"}, show))
			if len(detailRows) > 15 {
				sb.WriteString(fmt.Sprintf("\n另有 **%d** 条记录未展开，详见插件「运行记录」。", len(detailRows)-15))
			}
		}
		sb.WriteString(fmt.Sprintf("\n⏰ %s · 下载器 `%s`", nowStr, dlLabel))
		title := "🌱 IYUU 自动辅种完成"
		if aborted {
			title = "⚠️ IYUU 自动辅种中止"
		}
		res, nerr := host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: "站点",
			Title: title,
			Text:  sb.String(),
		})
		if nerr != nil || res == nil || !res.Success {
			status := "通知发送失败"
			if nerr != nil {
				status = "通知发送失败: " + truncateForLog(nerr.Error(), 120)
			} else if res != nil && strings.TrimSpace(res.Message) != "" {
				status = "通知发送失败: " + truncateForLog(res.Message, 120)
			}
			p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "通知", Torrent: "", InfoHash: "", Status: status})
		}
	}
	return msg, nil
}

var (
	// 属性名前要求空白，避免把 data-href / data-action 误识别为 href / action。
	reAnchorHref = regexp.MustCompile(`(?is)<a\b[^>]*\shref\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	reFormAction = regexp.MustCompile(`(?is)<form\b[^>]*\saction\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	// Monika RSS 中的 rsskey：/rss/<数字>.<key>
	reMonikaRSS = regexp.MustCompile(`(?i)/rss/\d+\.(\w+)`)
)

// ---------------- 宿主站点复用 ----------------

// hostSiteInfo 表示宿主中匹配到的站点（仅脱敏元数据与布尔凭据状态，不含 Cookie/APIKey 明文）。
type hostSiteInfo struct {
	ID          int64
	Name        string
	Domain      string
	Schema      string
	APIURLHost  string
	RSS         bool
	SupportsAPI bool
	HasCookie   bool
	HasAPIKey   bool
}
type siteHostRateRule struct {
	Interval int // 窗口秒数
	Count    int // 窗口内最大次数
	Seconds  int // 最小间隔秒数
}
type siteHostRateLimiter struct {
	mu     sync.Mutex
	rules  map[int64]siteHostRateRule
	times  map[int64][]int64
	saveFn func(context.Context, map[int64][]int64)
	nowFn  func() time.Time
}

// buildHostSiteRateRules 从宿主 SiteSummary 提取站点访问频率流控规则：
// limit_interval 秒内最多 limit_count 次，且相邻两次请求至少间隔 limit_seconds 秒。
// 仅处理已启用站点；字段缺失（旧宿主）或未配置限流的站点不生成规则。
func buildHostSiteRateRules(sites []pluginsdk.SiteSummary) map[int64]siteHostRateRule {
	rules := map[int64]siteHostRateRule{}
	for _, s := range sites {
		if s.ID <= 0 || !s.Enabled {
			continue
		}
		rule := siteHostRateRule{
			Interval: max(0, s.LimitInterval),
			Count:    max(0, s.LimitCount),
			Seconds:  max(0, s.LimitSeconds),
		}
		if (rule.Interval > 0 && rule.Count > 0) || rule.Seconds > 0 {
			rules[s.ID] = rule
		}
	}
	return rules
}

func newSiteHostRateLimiter(rules map[int64]siteHostRateRule, saved map[int64][]int64, now int64) *siteHostRateLimiter {
	// times 内部统一使用 Unix 纳秒，避免按秒截断导致最小间隔被低估；兼容旧 KV
	// 中按秒保存的时间戳（< 1e12 视为秒并换算）。
	const secToNano = int64(time.Second)
	if now > 0 && now < 1e12 {
		now *= secToNano
	}
	l := &siteHostRateLimiter{rules: rules, times: map[int64][]int64{}}
	for id, arr := range saved {
		kept := make([]int64, 0, len(arr))
		for _, ts := range arr {
			if ts > 0 && ts < 1e12 {
				ts *= secToNano
			}
			if ts > 0 && now-ts < int64(86400*time.Second) {
				kept = append(kept, ts)
			}
		}
		if len(kept) > 0 {
			l.times[id] = kept
		}
	}
	return l
}
func (l *siteHostRateLimiter) setSaveFn(fn func(context.Context, map[int64][]int64)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.saveFn = fn
	l.mu.Unlock()
}
func (l *siteHostRateLimiter) snapshot() map[int64][]int64 {
	out := map[int64][]int64{}
	if l == nil {
		return out
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, v := range l.times {
		out[k] = append([]int64(nil), v...)
	}
	return out
}
func (l *siteHostRateLimiter) save(ctx context.Context) {
	if l == nil {
		return
	}
	l.mu.Lock()
	fn := l.saveFn
	snap := map[int64][]int64{}
	for k, v := range l.times {
		snap[k] = append([]int64(nil), v...)
	}
	l.mu.Unlock()
	if fn != nil {
		fn(ctx, snap)
	}
}

// wait 在真正向宿主站点发起请求前等待窗口/最小间隔并记录本次请求；ctx 取消返回错误。
func (l *siteHostRateLimiter) wait(ctx context.Context, siteID int64, nowFn func() time.Time) error {
	if l == nil || siteID <= 0 {
		return nil
	}
	l.mu.Lock()
	rule, ok := l.rules[siteID]
	if !ok || (rule.Interval <= 0 || rule.Count <= 0) && rule.Seconds <= 0 {
		l.mu.Unlock()
		return nil
	}
	if nowFn == nil {
		nowFn = time.Now
		if l.nowFn != nil {
			nowFn = l.nowFn
		}
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			l.mu.Unlock()
			return ctx.Err()
		}
		now := nowFn()
		nowNs := now.UnixNano()
		arr := l.times[siteID]
		// 最小间隔必须在裁剪窗口前基于最后一条记录计算：当窗口小于最小间隔时，
		// 最后一条记录可能已滑出窗口，但仍需约束下一次请求。
		var wait time.Duration
		if rule.Seconds > 0 && len(arr) > 0 {
			if next := time.Unix(0, arr[len(arr)-1]).Add(time.Duration(rule.Seconds) * time.Second); next.After(now) {
				wait = next.Sub(now)
			}
		}
		kept := arr
		if rule.Interval > 0 && rule.Count > 0 {
			cutoff := nowNs - int64(rule.Interval)*int64(time.Second)
			trimmed := make([]int64, 0, len(arr))
			for _, ts := range arr {
				if ts > cutoff {
					trimmed = append(trimmed, ts)
				}
			}
			kept = trimmed
			// 窗口内无记录时仍保留最新一条用于最小间隔约束。
			if len(kept) == 0 && len(arr) > 0 && rule.Seconds > 0 {
				kept = arr[len(arr)-1:]
			}
		} else if rule.Seconds > 0 {
			// 仅配置最小间隔时无需保留历史窗口，只记录本次请求即可，避免数组无限增长。
			kept = nil
		}
		if rule.Interval > 0 && rule.Count > 0 && len(kept) >= rule.Count {
			oldest := kept[len(kept)-rule.Count]
			next := time.Unix(0, oldest).Add(time.Duration(rule.Interval) * time.Second)
			if next.After(now) && next.Sub(now) > wait {
				wait = next.Sub(now)
			}
		}
		if wait <= 0 {
			l.times[siteID] = append(append([]int64(nil), kept...), nowNs)
			l.mu.Unlock()
			l.save(ctx)
			return nil
		}
		l.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		}
		l.mu.Lock()
		// 重新循环，按最新时间窗口判断
	}
}

func normalizeSiteDomain(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	return strings.Trim(s, ".")
}

// urlHostMatchesDomain 判断 URL 的主机是否为指定站点域名或其子域。
// 仅用于决定是否可以附带站点 Cookie；解析失败、相对 URL 或空域名均拒绝，
// 避免 IYUU 返回的跨域镜像/CDN 链接获得宿主站点凭据。
func urlHostMatchesDomain(rawURL, domain string) bool {
	host := normalizeSiteDomain(rawURL)
	allowed := normalizeSiteDomain(domain)
	if host == "" || allowed == "" || strings.Contains(host, "/") {
		return false
	}
	return host == allowed || strings.HasSuffix(host, "."+allowed)
}

// matchHostSite 按域名把 IYUU 站点匹配到宿主站点：
// 优先精确匹配或“宿主域名是 IYUU 域名子域”（host 以 "."+hd 结尾），取最长匹配；
// 两者都没有时才回退到“IYUU 域名是宿主域名子域”，避免把父域误配到更具体的子域站点。
func matchHostSite(domain string, sites []pluginsdk.SiteSummary) *hostSiteInfo {
	host := normalizeSiteDomain(domain)
	if host == "" {
		return nil
	}
	var fallback *hostSiteInfo
	fallbackLen := -1
	var best *hostSiteInfo
	bestLen := -1
	for _, s := range sites {
		if !s.Enabled {
			continue
		}
		hd := normalizeSiteDomain(s.Domain)
		if hd == "" {
			continue
		}
		info := &hostSiteInfo{
			ID: s.ID, Name: s.Name, Domain: s.Domain, Schema: s.Schema,
			APIURLHost: s.APIURLHost, RSS: s.RSS, SupportsAPI: s.SupportsAPI,
			HasCookie: s.HasCookie, HasAPIKey: s.HasAPIKey,
		}
		switch {
		case host == hd || strings.HasSuffix(host, "."+hd):
			if len(hd) > bestLen {
				bestLen = len(hd)
				best = info
			}
		case strings.HasSuffix(hd, "."+host):
			if len(hd) > fallbackLen {
				fallbackLen = len(hd)
				fallback = info
			}
		}
	}
	if best != nil {
		return best
	}
	return fallback
}

// specialSiteKind 返回站点需要的专用下载链接处理类型（与 V3 __get_download_url 分支一致）。
func specialSiteKind(site iyuuSite) string {
	dom := strings.ToLower(site.BaseURL + " " + site.Site)
	switch {
	case strings.Contains(dom, "m-team."):
		return "mteam"
	case strings.Contains(dom, "monikadesign."):
		return "monika"
	case strings.Contains(dom, "greatposterwall."):
		return "gpw"
	}
	if siteScrapesDetailPage(site) {
		return "detail"
	}
	return ""
}

// buildSpecialDownloadURL 处理 V3 __get_download_url 中的特殊站点分支：
// M-Team（宿主 API Key 代发或站点 apikey）、Monika（RSS key 拼接）、GPW（详情页取链接）、
// 以及需要抓取详情页的特殊站点（hdchina/hdsky/hdcity/totheglory 或模板含 hash=/authkey=）。
func (p *Plugin) buildSpecialDownloadURL(ctx context.Context, cli *http.Client, host *pluginsdk.HostClient, hs *hostSiteInfo, site iyuuSite, tid, cookie, kind string) (string, error) {
	base := siteBaseURL(site)
	switch kind {
	case "mteam":
		return p.mteamDownloadURL(ctx, cli, host, hs, site, base, tid)
	case "monika":
		return monikaDownloadURL(site, base, tid)
	case "gpw":
		return p.gpwDownloadURL(ctx, cli, host, hs, base, tid, cookie)
	case "detail":
		if base == "" {
			return "", fmt.Errorf("站点未配置地址，无法抓取详情页")
		}
		return p.scrapeDetailDownloadURL(ctx, cli, host, hs, base, tid, cookie)
	}
	return "", nil
}

func siteBaseURL(site iyuuSite) string {
	base := strings.TrimRight(strings.TrimSpace(site.BaseURL), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(site.Site), "/")
	}
	if base == "" {
		return ""
	}
	scheme := "https"
	if h, ok := site.parseHTTPS(); ok && !h {
		scheme = "http"
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = scheme + "://" + base
	}
	return base
}

func parseMTeamToken(body string) (string, error) {
	var v struct {
		Data string `json:"data"`
		Msg  string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return "", fmt.Errorf("M-Team API 响应解析失败: %w", err)
	}
	if strings.TrimSpace(v.Data) == "" {
		if m := strings.TrimSpace(v.Msg); m != "" {
			return "", fmt.Errorf("M-Team API 未返回下载链接: %s", truncateForLog(m, 80))
		}
		return "", fmt.Errorf("M-Team API 未返回下载链接")
	}
	return v.Data, nil
}

func (p *Plugin) mteamDownloadURL(ctx context.Context, cli *http.Client, host *pluginsdk.HostClient, hs *hostSiteInfo, site iyuuSite, base, tid string) (string, error) {
	var hostErr error
	// 优先复用宿主站点的 API Key：由宿主代发请求并注入 x-api-key，凭据不离开宿主。
	// 当宿主已宣告 site.fetch.api.v1 且明确告知该站点 Schema 不支持 API 通道时跳过无意义的宿主调用。
	hostAPISupported := !p.hostFeature(pluginsdk.HostFeatureSiteFetchAPI) || hs == nil || hs.SupportsAPI
	if host != nil && hs != nil && hs.HasAPIKey && hostAPISupported {
		if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
			hostErr = fmt.Errorf("等待宿主站点流控失败: %w", werr)
		} else {
			fetchCtx, fetchCancel := hostCallDeadline(ctx, 45*time.Second)
			res, err := host.SiteFetch(fetchCtx, pluginsdk.SiteFetchRequest{
				SiteID:         hs.ID,
				Method:         http.MethodPost,
				Target:         pluginsdk.SiteFetchTargetAPI,
				URL:            "/api/torrent/genDlToken?id=" + url.QueryEscape(tid),
				Headers:        map[string]string{"Accept": "application/json, text/plain, */*"},
				TimeoutSeconds: 30,
			})
			fetchCancel()
			switch {
			case err != nil:
				if pluginsdk.IsRateLimited(err) {
					p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
					hostErr = fmt.Errorf("宿主代发 M-Team API 被站点限流: %w", err)
				} else {
					hostErr = fmt.Errorf("宿主代发 M-Team API 失败: %w", err)
				}
			case res == nil:
				hostErr = errors.New("宿主未返回 M-Team API 响应")
			case res.StatusCode < 200 || res.StatusCode >= 300:
				if res.StatusCode == http.StatusTooManyRequests {
					p.noteHostRateLimited(hs.ID, 0)
					hostErr = errors.New("M-Team API 返回 HTTP 429（站点限流）")
				} else {
					hostErr = fmt.Errorf("M-Team API 返回 HTTP %d", res.StatusCode)
				}
			default:
				body, rerr := res.RawBody()
				if rerr != nil {
					hostErr = fmt.Errorf("解析宿主代发 M-Team API 响应失败: %w", rerr)
					break
				}
				if dl, perr := parseMTeamToken(string(body)); perr == nil {
					return dl, nil
				} else {
					hostErr = perr
				}
			}
		}
	}
	// 宿主代发失败（如 Schema 不在宿主 API 鉴权白名单、APIURL 非 HTTPS、APIURL 与路径前缀冲突）或宿主未配 Key 时，
	// 若本地配置（site.APIKey）提供了 API Key，回退为插件直连 API 获取下载令牌。
	if strings.TrimSpace(site.APIKey) != "" {
		if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
			if hostErr != nil {
				return "", fmt.Errorf("%w；等待宿主站点流控失败: %v", hostErr, werr)
			}
			return "", werr
		}
		dl, derr := mteamDirectURL(ctx, cli, site, base, tid)
		if derr == nil {
			return dl, nil
		}
		if hostErr != nil {
			return "", fmt.Errorf("%w；直连回退也失败: %v", hostErr, derr)
		}
		return "", derr
	}
	if hostErr != nil {
		return "", hostErr
	}
	return "", errors.New("M-Team 未配置 apikey（宿主站点也未配置 API Key）")
}

func mteamDirectURL(ctx context.Context, cli *http.Client, site iyuuSite, base, tid string) (string, error) {
	if cli == nil {
		return "", errors.New("HTTP 客户端不可用")
	}
	if strings.TrimSpace(site.APIKey) == "" {
		return "", errors.New("M-Team 未配置 apikey")
	}
	// 与 V3 一致：把站点域名的子域替换为 api.m-team（例如 m-team.cc → api.m-team.cc）。
	apiURL := "https://api.m-team.cc/"
	if base != "" {
		if u, err := url.Parse(base); err == nil {
			hostName := u.Hostname()
			if i := strings.Index(hostName, ".m-team."); i >= 0 {
				apiURL = "https://api.m-team." + hostName[i+len(".m-team."):] + "/"
			}
		}
	}
	// 与 V3 requests.post(api_url + "api/torrent/genDlToken", params={"id": tid}) 一致，id 通过 query 传递。
	endpoint := apiURL + "api/torrent/genDlToken?id=" + url.QueryEscape(tid)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("x-api-key", strings.TrimSpace(site.APIKey))
	apiCli := *cli
	apiCli.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := apiCli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if rerr != nil {
		return "", rerr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("M-Team API 返回 HTTP %d", resp.StatusCode)
	}
	return parseMTeamToken(string(raw))
}

func monikaDownloadURL(site iyuuSite, base, tid string) (string, error) {
	rss := strings.TrimSpace(site.RSS)
	if rss == "" {
		return "", fmt.Errorf("Monika 未配置 rss 链接")
	}
	m := reMonikaRSS.FindStringSubmatch(rss)
	if len(m) < 2 || m[1] == "" {
		return "", fmt.Errorf("Monika rss 链接中未解析到 rsskey")
	}
	if base == "" {
		return "", fmt.Errorf("Monika 未配置站点地址")
	}
	return base + "/torrents/download/" + url.PathEscape(tid) + "." + m[1], nil
}

func (p *Plugin) gpwDownloadURL(ctx context.Context, cli *http.Client, host *pluginsdk.HostClient, hs *hostSiteInfo, base, tid, cookie string) (string, error) {
	if base == "" {
		return "", fmt.Errorf("GPW 未配置站点地址")
	}
	page := base + "/torrents.php?torrentid=" + url.QueryEscape(tid) + "&hit=1"
	html, err := p.fetchPageHTML(ctx, cli, host, hs, page, cookie)
	if err != nil {
		return "", fmt.Errorf("GPW 页面请求失败: %w", err)
	}
	// 与 V3 一致：仅接受 id={torrent_id} 严格匹配的下载链接，不回退到无关 torrent 的链接。
	idRe := regexp.MustCompile(`(?:^|[?&])id=` + regexp.QuoteMeta(tid) + `(?:&|$)`)
	for _, l := range extractAnchorLinks(html) {
		if !strings.Contains(l, "torrents.php?action=download") && !strings.Contains(l, "download.php") && !strings.Contains(l, "/dl/") {
			continue
		}
		if idRe.MatchString(l) {
			return resolveAgainst(page, l), nil
		}
	}
	return "", fmt.Errorf("GPW 页面未找到与 torrent_id=%s 匹配的下载链接", tid)
}

// siteScrapesDetailPage 对应 V3 __get_download_url 内的 __is_special_site：
// 站点域名命中固定名单，或下载页模板本身带 hash=/authkey= 参数时需要抓取详情页取种。
func siteScrapesDetailPage(site iyuuSite) bool {
	base := strings.ToLower(site.BaseURL + " " + site.Site)
	for _, kw := range []string{"hdchina.org", "hdsky.me", "hdcity.in", "totheglory.im"} {
		if strings.Contains(base, kw) {
			return true
		}
	}
	dp := strings.ToLower(site.DownloadPage)
	return strings.Contains(dp, "hash=") || strings.Contains(dp, "authkey=")
}

// scrapeDetailDownloadURL 对齐 V3 __get_torrent_url_from_page 的 xpath 选择顺序：
// form[action 含 download.php?id=] → a[href 含 download.php?hash=] →
// a[href 含 download.php?id=] → a[@class='index'][href 含 /dl/]。
func (p *Plugin) scrapeDetailDownloadURL(ctx context.Context, cli *http.Client, host *pluginsdk.HostClient, hs *hostSiteInfo, base, tid, cookie string) (string, error) {
	page := base + "/details.php?id=" + url.QueryEscape(tid) + "&hit=1"
	html, err := p.fetchPageHTML(ctx, cli, host, hs, page, cookie)
	if err != nil {
		return "", fmt.Errorf("详情页请求失败: %w", err)
	}
	for _, l := range extractFormActions(html) {
		if strings.Contains(l, "download.php?id=") {
			return resolveAgainst(page, l), nil
		}
	}
	anchors := extractAnchorLinks(html)
	for _, l := range anchors {
		if strings.Contains(l, "download.php?hash=") {
			return resolveAgainst(page, l), nil
		}
	}
	for _, l := range anchors {
		if strings.Contains(l, "download.php?id=") {
			return resolveAgainst(page, l), nil
		}
	}
	for _, l := range extractIndexDLLinks(html) {
		return resolveAgainst(page, l), nil
	}
	return "", fmt.Errorf("详情页未找到下载链接")
}

var (
	reAnchorTag   = regexp.MustCompile(`(?is)<a\b[^>]*>`)
	reTagHrefAttr = regexp.MustCompile(`(?is)\shref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	reTagClsAttr  = regexp.MustCompile(`(?is)\sclass\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
)

// extractIndexDLLinks 对齐 V3 xpath a[@class='index'][href*='/dl/']：限定 class 属性精确为 index，
// 并忽略 data-href / data-class 等非真实属性。
func extractIndexDLLinks(html []byte) []string {
	tags := reAnchorTag.FindAll(html, -1)
	var out []string
	for _, tag := range tags {
		hm := reTagHrefAttr.FindSubmatch(tag)
		if len(hm) < 4 {
			continue
		}
		cm := reTagClsAttr.FindSubmatch(tag)
		if len(cm) < 4 {
			continue
		}
		classVal := hmGroup(cm)
		hrefVal := hmGroup(hm)
		if strings.TrimSpace(htmlpkg.UnescapeString(classVal)) != "index" {
			continue
		}
		href := strings.TrimSpace(htmlpkg.UnescapeString(hrefVal))
		if href != "" && strings.Contains(href, "/dl/") {
			out = append(out, href)
		}
	}
	return out
}

func hmGroup(m [][]byte) string {
	for i := 1; i < len(m); i++ {
		if len(m[i]) > 0 {
			return string(m[i])
		}
	}
	return ""
}

// siteFetchRelativeURL 将页面 URL 转为站内相对请求路径（含查询串），由宿主按其站点主地址（profile.URL）
// 解析到与站点 Cookie 所属域名一致的主机名，避免 IYUU 返回的子域/镜像域名与宿主站点配置域名不同而触发同域校验 403。
func siteFetchRelativeURL(pageURL string) string {
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || u == nil {
		return pageURL
	}
	uri := u.RequestURI()
	if uri == "" {
		return "/"
	}
	return uri
}

// pageStatusOK 对齐 V3 详情页/GPW 抓取允许的状态码 (200, 500)（站点反爬页偶尔以 500 返回带种链接的 HTML）。
func pageStatusOK(code int) bool {
	return (code >= 200 && code < 300) || code == 500
}

// fetchPageHTML 抓取详情页 HTML：优先由宿主站点代发 GET（自动注入宿主 Cookie，凭据不离开宿主），
// 宿主未配置 Cookie、代发报错或返回非允许状态码时回退为插件直连（可带 CookieCloud cookie）。
func (p *Plugin) fetchPageHTML(ctx context.Context, cli *http.Client, host *pluginsdk.HostClient, hs *hostSiteInfo, pageURL, cookie string) ([]byte, error) {
	var hostErr error
	if host != nil && hs != nil && hs.HasCookie {
		if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
			return nil, werr
		}
		fetchCtx, fetchCancel := hostCallDeadline(ctx, 45*time.Second)
		res, err := host.SiteFetch(fetchCtx, pluginsdk.SiteFetchRequest{
			SiteID:         hs.ID,
			Method:         http.MethodGet,
			Target:         pluginsdk.SiteFetchTargetWeb,
			URL:            siteFetchRelativeURL(pageURL),
			TimeoutSeconds: 30,
		})
		fetchCancel()
		switch {
		case err != nil:
			if pluginsdk.IsRateLimited(err) {
				p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
				return nil, fmt.Errorf("宿主站点限流: %w", err)
			}
			hostErr = err
		case res == nil:
			hostErr = errors.New("宿主未返回页面响应")
		case !pageStatusOK(res.StatusCode):
			hostErr = fmt.Errorf("宿主代发页面返回 HTTP %d", res.StatusCode)
			if res.StatusCode == http.StatusTooManyRequests {
				p.noteHostRateLimited(hs.ID, 0)
				return nil, hostErr
			}
		default:
			body, rerr := res.RawBody()
			if rerr != nil {
				hostErr = fmt.Errorf("解码宿主代发页面响应失败: %w", rerr)
			} else if len(bytes.TrimSpace(body)) == 0 {
				hostErr = fmt.Errorf("宿主代发页面返回 HTTP %d 或空内容", res.StatusCode)
			} else {
				return body, nil
			}
		}
	}
	if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
		if hostErr != nil {
			return nil, fmt.Errorf("%v；等待宿主站点流控失败: %w", hostErr, werr)
		}
		return nil, werr
	}
	b, derr := fetchPageBytes(ctx, cli, pageURL, cookie)
	if derr != nil && hostErr != nil {
		return nil, fmt.Errorf("%v；宿主代发也失败: %v", derr, hostErr)
	}
	return b, derr
}

func fetchPageBytes(ctx context.Context, cli *http.Client, pageURL, cookie string) ([]byte, error) {
	if cli == nil {
		return nil, errors.New("HTTP 客户端不可用")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	pageCli := *cli
	pageCli.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := pageCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rerr != nil {
		return nil, rerr
	}
	if !pageStatusOK(resp.StatusCode) {
		return nil, fmt.Errorf("页面返回 HTTP %d", resp.StatusCode)
	}
	if len(b) == 0 {
		return nil, errors.New("页面返回空内容")
	}
	return b, nil
}

// statusTorrentTooLarge 内部哨兵状态码：种子体积超过宿主添加接口上限（10 MiB），不可重试。
const statusTorrentTooLarge = -1001

// hostTorrentFetchCapable 判断宿主是否同时具备站点匹配与 v1.0.15 FetchSiteTorrent 能力。

// initHostSiteRateLimiter 在每轮辅种开始时读取宿主站点访问频率流控配置并初始化前置限流器，
// 从 KV 恢复上一轮的窗口记录。宿主 v1.0.16+ 通过 SiteSummary 暴露 limit_interval/count/seconds；
// 旧宿主或未配置限流时返回 nil（waitHostSiteRate 直接放行）。
func (p *Plugin) initHostSiteRateLimiter(ctx context.Context, host *pluginsdk.HostClient, sites []pluginsdk.SiteSummary) *siteHostRateLimiter {
	p.mu.Lock()
	p.hostRate = nil
	p.mu.Unlock()
	if host == nil {
		return nil
	}
	rules := buildHostSiteRateRules(sites)
	if len(rules) == 0 {
		return nil
	}
	saved := map[int64][]int64{}
	kvCtx, kvCancel := hostCallDeadline(ctx, 15*time.Second)
	found, kerr := host.KVGet(kvCtx, kvHostRateKey, &saved)
	kvCancel()
	if kerr != nil || !found {
		saved = nil
	}
	l := newSiteHostRateLimiter(rules, saved, time.Now().Unix())
	l.setSaveFn(func(saveCtx context.Context, snap map[int64][]int64) {
		if saveCtx == nil {
			saveCtx = context.Background()
		}
		writeCtx, writeCancel := hostCallDeadline(context.WithoutCancel(saveCtx), 15*time.Second)
		defer writeCancel()
		_ = host.KVSet(writeCtx, kvHostRateKey, snap)
	})
	p.mu.Lock()
	p.hostRate = l
	p.mu.Unlock()
	return l
}

// waitHostSiteRate 在向宿主站点发出受控请求前应用宿主站点访问频率流控（limit_interval/count/seconds）。
// 宿主 v1.0.16+ 的 SiteSummary 提供这些字段；旧宿主或未配置限流时规则为空，直接放行。
// 宿主 SiteFetch/FetchSiteTorrent 自身也会执行共享限流，这里的前置等待同时覆盖插件直连回退路径。
func (p *Plugin) waitHostSiteRate(ctx context.Context, hs *hostSiteInfo) error {
	if p == nil || hs == nil || hs.ID <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// 宿主已明确限流时先等到冷却结束；插件直连回退也必须遵守同一冷却，
	// 否则会绕过宿主共享限流继续打站点。
	p.mu.Lock()
	until := p.hostRateBlocked[hs.ID]
	if !until.IsZero() && !time.Now().Before(until) {
		delete(p.hostRateBlocked, hs.ID)
		until = time.Time{}
	}
	p.mu.Unlock()
	if !until.IsZero() {
		wait := time.Until(until)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return ctx.Err()
			}
		}
		p.mu.Lock()
		if cur := p.hostRateBlocked[hs.ID]; !cur.After(time.Now()) {
			delete(p.hostRateBlocked, hs.ID)
		}
		p.mu.Unlock()
	}
	p.mu.RLock()
	l := p.hostRate
	p.mu.RUnlock()
	if l == nil {
		return nil
	}
	return l.wait(ctx, hs.ID, nil)
}

// noteHostRateLimited 记录宿主站点限流后的冷却窗口；wait=0 时使用保守默认值。
func (p *Plugin) noteHostRateLimited(siteID int64, wait time.Duration) {
	if p == nil || siteID <= 0 {
		return
	}
	if wait <= 0 {
		wait = 10 * time.Second
	}
	if wait > 10*time.Minute {
		wait = 10 * time.Minute
	}
	p.mu.Lock()
	if p.hostRateBlocked == nil {
		p.hostRateBlocked = map[int64]time.Time{}
	}
	until := time.Now().Add(wait)
	if until.After(p.hostRateBlocked[siteID]) {
		p.hostRateBlocked[siteID] = until
	}
	p.mu.Unlock()
}

func (p *Plugin) hostTorrentFetchCapable(host *pluginsdk.HostClient, hs *hostSiteInfo) bool {
	return host != nil && hs != nil && hs.ID > 0 && p.hostFeature(pluginsdk.HostFeatureSiteFetchTorrent)
}

func validSiteTorrentID(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// downloadTorrentForCandidate 下载候选种子的 .torrent 字节并严格校验 info_hash 与候选一致。
// 尝试顺序（对齐 Neo v1.0.15 宿主能力）：
//  1. 宿主具备 site.fetch_torrent.v1 且匹配到站点时，优先调用 FetchSiteTorrent（宿主统一处理
//     Schema/API 换票/RSS rsskey/Passkey/Cookie/代理，并以 base64 无损返回原始字节）；
//  2. URL 自带 passkey/token/Monika rsskey 或已有 CookieCloud Cookie 时直连（二进制无损）；
//  3. 宿主站点配置了 Cookie 时通过 SiteFetch TargetWeb（v1.0.15 起二进制响应走 body_base64，RawBody 无损解码）；
//  4. 尚未直连且 dlURL 非空时最后直连一次。
func (p *Plugin) downloadTorrentForCandidate(ctx context.Context, cli *http.Client, host *pluginsdk.HostClient, hs *hostSiteInfo, dlURL, tid string, specialBuilt bool, ck, pk, wantHash, specialKind string) ([]byte, int, error) {
	if strings.TrimSpace(wantHash) == "" {
		return nil, 0, errors.New("缺少候选 info_hash")
	}
	wantHash = strings.ToLower(strings.TrimSpace(wantHash))
	lowURL := strings.ToLower(dlURL)
	hasInlineAuth := pk != "" || ck != "" || specialKind == "monika" || specialKind == "mteam" ||
		strings.Contains(lowURL, "passkey=") || strings.Contains(lowURL, "token=")
	canHostTorrent := p.hostTorrentFetchCapable(host, hs)
	canSiteFetch := host != nil && hs != nil && hs.HasCookie

	var lastErr error
	lastStatus := 0
	hostRateLimited := false
	var okBytes []byte
	acceptBytes := func(b []byte, status int) bool {
		if len(b) == 0 {
			lastErr = errors.New("下载内容为空")
			return false
		}
		if len(b) > maxTorrentBytes {
			lastStatus = statusTorrentTooLarge
			lastErr = errors.New("种子文件超过宿主 10MB 上限")
			return false
		}
		v1, v2, ok := torrentInfoHashes(b)
		if !ok {
			lastErr = errors.New("下载内容不是合法 bencode 种子（可能为登录页或响应损坏）")
			return false
		}
		got := v1
		if len(wantHash) == 64 && v2 != "" {
			got = v2
		}
		if !strings.EqualFold(got, wantHash) {
			lastErr = fmt.Errorf("种子 info_hash 不匹配（期望 %s，实际 %s）", truncateForLog(wantHash, 16), truncateForLog(got, 16))
			return false
		}
		lastStatus = status
		okBytes = b
		return true
	}
	tryDirect := func(cookie string) bool {
		if strings.TrimSpace(dlURL) == "" {
			return false
		}
		if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
			lastErr = werr
			return false
		}
		b, code, err := fetchTorrentDirect(ctx, cli, dlURL, cookie)
		if code != 0 {
			lastStatus = code
		}
		if err != nil {
			lastErr = err
			return false
		}
		return acceptBytes(b, code)
	}
	// tryHostTorrent 调用 v1.0.15 FetchSiteTorrent（base64 无损传输，宿主侧完成换票/rsskey/passkey/Cookie 注入）。
	tryHostTorrent := func() bool {
		if !canHostTorrent {
			return false
		}
		// M-Team(MTorrent) 宿主通道必须依赖宿主站点的 API 换票；宿主站点无 API Key 时直接跳过，
		// 避免无意义的失败请求并保留错误信息给其它兜底路径。
		if specialKind == "mteam" && hs != nil && !hs.HasAPIKey {
			lastErr = errors.New("宿主站点未配置 M-Team API Key，无法通过宿主 FetchSiteTorrent 换票取种")
			return false
		}
		req := pluginsdk.SiteFetchTorrentRequest{SiteID: hs.ID, TimeoutSeconds: 60}
		if validSiteTorrentID(tid) {
			req.TorrentID = strings.TrimSpace(tid)
		}
		// M-Team 仅传 torrent_id 交给宿主执行 API 换票；其它站点在拥有下载链接时传入站内相对路径，
		// 由宿主按自身站点主地址解析（避免 IYUU 返回的子域/镜像域或 http(s) 差异触发严格同站校验 403）。
		if specialKind != "mteam" && strings.TrimSpace(dlURL) != "" && (specialBuilt || specialKind == "" || specialKind == "detail" || specialKind == "gpw" || specialKind == "monika") {
			req.DownloadURL = siteFetchRelativeURL(dlURL)
		}
		if req.TorrentID == "" && req.DownloadURL == "" {
			lastErr = errors.New("宿主代发取种缺少 torrent_id 与 download_url")
			return false
		}
		if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
			lastErr = werr
			return false
		}
		fetchCtx, fetchCancel := hostCallDeadline(ctx, 75*time.Second)
		res, err := host.FetchSiteTorrent(fetchCtx, req)
		fetchCancel()
		if err != nil {
			if pluginsdk.IsRateLimited(err) {
				p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
				lastErr = fmt.Errorf("宿主代发取种被站点限流: %w", err)
				hostRateLimited = true
				return false
			}
			lastErr = fmt.Errorf("宿主代发取种失败: %v", err)
			return false
		}
		if res == nil {
			lastErr = errors.New("宿主未返回种子取种响应")
			return false
		}
		if res.StatusCode == http.StatusTooManyRequests {
			p.noteHostRateLimited(hs.ID, 0)
			lastErr = errors.New("宿主代发取种返回 HTTP 429（站点限流）")
			hostRateLimited = true
			return false
		}
		b := res.Data
		if len(b) == 0 {
			lastErr = errors.New("宿主代发取种返回空内容")
			return false
		}
		if !acceptBytes(b, res.StatusCode) {
			return false
		}
		if lastStatus == 0 {
			lastStatus = res.StatusCode
		}
		return true
	}
	// tryHost 调用 v1.0.15 SiteFetch TargetWeb（二进制响应 base64 编码，RawBody 无损解码）。
	tryHost := func() bool {
		if !canSiteFetch || strings.TrimSpace(dlURL) == "" {
			return false
		}
		if werr := p.waitHostSiteRate(ctx, hs); werr != nil {
			lastErr = werr
			return false
		}
		fetchCtx, fetchCancel := hostCallDeadline(ctx, 45*time.Second)
		res, err := host.SiteFetch(fetchCtx, pluginsdk.SiteFetchRequest{
			SiteID:         hs.ID,
			Method:         http.MethodGet,
			Target:         pluginsdk.SiteFetchTargetWeb,
			URL:            siteFetchRelativeURL(dlURL),
			TimeoutSeconds: 30,
		})
		fetchCancel()
		if err != nil {
			if pluginsdk.IsRateLimited(err) {
				p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
				lastErr = fmt.Errorf("宿主代发种子下载被站点限流: %w", err)
				hostRateLimited = true
				return false
			}
			lastErr = fmt.Errorf("宿主代发种子下载失败: %v", err)
			return false
		}
		if res == nil {
			lastErr = errors.New("宿主未返回种子下载响应")
			return false
		}
		lastStatus = res.StatusCode
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			if res.StatusCode == http.StatusTooManyRequests {
				p.noteHostRateLimited(hs.ID, 0)
				hostRateLimited = true
				lastErr = errors.New("宿主代发种子下载返回 HTTP 429（站点限流）")
				return false
			}
			lastErr = fmt.Errorf("宿主代发种子下载返回 HTTP %d", res.StatusCode)
			return false
		}
		b, rerr := res.RawBody()
		if rerr != nil {
			lastErr = fmt.Errorf("解码宿主代发种子响应失败: %v", rerr)
			return false
		}
		return acceptBytes(b, res.StatusCode)
	}

	directDone := false
	if hasInlineAuth {
		directDone = true
		if tryDirect(ck) {
			return okBytes, lastStatus, nil
		}
		if tryHostTorrent() {
			return okBytes, lastStatus, nil
		}
		if hostRateLimited {
			// 宿主已明确限流：不得再走直连回退绕过共享限流/冷却。
			return nil, lastStatus, lastErr
		}
		if tryHost() {
			return okBytes, lastStatus, nil
		}
		if hostRateLimited {
			return nil, lastStatus, lastErr
		}
	} else {
		// 无内联凭据时优先走宿主统一取种能力（FetchSiteTorrent / SiteFetch），再回退无 Cookie 直连。
		if tryHostTorrent() {
			return okBytes, lastStatus, nil
		}
		if hostRateLimited {
			return nil, lastStatus, lastErr
		}
		if tryHost() {
			return okBytes, lastStatus, nil
		}
		if hostRateLimited {
			return nil, lastStatus, lastErr
		}
		if strings.TrimSpace(dlURL) != "" {
			directDone = true
			if tryDirect("") {
				return okBytes, lastStatus, nil
			}
		}
	}
	if !directDone && strings.TrimSpace(dlURL) != "" {
		if tryDirect(ck) {
			return okBytes, lastStatus, nil
		}
	}
	if lastErr == nil {
		lastErr = errors.New("下载种子失败")
	}
	if !hasInlineAuth {
		return nil, lastStatus, fmt.Errorf("%w（未配置 passkey/CookieCloud Cookie，且宿主站点未成功代取种子；请确认宿主站点已配置 Cookie/RSS/Passkey/API Key 或配置 CookieCloud）", lastErr)
	}
	return nil, lastStatus, lastErr
}

func fetchTorrentDirect(ctx context.Context, cli *http.Client, dlURL, cookie string) ([]byte, int, error) {
	if cli == nil {
		return nil, 0, errors.New("HTTP 客户端不可用")
	}
	tReq, nerr := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if nerr != nil {
		return nil, 0, fmt.Errorf("下载链接无效: %w", nerr)
	}
	if cookie != "" {
		tReq.Header.Set("Cookie", cookie)
	}
	tReq.Header.Set("User-Agent", "Mozilla/5.0")
	dlCli := *cli
	dlCli.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	tResp, terr := dlCli.Do(tReq)
	if terr != nil {
		return nil, 0, terr
	}
	defer tResp.Body.Close()
	// 多读 1 字节用于检测超限，避免大种子被静默截断后误判为“非 bencode”。
	b, rerr := io.ReadAll(io.LimitReader(tResp.Body, maxTorrentBytes+1))
	if rerr != nil {
		return nil, tResp.StatusCode, fmt.Errorf("读取种子内容失败: %v", rerr)
	}
	if len(b) > maxTorrentBytes {
		return nil, statusTorrentTooLarge, errors.New("种子文件超过宿主 10MB 上限")
	}
	if tResp.StatusCode < 200 || tResp.StatusCode >= 300 {
		return nil, tResp.StatusCode, fmt.Errorf("种子下载失败 (HTTP %d)", tResp.StatusCode)
	}
	return b, tResp.StatusCode, nil
}

func describeTorrentDownloadFailure(err error, status int) string {
	if status == statusTorrentTooLarge {
		return "种子文件超过宿主 10MB 上限"
	}
	if err == nil {
		return "下载种子失败"
	}
	return "下载种子失败: " + truncateForLog(err.Error(), 140)
}

func extractAnchorLinks(html []byte) []string {
	return extractAttrValues(reAnchorHref, html)
}

func extractFormActions(html []byte) []string {
	return extractAttrValues(reFormAction, html)
}

func extractAttrValues(re *regexp.Regexp, html []byte) []string {
	ms := re.FindAllSubmatch(html, -1)
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		v := m[1]
		if len(v) == 0 {
			v = m[2]
		}
		s := strings.TrimSpace(htmlpkg.UnescapeString(string(v)))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// resolveAgainst 将相对链接按页面地址解析为绝对 URL。
func resolveAgainst(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return ref
	}
	bu, err := url.Parse(base)
	if err != nil {
		if strings.HasPrefix(ref, "/") {
			return strings.TrimRight(base, "/") + ref
		}
		return strings.TrimRight(base, "/") + "/" + ref
	}
	ru, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return bu.ResolveReference(ru).String()
}

func matchPasskey(domain string, passkeys map[string]string) string {
	host := normalizeSiteDomain(domain)
	if host == "" {
		return ""
	}
	// 命中多个条目（如 example.com 与 a.example.com）时取最长（最具体）域名，保证结果确定。
	bestKey := ""
	bestVal := ""
	for k, v := range passkeys {
		kh := normalizeSiteDomain(k)
		if kh == "" {
			continue
		}
		// 只允许精确匹配或子域后缀匹配：hhanclub.net 匹配 a.hhanclub.net，不反向匹配
		if host == kh || strings.HasSuffix(host, "."+kh) {
			if len(kh) > len(bestKey) {
				bestKey = kh
				bestVal = v
			}
		}
	}
	return bestVal
}

// pathWithin 对齐 V3 的 os.path.normpath(save_path).startswith(os.path.normpath(nopath))，
// 并补充目录边界判断（/downloads 不会误匹配 /downloads2）。
func pathWithin(savePath, nopath string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		s = strings.ReplaceAll(s, "\\", "/")
		// 保留 Windows 盘符前缀形式（D:/...）整体规范化
		if len(s) >= 3 && s[1] == ':' && s[2] == '/' {
			rest := path.Clean(s[2:])
			if rest == "." {
				return ""
			}
			return s[:2] + rest
		}
		c := path.Clean(s)
		if c == "." {
			return ""
		}
		return c
	}
	sp := norm(savePath)
	np := norm(nopath)
	if sp == "" || np == "" {
		return false
	}
	if sp == np {
		return true
	}
	if np == "/" {
		return strings.HasPrefix(sp, "/")
	}
	if strings.HasSuffix(np, "/") {
		return strings.HasPrefix(sp, np)
	}
	return strings.HasPrefix(sp, np+"/")
}

// applyHTTPSParam 对齐 V3 的 __is_special_site：除 hdsky.me 外统一追加 https=1。
func applyHTTPSParam(torrentURL string) string {
	if strings.Contains(torrentURL, "hdsky.me") {
		return torrentURL
	}
	low := strings.ToLower(torrentURL)
	// 幂等：已带 https=1 的链接不能重复追加；已有 https=0 时替换为 https=1。
	if strings.Contains(low, "https=1") {
		return torrentURL
	}
	if strings.Contains(low, "https=0") {
		re := regexp.MustCompile(`(?i)([?&])https=0\b`)
		return re.ReplaceAllString(torrentURL, "${1}https=1")
	}
	if strings.Contains(torrentURL, "?") {
		return torrentURL + "&https=1"
	}
	return torrentURL + "?https=1"
}

// stripEmptyQueryParams 删除值为空的指定查询参数（如 passkey=、uid=），保留其他参数。
func stripEmptyQueryParams(raw string, names ...string) string {
	if raw == "" || len(names) == 0 {
		return raw
	}
	base, query, hasQ := strings.Cut(raw, "?")
	if !hasQ || query == "" {
		return raw
	}
	keep := make([]string, 0, 4)
	for _, seg := range strings.Split(query, "&") {
		if seg == "" {
			continue
		}
		k, v, _ := strings.Cut(seg, "=")
		empty := v == ""
		drop := false
		if empty {
			for _, n := range names {
				if strings.EqualFold(k, n) {
					drop = true
					break
				}
			}
		}
		if !drop {
			keep = append(keep, seg)
		}
	}
	if len(keep) == 0 {
		return base
	}
	return base + "?" + strings.Join(keep, "&")
}

// genericDownloadNeedsAuth 判断通用下载模板是否显式依赖 passkey/uid 占位符。
func genericDownloadNeedsAuth(site iyuuSite) bool {
	dp := strings.ToLower(strings.TrimSpace(site.DownloadPage))
	return strings.Contains(dp, "{passkey}") || strings.Contains(dp, "{uid}")
}

// buildIYUUDownloadURL 对齐 V3 通用分支的模板替换：
// 支持 {} / {id} / {passkey} / {uid} / {torrent_key} 占位符，清理空参数，
// 并对缺少 passkey 参数的模板自动追加 passkey。
func buildIYUUDownloadURL(site iyuuSite, tid, passkey string) string {
	base := siteBaseURL(site)
	page := strings.TrimLeft(strings.TrimSpace(site.DownloadPage), "/")
	if page == "" {
		page = "download.php?id={}"
	}
	isAbs := strings.HasPrefix(page, "http://") || strings.HasPrefix(page, "https://")
	if base == "" && !isAbs {
		return ""
	}
	// V3: replace("id={}", "id={id}").replace("/{}", "/{id}").replace("/{torrent_key}", "")
	page = strings.ReplaceAll(page, "id={}", "id={id}")
	page = strings.ReplaceAll(page, "/{}", "/{id}")
	page = strings.ReplaceAll(page, "/{torrent_key}", "")
	page = strings.ReplaceAll(page, "{torrent_key}", "")
	page = strings.ReplaceAll(page, "{id}", url.QueryEscape(tid))
	page = strings.ReplaceAll(page, "{}", url.QueryEscape(tid))
	page = strings.ReplaceAll(page, "{passkey}", url.QueryEscape(passkey))
	page = strings.ReplaceAll(page, "{uid}", "")
	// 模板中仍有未支持的占位符时返回空，避免生成带花括号的无效链接。
	if strings.ContainsAny(page, "{}") {
		return ""
	}
	full := page
	if !isAbs {
		full = base + "/" + page
	}
	full = stripEmptyQueryParams(full, "passkey", "uid")
	if passkey != "" && !strings.Contains(strings.ToLower(full), "passkey=") {
		sep := "?"
		if strings.Contains(full, "?") {
			sep = "&"
		}
		full += sep + "passkey=" + url.QueryEscape(passkey)
	}
	return full
}

// torrentInfoHash 校验种子内容并返回小写 info_hash：v1 存在时返回 SHA-1，
// 纯 BEP-52 v2 种子返回 SHA-256。必须能解析出有效 v1 或 v2 info 结构。
func torrentInfoHash(data []byte) (string, bool) {
	if len(data) < 32 {
		return "", false
	}
	v1, v2, _, err := bencode.ExtractInfoHashes(data)
	if err != nil || (v1 == "" && v2 == "") {
		return "", false
	}
	if v1 == "" {
		return strings.ToLower(v2), true
	}
	return strings.ToLower(v1), true
}

func torrentInfoHashes(data []byte) (string, string, bool) {
	if len(data) < 32 {
		return "", "", false
	}
	v1, v2, _, err := bencode.ExtractInfoHashes(data)
	if err != nil || (v1 == "" && v2 == "") {
		return "", "", false
	}
	return strings.ToLower(v1), strings.ToLower(v2), true
}

// isValidTorrent 完整校验种子内容：必须能解析出 info 字典且 info_hash 非空（兼容 vendored bencode 包）。
func isValidTorrent(data []byte) bool {
	_, ok := torrentInfoHash(data)
	return ok
}

// trimBoolSet 限制 bool 集合大小：超出上限时裁剪多余条目（Go map 无序，仅做数量控制）。
func trimBoolSet(m map[string]bool, max int) {
	if len(m) <= max || max <= 0 {
		return
	}
	drop := len(m) - max
	n := 0
	for k := range m {
		if n >= drop {
			break
		}
		delete(m, k)
		n++
	}
}

func (p *Plugin) markDone(ctx context.Context, hash string) {
	p.mu.Lock()
	if p.doneSet == nil {
		p.doneSet = map[string]bool{}
	}
	p.doneSet[hash] = true
	// 成功缓存与失败缓存互斥，避免后续运行被旧的失败记录挡住。
	delete(p.errSet, hash)
	delete(p.permErrSet, hash)
	trimBoolSet(p.doneSet, maxDoneSet)
	p.mu.Unlock()
}

func (p *Plugin) recordErr(ctx context.Context, hash string) {
	if strings.TrimSpace(hash) == "" {
		return
	}
	p.mu.Lock()
	if p.errSet == nil {
		p.errSet = map[string]bool{}
	}
	p.errSet[hash] = true
	// 失败缓存与成功缓存互斥：同一 hash 再次失败时清掉旧的 done 标记，避免两者同时存在导致后续运行被误跳过。
	delete(p.doneSet, hash)
	trimBoolSet(p.errSet, maxErrCache)
	p.mu.Unlock()
}

func (p *Plugin) recordPermErr(ctx context.Context, hash string) {
	if strings.TrimSpace(hash) == "" {
		return
	}
	p.mu.Lock()
	if p.permErrSet == nil {
		p.permErrSet = map[string]bool{}
	}
	p.permErrSet[hash] = true
	// 永久失败优先于临时失败，避免同时出现在两个缓存中。
	delete(p.errSet, hash)
	delete(p.doneSet, hash)
	trimBoolSet(p.permErrSet, maxErrCache)
	p.mu.Unlock()
}

// recheckCompositeKey 生成按下载器隔离的复合键："<lower(下载器名)>\n<lower(hash)>"。
// 同一 info_hash 同时加入多个下载器时，各自的校验与自动开始互不干扰。
func recheckCompositeKey(dlName, hash string) string {
	return strings.ToLower(strings.TrimSpace(dlName)) + "\n" + strings.ToLower(strings.TrimSpace(hash))
}

// addRecheck 对齐 V3 的 _recheck_torrents[downloader]：按“下载器 + hash”记录待校验种子，供 checkRecheck 轮询。
func (p *Plugin) addRecheck(ctx context.Context, dlName, hash string) {
	dlName = strings.TrimSpace(dlName)
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" {
		return
	}
	ck := recheckCompositeKey(dlName, hash)
	p.mu.Lock()
	if p.recheckSet == nil {
		p.recheckSet = map[string]bool{}
	}
	if p.recheckOwner == nil {
		p.recheckOwner = map[string]string{}
	}
	p.recheckSet[ck] = true
	p.recheckOwner[ck] = dlName
	p.recheckDirty = true
	p.mu.Unlock()
}

func (p *Plugin) record(ctx context.Context, item HistoryItem) {
	status := strings.TrimSpace(item.Status)
	fields := map[string]any{
		"site": item.Site, "torrent": item.Torrent, "info_hash": item.InfoHash, "status": item.Status,
	}
	if item.Site == "IYUU API" || item.Site == "CookieCloud" || item.Site == "宿主站点" || item.Site == "下载器" || item.Site == "通知" {
		pluginsdk.LogWarn("IYUUAutoSeed 辅助流程记录", fields)
	} else if strings.Contains(status, "成功") {
		pluginsdk.LogInfo("IYUUAutoSeed 辅种结果", fields)
	} else if strings.Contains(status, "失败") || strings.Contains(status, "缺失") || strings.Contains(status, "失败") || strings.Contains(status, "无法构造") || strings.Contains(status, "无法构造") || strings.Contains(status, "已存在") || strings.Contains(status, "已清理") {
		pluginsdk.LogWarn("IYUUAutoSeed 辅种结果", fields)
	} else {
		pluginsdk.LogInfo("IYUUAutoSeed 辅种结果", fields)
	}
	p.mu.Lock()
	p.history = append([]HistoryItem{item}, p.history...)
	if len(p.history) > maxHistory {
		p.history = p.history[:maxHistory]
	}
	p.mu.Unlock()
}

// flushCaches 一次性把 history/doneSet/errSet/permErrSet 写回 KV，避免每条记录全量写入。
func (p *Plugin) flushCaches(ctx context.Context) error {
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.RLock()
	cp := append([]HistoryItem(nil), p.history...)
	done := make(map[string]bool, len(p.doneSet))
	for k, v := range p.doneSet {
		done[k] = v
	}
	errs := make(map[string]bool, len(p.errSet))
	for k, v := range p.errSet {
		errs[k] = v
	}
	permerrs := make(map[string]bool, len(p.permErrSet))
	for k, v := range p.permErrSet {
		permerrs[k] = v
	}
	recheckSnap := recheckState{Owners: map[string]string{}, Auto: map[string]bool{}}
	for h, owner := range p.recheckOwner {
		recheckSnap.Owners[h] = owner
	}
	for h := range p.recheckSet {
		if _, ok := recheckSnap.Owners[h]; !ok {
			recheckSnap.Owners[h] = ""
		}
	}
	for h, v := range p.autoRechecked {
		recheckSnap.Auto[h] = v
	}
	lastRunSnap := lastRunStats{LastRun: p.lastRun, Stats: p.runStats}
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return nil
	}
	// 六个键尽力全部写入，返回首个错误，避免前一个失败导致后续缓存不落盘。
	var firstErr error
	for _, kv := range []struct {
		key string
		val any
	}{
		{kvHistoryKey, cp},
		{kvCacheKey, done},
		{kvErrKey, errs},
		{kvPermErrKey, permerrs},
		{kvRecheckKey, recheckSnap},
		{kvLastRunKey, lastRunSnap},
	} {
		if err := host.KVSet(ctx, kv.key, kv.val); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// persistRecheckState 将待校验队列与补发去重状态单独落盘（checkRecheck 定时任务使用）。
func (p *Plugin) persistRecheckState(ctx context.Context) {
	p.persistMu.Lock()
	defer p.persistMu.Unlock()
	p.mu.RLock()
	if !p.recheckDirty {
		p.mu.RUnlock()
		return
	}
	snap := recheckState{Owners: map[string]string{}, Auto: map[string]bool{}}
	for h, owner := range p.recheckOwner {
		snap.Owners[h] = owner
	}
	for h := range p.recheckSet {
		if _, ok := snap.Owners[h]; !ok {
			snap.Owners[h] = ""
		}
	}
	for h, v := range p.autoRechecked {
		snap.Auto[h] = v
	}
	p.recheckDirty = false
	host := p.host
	p.mu.RUnlock()
	if host != nil {
		kvCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := host.KVSet(kvCtx, kvRecheckKey, snap); err != nil {
			p.mu.Lock()
			p.recheckDirty = true
			p.mu.Unlock()
		}
	}
}

// checkRecheck 对齐 V3 check_recheck（支持宿主多下载器且按下载器隔离）：
//   - 只在与任务绑定的归属下载器中查找并操作该 hash，绝不跨下载器误 start 其它下载器的同名 hash 种子；
//   - 待校验种子校验完成且处于暂停（progress>=99.9% 且状态 paused）→ 自动开始做种；
//   - qBittorrent 暂停且进度为 0 且未补发过的 → 补发一次 recheck（按复合键 autoRechecked 去重）；
//   - 单个下载器或单个分片失败时收集错误并继续处理其余下载器，不短路整轮检查；
//   - 已不在归属下载器且归属下载器未发生读取错误的种子从待校验集合移除；读取失败的下载器保留其待校验状态。
func (p *Plugin) checkRecheck(ctx context.Context) error {
	// 对应 V3 的 _is_recheck_running：已有检查在跑时直接跳过，避免并发重复操作。
	if !p.recheckMu.TryLock() {
		return nil
	}
	defer p.recheckMu.Unlock()

	p.mu.RLock()
	recheck := make(map[string]bool, len(p.recheckSet))
	for k, v := range p.recheckSet {
		recheck[k] = v
	}
	owners := make(map[string]string, len(p.recheckOwner))
	for k, v := range p.recheckOwner {
		owners[k] = v
	}
	alreadyRechecked := make(map[string]bool, len(p.autoRechecked))
	for k, v := range p.autoRechecked {
		alreadyRechecked[k] = v
	}
	host := p.host
	p.mu.RUnlock()
	if len(recheck) == 0 {
		return nil
	}
	pluginsdk.LogInfo("IYUUAutoSeed 开始检查待校验队列", map[string]any{"recheck_pending": len(recheck)})
	// 队列发生任何移除/补发后都落盘，保证宿主重启后校验完成仍能自动开始。
	defer p.persistRecheckState(context.WithoutCancel(ctx))

	targets, err := p.resolveTargets(ctx, host)
	if err != nil {
		return err
	}

	// 建立可用下载器 -> hash -> 种子 的索引；记录暂时读取失败的下载器名称用于保护待校验状态。
	lists := make(map[*targetDownloader]map[string]downloader.Torrent, len(targets))
	unavailable := map[string]bool{}
	for _, tgt := range targets {
		if tgt.Err != "" {
			unavailable[strings.ToLower(strings.TrimSpace(tgt.displayName()))] = true
			continue
		}
		byHash := make(map[string]downloader.Torrent, len(tgt.Torrents))
		for _, tr := range tgt.Torrents {
			h := strings.ToLower(strings.TrimSpace(tr.Hash))
			if h == "" {
				continue
			}
			if _, exists := byHash[h]; !exists {
				byHash[h] = tr
			}
		}
		lists[tgt] = byHash
	}

	removeFromRecheck := func(ck string) {
		p.mu.Lock()
		if _, ok := p.recheckSet[ck]; ok {
			p.recheckDirty = true
		}
		delete(p.recheckSet, ck)
		delete(p.recheckOwner, ck)
		delete(p.autoRechecked, ck)
		p.mu.Unlock()
	}

	startByTarget := map[*targetDownloader][]string{}
	recheckByTarget := map[*targetDownloader][]string{}
	ckByTargetHash := map[*targetDownloader]map[string]string{}

	cks := make([]string, 0, len(recheck))
	for ck := range recheck {
		cks = append(cks, ck)
	}
	sort.Strings(cks)

	for _, ck := range cks {
		ownerName := strings.TrimSpace(owners[ck])
		hash := ""
		if idx := strings.Index(ck, "\n"); idx >= 0 {
			if ownerName == "" {
				ownerName = strings.TrimSpace(ck[:idx])
			}
			hash = strings.ToLower(strings.TrimSpace(ck[idx+1:]))
		} else {
			// 兼容未走 Init 迁移的旧内存键（裸 hash）。
			hash = strings.ToLower(strings.TrimSpace(ck))
		}
		if hash == "" {
			removeFromRecheck(ck)
			continue
		}

		// 仅在登记的归属下载器中查找与操作，不做跨下载器兜底匹配。
		var (
			ownerTgt *targetDownloader
			tr       downloader.Torrent
			ok       bool
		)
		ownerInTargets := false
		for _, cand := range targets {
			if !strings.EqualFold(strings.TrimSpace(cand.displayName()), ownerName) {
				continue
			}
			ownerInTargets = true
			if candByHash, loaded := lists[cand]; loaded {
				if found, exists := candByHash[hash]; exists {
					ownerTgt, tr, ok = cand, found, true
				}
			}
			break
		}
		if !ok {
			// 归属下载器暂时读取失败（或归属名称已不存在且存在读取失败的目标）时保留状态，
			// 避免把暂时不可见的种子误判为“已被手动删除”。
			if ownerInTargets && unavailable[strings.ToLower(strings.TrimSpace(ownerName))] {
				continue
			}
			if !ownerInTargets && (len(unavailable) > 0 || ownerName == "") {
				continue
			}
			// 已被用户手动删除或归属下载器已移除：从待校验集合移除。
			removeFromRecheck(ck)
			continue
		}

		state := strings.ToLower(strings.TrimSpace(tr.State))
		paused := isPausedTorrentState(state)
		checking := isCheckingTorrentState(state)
		errorState := isErrorTorrentState(state)
		// 已在运行且进度完成（或正在做种）的种子无需继续保留待校验任务，避免集合无限增长；
		// 正在校验（checking/check_pending）或错误/文件缺失状态即使进度接近 100% 也不能当作已开始做种移除。
		if tr.Progress >= 0.999 && !paused {
			if checking || errorState {
				continue
			}
			removeFromRecheck(ck)
			continue
		}
		// 校验完成且处于暂停 → 开始做种（V3 __can_seeding 语义）。
		if paused && tr.Progress >= 0.999 {
			startByTarget[ownerTgt] = append(startByTarget[ownerTgt], hash)
			if ckByTargetHash[ownerTgt] == nil {
				ckByTargetHash[ownerTgt] = map[string]string{}
			}
			ckByTargetHash[ownerTgt][hash] = ck
			continue
		}
		// 暂停且进度为 0 → 补发一次 recheck（qBittorrent 与 rTorrent 需要显式触发校验；
		// Transmission 入种后自动校验，不在此列）。
		if paused && tr.Progress <= 0.0001 && (downloader.IsQBit(ownerTgt.Type) || downloader.IsRTorrent(ownerTgt.Type)) && !alreadyRechecked[ck] {
			recheckByTarget[ownerTgt] = append(recheckByTarget[ownerTgt], hash)
			if ckByTargetHash[ownerTgt] == nil {
				ckByTargetHash[ownerTgt] = map[string]string{}
			}
			ckByTargetHash[ownerTgt][hash] = ck
		}
	}

	var errs []string
	// 按 resolveTargets 原始顺序遍历目标，保证多目标执行顺序确定。
	for _, tgt := range targets {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err().Error())
			break
		}
		if hashes := startByTarget[tgt]; len(hashes) > 0 {
			if serr := tgt.start(ctx, hashes); serr != nil {
				errs = append(errs, tgt.displayName()+" 开始做种失败: "+truncateForLog(serr.Error(), 120))
			} else {
				p.mu.Lock()
				for _, h := range hashes {
					ck := ckByTargetHash[tgt][h]
					if ck == "" {
						continue
					}
					if _, ok := p.recheckSet[ck]; ok {
						p.recheckDirty = true
					}
					delete(p.recheckSet, ck)
					delete(p.recheckOwner, ck)
					delete(p.autoRechecked, ck)
				}
				p.mu.Unlock()
			}
		}
		if hashes := recheckByTarget[tgt]; len(hashes) > 0 {
			if rerr := tgt.recheck(ctx, hashes); rerr != nil {
				errs = append(errs, tgt.displayName()+" 补发重检失败: "+truncateForLog(rerr.Error(), 120))
			} else {
				p.mu.Lock()
				if p.autoRechecked == nil {
					p.autoRechecked = map[string]bool{}
				}
				for _, h := range hashes {
					ck := ckByTargetHash[tgt][h]
					if ck != "" {
						p.autoRechecked[ck] = true
						p.recheckDirty = true
					}
				}
				p.mu.Unlock()
			}
		}
	}
	if len(errs) > 0 {
		pluginsdk.LogWarn("IYUUAutoSeed 待校验队列检查存在异常", map[string]any{
			"errors": strings.Join(errs, "; "),
		})
		return errors.New(strings.Join(errs, "; "))
	}
	pluginsdk.LogInfo("IYUUAutoSeed 待校验队列检查完成", nil)
	return nil
}

// isCheckingTorrentState 判断状态是否代表正在校验或排队等待校验（兼容 qB raw_state 与 TR trStatusName）。
func isCheckingTorrentState(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	if s == "" {
		return false
	}
	return strings.HasPrefix(s, "check") || strings.Contains(s, "verif") || strings.Contains(s, "recheck")
}

// isErrorTorrentState 判断状态是否代表错误、文件缺失或损坏。
func isErrorTorrentState(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	return strings.Contains(s, "error") || strings.Contains(s, "missing")
}

// parseIDSetCSV 解析逗号分隔的正整数 ID 集合（非法项忽略）。
func parseIDSetCSV(raw string) map[int64]bool {
	out := map[int64]bool{}
	for _, token := range webui.SplitCSV(raw) {
		if id, err := strconv.ParseInt(strings.TrimSpace(token), 10, 64); err == nil && id > 0 {
			out[id] = true
		}
	}
	return out
}

// siteSelectionAllows 判断某宿主站点是否被用户选中；未选择任何站点时不限制。
func siteSelectionAllows(selected map[int64]bool, siteID int64) bool {
	if len(selected) == 0 {
		return true
	}
	return selected[siteID]
}

// csvNorm 把数组/逗号/换行混合输入统一为逗号分隔字符串。
func csvNorm(raw string) string {
	return strings.Join(webui.SplitCSV(raw), ",")
}

// splitCSVList 把逗号分隔字符串转为切片（空返回空切片，便于前端多选组件回显）。
func splitCSVList(raw string) []string {
	items := webui.SplitCSV(raw)
	if items == nil {
		return []string{}
	}
	return items
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "IYUUAutoSeed 退出异常: %v\n", err)
		os.Exit(1)
	}
}
