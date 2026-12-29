package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// statsUnavailableMessage 是宿主缺口 #531 的诚实降级提示（写入日志、通知与页面错误）。
const statsUnavailableMessage = "Neo 宿主尚未提供站点用户统计读取能力（site.userdata，宿主缺口 #531），PT 人生快照同步暂不可用"

// syncPTLife 对应上游 __sync_pt_life：手动/定时/延迟重试上传 PT 人生快照，并执行通知与重试策略。
func (p *Plugin) syncPTLife(ctx context.Context, opts syncPTOptions) bool {
	startedMono := time.Now()
	trigger := "立即执行"
	if opts.IsRetry {
		trigger = "延迟重试"
	} else if opts.IsScheduledRun {
		trigger = "定时任务"
	}
	pluginsdk.LogInfo(fmt.Sprintf("[蜂巢 PT 人生] 开始 | 触发=%s", trigger))
	if opts.IsScheduledRun && !opts.IsRetry {
		p.mu.Lock()
		p.timedUpdateCurrentRetry = 0
		p.mu.Unlock()
	}
	cfg := p.currentConfig()
	if cfg.APIKey == "" {
		reason := "未配置 MP 专用 API Key，请先在论坛“隐秘的角落”生成并粘贴"
		notificationStatus := "未触发（立即执行）"
		if opts.IsScheduledRun {
			notificationStatus = p.sendInfoUpdateFailureNotification(ctx, reason)
		}
		pluginsdk.LogWarn(fmt.Sprintf("[蜂巢 PT 人生] 未执行 | 原因=%s | 通知=%s", reason, notificationStatus))
		return false
	}
	if !cfg.MPPushEnabled {
		pluginsdk.LogInfo("[蜂巢 PT 人生] 未执行 | 原因=设置中已关闭 PT 人生同步")
		return false
	}
	batchID := opts.RetryBatchID
	if strings.TrimSpace(batchID) == "" {
		batchID = p.newBatchID(p.nowUTC())
	}
	result, err := p.pushStatsWithRetries(ctx, 0, batchID)
	if err == nil {
		if status, statusErr := p.forumRequest(ctx, "GET", pathStatus, nil); statusErr != nil {
			pluginsdk.LogWarn("读取蜂巢 PT 资格状态失败：" + pyStr(statusErr))
		} else {
			status = p.syncIfRequested(ctx, status)
			p.notifyStatusTransition(ctx, status)
		}
		p.mu.Lock()
		p.timedUpdateCurrentRetry = 0
		p.mu.Unlock()
		p.cancelTask(jobInfoRetry)
		p.cancelTask(jobLocalStatsRetry)
		notificationStatus := p.sendNotification(ctx, "【✅ 蜂巢 PT 人生同步成功】",
			fmt.Sprintf("已上传 %d 个站点的最新快照。", snapshotSiteCount(result)))
		pluginsdk.LogInfo(fmt.Sprintf("[蜂巢 PT 人生] 成功 | 站点=%d | 耗时=%s 秒 | 通知=%s",
			snapshotSiteCount(result), formatFloatSeconds(time.Since(startedMono).Seconds()), notificationStatus))
		return true
	}

	var notReady *statsNotReadyError
	if errors.As(err, &notReady) {
		nextAttempt := opts.LocalRetryAttempt + 1
		if p.scheduleLocalStatsRetry(ctx, batchID, nextAttempt, opts.IsScheduledRun) {
			return false
		}
	}

	var nextRetryTime time.Time
	if opts.IsScheduledRun {
		p.mu.Lock()
		current := p.timedUpdateCurrentRetry
		p.mu.Unlock()
		if current < cfg.TimedUpdateRetryCount {
			p.mu.Lock()
			p.timedUpdateCurrentRetry++
			incremented := p.timedUpdateCurrentRetry
			p.mu.Unlock()
			due, schedErr := p.scheduleInfoUpdateRetry(ctx, batchID, incremented, cfg.TimedUpdateRetryCount)
			if schedErr != nil {
				p.mu.Lock()
				p.timedUpdateCurrentRetry--
				p.mu.Unlock()
				pluginsdk.LogError("蜂巢 PT 人生 安排延迟重试失败", map[string]any{"error": schedErr.Error()})
			} else {
				nextRetryTime = due
			}
		}
	}
	notificationStatus := p.sendInfoUpdateFailureNotification(ctx, pyStr(err))
	pluginsdk.LogError(fmt.Sprintf("[蜂巢 PT 人生] 失败 | 触发=%s | 耗时=%s 秒 | 下次重试=%s | 通知=%s | 原因=%s",
		trigger, formatFloatSeconds(time.Since(startedMono).Seconds()), formatLocalTime(nextRetryTime, p.loc), notificationStatus, pyStr(err)))
	return false
}

