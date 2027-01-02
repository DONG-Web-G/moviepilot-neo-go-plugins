package main

// 本文件实现与上游 jxxghp/MoviePilot-Plugins plugins.v2/iyuuautoseed 2.47 对齐的核心逻辑：
//   - 配置兼容键解析、单站取种限频严格解析（site_limit.py）与本地宿主站点 ID 预算键；
//   - 按本机/勾选站点上报 reportExisting（20/40s 退避、300s 失败冷却）及首次 404 回退全量清单；
//   - 模板形态驱动的下载链接解析（__get_download_url：download-link、无占位符 API、rsskey、
//     hash/downHash、站点签名占位符、passkey、详情页多候选 URL），替代按固定域名硬编码分支；
//   - 候选 info_hash 优先精确匹配、首个可用重打包候选回退、HTTP 429 立即停止备用链路并冷却站点；
//   - 失败判定树（__register_seed_failure）：状态码 + 站点可达性缓存 + 次数退避（3 次、最短间隔 6 小时），
//     临时失败缓存仅本轮有效；跨轮熔断（连续 3 轮整站失败后按 1/2/4/8 轮指数跳过）；
//   - 添加参数与校验队列（始终暂停入种、qB 才传 skip_checking、复用路径关闭 ATM 后补分类、
//     回执实际 hash 跟踪、qB skipverify+auto_start 补入校验队列由 checkRecheck 收敛）。
//
// 宿主桥接适配说明：
//   - 下载器操作全部经 HostClient；宿主桥不提供 get_files，无法逐文件比对源种清单，
//     改由精确 info_hash 匹配 + 暂停入种 + 宿主重检保证完整性（重打包候选仅在用户显式经 2.47 流程时提交）。
//   - 宿主桥不提供 SiteChain.test 批量预检接口，站点可达性改为取种失败时经 SiteFetch 每站每轮探测一次并缓存，
//     避免对无问题站点增加一轮额外站点请求。

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/cookiecloud"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/downloader"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/webui"
)

const (
	retryMinGapSeconds      = 6 * 3600
	siteMissingMaxRetries   = 3
	legacySiteRoundLimit    = 100
	defaultSiteCooldownSecs = 30
	siteFailStreakLimit     = 10
	siteHoldAfterRounds     = 3
	siteHoldSkipMax         = 8
	reportErrorCooldownSecs = 300
	pageCandidateLimitV247  = 8
	siteDefaultRateLimitKey = "*"
)

var (
	errSiteHTTP429       = errors.New("站点 HTTP 429 限流")
	errSiteBudgetReached = errors.New("单站取种预算已达上限")

	reLimitLineV247   = regexp.MustCompile(`^\s*(\*|[0-9]+)\s+([0-9]+)\s+([0-9]+)\s+([0-9]+)\s*$`)
	rePlaceholderV247 = regexp.MustCompile(`\{\w*\}`)
	reStatusColon     = regexp.MustCompile(`状态码[：:]\s*(\d{3})`)
	reParenHTTP       = regexp.MustCompile(`\(HTTP\s+(\d{3})\)`)
	reHTTPCode        = regexp.MustCompile(`(?:HTTP|code=)\s*(\d{3})`)
	reCredParamURL    = regexp.MustCompile(`(?i)[?&](?:passkey|authkey|sign|torrent_pass)=`)
	reCredParamName   = regexp.MustCompile(`(?i)[?&](?:passkey|authkey|sign|token|downhash)=|/rss/\d+\.\w+`)
	reSecondsWindow   = regexp.MustCompile(`(\d+)\s*(?:秒|seconds?|s\b)`)
	reStaticExtURL    = regexp.MustCompile(`(?i)\.(?:css|js|png|jpe?g|gif|svg|ico|woff2?)$`)
	reCompactText     = regexp.MustCompile(`[\s\-_.·]+`)
	reRSSKeyURL       = regexp.MustCompile(`(?i)(?:/rss/\d+\.|rsskey=)(\w{8,})`)
	reDownloadDotKey  = regexp.MustCompile(`(?i)download/\d+\.(\w{8,})`)
	rePasskeyValue    = regexp.MustCompile(`^[A-Za-z0-9_-]{8,}$`)
)

type retryEntry struct {
	Expire float64 `json:"expire"`
	Tries  int     `json:"tries"`
	Max    int     `json:"max"`
	Last   float64 `json:"last"`
}

type siteBreakerState struct {
	mu         sync.Mutex
	cooldowns  map[string]time.Time
	failRounds map[string]int
	holdUntil  map[string]int
	alerted    map[string]bool
	roundSeq   int
}

func (p *Plugin) getBreaker() *siteBreakerState {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.breaker == nil {
		p.breaker = &siteBreakerState{
			cooldowns:  map[string]time.Time{},
			failRounds: map[string]int{},
			holdUntil:  map[string]int{},
			alerted:    map[string]bool{},
		}
	}
	return p.breaker
}

func retryEntryBlocked(e retryEntry, now time.Time) bool {
	if e.Max <= 0 {
		return true
	}
	nowSec := float64(now.Unix())
	if e.Expire > 0 && nowSec < e.Expire {
		return true
	}
	if e.Tries >= e.Max {
		return true
	}
	return e.Last > 0 && nowSec-e.Last < retryMinGapSeconds
}

func trimRetryEntries(m map[string]retryEntry, maxItems int) {
	if maxItems <= 0 || len(m) <= maxItems {
		return
	}
	type item struct {
		key  string
		last float64
	}
	keys := make([]item, 0, len(m))
	for k, e := range m {
		keys = append(keys, item{key: k, last: e.Last})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].last < keys[j].last })
	for i := 0; i < len(keys) && len(m) > maxItems; i++ {
		delete(m, keys[i].key)
	}
}

func csvFromAny(v any) string {
	switch x := v.(type) {
	case []string:
		return csvNorm(strings.Join(x, ","))
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			s := strings.TrimSpace(anyToString(item))
			if s != "" {
				parts = append(parts, s)
			}
		}
		return csvNorm(strings.Join(parts, ","))
	case string:
		return csvNorm(x)
	default:
		if v == nil {
			return ""
		}
		return csvNorm(anyToString(v))
	}
}

func firstCSVItem(raw string) string {
	items := webui.SplitCSV(raw)
	if len(items) == 0 {
		return ""
	}
	return strings.TrimSpace(items[0])
}

func protectHoursFloat(raw string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || f <= 0 {
		return 6
	}
	return f
}

func protectHoursText(v any) string {
	f := anyToFloat(v)
	if f <= 0 {
		return "6"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func qbTorrentRecheckComplete(tr downloader.Torrent) bool {
	if tr.Progress < 1 || (tr.HasAmountLeft && tr.AmountLeft != 0) {
		return false
	}
	if tr.HasPieces {
		return tr.PiecesNum > 0 && tr.PiecesHave == tr.PiecesNum
	}
	if tr.HasCompletedBool && !tr.CompletedBool {
		return false
	}
	return true
}

// parseSiteRequestLimitsV247 严格对应上游 site_limit.parse_limits：
// 每行 4 个以空白分隔的字段（不支持逗号分隔），站点键不重复，interval<=86400，per_round/daily>=1。
// 任意一行非法即整体报错，调用方暂停取种（_request_rules=None 语义）。
func parseSiteRequestLimitsV247(raw string) (map[string]siteRateRule, error) {
	rules := map[string]siteRateRule{}
	for lineNo, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := reLimitLineV247.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("第 %d 行格式错误", lineNo+1)
		}
		key := m[1]
		if key != siteDefaultRateLimitKey {
			n, _ := strconv.ParseInt(key, 10, 64)
			key = strconv.FormatInt(n, 10)
		}
		iv, _ := strconv.ParseInt(m[2], 10, 64)
		pr, _ := strconv.ParseInt(m[3], 10, 64)
		dl, _ := strconv.ParseInt(m[4], 10, 64)
		if _, exists := rules[key]; exists || iv > 86400 || pr < 1 || dl < 1 {
			return nil, fmt.Errorf("第 %d 行站点重复或数值越界", lineNo+1)
		}
		rules[key] = siteRateRule{Interval: time.Duration(iv) * time.Second, PerRun: int(pr), Daily: int(dl)}
	}
	return rules, nil
}

// ---------------- 域名归一与站点映射（上游 __match_site_by_iyuu / __registered_domain / __domain_body） ----------------

func registeredDomainV247(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if u, err := url.Parse("//" + s); err == nil && u.Hostname() != "" {
		s = u.Hostname()
	}
	labels := []string{}
	for _, l := range strings.Split(strings.Trim(s, "."), ".") {
		if l != "" {
			labels = append(labels, l)
		}
	}
	for len(labels) > 1 && (labels[0] == "api" || labels[0] == "www") {
		labels = labels[1:]
	}
	if len(labels) < 2 {
		return strings.Join(labels, "")
	}
	n := 2
	if len(labels) >= 3 && len(labels[len(labels)-1]) == 2 {
		switch labels[len(labels)-2] {
		case "com", "net", "org", "edu", "co":
			n = 3
		}
	}
	return strings.Join(labels[len(labels)-n:], ".")
}

func domainBodyV247(raw string) string {
	reg := registeredDomainV247(raw)
	if i := strings.LastIndexByte(reg, '.'); i > 0 {
		return reg[:i]
	}
	return reg
}

func compactSiteText(s string) string {
	return reCompactText.ReplaceAllString(strings.ToLower(s), "")
}

func hostSiteDomainBodies(s pluginsdk.SiteSummary) map[string]bool {
	out := map[string]bool{}
	for _, d := range []string{s.Domain, s.URL} {
		if b := domainBodyV247(d); b != "" {
			out[b] = true
		}
	}
	return out
}

func hostSiteInfoDomainBodies(hs *hostSiteInfo) map[string]bool {
	out := map[string]bool{}
	for _, d := range []string{hs.Domain, hs.URL} {
		if b := domainBodyV247(d); b != "" {
			out[b] = true
		}
	}
	return out
}

func iyuuSiteMatchesMeta(meta iyuuSite, s pluginsdk.SiteSummary) bool {
	iyuuBodies := map[string]bool{}
	for _, d := range []string{meta.BaseURL, meta.Site} {
		if b := domainBodyV247(d); b != "" {
			iyuuBodies[b] = true
		}
	}
	for b := range hostSiteDomainBodies(s) {
		if iyuuBodies[b] {
			return true
		}
	}
	name := strings.ToLower(strings.TrimSpace(meta.Nickname))
	if name != "" && name == strings.ToLower(strings.TrimSpace(s.Name)) {
		return true
	}
	slug := compactSiteText(meta.Site)
	return slug != "" && slug == compactSiteText(s.Name)
}

// matchHostSiteByMeta 对齐上游 __match_site_by_iyuu：按 domain → slug → nickname → compact slug 顺序，
// 每级命中唯一站点才采纳；调用前先用 IYUU base_url 域名直配保持精确优先级。
func matchHostSiteByMeta(meta iyuuSite, sites []pluginsdk.SiteSummary) *hostSiteInfo {
	baseURL := strings.TrimSpace(meta.BaseURL)
	domain := normalizeSiteDomain(baseURL)
	if domain == "" {
		domain = normalizeSiteDomain(meta.Site)
	}
	if domain != "" {
		if hs := matchHostSite(domain, sites); hs != nil {
			// 确认该直配站点也满足 IYUU 站点归属口径（避免把同主域下的兄弟站误配）。
			for _, s := range sites {
				if s.ID == hs.ID && iyuuSiteMatchesMeta(meta, s) {
					return hs
				}
			}
		}
	}
	enabled := make([]pluginsdk.SiteSummary, 0, len(sites))
	for _, s := range sites {
		if s.Enabled {
			enabled = append(enabled, s)
		}
	}
	type level struct {
		key    string
		getter func(pluginsdk.SiteSummary) map[string]bool
	}
	levels := []level{
		{domainBodyV247(baseURL), func(s pluginsdk.SiteSummary) map[string]bool { return hostSiteDomainBodies(s) }},
		{domainBodyV247(meta.Site), func(s pluginsdk.SiteSummary) map[string]bool { return hostSiteDomainBodies(s) }},
		{strings.ToLower(strings.TrimSpace(meta.Nickname)), func(s pluginsdk.SiteSummary) map[string]bool {
			return map[string]bool{strings.ToLower(strings.TrimSpace(s.Name)): true}
		}},
		{compactSiteText(meta.Site), func(s pluginsdk.SiteSummary) map[string]bool {
			return map[string]bool{compactSiteText(s.Name): true}
		}},
	}
	for _, lv := range levels {
		if lv.key == "" {
			continue
		}
		var matched []pluginsdk.SiteSummary
		for _, s := range enabled {
			if lv.getter(s)[lv.key] {
				matched = append(matched, s)
			}
		}
		if len(matched) == 1 {
			s := matched[0]
			return &hostSiteInfo{
				ID: s.ID, Name: s.Name, URL: strings.TrimSpace(s.URL), Domain: s.Domain, Schema: s.Schema,
				APIURLHost: s.APIURLHost, RSS: s.RSS, SupportsAPI: s.SupportsAPI,
				HasCookie: s.HasCookie, HasAPIKey: s.HasAPIKey,
			}
		}
	}
	return nil
}

