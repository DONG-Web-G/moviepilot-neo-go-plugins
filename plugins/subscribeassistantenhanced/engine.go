package main

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	highRiskEpisodeThreshold = 80
	maxVolatilityHistorySize = 20
	siteEvidenceTTLHours     = 24
	siteAppliedMinHours      = 6
	siteAppliedMaxHours      = 24
)

var reSiteCompleteHint = regexp.MustCompile(`(?i)\b(?:complete|completed|end|ended)\b|完结|全集|全\s*\d+\s*集`)

// ==================== 1. SeasonScope & High-Risk Detection (engine/scope.py) ====================

func buildSeasonScope(ctx context.Context, api HostAPI, sub *SubscribeRecord, mi *MediaInfo, preloadedEps []TMDBEpisode) SeasonScope {
	scope := SeasonScope{
		TMDBID:         subscribeTMDBID(sub),
		Season:         subscribeSeason(sub),
		EpisodeGroupID: subscribeEpisodeGroup(sub),
		Source:         "tmdb_unavailable",
	}
	if scope.TMDBID > 0 && scope.Season != nil {
		var eps []TMDBEpisode
		if preloadedEps != nil {
			eps = preloadedEps
		} else if api != nil {
			if fetched, err := api.FetchTMDBEpisodes(ctx, scope.TMDBID, *scope.Season, scope.EpisodeGroupID); err == nil {
				eps = fetched
			}
		}
		scope.Episodes = eps
		scope.Total = len(eps)
		if scope.EpisodeGroupID != "" {
			scope.Source = "episode_group"
		} else {
			scope.Source = "main_season"
		}
	}
	scope.HighRisk = detectScopeHighRisk(scope, mi)
	return scope
}

func detectScopeHighRisk(scope SeasonScope, mi *MediaInfo) bool {
	// Rule 1: Ultra-long / absolute-numbered season
	if len(scope.Episodes) >= highRiskEpisodeThreshold {
		return true
	}
	// Rule 2: mid_season marker before the last episode
	if len(scope.Episodes) > 1 {
		for _, ep := range scope.Episodes[:len(scope.Episodes)-1] {
			if strings.EqualFold(ep.EpisodeType, "mid_season") {
				return true
			}
		}
	}
	// Rule 3: Single finale NOT at the end of scope.Episodes (split-cour)
	finaleIdx := -1
	finaleCount := 0
	for i, ep := range scope.Episodes {
		if strings.EqualFold(ep.EpisodeType, "finale") {
			finaleIdx = i
			finaleCount++
		}
	}
	if finaleCount == 1 && finaleIdx != len(scope.Episodes)-1 {
		return true
	}
	// Rule 4: Multiple production episode groups (type == 7)
	if mi != nil && mi.ProductionGrpCnt >= 2 {
		return true
	}
	return false
}

// ==================== 2. Signals M / E / I & Scope Helpers (engine/signals.py) ====================

func scopeLastAiredEpisode(episodes []TMDBEpisode, today time.Time) *TMDBEpisode {
	var best *TMDBEpisode
	var bestDate time.Time
	for i := range episodes {
		d, ok := parseDateOnly(episodes[i].AirDate)
		if !ok || d.After(today) {
			continue
		}
		if best == nil || d.After(bestDate) || (d.Equal(bestDate) && episodes[i].EpisodeNumber > best.EpisodeNumber) {
			cp := episodes[i]
			best = &cp
			bestDate = d
		}
	}
	return best
}

func allScopeEpisodesAired(scope SeasonScope, today time.Time) bool {
	if len(scope.Episodes) == 0 {
		return false
	}
	for _, ep := range scope.Episodes {
		d, ok := parseDateOnly(ep.AirDate)
		if !ok || d.After(today) {
			return false
		}
	}
	return true
}

func scopeFutureEpisodes(scope SeasonScope, today time.Time) []TMDBEpisode {
	lastAired := scopeLastAiredEpisode(scope.Episodes, today)
	var out []TMDBEpisode
	for _, ep := range scope.Episodes {
		d, ok := parseDateOnly(ep.AirDate)
		if ok && d.After(today) {
			out = append(out, ep)
			continue
		}
		if !ok && ep.EpisodeNumber > 0 && lastAired != nil && ep.EpisodeNumber > lastAired.EpisodeNumber {
			out = append(out, ep)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		di, oki := parseDateOnly(out[i].AirDate)
		dj, okj := parseDateOnly(out[j].AirDate)
		if oki && okj && !di.Equal(dj) {
			return di.Before(dj)
		}
		if oki != okj {
			return oki
		}
		return out[i].EpisodeNumber < out[j].EpisodeNumber
	})
	return out
}

func hasScopeFutureEpisode(scope SeasonScope, today time.Time) bool {
	return len(scopeFutureEpisodes(scope, today)) > 0
}

func hasScopeFinale(scope SeasonScope, today time.Time) bool {
	if len(scope.Episodes) == 0 {
		return false
	}
	finaleIdx := -1
	finaleCount := 0
	for i, ep := range scope.Episodes {
		if strings.EqualFold(ep.EpisodeType, "finale") {
			finaleIdx = i
			finaleCount++
		}
	}
	if finaleCount != 1 || finaleIdx != len(scope.Episodes)-1 {
		return false
	}
	d, ok := parseDateOnly(scope.Episodes[finaleIdx].AirDate)
	return ok && !d.After(today)
}

func checkMSignal(scope SeasonScope, today time.Time) *CompletionSignal {
	last := scopeLastAiredEpisode(scope.Episodes, today)
	if last != nil && strings.EqualFold(last.EpisodeType, "mid_season") {
		return &CompletionSignal{
			Completed:     false,
			Confidence:    ConfidenceNone,
			Stable:        true,
			Signals:       []string{"M:mid_season"},
			Reason:        "最后已播集为 mid_season，阶段中场",
			ScopeTotal:    scope.Total,
			ScopeHighRisk: scope.HighRisk,
		}
	}
	return nil
}

func checkESignal(mi *MediaInfo, scope SeasonScope, today time.Time) *CompletionSignal {
	// 上游 status 读取自 mediainfo.tmdb_info；tmdb_info 缺失（TMDBFound=false）时不能凭其它来源残留 status 判完结。
	if mi != nil && mi.TMDBFound {
		st := strings.TrimSpace(mi.Status)
		if st == "Ended" || st == "Canceled" {
			return &CompletionSignal{
				Completed:     true,
				Confidence:    ConfidenceHigh,
				Stable:        true,
				Signals:       []string{"E:" + strings.ToLower(st)},
				Reason:        "status=" + st,
				ScopeTotal:    scope.Total,
				ScopeHighRisk: scope.HighRisk,
			}
		}
	}
	if hasScopeFinale(scope, today) && !hasScopeFutureEpisode(scope, today) {
		return &CompletionSignal{
			Completed:     true,
			Confidence:    ConfidenceHigh,
			Stable:        true,
			Signals:       []string{"E:finale"},
			Reason:        "目标范围末集有 finale 标记",
			ScopeTotal:    scope.Total,
			ScopeHighRisk: scope.HighRisk,
		}
	}
	return nil
}