// scheduleInfoUpdateRetry 对应上游 _schedule_info_update_retry。
func (p *Plugin) scheduleInfoUpdateRetry(ctx context.Context, batchID string, current, max int) (time.Time, error) {
	cfg := p.currentConfig()
	interval := cfg.TimedUpdateRetryInterval
	if interval <= 0 {
		pluginsdk.LogWarn("信息更新重试间隔配置为0或负数，不安排重试")
		return time.Time{}, nil
	}
	scheduler := p.ensureScheduler()
	if scheduler == nil {
		return time.Time{}, fmt.Errorf("调度器不可用")
	}
	delay := time.Duration(interval) * time.Hour
	name := fmt.Sprintf("蜂巢信息更新重试 (%d/%d)", current, max)
	scheduler.scheduleIn(jobInfoRetry, name, delay, func(runCtx context.Context) {
		p.runBackground(runCtx, 20*time.Minute, func(workCtx context.Context) {
			p.syncPTLife(workCtx, syncPTOptions{IsScheduledRun: true, IsRetry: true, RetryBatchID: batchID})
		})
	})
	due := p.timeNow().Add(delay)
	pluginsdk.LogInfo(fmt.Sprintf("[蜂巢 PT 人生] 已安排重试 | 时间=%s | 进度=%d/%d",
		formatLocalTime(due, p.loc), current, max))
	return due, nil
}

// scheduleLocalStatsRetry 对应上游 _schedule_local_stats_retry：MP 统计尚未加载时本地短暂重试。
func (p *Plugin) scheduleLocalStatsRetry(ctx context.Context, batchID string, attempt int, isScheduledRun bool) bool {
	if attempt < 1 || attempt > len(localStatsRetryDelays) {
		return false
	}
	scheduler := p.ensureScheduler()
	if scheduler == nil {
		return false
	}
	delay := localStatsRetryDelays[attempt-1]
	name := fmt.Sprintf("蜂巢等待 MP 站点统计 (%d/%d)", attempt, len(localStatsRetryDelays))
	attemptCopy := attempt
	scheduled := isScheduledRun
	scheduler.scheduleIn(jobLocalStatsRetry, name, delay, func(runCtx context.Context) {
		p.runBackground(runCtx, 20*time.Minute, func(workCtx context.Context) {
			p.syncPTLife(workCtx, syncPTOptions{
				IsScheduledRun:    scheduled,
				IsRetry:           true,
				RetryBatchID:      batchID,
				LocalRetryAttempt: attemptCopy,
			})
		})
	})
	due := p.timeNow().Add(delay)
	pluginsdk.LogInfo(fmt.Sprintf("[蜂巢 PT 人生] 等待 MoviePilot 站点统计 | 下次=%s | 进度=%d/%d",
		formatLocalTime(due, p.loc), attempt, len(localStatsRetryDelays)))
	return true
}