// computeReportSIDs 对齐上游 __report_sids：只把本机已启用且会参与辅种的站点映射为 IYUU sid。
func computeReportSIDs(siteMap map[int]iyuuSite, hostSites []pluginsdk.SiteSummary, selected map[int64]bool) []int {
	selectedSites := make([]pluginsdk.SiteSummary, 0, len(hostSites))
	for _, s := range hostSites {
		if !s.Enabled {
			continue
		}
		if siteSelectionAllows(selected, s.ID) {
			selectedSites = append(selectedSites, s)
		}
	}
	sids := []int{}
	covered := map[int64]bool{}
	addSID := func(sid int) {
		for _, x := range sids {
			if x == sid {
				return
			}
		}
		sids = append(sids, sid)
	}
	sortedSIDs := make([]int, 0, len(siteMap))
	for sid := range siteMap {
		sortedSIDs = append(sortedSIDs, sid)
	}
	sort.Ints(sortedSIDs)
	for _, sid := range sortedSIDs {
		meta := siteMap[sid]
		matched := false
		for _, local := range selectedSites {
			if iyuuSiteMatchesMeta(meta, local) || strings.EqualFold(normalizeSiteDomain(meta.BaseURL), normalizeSiteDomain(local.Domain)) {
				// 需满足同口径唯一映射或直配
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		site := matchHostSiteByMeta(meta, selectedSites)
		if site == nil {
			continue
		}
		addSID(sid)
		covered[site.ID] = true
	}
	for _, local := range selectedSites {
		if covered[local.ID] {
			continue
		}
		var hits []int
		for _, sid := range sortedSIDs {
			if iyuuSiteMatchesMeta(siteMap[sid], local) {
				hits = append(hits, sid)
			}
		}
		if len(hits) == 1 {
			addSID(hits[0])
			covered[local.ID] = true
		}
	}
	sort.Ints(sids)
	return sids
}

// ---------------- IYUU 站点上报与退避 ----------------

func extractIYUUBizCode(err error) int {
	if err == nil {
		return 0
	}
	msg := err.Error()
	if m := reParenHTTP.FindStringSubmatch(msg); m != nil {
		if n, e := strconv.Atoi(m[1]); e == nil {
			return n
		}
	}
	if m := reStatusColon.FindStringSubmatch(msg); m != nil {
		if n, e := strconv.Atoi(m[1]); e == nil {
			return n
		}
	}
	if strings.Contains(msg, "IYUU 接口 HTTP ") || strings.Contains(msg, "IYUU 接口返回") {
		if m := reHTTPCode.FindStringSubmatch(msg); m != nil {
			if n, e := strconv.Atoi(m[1]); e == nil {
				return n
			}
		}
	}
	return 0
}

func reportExistingOnce(ctx context.Context, cli *http.Client, token string, sids []int) (string, error) {
	var out struct {
		SidSHA1 string `json:"sid_sha1"`
	}
	if err := iyuuReqOnce(ctx, cli, token, http.MethodPost, "/reseed/sites/reportExisting", map[string]any{"sid_list": sids}, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.SidSHA1) == "" {
		return "", errors.New("IYUU 汇报辅种站点失败：未返回 sid_sha1")
	}
	return out.SidSHA1, nil
}

func reportExistingWithBackoff(ctx context.Context, cli *http.Client, token string, sids []int) (string, error) {
	sid, err := reportExistingOnce(ctx, cli, token, sids)
	for _, wait := range iyuuReportBackoffs {
		if err == nil {
			return sid, nil
		}
		code := extractIYUUBizCode(err)
		if code != 400 && code != 429 && !pluginsdk.IsRateLimited(err) {
			return "", err
		}
		if werr := iyuuWait(ctx, wait); werr != nil {
			return "", werr
		}
		sid, err = reportExistingOnce(ctx, cli, token, sids)
	}
	return sid, err
}

// ---------------- 2.47 运行期状态 ----------------

type v247BatchInput struct {
	cfg             Config
	host            *pluginsdk.HostClient
	cli             *http.Client
	siteMap         map[int]iyuuSite
	allSids         []int
	hostSites       []pluginsdk.SiteSummary
	hostSiteErr     string
	selectedSiteIDs map[int64]bool
	passkeys        map[string]string
	ccPayload       *cookiecloud.Payload
	queryHashes     []string
	querySource     map[string][]reseedSourceRef
	separateTargets []*targetDownloader
}

type v247BatchResult struct {
	Total, RealTotal, Exist, Success, Fail, Cached int
	APIFailed, EmptyBatches, SoftFails             int
	Aborted                                        bool
	AbortReason                                    string
	SkippedBatches                                 int
	DetailRows                                     [][]string
	FatalErr                                       error
	Dead                                           int
	Skipped                                        int
	CredentialSites                                []string
	HoldNotices                                    []string
	FailureBriefs                                  []string
}

type apiBaseEntry struct {
	base string
	bad  bool
}

type v247Runtime struct {
	p               *Plugin
	in              v247BatchInput
	breaker         *siteBreakerState
	rateRules       map[string]siteRateRule
	rateTimes       map[string][]int64
	rateRun         map[string]int
	defaultRoundCnt map[string]int
	lastBudgetSave  time.Time

	sidSHA1         string
	sidSHA1Err      error
	sidSHA1FailedAt time.Time
	reportList      []int
	usingSubset     bool
	fallbackTried   bool
	reseedHasData   bool

	siteDown        map[string]string
	siteOK          map[string]bool
	siteFailStreak  map[string]int
	healthyCache    map[string]bool
	healthyProbed   map[string]bool
	credentialSites map[string]bool
	failureReasons  map[string]string
	siteFailCounts  map[string]int
	deadSamples     []string
	holdNotices     []string
	skipReasons     map[string]int
	siteSkips       map[string]map[string]int
	rssKeys         map[string]string
	apiBases        map[string]apiBaseEntry

	total, realtotal, exist, success, fail, cached, dead, skipped int
}

func (r *v247Runtime) now() time.Time { return time.Now() }

func (r *v247Runtime) siteCooldownReady(domain string) bool {
	r.breaker.mu.Lock()
	defer r.breaker.mu.Unlock()
	until := r.breaker.cooldowns[domain]
	if until.IsZero() {
		return true
	}
	if !until.After(time.Now()) {
		delete(r.breaker.cooldowns, domain)
		return true
	}
	return false
}

func (r *v247Runtime) markRateLimited(domain, msg string, retryAfter time.Duration) {
	if domain == "" {
		return
	}
	secs := defaultSiteCooldownSecs
	if m := reSecondsWindow.FindStringSubmatch(msg); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			secs = n
		}
	}
	until := time.Now().Add(time.Duration(secs) * time.Second)
	if retryAfter > 0 {
		if ra := time.Now().Add(retryAfter); ra.After(until) {
			until = ra
		}
	}
	r.breaker.mu.Lock()
	r.breaker.cooldowns[domain] = until
	r.breaker.mu.Unlock()
}

func (r *v247Runtime) siteHeld(domain string) bool {
	r.breaker.mu.Lock()
	defer r.breaker.mu.Unlock()
	seq := r.breaker.roundSeq
	until := r.breaker.holdUntil[domain]
	if until <= seq {
		if until > 0 {
			delete(r.breaker.holdUntil, domain)
		}
		return false
	}
	return true
}

func (r *v247Runtime) markSiteDown(domain, category string) {
	if domain == "" {
		return
	}
	if _, ok := r.siteDown[domain]; !ok {
		r.siteDown[domain] = category
	}
}

func (r *v247Runtime) noteSiteFailure(domain string, siteWide bool) {
	if domain == "" || (r.siteOK[domain] && !siteWide) {
		return
	}
	r.siteFailStreak[domain]++
	if r.siteFailStreak[domain] >= siteFailStreakLimit {
		r.markSiteDown(domain, "server")
		pluginsdk.LogWarn("IYUU 站点级失败连续达到上限，本轮停用该站", map[string]any{"domain": domain, "count": r.siteFailStreak[domain]})
	}
}

func (r *v247Runtime) clearSiteFailure(domain string) {
	if domain == "" {
		return
	}
	delete(r.siteFailStreak, domain)
	r.breaker.mu.Lock()
	delete(r.breaker.failRounds, domain)
	delete(r.breaker.holdUntil, domain)
	delete(r.breaker.alerted, domain)
	r.breaker.mu.Unlock()
}

func (r *v247Runtime) escalateSiteFailures() {
	r.breaker.mu.Lock()
	defer r.breaker.mu.Unlock()
	for domain := range r.siteDown {
		cat := r.siteDown[domain]
		if cat != "credential" && cat != "server" && cat != "block" {
			continue
		}
		rounds := r.breaker.failRounds[domain] + 1
		r.breaker.failRounds[domain] = rounds
		if rounds < siteHoldAfterRounds {
			continue
		}
		hold := 1 << min(rounds-siteHoldAfterRounds, 3)
		if hold > siteHoldSkipMax {
			hold = siteHoldSkipMax
		}
		r.breaker.holdUntil[domain] = r.breaker.roundSeq + hold + 1
		if !r.breaker.alerted[domain] {
			r.breaker.alerted[domain] = true
			r.holdNotices = append(r.holdNotices, fmt.Sprintf("%s（连续 %d 轮，跳过后续 %d 轮）", domain, rounds, hold))
		}
	}
}

// ---------------- 计数与缓存 ----------------

func (r *v247Runtime) bumpSkip(reason, site string) {
	r.skipped++
	r.skipReasons[reason]++
	if site != "" {
		if r.siteSkips[site] == nil {
			r.siteSkips[site] = map[string]int{}
		}
		r.siteSkips[site][reason]++
	}
}

func (r *v247Runtime) skipSite(reason, site string) {
	r.bumpSkip(reason, site)
}

func (r *v247Runtime) skipLimit(reason, site string) {
	r.skipSite(reason, site)
}

func (r *v247Runtime) addRoundErr(nh string) {
	r.p.mu.Lock()
	if r.p.errSet == nil {
		r.p.errSet = map[string]bool{}
	}
	r.p.errSet[nh] = true
	trimBoolSet(r.p.errSet, maxErrCache)
	r.p.mu.Unlock()
}

func (r *v247Runtime) skipRound(nh, reason, name string, credentialHint bool) {
	r.addRoundErr(nh)
	r.cached++
	logFields := map[string]any{"site": name, "hash": nh, "reason": truncateForLog(reason, 120)}
	if credentialHint {
		logFields["credential_hint"] = true
	}
	pluginsdk.LogWarn("IYUU 取种失败（本轮跳过，下轮重试）", logFields)
}

func (r *v247Runtime) markSeedDead(nh, detail string) {
	if nh == "" {
		return
	}
	r.p.mu.Lock()
	if r.p.permErrSet == nil {
		r.p.permErrSet = map[string]bool{}
	}
	if r.p.permErrSet[nh] {
		r.p.mu.Unlock()
		return
	}
	r.p.permErrSet[nh] = true
	delete(r.p.retryEntries, nh)
	delete(r.p.errSet, nh)
	delete(r.p.doneSet, nh)
	trimBoolSet(r.p.permErrSet, maxDoneSet)
	r.p.mu.Unlock()
	r.dead++
	if len(r.deadSamples) < 3 {
		r.deadSamples = append(r.deadSamples, truncateForLog(detail, 40))
	}
	pluginsdk.LogWarn("IYUU 种子判定失效，不再重试（可清空缓存重置）", map[string]any{"hash": nh, "detail": truncateForLog(detail, 120)})
}

func (r *v247Runtime) deferSeed(nh, reason, name string) {
	if nh == "" {
		return
	}
	r.p.mu.Lock()
	if r.p.permErrSet[nh] {
		r.p.mu.Unlock()
		return
	}
	if r.p.retryEntries == nil {
		r.p.retryEntries = map[string]retryEntry{}
	}
	prev := r.p.retryEntries[nh]
	tries := prev.Tries + 1
	r.p.mu.Unlock()
	if tries >= siteMissingMaxRetries {
		r.markSeedDead(nh, fmt.Sprintf("%s 取种失败：%s（第 %d/%d 次）", name, truncateForLog(reason, 80), tries, siteMissingMaxRetries))
		return
	}
	r.p.mu.Lock()
	r.p.retryEntries[nh] = retryEntry{Expire: 0, Tries: tries, Max: siteMissingMaxRetries, Last: float64(r.now().Unix())}
	trimRetryEntries(r.p.retryEntries, maxDoneSet)
	r.p.mu.Unlock()
	r.cached++
	pluginsdk.LogWarn("IYUU 取种失败，待退避复验", map[string]any{"site": name, "hash": nh, "tries": tries, "max": siteMissingMaxRetries})
}

func (r *v247Runtime) reasonBrief(text string) string {
	text = strings.TrimSpace(text)
	if m := reStatusColon.FindStringSubmatch(text); m != nil {
		return "HTTP " + m[1]
	}
	if m := reParenHTTP.FindStringSubmatch(text); m != nil {
		return "HTTP " + m[1]
	}
	if m := reHTTPCode.FindStringSubmatch(text); m != nil {
		return "HTTP " + m[1]
	}
	text = regexp.MustCompile(`「[^」]*」`).ReplaceAllString(text, "")
	text = regexp.MustCompile(`(?i)\b(?:text|application)/[a-z0-9.+-]+`).ReplaceAllString(text, "")
	text = strings.Join(strings.Fields(text), " ")
	rs := []rune(text)
	if len(rs) > 24 {
		text = string(rs[:24])
	}
	if text == "" {
		return "取种失败"
	}
	return text
}

