package main

import (
	"context"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// triggerEventToHostEvent 将上游触发事件映射到宿主当前可用事件。
// 宿主 v1.0.18/#592 尚未实现 sync.completed 与按媒体定位库：
//   - organizer.completed → transfer.complete（逐条）
//   - metadata.scrape.completed → media.scraped（逐条）
//   - sync.completed → 暂无等价宿主事件（保留配置，只记录跳过）
func triggerEventToHostEvent(trigger string) string {
	switch trigger {
	case "organizer.completed":
		return pluginsdk.EventTransferComplete
	case "metadata.scrape.completed":
		return pluginsdk.EventMediaScraped
	default:
		return ""
	}
}

// OnEvent 处理宿主事件。由于 #592 未实现按媒体定位库，事件触发退化为：
// 延迟窗口结束后按当前已选媒体库（library_targets 非空）或已选服务器全部库生成一次。
func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	cfg := p.currentConfig()
	if cfg.TriggerEvent == "" {
		pluginsdk.LogDebug(logTag+"事件触发未启用，跳过", map[string]any{"event": ev.Type})
		return nil
	}
	hostEvent := triggerEventToHostEvent(cfg.TriggerEvent)
	if hostEvent == "" {
		// sync.completed 暂无宿主事件；避免逐事件刷屏。
		pluginsdk.LogDebug(logTag+"所选触发事件在宿主 v1.0.18 暂无对应事件", map[string]any{
			"trigger_event": cfg.TriggerEvent, "event": ev.Type,
		})
		return nil
	}
	if ev.Type != hostEvent {
		return nil
	}
	if ev.Type == pluginsdk.EventMediaScraped {
		if raw, ok := ev.Payload["generated_files"]; ok {
			if n, ok := intValue(raw); ok && n <= 0 {
				pluginsdk.LogDebug(logTag+"刮削事件无生成文件，跳过", map[string]any{"event": ev.Type})
				return nil
			}
		}
	}
	if len(cfg.SelectedServers) == 0 {
		pluginsdk.LogDebug(logTag+"事件触发时未选择媒体服务器，跳过", map[string]any{"event": ev.Type})
		return nil
	}
	key := p.nextEventKey(ev)
	delay := clampInt(cfg.Delay, 0, 3600)
	p.scheduleEventRefresh(ev, key, delay)
	return nil
}

func (p *Plugin) scheduleEventRefresh(ev pluginsdk.PluginEvent, key string, delaySeconds int) {
	p.eventMu.Lock()
	if p.stopped {
		p.eventMu.Unlock()
		return
	}
	if _, dup := p.eventKeys[key]; dup {
		p.eventMu.Unlock()
		pluginsdk.LogDebug(logTag+"重复事件在延迟窗口内合并", map[string]any{"event": ev.Type})
		return
	}
	p.eventKeys[key] = struct{}{}
	if p.eventTimer == nil {
		delay := time.Duration(delaySeconds) * time.Second
		p.eventTimer = time.AfterFunc(delay, p.onEventTimer)
		pluginsdk.LogInfo(logTag+"已安排事件触发生成", map[string]any{
			"event": ev.Type, "delay_seconds": delaySeconds,
		})
	}
	p.eventMu.Unlock()
}

func (p *Plugin) onEventTimer() {
	p.eventMu.Lock()
	p.eventTimer = nil
	count := len(p.eventKeys)
	p.eventKeys = map[string]struct{}{}
	stopped := p.stopped
	p.eventMu.Unlock()
	if stopped || count == 0 {
		return
	}
	cfg := p.currentConfig()
	if triggerEventToHostEvent(cfg.TriggerEvent) == "" || len(cfg.SelectedServers) == 0 {
		pluginsdk.LogDebug(logTag+"事件延迟窗口结束时配置已不满足触发条件，跳过", nil)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		summary, err := p.runGeneration(ctx, "event", nil)
		if err != nil {
			pluginsdk.LogWarn(logTag+"事件触发生成失败", map[string]any{
				"error": err.Error(), "events": count,
			})
			return
		}
		pluginsdk.LogInfo(logTag+"事件触发生成结束", map[string]any{
			"events": count, "library_count": summary.LibraryCount,
			"generated": summary.GeneratedCount, "updated": summary.UpdatedCount,
			"preview": summary.PreviewCount, "unchanged": summary.UnchangedCount,
			"errors": summary.ErrorCount,
		})
	}()
}