// sendInfoUpdateFailureNotification 对应上游 _send_info_update_failure_notification。
func (p *Plugin) sendInfoUpdateFailureNotification(ctx context.Context, reason string) string {
	cfg := p.currentConfig()
	retryInfo := ""
	if due, ok := p.nextRun(jobInfoRetry); ok {
		p.mu.RLock()
		current := p.timedUpdateCurrentRetry
		p.mu.RUnlock()
		retryInfo = fmt.Sprintf("🔄 重试信息\n• 下次重试：%s\n• 重试进度：%d/%d\n━━━━━━━━━━\n",
			formatLocalTime(due, p.loc), current, cfg.TimedUpdateRetryCount)
	}
	text := fmt.Sprintf("📢 执行结果\n━━━━━━━━━━\n🕐 时间：%s\n❌ 状态：PT 人生同步失败\n💬 原因：%s\n━━━━━━━━━━\n%s",
		p.nowLocal().Format("2006-01-02 15:04:05"), reason, retryInfo)
	return p.sendNotification(ctx, "【❌ 蜂巢信息定时更新失败】", text)
}

// pushStatsWithRetries 对应上游 __push_stats_with_retries：串行化并复用同一个客户端批次号。
func (p *Plugin) pushStatsWithRetries(ctx context.Context, retryCount int, batchID string) (map[string]any, error) {
	if !p.pushMu.TryLock() {
		pluginsdk.LogInfo("已有 PT 人生同步任务在执行，复用最近结果", nil)
		if cached := p.lastPushResultSnapshot(); cached != nil {
			return cached, nil
		}
		return nil, fmt.Errorf("已有 PT 人生同步任务正在执行")
	}
	defer p.pushMu.Unlock()

	instance := p.instanceID()
	nowUTC := p.nowUTC()
	p.mu.Lock()
	ownsBatchID := p.currentBatchID == ""
	if ownsBatchID {
		if strings.TrimSpace(batchID) == "" {
			batchID = instance + "-" + nowUTC.Format("20060102150405") + "-" + randomHex(12)
		}
		p.currentBatchID = batchID
	}
	p.mu.Unlock()
	if ownsBatchID {
		defer func() {
			p.mu.Lock()
			p.currentBatchID = ""
			p.mu.Unlock()
		}()
	}

	cfg := p.currentConfig()
	configuredInterval := cfg.RetryInterval
	maxAttempts := retryCount + 1
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		result, err := p.apiPushStats(ctx)
		if err == nil {
			return result, nil
		}
		lastErr = err
		if attempt+1 >= maxAttempts {
			return nil, err
		}
		// 复用同一个 clientBatchId：响应丢失也不会产生第二份快照。
		interval := configuredInterval
		if interval < 1 {
			interval = 1
		}
		baseDelay := interval * 60
		if baseDelay > 900 {
			baseDelay = 900
		}
		delaySeconds := baseDelay
		for i := 0; i < attempt; i++ {
			delaySeconds *= 2
			if delaySeconds >= 1800 {
				delaySeconds = 1800
				break
			}
		}
		if delaySeconds > 1800 {
			delaySeconds = 1800
		}
		delay := time.Duration(delaySeconds)*time.Second + time.Duration(p.randomUnit()*float64(minDuration(30*time.Second, time.Duration(delaySeconds)*time.Second/10)))
		pluginsdk.LogWarn(fmt.Sprintf("蜂巢 PT 人生同步第 %d 次失败，将重试：%s", attempt+1, pyStr(err)))
		p.sleepCtx(ctx, delay)
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("蜂巢 PT 人生同步失败")
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func (p *Plugin) currentBatchIDValue() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.currentBatchID
}

