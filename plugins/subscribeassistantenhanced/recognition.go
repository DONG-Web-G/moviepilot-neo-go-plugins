package main

import (
	"container/list"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"gopkg.in/yaml.v3"
)

// ==================== 1. Recognition Guard Types & Strategy (recognition/types,keywords,strategy.py) ====================

var recognitionActionCodes = map[string]bool{
	"missing_year":                true,
	"target_range_oversized":      true,
	"user_block":                  true,
	"secondary_identity_conflict": true,
}

var recognitionKeywordGroups = map[string]bool{
	"allow":       true,
	"block":       true,
	"hard_block":  true,
	"live_action": true,
	"animation":   true,
	"movie":       true,
	"tv":          true,
}

var defaultKeywordPatterns = map[string][]string{
	"live_action": {"电视剧版", "真人版", "实拍版", "真人剧"},
	"animation":   {"动画", "动漫", "国漫", "番剧"},
	"movie":       {"电影版", "剧场版", "劇場版", `\bMovie\b`},
	"tv":          {`\bS\d{1,3}(?:E\d{1,4})?\b`, `第\s*\d+\s*[集季]`, `全\s*\d+\s*集`},
	"allow":       {},
	"block":       {},
	"hard_block":  {},
}

var (
	reRecEpisodeSignal = regexp.MustCompile(`(?i)\bS\d{1,3}(?:E\d{1,4})?\b|第\s*\d+\s*集`)
	reRecSpecialSeason = regexp.MustCompile(`(?i)\bS00E\d{1,4}\b|\bSP\d{1,4}\b|特别篇|番外`)
	reRecYearInText    = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	reRecSeasonInText  = regexp.MustCompile(`(?i)\bS(\d{1,2})\b`)
	reSanitizeCtrl1    = regexp.MustCompile(`(?i)\{\[[^\]]*(?:tmdbid|doubanid|type|g|s|e)\s*=[^\]]*]}`)
	reSanitizeCtrl2    = regexp.MustCompile(`(?i)\[(?:tmdbid|tmdb)[=-]\d+]`)
	reSanitizeCtrl3    = regexp.MustCompile(`(?i)\{(?:tmdbid|tmdb)[=-]\d+}`)

	// 5 RE2-safe redaction regexes (recognition/audit.py)
	reRedactURL    = regexp.MustCompile(`(?i)(?:https?|ftp)://\S+|magnet:\?\S+`)
	reRedactAuth   = regexp.MustCompile(`(?i)\b(?:authorization|auth)\s*(?::|=)?\s*(?:bearer|basic|digest|token)\s+[^\s&;,|]+`)
	reRedactCookie = regexp.MustCompile(`(?i)\bcookie\s*(?::|=)\s*[^\r\n|]*[^\s\r\n|]|\bcookie\s+[\w.-]+\s*=[^\r\n|]*[^\s\r\n|]`)
	reRedactSecret = regexp.MustCompile(`(?i)\b(?:token|passkey|apikey|api_key|authorization|auth|password|passwd|pwd|sid|session|cookie)\s*[:=]\s*[^&\s]+`)
	// 仅匹配边界起始的绝对路径，避免误伤标题里「类型:剧情/爱情/历史」等斜杠分隔文本（RE2 无 lookbehind，用前缀捕获实现等价语义）。
	reRedactPath = regexp.MustCompile(`(^|[\s"'\[(\{=：:])(/[A-Za-z0-9._-]+(?:/[^\s|；;，,"')\]}]+)+|(?:/[^\s|；;，,"')\]}]+)+/[^\s|；;，,"')\]}]+\.[A-Za-z0-9]{1,8}|(?:/[^\s|；;，,"')\]}]+){3,})`)
)

type RecognitionStrategy struct {
	Mode                string
	ConfigHash          string
	Actions             map[string]string
	ExplicitActions     map[string]string
	EmptyPoolPolicy     string
	NonRecoverableCodes map[string]bool
	Keywords            map[string][]*regexp.Regexp
	KeywordRaw          map[string][]string
	OverriddenGroups    []string
	Warnings            []string
}

func defaultStrategyForMode(mode string) RecognitionStrategy {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m != "off" && m != "audit" && m != "loose" && m != "balanced" && m != "strict" {
		m = "balanced"
	}
	eff := m
	if eff == "audit" {
		eff = "balanced"
	}
	actions := map[string]string{
		"missing_year":                "observe",
		"target_range_oversized":      "soft_block",
		"user_block":                  "soft_block",
		"secondary_identity_conflict": "block",
	}
	emptyPolicy := "recover_soft_block"
	switch eff {
	case "loose":
		actions["target_range_oversized"] = "observe"
		actions["user_block"] = "observe"
		actions["secondary_identity_conflict"] = "observe"
	case "strict":
		actions["missing_year"] = "block"
		actions["user_block"] = "block"
		emptyPolicy = "never_recover"
	}
	kwRaw := map[string][]string{}
	kwComp := map[string][]*regexp.Regexp{}
	for g, pats := range defaultKeywordPatterns {
		kwRaw[g] = append([]string(nil), pats...)
		for _, p := range pats {
			if re, err := regexp.Compile("(?i)" + p); err == nil {
				kwComp[g] = append(kwComp[g], re)
			}
		}
	}
	return RecognitionStrategy{
		Mode:                m,
		Actions:             actions,
		ExplicitActions:     map[string]string{},
		EmptyPoolPolicy:     emptyPolicy,
		NonRecoverableCodes: map[string]bool{},
		Keywords:            kwComp,
		KeywordRaw:          kwRaw,
	}
}

