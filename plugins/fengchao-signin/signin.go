package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// runManualTasks 串行执行同一次保存触发的即时任务（先 PT 人生，后签到），对应上游 __run_manual_tasks。
func (p *Plugin) runManualTasks(ctx context.Context, runPTLife, runSigninNow bool) {
	if runPTLife {
		p.syncPTLife(ctx, syncPTOptions{})
	}
	if runSigninNow {
		p.runSignin(ctx, "立即执行", false)
	}
}

// runSignin 对应上游 __signin：非重试触发会重置失败重试计数。
func (p *Plugin) runSignin(ctx context.Context, trigger string, isRetry bool) bool {
	ok, _ := p.runSigninOutcome(ctx, trigger, isRetry)
	return ok
}

// runSigninOutcome 在拿到签到互斥锁后才重置重试计数并执行签到；
// skipped=true 表示已有签到任务在跑而本次被跳过（未写历史、未发通知、未改重试计数）。
func (p *Plugin) runSigninOutcome(ctx context.Context, trigger string, isRetry bool) (ok bool, skipped bool) {
	if !p.signinMu.TryLock() {
		pluginsdk.LogInfo("已有签到任务在执行，跳过当前任务", nil)
		return false, true
	}
	defer p.signinMu.Unlock()

	if !isRetry {
		p.mu.Lock()
		p.currentRetry = 0
		p.mu.Unlock()
	} else {
		trigger = "延迟重试"
	}
	return p.apiSigninLocked(ctx, trigger), false
}

