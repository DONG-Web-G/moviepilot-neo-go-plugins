package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 本文件实现两类事件抑制能力，解决宿主按「单文件」广播 transfer.complete / media.scraped
// 导致一次多集入库产生大量重复卡片的问题（4 集入库原为 4+4+1=9 条）：
//  1. 事件去重（dedup_enabled / dedup_window）：窗口内相同事件只推送一次，抑制宿主重投与重复整理；
//  2. 同批合并（aggregate_enabled）：订阅命中/添加下载按 aggregate_window（默认 60 秒）等待合并，
//     整理入库/媒体刮削按 organize_window（默认 300 秒）从首条事件起等待合并，
//     把陆续到达的多个事件按媒体合并成一张卡片（同一部剧多集合并为「S01E01-E04」「入库成功（N 个文件）」）；
//  3. 宿主补发的重复「🎬 入库完成」批次通知，在最近已收到整理入库事件/卡片时被抑制（15 分钟窗口）。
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
	case pluginsdk.EventSubscribeMatched:
		parts = []string{
			ev.Type,
			toStr(p["subscribe_id"]),
			toStr(p["title"]),
			toStr(p["torrent_title"]),
			toStr(p["site"]),
			payloadEpisodesKey(p),
		}
	case pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete:
		parts = []string{
			ev.Type,
			toStr(p["subscribe_id"]),
			toStr(p["name"]),
			toStr(p["state"]),
			payloadEpisodesKey(p),
		}
	case pluginsdk.EventDownloadAdded:
		hash := toStr(p["download_hash"])
		parts = []string{ev.Type, hash, toStr(p["title"]), toStr(p["title_year"]), toStr(p["save_path"])}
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
	// download.added / subscribe 生命周期 DTO 的 TMDB 字段名为 tmdbid，其余业务事件为 tmdb_id。
	if tmdb := tmdbIDFromMediaIdentity(int(toInt64(firstAny(p, "tmdb_id", "tmdbid"))), src, id); tmdb > 0 {
		return "tmdb:" + strconv.Itoa(tmdb)
	}
	if src != "" && id != "" {
		return src + ":" + id
	}
	title := strings.TrimSpace(toStr(p["title"]))
	if title == "" {
		title = strings.TrimSpace(toStr(p["name"]))
	}
	year := strings.TrimSpace(toStr(p["year"]))
	if titleYear := strings.TrimSpace(toStr(p["title_year"])); titleYear != "" {
		clean, parsedYear := splitTitleYear(titleYear)
		// #562 title_is_fallback=true 时 title 是回退资源名，分组身份必须取 title_year 的干净片名，
		// 否则无 TMDB ID 时 download.added 与 subscribe.matched 会被拆成两组。
		if title == "" || toBoolDefault(p["title_is_fallback"], false) {
			if clean != "" {
				title = clean
			}
		}
		if year == "" {
			year = parsedYear
		}
	}
	if clean, parsedYear := splitTitleYear(title); parsedYear != "" {
		title = clean
		if year == "" {
			year = parsedYear
		}
	}
	if title != "" {
		return "title:" + title + "|" + year
	}
	return ""
}

// splitTitleYear 从「片名 (2026)」/「片名（2026）」形式的展示标题里拆出片名与年份；
// 不符合该格式时原样返回标题，年份为空。
func splitTitleYear(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	open := strings.LastIndexAny(s, "(（")
	close := strings.LastIndexAny(s, ")）")
	if open <= 0 || close <= open {
		return s, ""
	}
	year := strings.TrimSpace(s[open+1 : close])
	if len(year) != 4 {
		return s, ""
	}
	for i := 0; i < len(year); i++ {
		if year[i] < '0' || year[i] > '9' {
			return s, ""
		}
	}
	return strings.TrimSpace(s[:open]), year
}

// seasonFromToken 从「S01E05」「S01E01-E05」「S01」等文本中解析季号。
func seasonFromToken(s string) *int {
	s = strings.TrimSpace(s)
	if len(s) < 2 || (s[0] != 'S' && s[0] != 's') {
		return nil
	}
	n, digits := 0, 0
	for i := 1; i < len(s) && digits < 4; i++ {
		c := s[i]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
		digits++
	}
	if digits == 0 {
		return nil
	}
	return &n
}

// episodeRangeRe 匹配「E05」「E01-E05」「E01~E05」形式的集号/集号范围。
var episodeRangeRe = regexp.MustCompile(`(?i)E(\d{1,3})(?:\s*[-~]\s*E?(\d{1,3}))?`)

// payloadSeason 返回事件的季号：优先 season 字段，其次从 season_episode / season_fmt 解析。
func payloadSeason(p map[string]any) *int {
	if s := toIntPtr(p["season"]); s != nil {
		return s
	}
	for _, key := range []string{"season_episode", "season_fmt"} {
		if s := seasonFromToken(toStr(p[key])); s != nil {
			return s
		}
	}
	return nil
}