func ParseRecognitionStrategy(mode, yamlText string) RecognitionStrategy {
	st := defaultStrategyForMode(mode)
	trimmed := strings.TrimSpace(yamlText)
	if trimmed == "" {
		return st
	}
	sum := sha1.Sum([]byte(yamlText))
	st.ConfigHash = hex.EncodeToString(sum[:])[:12]

	var doc any
	if err := yaml.Unmarshal([]byte(yamlText), &doc); err != nil {
		st.Warnings = appendUnique(st.Warnings, "invalid_yaml")
		return st
	}
	if doc == nil {
		return st
	}
	root, ok := doc.(map[string]any)
	if !ok {
		st.Warnings = appendUnique(st.Warnings, "non_mapping_yaml")
		return st
	}
	for k := range root {
		if strings.TrimSpace(k) == "" {
			st.Warnings = appendUnique(st.Warnings, "invalid_yaml")
			return st
		}
		if k != "actions" && k != "empty_pool" && k != "keywords" {
			st.Warnings = appendUnique(st.Warnings, "unknown_strategy_key")
		}
	}

	// actions
	if rawActions, exists := root["actions"]; exists && rawActions != nil {
		am, ok := rawActions.(map[string]any)
		if !ok {
			st.Warnings = appendUnique(st.Warnings, "invalid_actions_type")
		} else {
			for code, val := range am {
				if !recognitionActionCodes[code] {
					st.Warnings = appendUnique(st.Warnings, "unknown_action_code")
					continue
				}
				sv := strings.ToLower(strings.TrimSpace(fmt.Sprint(val)))
				switch sv {
				case "inherit":
					continue
				case "observe", "soft_block", "block":
					st.Actions[code] = sv
					st.ExplicitActions[code] = sv
				default:
					st.Warnings = appendUnique(st.Warnings, "invalid_action_value")
				}
			}
		}
	}

	// empty_pool
	if rawEP, exists := root["empty_pool"]; exists && rawEP != nil {
		em, ok := rawEP.(map[string]any)
		if !ok {
			st.Warnings = appendUnique(st.Warnings, "invalid_empty_pool_type")
		} else {
			if pol, ok := em["policy"]; ok && pol != nil {
				ps := strings.ToLower(strings.TrimSpace(fmt.Sprint(pol)))
				if ps == "recover_soft_block" || ps == "never_recover" {
					st.EmptyPoolPolicy = ps
				} else {
					st.Warnings = appendUnique(st.Warnings, "invalid_empty_pool_policy")
				}
			}
			if nrc, ok := em["non_recoverable_codes"]; ok && nrc != nil {
				listVal, ok := nrc.([]any)
				if !ok {
					st.Warnings = appendUnique(st.Warnings, "invalid_non_recoverable_codes_type")
				} else {
					for _, item := range listVal {
						code := strings.TrimSpace(fmt.Sprint(item))
						if recognitionActionCodes[code] {
							st.NonRecoverableCodes[code] = true
						} else {
							st.Warnings = appendUnique(st.Warnings, "unknown_non_recoverable_code")
						}
					}
				}
			}
		}
	}

	// keywords
	if rawKW, exists := root["keywords"]; exists && rawKW != nil {
		km, ok := rawKW.(map[string]any)
		if !ok {
			st.Warnings = appendUnique(st.Warnings, "invalid_keywords_type")
		} else {
			for grp, gv := range km {
				if !recognitionKeywordGroups[grp] {
					st.Warnings = appendUnique(st.Warnings, "invalid_keyword_group_type")
					continue
				}
				if gv == nil {
					continue // null keeps built-in default
				}
				arr, ok := gv.([]any)
				if !ok {
					st.Warnings = appendUnique(st.Warnings, "invalid_keyword_group_type")
					continue
				}
				var rawList []string
				var compList []*regexp.Regexp
				for _, item := range arr {
					p := strings.TrimSpace(fmt.Sprint(item))
					if p == "" || p == "<nil>" {
						continue
					}
					re, err := regexp.Compile("(?i)" + p)
					if err != nil {
						st.Warnings = appendUnique(st.Warnings, "invalid_keyword_regex")
						continue
					}
					rawList = append(rawList, p)
					compList = append(compList, re)
				}
				st.KeywordRaw[grp] = rawList
				st.Keywords[grp] = compList
				st.OverriddenGroups = appendUnique(st.OverriddenGroups, grp)
			}
		}
	}
	return st
}

func (s RecognitionStrategy) ActionFor(code string) string {
	if act, ok := s.Actions[code]; ok {
		return act
	}
	return "observe"
}

func (s RecognitionStrategy) IsRecoverable(code string) bool {
	return s.EmptyPoolPolicy == "recover_soft_block" && !s.NonRecoverableCodes[code]
}