func checkISignal(mi *MediaInfo, scope SeasonScope, cooldownDays int, highRisk bool, today time.Time) *CompletionSignal {
	if mi == nil || !mi.TMDBFound {
		return nil
	}
	if hasScopeFutureEpisode(scope, today) {
		return nil
	}
	seasonNum := 0
	if scope.Season != nil {
		seasonNum = *scope.Season
	}
	// I-1: Next season exists
	for _, s := range mi.Seasons {
		if s.SeasonNumber > seasonNum {
			return &CompletionSignal{
				Completed:     true,
				Confidence:    ConfidenceMedium,
				Stable:        true,
				Signals:       []string{"I:next_season"},
				Reason:        fmt.Sprintf("TMDB 存在 S%d", s.SeasonNumber),
				ScopeTotal:    scope.Total,
				ScopeHighRisk: scope.HighRisk,
			}
		}
	}
	// I-2: last_episode_to_air belongs to a later season
	if mi.LastEpisodeToAir != nil && mi.LastEpisodeToAir.SeasonNumber > seasonNum {
		return &CompletionSignal{
			Completed:     true,
			Confidence:    ConfidenceMedium,
			Stable:        true,
			Signals:       []string{"I:last_ep_beyond"},
			Reason:        fmt.Sprintf("last_episode_to_air 属于 S%d", mi.LastEpisodeToAir.SeasonNumber),
			ScopeTotal:    scope.Total,
			ScopeHighRisk: scope.HighRisk,
		}
	}
	// High-risk scopes never emit low-confidence I
	if highRisk || scope.HighRisk {
		return nil
	}
	// I-3: All scope episodes aired
	if allScopeEpisodesAired(scope, today) {
		return &CompletionSignal{
			Completed:     true,
			Confidence:    ConfidenceLow,
			Stable:        true,
			Signals:       []string{"I:all_aired"},
			Reason:        "目标范围内所有集已播且未发现后续集",
			ScopeTotal:    scope.Total,
			ScopeHighRisk: scope.HighRisk,
		}
	}
	// I-4: Cooldown elapsed strictly > cooldownDays
	if last := scopeLastAiredEpisode(scope.Episodes, today); last != nil {
		if d, ok := parseDateOnly(last.AirDate); ok && daysBetween(today, d) > cooldownDays {
			return &CompletionSignal{
				Completed:     true,
				Confidence:    ConfidenceLow,
				Stable:        true,
				Signals:       []string{"I:cooldown"},
				Reason:        fmt.Sprintf("最后集播出超 %d 天，未发现后续集", cooldownDays),
				ScopeTotal:    scope.Total,
				ScopeHighRisk: scope.HighRisk,
			}
		}
	}
	return nil
}

// ==================== 3. Airing Cadence (Signal G, engine/cadence.py) ====================

func checkCadenceExpired(episodes []TMDBEpisode, multiplier float64, minWindowDays, minEpisodes int, today time.Time) bool {
	var aired []time.Time
	for _, ep := range episodes {
		if d, ok := parseDateOnly(ep.AirDate); ok && !d.After(today) {
			aired = append(aired, d)
		}
	}
	if len(aired) < minEpisodes {
		return false
	}
	sort.Slice(aired, func(i, j int) bool { return aired[i].Before(aired[j]) })
	var intervals []int
	for i := 0; i < len(aired)-1; i++ {
		if iv := daysBetween(aired[i+1], aired[i]); iv > 0 {
			intervals = append(intervals, iv)
		}
	}
	if len(intervals) == 0 {
		return false
	}
	sort.Ints(intervals)
	var median float64
	n := len(intervals)
	if n%2 == 1 {
		median = float64(intervals[n/2])
	} else {
		median = float64(intervals[n/2-1]+intervals[n/2]) / 2.0
	}
	windowDays := math.Max(median*multiplier, float64(minWindowDays))
	lastAired := aired[len(aired)-1]
	deadline := lastAired.AddDate(0, 0, int(math.Floor(windowDays)))
	return today.After(deadline)
}

func evalCadenceExpired(scope SeasonScope, cfg Config, today time.Time) bool {
	if scope.HighRisk {
		return allScopeEpisodesAired(scope, today) && !hasScopeFutureEpisode(scope, today)
	}
	if !cfg.CadenceEnabled {
		return false
	}
	return checkCadenceExpired(scope.Episodes, cfg.CadenceMultiplier, cfg.CadenceMinWindowDays, cfg.CadenceMinEpisodes, today)
}

// ==================== 4. Volatility Tracker (Signal F, engine/volatility.py) ====================

// ensureVolatilityChangeState rebuilds persisted change state from legacy sample lists
// (mirrors volatility._ensure_change_state), so old entries keep their unstable window after upgrade.
func ensureVolatilityChangeState(entry *VolatilityEntry, windowSec float64) {
	if entry == nil || entry.LastTotal > 0 || len(entry.Records) == 0 {
		return
	}
	entry.LastTotal = entry.Records[len(entry.Records)-1].Total
	var lastChangedAt float64
	prev := entry.Records[0].Total
	before, after := 0, 0
	for _, r := range entry.Records[1:] {
		if r.Total != prev {
			lastChangedAt = r.TS
			before, after = prev, r.Total
		}
		prev = r.Total
	}
	if lastChangedAt <= 0 {
		return
	}
	entry.LastTotalChangedAt = lastChangedAt
	entry.UnstableUntil = lastChangedAt + windowSec
	entry.LastTotalBeforeChange = before
	entry.LastTotalAfterChange = after
	if after < before {
		entry.LastTotalChangeDirection = "down"
	} else {
		entry.LastTotalChangeDirection = "up"
	}
}