func isTransientReason(text string) bool {
	if code := extractStatusFromAnyText(text); code >= 500 && code <= 599 {
		return true
	}
	for _, m := range []string{"无法打开链接", "未下载到种子数据", "候选种子与目标 info_hash 不一致", "拒绝添加任务", "站点限流", "触发站点流控"} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

func isTransportReason(text string) bool {
	low := strings.ToLower(text)
	for _, m := range []string{"timeout", "timed out", "deadline exceeded", "超时", "connection reset", "connection refused", "eof", "dial tcp", "no such host", "tls handshake", "网络不可达", "连接失败", "未获取到响应"} {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

func extractStatusFromAnyText(text string) int {
	if m := reStatusColon.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := reParenHTTP.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := reHTTPCode.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

func (r *v247Runtime) siteHealthy(ctx context.Context, domain string, hs *hostSiteInfo, lastStatus int, lastReason string) bool {
	if r.healthyProbed[domain] {
		return r.healthyCache[domain]
	}
	r.healthyProbed[domain] = true
	ok := false
	if r.in.host != nil && hs != nil && hs.ID > 0 {
		werr := r.p.waitHostSiteRate(ctx, hs)
		if werr == nil {
			fctx, cancel := hostCallDeadline(ctx, 25*time.Second)
			res, err := r.in.host.SiteFetch(fctx, pluginsdk.SiteFetchRequest{
				SiteID: hs.ID, Method: http.MethodGet, Target: pluginsdk.SiteFetchTargetWeb, URL: "/", TimeoutSeconds: 15,
			})
			fctxCancelDone(cancel)
			if err == nil && res != nil {
				ok = (res.StatusCode >= 200 && res.StatusCode < 300) || res.StatusCode == 500
			} else if err != nil && pluginsdk.IsRateLimited(err) {
				r.noteHostRateLimitedSafe(hs.ID)
			}
		}
	} else {
		// 未匹配宿主站点（本地 passkey/直连）：已收到非限流 HTTP 响应说明站点服务有应答。
		ok = lastStatus > 0 && lastStatus != 429 && lastStatus < 500
		if ok == false && lastStatus == 0 && !isTransportReason(lastReason) && strings.TrimSpace(lastReason) != "" {
			// 无 HTTP 状态且非明确网络错误时，保守交给内容错误复验规则而非直接判站点离线。
			ok = true
		}
	}
	r.healthyCache[domain] = ok
	return ok
}

func fctxCancelDone(cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
}

func (r *v247Runtime) noteHostRateLimitedSafe(siteID int64) {
	if r.in.host != nil {
		r.p.noteHostRateLimited(siteID, 0)
	}
}

func (r *v247Runtime) registerSeedFailure(ctx context.Context, nh, siteName, reason, domain string, hs *hostSiteInfo, dead bool, detail string, status int, siteBased bool) {
	r.fail++
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "未返回原因"
	}
	text := strings.TrimSpace(detail)
	if text == "" {
		text = reason
	} else if !strings.Contains(text, reason) {
		text = reason + " " + text
	}
	name := siteName
	if name == "" {
		name = "未知站点"
	}
	brief := r.reasonBrief(text)
	if _, ok := r.failureReasons[brief]; !ok {
		r.failureReasons[brief] = name
	}
	r.siteFailCounts[name]++
	if status == 0 {
		status = extractStatusFromAnyText(reason)
	}
	if dead {
		r.markSeedDead(nh, name+" "+brief)
		return
	}
	if siteBased && domain != "" {
		// 非纯 HTTP 应答类失败（连接失败/内容异常且无法确认站点存活）先验证站点可达性；
		// HTTP 404/410/401/403/429/5xx 本身已是站点在线应答的证据。
		siteResponded := (status == 404 || status == 410 || status == 401 || status == 403 || status == 429 || (status >= 500 && status <= 599) || (status >= 200 && status < 300))
		if !siteResponded {
			if !r.siteHealthy(ctx, domain, hs, status, text) {
				r.markSiteDown(domain, "server")
				r.skipRound(nh, reason, name, false)
				return
			}
		}
	}
	switch {
	case status == 404 || status == 410:
		r.deferSeed(nh, reason, name)
	case status == 429:
		r.skipRound(nh, reason, name, false)
	case status >= 500 && status <= 599:
		r.noteSiteFailure(domain, true)
		r.skipRound(nh, reason, name, false)
	case status == 401 || status == 403:
		r.skipRound(nh, reason, name, true)
		if domain != "" {
			r.markSiteDown(domain, "credential")
			r.credentialSites[name] = true
		}
	case isTransportReason(text):
		// 传输层失败可能是本地网络/代理抖动，只跳过本轮，不消耗种子复验次数。
		r.noteSiteFailure(domain, false)
		r.skipRound(nh, reason, name, false)
	case isTransientReason(text):
		r.skipRound(nh, reason, name, false)
	default:
		r.deferSeed(nh, reason, name)
	}
}

// ---------------- 预算与单站限频 ----------------

func pruneRateTimes(arr []int64, nowUnix int64) []int64 {
	kept := arr[:0]
	for _, ts := range arr {
		if nowUnix-ts < 86400 {
			kept = append(kept, ts)
		}
	}
	return kept
}

func (r *v247Runtime) initRateBudget(ctx context.Context) {
	r.rateRules, _ = parseSiteRequestLimitsV247(r.in.cfg.SiteRateLimit)
	r.rateTimes = map[string][]int64{}
	r.rateRun = map[string]int{}
	r.defaultRoundCnt = map[string]int{}
	if len(r.rateRules) > 0 && r.in.host != nil {
		saved := map[string][]int64{}
		if found, err := r.in.host.KVGet(ctx, kvRateKey, &saved); err == nil && found && saved != nil {
			r.rateTimes = saved
		}
	}
	now := time.Now().Unix()
	for k, arr := range r.rateTimes {
		if kept := pruneRateTimes(arr, now); len(kept) == 0 {
			delete(r.rateTimes, k)
		} else {
			r.rateTimes[k] = kept
		}
	}
}

func (r *v247Runtime) saveRateBudget(ctx context.Context) {
	if len(r.rateRules) == 0 || r.in.host == nil {
		return
	}
	_ = r.in.host.KVSet(context.WithoutCancel(ctx), kvRateKey, r.rateTimes)
}

func (r *v247Runtime) budgetKeyAndRule(hs *hostSiteInfo, domain string) (string, siteRateRule, bool) {
	key := domain
	if hs != nil && hs.ID > 0 {
		// 上游 __site_budget_status：键为本地 MP 站点 ID（Neo 对应宿主站点 ID），不是 IYUU sid。
		key = strconv.FormatInt(hs.ID, 10)
	}
	rule, ok := r.rateRules[key]
	if !ok {
		rule, ok = r.rateRules[siteDefaultRateLimitKey]
	}
	return key, rule, ok
}

func (r *v247Runtime) checkBudget(key string, rule siteRateRule) string {
	if rule.PerRun > 0 && r.rateRun[key] >= rule.PerRun {
		return "单站本轮取种上限"
	}
	now := time.Now()
	nowSec := now.Unix()
	arr := pruneRateTimes(r.rateTimes[key], nowSec)
	r.rateTimes[key] = arr
	if rule.Daily > 0 && len(arr) >= rule.Daily {
		return "单站滚动 24 小时取种上限"
	}
	if rule.Interval > 0 && len(arr) > 0 {
		last := time.Unix(arr[len(arr)-1], 0)
		if now.Before(last.Add(rule.Interval)) {
			return "单站取种间隔未到"
		}
	}
	return ""
}

func (r *v247Runtime) reserveBudget(key string, rule siteRateRule) error {
	if reason := r.checkBudget(key, rule); reason != "" {
		return fmt.Errorf("%w: %s", errSiteBudgetReached, reason)
	}
	now := time.Now()
	r.rateTimes[key] = append(r.rateTimes[key], now.Unix())
	r.rateRun[key]++
	return nil
}

func (r *v247Runtime) touchDefaultRoundLimit(domain string) bool {
	if domain == "" {
		return false
	}
	r.defaultRoundCnt[domain]++
	return r.defaultRoundCnt[domain] > legacySiteRoundLimit
}

// ---------------- 模板下载链接解析（__get_download_url） ----------------

type v247URLPlan struct {
	urls          []string
	useCookie     bool
	err           error
	credentialErr bool
	needCookie    bool
	rateLimited   bool
	retryAfter    time.Duration
	status        int
	// dead 表示详情页明确提示候选种子不存在/已删除（确定失效，非临时网络错误）。
	dead bool
	// apiExchanged 表示下载链接由 API 换票/令牌接口返回（如 M-Team genDlToken、download-link），
	// 宿主取种时优先只传 torrent_id 由宿主按其站点协议换票，避免相对链接被误拼到 Web 主域。
	apiExchanged bool
}

func placeholdersV247(text string) map[string]bool {
	out := map[string]bool{}
	for _, tok := range rePlaceholderV247.FindAllString(text, -1) {
		inner := strings.TrimSpace(strings.Trim(tok, "{}"))
		if inner == "" {
			inner = "id"
		}
		out[inner] = true
	}
	return out
}

func hasRemainingPlaceholders(s string) bool {
	return rePlaceholderV247.MatchString(s) || strings.Contains(s, "{")
}

func hasDownloadCredential(rawURL string) bool {
	return reCredParamURL.MatchString(rawURL)
}

func resolveAgainstBase(base, ref string) string {
	b, err1 := url.Parse(strings.TrimSpace(base))
	u, err2 := url.Parse(strings.TrimSpace(ref))
	if err1 != nil || b == nil || err2 != nil || u == nil {
		return ""
	}
	if b.Scheme != "http" && b.Scheme != "https" {
		return ""
	}
	out := b.ResolveReference(u)
	if (out.Scheme != "http" && out.Scheme != "https") || out.User != nil {
		return ""
	}
	return out.String()
}

func stripPasskeyUIDEmpty(raw string) string {
	s := stripEmptyQueryParams(raw, "passkey", "uid")
	s = strings.ReplaceAll(s, "?&", "?")
	return s
}

func hostSitePageBase(hs *hostSiteInfo, site iyuuSite) string {
	if hs != nil && strings.TrimSpace(hs.URL) != "" {
		return strings.TrimRight(strings.TrimSpace(hs.URL), "/")
	}
	return siteBaseURL(site)
}

func (r *v247Runtime) hasSiteCookie(hs *hostSiteInfo, ck string) bool {
	return (hs != nil && hs.HasCookie) || strings.TrimSpace(ck) != ""
}

func (r *v247Runtime) passkeyForSite(site iyuuSite, dom string) string {
	if pk := matchPasskey(dom, r.in.passkeys); pk != "" {
		return pk
	}
	if pk := matchPasskey(domainBodyV247(site.BaseURL), r.in.passkeys); pk != "" {
		return pk
	}
	// 上游 __get_passkey：仅从属于本站域名主体的 RSS URL 中提取 passkey（urldecode 最多 3 次）。
	domains := map[string]bool{}
	for _, d := range []string{site.BaseURL, site.Site} {
		if b := domainBodyV247(d); b != "" {
			domains[b] = true
		}
	}
	rss := strings.TrimSpace(site.RSS)
	for i := 0; i < 3; i++ {
		for _, m := range regexp.MustCompile(`https?://[^\s"'<>]+`).FindAllString(rss, -1) {
			u, err := url.Parse(m)
			if err != nil {
				continue
			}
			pk := u.Query().Get("passkey")
			if rePasskeyValue.MatchString(pk) && domains[domainBodyV247(u.Hostname())] {
				return pk
			}
		}
		dec, err := url.QueryUnescape(rss)
		if err != nil || dec == rss {
			break
		}
		rss = dec
	}
	return ""
}

func apiBaseCandidatesV247(hs *hostSiteInfo, site iyuuSite) []string {
	var raw []string
	siteBase := siteBaseURL(site)
	if hs != nil {
		if strings.TrimSpace(hs.URL) != "" {
			raw = append(raw, strings.TrimRight(hs.URL, "/"))
		}
	}
	raw = append(raw, siteBase)
	baseURL := strings.TrimSpace(site.BaseURL)
	if !strings.Contains(baseURL, "://") {
		scheme := "https"
		if h, explicit := site.parseHTTPS(); explicit && !h {
			scheme = "http"
		}
		raw = append(raw, scheme+"://"+strings.TrimRight(baseURL, "/"))
	} else {
		raw = append(raw, strings.TrimRight(baseURL, "/"))
	}
	registered := registeredDomainV247(siteBase)
	scheme := "https"
	for _, u := range raw {
		if strings.HasPrefix(u, "http://") {
			scheme = "http"
		}
	}
	// 上游 __api_base_candidates：IYUU 主机带 api. 等前缀而站点 URL 为注册域名时补前缀，再试注册域与 api. 子域。
	iyuuHost := strings.ToLower(normalizeSiteDomain(baseURL))
	iyuuReg := registeredDomainV247(baseURL)
	if strings.HasSuffix(iyuuHost, "."+iyuuReg) && iyuuHost != iyuuReg && registered != "" {
		prefix := strings.TrimSuffix(iyuuHost, "."+iyuuReg)
		labels := strings.Split(normalizeSiteDomain(siteBase), ".")
		for len(labels) > 1 && (labels[0] == "api" || labels[0] == "www") {
			labels = labels[1:]
		}
		if strings.Join(labels, ".") == registered {
			raw = append(raw, scheme+"://"+prefix+"."+registered)
		}
	}
	if registered != "" {
		raw = append(raw, "https://"+registered, "https://api."+registered)
	}
	uniq := []string{}
	seen := map[string]bool{}
	for _, b := range raw {
		b = strings.TrimRight(strings.TrimSpace(b), "/")
		if b == "" || seen[strings.ToLower(b)] {
			continue
		}
		seen[strings.ToLower(b)] = true
		uniq = append(uniq, b)
	}
	return uniq
}

func joinAPIBase(base, templatePath string) string {
	bp, err := url.Parse(base)
	pp, err2 := url.Parse(templatePath)
	if err != nil || bp == nil || err2 != nil || pp == nil {
		return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(templatePath, "/")
	}
	// 与上游 f"{api_base}/{path.lstrip('/')}" 一致：以 api_base 为前缀拼接，而不是 urljoin 根覆盖。
	p := strings.TrimLeft(pp.Path, "/")
	b := strings.TrimRight(bp.Path, "/")
	bp.Path = b + "/" + p
	bp.RawQuery = pp.RawQuery
	return bp.String()
}

func relativeToSiteAPI(hs *hostSiteInfo, rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil || u.Host == "" {
		if err == nil && strings.HasPrefix(strings.TrimSpace(rawURL), "/") {
			return rawURL, true
		}
		return "", false
	}
	base := ""
	if hs != nil {
		base = hs.URL
		if base == "" {
			base = hs.Domain
		}
	}
	bHost := normalizeSiteDomain(base)
	h := strings.ToLower(u.Hostname())
	if bHost != "" && (h == bHost || strings.HasSuffix(h, "."+bHost)) {
		return u.RequestURI(), true
	}
	// API 子域（api. 前缀）与网页主域不同，宿主 SiteFetch TargetAPI 会基于可信 APIURL 基址拼接路径。
	if strings.HasPrefix(h, "api.") || h == bHost {
		return u.RequestURI(), true
	}
	return "", false
}

func (r *v247Runtime) apiPostJSON(ctx context.Context, hs *hostSiteInfo, site iyuuSite, apiBase, relPath string, body any, bearer string, useAPIKey bool) ([]byte, int, error) {
	payload := []byte("{}")
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		payload = b
	}
	var lastErr error
	lastStatus := 0
	// 宿主代发优先（API Key/Token 不离开宿主），仅当目标可表示为宿主 API 相对路径时。
	if r.in.host != nil && hs != nil && hs.HasAPIKey && (hs.SupportsAPI || !r.p.hostFeature(pluginsdk.HostFeatureSiteFetchAPI)) {
		rel, ok := relativeToSiteAPI(hs, joinAPIBase(apiBase, relPath))
		if ok && apiBase == firstNonEmpty(apiBasesCached(r, hs, site), apiBase) || ok {
			if werr := r.p.waitHostSiteRate(ctx, hs); werr != nil {
				return nil, 0, werr
			}
			fctx, cancel := hostCallDeadline(ctx, 45*time.Second)
			res, err := r.in.host.SiteFetch(fctx, pluginsdk.SiteFetchRequest{
				SiteID: hs.ID, Method: http.MethodPost, Target: pluginsdk.SiteFetchTargetAPI,
				URL: rel, Headers: map[string]string{"Content-Type": "application/json", "Accept": "application/json"},
				Body: string(payload), TimeoutSeconds: 30,
			})
			fctxCancelDone(cancel)
			if err != nil {
				if pluginsdk.IsRateLimited(err) {
					r.p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
					return nil, 429, fmt.Errorf("%w: %v", errSiteHTTP429, err)
				}
				lastErr = err
			} else if res != nil {
				lastStatus = res.StatusCode
				if res.StatusCode == 429 {
					return nil, 429, fmt.Errorf("%w: HTTP 429", errSiteHTTP429)
				}
				if res.StatusCode >= 200 && res.StatusCode < 300 {
					b, rerr := res.RawBody()
					if rerr == nil {
						return b, res.StatusCode, nil
					}
					lastErr = rerr
				} else {
					b, _ := res.RawBody()
					lastErr = fmt.Errorf("下载链接接口 HTTP %d: %s", res.StatusCode, truncateForLog(string(b), 120))
				}
			}
		}
	}
	// 插件本地凭据直连（IYUU 元数据或旧配置提供 apikey/token 时）。
	key := strings.TrimSpace(bearer)
	if useAPIKey {
		key = strings.TrimSpace(site.APIKey)
	}
	if key == "" {
		if lastErr != nil {
			return nil, lastStatus, lastErr
		}
		return nil, 0, errors.New("站点存取令牌未配置")
	}
	fullURL := joinAPIBase(apiBase, relPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if useAPIKey {
		req.Header.Set("x-api-key", key)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	cli := r.in.cli
	if cli == nil {
		cli = &http.Client{Timeout: 30 * time.Second}
	}
	apiCli := *cli
	apiCli.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := apiCli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == 429 {
		ra := retryAfterFromHeader(resp.Header.Get("Retry-After"))
		if ra > 0 {
			r.markRateLimited(normalizeSiteDomain(fullURL), "", ra)
		}
		return nil, 429, fmt.Errorf("%w: HTTP 429", errSiteHTTP429)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("下载链接接口 HTTP %d: %s", resp.StatusCode, truncateForLog(string(raw), 120))
	}
	return raw, resp.StatusCode, nil
}

func apiBasesCached(_ *v247Runtime, _ *hostSiteInfo, _ iyuuSite) string { return "" }
func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func retryAfterFromHeader(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if n, err := strconv.Atoi(val); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(val); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func siteKeyForCache(hs *hostSiteInfo, site iyuuSite) string {
	if hs != nil && hs.Domain != "" {
		return hs.Domain
	}
	return site.BaseURL
}

func (r *v247Runtime) getTokenEnclosure(ctx context.Context, hs *hostSiteInfo, site iyuuSite, pathTpl, tid, iyuuHostBase string) (string, error) {
	accessToken := firstNonEmpty(site.APIKey, site.Token)
	if strings.TrimSpace(accessToken) == "" && (hs == nil || !hs.HasAPIKey) {
		return "", errors.New("站点存取令牌未配置")
	}
	cacheKey := siteKeyForCache(hs, site)
	known := r.apiBases[cacheKey]
	if known.bad {
		return "", errors.New("本次任务内该站点 API 端点已确认不可用")
	}
	var candidates []string
	if known.base != "" {
		candidates = append(candidates, known.base)
	}
	candidates = append(candidates, apiBaseCandidatesV247(hs, site)...)
	if iyuuHostBase != "" {
		candidates = append(candidates, iyuuHostBase)
	}
	seen := map[string]bool{}
	for _, b := range candidates {
		b = strings.TrimRight(b, "/")
		if b == "" || seen[strings.ToLower(b)] {
			continue
		}
		seen[strings.ToLower(b)] = true
		path := strings.ReplaceAll(pathTpl, "{}", tid)
		if u, err := url.Parse(b); err == nil && u.Scheme != "" {
			path = strings.TrimLeft(path, "/")
		}
		raw, status, err := r.apiPostJSON(ctx, hs, site, b, path, map[string]any{}, accessToken, false)
		if err != nil {
			if errors.Is(err, errSiteHTTP429) || status == 429 {
				return "", errSiteHTTP429
			}
			continue
		}
		var payload struct {
			Code any    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			continue
		}
		if strings.TrimSpace(payload.Data.URL) != "" {
			r.apiBases[cacheKey] = apiBaseEntry{base: b}
			return payload.Data.URL, nil
		}
		if codeNum := int(anyToFloat(payload.Code)); codeNum == 401 || codeNum == 403 || status == 401 || status == 403 {
			return "", fmt.Errorf("站点存取令牌权限不足 code=%d", codeNum)
		}
	}
	r.apiBases[cacheKey] = apiBaseEntry{bad: true}
	return "", errors.New("下载链接接口未返回有效 url")
}

func (r *v247Runtime) getAPIEnclosure(ctx context.Context, hs *hostSiteInfo, site iyuuSite, pathTpl, tid string) (string, error) {
	if strings.TrimSpace(site.APIKey) == "" && (hs == nil || !hs.HasAPIKey) {
		return "", errors.New("站点的apikey未配置")
	}
	cacheKey := siteKeyForCache(hs, site)
	known := r.apiBases[cacheKey]
	if known.bad {
		return "", errors.New("本次任务内该站点 API 端点已确认不可用")
	}
	var candidates []string
	if known.base != "" {
		candidates = append(candidates, known.base)
	}
	candidates = append(candidates, apiBaseCandidatesV247(hs, site)...)
	seen := map[string]bool{}
	for _, b := range candidates {
		b = strings.TrimRight(b, "/")
		if b == "" || seen[strings.ToLower(b)] {
			continue
		}
		seen[strings.ToLower(b)] = true
		rel := pathTpl
		sep := "?"
		if strings.Contains(rel, "?") {
			sep = "&"
		}
		rel += sep + "id=" + url.QueryEscape(tid)
		raw, status, err := r.apiPostJSON(ctx, hs, site, b, rel, map[string]any{}, "", true)
		if err != nil {
			if errors.Is(err, errSiteHTTP429) || status == 429 {
				return "", errSiteHTTP429
			}
			continue
		}
		var payload struct {
			Code any             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			continue
		}
		var u string
		if err := json.Unmarshal(payload.Data, &u); err == nil && strings.TrimSpace(u) != "" {
			r.apiBases[cacheKey] = apiBaseEntry{base: b}
			return u, nil
		}
		if codeNum := int(anyToFloat(payload.Code)); codeNum == 401 || codeNum == 403 {
			return "", errors.New("站点的apikey无效或权限不足")
		}
	}
	r.apiBases[cacheKey] = apiBaseEntry{bad: true}
	return "", errors.New("获取种子下载链接接口未返回地址")
}

func (r *v247Runtime) getRSSKey(ctx context.Context, hs *hostSiteInfo, site iyuuSite, ck string) (string, error) {
	rss := site.RSS
	for _, re := range []*regexp.Regexp{reMonikaRSS, reRSSKeyURL} {
		if m := re.FindStringSubmatch(rss); len(m) > 1 {
			return m[1], nil
		}
	}
	domain := normalizeSiteDomain(site.BaseURL)
	if v, ok := r.rssKeys[domain]; ok && v != "" {
		return v, nil
	}
	base := hostSitePageBase(hs, site)
	if base == "" {
		return "", nil
	}
	html, err := r.p.fetchPageHTML(ctx, r.in.cli, r.in.host, hs, strings.TrimRight(base, "/")+"/", ck)
	if err != nil {
		if isRateLimitErr(err) {
			return "", errSiteHTTP429
		}
		return "", err
	}
	for _, re := range []*regexp.Regexp{reMonikaRSS, reRSSKeyURL, reDownloadDotKey} {
		if m := re.FindStringSubmatch(string(html)); len(m) > 1 {
			r.rssKeys[domain] = m[1]
			return m[1], nil
		}
	}
	return "", nil
}

func (r *v247Runtime) getDownhashURL(ctx context.Context, hs *hostSiteInfo, site iyuuSite, template, tid, targetHash, srcName string) (string, string) {
	if strings.TrimSpace(site.APIKey) == "" && (hs == nil || !hs.HasAPIKey) {
		return "", "站点apikey未配置"
	}
	siteURL := hostSitePageBase(hs, site)
	if siteURL == "" {
		return "", "站点地址未配置"
	}
	keyword := strings.TrimSpace(srcName)
	if keyword == "" {
		return "", "无可用种子名称"
	}
	kws := []string{keyword, firstRunes(keyword, 40), firstRunes(keyword, 24)}
	if parts := regexp.MustCompile(`[.\s\[]`).Split(keyword, -1); len(parts) > 0 {
		kws = append(kws, parts[0])
	}
	seenKW := map[string]bool{}
	for _, kw := range kws {
		if len([]rune(kw)) < 4 || seenKW[kw] {
			continue
		}
		seenKW[kw] = true
		body := map[string]any{"keyword": kw, "page_number": 0, "page_size": 50, "visible": 1}
		var raw []byte
		var err error
		gotHost := false
		if r.in.host != nil && hs != nil && hs.HasAPIKey && (hs.SupportsAPI || !r.p.hostFeature(pluginsdk.HostFeatureSiteFetchAPI)) {
			rawBody, _ := json.Marshal(body)
			if werr := r.p.waitHostSiteRate(ctx, hs); werr == nil {
				fctx, cancel := hostCallDeadline(ctx, 45*time.Second)
				res, ferr := r.in.host.SiteFetch(fctx, pluginsdk.SiteFetchRequest{
					SiteID: hs.ID, Method: http.MethodPost, Target: pluginsdk.SiteFetchTargetAPI,
					URL: "/api/v1/torrent/search", Headers: map[string]string{"Content-Type": "application/json", "Accept": "application/json"},
					Body: string(rawBody), TimeoutSeconds: 30,
				})
				fctxCancelDone(cancel)
				if ferr == nil && res != nil && res.StatusCode == 200 {
					raw, _ = res.RawBody()
					gotHost = true
				} else if ferr != nil && pluginsdk.IsRateLimited(ferr) {
					return "", "下载凭证接口限流"
				}
			}
		}
		if !gotHost && strings.TrimSpace(site.APIKey) != "" {
			b, _ := json.Marshal(body)
			full := strings.TrimRight(siteURL, "/") + "/api/v1/torrent/search"
			req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, full, bytes.NewReader(b))
			if rerr != nil {
				continue
			}
			req.Header.Set("x-api-key", strings.TrimSpace(site.APIKey))
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Content-Type", "application/json")
			apiCli := *r.in.cli
			apiCli.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
			resp, derr := apiCli.Do(req)
			if derr != nil {
				return "", "下载凭证接口无响应"
			}
			raw, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			if resp.StatusCode == 429 {
				return "", "下载凭证接口限流"
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return "", fmt.Sprintf("下载凭证接口 HTTP %d", resp.StatusCode)
			}
		}
		var parsed struct {
			Data []struct {
				ID       any    `json:"id"`
				InfoHash string `json:"info_hash"`
				Downhash string `json:"downhash"`
			} `json:"data"`
		}
		if err = json.Unmarshal(raw, &parsed); err != nil {
			return "", "下载凭证接口响应异常"
		}
		pickedIdx := -1
		fallbackIdx := -1
		for i, item := range parsed.Data {
			if strings.TrimSpace(item.Downhash) == "" {
				continue
			}
			if strings.ToLower(item.InfoHash) == strings.ToLower(targetHash) {
				pickedIdx = i
				break
			}
			if tid != "" && anyToString(item.ID) == tid && fallbackIdx < 0 {
				fallbackIdx = i
			}
		}
		if pickedIdx < 0 {
			pickedIdx = fallbackIdx
		}
		if pickedIdx < 0 {
			continue
		}
		item := parsed.Data[pickedIdx]
		u := strings.ReplaceAll(template, "id={}", "id={id}")
		u = strings.ReplaceAll(u, "{id}", anyToString(item.ID))
		u = strings.ReplaceAll(u, "{hash}", item.Downhash)
		u = strings.ReplaceAll(u, "{downHash}", item.Downhash)
		u = strings.ReplaceAll(u, "{uid}", "")
		u = strings.ReplaceAll(u, "{passkey}", "")
		u = stripPasskeyUIDEmpty(u)
		u = regexp.MustCompile(`(?i)([?&])hash=`).ReplaceAllString(u, `${1}downhash=`)
		u = regexp.MustCompile(`(?i)[&?](?:uid|passkey)=`).ReplaceAllString(u, "")
		if strings.Contains(u, "{") {
			return "", "下载模板存在未支持的占位符"
		}
		return resolveAgainstBase(siteURL, u), ""
	}
	return "", "站点上未搜到该种子"
}

func firstRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) > n {
		return string(rs[:n])
	}
	return s
}

func isRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, errSiteHTTP429) || pluginsdk.IsRateLimited(err) || extractStatusFromAnyText(err.Error()) == 429 || strings.Contains(err.Error(), "HTTP 429")
}

