package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	timeoutManualReviewIgnoreHours = 24
	manualMissThreshold            = 2
	cleanupSnapshotTTLSeconds      = 36 * 3600
)

var reResourceIDParam = regexp.MustCompile(`(?i)(?:[?&]id=|/details/|/torrents?/|/t/)([A-Za-z0-9_-]+)`)

// ==================== 1. DeletesStore (shared/deletes.py) ====================

func resolveResourceIdentities(site, siteName, enclosure, pageURL string) []string {
	sitePart := strings.ToLower(strings.TrimSpace(firstNonEmpty(siteName, site)))
	resID := ""
	for _, rawURL := range []string{pageURL, enclosure} {
		if m := reResourceIDParam.FindStringSubmatch(rawURL); len(m) == 2 {
			resID = strings.TrimSpace(m[1])
			break
		}
	}
	if resID == "" {
		return nil
	}
	var ids []string
	if sitePart != "" {
		ids = appendUnique(ids, fmt.Sprintf("site:%s|%s", sitePart, resID))
	}
	for _, rawURL := range []string{pageURL, enclosure} {
		low := strings.ToLower(strings.TrimSpace(rawURL))
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
				ids = appendUnique(ids, fmt.Sprintf("host:%s|%s", strings.ToLower(u.Hostname()), resID))
			}
		}
	}
	return ids
}

func saveDeleteFingerprint(ctx context.Context, store *TaskStore, task TorrentTask, reason string, now time.Time) {
	hash := strings.ToLower(strings.TrimSpace(task.Hash))
	if store == nil || hash == "" {
		return
	}
	nowSec := float64(now.Unix())
	_ = store.UpdateDeletes(ctx, func(m map[string]DeleteRecord) bool {
		var prev DeleteRecord
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), hash) {
				prev = v
				delete(m, k)
				break
			}
		}
		var enclosures, pageURLs, identities []string
		for _, e := range append(prev.Enclosures, prev.Enclosure, task.Enclosure) {
			if s := strings.TrimSpace(e); s != "" {
				enclosures = appendUnique(enclosures, s)
			}
		}
		for _, u := range append(prev.PageURLs, prev.PageURL, task.PageURL) {
			if s := strings.TrimSpace(u); s != "" {
				pageURLs = appendUnique(pageURLs, s)
			}
		}
		for _, id := range prev.ResourceIdentities {
			identities = appendUnique(identities, id)
		}
		for _, id := range task.ResourceIdentities {
			identities = appendUnique(identities, id)
		}
		for _, id := range resolveResourceIdentities(prev.Site, prev.SiteName, prev.Enclosure, prev.PageURL) {
			identities = appendUnique(identities, id)
		}
		for _, id := range resolveResourceIdentities(task.Site, task.SiteName, task.Enclosure, task.PageURL) {
			identities = appendUnique(identities, id)
		}
		rec := DeleteRecord{
			Hash:               hash,
			SubscribeID:        task.SubscribeID,
			Site:               firstNonEmpty(task.Site, prev.Site),
			SiteName:           firstNonEmpty(task.SiteName, prev.SiteName),
			Enclosure:          firstNonEmpty(task.Enclosure, prev.Enclosure),
			PageURL:            firstNonEmpty(task.PageURL, prev.PageURL),
			Title:              firstNonEmpty(task.Title, prev.Title),
			Description:        firstNonEmpty(task.Description, prev.Description),
			Enclosures:         enclosures,
			PageURLs:           pageURLs,
			ResourceIdentities: identities,
			DeleteTime:         nowSec,
			DeleteType:         reason,
		}
		m[hash] = rec
		return true
	})
}

func matchDeleteFingerprint(ctx context.Context, store *TaskStore, hashes []string, site, siteName, enclosure, pageURL string, partial bool) (bool, *DeleteRecord) {
	if store == nil {
		return false, nil
	}
	return matchDeleteFingerprintInRecords(store.ReadDeletes(ctx), hashes, site, siteName, enclosure, pageURL, partial)
}

// matchDeleteFingerprintInRecords 在调用方预读的删除指纹快照上匹配，供 3s 同步钩子避免逐候选重复 KV 往返。
func matchDeleteFingerprintInRecords(all map[string]DeleteRecord, hashes []string, site, siteName, enclosure, pageURL string, partial bool) (bool, *DeleteRecord) {
	if len(all) == 0 {
		return false, nil
	}
	// Layer 1: Exact info_hash match
	hashSet := map[string]bool{}
	for _, h := range hashes {
		if nh := strings.ToLower(strings.TrimSpace(h)); nh != "" {
			hashSet[nh] = true
		}
	}
	if len(hashSet) > 0 {
		for k, rec := range all {
			if hashSet[strings.ToLower(strings.TrimSpace(k))] || hashSet[strings.ToLower(strings.TrimSpace(rec.Hash))] {
				cp := rec
				return true, &cp
			}
		}
	}
	// Layer 2: Canonical resource identities intersection
	candIDs := map[string]bool{}
	for _, id := range resolveResourceIdentities(site, siteName, enclosure, pageURL) {
		candIDs[id] = true
	}
	if len(candIDs) > 0 {
		for _, rec := range all {
			for _, rid := range allEntryIdentities(rec) {
				if candIDs[rid] {
					cp := rec
					return true, &cp
				}
			}
		}
	}
	// Layer 3: Enclosure / PageURL bidirectional substring or exact match
	urlMatch := func(a, b string) bool {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		if a == "" || b == "" {
			return false
		}
		if partial {
			return strings.Contains(b, a) || strings.Contains(a, b)
		}
		return a == b
	}
	for _, rec := range all {
		if enclosure != "" {
			for _, e := range append(rec.Enclosures, rec.Enclosure) {
				if urlMatch(enclosure, e) {
					cp := rec
					return true, &cp
				}
			}
		}
		if pageURL != "" {
			for _, u := range append(rec.PageURLs, rec.PageURL) {
				if urlMatch(pageURL, u) {
					cp := rec
					return true, &cp
				}
			}
		}
	}
	return false, nil
}

func allEntryIdentities(rec DeleteRecord) []string {
	ids := append([]string(nil), rec.ResourceIdentities...)
	for _, id := range resolveResourceIdentities(rec.Site, rec.SiteName, rec.Enclosure, rec.PageURL) {
		ids = appendUnique(ids, id)
	}
	for _, e := range rec.Enclosures {
		for _, id := range resolveResourceIdentities(rec.Site, rec.SiteName, e, "") {
			ids = appendUnique(ids, id)
		}
	}
	for _, u := range rec.PageURLs {
		for _, id := range resolveResourceIdentities(rec.Site, rec.SiteName, "", u) {
			ids = appendUnique(ids, id)
		}
	}
	return ids
}

func cleanupExpiredDeletes(ctx context.Context, store *TaskStore, retentionHours int, now time.Time) int {
	if store == nil {
		return 0
	}
	cutoff := float64(now.Unix()) - float64(max(1, retentionHours))*3600
	removed := 0
	_ = store.UpdateDeletes(ctx, func(m map[string]DeleteRecord) bool {
		changed := false
		for k, rec := range m {
			if rec.DeleteTime > 0 && rec.DeleteTime < cutoff {
				delete(m, k)
				removed++
				changed = true
			}
		}
		return changed
	})
	return removed
}

// ==================== 2. DownloadMonitor & Timeout State Machine (download/monitor.py) ====================

func hashlessPendingKey(enclosure, pageURL, title string, now float64) string {
	seed := firstNonEmpty(enclosure, pageURL, title, fmt.Sprintf("%f", now))
	sum := sha1.Sum([]byte(seed))
	return "pending:" + hex.EncodeToString(sum[:])
}

func buildTimeoutScopeKey(sub *SubscribeRecord, episodes []int) string {
	if !isTVSub(sub) {
		return "movie"
	}
	seasonPart := "unknown"
	if s := subscribeSeason(sub); s != nil {
		seasonPart = strconv.Itoa(*s)
	}
	if len(episodes) == 0 {
		return fmt.Sprintf("tv:%s:unknown", seasonPart)
	}
	strs := make([]string, 0, len(episodes))
	seen := map[string]bool{}
	for _, e := range episodes {
		if e > 0 {
			es := strconv.Itoa(e)
			if !seen[es] {
				seen[es] = true
				strs = append(strs, es)
			}
		}
	}
	sort.Strings(strs)
	return fmt.Sprintf("tv:%s:%s", seasonPart, strings.Join(strs, ","))
}