// apiSigninLocked 对应上游 __api_signin：身份/签到/按需快照/资格刷新、结果通知、历史与失败重试。
// 调用方必须已持有 signinMu。
func (p *Plugin) apiSigninLocked(ctx context.Context, trigger string) bool {
	started := p.nowLocal()
	startedMono := time.Now()
	instance := p.instanceID()
	batchID := fmt.Sprintf("%s-%s-%s", instance, started.Format("20060102150405"), randomHex(12))
	p.mu.Lock()
	p.currentBatchID = batchID
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.currentBatchID = ""
		p.mu.Unlock()
	}()

	pluginsdk.LogInfo("蜂巢签到 开始", map[string]any{"trigger": trigger, "time": started.Format("2006-01-02 15:04:05")})

	var (
		checkInResult  map[string]any
		snapshot       map[string]any
		snapshotError  error
		pushedSnapshot bool
		runErr         error
	)
	cfg := p.currentConfig()

	// 上游 max_attempts=1：一次调用只发出一次签到写入，网络失败交给调度器延迟重试。
	maxAttempts := 1
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if p.identityRefreshDue() {
			identity, err := p.forumRequest(ctx, "GET", pathMe, nil)
			if err != nil {
				runErr = err
				break
			}
			identityStatus := identity
			if statusMap, ok := identity["status"].(map[string]any); ok {
				identityStatus = statusMap
			}
			p.notifyStatusTransition(ctx, identityStatus)
		}
		result, err := p.forumRequest(ctx, "POST", pathCheckIn, map[string]any{})
		if err != nil {
			runErr = err
			break
		}
		checkInResult = result
		p.cacheCheckinResult(ctx, result)

		snapshot = p.lastPushResultSnapshot()
		if cfg.MPPushEnabled && (!cfg.TimedUpdateEnabled || p.snapshotRefreshDue()) {
			pushed, pushErr := p.pushStatsWithRetries(ctx, 0, "")
			if pushErr != nil {
				// 快照失败不得重试已成功的签到；独立同步任务有自己的重试策略。
				snapshotError = pushErr
				snapshot = p.lastPushResultSnapshot()
				pluginsdk.LogWarn("签到成功，但 PT 人生快照同步失败："+pyStr(pushErr), nil)
			} else {
				pushedSnapshot = true
				snapshot = pushed
			}
		}
		if pushedSnapshot || p.statusRefreshDue() {
			status, statusErr := p.forumRequest(ctx, "GET", pathStatus, nil)
			if statusErr != nil {
				// 签到已成功，不因可选的资格状态读取失败而重试。
				pluginsdk.LogWarn("蜂巢签到成功，但读取资格状态失败："+pyStr(statusErr), nil)
			} else {
				status = p.syncIfRequested(ctx, status)
				p.notifyStatusTransition(ctx, status)
			}
		}
		break
	}

	if runErr == nil {
		already := pyTruthy(checkInResult["alreadyCheckedIn"])
		statusText := "签到成功"
		if already {
			statusText = "已签到"
		}
		checkInSummary, _ := checkInResult["checkIn"].(map[string]any)
		reward := any(0)
		if checkInSummary != nil {
			if v, ok := checkInSummary["todayReward"]; ok {
				reward = v
			} else if v, ok := checkInResult["reward"]; ok {
				reward = v
			}
		} else if v, ok := checkInResult["reward"]; ok {
			reward = v
		}
		streak := any(0)
		if v, ok := checkInResult["currentStreak"]; ok {
			streak = v
		}
		siteCount := snapshotSiteCount(snapshot)
		syncLine := fmt.Sprintf("📊 PT 站点：%d 个", siteCount)
		if snapshotError != nil {
			syncLine = "📊 PT 同步：本次失败，将由独立同步任务重试"
		}
		text := fmt.Sprintf("📢 执行结果\n━━━━━━━━━━\n🕐 时间：%s\n✨ 状态：%s\n🎁 奖励：%s\n📆 连续签到：%s\n%s\n━━━━━━━━━━",
			started.Format("2006-01-02 15:04:05"), statusText, pyStr(reward), pyStr(streak), syncLine)
		notificationStatus := p.sendNotification(ctx, "【✅ 蜂巢"+statusText+"】", text)
		syncStatus := fmt.Sprintf("成功（%d 个站点）", siteCount)
		if snapshotError != nil {
			syncStatus = "失败（" + pyStr(snapshotError) + "）"
		}
		pluginsdk.LogInfo(fmt.Sprintf("[蜂巢签到] 成功 | 状态=%s | 奖励=%s | 连续=%s 天 | PT 人生=%s | 耗时=%s 秒 | 通知=%s",
			statusText, pyStr(reward), pyStr(streak), syncStatus, formatFloatSeconds(time.Since(startedMono).Seconds()), notificationStatus))
		p.saveHistory(ctx, map[string]any{
			"date":          started.Format("2006-01-02 15:04:05"),
			"status":        statusText,
			"reward":        reward,
			"currentStreak": streak,
			"siteCount":     siteCount,
			"failure_count": 0,
		})
		p.mu.Lock()
		p.currentRetry = 0
		p.mu.Unlock()
		p.cancelTask(jobSigninRetry)
		return true
	}

	// 失败：记录历史、按配置安排延迟重试并通知。
	reason := pyStr(runErr)
	var nextRetryTime time.Time
	p.mu.Lock()
	currentRetry := p.currentRetry
	p.mu.Unlock()
	if currentRetry < cfg.RetryCount {
		p.mu.Lock()
		p.currentRetry++
		currentRetry = p.currentRetry
		p.mu.Unlock()
		due, schedErr := p.scheduleSigninRetry(currentRetry, cfg.RetryCount, cfg.RetryInterval)
		if schedErr != nil {
			p.mu.Lock()
			p.currentRetry--
			currentRetry = p.currentRetry
			p.mu.Unlock()
			pluginsdk.LogError("蜂巢签到 安排延迟重试失败", map[string]any{"error": schedErr.Error()})
		} else {
			nextRetryTime = due
		}
	}
	failureCount := currentRetry
	if failureCount <= 0 {
		failureCount = 1
	}
	p.saveHistory(ctx, map[string]any{
		"date":          started.Format("2006-01-02 15:04:05"),
		"status":        "签到失败",
		"reason":        reason,
		"failure_count": failureCount,
	})
	notificationStatus := p.sendSigninFailureNotification(ctx, reason, currentRetry)
	pluginsdk.LogError(fmt.Sprintf("[蜂巢签到] 失败 | 触发=%s | 耗时=%s 秒 | 下次重试=%s | 通知=%s | 原因=%s",
		trigger, formatFloatSeconds(time.Since(startedMono).Seconds()), formatLocalTime(nextRetryTime, p.loc), notificationStatus, reason), nil)
	return false
}

// scheduleSigninRetry 对应上游 _schedule_retry：按配置间隔（小时）安排一次签到重试。
func (p *Plugin) scheduleSigninRetry(currentRetry, retryCount, intervalHours int) (time.Time, error) {
	scheduler := p.ensureScheduler()
	if scheduler == nil {
		return time.Time{}, fmt.Errorf("调度器不可用")
	}
	if intervalHours < 1 {
		intervalHours = 1
	}
	delay := time.Duration(intervalHours) * time.Hour
	name := fmt.Sprintf("蜂巢签到重试 (%d/%d)", currentRetry, retryCount)
	scheduler.scheduleIn(jobSigninRetry, name, delay, func(runCtx context.Context) {
		p.runBackground(runCtx, 10*time.Minute, func(workCtx context.Context) {
			p.runSignin(workCtx, "延迟重试", true)
		})
	})
	due := p.timeNow().Add(delay)
	pluginsdk.LogInfo(fmt.Sprintf("[蜂巢签到] 已安排重试 | 时间=%s | 进度=%d/%d", formatLocalTime(due, p.loc), currentRetry, retryCount))
	return due, nil
}