func recordVolatility(ctx context.Context, store *TaskStore, total int, sub *SubscribeRecord, windowSec float64, now float64) {
	if total <= 0 || sub == nil || sub.ID <= 0 || store == nil {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	_ = store.UpdateVolatility(ctx, func(m map[string]VolatilityEntry) bool {
		entry, exists := m[sid]
		if !exists || (entry.Identity != nil && !entry.Identity.Equals(ident)) {
			entry = VolatilityEntry{Identity: &ident}
		} else if entry.Identity == nil {
			entry.Identity = &ident
		}
		// Keep only positive samples
		var cleaned []VolatilitySample
		for _, r := range entry.Records {
			if r.Total > 0 {
				cleaned = append(cleaned, r)
			}
		}
		entry.Records = cleaned
		ensureVolatilityChangeState(&entry, windowSec)
		if entry.LastTotalChangedAt > 0 {
			entry.UnstableUntil = entry.LastTotalChangedAt + windowSec
		}
		lastTotal := entry.LastTotal
		if lastTotal > 0 && lastTotal != total {
			entry.LastTotalChangedAt = now
			entry.UnstableUntil = now + windowSec
			entry.LastTotalBeforeChange = lastTotal
			entry.LastTotalAfterChange = total
			if total < lastTotal {
				entry.LastTotalChangeDirection = "down"
			} else {
				entry.LastTotalChangeDirection = "up"
			}
		}
		entry.LastTotal = total
		entry.Records = append(entry.Records, VolatilitySample{Total: total, TS: now})
		if len(entry.Records) > maxVolatilityHistorySize {
			entry.Records = entry.Records[len(entry.Records)-maxVolatilityHistorySize:]
		}
		m[sid] = entry
		return true
	})
}

func checkVolatilityStable(ctx context.Context, store *TaskStore, sub *SubscribeRecord, windowSec float64, now float64) (stable bool, dir string, detail string) {
	if sub == nil || sub.ID <= 0 || store == nil {
		return true, "", ""
	}
	sid := strconv.FormatInt(sub.ID, 10)
	all := store.ReadVolatility(ctx)
	entry, ok := all[sid]
	if !ok {
		return true, "", ""
	}
	ident := makeSubscribeIdentity(sub)
	if entry.Identity != nil && !entry.Identity.Equals(ident) {
		_ = store.UpdateVolatility(ctx, func(m map[string]VolatilityEntry) bool {
			delete(m, sid)
			return true
		})
		return true, "", ""
	}
	effectiveUntil := entry.UnstableUntil
	if entry.LastTotalChangedAt > 0 {
		effectiveUntil = entry.LastTotalChangedAt + windowSec
	}
	if effectiveUntil > 0 && effectiveUntil >= now {
		after := entry.LastTotalAfterChange
		if after <= 0 {
			after = entry.LastTotal
		}
		d := ""
		if entry.LastTotalBeforeChange > 0 && after > 0 {
			d = fmt.Sprintf("%d -> %d", entry.LastTotalBeforeChange, after)
		}
		return false, entry.LastTotalChangeDirection, d
	}
	// Fallback over sliding window samples
	var recent []VolatilitySample
	for _, r := range entry.Records {
		if r.Total > 0 && r.TS >= now-windowSec {
			recent = append(recent, r)
		}
	}
	if len(recent) <= 1 {
		return true, "", ""
	}
	first := recent[0].Total
	prev := first
	var lastBefore, lastAfter int
	for _, r := range recent[1:] {
		if r.Total != prev {
			lastBefore = prev
			lastAfter = r.Total
			prev = r.Total
		}
	}
	if lastAfter == 0 {
		return true, "", ""
	}
	direction := "up"
	if lastAfter < lastBefore {
		direction = "down"
	}
	return false, direction, fmt.Sprintf("%d -> %d", lastBefore, lastAfter)
}

// ==================== 5. Proximity & Local Completion (engine/proximity.py & local.py) ====================

func assessCompletionProximity(episodes []TMDBEpisode, total int, missingCount *int, today time.Time, completionCheck bool) (near bool, reasons []string) {
	totalCount := total
	if totalCount <= 0 {
		totalCount = len(episodes)
	}
	airedCount := 0
	for _, ep := range episodes {
		if d, ok := parseDateOnly(ep.AirDate); ok && !d.After(today) {
			airedCount++
		}
	}
	airedRatio := 0.0
	if totalCount > 0 {
		airedRatio = float64(airedCount) / float64(totalCount)
	}
	if totalCount >= 3 && airedRatio >= 0.8 {
		reasons = append(reasons, "aired_ratio")
	}
	if len(episodes) > 0 {
		if lastD, ok := parseDateOnly(episodes[len(episodes)-1].AirDate); ok {
			if !today.Before(lastD.AddDate(0, 0, -3)) {
				reasons = append(reasons, "last_air_date")
			}
		}
	}
	if missingCount != nil && totalCount >= 3 && *missingCount <= 2 {
		reasons = append(reasons, "few_remaining")
	}
	if completionCheck {
		reasons = append(reasons, "completion_check")
	}
	return len(reasons) > 0, reasons
}

func firstBlockingFutureEpisode(sub *SubscribeRecord, scope SeasonScope, today time.Time) *TMDBEpisode {
	targetSet := intSliceToSet(targetEpisodeRange(sub))
	for _, ep := range scopeFutureEpisodes(scope, today) {
		if ep.EpisodeNumber <= 0 || len(targetSet) == 0 || !targetSet[ep.EpisodeNumber] {
			cp := ep
			return &cp
		}
	}
	return nil
}

func formatFutureBlockedReason(ep *TMDBEpisode) string {
	if ep == nil {
		return ""
	}
	epLabel := "未知集号"
	if ep.EpisodeNumber > 0 {
		epLabel = fmt.Sprintf("E%d", ep.EpisodeNumber)
	}
	air := nonEmptyOr(ep.AirDate, "未知")
	return fmt.Sprintf("TMDB 已存在目标范围外的后续集（%s，播出日期：%s）", epLabel, air)
}

// resolveSubscribeMissing mirrors MoviePilot SubscribeChain.resolve_subscribe_missing:
// query whether the current subscription target still has missing episodes without
// touching subscription state. It combines media-library presence, download history
// (note) and best-version episode priorities, and uses the effective TMDB season total
// for auto-total TV subscriptions.
func resolveSubscribeMissing(ctx context.Context, api HostAPI, sub *SubscribeRecord, mi *MediaInfo, scopeEpisodes []TMDBEpisode, bestVersionAcceptDownloaded bool) (bool, string) {
	if sub == nil {
		return false, "订阅对象为空"
	}
	mt := resolveSubscribeMediaType(sub)
	if mt != MediaTypeTV && mt != MediaTypeMovie {
		return false, "订阅媒体类型无效"
	}
	if api == nil {
		return false, "缺少主程序缺集查询入口"
	}
	effectiveTotal := resolveEffectiveTotalEpisode(sub, mi, scopeEpisodes)
	startEpisode := sub.StartEpisode
	if startEpisode <= 0 {
		startEpisode = 1
	}

	if !sub.BestVersion {
		if mt == MediaTypeMovie {
			if exists, _, _, err := api.CheckMediaExists(ctx, sub); err == nil && exists {
				return true, ""
			}
			if hasMovieDownloadedNote(sub) {
				return true, ""
			}
			return false, "主程序缺集口径未满足"
		}
		if effectiveTotal < startEpisode {
			return false, "目标范围无效"
		}
		probe := *sub
		probe.TotalEpisode = effectiveTotal
		exists, _, missing, err := api.CheckMediaExists(ctx, &probe)
		if err != nil {
			return false, "主程序缺集查询失败"
		}
		if exists {
			return true, ""
		}
		if len(missing) == 0 {
			return false, "主程序缺集口径未满足"
		}
		downloaded := subscribeNoteEpisodes(sub)
		remaining := 0
		for _, ep := range missing {
			if ep > 0 && downloaded[ep] {
				continue
			}
			remaining++
		}
		if remaining == 0 {
			return true, ""
		}
		return false, "主程序缺集口径未满足"
	}

	if mt == MediaTypeMovie {
		if movieBestVersionTopTier(sub) {
			return true, ""
		}
		return false, "主程序缺集口径未满足"
	}
	// Full-season best-version TV subscriptions never satisfy completion through the
	// target-missing query; episode best-version matches the accept-downloaded or
	// priority==100 completion contract.
	if isFullBestVersionSub(sub) {
		return false, "全季洗版不按目标缺集口径完成"
	}
	if effectiveTotal < startEpisode {
		return false, "目标范围无效"
	}
	target := episodeRangeBetween(startEpisode, effectiveTotal)
	if len(target) == 0 {
		return false, "目标范围无效"
	}
	if bestVersionAcceptDownloaded {
		downloaded := downloadedBestVersionEpisodes(sub, effectiveTotal)
		for _, ep := range target {
			if !downloaded[ep] {
				return false, "主程序缺集口径未满足"
			}
		}
		return true, ""
	}
	priority := episodePriorityValueMap(sub, effectiveTotal)
	for _, ep := range target {
		if priority[ep] != 100 {
			return false, "主程序缺集口径未满足"
		}
	}
	return true, ""
}

func hasMovieDownloadedNote(sub *SubscribeRecord) bool {
	if sub == nil {
		return false
	}
	if len(sub.CompletedEpisodes) > 0 {
		return true
	}
	if sub.Note != nil {
		if raw, ok := sub.Note["completed_episodes"]; ok && len(coerceIntSlice(raw)) > 0 {
			return true
		}
	}
	return false
}

func checkLSignal(ctx context.Context, api HostAPI, sub *SubscribeRecord, scope SeasonScope, mi *MediaInfo, scopeEpisodes []TMDBEpisode) (*CompletionSignal, string) {
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	if sub.TotalEpisode < start {
		return nil, "目标范围无效，未命中 L"
	}
	if api == nil {
		return nil, "缺少主程序缺集查询入口，未命中 L"
	}
	effectiveTotal := resolveEffectiveTotalEpisode(sub, mi, scopeEpisodes)
	if effectiveTotal < start {
		return nil, "目标范围无效，未命中 L"
	}
	satisfied, blocked := resolveSubscribeMissing(ctx, api, sub, mi, scopeEpisodes, isTVEpisodeBestVersionSub(sub))
	if !satisfied {
		if blocked == "主程序缺集查询失败" {
			return nil, "主程序缺集查询失败，未命中 L"
		}
		return nil, "主程序缺集口径未满足，未命中 L"
	}
	scopeTotal := scope.Total
	if scopeTotal <= 0 {
		scopeTotal = sub.TotalEpisode
	}
	return &CompletionSignal{
		Completed:     true,
		Confidence:    ConfidenceLow,
		Stable:        true,
		Signals:       []string{"L:target_satisfied"},
		Reason:        "订阅目标范围已无待下载集",
		ScopeTotal:    scopeTotal,
		ScopeHighRisk: scope.HighRisk,
	}, ""
}

// ==================== 6. Site Evidence & Lease Machine (engine/site.py) ====================

func eligibleSiteEvidenceSubscribe(sub *SubscribeRecord, task *SubscribeTask) bool {
	if sub == nil || !isTVSub(sub) || isFullBestVersionSub(sub) {
		return false
	}
	st := strings.ToUpper(strings.TrimSpace(sub.State))
	if st != "R" && st != "P" && st != "N" {
		return false
	}
	// Note: in MP-Go, our own pending lock sets manual_total_episode=true;
	// only skip user-manual total episodes (not plugin-locked ones).
	if isManualTotalEpisode(sub) {
		if task == nil || task.LockedTotal <= 0 || sub.TotalEpisode != task.LockedTotal {
			return false
		}
	}
	return true
}

func makeSiteIdentity(sub *SubscribeRecord) SiteEvidenceIdentity {
	src, id := subscribeMediaIdentity(sub)
	return SiteEvidenceIdentity{
		MediaSource:  src,
		MediaID:      id,
		Season:       subscribeSeason(sub),
		EpisodeGroup: subscribeEpisodeGroup(sub),
		Type:         resolveSubscribeMediaType(sub),
	}
}

func siteIdentEquals(a *SiteEvidenceIdentity, b SiteEvidenceIdentity) bool {
	if a == nil {
		return false
	}
	if a.MediaSource != b.MediaSource || a.MediaID != b.MediaID || a.EpisodeGroup != b.EpisodeGroup || a.Type != b.Type {
		return false
	}
	if a.Season == nil && b.Season == nil {
		return true
	}
	if a.Season == nil || b.Season == nil {
		return false
	}
	return *a.Season == *b.Season
}

func isSiteSnapshotExpired(snap *SiteEvidenceSnapshot, now time.Time) bool {
	if snap == nil || strings.TrimSpace(snap.ExpiresAt) == "" {
		return true
	}
	exp, err := time.Parse(time.RFC3339, snap.ExpiresAt)
	if err != nil {
		return true
	}
	return !exp.After(now.UTC())
}

// classifySiteCandidates implements upstream classify_site_contexts on MP-Go cached decision candidates.
func classifySiteCandidates(sub *SubscribeRecord, candidates []DecisionCandidateBrief, targetTotal int, now time.Time) SiteEvidenceSnapshot {
	base := SiteEvidenceSnapshot{
		Kind:       "no_evidence",
		Confidence: ConfidenceNone,
		MatchLevel: "strict",
		Reason:     "未发现可用站点证据",
		ObservedAt: now.UTC().Format(time.RFC3339),
		ExpiresAt:  now.UTC().Add(siteEvidenceTTLHours * time.Hour).Format(time.RFC3339),
	}
	if sub == nil || targetTotal <= 0 || len(candidates) == 0 {
		return base
	}
	var evidenceList, conflictList []SiteEvidenceSnapshot
	for _, cand := range candidates {
		text := strings.TrimSpace(cand.Title + " " + cand.Description)
		if text == "" {
			continue
		}
		makeItem := func(kind, conf, matchLevel, reason string) SiteEvidenceSnapshot {
			return SiteEvidenceSnapshot{
				Kind: kind, Confidence: conf, MatchLevel: matchLevel, Reason: reason,
				ObservedAt: base.ObservedAt, ExpiresAt: base.ExpiresAt,
			}
		}

		if cand.HasSiteMeta {
			// 上游 _classify_context 前置身份/季范围校验；不满足时仅作诊断冲突且不计 max_episode/site_total。
			// 上游 _classify_context 对非 title 兜底候选必须过 _identity_matches（缺身份即 identity_conflict）；
			// 但 resource.selection 同步钩子的候选已由宿主限定在该订阅搜索内且桥层刻意脱敏身份，此时仅做季范围过滤。
			if cand.HasIdentityMeta {
				subSrc, subID := subscribeMediaIdentity(sub)
				identOK := false
				if cand.MediaSource != "" && cand.MediaID != "" && subSrc != "" && subID != "" {
					identOK = strings.TrimSpace(cand.MediaSource) == strings.TrimSpace(subSrc) && strings.TrimSpace(cand.MediaID) == strings.TrimSpace(subID)
				} else if cand.TMDBID > 0 {
					identOK = subSrc == "themoviedb" && strconv.Itoa(cand.TMDBID) == strings.TrimSpace(subID)
				}
				if !identOK {
					conflictList = append(conflictList, makeItem("site_conflict", ConfidenceNone, "identity_conflict", "站点候选身份缺失或不匹配"))
					continue
				}
			}
			seasonNums := append([]int(nil), cand.SeasonList...)
			lo, hi := 0, 0
			hasRange := false
			if len(seasonNums) > 0 {
				lo, hi = seasonNums[0], seasonNums[0]
				for _, sn := range seasonNums[1:] {
					if sn < lo {
						lo = sn
					}
					if sn > hi {
						hi = sn
					}
				}
				hasRange = true
			} else if cand.Season != nil {
				lo, hi, hasRange = *cand.Season, *cand.Season, true
			}
			if hasRange && lo != hi {
				conflictList = append(conflictList, makeItem("site_conflict", ConfidenceNone, "multi_season", "站点候选为多季或跨季资源"))
				continue
			}
			subSeason := subscribeSeason(sub)
			if subSeason == nil {
				conflictList = append(conflictList, makeItem("site_conflict", ConfidenceNone, "season_missing", "订阅缺少季信息"))
				continue
			}
			if !hasRange {
				conflictList = append(conflictList, makeItem("site_conflict", ConfidenceNone, "season_missing", "站点候选缺少季信息"))
				continue
			}
			if lo != *subSeason {
				conflictList = append(conflictList, makeItem("site_conflict", ConfidenceNone, "season_conflict", "站点候选季信息与订阅不一致"))
				continue
			}
		}

		maxEp := 0
		for _, e := range cand.Episodes {
			if e > maxEp {
				maxEp = e
			}
		}
		siteTotal := 0
		if cand.HasSiteMeta {
			// 上游 _site_total 取 meta_info.total_episode；_complete_hint 只查标题完结正则，不把普通整季包直接等同完结。
			siteTotal = max(0, cand.TotalEpisode)
		} else {
			if maxEp == 0 {
				for _, e := range parseTitleEpisodes(text) {
					if e > maxEp {
						maxEp = e
					}
				}
			}
			if m := reTitleFullEp.FindStringSubmatch(text); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
					siteTotal = n
				}
			}
		}
		candTotal := max(maxEp, siteTotal)
		completeHint := reSiteCompleteHint.MatchString(text)
		sample := cand.Title
		if rs := []rune(sample); len(rs) > 160 {
			sample = string(rs[:160])
		}
		item := SiteEvidenceSnapshot{
			MatchLevel:         "strict",
			SiteTotal:          siteTotal,
			MaxEpisode:         maxEp,
			SiteCandidateTotal: candTotal,
			CompleteHint:       completeHint,
			SampleTitles:       []string{sample},
			ObservedAt:         base.ObservedAt,
			ExpiresAt:          base.ExpiresAt,
		}
		switch {
		case siteTotal > 0 && siteTotal < targetTotal:
			item.Kind = "site_conflict"
			item.Confidence = ConfidenceNone
			item.Reason = fmt.Sprintf("站点候选总集数 %d 小于当前目标 %d", siteTotal, targetTotal)
			conflictList = append(conflictList, item)
		case candTotal > targetTotal:
			item.Kind = "site_total_ahead"
			item.Confidence = ConfidenceMedium
			item.Reason = fmt.Sprintf("站点候选最大集数 %d 大于当前目标 %d", candTotal, targetTotal)
			evidenceList = append(evidenceList, item)
		case candTotal > 0 && candTotal < targetTotal:
			item.Kind = "site_conflict"
			item.Confidence = ConfidenceNone
			item.Reason = fmt.Sprintf("站点候选总集数 %d 小于当前目标 %d", candTotal, targetTotal)
			conflictList = append(conflictList, item)
		case candTotal == targetTotal && siteTotal > 0:
			item.Kind = "site_complete_total"
			item.Confidence = ConfidenceMedium
			item.Reason = fmt.Sprintf("站点候选总集数等于当前目标 %d", targetTotal)
			evidenceList = append(evidenceList, item)
		case completeHint:
			item.Kind = "site_complete_pack"
			item.Confidence = ConfidenceLow
			item.Reason = "站点标题包含完结提示但缺少可靠总集数"
			evidenceList = append(evidenceList, item)
		}
	}
	if len(evidenceList) == 0 {
		if len(conflictList) > 0 {
			// 上游 _select_site_conflict 优先 strict 冲突，再取 site_candidate_total 最大者。
			var strictConflicts []SiteEvidenceSnapshot
			for _, c := range conflictList {
				if c.MatchLevel == "strict" {
					strictConflicts = append(strictConflicts, c)
				}
			}
			pool := conflictList
			if len(strictConflicts) > 0 {
				pool = strictConflicts
			}
			best := pool[0]
			for _, c := range pool[1:] {
				if c.SiteCandidateTotal > best.SiteCandidateTotal {
					best = c
				}
			}
			return best
		}
		return base
	}
	hasAhead := false
	explicitCompletion := false
	for _, ev := range evidenceList {
		if ev.Kind == "site_total_ahead" {
			hasAhead = true
		} else if ev.CompleteHint {
			explicitCompletion = true
		}
	}
	for _, cf := range conflictList {
		if cf.MatchLevel == "strict" && cf.CompleteHint {
			explicitCompletion = true
		}
	}
	if hasAhead && explicitCompletion {
		base.Kind = "site_conflict"
		base.MatchLevel = "strict"
		base.Reason = "站点候选同时出现扩集与当前目标完成证据"
		return base
	}
	// Priority: site_total_ahead (max total) > site_complete_total > site_complete_pack
	var bestAhead *SiteEvidenceSnapshot
	for i := range evidenceList {
		if evidenceList[i].Kind == "site_total_ahead" {
			if bestAhead == nil || evidenceList[i].SiteCandidateTotal > bestAhead.SiteCandidateTotal {
				cp := evidenceList[i]
				bestAhead = &cp
			}
		}
	}
	if bestAhead != nil {
		return *bestAhead
	}
	for _, kind := range []string{"site_complete_total", "site_complete_pack"} {
		for _, ev := range evidenceList {
			if ev.Kind == kind {
				return ev
			}
		}
	}
	return base
}