func (p *Plugin) hasActiveDownloads(ctx context.Context, subID int64) bool {
	if subID <= 0 {
		return false
	}
	sid := strconv.FormatInt(subID, 10)
	nowSec := float64(p.now().Unix())
	// 带 hash 的 download_pending 也必须有最大存活期：下载器异常/改名/移出名录时对应超时检查可能不再命中，
	// 否则该条目会永久卡住完结守卫与 completion_check 同步钩子，使订阅永远无法归档。
	maxPendingAge := 24 * 3600.0
	if cfg := p.currentConfig(); cfg.DownloadTimeoutMinutes > 0 {
		if v := float64(cfg.DownloadTimeoutMinutes) * 60 * 2; v > maxPendingAge {
			maxPendingAge = v
		}
	}
	hasActive := false
	droppedAll := false

	if err := p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok || len(t.DownloadPending) == 0 {
			return false
		}
		kept := map[string]DownloadPendingEntry{}
		dropped := false
		for k, entry := range t.DownloadPending {
			if strings.TrimSpace(entry.Hash) != "" {
				if entry.StartedAt > 0 && nowSec-entry.StartedAt > maxPendingAge {
					dropped = true
					continue
				}
				kept[k] = entry
				continue
			}
			if entry.StartedAt > 0 && nowSec-entry.StartedAt <= pendingGraceSeconds {
				kept[k] = entry
			} else {
				dropped = true
			}
		}
		hasActive = len(kept) > 0
		if !dropped {
			return false
		}
		if len(kept) == 0 {
			t.DownloadPending = nil
			droppedAll = true
		} else {
			t.DownloadPending = kept
		}
		m[sid] = t
		return true
	}); err != nil {
		return true // KV uncertainty must hold completion rather than fail open
	}

	if droppedAll {
		cfg := p.currentConfig()
		if sub, err := p.api.GetSubscribe(ctx, subID); err == nil && sub != nil {
			_, _ = p.clearPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载器长时间未确认任务", 0)
		}
	}
	return hasActive
}

func (p *Plugin) registerDownloadAdded(ctx context.Context, cfg Config, sub *SubscribeRecord, hash, downloader, title, desc, enclosure, pageURL, siteName string, episodes []int, versionRuleID ...string) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" || sub == nil || sub.ID <= 0 {
		return
	}
	vRule := ""
	if len(versionRuleID) > 0 {
		vRule = strings.TrimSpace(versionRuleID[0])
	}
	nowSec := float64(p.now().Unix())
	sid := strconv.FormatInt(sub.ID, 10)
	if len(episodes) == 0 && isTVSub(sub) {
		episodes = parseTitleEpisodes(title + " " + desc)
	}
	ids := resolveResourceIdentities(siteName, siteName, enclosure, pageURL)

	// 1. Write/update torrents[hash]
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		if existing, ok := m[hash]; ok && existing.SubscribeID == sub.ID {
			if existing.Downloader == "" {
				existing.Downloader = downloader
			}
			if existing.Title == "" {
				existing.Title = title
			}
			if existing.VersionRuleID == "" && vRule != "" {
				existing.VersionRuleID = vRule
			}
			m[hash] = existing
			return true
		}
		m[hash] = TorrentTask{
			Hash:               hash,
			SubscribeID:        sub.ID,
			Episodes:           normalizePositiveInts(episodes),
			Downloader:         downloader,
			Enclosure:          enclosure,
			PageURL:            pageURL,
			Title:              title,
			Description:        desc,
			BaselineProgress:   0,
			BaselineAt:         nowSec,
			QueueGraceSeconds:  0,
			LastTimeoutCheckAt: nowSec,
			Time:               nowSec,
			SiteName:           siteName,
			ResourceIdentities: ids,
			VersionRuleID:      vRule,
		}
		return true
	})

	// 2. Confirm download_pending & add hash to torrent_task_hashes
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		t.TorrentTaskHashes = appendUnique(t.TorrentTaskHashes, hash)
		if cfg.PendingDownloadEnabled {
			if t.DownloadPending == nil {
				t.DownloadPending = map[string]DownloadPendingEntry{}
			}
			var base DownloadPendingEntry
			for k, v := range t.DownloadPending {
				if v.Hash == "" && ((enclosure != "" && v.Enclosure == enclosure) || (pageURL != "" && v.PageURL == pageURL) ||
					(v.PendingInfoHash != "" && strings.EqualFold(v.PendingInfoHash, hash)) ||
					(v.PendingInfoHash == "" && v.Title != "" && title != "" && v.Title == title)) {
					base = v
					delete(t.DownloadPending, k)
					break
				}
			}
			started := base.StartedAt
			if started <= 0 {
				started = nowSec
			}
			eps := normalizePositiveInts(episodes)
			if len(eps) == 0 {
				eps = base.Episodes
			}
			t.DownloadPending[hash] = DownloadPendingEntry{
				Hash:        hash,
				StartedAt:   started,
				Episodes:    eps,
				Downloader:  firstNonEmpty(downloader, base.Downloader),
				Enclosure:   firstNonEmpty(enclosure, base.Enclosure),
				PageURL:     firstNonEmpty(pageURL, base.PageURL),
				Title:       firstNonEmpty(title, base.Title),
				Description: firstNonEmpty(desc, base.Description),
			}
		}
		m[sid] = t
		return true
	})

	if cfg.PendingDownloadEnabled {
		_, _ = p.markPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载器已创建任务，等待整理入库", 0, "", false)
	}
}

func (p *Plugin) clearDownloadPendingHash(ctx context.Context, cfg Config, subID int64, hash string) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if subID <= 0 || hash == "" {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	hadPending := false
	remaining := 0
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok || len(t.DownloadPending) == 0 {
			return false
		}
		for k := range t.DownloadPending {
			if strings.EqualFold(k, hash) {
				delete(t.DownloadPending, k)
				hadPending = true
			}
		}
		remaining = len(t.DownloadPending)
		if remaining == 0 {
			t.DownloadPending = nil
		}
		m[sid] = t
		return hadPending
	})
	if hadPending && remaining == 0 {
		if sub, err := p.api.GetSubscribe(ctx, subID); err == nil && sub != nil {
			_, _ = p.clearPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载待定已清除", 0)
		}
	}
}

// clearDownloadPendingByEpisodes 在 transfer.complete 缺少 download_hash 时，按整理集数清理同订阅的下载待定记录。
func (p *Plugin) clearDownloadPendingByEpisodes(ctx context.Context, cfg Config, subID int64, episodes []int) {
	if subID <= 0 || len(episodes) == 0 {
		return
	}
	epSet := intSliceToSet(episodes)
	sid := strconv.FormatInt(subID, 10)
	removed, remaining := 0, 0
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok || len(t.DownloadPending) == 0 {
			return false
		}
		for k, entry := range t.DownloadPending {
			hit := false
			for _, ep := range entry.Episodes {
				if epSet[ep] {
					hit = true
					break
				}
			}
			if hit {
				delete(t.DownloadPending, k)
				removed++
			}
		}
		remaining = len(t.DownloadPending)
		if remaining == 0 {
			t.DownloadPending = nil
		}
		m[sid] = t
		return removed > 0
	})
	if removed > 0 && remaining == 0 {
		if sub, err := p.api.GetSubscribe(ctx, subID); err == nil && sub != nil {
			_, _ = p.clearPendingActive(ctx, cfg, sub, PendingSourceDownload, "下载待定已清除", 0)
		}
	}
}

func (p *Plugin) cleanLocalTorrentTask(ctx context.Context, cfg Config, subID int64, hash string) {
	p.store.CleanTorrentTask(ctx, hash)
	p.clearDownloadPendingHash(ctx, cfg, subID, hash)
}

