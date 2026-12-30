package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// loadKVState 从宿主 KV 恢复上游 save_data 状态；单键读取失败只告警，不覆盖已有内存状态。
func (p *Plugin) loadKVState(ctx context.Context) {
	host := p.hostClient()
	if host == nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	loadRaw := func(key string) ([]byte, bool) {
		var raw json.RawMessage
		found, err := host.KVGet(lctx, key, &raw)
		if err != nil {
			pluginsdk.LogWarn("FengchaoSignin 读取插件数据失败", map[string]any{"key": key, "error": err.Error()})
			return nil, false
		}
		if !found || len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
			return nil, false
		}
		return raw, true
	}
	decodeAny := func(raw []byte, dst any) bool {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(dst); err != nil {
			pluginsdk.LogWarn("FengchaoSignin 解析插件数据失败", map[string]any{"error": err.Error()})
			return false
		}
		return true
	}

	if raw, ok := loadRaw(kvInstanceID); ok {
		var v any
		if decodeAny(raw, &v) {
			if s := strings.TrimSpace(pyStrOrEmpty(v)); s != "" {
				p.mu.Lock()
				p.persistedInstanceID = s
				p.mu.Unlock()
			}
		}
	}
	if raw, ok := loadRaw(kvAPIKeyFingerprint); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.apiKeyFingerprint = strings.TrimSpace(pyStrOrEmpty(v))
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvAPIKeyPrefix); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.apiKeyPrefix = strings.TrimSpace(pyStrOrEmpty(v))
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvHistory); ok {
		var list []map[string]any
		if decodeAny(raw, &list) {
			p.mu.Lock()
			p.history = list
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvLastStatus); ok {
		var m map[string]any
		if decodeAny(raw, &m) {
			p.mu.Lock()
			p.lastStatus = m
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvLastPushTime); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.lastPushTime = strings.TrimSpace(pyStrOrEmpty(v))
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvLastPushResult); ok {
		var m map[string]any
		if decodeAny(raw, &m) {
			p.mu.Lock()
			p.lastPushResult = m
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvLastSyncRequest); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.lastSyncRequest = strings.TrimSpace(pyStrOrEmpty(v))
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookRegistered); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.webhookRegistered = pyTruthy(v) && safeConfigBool(v, false)
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookRegistrationFingerprint); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.webhookRegistrationFingerprint = strings.TrimSpace(pyStrOrEmpty(v))
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookVerifiedFingerprint); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.webhookVerifiedFingerprint = strings.TrimSpace(pyStrOrEmpty(v))
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookFailureNotice); ok {
		var m map[string]any
		if decodeAny(raw, &m) {
			p.mu.Lock()
			p.webhookFailureNotice = m
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookForumUserID); ok {
		var v any
		if decodeAny(raw, &v) {
			p.mu.Lock()
			p.webhookForumUserID = safePositiveInt(v)
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookStatus); ok {
		var m map[string]any
		if decodeAny(raw, &m) {
			p.mu.Lock()
			p.webhookStatus = m
			p.mu.Unlock()
		}
	}
	if raw, ok := loadRaw(kvWebhookDeliveries); ok {
		var list []map[string]any
		if decodeAny(raw, &list) {
			p.mu.Lock()
			p.webhookDeliveries = list
			p.mu.Unlock()
		}
	}
}

// saveKV 写入单个 KV 键；失败只告警（与上游 save_data 的记录语义一致）。
func (p *Plugin) saveKV(ctx context.Context, key string, value any) {
	host := p.hostClient()
	if host == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	if err := host.KVSet(wctx, key, value); err != nil {
		pluginsdk.LogWarn("FengchaoSignin 写入插件数据失败", map[string]any{"key": key, "error": err.Error()})
	}
}

// persistConfig 将配置写回宿主（对应上游 update_config/get_config_dict）。
func (p *Plugin) persistConfig(ctx context.Context, cfg Config) error {
	host := p.hostClient()
	if host == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	if err := saveConfigPreserving(wctx, host, cfg.ToMap()); err != nil {
		pluginsdk.LogWarn("FengchaoSignin 保存配置失败", map[string]any{"error": err.Error()})
		return err
	}
	return nil
}

// clearAccountCaches 在 MP API Key 轮换后清除旧账号缓存（对应上游 key_changed 分支）。
func (p *Plugin) clearAccountCaches(ctx context.Context) {
	for _, key := range []string{kvLastStatus, kvLastPushTime, kvLastPushResult, kvLastSyncRequest} {
		p.saveKV(ctx, key, nil)
	}
	p.mu.Lock()
	p.lastStatus = nil
	p.lastPushTime = ""
	p.lastPushResult = nil
	p.lastSyncRequest = ""
	p.mu.Unlock()
}

func firstRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// activateConfig 对应上游 init_plugin 中配置生效部分：实例标识解析、Key 轮换清理、
// 周期任务变更处理、立即任务/强制刷新/通知配置同步与计划日志。
func (p *Plugin) activateConfig(ctx context.Context, cfg Config, configPresent, forcePersist bool) (Config, error) {
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.InstanceID = strings.TrimSpace(cfg.InstanceID)

	p.mu.RLock()
	prevPrefix := p.apiKeyPrefix
	prevFingerprint := p.apiKeyFingerprint
	persistedInstance := p.persistedInstanceID
	activeInit := p.activeInitialized
	activeEnabled := p.activeEnabled
	activeCron := p.activeCron
	activeTimedEnabled := p.activeTimedEnabled
	activeTimedCron := p.activeTimedCron
	p.mu.RUnlock()

	currentFingerprint := ""
	if cfg.APIKey != "" {
		currentFingerprint = sha256Hex(cfg.APIKey)
	}
	configuredInstance := safeUUID4(cfg.InstanceID)
	persistedUUID := safeUUID4(persistedInstance)
	keyChanged := currentFingerprint != "" && ((prevFingerprint != "" && prevFingerprint != currentFingerprint) ||
		(prevFingerprint == "" && prevPrefix != "" && prevPrefix != firstRunes(cfg.APIKey, 20)))
	var resolvedInstance string
	switch {
	case keyChanged:
		resolvedInstance = newUUID4()
	case persistedUUID != "":
		resolvedInstance = persistedUUID
	case configuredInstance != "":
		resolvedInstance = configuredInstance
	default:
		resolvedInstance = newUUID4()
	}
	instanceNeedsSync := configuredInstance != resolvedInstance
	if keyChanged {
		// 同一个 MP 主机切换到另一个论坛账号时，不能复用旧实例 UUID 与旧账号缓存。
		p.clearAccountCaches(ctx)
	} else if configuredInstance != "" && persistedUUID != "" && configuredInstance != persistedUUID {
		pluginsdk.LogInfo("检测到实例标识持久化副本不一致，使用插件数据副本修正配置", nil)
	}

	cfg.InstanceID = resolvedInstance
	p.mu.Lock()
	p.instanceIDValue = resolvedInstance
	p.persistedInstanceID = resolvedInstance
	p.mu.Unlock()
	// #569：只在实例标识实际变化时落盘，避免每次正常 Init 重复 saveKV 拖长 30s Init 预算。
	if resolvedInstance != persistedInstance {
		p.saveKV(ctx, kvInstanceID, resolvedInstance)
	}
	if cfg.APIKey != "" {
		if currentFingerprint != prevFingerprint || prevPrefix != "" {
			p.saveKV(ctx, kvAPIKeyFingerprint, currentFingerprint)
		}
		if prevPrefix != "" {
			p.saveKV(ctx, kvAPIKeyPrefix, nil)
		}
		p.mu.Lock()
		p.apiKeyFingerprint = currentFingerprint
		p.apiKeyPrefix = ""
		p.mu.Unlock()
	}

	// 新配置立即生效（闭包在真正执行时读取 p.currentConfig()，与上游实例属性语义一致）。
	p.mu.Lock()
	p.cfg = cfg
	p.currentRetry = 0
	p.timedUpdateCurrentRetry = 0
	if p.scheduler == nil {
		p.scheduler = newTaskScheduler(func() time.Time { return p.timeNow() })
	}
	scheduler := p.scheduler
	p.mu.Unlock()

	signinChanged := !activeInit || cfg.Enabled != activeEnabled || cfg.Cron != activeCron
	infoChanged := !activeInit || cfg.Enabled != activeEnabled ||
		cfg.TimedUpdateEnabled != activeTimedEnabled || cfg.TimedUpdateCron != activeTimedCron
	if signinChanged {
		scheduler.cancel(jobSigninJitter)
	}
	if infoChanged {
		scheduler.cancel(jobInfoJitter)
	}

	// 立即执行（签到/PT 人生串行）与强制刷新。
	flagReset := false
	runInfoNow := cfg.UpdateInfoNow
	runSigninNow := cfg.OnlyOnce
	if runInfoNow || runSigninNow {
		switch {
		case runInfoNow && runSigninNow:
			pluginsdk.LogInfo("[蜂巢任务] 已安排串行执行 PT 人生同步与签到", nil)
		case runInfoNow:
			pluginsdk.LogInfo("蜂巢插件：立即同步 PT 人生", nil)
		default:
			pluginsdk.LogInfo("[蜂巢任务] 已安排立即执行一次签到和按需 PT 人生同步", nil)
		}
		info := runInfoNow
		signin := runSigninNow
		scheduler.scheduleIn(jobManualRun, "蜂巢即时任务（串行）", p.manualDelay, func(runCtx context.Context) {
			p.runBackground(runCtx, 15*time.Minute, func(workCtx context.Context) {
				p.runManualTasks(workCtx, info, signin)
			})
		})
		cfg.UpdateInfoNow = false
		cfg.OnlyOnce = false
		flagReset = true
	}
	if cfg.ForceRefresh {
		pluginsdk.LogInfo("蜂巢插件：强制刷新论坛信息", nil)
		scheduler.scheduleIn(jobForceRefresh, "蜂巢论坛信息强制刷新（一次性）", p.manualDelay, func(runCtx context.Context) {
			p.runBackground(runCtx, 3*time.Minute, func(workCtx context.Context) {
				p.forceRefreshInfo(workCtx)
			})
		})
		cfg.ForceRefresh = false
		flagReset = true
	}

	// 论坛通知配置同步（候选地址验证 + 原子启用/关闭）。
	p.mu.RLock()
	previouslyRegistered := p.webhookRegistered
	previousFingerprint := p.webhookRegistrationFingerprint
	verifiedFingerprint := p.webhookVerifiedFingerprint
	p.mu.RUnlock()
	currentWebhookFingerprint, fpErr := p.webhookRegistrationFingerprintValue()
	if fpErr != nil {
		currentWebhookFingerprint = ""
	}
	webhookConfigChanged := cfg.WebhookEnabled && (!previouslyRegistered || currentWebhookFingerprint != previousFingerprint)
	webhookVerificationPending := cfg.WebhookEnabled && (currentWebhookFingerprint == "" || currentWebhookFingerprint != verifiedFingerprint)
	webhookDisablePending := !cfg.WebhookEnabled && previouslyRegistered
	if webhookConfigChanged || webhookVerificationPending || webhookDisablePending || cfg.WebhookTestNow {
		sendTest := cfg.WebhookEnabled && (cfg.WebhookTestNow || webhookVerificationPending)
		shouldSendTest := sendTest
		scheduler.scheduleIn(jobWebhookSync, "蜂巢论坛通知配置同步", p.webhookSyncDelay, func(runCtx context.Context) {
			p.runBackground(runCtx, 3*time.Minute, func(workCtx context.Context) {
				p.syncNotificationWebhook(workCtx, shouldSendTest)
			})
		})
		if cfg.WebhookTestNow {
			cfg.WebhookTestNow = false
			flagReset = true
		}
	}
	// 重新写回最终配置后，后续闭包执行读取到的是复位后的值。
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()

	needPersist := forcePersist || flagReset || (configPresent && instanceNeedsSync)
	if needPersist && p.hostClient() != nil {
		if err := p.persistConfig(ctx, cfg); err != nil && forcePersist {
			return cfg, err
		}
	}

	p.mu.Lock()
	p.activeInitialized = true
	p.activeEnabled = cfg.Enabled
	p.activeCron = cfg.Cron
	p.activeTimedEnabled = cfg.TimedUpdateEnabled
	p.activeTimedCron = cfg.TimedUpdateCron
	p.mu.Unlock()

	p.logPlan(cfg)
	return cfg, nil
}

// logPlan 输出与上游一致的调度计划日志；“下次”按 APScheduler 语义计算
// （不是宿主超集表达式的触发时间；超集日会被 OnCron 过滤掉）。
func (p *Plugin) logPlan(cfg Config) {
	signinPlan := "已关闭"
	if cfg.Enabled {
		if spec, err := parseAPSCron(effectiveCron(cfg.Cron, defaultCron)); err == nil {
			if next := spec.next(p.nowLocal(), p.loc); !next.IsZero() {
				signinPlan = "下次 " + formatLocalTime(next, p.loc)
			}
		}
	}
	syncPlan := "已关闭"
	if cfg.Enabled && cfg.TimedUpdateEnabled {
		if spec, err := parseAPSCron(effectiveCron(cfg.TimedUpdateCron, defaultTimedUpdateCron)); err == nil {
			if next := spec.next(p.nowLocal(), p.loc); !next.IsZero() {
				syncPlan = "下次 " + formatLocalTime(next, p.loc)
			}
		}
	}
	notifyText := "关闭"
	if cfg.Notify {
		notifyText = "开启"
	}
	webhookText := "关闭"
	if cfg.WebhookEnabled {
		webhookText = "开启"
	}
	pluginsdk.LogInfo(fmt.Sprintf("[蜂巢任务] 计划已就绪 | 签到：%s | PT 人生同步：%s | 结果通知：%s | 论坛通知：%s",
		signinPlan, syncPlan, notifyText, webhookText))
}

// pythonISOFormat 近似 Python datetime.isoformat()（UTC 输出 +00:00，微秒按需保留）。
func pythonISOFormat(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05+00:00")
	}
	return t.Format("2006-01-02T15:04:05.000000+00:00")
}

// newBatchID 生成上游格式的客户端批次号：<instance>-<UTC 时间>-<12 位随机 hex>。
func (p *Plugin) newBatchID(t time.Time) string {
	return fmt.Sprintf("%s-%s-%s", p.instanceID(), t.UTC().Format("20060102150405"), randomHex(12))
}