// payloadEpisodeNumbers 返回事件携带的集号：
// 整理/刮削读取 episodes/episode；订阅命中与下载读取 season_episode / download_episodes 文本。
func payloadEpisodeNumbers(p map[string]any) []int {
	eps := append([]int(nil), toIntSlice(p["episodes"])...)
	if ep := toIntPtr(p["episode"]); ep != nil {
		eps = append(eps, *ep)
	}
	for _, key := range []string{"season_episode", "download_episodes"} {
		text := strings.TrimSpace(toStr(p[key]))
		if text == "" {
			continue
		}
		for _, m := range episodeRangeRe.FindAllStringSubmatch(text, -1) {
			start, err := strconv.Atoi(m[1])
			if err != nil || start <= 0 {
				continue
			}
			end := start
			if m[2] != "" {
				if v, err := strconv.Atoi(m[2]); err == nil && v >= start && v-start <= 200 {
					end = v
				}
			}
			for e := start; e <= end; e++ {
				eps = append(eps, e)
			}
		}
	}
	return sortUniqueInts(eps)
}

// payloadEpisodesKey 返回季集身份的规范串（形如 s1e2 或 s1e2-3）。
func payloadEpisodesKey(p map[string]any) string {
	season := ""
	if s := payloadSeason(p); s != nil {
		season = "s" + strconv.Itoa(*s)
	}
	eps := payloadEpisodeNumbers(p)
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

// aggregatableEvent 判断事件是否参与同批合并：
//   - 整理入库 / 媒体刮削：宿主按单文件广播，一次多集入库/刮削会逐文件成串；
//   - 订阅命中 / 添加下载：一次订阅命中会按集成对产生 subscribe.matched + download.added，
//     5 集会连发 10 条，需要合并。
func aggregatableEvent(cfg Config, ev pluginsdk.PluginEvent) bool {
	if !cfg.AggregateEnabled || ev.Payload == nil {
		return false
	}
	switch ev.Type {
	case pluginsdk.EventTransferComplete, pluginsdk.EventMediaScraped,
		pluginsdk.EventSubscribeMatched, pluginsdk.EventDownloadAdded:
		return true
	}
	return false
}

// delayedOrganizeEvent 判断是否为需要按 organize_window 长窗口等待合并的整理事件：
// 整理入库成功与媒体刮削；整理入库失败仍走快速窗口立即通知。
func delayedOrganizeEvent(ev pluginsdk.PluginEvent) bool {
	if ev.Payload == nil {
		return false
	}
	switch ev.Type {
	case pluginsdk.EventMediaScraped:
		return true
	case pluginsdk.EventTransferComplete:
		return toBoolDefault(ev.Payload["success"], true)
	}
	return false
}

// eventAggregateGroupKey 返回事件的分组键；空串表示不合并、按单条事件处理。
// 同一媒体（同标题/身份 + 季 + 成败）的多个文件归为一组，组内追加剧集并去重路径。
// 整理入库与媒体刮削属于不同事件类型，各自独立成组（不跨类型合并）。
// 订阅命中与添加下载共用同一个分组键（同媒体 + 同季），因此成对事件会合并为一张卡片。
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
	case pluginsdk.EventSubscribeMatched, pluginsdk.EventDownloadAdded:
		ident := mediaIdentityKey(p)
		if ident == "" {
			return ""
		}
		season := ""
		if s := payloadSeason(p); s != nil {
			season = "s" + strconv.Itoa(*s)
		}
		// download.added 的 DTO 不含 media_type，故分组键不纳入媒体类型，避免与 subscribe.matched 拆组。
		return "sub|" + ident + "|" + season
	}
	return ""
}

func payloadSeasonKey(p map[string]any) string {
	if s := payloadSeason(p); s != nil {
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
	return joinCappedItems(items, max, "文件")
}

// joinCappedItems 去重后按行连接；超过 max 条时截断并追加「… 等 N 个<label>」。
func joinCappedItems(items []string, max int, label string) string {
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
		return strings.Join(out[:max], "\n") + fmt.Sprintf("\n… 等 %d 个%s", len(out), label)
	}
	return strings.Join(out, "\n")
}

// mergedEpisodes 汇总一组事件里的季集号（批内同一媒体，季号由分组键保证一致）。
func mergedEpisodes(payloads []map[string]any) []int {
	eps := make([]int, 0, len(payloads))
	for _, p := range payloads {
		eps = append(eps, payloadEpisodeNumbers(p)...)
	}
	return sortUniqueInts(eps)
}