// apiPushStats 对应上游 __api_push_stats：组装并上传幂等快照。
//
// 已知差异（#531 补齐后仍在）：上游 domain 取 indexer 的 url 字段，mpSiteId 取 indexer 的 id；
// Neo 的 SiteSummary 只有 Domain（域名键/主机名）与 ID，没有 url，因此这里只能用 Domain。
// 快照字段名与上游一致，但 domain 的值来源不同；不宣称“按上游字段/来源完整还原”。
func (p *Plugin) apiPushStats(ctx context.Context) (map[string]any, error) {
	raw, err := p.getSiteStatistics(ctx)
	if err != nil {
		return nil, err
	}
	managed := map[string]pluginsdk.SiteSummary{}
	if sites, listErr := p.listManagedSites(ctx); listErr == nil {
		for _, item := range sites {
			if !item.Enabled {
				continue
			}
			if name := strings.TrimSpace(item.Name); name != "" {
				managed[name] = item
			}
		}
	}
	normalized := make([]map[string]any, 0)
	for i, site := range asMapSlice(raw["sites"]) {
		if i >= 200 {
			break
		}
		name := pyStrOrEmpty(site["name"])
		if name == "" || pyTruthy(site["error"]) {
			continue
		}
		config, ok := managed[name]
		if !ok {
			config = pluginsdk.SiteSummary{}
		}
		mpSiteID := ""
		if config.ID > 0 {
			mpSiteID = strconv.FormatInt(config.ID, 10)
		}
		normalized = append(normalized, map[string]any{
			"name":        name,
			"domain":      strings.TrimSpace(config.Domain),
			"mpSiteId":    mpSiteID,
			"siteUserId":  pyStrOrEmpty(site["userid"]),
			"username":    pyStrOrEmpty(site["username"]),
			"userLevel":   pyStrOrEmpty(site["user_level"]),
			"upload":      safeNonnegativeInt(site["upload"]),
			"download":    safeNonnegativeInt(site["download"]),
			"bonus":       safeBonus(site["bonus"]),
			"seeding":     safeNonnegativeInt(site["seeding"]),
			"seedingSize": safeNonnegativeInt(site["seeding_size"]),
			"joinAt":      pyStrOrEmpty(site["join_at"]),
		})
	}
	if len(normalized) == 0 {
		return nil, &statsNotReadyError{message: "MoviePilot 站点统计尚未加载，请稍后重试"}
	}
	nowUTC := p.nowUTC()
	collectedAt := pythonISOFormat(nowUTC)
	clientBatchID := p.currentBatchIDValue()
	if clientBatchID == "" {
		clientBatchID = p.instanceID() + "-" + truncateRunes(collectedAt, 19)
	}
	payload := map[string]any{
		"schemaVersion":     2,
		"instanceId":        p.instanceID(),
		"pluginVersion":     pluginVersion,
		"moviePilotVersion": p.hostVersion,
		"clientBatchId":     clientBatchID,
		"collectedAt":       collectedAt,
		"sites":             normalized,
	}
	result, err := p.forumRequest(ctx, "PUT", pathSnapshot, payload)
	if err != nil {
		return nil, err
	}
	nowLocal := p.nowLocal().Format("2006-01-02 15:04:05")
	p.mu.Lock()
	p.lastPushTime = nowLocal
	p.lastPushResult = cloneJSONMap(result)
	p.mu.Unlock()
	p.saveKV(ctx, kvLastPushTime, nowLocal)
	p.saveKV(ctx, kvLastPushResult, result)
	return result, nil
}