// evaluateTorrentState implements DownloadMonitor.check_torrent() exact 11-step state machine.
// Returns: "ok" | "ignored" | "delete_tracker" | "timeout" | "manual_review"
func (p *Plugin) evaluateTorrentState(ctx context.Context, cfg Config, info NormalizedTorrent, sub *SubscribeRecord) (action string, detail string) {
	// 1. Excluded tags (exempt from both tracker and timeout deletion) — 上游按精确标签值匹配，不做大小写折叠
	excludeTags := cfg.ExcludedTagList()
	for _, t := range info.Tags {
		for _, ex := range excludeTags {
			if strings.TrimSpace(t) == ex {
				return "ignored", ""
			}
		}
	}

	// 2. Tracker response keyword regex/substring check
	if keywords := cfg.TrackerKeywordList(); len(keywords) > 0 && len(info.TrackerResponses) > 0 {
		for _, resp := range info.TrackerResponses {
			for _, kw := range keywords {
				matched := false
				if re, err := regexp.Compile("(?i)" + kw); err == nil {
					matched = re.MatchString(resp)
				} else {
					matched = strings.Contains(strings.ToLower(resp), strings.ToLower(kw))
				}
				if matched {
					return "delete_tracker", fmt.Sprintf("Tracker 响应命中关键字「%s」：%s", kw, resp)
				}
			}
		}
	}

	// 3. Completed check
	if info.Completed {
		return "ok", ""
	}

	nowSec := float64(p.now().Unix())
	hash := strings.ToLower(strings.TrimSpace(info.Hash))
	allTorrents := p.store.ReadTorrents(ctx)
	task, exists := allTorrents[hash]
	if !exists {
		_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
			m[hash] = TorrentTask{
				Hash:               hash,
				Downloader:         info.Downloader,
				Title:              info.Title,
				BaselineProgress:   info.Progress,
				BaselineAt:         nowSec,
				QueueGraceSeconds:  0,
				LastTimeoutCheckAt: nowSec,
				Time:               nowSec,
			}
			return true
		})
		return "ok", ""
	}

	subID := task.SubscribeID
	sid := strconv.FormatInt(subID, 10)
	scopeKey := buildTimeoutScopeKey(sub, task.Episodes)

	// 6. Progress threshold check
	diffPct := (info.Progress - task.BaselineProgress) * 100.0
	if diffPct >= float64(cfg.DownloadProgressThreshold) {
		_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
			t := m[hash]
			t.BaselineProgress = info.Progress
			t.BaselineAt = nowSec
			t.QueueGraceSeconds = 0
			t.LastTimeoutCheckAt = nowSec
			m[hash] = t
			return true
		})
		if subID > 0 {
			_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
				t, ok := m[sid]
				if !ok || t.TimeoutStates == nil {
					return false
				}
				if _, has := t.TimeoutStates[scopeKey]; !has {
					return false
				}
				delete(t.TimeoutStates, scopeKey)
				m[sid] = t
				return true
			})
		}
		return "ok", ""
	}

	// 7. Queue grace accumulation
	timeoutSec := float64(max(1, cfg.DownloadTimeoutMinutes)) * 60.0
	maxQueueGrace := timeoutSec * float64(max(0, cfg.DownloadQueueGraceMultiplier))
	lastChecked := task.LastTimeoutCheckAt
	if lastChecked <= 0 {
		lastChecked = task.BaselineAt
	}
	if lastChecked <= 0 {
		lastChecked = nowSec
	}
	interval := maxFloat(0, nowSec-lastChecked)
	queueGrace := clampFloat(task.QueueGraceSeconds, 0, maxQueueGrace)
	if info.QueueWaiting {
		queueGrace = minFloat(queueGrace+interval, maxQueueGrace)
	}
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		t := m[hash]
		t.QueueGraceSeconds = queueGrace
		t.LastTimeoutCheckAt = nowSec
		m[hash] = t
		return true
	})

	// 8. Effective elapsed time
	baselineAt := task.BaselineAt
	if baselineAt <= 0 {
		baselineAt = nowSec
	}
	elapsed := maxFloat(0, nowSec-baselineAt)
	effectiveElapsed := maxFloat(0, elapsed-queueGrace)
	if effectiveElapsed < timeoutSec {
		return "ok", ""
	}

	// 9. Manual review ignore window check
	if subID > 0 {
		if st, ok := p.store.GetSubscribeTask(ctx, subID); ok && st.TimeoutStates != nil {
			if scopeState, has := st.TimeoutStates[scopeKey]; has {
				if strings.EqualFold(scopeState.LastTorrentHash, hash) && scopeState.IgnoreUntil > nowSec {
					return "ignored", ""
				}
			}
		}
	}

	// 10. Scope-level retry counter
	retryLimit := cfg.DownloadRetryLimitSafe()
	retryWindowSec := maxFloat(24*3600, timeoutSec*float64(retryLimit))
	failCount := 1
	if subID > 0 {
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			t := m[sid]
			if t.TimeoutStates == nil {
				t.TimeoutStates = map[string]TimeoutScopeState{}
			}
			sc := t.TimeoutStates[scopeKey]
			if sc.WindowStart <= 0 || nowSec-sc.WindowStart > retryWindowSec {
				sc = TimeoutScopeState{WindowStart: nowSec}
			}
			sc.FailCount++
			sc.LastFailTime = nowSec
			sc.LastTorrentHash = hash
			failCount = sc.FailCount
			if failCount >= retryLimit {
				sc.IgnoreUntil = nowSec + timeoutManualReviewIgnoreHours*3600
			}
			t.TimeoutStates[scopeKey] = sc
			m[sid] = t
			return true
		})
	}

	// get_timeout_reason: 下载时长、排队宽限、超时窗口内进度增长、连续低进度次数（对齐上游 DownloadMonitor.get_timeout_reason）
	startedAt := task.Time
	if startedAt <= 0 {
		startedAt = task.BaselineAt
	}
	if startedAt <= 0 {
		startedAt = nowSec
	}
	downloadHours := maxFloat(0, nowSec-startedAt) / 3600.0
	timeoutHours := timeoutSec / 3600.0
	queueGraceText := ""
	if queueGrace > 0 {
		queueGraceText = fmt.Sprintf("排队宽限 %.2f/%g 小时，", queueGrace/3600.0, maxQueueGrace/3600.0)
	}
	reasonDetail := fmt.Sprintf("订阅种子，下载时长 %.2f 小时，%s超时窗口 %g 小时内进度增长 %.2f%%，低于 %g%%（低进度删除 %d/%d 次）",
		downloadHours, queueGraceText, timeoutHours, diffPct, float64(cfg.DownloadProgressThreshold), failCount, retryLimit)

	// 11. Manual review vs Timeout deletion
	if failCount >= retryLimit {
		return "manual_review", reasonDetail
	}
	return "timeout", reasonDetail
}

// locateTorrentInOtherDownloaders 在除原下载器外的其他已配置下载器快照中复核种子：
// found=命中（返回下载器与种子信息）；absent=其他下载器均可达且无此种子；unknown=存在不可达下载器，本轮不计入缺失。
func locateTorrentInOtherDownloaders(exclude, hash string, byDL map[string]map[string]NormalizedTorrent, dlErrors map[string]error) (string, NormalizedTorrent, string) {
	names := make([]string, 0, len(byDL)+len(dlErrors))
	seen := map[string]bool{}
	for name := range byDL {
		if name == exclude || seen[name] {
			continue
		}
		names = append(names, name)
		seen[name] = true
	}
	for name := range dlErrors {
		if name == "*" || name == exclude || seen[name] {
			continue
		}
		names = append(names, name)
		seen[name] = true
	}
	sort.Strings(names)
	queryFailed := false
	for _, name := range names {
		if _, bad := dlErrors[name]; bad {
			queryFailed = true
			continue
		}
		if info, ok := byDL[name][hash]; ok {
			return name, info, "found"
		}
	}
	if queryFailed {
		return "", NormalizedTorrent{}, "unknown"
	}
	return "", NormalizedTorrent{}, "absent"
}