// sendSigninFailureNotification 对应上游 _send_signin_failure_notification。
func (p *Plugin) sendSigninFailureNotification(ctx context.Context, reason string, attempt int) string {
	cfg := p.currentConfig()
	retryInfo := ""
	if due, ok := p.nextRun(jobSigninRetry); ok {
		retryInfo = fmt.Sprintf("🔄 重试信息\n• 下次重试：%s\n• 重试进度：%d/%d\n━━━━━━━━━━\n",
			formatLocalTime(due, p.loc), attempt, cfg.RetryCount)
	}
	text := fmt.Sprintf("📢 执行结果\n━━━━━━━━━━\n🕐 时间：%s\n❌ 状态：签到请求失败\n💬 原因：%s\n━━━━━━━━━━\n%s",
		p.nowLocal().Format("2006-01-02 15:04:05"), reason, retryInfo)
	return p.sendNotification(ctx, "【❌ 蜂巢签到失败】", text)
}

// sendNotification 对应上游 _send_notification：按结果通知开关提交站点消息。
func (p *Plugin) sendNotification(ctx context.Context, title, text string) string {
	if !p.currentConfig().Notify {
		return "未发送（结果通知已关闭）"
	}
	if err := p.postMessage(ctx, title, text, "", "", false); err != nil {
		pluginsdk.LogError("蜂巢通知 提交失败", map[string]any{"title": title, "error": err.Error()})
		return "提交失败（详见错误日志）"
	}
	return "已提交 MoviePilot 通知链"
}

// postMessage 调用宿主通知链发送站点消息；forcePlain 对应上游 parse_mode="plain"。
func (p *Plugin) postMessage(ctx context.Context, title, text, image, link string, forcePlain bool) error {
	host := p.hostClient()
	if host == nil {
		return fmt.Errorf("宿主能力桥未初始化")
	}
	nctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req := pluginsdk.NotifyMessageRequest{
		MType:      "站点",
		Title:      title,
		Text:       text,
		Image:      image,
		Link:       link,
		ForcePlain: forcePlain,
	}
	res, err := host.SendMessage(nctx, req)
	if err != nil {
		return err
	}
	if res == nil {
		return fmt.Errorf("宿主通知桥返回空响应")
	}
	if !res.Success {
		// 宿主 /host/v1/notify/send 在 SendMessage 返回 error 时仍回外层 HTTP 200 + Success:false，
		// 必须在此转为 error：否则签到/快照日志误报已投递，论坛 webhook 也会错误记账并返回 200 阻止论坛重试。
		pluginsdk.LogWarn("蜂巢通知渠道未匹配或未启用", map[string]any{"title": title, "message": res.Message})
		msg := strings.TrimSpace(res.Message)
		if msg == "" {
			msg = "通知渠道未匹配或未启用"
		}
		return fmt.Errorf("宿主通知链投递失败：%s", msg)
	}
	return nil
}

func snapshotSiteCount(snapshot map[string]any) int {
	if snapshot == nil {
		return 0
	}
	if v, ok := snapshot["siteCount"]; ok {
		return safeNonnegativeInt(v)
	}
	return 0
}

// identityRefreshDue 对应上游 _identity_refresh_due（默认 24 小时）。
func (p *Plugin) identityRefreshDue(maxAgeHours ...int) bool {
	maxAge := 24
	if len(maxAgeHours) > 0 {
		maxAge = maxAgeHours[0]
	}
	status := p.cachedStatus()
	account, ok := status["account"].(map[string]any)
	if !ok || len(account) == 0 {
		return true
	}
	refreshedAt, ok := status["identityRefreshedAt"].(string)
	if !ok || strings.TrimSpace(refreshedAt) == "" {
		return true
	}
	parsed, ok := parseCachedTime(refreshedAt)
	if !ok {
		return true
	}
	return p.nowUTC().Sub(parsed) >= time.Duration(maxAge)*time.Hour
}

