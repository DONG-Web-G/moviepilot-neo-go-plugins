package main

import (
	"context"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func (p *Plugin) stopEventRefreshTimer() {
	p.evMu.Lock()
	if p.evTimer != nil {
		p.evTimer.Stop()
		p.evTimer = nil
	}
	p.evMu.Unlock()
}

// onSiteUserDataRefreshed 处理宿主 site.userdata.refreshed（权限复用 site:userdata:read）：
// 宿主完成站点快照刷新后，插件定时/立即读取的才是最新快照。此前仅依赖 1:05 定时刷新，
// 导致凌晨跑批拿到昨日 21:52 快照、白天宿主刷新后当日 KV 不更新，出现部分站点增量为 0/缺数据。
// 宿主单次事件投递硬超时 2s，这里仅做防抖调度并立即返回，同步在后台协程执行。
func (p *Plugin) onSiteUserDataRefreshed(ev pluginsdk.PluginEvent) {
	if !p.currentConfig().Enabled {
		return
	}
	scope := strings.ToLower(strings.TrimSpace(eventPayloadString(ev.Payload, "scope")))
	if scope != "" && scope != "all" && scope != "sites" && scope != "site" {
		return
	}
	delay := p.evDebounce
	if delay <= 0 {
		delay = 15 * time.Second
	}
	p.evMu.Lock()
	if p.evTimer != nil {
		p.evTimer.Stop()
	}
	p.evTimer = time.AfterFunc(delay, func() {
		p.evMu.Lock()
		p.evTimer = nil
		p.evMu.Unlock()
		p.mu.RLock()
		stopped := p.stopped
		p.mu.RUnlock()
		if stopped || !p.currentConfig().Enabled {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := p.refreshAllSiteDataOpts(ctx, false, false); err != nil {
			pluginsdk.LogWarn(logTag+"站点用户快照事件同步失败", map[string]any{"error": err.Error()})
		}
	})
	p.evMu.Unlock()
	pluginsdk.LogInfo(logTag+"收到站点用户刷新事件，已安排快照同步", map[string]any{"scope": scope, "delay_ms": delay.Milliseconds()})
}