// runDownloadTimeoutCheck implements DownloadMonitor.run_timeout_check() with batch downloader snapshot & tri-state manual delete detection.
func (p *Plugin) runDownloadTimeoutCheck(ctx context.Context, cfg Config) (checked, deleted, completedClean int) {
	torrents := p.store.ReadTorrents(ctx)
	if len(torrents) == 0 {
		return 0, 0, 0
	}
	dlSnapshots, dlErrors := p.api.ListDownloadersSnapshot(ctx)
	if dlErrors["*"] != nil {
		return 0, 0, 0
	}
	// Index live torrents by downloader -> hash and global hash
	byDL := map[string]map[string]NormalizedTorrent{}
	globalLive := map[string]NormalizedTorrent{}
	for dlName, list := range dlSnapshots {
		subMap := map[string]NormalizedTorrent{}
		for _, t := range list {
			subMap[t.Hash] = t
			globalLive[t.Hash] = t
		}
		byDL[dlName] = subMap
	}

	manualEnabled := cfg.DownloadMonitorEnabled && cfg.ManualDeleteListen
	searchedSubs := map[int64]bool{}

	for hash, task := range torrents {
		checked++
		normHash := strings.ToLower(strings.TrimSpace(hash))

		// Lookup torrent with tri-state presence (present: nil=indeterminate, true=found, false=confirmed absent)
		var liveInfo *NormalizedTorrent
		var present *bool
		if task.Downloader != "" {
			if _, hasErr := dlErrors[task.Downloader]; hasErr {
				present = nil
			} else if dlMap, ok := byDL[task.Downloader]; ok {
				if info, found := dlMap[normHash]; found {
					cp := info
					liveInfo = &cp
					tr := true
					present = &tr
				} else {
					fa := false
					present = &fa
				}
			}
		} else {
			if info, found := globalLive[normHash]; found {
				cp := info
				liveInfo = &cp
				tr := true
				present = &tr
			} else if len(dlErrors) == 0 && len(byDL) > 0 {
				fa := false
				present = &fa
			}
		}

		// Case 1: Present in downloader
		if liveInfo != nil {
			if task.MissingCount > 0 {
				_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
					if t, ok := m[hash]; ok && t.MissingCount > 0 {
						t.MissingCount = 0
						m[hash] = t
						return true
					}
					return false
				})
			}
			if liveInfo.Completed {
				p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
				completedClean++
				continue
			}
			if !cfg.DownloadMonitorEnabled {
				continue
			}
			var sub *SubscribeRecord
			if task.SubscribeID > 0 {
				sub, _ = p.api.GetSubscribe(ctx, task.SubscribeID)
			}
			action, detail := p.evaluateTorrentState(ctx, cfg, *liveInfo, sub)
			switch action {
			case "timeout", "delete_tracker":
				if sub != nil {
					searchAllowed := cfg.AutoSearchWhenDelete && !searchedSubs[sub.ID]
					if searchAllowed {
						searchedSubs[sub.ID] = true
					}
					p.handleTorrentDeletedWithGuard(ctx, cfg, sub, normHash, action, detail, liveInfo.Downloader, liveInfo.AddOn, true, searchAllowed)
					deleted++
				}
			case "manual_review":
				if sub != nil {
					p.recordAudit(ctx, "下载监控", formatSubscribe(sub), "连续超时转人工复核", detail)
					if cfg.Notify {
						p.notifyDownloadEvent(ctx, sub, &task, "timeout_manual_review", detail, 0, timeoutManualReviewIgnoreHours)
					}
				}
			}
			continue
		}

		// Case 2: Absent from downloader
		if present == nil || *present {
			continue // downloader unreachable -> indeterminate, do not bump missing_count
		}
		// 跨下载器复核：转移做种把种子移到其他下载器时，不应判为手动删除。
		if otherName, otherInfo, otherStatus := locateTorrentInOtherDownloaders(task.Downloader, normHash, byDL, dlErrors); otherStatus == "found" {
			if task.MissingCount > 0 {
				_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
					if t, ok := m[hash]; ok && t.MissingCount > 0 {
						t.MissingCount = 0
						m[hash] = t
						return true
					}
					return false
				})
			}
			if otherInfo.Completed {
				p.recordAudit(ctx, "下载监控", formatSubscribeLabel(nil, task.SubscribeID),
					fmt.Sprintf("种子已转移至下载器 %s 且已完成", otherName),
					fmt.Sprintf("hash=%s，将从订阅下载任务中移除", normHash))
				p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
				completedClean++
			} else {
				dstName := otherName
				_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
					if t, ok := m[hash]; ok {
						t.Downloader = dstName
						t.MissingCount = 0
						m[hash] = t
						return true
					}
					return false
				})
				p.recordAudit(ctx, "下载监控", formatSubscribeLabel(nil, task.SubscribeID),
					fmt.Sprintf("种子已转移至下载器 %s", otherName),
					fmt.Sprintf("hash=%s，已更新跟踪下载器", normHash))
			}
			continue
		} else if otherStatus == "unknown" {
			// 其他下载器不可达或查询失败，本轮不计入缺失
			continue
		}
		if !manualEnabled {
			p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
			continue
		}
		// Debounce 2 consecutive confirmed-absent polls
		missCount := 0
		_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
			if t, ok := m[hash]; ok {
				t.MissingCount++
				missCount = t.MissingCount
				m[hash] = t
				return true
			}
			return false
		})
		if missCount < manualMissThreshold {
			continue
		}
		var sub *SubscribeRecord
		if task.SubscribeID > 0 {
			sub, _ = p.api.GetSubscribe(ctx, task.SubscribeID)
		}
		if sub != nil && cfg.DownloadMonitorEnabled {
			searchAllowed := cfg.AutoSearchWhenDelete && !searchedSubs[sub.ID]
			if searchAllowed {
				searchedSubs[sub.ID] = true
			}
			p.handleTorrentDeleted(ctx, cfg, sub, normHash, "manual", "下载器中种子已被手动移除", task.Downloader, false, searchAllowed)
			deleted++
		} else {
			p.cleanLocalTorrentTask(ctx, cfg, task.SubscribeID, normHash)
		}
	}
	return checked, deleted, completedClean
}

// ==================== 3. TorrentCleanup Orchestration (download/cleanup.py) ====================

// isLikelyMultiVersionSubscribe 判断订阅是否启用了多版本/多规格规则。
func (p *Plugin) isLikelyMultiVersionSubscribe(sub *SubscribeRecord) bool {
	if sub == nil {
		return false
	}
	return strings.TrimSpace(sub.VersionMode) != "" || sub.IncludeVariants || len(sub.IncludeVariantTypes) > 0
}

// rollbackDeletedDownloadEpisodes 通过最新宿主原生受控 rollback-episodes 回退被删除/拦截下载对应的已完成集数，
// 由宿主持锁移除 completed_episodes、同步清理洗版优先级/达标标记并重算缺集进度；不再裸写受保护字段或降级回退。
func (p *Plugin) rollbackDeletedDownloadEpisodes(ctx context.Context, sub *SubscribeRecord, drop []int, versionID ...string) bool {
	if sub == nil || sub.ID <= 0 {
		return false
	}
	var eps []int
	switch {
	case isTVSub(sub) && len(drop) > 0:
		eps = normalizePositiveInts(drop)
		if len(eps) == 0 {
			return false
		}
	case isMovieSub(sub):
		eps = nil
	default:
		return false
	}
	vID := ""
	if len(versionID) > 0 {
		vID = strings.TrimSpace(versionID[0])
	}
	// 多版本订阅缺少 version_id 时，宿主空 version_id 会回退全部版本的对应集；宁可不回退也不能误清其它版本。
	if vID == "" && p.isLikelyMultiVersionSubscribe(sub) {
		p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "回退已完成集数跳过", "多版本订阅缺少版本标识(version_id)，已跳过受控回退以避免误清其它版本已完成集")
		return false
	}
	rb, ok := p.api.(hostSubscribeRollbackAPI)
	if !ok {
		p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "回退已完成集数失败", "宿主受控回退接口未实现")
		return false
	}
	res, herr := rb.HostRollbackSubscribeEpisodes(ctx, sub.ID, eps, vID)
	if herr != nil {
		p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "宿主受控回退集数失败", herr.Error())
		return false
	}
	if !res.Applied {
		p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "回退已完成集数失败", "宿主受控回退未生效")
		return false
	}
	if res.Updated != nil {
		if refreshed := subscribeRecordFromHostItem(*res.Updated); refreshed != nil && refreshed.ID > 0 {
			*sub = *refreshed
		}
	}
	msg := fmt.Sprintf("宿主受控回退确认集数 %v 无需回退（completed 未包含）", eps)
	if res.Changed {
		removed := res.Removed
		if len(removed) == 0 {
			removed = eps
		}
		msg = fmt.Sprintf("宿主受控 rollback-episodes 已回退集数 %v 并清理洗版态/重算进度", removed)
	}
	p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "回退已完成集数(宿主受控回退)", msg)
	return true
}