// siteConflictSignalFromSnap mirrors engine/pipeline.py::_site_conflict_signal.
func siteConflictSignalFromSnap(snap *SiteEvidenceSnapshot, scope SeasonScope) *CompletionSignal {
	kind := "site_conflict"
	reason := "站点证据与当前订阅目标不一致"
	if snap != nil {
		if strings.TrimSpace(snap.Kind) != "" {
			kind = snap.Kind
		}
		if strings.TrimSpace(snap.Reason) != "" {
			reason = snap.Reason
		}
	}
	return &CompletionSignal{
		Completed:     false,
		Confidence:    ConfidenceNone,
		Stable:        true,
		Signals:       []string{"S:site_conflict"},
		Reason:        fmt.Sprintf("%s: %s", kind, reason),
		ScopeTotal:    scope.Total,
		ScopeHighRisk: scope.HighRisk,
	}
}

func saveSiteEvidenceSnapshot(ctx context.Context, store *TaskStore, sub *SubscribeRecord, snap SiteEvidenceSnapshot) {
	if store == nil || sub == nil || sub.ID <= 0 {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSiteIdentity(sub)
	_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
		row := m[sid]
		if row.Identity != nil && !siteIdentEquals(row.Identity, ident) {
			row = SiteEvidenceRow{}
		}
		row.Identity = &ident
		cp := snap
		row.Snapshot = &cp
		m[sid] = row
		return true
	})
}