func (s RecognitionStrategy) MatchFirst(group, text string) string {
	res := s.Keywords[group]
	raws := s.KeywordRaw[group]
	for i, re := range res {
		if re.MatchString(text) {
			if i < len(raws) {
				return raws[i]
			}
			return re.String()
		}
	}
	return ""
}

// ==================== 2. Recognition Candidate, Target & Decision ====================

type RecognitionCandidate struct {
	Title               string
	Description         string
	Category            string
	SiteName            string
	Enclosure           string
	PageURL             string
	MediaType           string
	Year                int
	Season              *int
	SeasonKind          string // main | special
	Episodes            []int
	ExplicitTMDBID      int
	ExplicitDoubanID    string
	RecognizedTMDBID    int
	RecognizedDoubanID  string
	CandidateRecognized bool
	MediaInfoIsTarget   bool
	MatchSource         string
}

type RecognitionDecision struct {
	Action      string // allow | observe | soft_block | block | fail_open
	WouldAction string
	FinalAction string
	Code        string
	Reason      string
	Risk        string // none | allow | observe | fail_open | soft_block | policy_block | hard_block
}

func RedactAuditText(s string) string {
	out := s
	out = reRedactURL.ReplaceAllString(out, "[redacted-url]")
	out = reRedactAuth.ReplaceAllString(out, "[redacted-secret]")
	out = reRedactCookie.ReplaceAllString(out, "[redacted-secret]")
	out = reRedactSecret.ReplaceAllString(out, "[redacted-secret]")
	out = reRedactPath.ReplaceAllString(out, "${1}[redacted-path]")
	return out
}

const (
	notificationMaxCandidates      = 10
	notificationCandidateMaxLength = 260
	notificationDetailBudget       = 2800
)

// truncateLogValue mirrors shared/log.py:truncate_log_value (rune-based, "..." suffix).
func truncateLogValue(value string, maxLength int) string {
	if maxLength <= 0 {
		maxLength = 160
	}
	runes := []rune(value)
	if len(runes) <= maxLength {
		return value
	}
	remain := maxLength - 3
	if remain <= 0 {
		return "..."
	}
	return string(runes[:remain]) + "..."
}