// handleTorrentDeleted 在调用方未持有下载器快照 added_on 时使用：
// 内部会按需重新读取下载器快照解析代际 added_on，解析不到正数 added_on 时放弃删种（绝不 hash-only 删除）。
func (p *Plugin) handleTorrentDeleted(
	ctx context.Context,
	cfg Config,
	sub *SubscribeRecord,
	torrentHash, reason, reasonDetail, downloader string,
	deleteFromDownloader bool,
	searchEnabled bool,
) {
	p.handleTorrentDeletedWithGuard(ctx, cfg, sub, torrentHash, reason, reasonDetail, downloader, 0, deleteFromDownloader, searchEnabled)
}

// handleTorrentDeletedWithGuard 同 handleTorrentDeleted，并携带调用方已持有的下载器快照 added_on
// （如超时巡检刚采集的快照值）。宿主 downloader.delete_guard.v1 会用该值做删种代际校验，
// 避免扫描后同 hash 任务被删除重加时误删新任务。
func (p *Plugin) handleTorrentDeletedWithGuard(
	ctx context.Context,
	cfg Config,
	sub *SubscribeRecord,
	torrentHash, reason, reasonDetail, downloader string,
	addedOn int64,
	deleteFromDownloader bool,
	searchEnabled bool,
) {
	var subID int64
	if sub != nil {
		subID = sub.ID
	}
	allTorrents := p.store.ReadTorrents(ctx)
	task, hasTask := allTorrents[torrentHash]
	if !hasTask {
		task = TorrentTask{Hash: torrentHash, SubscribeID: subID, Downloader: downloader}
	}

	// 1. Archive delete fingerprint BEFORE cleaning torrent task.
	// 删除指纹同时服务于“跳过近期删除资源”，即使下载监控关闭也要记录识别增强/其他路径触发的删除。
	if torrentHash != "" {
		saveDeleteFingerprint(ctx, p.store, task, reason, p.now())
	}

	// 2. Rollback subscription progress / completed episodes
	// 宿主受控回滚成功时记录 rolledBack，避免后续再次对同一订阅发起第二次洗版回滚（防重复/防过宽清优先级）。
	rolledBack := false
	if sub != nil && sub.ID > 0 {
		if isTVSub(sub) && len(task.Episodes) > 0 {
			rolledBack = p.rollbackDeletedDownloadEpisodes(ctx, sub, task.Episodes, task.VersionRuleID)
		} else if isMovieSub(sub) {
			rolledBack = p.rollbackDeletedDownloadEpisodes(ctx, sub, nil, task.VersionRuleID)
		}
		if rolledBack {
			p.clearPriorityBaselineForTask(ctx, sub.ID, task.Enclosure)
		}
	}

	// 3. Delete torrent + downloaded files from downloader（必须携带 added_on 代际校验）
	if deleteFromDownloader && downloader != "" && torrentHash != "" {
		expected := addedOn
		if expected <= 0 {
			expected = task.AddedOn
		}
		p.deleteTorrentWithGuard(ctx, downloader, torrentHash, expected)
	}

	// 4. Rollback best-version priority if applicable (已由步骤 2 受控回滚则跳过，且仅回滚本次删除涉及集)
	if sub != nil && sub.BestVersion && !rolledBack {
		p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, task.Enclosure, task.Episodes, task.VersionRuleID)
	}

	// 5. Clean local task & release download_pending
	p.cleanLocalTorrentTask(ctx, cfg, subID, torrentHash)

	// 6. Schedule delayed supplement search
	delaySec := 0.0
	if searchEnabled && sub != nil && sub.ID > 0 {
		delaySec = p.scheduleDelayedSubscribeSearch(sub.ID, "种子删除处理")
	}

	// 7. Record audit & send NOTICE_DOWNLOAD
	p.recordAudit(ctx, "下载清理", formatSubscribe(sub), "已删除种子("+downloadReasonLabel(reason)+")",
		firstNonEmpty(reasonDetail, task.Title, torrentHash))
	if cfg.Notify {
		p.notifyDownloadEvent(ctx, sub, &task, reason, reasonDetail, delaySec, 0)
	}
}

// deleteTorrentWithGuard 经宿主 downloader.delete_guard.v1 代际校验删除下载任务（含文件）：
//   - 优先使用调用方已持有的快照 added_on；缺失时重新读取下载器快照解析任务当前 added_on；
//   - 解析不到正数 added_on（下载器不可达/任务已不存在/快照缺失 added_on）时放弃删除，
//     绝不退回 hash-only 删除，避免扫描后同 hash 任务被删除重加时误删新任务。
func (p *Plugin) deleteTorrentWithGuard(ctx context.Context, downloader, hash string, addedOn int64) {
	downloader = strings.TrimSpace(downloader)
	hash = strings.ToLower(strings.TrimSpace(hash))
	if downloader == "" || hash == "" {
		return
	}
	expected := addedOn
	if expected <= 0 {
		expected = p.lookupTorrentAddedOn(ctx, downloader, hash)
	}
	if expected <= 0 {
		pluginsdk.LogWarn("SubscribeAssistantEnhanced 跳过删种：缺少 added_on 代际校验", map[string]any{
			"downloader": downloader, "hash": hash,
		})
		return
	}
	ok, err := p.api.DeleteTorrent(ctx, downloader, hash, expected, true)
	if err != nil {
		pluginsdk.LogWarn("SubscribeAssistantEnhanced 删种失败或被代际校验拒绝", map[string]any{
			"downloader": downloader, "hash": hash, "added_on": expected, "error": RedactAuditText(err.Error()),
		})
		return
	}
	if !ok {
		pluginsdk.LogWarn("SubscribeAssistantEnhanced 宿主未删除种子", map[string]any{
			"downloader": downloader, "hash": hash, "added_on": expected,
		})
	}
}

// rememberTorrentAddedOn 记录下载器快照中的 added_on，供后续受控删种代际校验使用。
func (p *Plugin) rememberTorrentAddedOn(ctx context.Context, hash string, addedOn int64) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" || addedOn <= 0 {
		return
	}
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		t, ok := m[hash]
		if !ok || t.AddedOn == addedOn {
			return false
		}
		t.AddedOn = addedOn
		m[hash] = t
		return true
	})
}

// lookupTorrentAddedOn 从当前下载器快照解析指定任务的正数 added_on；下载器不可达或任务不存在返回 0。
func (p *Plugin) lookupTorrentAddedOn(ctx context.Context, downloader, hash string) int64 {
	if p.api == nil {
		return 0
	}
	snaps, errs := p.api.ListDownloadersSnapshot(ctx)
	if errs != nil {
		if errs["*"] != nil {
			return 0
		}
		if _, bad := errs[downloader]; bad {
			return 0
		}
	}
	for _, t := range snaps[downloader] {
		if strings.EqualFold(strings.TrimSpace(t.Hash), hash) && t.AddOn > 0 {
			return t.AddOn
		}
	}
	return 0
}

// ==================== 4. Post-Download Seconds-Level Interception (MP-Go Adaptation) ====================
// Because MP-Go v1.0.1 lacks synchronous pre-download ResourceSelection/ResourceSubmit plugin hooks,
// we perform seconds-level verification on newly added downloads for BOTH:
//   (a) skip_deletion (DeletesStore 3-layer fingerprint match)
//   (b) recognition_guard (RecognitionGuard rules + secondary recognition)