func clearAllSiteLeases(ctx context.Context, store *TaskStore) {
	if store == nil {
		return
	}
	_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
		changed := false
		for sid, row := range m {
			// 同时移除扩集标记与证据快照，避免关闭探测后重新开启时旧证据复活（对齐 SiteEvidenceStore.clear_all_leases）。
			if row.Applied != nil || row.Snapshot != nil {
				row.Applied = nil
				row.Snapshot = nil
				if row.Identity != nil {
					m[sid] = row
				} else {
					delete(m, sid)
				}
				changed = true
			}
		}
		return changed
	})
}

// evaluateSiteLease determines whether site_total_probe should expand total_episode (returns newTotal > 0 if expanded).
func evaluateSiteLease(ctx context.Context, store *TaskStore, api HostAPI, sub *SubscribeRecord, mi *MediaInfo, eps []TMDBEpisode, currentTMDBTotal int, cfg Config, now time.Time) (int, string) {
	if !cfg.SiteTotalProbeEnabled {
		clearAllSiteLeases(ctx, store)
		return 0, ""
	}
	if sub == nil || sub.ID <= 0 || store == nil {
		return 0, ""
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSiteIdentity(sub)
	task, _ := store.GetSubscribeTask(ctx, sub.ID)
	if !eligibleSiteEvidenceSubscribe(sub, &task) {
		_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
			if _, ok := m[sid]; !ok {
				return false
			}
			delete(m, sid)
			return true
		})
		return 0, ""
	}
	all := store.ReadSiteEvidence(ctx)
	row, ok := all[sid]
	if !ok || (row.Identity != nil && !siteIdentEquals(row.Identity, ident)) {
		if ok {
			_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
				delete(m, sid)
				return true
			})
		}
		return 0, ""
	}

	today := todayDate(now)
	highConfDone := hasHighConfidenceTMDBCompletion(mi, sub, eps, today)
	liveTotal := sub.TotalEpisode
	if task.LockedTotal > 0 && sub.TotalEpisode == task.LockedTotal && task.OrigTotalEpisode > 0 {
		liveTotal = task.OrigTotalEpisode
	}

	// Branch A: Active lease
	if row.Applied != nil && row.Applied.AppliedTotal > 0 {
		appliedTotal := row.Applied.AppliedTotal
		if currentTMDBTotal >= appliedTotal || highConfDone {
			_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
				delete(m, sid)
				return true
			})
			return 0, ""
		}
		if row.Snapshot != nil && !isSiteSnapshotExpired(row.Snapshot, now) {
			if row.Snapshot.Kind == "site_total_ahead" && row.Snapshot.SiteCandidateTotal > appliedTotal {
				newTotal := row.Snapshot.SiteCandidateTotal
				reason := row.Snapshot.Reason
				_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
					r := m[sid]
					r.Applied = &SiteEvidenceApplied{
						AppliedTotal:     newTotal,
						AppliedBaseTotal: currentTMDBTotal,
						AppliedReason:    reason,
						AppliedAt:        now.UTC().Format(time.RFC3339),
					}
					m[sid] = r
					return true
				})
				return newTotal, reason
			}
			if row.Snapshot.CompleteHint && row.Snapshot.MatchLevel == "strict" && row.Snapshot.SiteCandidateTotal > 0 && row.Snapshot.SiteCandidateTotal < appliedTotal {
				_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
					delete(m, sid)
					return true
				})
				return 0, ""
			}
		}
		appliedAt, err := time.Parse(time.RFC3339, row.Applied.AppliedAt)
		if err != nil || now.UTC().Before(appliedAt) {
			_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
				delete(m, sid)
				return true
			})
			return 0, ""
		}
		age := now.UTC().Sub(appliedAt)
		if age >= siteAppliedMaxHours*time.Hour {
			// Suppress without clearing applied lease
			return 0, ""
		}
		if age < siteAppliedMinHours*time.Hour {
			return appliedTotal, row.Applied.AppliedReason
		}
		// 6h <= age < 24h: suppress if library/download history already satisfies appliedTotal
		if siteLeaseTargetSatisfied(ctx, api, sub, mi, eps, appliedTotal) {
			return 0, ""
		}
		return appliedTotal, row.Applied.AppliedReason
	}

	// Branch B: No active lease
	if row.Snapshot == nil || isSiteSnapshotExpired(row.Snapshot, now) {
		return 0, ""
	}
	siteTotal := row.Snapshot.SiteCandidateTotal
	if currentTMDBTotal > siteTotal {
		return 0, ""
	}
	if liveTotal > siteTotal {
		return 0, ""
	}
	if highConfDone {
		// Stop using site evidence once TMDB itself confirms completion.
		_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
			delete(m, sid)
			return true
		})
		return 0, ""
	}
	if row.Snapshot.Kind != "site_total_ahead" && row.Snapshot.Kind != "site_complete_total" {
		return 0, ""
	}
	if siteTotal <= currentTMDBTotal {
		return 0, ""
	}
	if siteTotal > liveTotal {
		reason := row.Snapshot.Reason
		_ = store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
			r := m[sid]
			r.Applied = &SiteEvidenceApplied{
				AppliedTotal:     siteTotal,
				AppliedBaseTotal: currentTMDBTotal,
				AppliedReason:    reason,
				AppliedAt:        now.UTC().Format(time.RFC3339),
			}
			m[sid] = r
			return true
		})
	}
	return siteTotal, row.Snapshot.Reason
}

