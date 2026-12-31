package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	transferHistoryPageSize = 200
	// transferHistoryMaxPages 限制单轮整理历史扫描页数（200*25=5000 条），避免历史超大时无限翻页。
	// 宿主整理历史接口支持单组 media_source/media_id 过滤，但本插件需同时按原始外部身份与换算 TMDB 身份多键匹配，
	// 因此分页拉取成功记录后客户端多键过滤；同时用 transferHistoryMaxPages 限制单轮扫描页数上限。
	transferHistoryMaxPages = 25
	maxSeasonRangeSpan      = 50
)

var reSeasonRange = regexp.MustCompile(`(?i)^S(\d{1,3})(?:\s*-\s*S?(\d{1,3}))?$`)

// parseSeasonRange 展开整理历史的季范围文本（S01 / S01-S03 / S01-3），最多展开 50 季。
func parseSeasonRange(raw string) []int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	m := reSeasonRange.FindStringSubmatch(s)
	if len(m) != 3 {
		return nil
	}
	begin, err := strconv.Atoi(m[1])
	if err != nil {
		return nil
	}
	end := begin
	if strings.TrimSpace(m[2]) != "" {
		if v, err := strconv.Atoi(m[2]); err == nil {
			end = v
		}
	}
	if end < begin || end-begin+1 > maxSeasonRangeSpan {
		return nil
	}
	out := make([]int, 0, end-begin+1)
	for s := begin; s <= end; s++ {
		out = append(out, s)
	}
	return out
}

func normalizeMediaSourceKey(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tmdb", "themoviedb", "tmdb_id", "themoviedb_id":
		return "tmdb"
	case "imdb", "imdb_id", "imdbid":
		return "imdb"
	case "tvdb", "tvdb_id", "tvdbid":
		return "tvdb"
	case "douban", "douban_id", "doubanid":
		return "douban"
	case "bangumi", "bangumi_id", "bangumiid":
		return "bangumi"
	case "anilist", "anilist_id", "anilistid":
		return "anilist"
	}
	return ""
}

func historyIdentityKey(src, id string) string {
	s := normalizeMediaSourceKey(src)
	id = strings.ToLower(strings.TrimSpace(id))
	if s == "" || id == "" {
		return ""
	}
	return s + ":" + id
}