// statusRefreshDue 对应上游 _status_refresh_due（默认 12 小时）。
func (p *Plugin) statusRefreshDue(maxAgeHours ...int) bool {
	maxAge := 12
	if len(maxAgeHours) > 0 {
		maxAge = maxAgeHours[0]
	}
	cachedAt, ok := p.cachedStatus()["cachedAt"].(string)
	if !ok || strings.TrimSpace(cachedAt) == "" {
		return true
	}
	parsed, ok := parseCachedTime(cachedAt)
	if !ok {
		return true
	}
	return p.nowUTC().Sub(parsed) >= time.Duration(maxAge)*time.Hour
}

// snapshotRefreshDue 对应上游 _snapshot_refresh_due（默认 18 小时）。
// 注意上游把本地保存的 last_push_time 按 UTC 解析，这里保持一致以不改语义。
func (p *Plugin) snapshotRefreshDue(maxAgeHours ...int) bool {
	maxAge := 18
	if len(maxAgeHours) > 0 {
		maxAge = maxAgeHours[0]
	}
	p.mu.RLock()
	lastPush := p.lastPushTime
	p.mu.RUnlock()
	if strings.TrimSpace(lastPush) == "" {
		return true
	}
	pushedAt, err := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(lastPush), time.UTC)
	if err != nil {
		return true
	}
	return p.nowUTC().Sub(pushedAt) >= time.Duration(maxAge)*time.Hour
}

// cacheCheckinResult 对应上游 _cache_checkin_result：把签到写入结果合并进本地身份缓存。
func (p *Plugin) cacheCheckinResult(ctx context.Context, result map[string]any) {
	if result == nil {
		return
	}
	p.mu.Lock()
	previous := p.lastStatus
	if previous == nil {
		previous = map[string]any{}
		p.lastStatus = previous
	}
	summary, _ := result["checkIn"].(map[string]any)
	// 上游 `if not summary:`：nil 与空 dict {} 都触发本地合成签到摘要。
	if len(summary) == 0 {
		lastCheckInDate := result["date"]
		summary = map[string]any{
			"checkedInToday":  true,
			"todayReward":     safeNonnegativeInt(result["reward"]),
			"todayIsMakeUp":   false,
			"currentStreak":   safeNonnegativeInt(result["currentStreak"]),
			"maxStreak":       safeNonnegativeInt(result["maxStreak"]),
			"lastCheckInDate": lastCheckInDate,
		}
	}
	previous["checkIn"] = summary
	account, _ := previous["account"].(map[string]any)
	dateKey := truncateRunes(pyStrOrEmpty(result["date"]), 10)
	if dateKey == "" {
		dateKey = p.nowLocal().Format("2006-01-02")
	}
	if len(account) > 0 && dateKey != "" {
		rows := make([]map[string]any, 0)
		for _, item := range asMapSlice(account["recentCheckIns"]) {
			if pyStrOrEmpty(item["date"]) != dateKey {
				rows = append(rows, item)
			}
		}
		newRows := make([]any, 0, len(rows)+1)
		newRows = append(newRows, map[string]any{
			"date":     dateKey,
			"reward":   safeNonnegativeInt(result["reward"]),
			"isMakeUp": false,
		})
		for _, row := range rows {
			newRows = append(newRows, row)
		}
		if len(newRows) > 31 {
			newRows = newRows[:31]
		}
		account["recentCheckIns"] = newRows
		previous["account"] = account
	}
	snapshot := cloneJSONMap(previous)
	p.mu.Unlock()
	p.saveKV(ctx, kvLastStatus, snapshot)
}