func (p *Plugin) postCheckNewDownload(ctx context.Context, cfg Config, sub *SubscribeRecord, task TorrentTask) bool {
	if sub == nil || task.Hash == "" {
		return false
	}
	// 原子抢占 evaluated 标记：OnEvent goroutine 与 watcher syncRecentDownloads 可能并发进入，
	// 只有成功把 false→true 的一路继续执行，避免重复删种/回滚/通知。
	claimed := false
	_ = p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		t, ok := m[task.Hash]
		if !ok || t.PostCheckEvaluated {
			return false
		}
		t.PostCheckEvaluated = true
		m[task.Hash] = t
		claimed = true
		return true
	})
	if !claimed {
		return false
	}

	// (A) Skip recently deleted resources（独立开关：不依赖下载超时监控同时开启）
	if cfg.SkipDeletion {
		if hit, rec := matchDeleteFingerprint(ctx, p.store, []string{task.Hash}, task.Site, task.SiteName, task.Enclosure, task.PageURL, true); hit {
			detail := fmt.Sprintf("事后秒级核验命中近期删除指纹（原删除原因：%s）", downloadReasonLabel(rec.DeleteType))
			p.handleTorrentDeleted(ctx, cfg, sub, task.Hash, "skip_deleted", detail, task.Downloader, true, cfg.AutoSearchWhenDelete)
			return true
		}
	}

	// (B) Recognition guard post-download verification
	if cfg.RecognitionGuardMode != "off" {
		mi, _ := p.api.FetchMediaInfo(ctx, sub)
		var eps []TMDBEpisode
		if isTVSub(sub) && isFullBestVersionSub(sub) && mi != nil && mi.TMDBID > 0 && subscribeSeason(sub) != nil {
			eps, _ = p.api.FetchTMDBEpisodes(ctx, mi.TMDBID, *subscribeSeason(sub), subscribeEpisodeGroup(sub))
		}
		cand := RecognitionCandidate{
			Title:       task.Title,
			Description: task.Description,
			SiteName:    task.SiteName,
			Enclosure:   task.Enclosure,
			PageURL:     task.PageURL,
			Episodes:    task.Episodes,
		}
		dec := p.currentRecGuard().EvaluateSingle(ctx, cfg, sub, mi, eps, cand)
		p.recordAudit(ctx, "识别增强", formatSubscribe(sub), fmt.Sprintf("复核结果：%s (%s)", dec.FinalAction, dec.Code), dec.Reason)

		if cfg.Notify && cfg.RecognitionGuardNotify != "off" {
			p.notifyRecognitionDecision(ctx, cfg, sub, mi, cand, dec)
		}
		// Only delete when FinalAction is block/soft_block (audit mode rewrites FinalAction to observe!)
		if dec.FinalAction == "block" || dec.FinalAction == "soft_block" {
			detail := fmt.Sprintf("识别增强拦截（%s）：%s", dec.Code, dec.Reason)
			p.handleTorrentDeleted(ctx, cfg, sub, task.Hash, "recognition_guard", detail, task.Downloader, true, cfg.AutoSearchWhenDelete)
			return true
		}
	}
	return false
}

// ==================== 5. Subscription History & File Cleanup (cleanup/subscription.py) ====================

func cleanupSceneForSubscribe(sub *SubscribeRecord) (scene string, label string) {
	if isFullBestVersionSub(sub) {
		return "best_version", "洗版"
	}
	if isTVEpisodeBestVersionSub(sub) {
		return "best_version_episode", "分集洗版"
	}
	return "normal", "普通订阅"
}

func cleanupEnabledForSubscribe(cfg Config, sub *SubscribeRecord) (bool, string, string) {
	mt := resolveSubscribeMediaType(sub)
	if mt == MediaTypeUnknown {
		return false, "", ""
	}
	scope := cfg.SubscriptionCleanupHistoryType
	typeOK := scope == "all" || (scope == "movie" && mt == MediaTypeMovie) || (scope == "tv" && mt == MediaTypeTV)
	if !typeOK {
		return false, "", ""
	}
	scene, label := cleanupSceneForSubscribe(sub)
	for _, sc := range cfg.SubscriptionCleanupHistoryScenes {
		if sc == scene {
			return true, scene, label
		}
	}
	return false, "", ""
}

// handleDownloadStageHistoryCleanup implements Stage 1 (cleaning old source files & transfer records while snapshotting Stage 2).
func (p *Plugin) handleDownloadStageHistoryCleanup(ctx context.Context, cfg Config, sub *SubscribeRecord, torrentTitle string, torrentEps []int) {
	ok, scene, modeLabel := cleanupEnabledForSubscribe(cfg, sub)
	if !ok || sub == nil {
		return
	}
	mt := resolveSubscribeMediaType(sub)
	actualEps := normalizePositiveInts(torrentEps)
	if len(actualEps) == 0 && torrentTitle != "" {
		actualEps = parseTitleEpisodes(torrentTitle)
	}

	// Coverage check for Full-Season TV Best Version
	if mt == MediaTypeTV && scene == "best_version" {
		targetEps := targetEpisodeRange(sub)
		if len(actualEps) == 0 || len(targetEps) == 0 || !isIntSubset(targetEps, actualEps) {
			p.recordAudit(ctx, "订阅清理", formatSubscribe(sub), "跳过历史清理（覆盖校验未通过）",
				fmt.Sprintf("目标 %s vs 资源 %s", formatEpisodeListBrief(targetEps), formatEpisodeListBrief(actualEps)))
			if cfg.Notify {
				p.notifyCleanupSkipped(ctx, sub, torrentTitle, formatEpisodeListBrief(targetEps), formatEpisodeListBrief(actualEps))
			}
			return
		}
	}

	src, mediaID := subscribeMediaIdentity(sub)
	if src == "" || mediaID == "" {
		return
	}
	seasonStr := ""
	if mt == MediaTypeTV {
		if s := subscribeSeason(sub); s == nil {
			return
		} else {
			seasonStr = fmt.Sprintf("S%02d", *s)
		}
	}

	var targetEps []int
	if mt == MediaTypeTV && (scene == "normal" || scene == "best_version_episode") {
		if len(actualEps) == 0 {
			return // refuse to widen scope when episode cannot be identified
		}
		targetEps = actualEps
	}

	histories, err := p.api.ListTransferHistory(ctx, sub.Name, 100)
	if err != nil || len(histories) == 0 {
		return
	}
	var matched []TransferHistoryEntry
	subYear := extractYearStr(sub.Year)
	for _, h := range histories {
		if normalizeMediaType(h.Type) != mt {
			continue
		}
		// #568：优先用整理历史暴露的规范媒体身份匹配；任一侧缺失身份时回退旧 TMDBID/标题逻辑。
		if identityMatched, decided := transferHistoryIdentityMatchesSubscribe(h, sub); decided {
			if !identityMatched {
				continue
			}
		} else {
			if sub.TMDBID > 0 && h.TMDBID > 0 {
				if h.TMDBID != sub.TMDBID {
					continue
				}
			} else if !strings.EqualFold(strings.TrimSpace(h.Title), strings.TrimSpace(sub.Name)) {
				// 缺 TMDBID 时至少要标题完全一致，不能用搜索返回的相似标题记录执行不可逆删除。
				continue
			}
		}
		if subYear != "" {
			if hy := extractYearStr(h.Year); hy != "" && hy != subYear {
				continue
			}
		}
		if seasonStr != "" && !historySeasonIncludes(h.Seasons, seasonStr) {
			continue
		}
		// #568：订阅带剧集组且历史行也带剧集组时要求一致；旧宿主/旧行为空值时不限制。
		if subGroup := subscribeEpisodeGroup(sub); subGroup != "" && h.EpisodeGroup != "" && h.EpisodeGroup != subGroup {
			continue
		}
		if len(targetEps) > 0 {
			hEps := parseHistoryEpisodes(h.Episodes)
			if !intsIntersect(hEps, targetEps) {
				continue
			}
		}
		matched = append(matched, h)
	}
	if len(matched) == 0 {
		return
	}

	// Stage 1a: Persist Stage-2 cleanup snapshot FIRST
	epKey := "all"
	if len(targetEps) > 0 {
		parts := make([]string, len(targetEps))
		for i, e := range targetEps {
			parts[i] = strconv.Itoa(e)
		}
		epKey = strings.Join(parts, ",")
	}
	taskKey := strings.Join([]string{src, mediaID, mt, seasonStr, scene, epKey}, "|")
	// Stage 2 由整理完成事件按 tmdb_id 匹配；若订阅同时具备 TMDBID（即使原始来源是 douban/bangumi），
	// 快照身份统一写为 canonical themoviedb:tmdbID，避免非 TMDB 来源订阅的 Stage 2 永不消费。
	snapSource, snapMediaID := src, mediaID
	if sub.TMDBID > 0 {
		snapSource = "themoviedb"
		snapMediaID = strconv.Itoa(sub.TMDBID)
	}
	snap := CleanupSnapshot{
		SubscribeID:       sub.ID,
		SubscribeDesc:     formatSubscribeDesc(sub),
		SubscribeImage:    getSubscribeImage(sub, nil),
		Username:          sub.Username,
		MediaSource:       snapSource,
		MediaID:           snapMediaID,
		OriginMediaSource: src,
		OriginMediaID:     mediaID,
		Type:              mt,
		Season:            seasonStr,
		EpisodeGroup:      subscribeEpisodeGroup(sub),
		Scene:             scene,
		TargetEpisodes:    targetEps,
		ModeLabel:         modeLabel,
		Histories:         matched,
		Time:              float64(p.now().Unix()),
	}
	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m[taskKey] = snap
		return true
	})

	// Stage 1b: Delete old source files & transfer records (keeping dest files until Stage 2)
	// 注意宿主 DeleteTransferHistory 会同时删除整理记录行，因此 Stage 2 必须按快照内 Dest 路径受控删文件，不能再次按历史 ID 删除。
	var srcPaths []string
	stage1OK, stage1Failed := 0, 0
	for _, h := range matched {
		if h.Src != "" {
			srcPaths = append(srcPaths, h.Src)
		}
		if h.ID > 0 {
			if err := p.api.DeleteTransferHistory(ctx, h.ID, true, false, false); err != nil {
				stage1Failed++
				pluginsdk.LogWarn("SubscribeAssistantEnhanced Stage 1 源文件/整理记录删除失败", map[string]any{
					"history_id": h.ID, "error": err.Error(),
				})
				continue
			}
		}
		stage1OK++
	}
	p.recordAudit(ctx, "订阅清理", formatSubscribe(sub), fmt.Sprintf("已处理 %d 条旧整理记录（成功 %d，失败 %d）", len(matched), stage1OK, stage1Failed), modeLabel)
	if cfg.Notify {
		p.notifyCleanupStage(ctx, sub, snap, "source", stage1OK, srcPaths)
	}
}

