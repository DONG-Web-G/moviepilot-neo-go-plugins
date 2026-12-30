package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 本文件实现两类事件抑制能力，解决宿主按「单文件」广播 transfer.complete / media.scraped
// 导致一次多集入库产生大量重复卡片的问题（4 集入库原为 4+4+1=9 条）：
//  1. 事件去重（dedup_enabled / dedup_window）：窗口内相同事件只推送一次，抑制宿主重投与重复整理；
//  2. 同批合并（aggregate_enabled / aggregate_window）：把短时间内的多个整理入库 / 媒体刮削事件
//     按媒体合并成一张卡片（同一部剧多集合并为「S01E01-E04」「入库成功（4 个文件）」）。
// 两条能力都只影响「业务事件」，手动发送与测试发送（/send、/test）不经过这里。

const (
	// dedupKeyKeep 是去重键在内存中的散列截断长度（128 bit），足以避免碰撞。
	dedupKeyKeep = 16
	// maxAggregateEvents 是单批合并的事件上限，超过后立即推送，避免无限积压。
	maxAggregateEvents = 64
	// maxAggregatePaths 是合并卡片中路径类字段最多展示的条数。
	maxAggregatePaths = 4
)

// eventSeen 记录窗口内已处理事件的身份（事件类型 + 业务身份），用于重复事件抑制。
type eventSeen struct {
	mu     sync.Mutex
	seen   map[string]time.Time
	window time.Duration
}

func newEventSeen() *eventSeen {
	return &eventSeen{seen: map[string]time.Time{}}
}

// claim 在窗口内首次见到 key 时登记并返回 true；窗口内重复出现返回 false。
func (s *eventSeen) claim(key string, now time.Time, window time.Duration) bool {
	if s == nil || key == "" || window <= 0 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	for k, t := range s.seen {
		if now.Sub(t) >= window {
			delete(s.seen, k)
		}
	}
	if t, ok := s.seen[key]; ok && now.Sub(t) < window {
		return false
	}
	s.seen[key] = now
	return true
}

// forget 在推送失败后撤销登记，允许同一事件的后续重投再次尝试推送。
func (s *eventSeen) forget(key string) {
	if s == nil || key == "" {
		return
	}
	s.mu.Lock()
	delete(s.seen, key)
	s.mu.Unlock()
}

// reset 清空全部登记（配置热更新时调用）。
func (s *eventSeen) reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.seen = map[string]time.Time{}
	s.mu.Unlock()
}

// eventDedupKey 计算事件的去重身份；不参与去重的事件返回空串。
// 身份取值优先使用业务侧稳定的自然键（目标路径、订阅 ID、下载哈希等），
// 而不是随每次执行变化的 transfer_id，从而能识别「同一批文件被重复整理」。
func eventDedupKey(ev pluginsdk.PluginEvent) string {
	p := ev.Payload
	if p == nil {
		return ""
	}
	var parts []string
	switch ev.Type {
	case pluginsdk.EventNoticeMessage:
		d := parseNotice(p)
		parts = []string{ev.Type, noticeCategory(d.MType), d.Title, d.Text, d.Image, d.Link, d.UserID, d.Username}
	case pluginsdk.EventTransferComplete:
		success := strconv.FormatBool(toBoolDefault(p["success"], true))
		if dest := strings.TrimSpace(toStr(p["dest_path"])); dest != "" {
			parts = []string{ev.Type, "dest", dest, success}
			break
		}
		ident := mediaIdentityKey(p)
		if ident == "" {
			return ""
		}
		parts = []string{ev.Type, "media", ident, payloadEpisodesKey(p), success}
	case pluginsdk.EventMediaScraped:
		if tp := strings.TrimSpace(toStr(p["target_path"])); tp != "" {
			parts = []string{ev.Type, "path", tp}
			break
		}
		if tp := strings.TrimSpace(toStr(p["title"])); tp != "" {
			parts = []string{ev.Type, "title", tp, strings.TrimSpace(toStr(p["year"])), payloadEpisodesKey(p)}
			break
		}
		return ""
	case pluginsdk.EventSubscribeMatched, pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete:
		parts = []string{
			ev.Type,
			toStr(p["subscribe_id"]),
			firstString(p, "title", "name", "title_year"),
			firstString(p, "torrent_title", "original_name"),
			firstString(p, "site", "site_name"),
			firstString(p, "state", "status"),
		}
	case pluginsdk.EventDownloadAdded:
		hash := firstString(p, "download_hash", "hash", "info_hash")
		parts = []string{ev.Type, hash, firstString(p, "title", "name"), firstString(p, "title_year"), firstString(p, "save_path", "path")}
	default:
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:dedupKeyKeep])
}