func firstSeason(payloads []map[string]any) *int {
	for _, p := range payloads {
		if s := payloadSeason(p); s != nil {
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
		id := firstString(p, "media_id")
		if n := tmdbIDFromMediaIdentity(int(toInt64(firstAny(p, "tmdb_id", "tmdbid"))), src, id); n > 0 {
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
	mediaSource := firstNonEmptyField(payloads, "media_source")
	mediaID := firstNonEmptyField(payloads, "media_id")
	if mediaID == "" {
		mediaID = firstNonEmptyField(payloads, "mediaid")
	}
	targetPaths := make([]string, 0, len(payloads))
	for _, p := range payloads {
		targetPaths = append(targetPaths, toStr(p["target_path"]))
	}

	pairs := [][2]string{}
	addField(&pairs, "媒体", joinTitleYear(title, year))
	// 多集合并为 S01E01-E04，缺集号时退化为 S01；电影不展示零值 S00。
	seasonEpisode := ""
	if mediaType != "movie" {
		seasonEpisode = formatTransferEpisode("tv", season, nil, episodes)
		if seasonEpisode == "" {
			seasonEpisode = formatEpisode(season, nil)
		}
	}
	addField(&pairs, "季集", seasonEpisode)
	if mediaSource != "" && mediaID != "" {
		if src := strings.ToLower(strings.TrimSpace(mediaSource)); src != "tmdb" && src != "themoviedb" {
			addField(&pairs, "媒体标识", mediaSource+":"+mediaID)
		}
	}
	addField(&pairs, "目标路径", joinCappedFiles(targetPaths, maxAggregatePaths))
	if len(pairs) == 0 {
		return eventNotice{}
	}
	return eventNotice{
		Title: "媒体刮削完成", Category: "媒体服务器", Pairs: pairs,
		TMDBID: tmdbID, MediaType: mediaType, Link: tmdbLink(mediaType, tmdbID),
	}
}

// recentKeys 记录最近已发送通知的标题键（带时间戳），用于抑制宿主随后补发的重复批次通知。
type recentKeys struct {
	mu    sync.Mutex
	items map[string]time.Time
}

func newRecentKeys() *recentKeys {
	return &recentKeys{items: map[string]time.Time{}}
}

// add 记录 key 的最新时间并清理过期项。
func (r *recentKeys) add(key string, now time.Time, window time.Duration) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items == nil {
		r.items = map[string]time.Time{}
	}
	for k, t := range r.items {
		if now.Sub(t) >= window {
			delete(r.items, k)
		}
	}
	r.items[key] = now
}

// has 判断 key 是否在窗口内记录过。
func (r *recentKeys) has(key string, now time.Time, window time.Duration) bool {
	if r == nil || key == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.items[key]
	return ok && now.Sub(t) < window
}

// remove 删除指定 key（用于待发送登记的确认/撤销）。
func (r *recentKeys) remove(key string) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, key)
}

// recentOrganizeWindow 宿主补发的入库批次通知最多滞后数分钟（等字幕/重检），保留 15 分钟抑制窗口。
const recentOrganizeWindow = 15 * time.Minute

// organizeTitleKey 生成「媒体标题|年份」规范键，用于匹配入库卡片与宿主批次通知。
func organizeTitleKey(title, year string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	y := strings.TrimSpace(year)
	if t == "" && y == "" {
		return ""
	}
	return t + "|" + y
}

// hostNoticeTitleKey 从宿主入库批次通知标题（「🎬 入库完成：标题 (2026)」）解析媒体键。
func hostNoticeTitleKey(title string) string {
	s := strings.TrimSpace(title)
	for _, prefix := range []string{"🎬 入库完成：", "🎬 入库完成:", "🎬入库完成：", "🎬入库完成:", "入库完成：", "入库完成:"} {
		if strings.HasPrefix(s, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(s, prefix))
			t, y := splitTitleYear(rest)
			return organizeTitleKey(t, y)
		}
	}
	return ""
}