func isMagnetBody(raw []byte) bool {
	return bytes.HasPrefix(bytes.ToLower(bytes.TrimSpace(raw)), []byte("magnet:"))
}

func isLoginHTML(raw []byte) bool {
	low := bytes.ToLower(raw)
	if !bytes.Contains(low, []byte("type=\"password\"")) && !bytes.Contains(low, []byte("type='password'")) && !bytes.Contains(low, []byte("type=password")) {
		return false
	}
	for _, marker := range []string{"logout", "usercp", "myitem", "user-info-side"} {
		if bytes.Contains(low, []byte(marker)) {
			return false
		}
	}
	return true
}

func isDetailDownloadCandidate(u, siteURL string) bool {
	u = strings.TrimSpace(u)
	if u == "" || strings.HasPrefix(strings.ToLower(u), "javascript:") || strings.HasPrefix(u, "#") || strings.HasPrefix(strings.ToLower(u), "mailto:") {
		return false
	}
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") {
		return false
	}
	su, _ := url.Parse(siteURL)
	if su != nil && su.Hostname() != "" {
		h, sh := strings.ToLower(pu.Hostname()), strings.ToLower(su.Hostname())
		if !(h == sh || strings.HasSuffix(h, "."+sh) || strings.HasSuffix(sh, "."+h)) {
			return false
		}
	}
	return !reStaticExtURL.MatchString(pu.Path)
}