// candidateFingerprint mirrors recognition/audit.py:candidate_fingerprint.
func candidateFingerprint(cand RecognitionCandidate) string {
	raw := strings.Join([]string{cand.Enclosure, cand.PageURL, cand.SiteName, cand.Title}, "\n")
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

// sanitizeCandidateSummary mirrors recognition/audit.py:sanitize_candidate_summary:
// prioritizes site + short fingerprint + complete redacted title, then appends description when budget allows.
func sanitizeCandidateSummary(cand RecognitionCandidate, maxLength int, includeDescription bool) string {
	if maxLength <= 0 {
		maxLength = 260
	}
	site := strings.TrimSpace(cand.SiteName)
	if site == "" {
		site = "-"
	}
	prefix := site + " #" + candidateFingerprint(cand)
	titleRaw := strings.TrimSpace(RedactAuditText(cand.Title))
	descRaw := ""
	if includeDescription {
		descRaw = strings.TrimSpace(RedactAuditText(cand.Description))
	}
	if titleRaw == "" && descRaw == "" {
		return truncateLogValue(prefix, maxLength)
	}
	base := prefix
	titleBudget := maxLength - len([]rune(prefix)) - 1
	if titleRaw != "" && titleBudget > 0 {
		title := truncateLogValue(titleRaw, titleBudget)
		base = prefix + " " + title
	}
	if descRaw != "" {
		descBudget := maxLength - len([]rune(base)) - 1
		if descBudget >= 12 {
			if descBudget > 120 {
				descBudget = 120
			}
			desc := truncateLogValue(descRaw, descBudget)
			base = base + " " + desc
		}
	}
	return truncateLogValue(base, maxLength)
}

// recognitionNotifyItem pairs a candidate with its decision for notification detail rendering.
type recognitionNotifyItem struct {
	Cand RecognitionCandidate
	Dec  RecognitionDecision
}

// formatRecognitionNotificationDetailLines mirrors RecognitionGuard._format_notification_detail_lines:
// organizes candidate lines by whole-entry budget, preferring complete redacted titles and truncating per line.
func formatRecognitionNotificationDetailLines(items []recognitionNotifyItem) []string {
	total := len(items)
	detailLines := make([]string, 0, min(total, notificationMaxCandidates)+1)
	usedChars := 0
	for index, item := range items {
		if index >= notificationMaxCandidates {
			break
		}
		remainingAfter := total - index - 1
		reserve := 0
		if remainingAfter > 0 {
			reserve = len([]rune(fmt.Sprintf("\n…另有 %d 条候选未展示", remainingAfter)))
		}
		prefix := fmt.Sprintf("- %s：%s；", item.Dec.Code, RedactAuditText(item.Dec.Reason))
		summary := sanitizeCandidateSummary(item.Cand, notificationCandidateMaxLength, true)
		line := prefix + summary
		sep := 0
		if len(detailLines) > 0 {
			sep = 1
		}
		if usedChars+sep+len([]rune(line))+reserve > notificationDetailBudget {
			compactSummary := sanitizeCandidateSummary(item.Cand, notificationCandidateMaxLength, false)
			line = prefix + compactSummary
		}
		if usedChars+sep+len([]rune(line))+reserve > notificationDetailBudget {
			if len(detailLines) == 0 {
				maxSummary := notificationDetailBudget - reserve - len([]rune(prefix))
				if maxSummary < 16 {
					maxSummary = 16
				}
				ml := notificationCandidateMaxLength
				if maxSummary < ml {
					ml = maxSummary
				}
				fallbackSummary := sanitizeCandidateSummary(item.Cand, ml, false)
				detailLines = append(detailLines, prefix+fallbackSummary)
			}
			break
		}
		detailLines = append(detailLines, line)
		usedChars += sep + len([]rune(line))
	}
	omitted := total - len(detailLines)
	if omitted > 0 {
		detailLines = append(detailLines, fmt.Sprintf("…另有 %d 条候选未展示", omitted))
	}
	return detailLines
}

func sanitizePromotedSubtitle(subtitle string) (string, bool) {
	cleaned := subtitle
	sanitized := false
	for _, re := range []*regexp.Regexp{reSanitizeCtrl1, reSanitizeCtrl2, reSanitizeCtrl3} {
		if re.MatchString(cleaned) {
			cleaned = re.ReplaceAllString(cleaned, " ")
			sanitized = true
		}
	}
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return cleaned, sanitized
}

func hasCJK(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

func isWeakAlias(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	hasASCII := false
	for _, r := range trimmed {
		if r >= 0x4e00 && r <= 0x9fff {
			return false
		}
		if unicode.IsLetter(r) && r < 128 {
			hasASCII = true
		}
	}
	return hasASCII && len([]rune(strings.ReplaceAll(trimmed, " ", ""))) <= 12
}

func targetShape(mi *MediaInfo) string {
	if mi == nil {
		return "unknown"
	}
	blob := mi.Category + " " + strings.Join(mi.Genres, " ")
	for _, kw := range []string{"动画", "动漫", "番剧", "国漫", "Animation"} {
		if strings.Contains(blob, kw) {
			return "animation"
		}
	}
	return "unknown"
}

func buildTargetAliases(sub *SubscribeRecord, mi *MediaInfo) map[string]string {
	aliases := map[string]string{}
	add := func(s, strength string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if cur, ok := aliases[s]; ok {
			if cur == "strong" || (cur == "medium" && strength == "weak") {
				return
			}
		}
		aliases[s] = strength
	}
	if sub != nil {
		add(sub.Name, "strong")
		for _, line := range strings.Split(strings.ReplaceAll(sub.CustomWords, "\r\n", "\n"), "\n") {
			add(line, "strong")
		}
	}
	if mi != nil {
		add(mi.Title, "medium")
		add(mi.OriginalTitle, "medium")
		if mi.EnTitle != "" {
			if isWeakAlias(mi.EnTitle) {
				add(mi.EnTitle, "weak")
			} else {
				add(mi.EnTitle, "medium")
			}
		}
		for _, n := range mi.Names {
			if isWeakAlias(n) {
				add(n, "weak")
			} else {
				add(n, "medium")
			}
		}
	}
	return aliases
}

// ==================== 3. Bounded Secondary-Route LRU Cache & RecognitionGuard ====================
// 缓存 recognized、确认无匹配(empty) 与一般 failed（上游语义）；宿主 #552 Degraded 瞬时失败不缓存以便重试。

type secondaryRouteResult struct {
	Status   string // recognized | empty | failed | skipped
	TMDBID   int
	DoubanID string
	Failure  string
}

type lruEntry struct {
	key string
	val secondaryRouteResult
}

type boundedLRU struct {
	mu      sync.Mutex
	maxSize int
	ll      *list.List
	items   map[string]*list.Element
}

func newBoundedLRU(maxSize int) *boundedLRU {
	if maxSize < 100 {
		maxSize = 100
	}
	return &boundedLRU{
		maxSize: maxSize,
		ll:      list.New(),
		items:   map[string]*list.Element{},
	}
}

func (c *boundedLRU) Get(key string) (secondaryRouteResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(lruEntry).val, true
	}
	return secondaryRouteResult{}, false
}

func (c *boundedLRU) Put(key string, val secondaryRouteResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value = lruEntry{key: key, val: val}
		c.ll.MoveToFront(el)
		return
	}
	el := c.ll.PushFront(lruEntry{key: key, val: val})
	c.items[key] = el
	for c.ll.Len() > c.maxSize {
		tail := c.ll.Back()
		if tail == nil {
			break
		}
		c.ll.Remove(tail)
		delete(c.items, tail.Value.(lruEntry).key)
	}
}

type RecognitionGuard struct {
	api         HostAPI
	cache       *boundedLRU
	notifyMu    sync.Mutex
	notifyUntil map[string]float64
}

func NewRecognitionGuard(api HostAPI, cacheMax int) *RecognitionGuard {
	return &RecognitionGuard{
		api:         api,
		cache:       newBoundedLRU(cacheMax),
		notifyUntil: map[string]float64{},
	}
}