// mediaIdentityKey 返回事件的规范媒体身份：优先 TMDB，其次来源:ID，最后标题+年份。
func mediaIdentityKey(p map[string]any) string {
	src := strings.ToLower(strings.TrimSpace(firstString(p, "media_source")))
	id := strings.TrimSpace(firstString(p, "media_id", "mediaid"))
	if tmdb := tmdbIDFromMediaIdentity(int(toInt64(p["tmdb_id"])), src, id); tmdb > 0 {
		return "tmdb:" + strconv.Itoa(tmdb)
	}
	if src != "" && id != "" {
		return src + ":" + id
	}
	if title := strings.TrimSpace(toStr(p["title"])); title != "" {
		return "title:" + title + "|" + strings.TrimSpace(toStr(p["year"]))
	}
	return ""
}

// payloadEpisodesKey 返回季集身份的规范串（形如 s1e2 或 s1e2-3）。
func payloadEpisodesKey(p map[string]any) string {
	season := ""
	if s := toIntPtr(p["season"]); s != nil {
		season = "s" + strconv.Itoa(*s)
	}
	eps := toIntSlice(p["episodes"])
	if ep := toIntPtr(p["episode"]); ep != nil {
		eps = append(eps, *ep)
	}
	eps = sortUniqueInts(eps)
	if len(eps) == 0 {
		return season
	}
	parts := make([]string, 0, len(eps))
	for _, e := range eps {
		parts = append(parts, strconv.Itoa(e))
	}
	return season + "e" + strings.Join(parts, "_")
}

func sortUniqueInts(in []int) []int {
	out := make([]int, 0, len(in))
	seen := map[int]bool{}
	for _, v := range in {
		if v < 0 || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	// 冒泡/插入排序：输入规模很小（通常 < 100 集），避免额外依赖。
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// ---- 同批事件合并 ----

// aggregatableEvent 判断事件是否参与同批合并（整理入库与媒体刮削按单文件广播，最需要合并）。
func aggregatableEvent(cfg Config, ev pluginsdk.PluginEvent) bool {
	if !cfg.AggregateEnabled || ev.Payload == nil {
		return false
	}
	switch ev.Type {
	case pluginsdk.EventTransferComplete, pluginsdk.EventMediaScraped:
		return true
	}
	return false
}

// eventAggregateGroupKey 返回事件的分组键；空串表示不合并、按单条事件处理。
// 同一媒体（同标题/身份 + 季 + 成败）的多个文件归为一组，组内追加剧集并去重路径。
func eventAggregateGroupKey(cfg Config, ev pluginsdk.PluginEvent) string {
	if !aggregatableEvent(cfg, ev) {
		return ""
	}
	p := ev.Payload
	switch ev.Type {
	case pluginsdk.EventTransferComplete:
		ident := mediaIdentityKey(p)
		if ident == "" {
			return ""
		}
		mediaType := normalizeMediaType(toStr(p["media_type"]))
		success := toBoolDefault(p["success"], true)
		return "transfer|" + ident + "|" + mediaType + "|" + payloadSeasonKey(p) + "|" + strconv.FormatBool(success)
	case pluginsdk.EventMediaScraped:
		ident := mediaIdentityKey(p)
		if ident == "" {
			return ""
		}
		mediaType := normalizeMediaType(toStr(p["media_type"]))
		return "scraped|" + ident + "|" + mediaType + "|" + payloadSeasonKey(p)
	}
	return ""
}

func payloadSeasonKey(p map[string]any) string {
	if s := toIntPtr(p["season"]); s != nil {
		return "s" + strconv.Itoa(*s)
	}
	return ""
}

// joinUniqueStrings 去重并去掉空白项，保留首次出现顺序。
func joinUniqueStrings(items []string, sep string) string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, it := range items {
		v := strings.TrimSpace(it)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return strings.Join(out, sep)
}

// joinCappedFiles 去重后按行连接；超过 max 条时截断并追加「… 等 N 个文件」。
func joinCappedFiles(items []string, max int) string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, it := range items {
		v := strings.TrimSpace(it)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return ""
	}
	if max > 0 && len(out) > max {
		return strings.Join(out[:max], "\n") + fmt.Sprintf("\n… 等 %d 个文件", len(out))
	}
	return strings.Join(out, "\n")
}

// mergedEpisodes 汇总一组事件里的季集号（批内同一媒体，季号由分组键保证一致）。
func mergedEpisodes(payloads []map[string]any) []int {
	eps := make([]int, 0, len(payloads))
	for _, p := range payloads {
		eps = append(eps, toIntSlice(p["episodes"])...)
		if ep := toIntPtr(p["episode"]); ep != nil {
			eps = append(eps, *ep)
		}
	}
	return sortUniqueInts(eps)
}

func firstSeason(payloads []map[string]any) *int {
	for _, p := range payloads {
		if s := toIntPtr(p["season"]); s != nil {
			return s
		}
	}
	return nil
}

func firstNonEmptyField(payloads []map[string]any, key string) string {
	for _, p := range payloads {
		if s := strings.TrimSpace(toStr(p[key])); s != "" {
			return s
		}
	}
	return ""
}

func payloadsTMDBID(payloads []map[string]any) int {
	for _, p := range payloads {
		src := firstString(p, "media_source")
		id := firstString(p, "media_id", "mediaid")
		if n := tmdbIDFromMediaIdentity(int(toInt64(p["tmdb_id"])), src, id); n > 0 {
			return n
		}
	}
	return 0
}

// mergedTransferNotice 把同一组（同媒体 + 同季 + 同结果）的整理入库事件合并为一张卡片。
// 单条事件不走这里，保证单事件卡片字段与历史行为完全一致。
func mergedTransferNotice(payloads []map[string]any) eventNotice {
	title := firstNonEmptyField(payloads, "title")
	year := firstNonEmptyField(payloads, "year")
	mediaType := ""
	for _, p := range payloads {
		if mt := normalizeMediaType(toStr(p["media_type"])); mt != "" {
			mediaType = mt
			break
		}
	}
	mediaSource := firstNonEmptyField(payloads, "media_source")
	mediaID := firstNonEmptyField(payloads, "media_id")
	if mediaID == "" {
		mediaID = firstNonEmptyField(payloads, "mediaid")
	}
	tmdbID := payloadsTMDBID(payloads)
	season := firstSeason(payloads)
	episodes := mergedEpisodes(payloads)
	episodeGroup := firstNonEmptyField(payloads, "episode_group")
	success := toBoolDefault(payloads[0]["success"], true)

	storages := make([]string, 0, len(payloads))
	destPaths := make([]string, 0, len(payloads))
	cloudPaths := make([]string, 0, len(payloads))
	strmPaths := make([]string, 0, len(payloads))
	for _, p := range payloads {
		storages = append(storages, toStr(p["dest_storage"]))
		destPaths = append(destPaths, toStr(p["dest_path"]))
		cloudPaths = append(cloudPaths, toStr(p["cloud_path"]))
		strmPaths = append(strmPaths, toStr(p["strm_path"]))
	}

	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(title, year))
	addField(&pairs, "季集", formatTransferEpisode(mediaType, season, nil, episodes))
	addField(&pairs, "剧集组", episodeGroup)
	if mediaSource != "" && mediaID != "" {
		if src := strings.ToLower(strings.TrimSpace(mediaSource)); src != "tmdb" && src != "themoviedb" {
			addField(&pairs, "媒体标识", mediaSource+":"+mediaID)
		}
	}
	n := len(payloads)
	if success {
		addField(&pairs, "状态", fmt.Sprintf("入库成功（%d 个文件）", n))
	} else {
		addField(&pairs, "状态", fmt.Sprintf("入库失败（%d 个文件）", n))
	}
	addField(&pairs, "存储", joinUniqueStrings(storages, "、"))
	addField(&pairs, "入库路径", joinCappedFiles(destPaths, maxAggregatePaths))
	addField(&pairs, "云端路径", joinCappedFiles(cloudPaths, maxAggregatePaths))
	addField(&pairs, "STRM", joinCappedFiles(strmPaths, maxAggregatePaths))

	cardTitle := "整理入库完成"
	if !success {
		cardTitle = "整理入库异常"
	}
	return eventNotice{
		Title: cardTitle, Category: "整理入库", Pairs: pairs,
		TMDBID: tmdbID, MediaType: mediaType, Link: tmdbLink(mediaType, tmdbID),
	}
}