func (r *v247Runtime) detailsPageURL(hs *hostSiteInfo, site iyuuSite, tid string) string {
	base := hostSitePageBase(hs, site)
	tpl := strings.TrimSpace(site.DetailsPage)
	if tpl == "" {
		tpl = "details.php?id={id}&hit=1"
	}
	u := strings.ReplaceAll(tpl, "id={}", "id={id}")
	u = strings.ReplaceAll(u, "{}", tid)
	u = strings.ReplaceAll(u, "{id}", tid)
	if strings.Contains(u, "{") {
		u = "details.php?id=" + url.QueryEscape(tid) + "&hit=1"
	}
	return resolveAgainstBase(base, u)
}

// detailUnavailableError 表示详情页明确提示候选种子不存在/已删除（确定性失效）。
type detailUnavailableError struct{ reason string }

func (e *detailUnavailableError) Error() string { return e.reason }

func isDetailUnavailableError(err error) bool {
	var d *detailUnavailableError
	return errors.As(err, &d)
}

// detailPageUnavailableReason 识别“详情页存在但页面本身是错误/种子不存在提示”的情况。
// 典型场景：IYUU 候选 torrent_id 已失效（如观众/家园），详情页返回 200 的 NexusPHP 错误页，
// 没有任何下载链接；返回非空原因让失败记录可读，避免笼统显示「未获取到取种链接」。
func detailPageUnavailableReason(html []byte) string {
	low := strings.ToLower(string(html))
	if i := strings.Index(low, "<title"); i >= 0 {
		if j := strings.Index(low[i:], ">"); j >= 0 {
			rest := low[i+j+1:]
			if k := strings.Index(rest, "</title>"); k >= 0 {
				title := strings.TrimSpace(rest[:k])
				if strings.Contains(title, "错误") || strings.Contains(title, "error") || strings.Contains(title, "404") || strings.Contains(title, "不存在") {
					return "候选种子详情页错误（种子可能不存在或已删除）"
				}
			}
		}
	}
	for _, kw := range []string{"种子不存在", "该种子不存在", "种子已被删除", "未找到该种子", "没有找到该种子", "您访问的页面不存在"} {
		if strings.Contains(low, kw) {
			return "候选种子详情页提示：" + kw
		}
	}
	return ""
}

func (r *v247Runtime) detailPageCandidates(ctx context.Context, hs *hostSiteInfo, site iyuuSite, tid, ck string) ([]string, error) {
	base := hostSitePageBase(hs, site)
	if base == "" {
		return nil, errors.New("站点未配置地址，无法抓取详情页")
	}
	pageURL := r.detailsPageURL(hs, site, tid)
	html, err := r.p.fetchPageHTML(ctx, r.in.cli, r.in.host, hs, pageURL, ck)
	if err != nil {
		if isRateLimitErr(err) {
			return nil, errSiteHTTP429
		}
		return nil, err
	}
	var candidates []string
	seen := map[string]bool{}
	add := func(raw string) {
		full := resolveAgainstBase(base, raw)
		if full != "" && !seen[full] && isDetailDownloadCandidate(full, base) {
			seen[full] = true
			candidates = append(candidates, full)
		}
	}
	for _, l := range extractFormActions(html) {
		if strings.Contains(l, "download.php?id=") {
			add(l)
		}
	}
	anchors := extractAnchorLinks(html)
	for _, l := range anchors {
		if strings.Contains(l, "download.php?hash=") {
			add(l)
		}
	}
	for _, l := range anchors {
		if strings.Contains(l, "download.php?id=") {
			add(l)
		}
	}
	for _, l := range extractIndexDLLinks(html) {
		add(l)
	}
	if len(candidates) == 0 {
		if reason := detailPageUnavailableReason(html); reason != "" {
			return nil, &detailUnavailableError{reason: reason}
		}
	}
	// 稳定排序：带下载凭证的链接优先，交给 info_hash 校验。
	sort.SliceStable(candidates, func(i, j int) bool {
		ci, cj := hasDownloadCredential(candidates[i]), hasDownloadCredential(candidates[j])
		return ci && !cj
	})
	if len(candidates) > pageCandidateLimitV247 {
		candidates = candidates[:pageCandidateLimitV247]
	}
	return candidates, nil
}

func (r *v247Runtime) resolveDownloadPlan(ctx context.Context, hs *hostSiteInfo, site iyuuSite, cand torrentCandidate, tid, targetHash, srcName, dom, ck string, localOnly bool) v247URLPlan {
	template := strings.TrimSpace(site.DownloadPage)
	baseSite := hostSitePageBase(hs, site)
	if template == "" {
		return v247URLPlan{err: errors.New("未获取到站点的下载地址模板"), credentialErr: true, useCookie: true}
	}
	ph := placeholdersV247(template)
	fill := func(values map[string]string) (string, map[string]bool) {
		u := strings.ReplaceAll(template, "id={}", "id={id}")
		u = strings.ReplaceAll(u, "/{torrent_key}", "")
		if id := values["id"]; id != "" {
			u = strings.ReplaceAll(u, "{}", id)
		}
		for _, k := range []string{"id", "uid", "passkey", "hash", "downHash", "rsskey"} {
			u = strings.ReplaceAll(u, "{"+k+"}", values[k])
		}
		return u, placeholdersV247(u)
	}
	loginOnlyBlocked := func(u string) bool {
		if r.hasSiteCookie(hs, ck) {
			return false
		}
		if u != "" && hasDownloadCredential(u) {
			return false
		}
		return true
	}
	pageFallback := func() v247URLPlan {
		if localOnly {
			return v247URLPlan{}
		}
		if loginOnlyBlocked("") && !r.p.hostTorrentFetchCapable(r.in.host, hs) {
			return v247URLPlan{err: errors.New("站点Cookie未配置"), credentialErr: true, needCookie: true, useCookie: true}
		}
		urls, err := r.detailPageCandidates(ctx, hs, site, tid, ck)
		if err != nil {
			if errors.Is(err, errSiteHTTP429) {
				return v247URLPlan{rateLimited: true, err: err}
			}
			return v247URLPlan{err: err, useCookie: true, dead: isDetailUnavailableError(err)}
		}
		return v247URLPlan{urls: urls, useCookie: true}
	}
	iyuuHostBase := ""
	if strings.TrimSpace(site.BaseURL) != "" {
		iyuuHostBase = siteBaseURL(site)
	}

	switch {
	case strings.Contains(template, "download-link"):
		if localOnly {
			return v247URLPlan{}
		}
		u, err := r.getTokenEnclosure(ctx, hs, site, template, tid, iyuuHostBase)
		if err != nil {
			if errors.Is(err, errSiteHTTP429) {
				return v247URLPlan{rateLimited: true, err: err}
			}
			isCred := strings.Contains(err.Error(), "未配置") || strings.Contains(err.Error(), "权限不足") || strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "403")
			return v247URLPlan{err: err, credentialErr: isCred, useCookie: true, status: extractStatusFromAnyText(err.Error())}
		}
		return v247URLPlan{urls: []string{u}, useCookie: true, apiExchanged: true}
	case len(ph) == 0:
		if localOnly {
			return v247URLPlan{}
		}
		u, err := r.getAPIEnclosure(ctx, hs, site, template, tid)
		if err != nil {
			if errors.Is(err, errSiteHTTP429) {
				return v247URLPlan{rateLimited: true, err: err}
			}
			isCred := strings.Contains(err.Error(), "apikey") || strings.Contains(err.Error(), "权限")
			return v247URLPlan{err: err, credentialErr: isCred, useCookie: true, status: extractStatusFromAnyText(err.Error())}
		}
		return v247URLPlan{urls: []string{u}, useCookie: true, apiExchanged: true}
	case ph["rsskey"]:
		rsskey, err := r.getRSSKey(ctx, hs, site, ck)
		if err != nil && errors.Is(err, errSiteHTTP429) {
			return v247URLPlan{rateLimited: true, err: err}
		}
		if rsskey == "" {
			return pageFallback()
		}
		u, rest := fill(map[string]string{"id": tid, "rsskey": rsskey})
		if len(rest) > 0 {
			return pageFallback()
		}
		return v247URLPlan{urls: []string{resolveAgainstBase(baseSite, u)}, useCookie: true}
	case ph["hash"] || ph["downHash"]:
		if localOnly || !ph["id"] {
			return pageFallback()
		}
		u, note := r.getDownhashURL(ctx, hs, site, template, tid, targetHash, srcName)
		if u != "" {
			return v247URLPlan{urls: []string{u}, useCookie: false}
		}
		if note == "下载凭证接口限流" {
			return v247URLPlan{rateLimited: true, err: errors.New(note)}
		}
		if ph["uid"] {
			uid := strings.TrimSpace(site.UID)
			du, rest := fill(map[string]string{"id": tid, "uid": uid, "hash": "", "downHash": ""})
			du = regexp.MustCompile(`(?i)([?&])(?:downHash|hash)=`).ReplaceAllString(du, `${1}__empty=`)
			du = stripPasskeyUIDEmpty(du)
			du = stripEmptyQueryParams(du, "__empty")
			if len(rest) == 0 && !(loginOnlyBlocked(du) && !r.p.hostTorrentFetchCapable(r.in.host, hs)) {
				return v247URLPlan{urls: []string{resolveAgainstBase(baseSite+"/", du)}, useCookie: true}
			}
		}
		return pageFallback()
	case ph["sign"] || ph["cuhash"] || ph["authkey"] || ph["torrent_pass"]:
		return pageFallback()
	case ph["passkey"] && !strings.Contains(strings.ToLower(template), "download"):
		pk := r.passkeyForSite(site, dom)
		u, rest := fill(map[string]string{"id": tid, "passkey": pk})
		if len(rest) > 0 || (pk == "" && !r.p.hostTorrentFetchCapable(r.in.host, hs)) {
			return pageFallback()
		}
		return v247URLPlan{urls: []string{resolveAgainstBase(baseSite, u)}, useCookie: true}
	default:
		u, rest := fill(map[string]string{"id": tid, "uid": site.UID, "passkey": r.passkeyForSite(site, dom)})
		if len(rest) > 0 || hasRemainingPlaceholders(u) {
			return pageFallback()
		}
		u = stripPasskeyUIDEmpty(u)
		full := resolveAgainstBase(baseSite, u)
		if loginOnlyBlocked(full) && !r.p.hostTorrentFetchCapable(r.in.host, hs) {
			return v247URLPlan{err: errors.New("站点Cookie未配置"), credentialErr: true, needCookie: true, useCookie: true}
		}
		return v247URLPlan{urls: []string{full}, useCookie: true}
	}
}