func (g *RecognitionGuard) ShouldNotifyRateLimited(subID int64, dec RecognitionDecision, intervalSec int, nowSec float64) bool {
	key := fmt.Sprintf("%d|%s|%s|%s", subID, dec.FinalAction, dec.Code, dec.Reason)
	g.notifyMu.Lock()
	defer g.notifyMu.Unlock()
	// Periodic prune if map grows large
	if len(g.notifyUntil) > 1000 {
		for k, exp := range g.notifyUntil {
			if exp <= nowSec {
				delete(g.notifyUntil, k)
			}
		}
	}
	if exp, ok := g.notifyUntil[key]; ok && exp > nowSec {
		return false
	}
	g.notifyUntil[key] = nowSec + float64(max(1, intervalSec))
	return true
}

func shouldRunSecondary(mode, recheckMode string) bool {
	eff := mode
	if eff == "audit" {
		eff = "balanced"
	}
	if eff == "off" || recheckMode == "off" {
		return false
	}
	switch recheckMode {
	case "all":
		return true
	case "strict":
		return eff == "strict"
	case "balanced_strict":
		return eff == "balanced" || eff == "strict"
	default:
		return false
	}
}

func (g *RecognitionGuard) runSecondaryDualRoute(ctx context.Context, cfg Config, sub *SubscribeRecord, cand RecognitionCandidate) secondaryRouteResult {
	if ctx != nil && ctx.Err() != nil {
		return secondaryRouteResult{Status: "skipped"}
	}
	if g.api == nil || !shouldRunSecondary(cfg.RecognitionGuardMode, cfg.RecognitionGuardTMDBRecheckMode) {
		return secondaryRouteResult{Status: "skipped"}
	}
	mt := firstNonEmpty(cand.MediaType, resolveSubscribeMediaType(sub))
	year := cand.Year
	if year <= 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(sub.Year)); err == nil {
			year = n
		}
	}
	season := subscribeSeasonInt(sub)
	if cand.Season != nil {
		season = *cand.Season
	}
	var customWords []string
	for _, line := range strings.Split(strings.ReplaceAll(sub.CustomWords, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			customWords = append(customWords, t)
		}
	}
	runRoute := func(route, title, subtitle string) secondaryRouteResult {
		rawKey := strings.Join([]string{
			"v2", strconv.FormatInt(sub.ID, 10), route,
			strings.Join(strings.Fields(title), " "),
			strings.Join(strings.Fields(subtitle), " "),
			strings.Join(customWords, "\n"),
			mt,
			strconv.Itoa(year),
			strconv.Itoa(season),
			subscribeEpisodeGroup(sub),
		}, "\n")
		sum := sha1.Sum([]byte(rawKey))
		ck := hex.EncodeToString(sum[:])
		if cached, ok := g.cache.Get(ck); ok {
			return cached
		}
		mi, err := g.api.RecognizeTitle(ctx, title, subtitle, mt)
		if err != nil {
			res := secondaryRouteResult{Status: "failed", Failure: RedactAuditText(err.Error())}
			// 宿主 v1.0.17 (#552) 明确要求元数据瞬时异常（Degraded=true）不得负缓存；
			// 仅该类降级失败不写入二次识别缓存，下一次评估会重新尝试识别并争取恢复。
			// 其他识别失败与确认无匹配(empty)继续按上游语义缓存；上下文超时/取消不写负缓存。
			if !isRecognizeDegradedError(err) && (ctx == nil || ctx.Err() == nil) {
				g.cache.Put(ck, res)
			}
			return res
		}
		if mi == nil || (mi.TMDBID <= 0 && mi.DoubanID == "") {
			res := secondaryRouteResult{Status: "empty"}
			g.cache.Put(ck, res)
			return res
		}
		res := secondaryRouteResult{Status: "recognized", TMDBID: mi.TMDBID, DoubanID: mi.DoubanID}
		g.cache.Put(ck, res)
		return res
	}

	routes := []secondaryRouteResult{runRoute("title", cand.Title, cand.Description)}
	subtitle := cand.Description
	if strings.TrimSpace(subtitle) == "" {
		routes = append(routes, secondaryRouteResult{Status: "skipped"})
	} else {
		promoted, _ := sanitizePromotedSubtitle(subtitle)
		parts := make([]string, 0, 2)
		if cand.Title != "" {
			parts = append(parts, cand.Title)
		}
		if promoted != "" {
			parts = append(parts, promoted)
		}
		routeTitle := strings.TrimSpace(strings.Join(parts, " "))
		if promoted == "" || normalizeRouteText(routeTitle) == normalizeRouteText(cand.Title) {
			routes = append(routes, secondaryRouteResult{Status: "skipped"})
		} else {
			// title_subtitle 路由保留原始副标题作为 route_subtitle（对齐上游 _run_title_subtitle_route）
			routes = append(routes, runRoute("title_subtitle", routeTitle, subtitle))
		}
	}

	var recognized []secondaryRouteResult
	for _, r := range routes {
		if r.Status == "recognized" {
			recognized = append(recognized, r)
		}
	}
	if len(recognized) > 0 {
		// Target match takes priority（仅按规范主身份匹配，不用非 TMDB 订阅残留 TMDBID 或辅助豆瓣 ID）
		targetTMDB := subscribeTMDBID(sub)
		targetDouban := ""
		if src, id := subscribeMediaIdentity(sub); src == "douban" {
			targetDouban = id
		}
		for _, r := range recognized {
			if (targetTMDB > 0 && r.TMDBID == targetTMDB) || (targetDouban != "" && r.DoubanID == targetDouban) {
				return r
			}
		}
		return recognized[0]
	}
	var failures []string
	for _, r := range routes {
		if r.Status == "failed" && r.Failure != "" {
			failures = append(failures, r.Failure)
		}
	}
	if len(failures) > 0 {
		return secondaryRouteResult{Status: "failed", Failure: strings.Join(failures, "; ")}
	}
	for _, r := range routes {
		if r.Status == "empty" {
			return secondaryRouteResult{Status: "empty"}
		}
	}
	return secondaryRouteResult{Status: "not_run"}
}

