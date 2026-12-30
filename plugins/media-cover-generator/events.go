package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const maxEventMediaTargets = 64

var (
	eventEpisodeRe = regexp.MustCompile(`(?i)S\d{1,2}E\d{1,3}`)
	eventSeasonRe  = regexp.MustCompile(`(?i)(?:season\s*\d+|第\s*\d+\s*季)`)
	eventYearRe    = regexp.MustCompile(`(?:19|20)\d{2}`)
	eventYearStrip = regexp.MustCompile(`[\[(（]?\s*(?:19|20)\d{2}\s*[\])）]?`)
	eventSepRe     = regexp.MustCompile(`[._]+`)
	eventExtRe     = regexp.MustCompile(`\.[^.]+$`)
)

// eventMediaTarget 表示事件中受影响媒体的脱敏身份摘要，用于按媒体定位受影响媒体库。
// 字段与宿主 #592（PR #601）media.scraped 的 items[] 及 transfer.complete 的脱敏身份字段一致。
type eventMediaTarget struct {
	MediaSource string `json:"media_source,omitempty"`
	MediaID     string `json:"media_id,omitempty"`
	TMDBID      int    `json:"tmdb_id,omitempty"`
	IMDBID      string `json:"imdb_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Year        string `json:"year,omitempty"`
	MediaType   string `json:"media_type,omitempty"`
}

// key 返回延迟窗口内合并同一媒体的去重键（优先规范身份，其次 TMDB ID，最后标题/年份/类型）。
func (t eventMediaTarget) key() string {
	source := strings.ToLower(strings.TrimSpace(t.MediaSource))
	id := strings.TrimSpace(t.MediaID)
	if source != "" && id != "" {
		return "id:" + source + ":" + strings.ToLower(id)
	}
	if t.TMDBID > 0 {
		return "tmdb:" + strconv.Itoa(t.TMDBID)
	}
	if imdb := strings.TrimSpace(t.IMDBID); imdb != "" {
		return "imdb:" + strings.ToLower(imdb)
	}
	title := eventTitleKey(t.Title)
	if title == "" {
		return ""
	}
	return "title:" + strings.ToLower(strings.TrimSpace(t.MediaType)) + ":" + title + ":" + strings.TrimSpace(t.Year)
}

func eventTitleKey(raw string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(raw))), "")
}

func normalizeEventTarget(in eventMediaTarget) eventMediaTarget {
	out := eventMediaTarget{
		MediaSource: strings.TrimSpace(in.MediaSource),
		MediaID:     strings.TrimSpace(in.MediaID),
		TMDBID:      in.TMDBID,
		IMDBID:      strings.TrimSpace(in.IMDBID),
		Title:       strings.TrimSpace(in.Title),
		Year:        strings.TrimSpace(in.Year),
		MediaType:   strings.TrimSpace(in.MediaType),
	}
	if out.TMDBID < 0 {
		out.TMDBID = 0
	}
	if utf8.RuneCountInString(out.Title) > 200 {
		out.Title = string([]rune(out.Title)[:200])
	}
	return out
}

// triggerEventToHostEvent 将上游触发事件映射到宿主可用事件（宿主 #592/PR #601 后的契约）：
//   - organizer.completed → transfer.complete（逐条；由插件在延迟窗口内聚合受影响媒体）
//   - metadata.scrape.completed → media.scraped（逐条；新宿主携带 items/generated_files）
//   - sync.completed → 宿主按维护者方案不提供该事件（保留配置，仅记录跳过）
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

// OnEvent 处理宿主事件。支持按媒体定位库的宿主会收集受影响媒体身份，延迟窗口结束后
// 仅刷新定位到的 Emby/Jellyfin 媒体库；旧宿主（无 mediaserver.exists.libraries.v1）退回全量刷新。
func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	cfg := p.currentConfig()
	if cfg.TriggerEvent == "" {
		pluginsdk.LogDebug(logTag+"事件触发未启用，跳过", map[string]any{"event": ev.Type})
		return nil
	}
	hostEvent := triggerEventToHostEvent(cfg.TriggerEvent)
	if hostEvent == "" {
		// sync.completed 在宿主 #592 中明确不提供；避免逐事件刷屏。
		pluginsdk.LogDebug(logTag+"所选触发事件在宿主不可用（#592 未提供 sync.completed）", map[string]any{
			"trigger_event": cfg.TriggerEvent, "event": ev.Type,
		})
		return nil
	}
	if ev.Type != hostEvent {
		return nil
	}
	details := p.supportsEventDetails()
	if ev.Type == pluginsdk.EventMediaScraped {
		if count, present := generatedFileCount(ev.Payload["generated_files"]); details {
			// 新宿主仅在生成文件非空时携带 generated_files；缺失或为空按“无刮削变更”跳过（对齐上游）。
			if count <= 0 {
				pluginsdk.LogDebug(logTag+"刮削事件无生成文件，跳过", map[string]any{"event": ev.Type})
				return nil
			}
		} else if present && count <= 0 {
			pluginsdk.LogDebug(logTag+"刮削事件无生成文件，跳过", map[string]any{"event": ev.Type})
			return nil
		}
	}
	if len(cfg.SelectedServers) == 0 {
		pluginsdk.LogDebug(logTag+"事件触发时未选择媒体服务器，跳过", map[string]any{"event": ev.Type})
		return nil
	}
	locate := p.supportsLocateLibraries()
	var targets []eventMediaTarget
	if locate {
		targets = eventTargetsFromPayload(ev.Payload)
	}
	key := p.nextEventKey(ev)
	delay := clampInt(cfg.Delay, 0, 3600)
	p.scheduleEventRefresh(ev, key, delay, targets, locate)
	return nil
}

func (p *Plugin) scheduleEventRefresh(ev pluginsdk.PluginEvent, key string, delaySeconds int, targets []eventMediaTarget, locate bool) {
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
	if p.eventItemKeys == nil {
		p.eventItemKeys = map[string]struct{}{}
	}
	if locate {
		if len(targets) == 0 {
			// 事件缺少可定位的媒体身份：无法安全收敛目标库，退回全量刷新（与旧宿主行为一致）。
			p.eventFullRefresh = true
		}
		for _, target := range targets {
			target = normalizeEventTarget(target)
			targetKey := target.key()
			if targetKey == "" {
				p.eventFullRefresh = true
				continue
			}
			if _, dup := p.eventItemKeys[targetKey]; dup {
				continue
			}
			if len(p.eventItems) >= maxEventMediaTargets {
				p.eventFullRefresh = true
				if !p.eventOverflow {
					p.eventOverflow = true
					pluginsdk.LogWarn(logTag+"事件受影响媒体超过单次定位上限，退回全量刷新", map[string]any{
						"limit": maxEventMediaTargets,
					})
				}
				continue
			}
			p.eventItemKeys[targetKey] = struct{}{}
			p.eventItems = append(p.eventItems, target)
		}
	}
	if p.eventTimer == nil {
		delay := time.Duration(delaySeconds) * time.Second
		p.eventTimer = time.AfterFunc(delay, p.onEventTimer)
		pluginsdk.LogInfo(logTag+"已安排事件触发生成", map[string]any{
			"event": ev.Type, "delay_seconds": delaySeconds, "targets": len(targets),
			"full_refresh": p.eventFullRefresh,
		})
	}
	p.eventMu.Unlock()
}

func (p *Plugin) onEventTimer() {
	p.eventMu.Lock()
	p.eventTimer = nil
	count := len(p.eventKeys)
	items := append([]eventMediaTarget(nil), p.eventItems...)
	fullRefresh := p.eventFullRefresh
	p.eventKeys = map[string]struct{}{}
	p.eventItems = nil
	p.eventItemKeys = map[string]struct{}{}
	p.eventFullRefresh = false
	p.eventOverflow = false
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
		var targets map[string]map[string]bool
		mode := "full"
		if p.supportsLocateLibraries() && !fullRefresh && len(items) > 0 {
			located, err := p.locateEventTargetLibraries(ctx, cfg, items)
			if err != nil {
				pluginsdk.LogWarn(logTag+"事件受影响媒体库定位失败，跳过本次事件刷新", map[string]any{
					"error": err.Error(), "events": count, "media_items": len(items),
				})
				return
			}
			if len(located) == 0 {
				pluginsdk.LogInfo(logTag+"事件未定位到受影响的 Emby/Jellyfin 媒体库，跳过本次刷新", map[string]any{
					"events": count, "media_items": len(items),
				})
				return
			}
			targets = located
			mode = "targeted"
		}
		summary, err := p.runGeneration(ctx, "event", targets)
		if err != nil {
			pluginsdk.LogWarn(logTag+"事件触发生成失败", map[string]any{
				"error": err.Error(), "events": count, "media_items": len(items),
			})
			return
		}
		pluginsdk.LogInfo(logTag+"事件触发生成结束", map[string]any{
			"events": count, "media_items": len(items), "mode": mode,
			"target_servers": len(targets), "target_libraries": countTargetLibraries(targets),
			"fallback_full_refresh": fullRefresh,
			"library_count":         summary.LibraryCount,
			"generated":             summary.GeneratedCount, "updated": summary.UpdatedCount,
			"preview": summary.PreviewCount, "unchanged": summary.UnchangedCount,
			"errors": summary.ErrorCount,
		})
	}()
}

// generatedFileCount 解析 media.scraped 的 generated_files：
// 旧宿主/兼容测试可能给出数字，新宿主给出纯 basename 的 []string（缺失表示 0）。
func generatedFileCount(raw any) (int, bool) {
	switch v := raw.(type) {
	case nil:
		return 0, false
	case []string:
		return len(v), true
	case []any:
		return len(v), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, true
		}
		return n, true
	default:
		if n, ok := intValue(v); ok {
			return n, true
		}
		return 0, true
	}
}

// eventTargetsFromPayload 从 transfer.complete / media.scraped 载荷中提取受影响媒体身份：
// 优先 items[] 与顶层身份字段；缺失时按上游 event_refresh.py 语义从脱敏路径解析标题/年份。
func eventTargetsFromPayload(payload map[string]any) []eventMediaTarget {
	if len(payload) == 0 {
		return nil
	}
	fallbackType := firstEventString(payload["media_type"], payload["type"])
	if fallbackType == "" && eventLooksLikeTV(payload) {
		fallbackType = "电视剧"
	}
	targets := make([]eventMediaTarget, 0, 4)
	seen := map[string]struct{}{}
	add := func(target eventMediaTarget) {
		target = normalizeEventTarget(target)
		if target.MediaType == "" {
			target.MediaType = fallbackType
		}
		key := target.key()
		if key == "" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		targets = append(targets, target)
	}
	for _, item := range eventMapList(payload["items"]) {
		add(eventTargetFromMap(item, fallbackType))
	}
	add(eventTargetFromMap(payload, fallbackType))
	if len(targets) == 0 {
		for _, field := range []string{"target_path", "dest_path", "media_rel_path", "path", "cloud_path", "src_path"} {
			rawPath := stringField(payload[field])
			if title, year := identityFromEventPath(rawPath); title != "" {
				mediaType := fallbackType
				if mediaType == "" && eventEpisodeRe.MatchString(rawPath) {
					mediaType = "电视剧"
				}
				add(eventMediaTarget{Title: title, Year: year, MediaType: mediaType})
				break
			}
		}
	}
	return targets
}

func eventTargetFromMap(in map[string]any, fallbackType string) eventMediaTarget {
	if len(in) == 0 {
		return eventMediaTarget{}
	}
	// 兼容上游 CineCircuit items[].identity / external_ids 嵌套结构，同时保留
	// Neo 宿主扁平 items[] / 顶层事件字段（media_source、media_id、tmdb_id 等）。
	merged := make(map[string]any, len(in)+8)
	for k, v := range in {
		merged[k] = v
	}
	if identity, ok := in["identity"].(map[string]any); ok {
		for k, v := range identity {
			merged[k] = v
		}
	}
	tmdbID := eventIntField(merged["tmdb_id"])
	imdbID := stringField(merged["imdb_id"])
	if ext, ok := merged["external_ids"].(map[string]any); ok {
		for key, value := range ext {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "tmdb":
				if tmdbID == 0 {
					tmdbID = eventIntField(value)
				}
			case "imdb":
				if imdbID == "" {
					imdbID = stringField(value)
				}
			}
		}
	}
	title := stringField(merged["title"])
	year := stringField(merged["year"])
	// 上游 _event_targets：identity.title 为空时按 relative_media_path 兜底解析标题与年份。
	if title == "" {
		if rel := stringField(in["relative_media_path"]); rel != "" {
			if pt, py := identityFromEventPath(rel); pt != "" {
				title = pt
				if year == "" {
					year = py
				}
			}
		}
	}
	return normalizeEventTarget(eventMediaTarget{
		MediaSource: stringField(merged["media_source"]),
		MediaID:     stringField(merged["media_id"]),
		TMDBID:      tmdbID,
		IMDBID:      imdbID,
		Title:       title,
		Year:        year,
		MediaType:   firstEventString(merged["media_type"], merged["type"], fallbackType),
	})
}

func eventMapList(raw any) []map[string]any {
	switch v := raw.(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case []pluginsdk.MediaScrapedItem:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			out = append(out, map[string]any{
				"media_source": item.MediaSource, "media_id": item.MediaID, "tmdb_id": item.TMDBID,
				"title": item.Title, "year": item.Year, "media_type": item.MediaType,
			})
		}
		return out
	case map[string]any:
		return []map[string]any{v}
	default:
		return nil
	}
}

func eventLooksLikeTV(payload map[string]any) bool {
	for _, key := range []string{"season", "episodes", "episode"} {
		raw, ok := payload[key]
		if !ok || raw == nil {
			continue
		}
		if s, ok := raw.(string); ok && strings.TrimSpace(s) == "" {
			continue
		}
		return true
	}
	return false
}

func firstEventString(values ...any) string {
	for _, raw := range values {
		if s := stringField(raw); s != "" {
			return s
		}
	}
	return ""
}

func stringField(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
	case json.Number:
		return strings.TrimSpace(v.String())
	}
	return ""
}

func eventIntField(raw any) int {
	if n, ok := intValue(raw); ok {
		if n < 0 {
			return 0
		}
		return n
	}
	return 0
}

// identityFromEventPath 复刻上游 event_refresh.py:_identity_from_path 的兜底：
// 从文件名/目录名解析标题与年份（季目录跳过；上一级目录含年份时优先使用）。
func identityFromEventPath(raw string) (string, string) {
	// 上游 _identity_from_path：不预先 strip 整条路径，不合并标题内部连续空格，
	// 末尾仅 strip(" -_[]【】()（）")，也不截断标题长度。
	value := raw
	if value == "" {
		return "", ""
	}
	parts := strings.FieldsFunc(strings.ReplaceAll(value, "\\", "/"), func(r rune) bool { return r == '/' })
	if len(parts) == 0 {
		return "", ""
	}
	stem := eventExtRe.ReplaceAllString(parts[len(parts)-1], "")
	if eventEpisodeRe.MatchString(stem) {
		for i := len(parts) - 2; i >= 0; i-- {
			if !eventSeasonRe.MatchString(parts[i]) {
				stem = parts[i]
				break
			}
		}
	} else if len(parts) >= 2 && eventYearRe.MatchString(parts[len(parts)-2]) {
		stem = parts[len(parts)-2]
	}
	year := eventYearRe.FindString(stem)
	title := eventYearStrip.ReplaceAllString(stem, "")
	title = eventSepRe.ReplaceAllString(title, " ")
	title = strings.Trim(title, " -_[]【】()（）")
	return title, year
}