// ---------------- 候选种子抓取（429 立即中止、多候选精确优先与回退） ----------------

type v247FetchResult struct {
	content   []byte
	actualV1  string
	actualV2  string
	fallback  bool
	magnet    bool
	reason    string
	status    int
	rateLimit bool
	budgetHit bool
}

func (r *v247Runtime) fetchOneURL(ctx context.Context, dlURL string, useCookie bool, tid string, hs *hostSiteInfo, site iyuuSite, ck string, preferTorrentIDOnly bool, beforeHTTP func() error) ([]byte, int, error) {
	hasInlineAuth := hasDownloadCredential(dlURL) || reCredParamName.MatchString(dlURL) || strings.Contains(strings.ToLower(dlURL), "rsskey=")
	canHostTorrent := r.p.hostTorrentFetchCapable(r.in.host, hs)
	canSiteFetch := r.in.host != nil && hs != nil && hs.HasCookie && useCookie

	ckToUse := ""
	if useCookie && ck != "" {
		allowedDom := normalizeSiteDomain(site.BaseURL)
		if hs != nil && hs.Domain != "" {
			allowedDom = hs.Domain
		}
		if urlHostMatchesDomain(dlURL, allowedDom) {
			ckToUse = ck
		}
	}

	var lastErr error
	var lastStatus int
	tryDirect := func(cookie string) ([]byte, int, bool) {
		if strings.TrimSpace(dlURL) == "" {
			return nil, 0, false
		}
		if beforeHTTP != nil {
			if berr := beforeHTTP(); berr != nil {
				lastErr = berr
				lastStatus = 0
				return nil, 0, true // 预算错误不再继续其它出站通道
			}
		}
		if werr := r.p.waitHostSiteRate(ctx, hs); werr != nil {
			lastErr = werr
			return nil, 0, false
		}
		b, code, err := fetchTorrentDirect(ctx, r.in.cli, dlURL, cookie)
		if code != 0 {
			lastStatus = code
		}
		if err != nil {
			lastErr = err
			return nil, lastStatus, false
		}
		if code == 429 {
			lastErr = errSiteHTTP429
			return nil, 429, false
		}
		return b, code, true
	}
	tryHostTorrent := func() ([]byte, int, bool) {
		if !canHostTorrent {
			return nil, 0, false
		}
		if specialSiteKind(site) == "mteam" && hs != nil && !hs.HasAPIKey && strings.TrimSpace(site.APIKey) == "" && strings.TrimSpace(dlURL) == "" {
			return nil, 0, false
		}
		baseReq := pluginsdk.SiteFetchTorrentRequest{SiteID: hs.ID, TimeoutSeconds: 60}
		if validSiteTorrentID(tid) {
			baseReq.TorrentID = strings.TrimSpace(tid)
		}
		dlArg := hostTorrentDownloadURLArg(dlURL, hs, hostSitePageBase(hs, site), specialSiteKind(site), tid)
		var reqs []pluginsdk.SiteFetchTorrentRequest
		if preferTorrentIDOnly && strings.TrimSpace(baseReq.TorrentID) != "" {
			// API 换票所得链接优先只传 torrent_id：由宿主按其站点协议（如 MTorrent/Piggo 换票）
			// 或通用模板重新构造下载地址，避免把 API/CDN 链接相对化后误拼到 Web 主域。
			reqs = append(reqs, baseReq)
			if dlArg != "" {
				fallback := baseReq
				fallback.DownloadURL = dlArg
				reqs = append(reqs, fallback)
			}
		} else {
			req := baseReq
			if dlArg != "" {
				req.DownloadURL = dlArg
			}
			if req.TorrentID == "" && req.DownloadURL == "" {
				return nil, 0, false
			}
			reqs = append(reqs, req)
		}
		for _, req := range reqs {
			if beforeHTTP != nil {
				if berr := beforeHTTP(); berr != nil {
					lastErr = berr
					lastStatus = 0
					return nil, 0, true
				}
			}
			if werr := r.p.waitHostSiteRate(ctx, hs); werr != nil {
				lastErr = werr
				return nil, 0, false
			}
			fctx, cancel := hostCallDeadline(ctx, 75*time.Second)
			res, err := r.in.host.FetchSiteTorrent(fctx, req)
			fctxCancelDone(cancel)
			if err != nil {
				if pluginsdk.IsRateLimited(err) {
					r.p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
					lastErr = errSiteHTTP429
					return nil, 429, false
				}
				st := extractStatusFromAnyText(err.Error())
				if st != 0 {
					lastStatus = st
				}
				lastErr = err
				continue
			}
			if res == nil {
				lastErr = errors.New("宿主未返回种子取种响应")
				continue
			}
			if res.StatusCode == 429 {
				lastErr = errSiteHTTP429
				return nil, 429, false
			}
			if len(res.Data) == 0 || len(res.Data) > maxTorrentBytes {
				lastStatus = statusTorrentTooLarge
				lastErr = errors.New("种子文件超过大小上限")
				continue
			}
			st := res.StatusCode
			if st == 0 {
				st = 200
			}
			return res.Data, st, true
		}
		return nil, lastStatus, false
	}
	tryHostWeb := func() ([]byte, int, bool) {
		if !canSiteFetch || strings.TrimSpace(dlURL) == "" {
			return nil, 0, false
		}
		if beforeHTTP != nil {
			if berr := beforeHTTP(); berr != nil {
				lastErr = berr
				lastStatus = 0
				return nil, 0, true
			}
		}
		if werr := r.p.waitHostSiteRate(ctx, hs); werr != nil {
			lastErr = werr
			return nil, 0, false
		}
		fctx, cancel := hostCallDeadline(ctx, 45*time.Second)
		res, err := r.in.host.SiteFetch(fctx, pluginsdk.SiteFetchRequest{
			SiteID: hs.ID, Method: http.MethodGet, Target: pluginsdk.SiteFetchTargetWeb,
			URL: siteFetchRelativeURL(dlURL), TimeoutSeconds: 30,
		})
		fctxCancelDone(cancel)
		if err != nil {
			if pluginsdk.IsRateLimited(err) {
				r.p.noteHostRateLimited(hs.ID, pluginsdk.RateLimitRetryAfter(err))
				lastErr = errSiteHTTP429
				return nil, 429, false
			}
			st := extractStatusFromAnyText(err.Error())
			if st != 0 {
				lastStatus = st
			}
			lastErr = err
			return nil, lastStatus, false
		}
		if res == nil {
			lastErr = errors.New("宿主未返回种子下载响应")
			return nil, 0, false
		}
		lastStatus = res.StatusCode
		if res.StatusCode == 429 {
			lastErr = errSiteHTTP429
			return nil, 429, false
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			lastErr = fmt.Errorf("宿主代发种子下载返回 HTTP %d", res.StatusCode)
			return nil, lastStatus, false
		}
		b, rerr := res.RawBody()
		if rerr != nil || len(b) == 0 || len(b) > maxTorrentBytes {
			lastErr = errors.New("宿主返回内容为空或超过上限")
			return nil, lastStatus, false
		}
		return b, res.StatusCode, true
	}

	budgetStop := func() bool { return errors.Is(lastErr, errSiteBudgetReached) }
	type channel struct {
		name string
		fn   func() ([]byte, int, bool)
	}
	var chans []channel
	if specialSiteKind(site) == "mteam" && canHostTorrent && validSiteTorrentID(tid) {
		// M-Team 换票下载会跨站 302 到独立 CDN，直连会拒绝跨站重定向；
		// 优先交由宿主 MTorrent 分支取种（其重定向策略允许跨站且自动剥离鉴权头）。
		chans = []channel{
			{"hostTorrent", tryHostTorrent},
			{"hostWeb", tryHostWeb},
			{"direct", func() ([]byte, int, bool) { return tryDirect(ckToUse) }},
		}
	} else if hasInlineAuth || !useCookie {
		chans = []channel{
			{"direct", func() ([]byte, int, bool) { return tryDirect(ckToUse) }},
			{"hostTorrent", tryHostTorrent},
			{"hostWeb", tryHostWeb},
		}
	} else {
		chans = []channel{
			{"hostTorrent", tryHostTorrent},
			{"hostWeb", tryHostWeb},
			{"direct", func() ([]byte, int, bool) { return tryDirect(ckToUse) }},
		}
	}
	for _, ch := range chans {
		b, st, ok := ch.fn()
		if ok {
			return b, st, nil
		}
		if lastStatus == 429 || errors.Is(lastErr, errSiteHTTP429) {
			return nil, 429, errSiteHTTP429
		}
		if budgetStop() {
			return nil, 0, lastErr
		}
	}
	if lastErr == nil {
		lastErr = errors.New("未返回原因")
	}
	return nil, lastStatus, lastErr
}

func (r *v247Runtime) fetchCandidateTorrent(ctx context.Context, plan v247URLPlan, tid, nh string, hs *hostSiteInfo, site iyuuSite, ck, budgetKey string, rule siteRateRule, hasRule bool) v247FetchResult {
	res := v247FetchResult{}
	var fbContent []byte
	var fbV1, fbV2 string
	beforeHTTP := func() error {
		if !hasRule {
			return nil
		}
		return r.reserveBudget(budgetKey, rule)
	}
	for _, u := range plan.urls {
		b, st, err := r.fetchOneURL(ctx, u, plan.useCookie, tid, hs, site, ck, plan.apiExchanged, beforeHTTP)
		if errors.Is(err, errSiteBudgetReached) || errors.Is(err, errSiteBudgetReachedWrap) {
			res.budgetHit = true
			break
		}
		if err != nil && errors.Is(err, errSiteBudgetReached) {
			res.budgetHit = true
			break
		}
		if st == 429 || errors.Is(err, errSiteHTTP429) {
			res.rateLimit = true
			res.status = 429
			res.reason = "站点限流（HTTP 429）"
			break
		}
		if err != nil {
			if st != 0 {
				res.status = st
			}
			res.reason = err.Error()
			continue
		}
		if isMagnetBody(b) {
			res.magnet = true
			res.reason = "只返回磁力链接，无法匹配文件清单"
			continue
		}
		v1, v2, ok := torrentInfoHashes(b)
		if !ok {
			if st != 0 {
				res.status = st
			}
			if isLoginHTML(b) {
				res.reason = "站点返回登录页，Cookie 已失效或未生效"
			} else {
				res.reason = "下载内容不是合法 bencode 种子（可能为登录页或错误页）"
			}
			continue
		}
		if strings.EqualFold(v1, nh) || (len(nh) == 64 && v2 != "" && strings.EqualFold(v2, nh)) || (len(nh) == 40 && strings.EqualFold(v1, nh)) {
			res.content = b
			res.actualV1, res.actualV2 = v1, v2
			return res
		}
		if fbContent == nil {
			fbContent, fbV1, fbV2 = b, v1, v2
		}
		res.reason = "候选种子与目标 info_hash 不一致"
		if st != 0 {
			res.status = st
		}
	}
	if res.budgetHit || res.rateLimit {
		if fbContent != nil {
			// 上游：达限或限流时若已有可用回退内容，仍按原流程继续处理回退内容。
			return v247FetchResult{content: fbContent, actualV1: fbV1, actualV2: fbV2, fallback: true, status: 200}
		}
		return res
	}
	if fbContent != nil {
		return v247FetchResult{content: fbContent, actualV1: fbV1, actualV2: fbV2, fallback: true}
	}
	if res.reason == "" {
		res.reason = "未返回原因"
	}
	return res
}