// transferCompleteContext 是 transfer.complete 事件携带的规范媒体身份与剧集组（宿主 main #568
// event.transfer_complete.context.v1）。旧宿主三个字段均为空，匹配回退到 TMDBID 兼容路径。
type transferCompleteContext struct {
	MediaSource  string
	MediaID      string
	EpisodeGroup string
}

// cleanupSnapshotMatchesTransfer 判断清理快照是否对应当前整理完成事件：
//   - 身份：优先事件 media_source/media_id（可匹配快照规范化身份或订阅原始主身份），
//     兼容旧宿主/旧快照的 themoviedb + tmdbID 匹配；
//   - 剧集组：事件与快照两侧都带剧集组时必须一致；任一侧缺省时保留旧行为。
func cleanupSnapshotMatchesTransfer(snap CleanupSnapshot, tmdbID int, ev transferCompleteContext, mt, seasonStr string) bool {
	if snap.Type != "" && snap.Type != mt {
		return false
	}
	evSource := normalizeMediaSourceKey(ev.MediaSource)
	evID := strings.TrimSpace(ev.MediaID)
	identityMatched := false
	snapSource := normalizeMediaSourceKey(snap.MediaSource)
	snapID := strings.TrimSpace(snap.MediaID)
	originSource := normalizeMediaSourceKey(snap.OriginMediaSource)
	originID := strings.TrimSpace(snap.OriginMediaID)
	if evSource != "" && evID != "" {
		// 事件带显式规范身份（#568）：优先按 canonical/原始主身份精确匹配。
		if (snapSource == evSource && snapID == evID) || (originSource == evSource && originID == evID) {
			identityMatched = true
		} else {
			// 同源显式身份冲突（例如 douban 不同 ID）视为不同媒体，直接拒绝，绝不借 TMDBID 误消费。
			sameSourceConflict := (snapSource == evSource && snapID != "") || (originSource == evSource && originID != "")
			if !sameSourceConflict {
				// 跨来源仅当 TMDBID 能桥接时确认同一媒体（旧快照/仅 TMDB 派生身份场景）。
				if tmdbID > 0 {
					if snapSource == "tmdb" && snapID == strconv.Itoa(tmdbID) {
						identityMatched = true
					} else if originSource == "tmdb" && originID == strconv.Itoa(tmdbID) {
						identityMatched = true
					}
				}
			}
		}
	} else if tmdbID > 0 {
		// 旧宿主事件（无 media_source/media_id）：回退 canonical themoviedb + tmdb_id 匹配。
		if snapSource == "tmdb" && snapID == strconv.Itoa(tmdbID) {
			identityMatched = true
		} else if originSource == "tmdb" && originID == strconv.Itoa(tmdbID) {
			identityMatched = true
		}
	}
	if !identityMatched {
		return false
	}
	if snap.Type == MediaTypeTV && snap.Season != "" && snap.Season != seasonStr {
		return false
	}
	evGroup := strings.TrimSpace(ev.EpisodeGroup)
	snapGroup := strings.TrimSpace(snap.EpisodeGroup)
	if evGroup != "" && snapGroup != "" && evGroup != snapGroup {
		return false
	}
	return true
}

// handleTransferStageHistoryCleanup implements Stage 2: consumes matching cleanup snapshot and removes old dest library files.
// 保留旧调用签名（无事件上下文）供内部/历史测试复用；事件路径使用 WithContext 版本传入 #568 上下文。
func (p *Plugin) handleTransferStageHistoryCleanup(ctx context.Context, cfg Config, tmdbID int, mediaType string, season *int, epNum *int, destPath string) {
	p.handleTransferStageHistoryCleanupWithContext(ctx, cfg, transferCompleteContext{}, tmdbID, mediaType, season, epNum, destPath)
}

// handleTransferStageHistoryCleanupWithContext 是 Stage 2 的实际实现：消费匹配的清理快照并删除旧媒体库目标文件。
func (p *Plugin) handleTransferStageHistoryCleanupWithContext(ctx context.Context, cfg Config, ev transferCompleteContext, tmdbID int, mediaType string, season *int, epNum *int, destPath string) {
	ev.MediaSource = strings.TrimSpace(ev.MediaSource)
	ev.MediaID = strings.TrimSpace(ev.MediaID)
	ev.EpisodeGroup = strings.TrimSpace(ev.EpisodeGroup)
	if tmdbID <= 0 && (normalizeMediaSourceKey(ev.MediaSource) == "" || ev.MediaID == "") {
		return
	}
	mt := normalizeMediaType(mediaType)
	if mt == MediaTypeUnknown {
		return
	}
	seasonStr := ""
	if mt == MediaTypeTV && season != nil {
		seasonStr = fmt.Sprintf("S%02d", *season)
	}
	var eventEps []int
	if epNum != nil && *epNum > 0 {
		eventEps = []int{*epNum}
	} else if destPath != "" {
		eventEps = parsePathEpisodeNumbers(destPath)
	}
	p.claimAndCleanStage2(ctx, cfg, func(snap CleanupSnapshot) bool {
		return cleanupSnapshotMatchesTransfer(snap, tmdbID, ev, mt, seasonStr)
	}, eventEps)
}

// deleteStage2HistoryFiles 删除 Stage 2 命中的旧目标媒体文件（含显式 STRM 路径）。
// 生产宿主桥（MPClient）在 Stage 1 已删除历史记录行，故优先按快照保存的 Dest 路径走 /host/v1/storage/delete-file；
// 不支持按路径删除的旧测试桩回退 DeleteTransferHistory 兼容接口。
func (p *Plugin) deleteStage2HistoryFiles(ctx context.Context, h TransferHistoryEntry) error {
	if deleter, ok := p.api.(hostMediaFileDeleter); ok {
		seenPath := map[string]bool{}
		var errMsgs []string
		for _, rawPath := range []string{h.Dest, h.StrmPath} {
			fp := strings.TrimSpace(rawPath)
			if fp == "" || seenPath[fp] {
				continue
			}
			seenPath[fp] = true
			if _, err := deleter.DeleteMediaFile(ctx, h.DestStorage, fp); err != nil {
				errMsgs = append(errMsgs, err.Error())
			}
		}
		if len(errMsgs) > 0 {
			return fmt.Errorf("%s", strings.Join(errMsgs, "；"))
		}
		return nil
	}
	if h.ID > 0 {
		return p.api.DeleteTransferHistory(ctx, h.ID, false, true, true)
	}
	return nil
}

func cleanupHistoryItemKey(h TransferHistoryEntry) string {
	if h.ID > 0 {
		return fmt.Sprintf("id:%d", h.ID)
	}
	return h.Src + "|" + h.Dest + "|" + h.Episodes
}