// hasHighConfidenceTMDBCompletion mirrors engine/site.py _has_high_confidence_tmdb_completion:
// Ended/Canceled status or a high-confidence E finale signal within the season scope.
func hasHighConfidenceTMDBCompletion(mi *MediaInfo, sub *SubscribeRecord, eps []TMDBEpisode, today time.Time) bool {
	if mi != nil {
		st := strings.TrimSpace(mi.Status)
		if strings.EqualFold(st, "Ended") || strings.EqualFold(st, "Canceled") {
			return true
		}
	}
	if sub == nil {
		return false
	}
	season := subscribeSeason(sub)
	if season == nil {
		return false
	}
	episodes := eps
	if len(episodes) == 0 && mi != nil {
		if s := getTVSeasonInfo(mi, season); s != nil {
			episodes = s.Episodes
		}
	}
	if len(episodes) == 0 {
		return false
	}
	scope := SeasonScope{
		TMDBID:         subscribeTMDBID(sub),
		Season:         season,
		EpisodeGroupID: subscribeEpisodeGroup(sub),
		Episodes:       episodes,
		Total:          len(episodes),
	}
	var signalMI *MediaInfo
	if mi != nil {
		signalMI = mi
	}
	sig := checkESignal(signalMI, scope, today)
	return sig != nil && sig.Completed && sig.Confidence == ConfidenceHigh
}

// siteLeaseTargetSatisfied mirrors SiteEpisodesRefreshHandler._lease_target_satisfied:
// evaluate the leased target total with the subscription's best-version completion contract.
func siteLeaseTargetSatisfied(ctx context.Context, api HostAPI, sub *SubscribeRecord, mi *MediaInfo, eps []TMDBEpisode, appliedTotal int) bool {
	if sub == nil || appliedTotal <= 0 || api == nil {
		return false
	}
	snapshot := *sub
	snapshot.TotalEpisode = appliedTotal
	satisfied, _ := resolveSubscribeMissing(ctx, api, &snapshot, mi, eps, sub.BestVersion)
	return satisfied
}

// ==================== 7. Completion Evidence Pipeline (engine/pipeline.py) ====================