// mergedSubscriptionNotice 把同媒体同季的订阅命中（subscribe.matched）与添加下载（download.added）
// 事件合并为一张卡片。一次订阅推送 N 集会成对产生 N 条命中 + N 条下载（共 2N 条），合并后只发 1 张：
// 两类都有 →「订阅命中并推送下载」；只有命中 →「订阅命中」；只有下载 →「已添加下载任务」。
func mergedSubscriptionNotice(events []pluginsdk.PluginEvent) eventNotice {
	var matched, downloads []map[string]any
	for _, ev := range events {
		if ev.Payload == nil {
			continue
		}
		switch ev.Type {
		case pluginsdk.EventSubscribeMatched:
			matched = append(matched, ev.Payload)
		case pluginsdk.EventDownloadAdded:
			downloads = append(downloads, ev.Payload)
		}
	}
	if len(matched) == 0 && len(downloads) == 0 {
		return eventNotice{}
	}
	all := make([]map[string]any, 0, len(matched)+len(downloads))
	all = append(all, matched...)
	all = append(all, downloads...)

	// 标题/年份：订阅命中优先；download.added DTO 没有独立 year 字段，从 title_year 拆出。
	title := firstNonEmptyField(matched, "title")
	if title == "" {
		title = firstNonEmptyField(downloads, "title")
	}
	year := firstNonEmptyField(matched, "year")
	if title == "" || year == "" {
		for _, p := range all {
			if ty := strings.TrimSpace(toStr(p["title_year"])); ty != "" {
				clean, y := splitTitleYear(ty)
				if title == "" || (len(matched) == 0 && toBoolDefault(p["title_is_fallback"], false)) {
					title = clean
				}
				if year == "" {
					year = y
				}
			}
		}
	}
	if clean, y := splitTitleYear(title); y != "" {
		if year == "" {
			year = y
		}
		title = clean
	}
	displayTitle := joinTitleYear(title, year)

	mediaType := ""
	for _, p := range all {
		if mt := normalizeMediaType(firstString(p, "media_type", "type")); mt != "" {
			mediaType = mt
			break
		}
	}
	var season *int
	for _, p := range all {
		if s := payloadSeason(p); s != nil {
			season = s
			break
		}
	}
	// 集号同时汇总命中与下载事件：仅命中或下载侧缺集号时也不丢季集范围。
	episodes := make([]int, 0, len(all))
	for _, p := range all {
		episodes = append(episodes, payloadEpisodeNumbers(p)...)
	}
	episodes = sortUniqueInts(episodes)

	pairs := [][2]string{}
	if len(matched) > 0 {
		addField(&pairs, "订阅", displayTitle)
	} else {
		addField(&pairs, "任务", displayTitle)
	}
	if mediaType != "movie" {
		if len(episodes) > 0 {
			addField(&pairs, "季集", formatTransferEpisode("tv", season, nil, episodes))
		} else if season != nil {
			addField(&pairs, "季集", formatEpisode(season, nil))
		}
	}
	switch {
	case len(matched) > 0 && len(downloads) > 0:
		addField(&pairs, "状态", fmt.Sprintf("订阅命中 %d 个种子，已推送 %d 个下载任务", len(matched), len(downloads)))
	case len(matched) > 0:
		addField(&pairs, "状态", fmt.Sprintf("订阅命中 %d 个种子", len(matched)))
	default:
		addField(&pairs, "状态", fmt.Sprintf("已添加 %d 个下载任务", len(downloads)))
	}
	if len(matched) == 0 {
		addField(&pairs, "媒体类型", mediaTypeLabel(mediaType))
	}

	sites := make([]string, 0, len(all))
	for _, p := range all {
		sites = append(sites, firstString(p, "site_name", "site"))
	}
	addField(&pairs, "站点", joinUniqueStrings(sites, "、"))

	if len(downloads) > 0 {
		downloaders := make([]string, 0, len(downloads))
		savePaths := make([]string, 0, len(downloads))
		var totalSize int64
		for _, p := range downloads {
			downloaders = append(downloaders, firstString(p, "downloader"))
			savePaths = append(savePaths, toStr(p["save_path"]))
			totalSize += toInt64(p["size"])
		}
		addField(&pairs, "下载器", joinUniqueStrings(downloaders, "、"))
		addField(&pairs, "大小", formatBytes(totalSize))
		addField(&pairs, "保存路径", joinCappedFiles(savePaths, maxAggregatePaths))
	}

	// 种子列表：下载事件的 torrent_title 优先，去重后最多展示 4 条。
	torrents := make([]string, 0, len(downloads)+len(matched))
	for _, p := range downloads {
		torrents = append(torrents, toStr(p["torrent_title"]))
	}
	for _, p := range matched {
		torrents = append(torrents, toStr(p["torrent_title"]))
	}
	addField(&pairs, "种子", joinCappedItems(torrents, maxAggregatePaths, "种子"))

	subIDs := make([]string, 0, len(all))
	seenSub := map[int64]bool{}
	for _, p := range all {
		if id := toInt64(p["subscribe_id"]); id > 0 && !seenSub[id] {
			seenSub[id] = true
			subIDs = append(subIDs, strconv.FormatInt(id, 10))
		}
	}
	if len(subIDs) > 0 {
		addField(&pairs, "订阅 ID", strings.Join(subIDs, "、"))
	}

	cardTitle, category := "已添加下载任务", "资源下载"
	switch {
	case len(matched) > 0 && len(downloads) > 0:
		cardTitle, category = "订阅命中并推送下载", "订阅"
	case len(matched) > 0:
		cardTitle, category = "订阅命中", "订阅"
	}
	tmdbID := payloadsTMDBID(all)
	return eventNotice{
		Title: cardTitle, Category: category, Pairs: pairs,
		TMDBID: tmdbID, MediaType: mediaType, Link: tmdbLink(mediaType, tmdbID),
	}
}