// lookupTMDBConverted 把 NFO/历史中的非 TMDB 身份转换为 TMDB ID（带缓存）：
// 成功结果与“确认未命中”（候选为空）写入缓存；调用/网络等瞬时错误不写负缓存，
// 保证后续目标与后续轮次仍可重试转换，不因一次抖动永久降级为路径识别。
func (p *Plugin) lookupTMDBConverted(ctx context.Context, src, mediaID, mtype string, season *int) int {
	s := normalizeMediaSourceKey(src)
	id := strings.TrimSpace(mediaID)
	if s == "" || id == "" {
		return 0
	}
	if s == "tmdb" {
		if n, err := strconv.Atoi(id); err == nil && n > 0 {
			return n
		}
		return 0
	}
	key := s + ":" + strings.ToLower(id) + ":" + mtype
	if season != nil {
		key += fmt.Sprintf(":s%d", *season)
	}
	p.convMu.Lock()
	if p.convCache != nil {
		if v, ok := p.convCache[key]; ok {
			p.convMu.Unlock()
			return v
		}
	}
	p.convMu.Unlock()

	h := p.currentHost()
	if h == nil {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	req := pluginsdk.MediaIdentityConvertRequest{Source: s, MediaID: id, Type: mtype}
	if season != nil {
		se := *season
		req.Season = &se
	}
	cand, err := h.ConvertMediaIdentity(cctx, req)
	cancel()
	if err != nil {
		return 0
	}
	tmdb := 0
	if cand != nil && cand.TMDBID > 0 {
		tmdb = cand.TMDBID
	}
	p.convMu.Lock()
	if p.convCache == nil {
		p.convCache = map[string]int{}
	}
	p.convCache[key] = tmdb
	p.convMu.Unlock()
	return tmdb
}

// applyEpisodeGroups 从宿主整理历史读取该剧各季入库时使用的 TMDB 剧集组，并按目标季号写入 EpisodeGroup。
func (p *Plugin) applyEpisodeGroups(ctx context.Context, items []ScrapeItem) []ScrapeItem {
	if len(items) == 0 {
		return items
	}

	candidates := make([][]string, len(items))
	need := false
	for i := range items {
		if items[i].Type != "电视剧" {
			continue
		}
		base := historyIdentityKey(items[i].MediaSource, items[i].MediaID)
		if base == "" {
			continue
		}
		keys := []string{base}
		if s := normalizeMediaSourceKey(items[i].MediaSource); s != "tmdb" {
			if tmdb := p.lookupTMDBConverted(ctx, s, items[i].MediaID, items[i].Type, items[i].Season); tmdb > 0 {
				keys = append(keys, fmt.Sprintf("tmdb:%d", tmdb))
			}
		}
		candidates[i] = keys
		need = true
	}
	if !need {
		return items
	}

	entries, truncated, err := p.loadTransferHistoryForGroups(ctx)
	if err != nil {
		pluginsdk.LogWarn("LibraryScraper 读取整理历史失败，跳过季级剧集组沿用", map[string]any{"error": err.Error()})
		return items
	}
	if truncated {
		pluginsdk.LogWarn("LibraryScraper 整理历史超过单轮扫描上限，较早记录的剧集组可能未沿用", map[string]any{
			"pages": transferHistoryMaxPages, "page_size": transferHistoryPageSize,
		})
	}

	// 同一季可能有多条记录：按整理时间（date）倒序、相同 date 按 id 倒序，取最近一次带剧集组的记录。
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Date != entries[j].Date {
			return entries[i].Date > entries[j].Date
		}
		return entries[i].ID > entries[j].ID
	})
	groups := map[string]map[int]string{}
	for _, e := range entries {
		if !e.Status {
			continue
		}
		eg := strings.TrimSpace(e.EpisodeGroup)
		if eg == "" {
			continue
		}
		seasons := parseSeasonRange(e.Season)
		if len(seasons) == 0 {
			continue
		}
		var keys []string
		if k := historyIdentityKey(e.MediaSource, e.MediaID); k != "" {
			keys = append(keys, k)
		}
		if e.TMDBID > 0 {
			keys = append(keys, fmt.Sprintf("tmdb:%d", e.TMDBID))
		}
		for _, k := range keys {
			m := groups[k]
			if m == nil {
				m = map[int]string{}
				groups[k] = m
			}
			for _, season := range seasons {
				if _, exists := m[season]; !exists {
					m[season] = eg
				}
			}
		}
	}

	applied := 0
	for i := range items {
		it := &items[i]
		if it.Type != "电视剧" || it.Season == nil || len(candidates[i]) == 0 {
			continue
		}
		season := *it.Season
		for _, k := range candidates[i] {
			m := groups[k]
			if len(m) == 0 {
				continue
			}
			if g := strings.TrimSpace(m[season]); g != "" {
				it.EpisodeGroup = g
				applied++
				break
			}
		}
	}
	if applied > 0 {
		pluginsdk.LogInfo("LibraryScraper 已沿用整理历史中的季级剧集组", map[string]any{"items": applied})
	}
	return items
}

// loadTransferHistoryForGroups 分页读取成功的整理历史（status=true），返回是否因页数上限截断。
func (p *Plugin) loadTransferHistoryForGroups(ctx context.Context) ([]pluginsdk.TransferHistoryEntry, bool, error) {
	h := p.currentHost()
	if h == nil {
		return nil, false, fmt.Errorf("宿主未连接")
	}
	statusTrue := true
	var all []pluginsdk.TransferHistoryEntry
	var prevFirstID, prevLastID int64
	for page := 1; page <= transferHistoryMaxPages; page++ {
		req := pluginsdk.ListTransferHistoryRequest{
			Page:   page,
			Count:  transferHistoryPageSize,
			Status: &statusTrue,
		}
		res, err := h.ListTransferHistory(ctx, req)
		if err != nil {
			return nil, false, err
		}
		if res == nil || len(res.Items) == 0 {
			return all, false, nil
		}
		// 防御分页参数异常：连续两页首尾 ID 完全一致时停止翻页，避免死循环重复拉取同一页。
		firstID, lastID := res.Items[0].ID, res.Items[len(res.Items)-1].ID
		if page > 1 && prevFirstID != 0 && firstID == prevFirstID && lastID == prevLastID {
			return all, false, nil
		}
		prevFirstID, prevLastID = firstID, lastID
		all = append(all, res.Items...)
		if !res.HasMore || len(res.Items) < transferHistoryPageSize {
			return all, false, nil
		}
		if page == transferHistoryMaxPages {
			return all, true, nil
		}
	}
	return all, false, nil
}