// saveHistory 对应上游 _save_history：同一天只保留一条（成功覆盖、失败累计/被成功忽略）。
func (p *Plugin) saveHistory(ctx context.Context, record map[string]any) {
	cfg := p.currentConfig()
	dateText := p.nowLocal().Format("2006-01-02")
	recordDate := dateText
	if v, ok := record["date"].(string); ok {
		parts := strings.SplitN(v, " ", 2)
		recordDate = parts[0]
	}
	newStatus := pyStrOrEmpty(record["status"])
	isNewSuccess := strings.Contains(newStatus, "成功") || strings.Contains(newStatus, "已签到")

	p.mu.Lock()
	history := p.history
	if history == nil {
		history = []map[string]any{}
	}
	existingIndex := -1
	for i, item := range history {
		if item == nil {
			continue
		}
		if strings.HasPrefix(pyStrOrEmpty(item["date"]), recordDate) {
			existingIndex = i
			break
		}
	}
	if existingIndex != -1 {
		lastRecord := history[existingIndex]
		lastStatus := pyStrOrEmpty(lastRecord["status"])
		isLastSuccess := strings.Contains(lastStatus, "成功") || strings.Contains(lastStatus, "已签到")
		if isNewSuccess {
			if !isLastSuccess {
				record["failure_count"] = lastRecord["failure_count"]
				if _, ok := lastRecord["failure_count"]; !ok {
					record["failure_count"] = 0
				}
			}
			history[existingIndex] = record
			pluginsdk.LogInfo(fmt.Sprintf("更新日期 %s 的签到记录 (状态: %s)", recordDate, pyStrOrEmpty(record["status"])))
		} else if !isLastSuccess {
			count := safeNonnegativeInt(lastRecord["failure_count"]) + 1
			lastRecord["failure_count"] = count
			if v, ok := record["date"]; ok {
				lastRecord["date"] = v
			}
			lastRecord["reason"] = pyStrOrEmpty(record["reason"])
			pluginsdk.LogInfo(fmt.Sprintf("更新日期 %s 的失败记录，累计次数: %d", recordDate, count))
		} else {
			pluginsdk.LogInfo(fmt.Sprintf("日期 %s 已有成功记录，忽略新的失败记录", recordDate))
		}
	} else {
		history = append(history, record)
	}
	// 上游在合并之后才给传入的 record 添加 retry 信息；只有被追加进历史的记录才会展示它。
	if strings.Contains(newStatus, "失败") {
		currentRetry := p.currentRetry
		record["retry"] = map[string]any{
			"enabled":  cfg.RetryCount > 0,
			"current":  currentRetry,
			"max":      cfg.RetryCount,
			"interval": cfg.RetryInterval,
		}
	}
	if cfg.HistoryDays > 0 {
		cutoff := p.timeNow().Unix() - int64(cfg.HistoryDays)*24*60*60
		filtered := make([]map[string]any, 0, len(history))
		pruneFailed := false
		for _, r := range history {
			if r == nil {
				pruneFailed = true
				break
			}
			dateValue, ok := r["date"].(string)
			if !ok {
				pruneFailed = true
				break
			}
			parsed, err := time.ParseInLocation("2006-01-02 15:04:05", dateValue, p.loc)
			if err != nil {
				pruneFailed = true
				break
			}
			if parsed.Unix() >= cutoff {
				filtered = append(filtered, r)
			}
		}
		if pruneFailed {
			pluginsdk.LogError("清理历史记录异常", nil)
		} else {
			history = filtered
		}
	}
	p.history = history
	snapshot := make([]any, 0, len(history))
	for _, item := range history {
		snapshot = append(snapshot, cloneJSONMap(item))
	}
	p.mu.Unlock()
	p.saveKV(ctx, kvHistory, snapshot)
}

// cachedStatus 返回 last_status 的深拷贝副本；调用方可自由读写，不会与 cacheCheckinResult
// 的原地更新并发访问同一 map（避免 Go 运行时 concurrent map read/write fatal）。
func (p *Plugin) cachedStatus() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.lastStatus == nil {
		return map[string]any{}
	}
	if cloned := cloneJSONMap(p.lastStatus); cloned != nil {
		return cloned
	}
	// JSON 往返失败时退化为浅拷贝，仍保证不把内部 map 引用交给调用方。
	out := make(map[string]any, len(p.lastStatus))
	for k, v := range p.lastStatus {
		out[k] = v
	}
	return out
}

// lastPushResultSnapshot 返回最近一次快照结果的深拷贝。
func (p *Plugin) lastPushResultSnapshot() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.lastPushResult == nil {
		return nil
	}
	return cloneJSONMap(p.lastPushResult)
}

func (p *Plugin) ensureScheduler() *taskScheduler {
	p.mu.RLock()
	scheduler := p.scheduler
	p.mu.RUnlock()
	if scheduler != nil {
		return scheduler
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.scheduler == nil {
		p.scheduler = newTaskScheduler(func() time.Time { return p.timeNow() })
	}
	return p.scheduler
}

func (p *Plugin) nextRun(id string) (time.Time, bool) {
	scheduler := p.currentScheduler()
	if scheduler == nil {
		return time.Time{}, false
	}
	return scheduler.nextRun(id)
}

func (p *Plugin) cancelTask(id string) {
	if scheduler := p.currentScheduler(); scheduler != nil {
		scheduler.cancel(id)
	}
}