// mergedScrapedNotice 把同一组（同媒体 + 同季）的媒体刮削事件合并为一张卡片。
func mergedScrapedNotice(payloads []map[string]any) eventNotice {
	title := firstNonEmptyField(payloads, "title")
	year := firstNonEmptyField(payloads, "year")
	mediaType := ""
	for _, p := range payloads {
		if mt := normalizeMediaType(toStr(p["media_type"])); mt != "" {
			mediaType = mt
			break
		}
	}
	tmdbID := payloadsTMDBID(payloads)
	season := firstSeason(payloads)
	episodes := mergedEpisodes(payloads)
	targetPaths := make([]string, 0, len(payloads))
	for _, p := range payloads {
		targetPaths = append(targetPaths, toStr(p["target_path"]))
	}

	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(title, year))
	// 复用整理入库的季集格式化：多集合并为 S01E01-E04，缺集号时退化为 S01（与单事件一致）。
	addField(&pairs, "季集", formatTransferEpisode("tv", season, nil, episodes))
	addField(&pairs, "目标路径", joinCappedFiles(targetPaths, maxAggregatePaths))
	if len(pairs) == 0 {
		return eventNotice{}
	}
	return eventNotice{
		Title: "媒体刮削完成", Category: "媒体服务器", Pairs: pairs,
		TMDBID: tmdbID, MediaType: mediaType, Link: tmdbLink(mediaType, tmdbID),
	}
}