var errSiteBudgetReachedWrap = errSiteBudgetReached

// ---------------- 查重补登与添加参数 ----------------

func torrentHasAllLabels(tr downloader.Torrent, labels []string) bool {
	if len(labels) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, t := range tr.Tags {
		s := strings.TrimSpace(t)
		if s != "" {
			have[s] = true
		}
	}
	for _, l := range labels {
		if !have[l] {
			return false
		}
	}
	return true
}

func isSeedingUpstream(tr downloader.Torrent, typ string) bool {
	state := strings.ToLower(strings.TrimSpace(tr.State))
	if downloader.IsQBit(typ) {
		switch state {
		case "uploading", "stalledup", "pausedup", "stoppedup", "queuedup", "forcedup", "seeding":
			return true
		}
		return false
	}
	return tr.Progress >= 0.999 && !isCheckingTorrentState(state)
}

func (r *v247Runtime) adoptRecheck(ctx context.Context, cfg Config, tgt *targetDownloader, tr downloader.Torrent) {
	if tgt == nil || (downloader.IsQBit(tgt.Type) && cfg.SkipVerify && !cfg.AutoStart) {
		return
	}
	h := strings.ToLower(strings.TrimSpace(tr.Hash))
	if h == "" || isSeedingUpstream(tr, tgt.Type) {
		return
	}
	labels := webui.SplitCSV(cfg.LabelsAfterSeed)
	if !torrentHasAllLabels(tr, labels) {
		return
	}
	r.p.addRecheck(ctx, tgt.displayName(), h)
}

// enqueueAddedRechecks 实现上游 2.47 入种后校验队列规则（与仅保留给旧单测的 queueReseedRechecks 区分）：
// qB 在 !skipverify 时立即 recheck 并入队，或 skipverify && auto_start 时仅入队（checkRecheck 补偿校验后开始）；
// 非 qB 入队等待校验完成自动开始（rTorrent 入种补发一次 recheck 适配宿主驱动）。
func (r *v247Runtime) enqueueAddedRechecks(ctx context.Context, cfg Config, added []reseedAddedTarget, siteName, nameForLog string) {
	for _, item := range added {
		if item.target == nil {
			continue
		}
		h := strings.ToLower(strings.TrimSpace(item.hash))
		if h == "" || !validTorrentHash(h) {
			continue
		}
		if downloader.IsQBit(item.target.Type) {
			if cfg.SkipVerify {
				if cfg.AutoStart {
					r.p.addRecheck(ctx, item.target.displayName(), h)
				}
				continue
			}
			r.p.addRecheck(ctx, item.target.displayName(), h)
			if rerr := item.target.recheck(ctx, []string{h}); rerr != nil {
				r.p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: nameForLog, InfoHash: h, Status: "触发校验失败: " + truncateForLog(rerr.Error(), 80)})
			}
		} else {
			r.p.addRecheck(ctx, item.target.displayName(), h)
			if downloader.IsRTorrent(item.target.Type) {
				if rerr := item.target.recheck(ctx, []string{h}); rerr != nil {
					r.p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: nameForLog, InfoHash: h, Status: "校验请求失败: " + truncateForLog(rerr.Error(), 100)})
				}
			}
		}
	}
}

type v247AddOutcome struct {
	added       bool
	already     bool
	unconfirmed bool
	targetHash  string
	err         error
}

func (r *v247Runtime) addTorrentV247(ctx context.Context, cfg Config, tgt *targetDownloader, content []byte, fileName, savePath, saveCategory string, tags []string) v247AddOutcome {
	if tgt == nil || tgt.host == nil {
		return v247AddOutcome{err: errors.New("宿主桥接不可用")}
	}
	// 上游 2.47 __download：所有下载器 is_paused=True；category 仅在非复用路径时入种下发；
	// skip_checking 仅 qBittorrent 传入（TR/rTorrent 不透传）。
	forceReuse := cfg.ReuseSavePath
	catAtAdd := ""
	if !forceReuse && downloader.IsQBit(tgt.Type) {
		catAtAdd = saveCategory
	}
	autoTMM := false
	skipChecking := cfg.SkipVerify && downloader.IsQBit(tgt.Type)
	resp, err := tgt.host.AddTorrent(ctx, pluginsdk.AddTorrentRequest{
		Downloader:    tgt.Name,
		TorrentBase64: base64Encode(content),
		FileName:      fileName,
		SavePath:      savePath,
		Category:      catAtAdd,
		Tags:          tags,
		Paused:        true,
		SkipChecking:  skipChecking,
		AutoTMM:       &autoTMM,
	})
	if err != nil {
		return v247AddOutcome{err: err}
	}
	if resp == nil {
		return v247AddOutcome{err: errors.New("宿主未返回添加结果")}
	}
	targetHash := ""
	if h := strings.ToLower(strings.TrimSpace(resp.Hash)); validTorrentHash(h) {
		targetHash = h
	}
	if resp.AlreadyExists {
		return v247AddOutcome{already: true, targetHash: targetHash}
	}
	if !resp.Success {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "宿主返回添加失败"
		}
		return v247AddOutcome{err: errors.New(msg)}
	}
	if targetHash == "" || resp.Unconfirmed {
		// 上游：任务已入库但未取到标识时返回 added=True、id=None，不写失败缓存。
		return v247AddOutcome{added: true, unconfirmed: true}
	}
	if forceReuse && saveCategory != "" && downloader.IsQBit(tgt.Type) {
		// 上游 force_reuse：入种时关闭 ATM 不带动分类，入种后再 set_torrent_category。
		cat := saveCategory
		_, serr := r.in.host.SetTorrentTags(ctx, pluginsdk.SetTorrentTagsRequest{
			Downloader: tgt.Name, Hashes: []string{targetHash}, Category: &cat,
		})
		if serr != nil {
			pluginsdk.LogWarn("IYUU 辅种后补设分类失败", map[string]any{"downloader": tgt.Name, "hash": targetHash, "error": serr.Error()})
		}
	}
	return v247AddOutcome{added: true, targetHash: targetHash}
}

func base64Encode(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}

func (r *v247Runtime) saveDone(nh string) {
	r.p.mu.Lock()
	if r.p.doneSet == nil {
		r.p.doneSet = map[string]bool{}
	}
	r.p.doneSet[nh] = true
	delete(r.p.errSet, nh)
	delete(r.p.retryEntries, nh)
	trimBoolSet(r.p.doneSet, maxDoneSet)
	r.p.mu.Unlock()
}

func (r *v247Runtime) lookupTargetExisting(tgt *targetDownloader, hash string) (bool, downloader.Torrent, bool) {
	if tgt == nil {
		return false, downloader.Torrent{}, false
	}
	h := strings.ToLower(strings.TrimSpace(hash))
	for _, tr := range tgt.Torrents {
		// 按候选身份 hash（含快照 infohash_v1/v2 与截断形式）查重，避免 Hybrid 主 hash 差异导致重复取种入种。
		if torrentMatchesHash(tr, h) {
			return true, tr, true
		}
	}
	// 运行内新添加记录由 existingAdded 单独维护；宿主查重查询失败在快照 Err 时已提前拦截目标。
	return false, downloader.Torrent{}, true
}

// ---------------- 主批处理流程 ----------------

func (r *v247Runtime) ensureSIDSHA1(ctx context.Context) error {
	if strings.TrimSpace(r.sidSHA1) != "" {
		return nil
	}
	if r.sidSHA1Err != nil && time.Since(r.sidSHA1FailedAt) < time.Duration(reportErrorCooldownSecs)*time.Second {
		return r.sidSHA1Err
	}
	sid, err := reportExistingWithBackoff(ctx, r.in.cli, r.in.cfg.Token, r.reportList)
	if err != nil {
		r.sidSHA1Err = err
		r.sidSHA1FailedAt = r.now()
		return err
	}
	r.sidSHA1 = sid
	r.sidSHA1Err = nil
	return nil
}

func (r *v247Runtime) reportAndGetSID(ctx context.Context, list []int) (string, error) {
	sid, err := reportExistingWithBackoff(ctx, r.in.cli, r.in.cfg.Token, list)
	if err != nil {
		r.sidSHA1Err = err
		r.sidSHA1FailedAt = r.now()
		return "", err
	}
	r.sidSHA1 = sid
	r.sidSHA1Err = nil
	return sid, nil
}

type v247ReseedItem struct {
	Torrent torrentCandidateList `json:"torrent"`
}