func evaluateCompletionEvidence(
	ctx context.Context,
	store *TaskStore,
	api HostAPI,
	sub *SubscribeRecord,
	mi *MediaInfo,
	preloadedEps []TMDBEpisode,
	cfg Config,
	consumeSiteEvidence bool,
	now time.Time,
) CompletionEvidence {
	today := todayDate(now)
	scope := buildSeasonScope(ctx, api, sub, mi, preloadedEps)
	ev := CompletionEvidence{
		ScopeTotal:    scope.Total,
		ScopeHighRisk: scope.HighRisk,
		PrimarySignal: CompletionSignal{
			Completed:     false,
			Confidence:    ConfidenceNone,
			Stable:        true,
			Signals:       []string{"none"},
			Reason:        "无信号确认当前目标范围已播完",
			ScopeTotal:    scope.Total,
			ScopeHighRisk: scope.HighRisk,
		},
		ObservationKind: ObsNone,
	}

	attachCadence := func() {
		g := evalCadenceExpired(scope, cfg, today)
		ev.CadenceExpired = g
		ev.PrimarySignal.CadenceExpired = g
	}

	// Stage M: mid_season hard veto
	if mSig := checkMSignal(scope, today); mSig != nil {
		ev.HardVeto = mSig
		ev.PrimarySignal = *mSig
		ev.ObservationKind = ObsHardVeto
		return ev
	}

	// Stage E & F
	eSig := checkESignal(mi, scope, today)
	var fSig *CompletionSignal
	if cfg.VolatilityEnabled && sub != nil && sub.ID > 0 {
		stable, dir, detail := checkVolatilityStable(ctx, store, sub, cfg.VolatilityWindowSeconds(), float64(now.Unix()))
		if !stable {
			reason := fmt.Sprintf("目标总集数最近 %d 天发生变化", cfg.VolatilityWindowDays)
			if detail != "" {
				reason = fmt.Sprintf("%s（%s）", reason, detail)
			}
			fSig = &CompletionSignal{
				Completed:           false,
				Confidence:          ConfidenceNone,
				Stable:              false,
				Signals:             []string{"F:unstable"},
				Reason:              reason,
				ScopeTotal:          scope.Total,
				ScopeHighRisk:       scope.HighRisk,
				VolatilityDirection: dir,
				VolatilityDetail:    detail,
			}
			if dir == "down" {
				ev.HardVeto = fSig
				ev.PrimarySignal = *fSig
				ev.ObservationKind = ObsHardVeto
				return ev
			}
			ev.UnstableSignal = fSig
		}
	}

	// Stage E short-circuit
	if eSig != nil {
		ev.HighCompletion = eSig
		if consumeSiteEvidence && store != nil && sub != nil && sub.ID > 0 {
			// 事件携带的 TMDB 高置信完结信号成立时，S ahead 只保留诊断，不影响 E 放行。
			sid := strconv.FormatInt(sub.ID, 10)
			if row, ok := store.ReadSiteEvidence(ctx)[sid]; ok && row.Snapshot != nil && !isSiteSnapshotExpired(row.Snapshot, now) {
				liveTotal := max(sub.TotalEpisode, scope.Total)
				if row.Snapshot.Kind == "site_total_ahead" && row.Snapshot.SiteCandidateTotal > liveTotal {
					ev.SiteConflict = siteConflictSignalFromSnap(row.Snapshot, scope)
				}
			}
		}
		if fSig == nil || !hasScopeFutureEpisode(scope, today) {
			ev.PrimarySignal = *eSig
			ev.ObservationKind = ObsHighCompletion
			attachCadence()
			return ev
		}
	}

	// Stage Target-Scoped Future Block
	targetBlocked := false
	if blk := firstBlockingFutureEpisode(sub, scope, today); blk != nil {
		targetBlocked = true
		ev.LocalBlockedReason = formatFutureBlockedReason(blk)
	}

	// Stage I
	if iSig := checkISignal(mi, scope, cfg.SeasonCooldownDays, scope.HighRisk, today); iSig != nil {
		if iSig.Confidence == ConfidenceLow {
			if !targetBlocked {
				ev.ISignal = iSig
				ev.ILowSignal = iSig
			}
		} else {
			ev.ISignal = iSig
		}
	}

	// Stage L
	if !targetBlocked {
		lSig, lBlk := checkLSignal(ctx, api, sub, scope, mi, scope.Episodes)
		ev.LocalSignal = lSig
		if lBlk != "" {
			ev.LocalBlockedReason = lBlk
		}
	} else if ev.LocalBlockedReason == "" {
		ev.LocalBlockedReason = "未命中 L"
	}

	// Stage S (Site evidence)
	if consumeSiteEvidence && store != nil && sub != nil && sub.ID > 0 {
		sid := strconv.FormatInt(sub.ID, 10)
		allSite := store.ReadSiteEvidence(ctx)
		if row, ok := allSite[sid]; ok && row.Snapshot != nil && !isSiteSnapshotExpired(row.Snapshot, now) && row.Snapshot.Kind != "" && row.Snapshot.Kind != "no_evidence" {
			task, _ := store.GetSubscribeTask(ctx, sub.ID)
			snap := row.Snapshot
			if !eligibleSiteEvidenceSubscribe(sub, &task) {
				ev.SiteConflict = siteConflictSignalFromSnap(snap, scope)
			} else {
				liveTotal := max(sub.TotalEpisode, scope.Total)
				if task.LockedTotal > 0 && sub.TotalEpisode == task.LockedTotal && scope.Total > 0 {
					liveTotal = scope.Total
				}
				applySiteCompletion := func(sigName, siteReason string) bool {
					if !cfg.SiteCompletionEvidenceEnable {
						return false
					}
					if ev.LocalSignal == nil || len(ev.LocalSignal.Signals) != 1 || ev.LocalSignal.Signals[0] != "L:target_satisfied" {
						ev.SiteConflict = siteConflictSignalFromSnap(snap, scope)
						return false
					}
					comb := &CompletionSignal{
						Completed:     true,
						Confidence:    ConfidenceMedium,
						Stable:        true,
						Signals:       []string{"L:target_satisfied", sigName},
						Reason:        fmt.Sprintf("%s，%s", ev.LocalSignal.Reason, siteReason),
						ScopeTotal:    scope.Total,
						ScopeHighRisk: scope.HighRisk,
					}
					ev.SiteSignal = comb
					ev.TargetCompleteSignal = comb
					ev.PrimarySignal = *comb
					ev.ObservationKind = ObsMediumTargetComplete
					attachCadence()
					return true
				}

				switch {
				case snap.Kind == "site_complete_pack":
					if applySiteCompletion("S:site_complete_pack", "站点标题包含完结提示") {
						return ev
					}
				case snap.Kind == "site_conflict" || snap.SiteCandidateTotal <= 0:
					ev.SiteConflict = siteConflictSignalFromSnap(snap, scope)
				case snap.SiteCandidateTotal > liveTotal:
					if eSig != nil || !cfg.SiteTotalProbeEnabled {
						ev.SiteConflict = siteConflictSignalFromSnap(snap, scope)
					} else {
						ahead := &CompletionSignal{
							Completed:     false,
							Confidence:    ConfidenceNone,
							Stable:        true,
							Signals:       []string{"S:site_total_ahead"},
							Reason:        fmt.Sprintf("站点证据显示目标总集数 %d 高于当前目标 %d，等待扩展订阅目标", snap.SiteCandidateTotal, liveTotal),
							ScopeTotal:    scope.Total,
							ScopeHighRisk: scope.HighRisk,
						}
						ev.HardVeto = ahead
						ev.SiteTotalAheadVeto = ahead
						ev.PrimarySignal = *ahead
						ev.ObservationKind = ObsHardVeto
						return ev
					}
				case snap.SiteCandidateTotal < liveTotal:
					ev.SiteConflict = siteConflictSignalFromSnap(snap, scope)
				default:
					if snap.SiteTotal > 0 || snap.CompleteHint {
						if applySiteCompletion("S:site_complete_total", fmt.Sprintf("站点证据确认目标总集数 %d", liveTotal)) {
							return ev
						}
					} else {
						ev.SiteConflict = siteConflictSignalFromSnap(snap, scope)
					}
				}
			}
		}
	}

	// Stage L + I target complete
	if ev.LocalSignal != nil && len(ev.LocalSignal.Signals) == 1 && ev.LocalSignal.Signals[0] == "L:target_satisfied" &&
		ev.ILowSignal != nil && len(ev.ILowSignal.Signals) == 1 &&
		(ev.ILowSignal.Signals[0] == "I:all_aired" || ev.ILowSignal.Signals[0] == "I:cooldown") {
		comb := &CompletionSignal{
			Completed:     true,
			Confidence:    ConfidenceMedium,
			Stable:        true,
			Signals:       []string{"L:target_satisfied", ev.ILowSignal.Signals[0]},
			Reason:        fmt.Sprintf("%s，%s", ev.LocalSignal.Reason, ev.ILowSignal.Reason),
			ScopeTotal:    scope.Total,
			ScopeHighRisk: scope.HighRisk,
		}
		ev.TargetCompleteSignal = comb
		ev.PrimarySignal = *comb
		ev.ObservationKind = ObsMediumTargetComplete
		attachCadence()
		return ev
	}

	// Fallbacks
	if ev.UnstableSignal != nil {
		ev.PrimarySignal = *ev.UnstableSignal
		ev.ObservationKind = ObsUnstable
		attachCadence()
		return ev
	}
	if ev.HighCompletion != nil {
		ev.PrimarySignal = *ev.HighCompletion
		ev.ObservationKind = ObsHighCompletion
		attachCadence()
		return ev
	}
	if ev.ISignal != nil {
		ev.PrimarySignal = *ev.ISignal
		if ev.ISignal.Confidence == ConfidenceLow {
			ev.ObservationKind = ObsLowI
		} else {
			ev.ObservationKind = ObsIMedium
		}
		attachCadence()
		return ev
	}
	if ev.LocalSignal != nil {
		ev.PrimarySignal = *ev.LocalSignal
		ev.ObservationKind = ObsLowL
		attachCadence()
		return ev
	}
	attachCadence()
	return ev
}

// ==================== 8. Completion Guard 4-Mode Waterfall (guard.py) ====================

type GuardDecision struct {
	Allow       bool
	VetoReason  string
	ObserveSig  *CompletionSignal
	UseBlock    bool // fallback no-signal block
	ClearToken  bool
	TargetTotal int
}