// listManagedSites 读取宿主受管站点列表（对应上游 SitesHelper().get_indexers()），
// 并按 SiteSummary.Enabled 只保留启用站点（上游 get_indexers 返回启用站点索引）。
func (p *Plugin) listManagedSites(ctx context.Context) ([]pluginsdk.SiteSummary, error) {
	host := p.hostClient()
	if host == nil {
		return nil, fmt.Errorf("宿主能力桥未初始化")
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sites, err := host.ListSites(cctx)
	if err != nil {
		return nil, err
	}
	managed := make([]pluginsdk.SiteSummary, 0, len(sites))
	for _, item := range sites {
		if !item.Enabled {
			continue
		}
		managed = append(managed, item)
	}
	return managed, nil
}

// getSiteStatistics 对应上游 _get_site_statistics：读取宿主站点用户统计并投影为站点字典列表。
// Neo 宿主 main 尚未暴露站点用户统计（#531）：未实现 siteUserDataProvider 时返回清晰错误，
// 不伪造数据；代码路径保持完整，未来宿主补齐能力后可启用（按 Enabled 过滤；domain 来源差异见 README）。
func (p *Plugin) getSiteStatistics(ctx context.Context) (map[string]any, error) {
	host := p.hostClient()
	if host == nil {
		return nil, &statsUnavailableError{message: statsUnavailableMessage}
	}
	provider, ok := host.(siteUserDataProvider)
	if !ok {
		return nil, &statsUnavailableError{message: statsUnavailableMessage}
	}
	records, err := provider.ListSiteUserData(ctx)
	if err != nil {
		pluginsdk.LogError("获取 MoviePilot 本地站点统计数据出错: " + pyStr(err))
		return nil, &statsNotReadyError{message: "MoviePilot 站点统计尚未加载，请稍后重试"}
	}
	if len(records) == 0 {
		return nil, &statsNotReadyError{message: "MoviePilot 站点统计尚未加载，请稍后重试"}
	}
	managedList, err := p.listManagedSites(ctx)
	if err != nil {
		pluginsdk.LogError("获取 MoviePilot 受管站点列表出错: " + pyStr(err))
		return nil, &statsNotReadyError{message: "MoviePilot 站点统计尚未加载，请稍后重试"}
	}
	managedNames := make(map[string]bool)
	for _, item := range managedList {
		if !item.Enabled {
			continue
		}
		if name := strings.TrimSpace(item.Name); name != "" {
			managedNames[name] = true
		}
	}
	// 上游按 "{updated_day}_{name}" 去重（同日同名后者覆盖），再按 updated_day 倒序取每站点最新一条。
	order := make([]string, 0, len(records))
	byKey := make(map[string]map[string]any, len(records))
	dayByKey := make(map[string]string, len(records))
	for _, record := range records {
		if record == nil {
			continue
		}
		name := pyStrOrEmpty(record["name"])
		if name == "" {
			name = pyStrOrEmpty(record["site_name"])
		}
		if name == "" {
			continue
		}
		day := pyStrOrEmpty(record["updated_day"])
		if day == "" {
			day = truncateRunes(pyStrOrEmpty(record["updated_at"]), 10)
		}
		key := day + "_" + name
		if _, exists := byKey[key]; !exists {
			order = append(order, key)
		}
		byKey[key] = normalizeSiteUserRecord(record, name, day)
		dayByKey[key] = day
	}
	sort.SliceStable(order, func(i, j int) bool {
		return dayByKey[order[i]] > dayByKey[order[j]]
	})
	seen := make(map[string]bool)
	sites := make([]map[string]any, 0)
	for _, key := range order {
		item := byKey[key]
		name := pyStrOrEmpty(item["name"])
		if name == "" || seen[name] || !managedNames[name] {
			continue
		}
		seen[name] = true
		sites = append(sites, item)
	}
	if len(sites) == 0 {
		return nil, &statsNotReadyError{message: "MoviePilot 站点统计尚未加载，请稍后重试"}
	}
	return map[string]any{"sites": sites}, nil
}

// normalizeSiteUserRecord 将宿主脱敏站点用户记录投影为上游字段名，并兼容 Neo 的 err_msg/auth_failed。
// provider 契约：最好只返回每站点最新有效行；若返回错误行，这里会补 error/err_msg 并过滤，
// 因此可能比上游（只查 site.get("error")）少上传错误站点；此差异属于 Neo 站点模型兼容。
func normalizeSiteUserRecord(record map[string]any, name, day string) map[string]any {
	errText := pyStrOrEmpty(record["error"])
	if errText == "" {
		errText = pyStrOrEmpty(record["err_msg"])
	}
	if pyTruthy(record["auth_failed"]) && errText == "" {
		errText = "auth_failed"
	}
	return map[string]any{
		"name":         name,
		"domain":       pyStrOrEmpty(record["domain"]),
		"username":     pyStrOrEmpty(record["username"]),
		"userid":       record["userid"],
		"user_level":   pyStrOrEmpty(record["user_level"]),
		"join_at":      pyStrOrEmpty(record["join_at"]),
		"upload":       record["upload"],
		"download":     record["download"],
		"bonus":        record["bonus"],
		"seeding":      record["seeding"],
		"seeding_size": record["seeding_size"],
		"error":        errText,
		"err_msg":      errText,
		"updated_day":  day,
		"updated_at":   record["updated_at"],
	}
}

// syncIfRequested 对应上游 _sync_if_requested：论坛后台要求重新同步时主动上传一次快照。
// 上游把“上传快照、更新 last_sync_request、再次读取状态”整体包在 try 中：任何一步失败
// 都只告警并返回原状态，不向上抛出。因此这里不再区分严格/非严格版本。
func (p *Plugin) syncIfRequested(ctx context.Context, status map[string]any) map[string]any {
	if status == nil {
		return status
	}
	request, _ := status["syncRequest"].(map[string]any)
	if request == nil {
		return status
	}
	requestedAt := request["requestedAt"]
	requestedText := pyStrOrEmpty(requestedAt)
	if requestedText == "" {
		return status
	}
	p.mu.RLock()
	lastRequest := p.lastSyncRequest
	p.mu.RUnlock()
	if requestedText == lastRequest {
		return status
	}
	if _, err := p.pushStatsWithRetries(ctx, 0, ""); err != nil {
		pluginsdk.LogWarn("蜂巢后台要求同步，但快照上传失败: " + pyStr(err))
		return status
	}
	p.mu.Lock()
	p.lastSyncRequest = requestedText
	p.mu.Unlock()
	p.saveKV(ctx, kvLastSyncRequest, requestedText)
	newStatus, err := p.forumRequest(ctx, "GET", pathStatus, nil)
	if err != nil {
		pluginsdk.LogWarn("蜂巢后台要求同步后读取资格状态失败: " + pyStr(err))
		return status
	}
	return newStatus
}

// forceRefreshInfo 对应上游 _force_refresh_info：一次性重新拉取身份卡、签到摘要与圈子状态。
func (p *Plugin) forceRefreshInfo(ctx context.Context) {
	identity, err := p.forumRequest(ctx, "GET", pathMe, nil)
	if err != nil {
		pluginsdk.LogError("蜂巢强制刷新论坛信息失败: " + pyStr(err))
		p.sendNotification(ctx, "【⚠️ 蜂巢信息刷新失败】", pyStr(err))
		return
	}
	status := identity
	if statusMap, ok := identity["status"].(map[string]any); ok {
		status = statusMap
	}
	if _, ok := status["account"].(map[string]any); !ok {
		reason := "论坛未返回身份卡数据"
		pluginsdk.LogError("蜂巢强制刷新论坛信息失败: " + reason)
		p.sendNotification(ctx, "【⚠️ 蜂巢信息刷新失败】", reason)
		return
	}
	p.notifyStatusTransition(ctx, status)
	if latest, statusErr := p.forumRequest(ctx, "GET", pathStatus, nil); statusErr != nil {
		pluginsdk.LogWarn("蜂巢强制刷新成功，但读取圈子状态失败：" + pyStr(statusErr))
	} else {
		latest = p.syncIfRequested(ctx, latest)
		p.notifyStatusTransition(ctx, latest)
	}
	p.sendNotification(ctx, "【✅ 蜂巢信息已刷新】", "已强制重新拉取论坛身份卡、签到摘要与圈子状态。")
}

// notifyStatusTransition 对应上游 _notify_status_transition：发送圈子/认证状态变化通知并缓存压缩身份。
func (p *Plugin) notifyStatusTransition(ctx context.Context, status map[string]any) {
	if status == nil {
		return
	}
	previous := p.cachedStatus()
	previousCircle := pyTruthy(previous["ptCircle"])
	currentCircle := pyTruthy(status["ptCircle"])
	if currentCircle && !previousCircle {
		p.sendNotification(ctx, "【✅ 蜂巢 PT 圈子认证通过】", "你的 PT 人生已满足圈子认证规则，隐藏圈子权限已按后台规则开放。")
	} else if previousCircle && !currentCircle {
		p.sendNotification(ctx, "【⚠️ 蜂巢 PT 圈子资格暂停】", "当前同步结果不再满足圈子条件或已进入宽限期，请查看论坛 PT 人生认证中心。")
	}
	previousQualifications := map[string]any{}
	for _, item := range asMapSlice(previous["qualifications"]) {
		if ruleID := pyStrOrEmpty(item["ruleId"]); ruleID != "" {
			previousQualifications[ruleID] = item["state"]
		}
	}
	ruleNames := map[string]string{}
	for _, item := range asMapSlice(status["qualificationRules"]) {
		if ruleID := pyStrOrEmpty(item["ruleId"]); ruleID != "" {
			name := pyStrOrEmpty(item["name"])
			if name == "" {
				name = "圈子认证规则"
			}
			ruleNames[ruleID] = name
		}
	}
	for _, item := range asMapSlice(status["qualifications"]) {
		ruleID := pyStrOrEmpty(item["ruleId"])
		if ruleID == "" {
			continue
		}
		state := pyStrOrEmpty(item["state"])
		if state == "GRACE" || state == "SUSPENDED" {
			prevState := pyStrOrEmpty(previousQualifications[ruleID])
			if prevState != state && prevState != "GRACE" && prevState != "SUSPENDED" {
				stateText := "资格已暂停"
				if state == "GRACE" {
					stateText = "进入宽限期"
				}
				name := ruleNames[ruleID]
				if name == "" {
					name = "圈子认证"
				}
				p.sendNotification(ctx, "【⚠️ 蜂巢 PT 认证状态变化】",
					fmt.Sprintf("%s：%s。请在论坛认证中心查看原因和恢复条件。", name, stateText))
			}
		}
	}
	qualifications := asMapSlice(status["qualifications"])
	compactQualifications := make([]any, 0, 30)
	for _, item := range qualifications {
		if len(compactQualifications) >= 30 {
			break
		}
		compactQualifications = append(compactQualifications, cloneJSONMap(item))
	}
	accountFresh := false
	account, _ := status["account"].(map[string]any)
	if account != nil {
		accountFresh = true
	} else if prevAccount, ok := previous["account"].(map[string]any); ok {
		account = prevAccount
	}
	var compactAccount any
	if account != nil {
		compactAccount = buildCompactAccount(account)
	}
	nowISO := pythonISOFormat(p.nowUTC())
	var checkIn any
	if v, ok := status["checkIn"].(map[string]any); ok {
		checkIn = cloneJSONMap(v)
	} else if v, ok := previous["checkIn"].(map[string]any); ok {
		checkIn = cloneJSONMap(v)
	}
	identityRefreshedAt := any(nil)
	if accountFresh {
		identityRefreshedAt = nowISO
	} else if v, ok := previous["identityRefreshedAt"]; ok {
		identityRefreshedAt = v
	}
	state := status["state"]
	newStatus := map[string]any{
		"ptCircle":            currentCircle,
		"qualifications":      compactQualifications,
		"checkIn":             checkIn,
		"account":             compactAccount,
		"connected":           pyTruthy(status["connected"]),
		"active":              pyTruthy(status["active"]),
		"state":               state,
		"lastSeenAt":          status["lastSeenAt"],
		"lastSnapshotAt":      status["lastSnapshotAt"],
		"cachedAt":            nowISO,
		"identityRefreshedAt": identityRefreshedAt,
	}
	p.mu.Lock()
	p.lastStatus = newStatus
	snapshot := cloneJSONMap(newStatus)
	p.mu.Unlock()
	p.saveKV(ctx, kvLastStatus, snapshot)
}

// buildCompactAccount 对应上游 _notify_status_transition 中的 owner-only 账号压缩缓存。
func buildCompactAccount(account map[string]any) map[string]any {
	username := pyStrOrEmpty(account["username"])
	displayName := pyStrOrEmpty(account["displayName"])
	if displayName == "" {
		displayName = username
	}
	avatarPath := any(nil)
	if v, ok := account["avatarPath"].(string); ok {
		avatarPath = v
	}
	joinedAt := any(nil)
	if v, ok := account["joinedAt"].(string); ok {
		joinedAt = v
	}
	lastLoginAt := any(nil)
	if v, ok := account["lastLoginAt"].(string); ok {
		lastLoginAt = v
	}
	levelIcon := pyStrOrEmpty(account["levelIcon"])
	if levelIcon == "" {
		levelIcon = "🌱"
	}
	levelColor := pyStrOrEmpty(account["levelColor"])
	if levelColor == "" {
		levelColor = "#64748b"
	}
	radar := make([]any, 0, 6)
	for _, item := range asMapSlice(account["radar"]) {
		if len(radar) >= 6 {
			break
		}
		score := item["score"]
		displayScore := score
		if v, ok := item["displayScore"]; ok {
			displayScore = v
		}
		radar = append(radar, map[string]any{
			"key":          pyStrOrEmpty(item["key"]),
			"label":        pyStrOrEmpty(item["label"]),
			"score":        safeNonnegativeInt(score),
			"displayScore": safeNonnegativeInt(displayScore),
			"detail":       pyStrOrEmpty(item["detail"]),
		})
	}
	badges := make([]any, 0, 60)
	for _, item := range asMapSlice(account["badges"]) {
		if len(badges) >= 60 {
			break
		}
		name := pyStrOrEmpty(item["name"])
		if name == "" {
			name = "勋章"
		}
		color := pyStrOrEmpty(item["color"])
		if color == "" {
			color = "primary"
		}
		category := pyStrOrEmpty(item["category"])
		if category == "" {
			category = "社区成就"
		}
		var iconText, iconPath, imageURL, systemState any
		if v, ok := item["iconText"].(string); ok {
			iconText = v
		}
		if v, ok := item["iconPath"].(string); ok {
			iconPath = v
		}
		if v, ok := item["imageUrl"].(string); ok {
			imageURL = v
		}
		if v, ok := item["systemState"].(string); ok {
			systemState = v
		}
		isDisplayed := true
		if v, ok := item["isDisplayed"]; ok {
			isDisplayed = pyTruthy(v)
		}
		badges = append(badges, map[string]any{
			"id":          pyStrOrEmpty(item["id"]),
			"code":        pyStrOrEmpty(item["code"]),
			"name":        name,
			"description": pyStrOrEmpty(item["description"]),
			"iconText":    iconText,
			"iconPath":    iconPath,
			"imageUrl":    imageURL,
			"color":       color,
			"category":    category,
			"hidden":      pyTruthy(item["hidden"]),
			"isDisplayed": isDisplayed,
			"source":      pyStrOrEmpty(item["source"]),
			"systemState": systemState,
		})
	}
	recentCheckIns := make([]any, 0, 31)
	for i, item := range asMapSlice(account["recentCheckIns"]) {
		if i >= 31 {
			break
		}
		date := pyStrOrEmpty(item["date"])
		if date == "" {
			continue
		}
		recentCheckIns = append(recentCheckIns, map[string]any{
			"date":     date,
			"reward":   safeNonnegativeInt(item["reward"]),
			"isMakeUp": pyTruthy(item["isMakeUp"]),
		})
	}
	return map[string]any{
		"uid":                 safeNonnegativeInt(account["uid"]),
		"username":            username,
		"displayName":         displayName,
		"avatarPath":          avatarPath,
		"vipLevel":            safeNonnegativeInt(account["vipLevel"]),
		"level":               safeNonnegativeInt(account["level"]),
		"levelName":           pyStrOrEmpty(account["levelName"]),
		"levelIcon":           levelIcon,
		"levelColor":          levelColor,
		"points":              safeNonnegativeInt(account["points"]),
		"postCount":           safeNonnegativeInt(account["postCount"]),
		"commentCount":        safeNonnegativeInt(account["commentCount"]),
		"likeReceivedCount":   safeNonnegativeInt(account["likeReceivedCount"]),
		"favoriteCount":       safeNonnegativeInt(account["favoriteCount"]),
		"followerCount":       safeNonnegativeInt(account["followerCount"]),
		"boardCount":          safeNonnegativeInt(account["boardCount"]),
		"receivedTipCount":    safeNonnegativeInt(account["receivedTipCount"]),
		"acceptedAnswerCount": safeNonnegativeInt(account["acceptedAnswerCount"]),
		"joinedAt":            joinedAt,
		"lastLoginAt":         lastLoginAt,
		"radar":               radar,
		"badges":              badges,
		"recentCheckIns":      recentCheckIns,
	}
}
