package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// #603 宿主原生洗版超时归档原因；宿主已置 ArchiveReason 并复用 completion_check + EventSubscribeComplete。
const archiveReasonBestVersionTimeout = "best_version_timeout"

// 同步钩子与轮询兜底衔接：宿主 episodes_refresh / resource.selection 并非覆盖所有订阅的全部路径，
// 仅对“近期确实触发过钩子”的订阅让位轮询直写，TTL 过期后自动恢复轮询兜底，避免一次触发永久关闭全局兜底。
const (
	refreshHookSubTTL   = 2 * time.Hour
	selectionHookSubTTL = 6 * time.Hour
	configCASMaxRetries = 4
	configResetBudget   = 4200 * time.Millisecond // 小于宿主 plugin.data.reset 默认 5s 超时
)

func markHookSubTimestamp(m *sync.Map, id int64, now time.Time) {
	if m == nil || id <= 0 {
		return
	}
	m.Store(id, now.Unix())
}

func isHookSubTimestampRecent(m *sync.Map, id int64, now time.Time, ttl time.Duration) bool {
	if m == nil || id <= 0 {
		return false
	}
	v, ok := m.Load(id)
	if !ok {
		return false
	}
	ts, ok := v.(int64)
	if !ok || ts <= 0 {
		return false
	}
	delta := now.Unix() - ts
	return delta >= -60 && delta <= int64(ttl/time.Second)
}

func (p *Plugin) markRefreshHookSub(id int64, now time.Time) {
	markHookSubTimestamp(&p.refreshHookSubs, id, now)
}

func (p *Plugin) isRefreshHookSubRecent(id int64, now time.Time) bool {
	return isHookSubTimestampRecent(&p.refreshHookSubs, id, now, refreshHookSubTTL)
}

func (p *Plugin) markSelectionHookSub(id int64, now time.Time) {
	markHookSubTimestamp(&p.selectionHookSubs, id, now)
}

func (p *Plugin) isSelectionHookSubRecent(id int64, now time.Time) bool {
	return isHookSubTimestampRecent(&p.selectionHookSubs, id, now, selectionHookSubTTL)
}

type configSavePlan struct {
	PersistMap  map[string]any
	Next        Config
	ResetTask   bool
	BackfillNow bool
	OnlyOnce    bool
}

// buildConfigSavePlan 将本次局部修改 body 叠加到宿主最新配置 hostMap（含未建模键），
// 经 ParseConfig 统一规范化后生成持久化 map；一次性动作开关只在本轮触发，绝不持久化为 true。
func buildConfigSavePlan(oldCfg Config, hostMap, body map[string]any) configSavePlan {
	mergedRaw := make(map[string]any, len(hostMap)+len(body))
	for k, v := range hostMap {
		mergedRaw[k] = v
	}
	for k, v := range body {
		mergedRaw[strings.ToLower(strings.TrimSpace(k))] = v
	}
	baseCfg := oldCfg
	if len(hostMap) > 0 {
		baseCfg, _ = ParseConfig(oldCfg, hostMap)
	}
	nextCfg, _ := ParseConfig(baseCfg, mergedRaw)
	plan := configSavePlan{
		ResetTask:   nextCfg.ResetTask,
		BackfillNow: nextCfg.BackfillBestVersionNow,
		OnlyOnce:    nextCfg.OnlyOnce,
	}
	nextCfg.ResetTask = false
	nextCfg.BackfillBestVersionNow = false
	nextCfg.OnlyOnce = false
	plan.Next = nextCfg

	out := make(map[string]any, len(hostMap)+len(body))
	// 先保留宿主未建模的外部键；再覆盖已建模键的规范化结果（hostMap 已有值经 mergedRaw 进入 nextCfg，不会被冲掉）。
	for k, v := range hostMap {
		out[k] = v
	}
	for k, v := range nextCfg.ToMap() {
		out[k] = v
	}
	for _, rk := range retiredConfigKeys {
		delete(out, rk)
	}
	plan.PersistMap = out
	return plan
}

// persistConfigMap 使用 issue502 配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）写入配置：
// 每次基于最新宿主配置合并本次 body patch，412 冲突自动重读重试；旧宿主无 ETag/revision 时退化为
// 基于刚读取的最新 map 合并后普通写入，同样避免用内存旧快照整表覆盖丢键。
func (p *Plugin) persistConfigMap(ctx context.Context, host *pluginsdk.HostClient, body map[string]any, oldCfg Config) (configSavePlan, error) {
	if host == nil && p.configGetWithRevFn == nil && p.configSaveIfMatchFn == nil && p.configSaveFn == nil {
		// 无宿主桥（单测/离线测试夹具）：不持久化，仅计算合并后的内存配置。
		return buildConfigSavePlan(oldCfg, nil, body), nil
	}
	// 不随单次 HTTP 请求断开而取消，避免宿主已提交写入但响应被中断；同时设置 30s 上限防悬挂。
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	getFn := p.configGetWithRevFn
	if getFn == nil && host != nil {
		getFn = host.ConfigGetWithRevision
	}
	casFn := p.configSaveIfMatchFn
	if casFn == nil && host != nil {
		casFn = host.ConfigSaveIfMatch
	}
	plainFn := p.configSaveFn
	if plainFn == nil && host != nil {
		plainFn = host.ConfigSave
	}

	if getFn == nil {
		plan := buildConfigSavePlan(oldCfg, nil, body)
		if plainFn == nil {
			return plan, nil
		}
		return plan, plainFn(saveCtx, plan.PersistMap)
	}

	var lastErr error
	for attempt := 0; attempt < configCASMaxRetries; attempt++ {
		hostMap, rev, gerr := getFn(saveCtx)
		if gerr != nil {
			return configSavePlan{}, gerr
		}
		plan := buildConfigSavePlan(oldCfg, hostMap, body)
		rev = strings.TrimSpace(rev)
		var serr error
		switch {
		case casFn == nil || rev == "":
			if plainFn == nil {
				return plan, errors.New("宿主配置写入接口不可用")
			}
			serr = plainFn(saveCtx, plan.PersistMap)
		default:
			_, serr = casFn(saveCtx, plan.PersistMap, rev)
		}
		if serr == nil {
			return plan, nil
		}
		if pluginsdk.IsConfigConflict(serr) || pluginsdk.IsHostStatus(serr, http.StatusPreconditionFailed) {
			lastErr = serr
			continue
		}
		// 旧宿主可能不识别条件头/条件写入端点：仅对明确表示不支持的 4xx 回退普通写入；网络/5xx 错误不盲目重试非条件覆盖。
		if rev != "" && casFn != nil && plainFn != nil &&
			pluginsdk.IsHostStatus(serr, http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented) {
			if ferr := plainFn(saveCtx, plan.PersistMap); ferr == nil {
				return plan, nil
			}
		}
		return plan, serr
	}
	if lastErr == nil {
		lastErr = pluginsdk.ErrConfigConflict
	}
	return configSavePlan{}, lastErr
}