func (p *Plugin) runV247CandidateBatches(ctx context.Context, in v247BatchInput) (res v247BatchResult) {
	subset := computeReportSIDs(in.siteMap, in.hostSites, in.selectedSiteIDs)
	r := &v247Runtime{
		p:               p,
		in:              in,
		breaker:         p.getBreaker(),
		siteDown:        map[string]string{},
		siteOK:          map[string]bool{},
		siteFailStreak:  map[string]int{},
		healthyCache:    map[string]bool{},
		healthyProbed:   map[string]bool{},
		credentialSites: map[string]bool{},
		failureReasons:  map[string]string{},
		siteFailCounts:  map[string]int{},
		skipReasons:     map[string]int{},
		siteSkips:       map[string]map[string]int{},
		rssKeys:         map[string]string{},
		apiBases:        map[string]apiBaseEntry{},
	}
	if len(subset) == 0 {
		r.reportList = append([]int(nil), in.allSids...)
		r.usingSubset = false
	} else {
		r.reportList = append([]int(nil), subset...)
		r.usingSubset = true
	}
	r.initRateBudget(ctx)
	defer r.saveRateBudget(ctx)
	r.breaker.mu.Lock()
	r.breaker.roundSeq++
	r.breaker.mu.Unlock()

	const batchSize = 50
	totalBatches := (len(in.queryHashes) + batchSize - 1) / batchSize
	apiFailedCnt, emptyBatches, softFails := 0, 0, 0
	aborted, abortReason, skippedBatches := false, "", 0
	var detailRows [][]string

	defer func() {
		r.escalateSiteFailures()
		if len(r.holdNotices) > 0 {
			pluginsdk.LogWarn("IYUU 站点连续失败已暂停请求", map[string]any{"notices": strings.Join(r.holdNotices, "；")})
		}
		res.Total, res.RealTotal, res.Exist = r.total, r.realtotal, r.exist
		res.Success, res.Fail, res.Cached = r.success, r.fail, r.cached
		res.APIFailed, res.EmptyBatches, res.SoftFails = apiFailedCnt, emptyBatches, softFails
		res.Aborted, res.AbortReason, res.SkippedBatches = aborted, abortReason, skippedBatches
		res.DetailRows = detailRows
		res.Dead, res.Skipped = r.dead, r.skipped
		for name := range r.credentialSites {
			res.CredentialSites = append(res.CredentialSites, name)
		}
		sort.Strings(res.CredentialSites)
		res.HoldNotices = append([]string(nil), r.holdNotices...)
		briefs := make([]string, 0, len(r.failureReasons))
		for brief := range r.failureReasons {
			briefs = append(briefs, brief)
		}
		sort.Strings(briefs)
		for i, brief := range briefs {
			if i >= 3 {
				break
			}
			res.FailureBriefs = append(res.FailureBriefs, brief+"（"+r.failureReasons[brief]+"）")
		}
	}()

	// 主辅分离：上游 auto_downloader 为单个目标下载器。
	var autoTarget *targetDownloader
	hasAutoCfg := strings.TrimSpace(in.cfg.SeparateDown) != ""
	if len(in.separateTargets) > 0 {
		autoTarget = in.separateTargets[0]
	}
	if hasAutoCfg && (autoTarget == nil || strings.TrimSpace(autoTarget.Err) != "") {
		p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: "下载器", Torrent: firstCSVItem(in.cfg.SeparateDown), InfoHash: "", Status: "主辅分离下载器不可用，本轮跳过辅种批次"})
		return res
	}

	// 各来源下载器的已完成 hash 集合（上游 completed_hashes_downloader）。
	completedByTarget := map[*targetDownloader]map[string]bool{}
	for _, refs := range in.querySource {
		for _, ref := range refs {
			if ref.target == nil || completedByTarget[ref.target] != nil {
				continue
			}
			set := map[string]bool{}
			for _, tr := range ref.target.Torrents {
				st := strings.ToLower(strings.TrimSpace(tr.State))
				if tr.Progress >= 0.999 && !isCheckingTorrentState(st) && !isErrorTorrentState(st) {
					for _, cand := range torrentHashCandidates(tr) {
						set[cand] = true
					}
				}
			}
			completedByTarget[ref.target] = set
		}
	}

	// 初始站点上报：失败时把错误放入 sidSHA1Err，由批次分类决定鉴权中止/抖动跳过/API 中止。
	if _, err := r.reportAndGetSID(ctx, r.reportList); err != nil {
		pluginsdk.LogWarn("IYUU 初始站点上报失败，交由批次错误分类处理", map[string]any{"error": truncateForLog(err.Error(), 120)})
	}

	for i := 0; i < len(in.queryHashes); i += batchSize {
		if ctx.Err() != nil {
			res.FatalErr = ctx.Err()
			return res
		}
		batchNo := i/batchSize + 1
		end := i + batchSize
		if end > len(in.queryHashes) {
			end = len(in.queryHashes)
		}
		batch := append([]string(nil), in.queryHashes[i:end]...)
		sort.Strings(batch)
		jsonBytes, _ := json.Marshal(batch)
		sum := sha1.Sum(jsonBytes)
		var reseedData map[string]v247ReseedItem
		queryBatch := func() error {
			if serr := r.ensureSIDSHA1(ctx); serr != nil {
				return serr
			}
			reseedData = nil
			return iyuuReq(ctx, in.cli, in.cfg.Token, http.MethodPost, "/reseed/index/index", map[string]any{
				"hash":      string(jsonBytes),
				"sha1":      hex.EncodeToString(sum[:]),
				"sid_sha1":  r.sidSHA1,
				"timestamp": time.Now().Unix(),
				"version":   iyuuVersion,
			}, &reseedData)
		}
		err := queryBatch()
		if err != nil && isIYUUSiteHashError(err) {
			r.sidSHA1 = ""
			r.sidSHA1Err = nil
			if _, rerr := r.reportAndGetSID(ctx, r.reportList); rerr == nil {
				err = queryBatch()
			} else {
				err = rerr
			}
		}
		// 上游 get_seed_info：本机子集上报且本轮尚未查到非空数据时，首次 404/“未查询到可辅种数据”
		// 回退全量清单重报一次并重查该批；回退后本轮会话保持全量。
		if err != nil && r.usingSubset && !r.fallbackTried && !r.reseedHasData && isIYUUEmptyBatchError(err) {
			r.fallbackTried = true
			r.usingSubset = false
			r.reportList = append([]int(nil), in.allSids...)
			r.sidSHA1 = ""
			r.sidSHA1Err = nil
			pluginsdk.LogInfo("IYUU 子集上报未查到可辅种数据，回退全量站点清单重试", map[string]any{
				"subset_count": len(subset), "full_count": len(in.allSids),
			})
			if _, rerr := r.reportAndGetSID(ctx, r.reportList); rerr == nil {
				err = queryBatch()
			} else {
				err = rerr
			}
		}
		if err == nil && len(reseedData) > 0 {
			r.reseedHasData = true
		}
		if err != nil {
			if ctx.Err() != nil {
				res.FatalErr = ctx.Err()
				return res
			}
			errKind := classifyIYUUBatchError(err)
			if errKind == iyuuBatchErrorEmpty {
				emptyBatches++
				continue
			}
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

		srcKeys := make([]string, 0, len(reseedData))
		for k := range reseedData {
			sk := strings.ToLower(strings.TrimSpace(k))
			if len(in.querySource[sk]) > 0 {
				srcKeys = append(srcKeys, sk)
			}
		}
		sort.Strings(srcKeys)
		for _, srcKey := range srcKeys {
			item := reseedData[srcKey]
			refs := in.querySource[srcKey]
			if len(refs) == 0 {
				continue
			}
			for _, cand := range item.Torrent {
				if err := ctx.Err(); err != nil {
					res.FatalErr = err
					return res
				}
				nh := strings.ToLower(strings.TrimSpace(cand.InfoHash))
				if nh == "" || cand.SID <= 0 {
					continue
				}
				tid := strings.TrimSpace(string(cand.TorrentID))
				if tid == "null" {
					tid = ""
				}
				site, siteKnown := in.siteMap[cand.SID]
				candKey := deadCandidateKey(nh, cand.SID, tid)
				if r.p.isDeadCandidate(candKey, r.now().Unix()) {
					r.bumpSkip("候选已失效", strings.TrimSpace(site.Nickname))
					continue
				}

				for _, ref := range refs {
					if err := ctx.Err(); err != nil {
						res.FatalErr = err
						return res
					}
					owner := ref.target
					if owner == nil {
						continue
					}
					// 上游：candidate info_hash 已在来源下载器已完成种子集合中则跳过。
					if completedByTarget[owner][nh] {
						continue
					}
					p.mu.RLock()
					alreadyDone := p.doneSet[nh]
					alreadyErr := p.errSet[nh]
					retryBlocked := false
					if e, ok := p.retryEntries[nh]; ok {
						retryBlocked = retryEntryBlocked(e, time.Now())
					}
					permDead := p.permErrSet[nh]
					p.mu.RUnlock()
					if alreadyDone {
						continue
					}
					if alreadyErr || retryBlocked || permDead {
						r.bumpSkip("等待重试", "")
						continue
					}

					r.total++
					if !siteKnown {
						r.bumpSkip("站点无下载模板", "")
						continue
					}
					siteURL := strings.TrimSpace(site.BaseURL)
					if siteURL == "" {
						siteURL = strings.TrimSpace(site.Site)
					}
					if siteURL == "" || strings.TrimSpace(site.DownloadPage) == "" {
						r.bumpSkip("站点无下载模板", site.Nickname)
						continue
					}
					hs := matchHostSiteByMeta(site, in.hostSites)
					if hs == nil {
						continue
					}
					if len(in.selectedSiteIDs) > 0 && !siteSelectionAllows(in.selectedSiteIDs, hs.ID) {
						continue
					}
					siteName := strings.TrimSpace(hs.Name)
					if siteName == "" {
						siteName = site.Nickname
					}
					dom := normalizeSiteDomain(siteURL)
					if dom == "" {
						dom = normalizeSiteDomain(hs.Domain)
					}
					if !r.siteCooldownReady(dom) {
						r.bumpSkip("站点流控冷却", siteName)
						continue
					}
					if r.siteHeld(dom) {
						r.bumpSkip("站点熔断中", siteName)
						continue
					}
					if _, down := r.siteDown[dom]; down {
						r.bumpSkip("站点不可用", siteName)
						continue
					}
					r.realtotal++

					tgt := owner
					if autoTarget != nil {
						tgt = autoTarget
					}
					// __lookup_torrents：目标下载器已有该 hash → exist++ 并尝试补登校验队列。
					if exists, tr, _ := r.lookupTargetExisting(tgt, nh); exists {
						r.exist++
						r.adoptRecheck(ctx, in.cfg, tgt, tr)
						continue
					}

					budgetKey, rule, hasRule := r.budgetKeyAndRule(hs, dom)
					if hasRule {
						if reason := r.checkBudget(budgetKey, rule); reason != "" {
							r.skipLimit(reason, siteName)
							continue
						}
					} else if r.touchDefaultRoundLimit(dom) {
						r.skipLimit("单站本轮限额", siteName)
						continue
					}

					ck := ""
					if in.ccPayload != nil {
						ck = cookiecloud.ExtractDomainCookieString(in.ccPayload, dom)
						if !urlHostMatchesDomain(hostSitePageBase(hs, site), dom) {
							ck = ""
						}
					}
					plan := r.resolveDownloadPlan(ctx, hs, site, cand, tid, nh, ref.torrent.Name, dom, ck, false)
					if plan.rateLimited {
						r.markRateLimited(dom, "HTTP 429", plan.retryAfter)
						r.skipLimit("站点流控触发", siteName)
						continue
					}
					if len(plan.urls) == 0 {
						if plan.dead && candKey != "" {
							r.p.markDeadCandidate(candKey, r.now().Unix(), 7*86400)
						}
						if plan.needCookie {
							pluginsdk.LogWarn("IYUU 候选未配置站点 Cookie，跳过登录态取种档", map[string]any{"site": siteName, "hash": nh})
							continue
						}
						if plan.credentialErr {
							r.bumpSkip("凭据或取种链接", siteName)
							r.credentialSites[siteName] = true
							r.markSiteDown(dom, "credential")
							continue
						}
						r.noteSiteFailure(dom, false)
						reason := "未获取到取种链接"
						if plan.err != nil {
							reason = plan.err.Error()
						}
						if !r.siteHealthy(ctx, dom, hs, plan.status, reason) {
							r.markSiteDown(dom, "server")
							r.bumpSkip("站点不可用", siteName)
							continue
						}
						r.registerSeedFailure(ctx, nh, siteName, reason, dom, hs, false, reason, plan.status, true)
						p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: ref.torrent.Name, InfoHash: nh, Status: "下载链接获取失败: " + truncateForLog(reason, 120)})
						continue
					}

					fr := r.fetchCandidateTorrent(ctx, plan, tid, nh, hs, site, ck, budgetKey, rule, hasRule)
					if len(fr.content) == 0 {
						switch {
						case fr.budgetHit:
							r.skipLimit("单站取种限频已达上限", siteName)
						case fr.rateLimit:
							r.markRateLimited(dom, "HTTP 429", 0)
							r.skipLimit("站点流控触发", siteName)
						case strings.Contains(fr.reason, "站点返回登录页"):
							r.fail++
							r.markSiteDown(dom, "credential")
							r.credentialSites[siteName] = true
							r.skipRound(nh, "站点返回登录页，Cookie 已失效或未生效", siteName, true)
						default:
							r.registerSeedFailure(ctx, nh, siteName, fr.reason, dom, hs, fr.magnet, fr.reason, fr.status, true)
							p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: ref.torrent.Name, InfoHash: nh, Status: describeTorrentDownloadFailure(errors.New(fr.reason), fr.status)})
						}
						continue
					}

					// 重打包回退内容：若目标下载器已有站点实际 hash，则跳过重复添加并缓存目标 hash。
					if fr.fallback {
						fbHash := fr.actualV1
						alreadyFb := false
						if exists, _, _ := r.lookupTargetExisting(tgt, fbHash); exists {
							alreadyFb = true
						} else if fr.actualV2 != "" {
							if exists, _, _ := r.lookupTargetExisting(tgt, fr.actualV2); exists {
								alreadyFb = true
							}
						}
						if alreadyFb {
							r.exist++
							r.saveDone(nh)
							continue
						}
						pluginsdk.LogWarn("IYUU 站点种子与目标 info_hash 不同，按站点回退种子添加并交由下载器校验", map[string]any{
							"target_hash": nh, "candidate_hash": fbHash, "site": siteName,
						})
					}

					savePath := ref.torrent.SavePath
					catFromSrc := ""
					if in.cfg.CategoryReuse && downloader.IsQBit(owner.Type) {
						catFromSrc = strings.TrimSpace(ref.torrent.Category)
					}
					saveCategory := catFromSrc
					if saveCategory == "" {
						saveCategory = strings.TrimSpace(in.cfg.CategoryAfter)
					}
					tags := append([]string(nil), webui.SplitCSV(in.cfg.LabelsAfterSeed)...)
					if in.cfg.AddHostToTag && siteName != "" {
						tags = append(tags, siteName)
					}
					out := r.addTorrentV247(ctx, in.cfg, tgt, fr.content, torrentFileName(site.Site, tid), savePath, saveCategory, tags)
					if out.err != nil {
						if ctx.Err() != nil {
							res.FatalErr = ctx.Err()
							return res
						}
						r.registerSeedFailure(ctx, nh, siteName, tgt.displayName()+" 拒绝添加任务", dom, hs, false, out.err.Error(), extractStatusFromAnyText(out.err.Error()), false)
						p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: ref.torrent.Name, InfoHash: nh, Status: "添加失败: " + truncateForLog(out.err.Error(), 120)})
						continue
					}
					if out.unconfirmed {
						r.fail++
						p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: ref.torrent.Name, InfoHash: nh, Status: "辅种任务已提交但未取到标识，不写失败缓存"})
						continue
					}
					if out.already {
						r.exist++
						r.saveDone(nh)
						lookupH := out.targetHash
						if lookupH == "" {
							lookupH = nh
						}
						if exists, tr, _ := r.lookupTargetExisting(tgt, lookupH); exists {
							r.adoptRecheck(ctx, in.cfg, tgt, tr)
						}
						continue
					}
					// 新添加成功
					r.success++
					r.clearSiteFailure(dom)
					r.siteOK[dom] = true
					r.saveDone(nh)
					trackHash := out.targetHash
					tgt.Torrents = append(tgt.Torrents, downloader.Torrent{Hash: trackHash, AltHashes: []string{nh}, Name: ref.torrent.Name, Tags: tags, SavePath: savePath})
					r.enqueueAddedRechecks(ctx, in.cfg, []reseedAddedTarget{{target: tgt, hash: trackHash}}, siteName, ref.torrent.Name)
					p.record(ctx, HistoryItem{Time: time.Now().Format("2006-01-02 15:04:05"), Site: siteName, Torrent: ref.torrent.Name, InfoHash: nh, Status: "辅种成功"})
					if len(detailRows) < maxDetail {
						detailRows = append(detailRows, []string{
							webui.MDCell(siteName, 12),
							webui.MDCell(ref.torrent.Name, 32),
							"✅ 辅种成功",
						})
					}
				}
			}
		}
	}
	return res
}