// claimAndCleanStage2 原子按集部分消费快照、在新整理落盘前删除旧目标文件；失败子集无损恢复以便重试。
// 对齐 SubscriptionCleanup._consume_clear_history_task / handle_history_clear / clear_transfer_dest_histories。
func (p *Plugin) claimAndCleanStage2(ctx context.Context, cfg Config, matchFn func(CleanupSnapshot) bool, eventEps []int) {
	eventEps = normalizePositiveInts(eventEps)
	nowSec := float64(p.now().Unix())

	var claimedKey string
	var claimed CleanupSnapshot
	found := false

	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		// 按 task_key 排序保证多候选快照并存时消费顺序稳定（Python dict 为插入序，KV JSON 无顺序时以键序消除随机性）
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			snap := m[k]
			if !matchFn(snap) {
				continue
			}
			if snap.Type == MediaTypeTV && (snap.Scene == "normal" || snap.Scene == "best_version_episode") && len(eventEps) == 0 {
				continue // 文件级显式集数保护（对齐 _match_clear_history_task 要求 meta_episodes）
			}
			if len(snap.TargetEpisodes) > 0 && !intsIntersect(snap.TargetEpisodes, eventEps) {
				continue
			}
			if snap.Time <= 0 || nowSec-snap.Time > cleanupSnapshotTTLSeconds {
				continue
			}
			if (snap.Scene == "normal" || snap.Scene == "best_version_episode") && len(eventEps) > 0 {
				var consumed, remaining []TransferHistoryEntry
				for _, h := range snap.Histories {
					if intsIntersect(parseHistoryEpisodes(h.Episodes), eventEps) {
						consumed = append(consumed, h)
					} else {
						remaining = append(remaining, h)
					}
				}
				if len(consumed) > 0 {
					claimed = snap
					claimed.Histories = consumed
					eventEpSet := intSliceToSet(eventEps)
					var consumedTarget []int
					for _, ep := range snap.TargetEpisodes {
						if eventEpSet[ep] {
							consumedTarget = append(consumedTarget, ep)
						}
					}
					if len(consumedTarget) == 0 {
						consumedTarget = append([]int(nil), eventEps...)
						sort.Ints(consumedTarget)
					}
					claimed.TargetEpisodes = consumedTarget
					claimedKey = k
					if len(remaining) > 0 {
						remainingSet := map[int]bool{}
						for _, h := range remaining {
							for _, ep := range parseHistoryEpisodes(h.Episodes) {
								remainingSet[ep] = true
							}
						}
						var remainingTarget []int
						if len(snap.TargetEpisodes) > 0 {
							for _, ep := range snap.TargetEpisodes {
								if remainingSet[ep] {
									remainingTarget = append(remainingTarget, ep)
								}
							}
						} else {
							for ep := range remainingSet {
								remainingTarget = append(remainingTarget, ep)
							}
							sort.Ints(remainingTarget)
						}
						snap.Histories = remaining
						snap.TargetEpisodes = remainingTarget
						m[k] = snap
					} else {
						delete(m, k)
					}
					found = true
					return true
				}
			}
			claimed = snap
			claimedKey = k
			delete(m, k)
			found = true
			return true
		}
		return false
	})

	if !found {
		return
	}
	var destPaths []string
	var failed []TransferHistoryEntry
	for _, h := range claimed.Histories {
		if h.Dest != "" {
			destPaths = append(destPaths, h.Dest)
		}
		if err := p.deleteStage2HistoryFiles(ctx, h); err != nil {
			failed = append(failed, h)
			pluginsdk.LogWarn("SubscribeAssistantEnhanced Stage 2 目标文件删除失败", map[string]any{
				"history_id": h.ID, "dest": h.Dest, "error": err.Error(),
			})
		}
	}
	if len(failed) > 0 {
		// 失败子集原子恢复（按上游 _restore_clear_history_task 收窄恢复 target_episodes，不与剩余项目标集简单并集放大）
		_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
			restoreTarget := func(failedEps map[int]bool, fallback []int) []int {
				var out []int
				for ep := range failedEps {
					out = append(out, ep)
				}
				sort.Ints(out)
				if len(out) == 0 {
					return append([]int(nil), fallback...)
				}
				return out
			}
			failedEps := map[int]bool{}
			for _, h := range failed {
				for _, ep := range parseHistoryEpisodes(h.Episodes) {
					failedEps[ep] = true
				}
			}
			if len(claimed.TargetEpisodes) > 0 {
				for ep := range failedEps {
					if !intSliceToSet(claimed.TargetEpisodes)[ep] {
						delete(failedEps, ep)
					}
				}
			}
			if existing, ok := m[claimedKey]; ok {
				merged := append([]TransferHistoryEntry(nil), failed...)
				seen := map[string]bool{}
				for _, h := range merged {
					seen[cleanupHistoryItemKey(h)] = true
				}
				for _, h := range existing.Histories {
					if !seen[cleanupHistoryItemKey(h)] {
						merged = append(merged, h)
					}
				}
				existing.Histories = merged
				existing.TargetEpisodes = unionIntSlices(existing.TargetEpisodes, restoreTarget(failedEps, claimed.TargetEpisodes))
				m[claimedKey] = existing
				return true
			}
			restored := claimed
			restored.Histories = failed
			restored.TargetEpisodes = restoreTarget(failedEps, claimed.TargetEpisodes)
			m[claimedKey] = restored
			return true
		})
		p.recordAudit(ctx, "订阅清理", claimed.SubscribeDesc, "旧媒体库文件部分删除失败已保留重试", fmt.Sprintf("失败 %d 条", len(failed)))
		return
	}
	p.recordAudit(ctx, "订阅清理", claimed.SubscribeDesc, fmt.Sprintf("已清理 %d 条旧媒体库文件", len(claimed.Histories)), claimed.ModeLabel)
	if cfg.Notify {
		p.notifyCleanupStage(ctx, nil, claimed, "dest", len(claimed.Histories), destPaths)
	}
}

// migrateCleanupSnapshotIdentitiesInStore mirrors SubscriptionCleanup.migrate_snapshot_identities:
// legacy cleanup snapshots with only tmdbid gain canonical media_source/media_id without re-keying.
func migrateCleanupSnapshotIdentitiesInStore(ctx context.Context, store *TaskStore) int {
	if store == nil {
		return 0
	}
	migrated := 0
	_ = store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		changed := false
		for k, snap := range m {
			if strings.TrimSpace(snap.MediaSource) != "" && strings.TrimSpace(snap.MediaID) != "" {
				continue
			}
			tid, ok := parsePositiveIntValue(snap.LegacyTMDBID)
			if !ok {
				continue
			}
			snap.MediaSource = "themoviedb"
			snap.MediaID = strconv.Itoa(tid)
			snap.LegacyTMDBID = nil
			m[k] = snap
			migrated++
			changed = true
		}
		return changed
	})
	return migrated
}

func cleanupExpiredHistorySnapshots(ctx context.Context, store *TaskStore, now time.Time) int {
	if store == nil {
		return 0
	}
	nowSec := float64(now.Unix())
	removed := 0
	_ = store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		changed := false
		for k, snap := range m {
			if snap.Time <= 0 || nowSec-snap.Time > cleanupSnapshotTTLSeconds {
				delete(m, k)
				removed++
				changed = true
			}
		}
		return changed
	})
	return removed
}

// manualReviewTitleReason mirrors SubscriptionCleanup._manual_review_title_reason:
// 将“订阅种子，…”改写为“订阅种子，下载连续超时，…”，其余前加“下载连续超时，”。
func manualReviewTitleReason(reasonDetail string) string {
	const prefix = "订阅种子，"
	if strings.HasPrefix(reasonDetail, prefix) {
		return prefix + "下载连续超时，" + strings.TrimPrefix(reasonDetail, prefix)
	}
	return "下载连续超时，" + reasonDetail
}

func downloadReasonLabel(reason string) string {
	switch reason {
	case "timeout", "download_timeout":
		return "超时无进度"
	case "delete_tracker":
		return "Tracker 返回内容包含删除关键字"
	case "manual":
		return "订阅种子手动删除"
	case "skip_deleted":
		return "命中近期删除资源指纹"
	case "recognition_guard":
		return "识别增强风险拦截"
	case "timeout_manual_review":
		return "连续下载超时转人工复核"
	default:
		return nonEmptyOr(reason, "下载异常")
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func unionIntSlices(a, b []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(a)+len(b))
	for _, list := range [][]int{a, b} {
		for _, v := range list {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}