func normalizeRouteText(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// EvaluateSingle executes the full 9-step heuristic pipeline for a candidate.
func (g *RecognitionGuard) EvaluateSingle(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, fullEps []TMDBEpisode, cand RecognitionCandidate) RecognitionDecision {
	if cfg.RecognitionGuardMode == "off" || sub == nil {
		return RecognitionDecision{Action: "allow", WouldAction: "allow", FinalAction: "allow", Code: "off", Risk: "none"}
	}
	st := ParseRecognitionStrategy(cfg.RecognitionGuardMode, cfg.RecognitionGuardCustomConfig)
	dec := g.decideEnabled(ctx, cfg, st, sub, mi, fullEps, cand)
	dec.WouldAction = dec.FinalAction
	if st.Mode == "audit" {
		if dec.WouldAction != "allow" {
			dec.FinalAction = "observe"
		} else {
			dec.FinalAction = "allow"
		}
	}
	return dec
}

// FilterBatch evaluates a slice of candidates and applies empty-pool soft_block recovery.
func (g *RecognitionGuard) FilterBatch(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo, fullEps []TMDBEpisode, cands []RecognitionCandidate) ([]RecognitionCandidate, []RecognitionDecision, bool) {
	if cfg.RecognitionGuardMode == "off" || len(cands) == 0 {
		return cands, nil, false
	}
	st := ParseRecognitionStrategy(cfg.RecognitionGuardMode, cfg.RecognitionGuardCustomConfig)
	decisions := make([]RecognitionDecision, len(cands))
	var retained []RecognitionCandidate
	for i, c := range cands {
		d := g.EvaluateSingle(ctx, cfg, sub, mi, fullEps, c)
		decisions[i] = d
		if d.FinalAction != "block" && d.FinalAction != "soft_block" {
			retained = append(retained, c)
		}
	}
	fallbackApplied := false
	if len(retained) == 0 && len(decisions) > 0 {
		var recovered []RecognitionCandidate
		for i := range decisions {
			if decisions[i].FinalAction == "soft_block" && st.IsRecoverable(decisions[i].Code) {
				decisions[i].FinalAction = "observe"
				recovered = append(recovered, cands[i])
			}
		}
		if len(recovered) > 0 {
			retained = recovered
			fallbackApplied = true
		}
	}
	return retained, decisions, fallbackApplied
}

func (g *RecognitionGuard) decideEnabled(ctx context.Context, cfg Config, st RecognitionStrategy, sub *SubscribeRecord, mi *MediaInfo, fullEps []TMDBEpisode, cand RecognitionCandidate) RecognitionDecision {
	text := strings.Join([]string{cand.Title, cand.Description, cand.Category}, " ")
	if len(cand.Episodes) == 0 {
		cand.Episodes = parseTitleEpisodes(cand.Title + " " + cand.Description)
	}
	if cand.Year == 0 {
		if m := reRecYearInText.FindStringSubmatch(text); len(m) == 2 {
			cand.Year, _ = strconv.Atoi(m[1])
		}
	}
	if cand.Season == nil {
		if reRecSpecialSeason.MatchString(text) {
			z := 0
			cand.Season = &z
			cand.SeasonKind = "special"
		} else if m := reRecSeasonInText.FindStringSubmatch(text); len(m) == 2 {
			if sn, err := strconv.Atoi(m[1]); err == nil {
				cand.Season = &sn
				if sn == 0 {
					cand.SeasonKind = "special"
				} else {
					cand.SeasonKind = "main"
				}
			}
		}
	} else if cand.SeasonKind == "" {
		if *cand.Season == 0 {
			cand.SeasonKind = "special"
		} else {
			cand.SeasonKind = "main"
		}
	}

	allowMatch := st.MatchFirst("allow", text)
	mt := resolveSubscribeMediaType(sub)
	// 上游 RecognitionTarget.season 直接取 subscribe.season（缺失即为 None），不补默认 S1。
	targetSeason := sub.Season
	// 上游 RecognitionTarget.tmdb_id 来自 subscribe_tmdb_id（仅 TMDB 主身份），douban_id 仅在主身份为豆瓣时取值；
	// 非 TMDB 主身份订阅遗留的 tmdbid 字段或辅助 doubanid 不得参与显式错配硬否决或 trusted_same 放行。
	targetTMDB := subscribeTMDBID(sub)
	targetDouban := ""
	if src, id := subscribeMediaIdentity(sub); src == "douban" {
		targetDouban = id
	}
	trustedSame := cand.CandidateRecognized && !cand.MediaInfoIsTarget &&
		(cand.MatchSource == "tmdbid" || cand.MatchSource == "doubanid") &&
		((targetTMDB > 0 && (cand.ExplicitTMDBID == targetTMDB || cand.RecognizedTMDBID == targetTMDB)) ||
			(targetDouban != "" && (cand.ExplicitDoubanID == targetDouban || cand.RecognizedDoubanID == targetDouban)))

	hardVeto := func(code, reason string) RecognitionDecision {
		return RecognitionDecision{Action: "block", FinalAction: "block", Code: code, Reason: reason, Risk: "hard_block"}
	}

	// Step 1: hard_block keyword
	if hb := st.MatchFirst("hard_block", text); hb != "" {
		return hardVeto("user_hard_block", "命中 hard_block 关键字")
	}

	// Step 2: Explicit ID mismatch（allow 关键字仅作为抵消证据）
	idMismatchReason := func(reason string) string {
		if allowMatch != "" {
			return reason + "，allow 关键字仅作为抵消证据"
		}
		return reason
	}
	if targetTMDB > 0 && cand.ExplicitTMDBID > 0 && cand.ExplicitTMDBID != targetTMDB {
		return hardVeto("tmdb_id_mismatch", idMismatchReason(fmt.Sprintf("候选显式 TMDB ID %d 与订阅目标 %d 不一致", cand.ExplicitTMDBID, targetTMDB)))
	}
	if targetDouban != "" && cand.ExplicitDoubanID != "" && cand.ExplicitDoubanID != targetDouban {
		return hardVeto("douban_id_mismatch", idMismatchReason(fmt.Sprintf("候选显式豆瓣 ID %s 与订阅目标 %s 不一致", cand.ExplicitDoubanID, targetDouban)))
	}

	// Step 3: Target range check
	var softEvidence []RecognitionDecision
	if mt == MediaTypeTV {
		var targetEps []int
		rangeConf := "high"
		if isFullBestVersionSub(sub) {
			// 上游 build_target 仅在 subscribe_tmdb_id 非空且查询到分集时赋予 high range_confidence。
			if subscribeTMDBID(sub) > 0 && len(fullEps) > 0 {
				for _, e := range fullEps {
					if e.EpisodeNumber > 0 {
						targetEps = append(targetEps, e.EpisodeNumber)
					}
				}
			}
			if len(targetEps) == 0 {
				rangeConf = "unknown"
			}
		} else {
			targetEps = targetEpisodeRange(sub)
			if len(targetEps) == 0 {
				rangeConf = "unknown"
			}
		}
		if rangeConf == "unknown" && len(targetEps) == 0 {
			softEvidence = append(softEvidence, RecognitionDecision{
				Action: "fail_open", FinalAction: "fail_open", Code: "target_range_unknown",
				Reason: "目标范围不可用，范围 veto fail-open", Risk: "fail_open",
			})
		} else if len(targetEps) > 0 {
			// Season conflict
			if targetSeason != nil && cand.Season != nil && !(*targetSeason == 0 && cand.SeasonKind == "special") && *targetSeason != *cand.Season {
				return hardVeto("target_range_not_covered", "候选季与订阅目标季不一致")
			}
			if len(cand.Episodes) > 0 {
				isSpecialOverlap := targetSeason != nil && *targetSeason == 0 && cand.SeasonKind == "special" && intsIntersect(targetEps, cand.Episodes)
				if !isSpecialOverlap {
					if !intsIntersect(targetEps, cand.Episodes) {
						return hardVeto("target_range_not_covered", "候选集数范围与订阅目标完全不相交")
					}
					if len(cand.Episodes) >= max(len(targetEps)*3, len(targetEps)+24) && isIntSubset(targetEps, cand.Episodes) {
						act := st.ActionFor("target_range_oversized")
						softEvidence = append(softEvidence, RecognitionDecision{
							Action: act, FinalAction: act, Code: "target_range_oversized",
							Reason: "候选全集范围明显大于本次目标窗口",
						})
					}
				}
			}
		}
	}

	// Step 4: Animation vs Live-Action conflict
	if targetShape(mi) == "animation" {
		liveHit := st.MatchFirst("live_action", text)
		if liveHit == "" {
			for _, fb := range []string{"真人版", "实拍版", "真人剧"} {
				if strings.Contains(text, fb) {
					liveHit = fb
					break
				}
			}
		}
		if liveHit != "" {
			return hardVeto("animation_live_action_conflict", fmt.Sprintf("动画目标命中真人实拍信号：%s", liveHit))
		}
	}

	// Step 5: Media type conflict (TV vs Movie)
	epSignal := len(cand.Episodes) > 0 || reRecEpisodeSignal.MatchString(text)
	movieHit := st.MatchFirst("movie", text)
	if movieHit == "" {
		for _, fb := range []string{"电影版", "剧场版", "劇場版"} {
			if strings.Contains(text, fb) {
				movieHit = fb
				break
			}
		}
	}
	if mt == MediaTypeTV && movieHit != "" && !epSignal {
		return hardVeto("series_movie_conflict", fmt.Sprintf("剧集目标命中电影版资源信号：%s", movieHit))
	}
	if mt == MediaTypeMovie && !trustedSame && epSignal {
		return hardVeto("movie_series_conflict", "电影目标命中剧集资源信号")
	}

	// Step 6: Trusted same identity fast allow
	if trustedSame {
		// 上游 _decision 默认 risk="none"（仅 allow_match 的 user_allow 使用 risk="allow"）。
		return RecognitionDecision{Action: "allow", FinalAction: "allow", Code: "candidate_same_identity", Reason: "候选识别身份与订阅目标一致", Risk: "none"}
	}

	// Step 7: Soft / policy evidence collection
	// 7b: keywords.block
	if blk := st.MatchFirst("block", text); blk != "" {
		act := st.ActionFor("user_block")
		softEvidence = append(softEvidence, RecognitionDecision{
			Action: act, FinalAction: act, Code: "user_block", Reason: "命中 block 关键字",
		})
	}
	// 7c: Secondary dual-route recognition
	sec := g.runSecondaryDualRoute(ctx, cfg, sub, cand)
	switch sec.Status {
	case "failed":
		failReason := "二次识别失败，按 fail-open 放行"
		if sec.Failure != "" {
			failReason = fmt.Sprintf("%s：%s", failReason, sec.Failure)
		}
		softEvidence = append(softEvidence, RecognitionDecision{
			Action: "fail_open", FinalAction: "fail_open", Code: "secondary_recognition_fail_open",
			Reason: failReason, Risk: "fail_open",
		})
	case "empty":
		softEvidence = append(softEvidence, RecognitionDecision{
			Action: "fail_open", FinalAction: "fail_open", Code: "secondary_recognition_fail_open",
			Reason: "二次识别无结果，按 fail-open 放行", Risk: "fail_open",
		})
	case "recognized":
		conflict := (targetTMDB > 0 && sec.TMDBID > 0 && sec.TMDBID != targetTMDB) ||
			(targetDouban != "" && sec.DoubanID != "" && sec.DoubanID != targetDouban)
		if conflict {
			aliases := buildTargetAliases(sub, mi)
			strongCN := false
			for al, strength := range aliases {
				if strength != "weak" && hasCJK(al) && strings.Contains(text, al) {
					strongCN = true
					break
				}
			}
			if strongCN {
				softEvidence = append(softEvidence, RecognitionDecision{
					Action: "observe", FinalAction: "observe", Code: "secondary_identity_conflict_with_alias",
					Reason: "二次识别不一致但候选含目标中文别名",
				})
			} else {
				act := st.ActionFor("secondary_identity_conflict")
				softEvidence = append(softEvidence, RecognitionDecision{
					Action: act, FinalAction: act, Code: "secondary_identity_conflict",
					Reason: "二次识别结果与订阅目标不一致",
				})
			}
		}
	}
	// 7d: Missing year
	if cand.Year == 0 {
		act := st.ActionFor("missing_year")
		softEvidence = append(softEvidence, RecognitionDecision{
			Action: act, FinalAction: act, Code: "missing_year", Reason: "候选缺少年份，按当前模式记录",
		})
	}

	// Step 8: Combine soft evidence
	if len(softEvidence) > 0 {
		var failOpens, nonFailOpens []RecognitionDecision
		hasIndepRisk := false
		for _, item := range softEvidence {
			if item.Action == "fail_open" {
				failOpens = append(failOpens, item)
			} else {
				nonFailOpens = append(nonFailOpens, item)
				canCounter := item.Code == "missing_year" && item.Action == "block" && st.ExplicitActions["missing_year"] == ""
				if (item.Action == "soft_block" || item.Action == "block") && !canCounter {
					hasIndepRisk = true
				}
			}
		}
		var primary RecognitionDecision
		if len(failOpens) > 0 && !hasIndepRisk {
			primary = failOpens[0]
		} else {
			sev := map[string]int{"allow": 0, "observe": 1, "soft_block": 2, "block": 3}
			primary = nonFailOpens[0]
			for _, item := range nonFailOpens[1:] {
				if sev[item.Action] > sev[primary.Action] {
					primary = item
				}
			}
		}
		if allowMatch != "" && primary.Action != "block" {
			return RecognitionDecision{
				Action: "allow", FinalAction: "allow", Code: "user_allow",
				Reason: "命中 allow 关键字", Risk: "allow",
			}
		}
		switch primary.Action {
		case "block":
			primary.Risk = "policy_block"
		case "soft_block":
			primary.Risk = "soft_block"
		case "observe":
			primary.Risk = "observe"
		case "fail_open":
			primary.Risk = "fail_open"
		default:
			primary.Risk = "allow"
		}
		primary.FinalAction = primary.Action
		return primary
	}

	// Step 9: Default allow
	if allowMatch != "" {
		return RecognitionDecision{Action: "allow", FinalAction: "allow", Code: "user_allow", Reason: "命中 allow 关键字", Risk: "allow"}
	}
	return RecognitionDecision{Action: "allow", FinalAction: "allow", Code: "allow", Reason: "未命中风险证据", Risk: "none"}
}