// evaluateCompletionGuard executes the exact 8-level waterfall across off/strict/balanced/loose.
func evaluateCompletionGuard(
	ctx context.Context,
	store *TaskStore,
	sub *SubscribeRecord,
	ev CompletionEvidence,
	hasActiveDownload bool,
	cfg Config,
	now time.Time,
) GuardDecision {
	mode := cfg.CompletionGuardMode
	if mode == "off" {
		return GuardDecision{Allow: true}
	}
	if resolveSubscribeMediaType(sub) == MediaTypeUnknown {
		return GuardDecision{Allow: true}
	}
	if cfg.PendingDownloadEnabled && hasActiveDownload {
		return GuardDecision{
			Allow:      false,
			VetoReason: "存在进行中的下载，等待下载完成并转移入库",
		}
	}
	if !isTVSub(sub) || isFullBestVersionSub(sub) {
		return GuardDecision{Allow: true}
	}

	resolveTotal := func(sig *CompletionSignal) int {
		if sig != nil && sig.ScopeTotal > 0 {
			return sig.ScopeTotal
		}
		if ev.ScopeTotal > 0 {
			return ev.ScopeTotal
		}
		return sub.TotalEpisode
	}

	// Priority 1: HardVeto
	if ev.HardVeto != nil {
		return GuardDecision{
			Allow:       false,
			VetoReason:  nonEmptyOr(ev.HardVeto.Reason, "命中完成硬否决信号"),
			ObserveSig:  ev.HardVeto,
			ClearToken:  true,
			TargetTotal: resolveTotal(ev.HardVeto),
		}
	}
	// Priority 2: HighCompletion (E) — 上游比较 primary_signal == high_completion 完整信号对象。
	if ev.HighCompletion != nil && ev.PrimarySignal.Completed == ev.HighCompletion.Completed &&
		ev.PrimarySignal.Confidence == ev.HighCompletion.Confidence &&
		equalStringSlice(ev.PrimarySignal.Signals, ev.HighCompletion.Signals) &&
		ev.PrimarySignal.Reason == ev.HighCompletion.Reason &&
		ev.PrimarySignal.ScopeTotal == ev.HighCompletion.ScopeTotal {
		return GuardDecision{Allow: true, ClearToken: true}
	}
	// Priority 3: Unstable without TargetComplete
	if ev.UnstableSignal != nil && ev.TargetCompleteSignal == nil {
		return GuardDecision{
			Allow:       false,
			VetoReason:  nonEmptyOr(ev.UnstableSignal.Reason, "总集数近期波动，需继续观察"),
			ObserveSig:  ev.UnstableSignal,
			ClearToken:  true,
			TargetTotal: resolveTotal(ev.UnstableSignal),
		}
	}
	// Priority 4: Unstable with TargetComplete
	if ev.UnstableSignal != nil && ev.TargetCompleteSignal != nil {
		if mode == "strict" {
			return GuardDecision{
				Allow:       false,
				VetoReason:  nonEmptyOr(ev.UnstableSignal.Reason, "总集数不稳定需继续观察"),
				ObserveSig:  ev.UnstableSignal,
				ClearToken:  true,
				TargetTotal: resolveTotal(ev.UnstableSignal),
			}
		}
		return GuardDecision{Allow: true, ClearToken: true}
	}
	// Priority 5: TargetComplete (L+I or L+S)
	if ev.TargetCompleteSignal != nil {
		if mode == "strict" {
			return GuardDecision{
				Allow:       false,
				VetoReason:  fmt.Sprintf("%s。现有证据只能确认当前订阅目标已满足，尚不足以排除后续增集，需要继续观察", nonEmptyOr(ev.TargetCompleteSignal.Reason, "已命中完成证据")),
				ObserveSig:  ev.TargetCompleteSignal,
				ClearToken:  true,
				TargetTotal: resolveTotal(ev.TargetCompleteSignal),
			}
		}
		return GuardDecision{Allow: true, ClearToken: true}
	}
	// Priority 6: Medium I
	if ev.ISignal != nil && ev.ISignal.Completed && ev.ISignal.Confidence == ConfidenceMedium {
		return GuardDecision{Allow: true, ClearToken: true}
	}
	// Priority 7: Low confidence signals (ILowSignal -> LocalSignal -> PrimarySignal)
	var lowSig *CompletionSignal
	switch {
	case ev.ILowSignal != nil && ev.ILowSignal.Completed && ev.ILowSignal.Confidence == ConfidenceLow:
		lowSig = ev.ILowSignal
	case ev.LocalSignal != nil && ev.LocalSignal.Completed && ev.LocalSignal.Confidence == ConfidenceLow:
		lowSig = ev.LocalSignal
	case ev.PrimarySignal.Completed && ev.PrimarySignal.Confidence == ConfidenceLow:
		cp := ev.PrimarySignal
		lowSig = &cp
	}
	if lowSig != nil {
		isL := false
		for _, tag := range lowSig.Signals {
			if tag == "L:target_satisfied" {
				isL = true
				break
			}
		}
		smallOrHighRisk := lowSig.ScopeTotal < 3 || lowSig.ScopeHighRisk
		allowDirectly := false
		policyReason := ""
		if isL && smallOrHighRisk {
			if lowSig.ScopeHighRisk {
				policyReason = fmt.Sprintf("当前目标范围共 %d 集且被标记为高风险，当前目标满足不足以排除后续增集，需要继续观察", lowSig.ScopeTotal)
			} else {
				policyReason = fmt.Sprintf("当前目标范围仅 %d 集，当前目标满足不足以排除后续增集，需要继续观察", lowSig.ScopeTotal)
			}
		} else if mode == "loose" {
			allowDirectly = true
		} else if mode == "balanced" {
			if lowSig.ScopeTotal >= 3 && !lowSig.ScopeHighRisk {
				allowDirectly = true
			} else if lowSig.ScopeHighRisk {
				policyReason = fmt.Sprintf("当前目标范围共 %d 集且被标记为高风险，现有完成证据不足以排除后续增集，需要继续观察", lowSig.ScopeTotal)
			} else {
				policyReason = fmt.Sprintf("当前目标范围仅 %d 集，现有完成证据样本不足以排除后续增集，需要继续观察", lowSig.ScopeTotal)
			}
		} else {
			policyReason = "现有完成证据不足以排除后续增集，需要继续观察"
		}
		if allowDirectly {
			return GuardDecision{Allow: true, ClearToken: true}
		}
		targetTotal := resolveTotal(lowSig)
		if consumeReleaseToken(ctx, store, sub, *lowSig, targetTotal) {
			return GuardDecision{Allow: true}
		}
		reason := nonEmptyOr(lowSig.Reason, "已命中完成证据")
		if policyReason != "" {
			reason = fmt.Sprintf("%s。%s", reason, policyReason)
		}
		return GuardDecision{
			Allow:       false,
			VetoReason:  reason,
			ObserveSig:  lowSig,
			ClearToken:  true,
			TargetTotal: targetTotal,
		}
	}

	// Priority 8: Fallback no-signal block
	reason := ev.PrimarySignal.Reason
	if len(ev.PrimarySignal.Signals) == 1 && ev.PrimarySignal.Signals[0] == "none" &&
		ev.LocalBlockedReason != "" && ev.LocalBlockedReason != "未命中 L" {
		reason = ev.LocalBlockedReason
	}
	return GuardDecision{
		Allow:       false,
		VetoReason:  nonEmptyOr(reason, "无信号确认当前目标范围已播完"),
		UseBlock:    true,
		TargetTotal: resolveTotal(nil),
	}
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
