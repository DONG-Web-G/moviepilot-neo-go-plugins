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

const (
	// statsNotReadyMessage 对应上游 _MoviePilotStatsNotReady 的提示：宿主统计尚未加载，可短暂本地重试。
	statsNotReadyMessage = "MoviePilot 站点统计尚未加载，请稍后重试"
	// siteUserDataForbiddenMessage 表示缺少独立只读权限 site:userdata:read，本地重试不会恢复。
	siteUserDataForbiddenMessage = "未获得 site:userdata:read 权限授权，无法读取 MoviePilot 站点用户统计；请在插件权限设置中授予后重试"
	// siteUserDataUnsupportedMessage 表示宿主未实现站点用户统计桥（无 site.userdata.v1 能力位），本地重试不会恢复。
	siteUserDataUnsupportedMessage = "当前宿主版本不支持站点用户统计桥（site.userdata.v1），无法同步 PT 人生快照；请升级宿主版本后重试"
)

// siteUserDataForbiddenError 表示宿主以 ErrForbidden 拒绝 ListSiteUserData：
// 与“统计尚未加载”不同，不能当作本地未就绪重试，必须明确失败并提示管理员授权。
type siteUserDataForbiddenError struct{ message string }

func (e *siteUserDataForbiddenError) Error() string { return e.message }

// siteUserDataUnsupportedError 表示宿主未提供站点用户统计桥能力，同样不进入本地未就绪重试。
type siteUserDataUnsupportedError struct{ message string }

func (e *siteUserDataUnsupportedError) Error() string { return e.message }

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
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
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

// apiPushStats 对应上游 __api_push_stats：把宿主强类型站点用户统计组装为上游快照字段并上传幂等快照。
//
// 已知差异：上游 domain 取 indexer 的 url 字段，mpSiteId 取 indexer 的 id；宿主 #531 只提供
// 规范化 Domain 与 SiteID（不含 indexer url），因此快照 domain 使用宿主 Domain，值语义与上游不同。
func (p *Plugin) apiPushStats(ctx context.Context) (map[string]any, error) {
	items, err := p.getSiteStatistics(ctx)
	if err != nil {
		return nil, err
	}
	// 上游对 raw["sites"] 先截取前 200 条再跳过无名/错误行；宿主 provider 已过滤无名/错误行，
	// 这里保持相同上限与顺序（先按 updated_day 倒序、SiteID 升序排序，再取前 200）。
	normalized := make([]map[string]any, 0, min(len(items), 200))
	for i, item := range items {
		if i >= 200 {
			break
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		normalized = append(normalized, map[string]any{
			"name":        name,
			"domain":      strings.TrimSpace(item.Domain),
			"mpSiteId":    siteIDText(item.SiteID),
			"siteUserId":  item.SiteUserID,
			"username":    item.Username,
			"userLevel":   item.UserLevel,
			"upload":      safeNonnegativeInt64(item.Upload),
			"download":    safeNonnegativeInt64(item.Download),
			"bonus":       safeBonus(item.Bonus),
			"seeding":     safeNonnegativeIntValue(item.Seeding),
			"seedingSize": safeNonnegativeInt64(item.SeedingSize),
			"joinAt":      item.JoinAt,
		})
	}
	if len(normalized) == 0 {
		return nil, &statsNotReadyError{message: statsNotReadyMessage}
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

// siteIDText 对应上游 str(config.get("id") or "")：仅正数 SiteID 输出十进制字符串。
func siteIDText(siteID int64) string {
	if siteID > 0 {
		return strconv.FormatInt(siteID, 10)
	}
	return ""
}

// getSiteStatistics 对应上游 _get_site_statistics：读取宿主站点用户统计（site.userdata.v1）。
//
// 宿主 #531 provider 已按“当前受管站点 + 每站点最新有效快照”去重并过滤失败行/未受管站点，
// 因此这里不再调用 ListSites、不按 SiteSummary.Enabled 过滤、也不自行按 err_msg/updated_day 去重
// （上游 get_indexers() 也不按 is_active 过滤，受管范围以宿主 provider 为准）。
func (p *Plugin) getSiteStatistics(ctx context.Context) ([]pluginsdk.SiteUserDataItem, error) {
	host := p.hostClient()
	if host == nil {
		return nil, &statsNotReadyError{message: "宿主能力桥未初始化，无法读取 MoviePilot 站点统计"}
	}
	// 宿主仅在 Sites 实现 SiteUserDataProvider 时宣告 site.userdata.v1；缺失时
	// /host/v1/sites/user-data 固定返回 HTTP 503「站点用户统计网关未配置」而非 ErrUnsupportedCapability。
	// 此类宿主能力缺失不会通过 30s/90s/180s 本地重试恢复，提前返回明确能力错误。
	if !p.hasFeature(pluginsdk.HostFeatureSiteUserData) {
		return nil, &siteUserDataUnsupportedError{message: siteUserDataUnsupportedMessage}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := host.ListSiteUserData(cctx)
	if err != nil {
		if errors.Is(err, pluginsdk.ErrForbidden) {
			pluginsdk.LogWarn("读取 MoviePilot 站点用户统计被宿主拒绝：" + pyStr(err))
			return nil, &siteUserDataForbiddenError{message: siteUserDataForbiddenMessage}
		}
		if errors.Is(err, pluginsdk.ErrUnsupportedCapability) || strings.Contains(err.Error(), "站点用户统计网关未配置") || pluginsdk.IsHostStatus(err, 503) {
			pluginsdk.LogWarn("宿主站点用户统计桥不可用：" + pyStr(err))
			return nil, &siteUserDataUnsupportedError{message: siteUserDataUnsupportedMessage}
		}
		pluginsdk.LogError("获取 MoviePilot 本地站点统计数据出错: " + pyStr(err))
		return nil, &statsNotReadyError{message: statsNotReadyMessage}
	}
	if resp == nil || !resp.Ready || len(resp.Items) == 0 {
		return nil, &statsNotReadyError{message: statsNotReadyMessage}
	}
	// 上游按 updated_day 倒序取各站点最新；宿主已按 SiteID 去重，这里再按
	// “updated_day 倒序、SiteID 升序”稳定排序，使快照顺序与上游尽量一致且可复现。
	items := append([]pluginsdk.SiteUserDataItem(nil), resp.Items...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].UpdatedDay != items[j].UpdatedDay {
			return items[i].UpdatedDay > items[j].UpdatedDay
		}
		return items[i].SiteID < items[j].SiteID
	})
	return items, nil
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
	compactQualifications := make([]any, 0, 30)
	for _, item := range asMapSliceLimit(status["qualifications"], 30) {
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
	// 与上游一致：account 必须是“非空 dict”才视为有效账号。空对象 {} 可以让
	// accountFresh 为真（上游 isinstance(..., dict) 语义，会刷新 identityRefreshedAt），
	// 但不能写入一个全零的有效缓存（上游 compact_account 保持 None）。
	if len(account) > 0 {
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
	for _, item := range asMapSliceLimit(account["radar"], 6) {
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
	for _, item := range asMapSliceLimit(account["badges"], 60) {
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
	for _, item := range asMapSliceLimit(account["recentCheckIns"], 31) {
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
