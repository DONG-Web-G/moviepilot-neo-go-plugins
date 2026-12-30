package main

import (
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- Neo v1.0.15 宿主能力桥 DTO 映射 ----------------
// v1.0.15 在 HostClient 上开放了受控订阅 CRUD/更新、强制搜索、同源决策/证据、历史分页、
// 整理历史删除、最近搜索候选与默认电视剧配置读取等能力。以下映射保证插件优先走宿主 UDS
// 能力桥（无需本机 REST API Token），并保留旧宿主 REST 回退路径。

func anyToBoolPtr(v any) *bool {
	if v == nil {
		return nil
	}
	b := boolFromAny(v)
	return &b
}

func anyToStringSlice(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...), true
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s := anyToString(it); s != "" {
				out = append(out, s)
			}
		}
		return out, true
	case string:
		return SplitCSVCompat(x), true
	default:
		return nil, false
	}
}

func anyToInt64Slice(v any) ([]int64, bool) {
	switch x := v.(type) {
	case []int64:
		return append([]int64(nil), x...), true
	case []int:
		out := make([]int64, 0, len(x))
		for _, it := range x {
			out = append(out, int64(it))
		}
		return out, true
	case []any:
		out := make([]int64, 0, len(x))
		for _, it := range x {
			if it == nil {
				continue
			}
			if n := toInt64Any(it); n != 0 || anyToString(it) == "0" {
				out = append(out, n)
			}
		}
		return out, true
	case []float64:
		out := make([]int64, 0, len(x))
		for _, it := range x {
			out = append(out, int64(it))
		}
		return out, true
	default:
		return nil, false
	}
}

// SplitCSVCompat 解析逗号/中文逗号/分号/换行分隔的字符串列表（与插件配置语义一致）。
func SplitCSVCompat(raw string) []string {
	var out []string
	repl := strings.NewReplacer("\r\n", ",", "\n", ",", "，", ",", ";", ",")
	for _, seg := range strings.Split(repl.Replace(raw), ",") {
		if s := strings.TrimSpace(seg); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func subscribeRecordFromHostItem(it pluginsdk.SubscribeItem) *SubscribeRecord {
	rec := &SubscribeRecord{
		ID:                           it.ID,
		Name:                         it.Name,
		Year:                         it.Year,
		Type:                         it.Type,
		Keyword:                      it.Keyword,
		TMDBID:                       it.TMDBID,
		IMDBID:                       it.IMDBID,
		DoubanID:                     it.DoubanID,
		BangumiID:                    it.BangumiID,
		MediaSource:                  it.MediaSource,
		MediaID:                      it.MediaID,
		Poster:                       it.Poster,
		Vote:                         it.Vote,
		State:                        it.State,
		ManualTotalEpisode:           it.ManualTotalEpisode,
		Sites:                        append([]int64(nil), it.Sites...),
		Downloader:                   it.Downloader,
		SavePath:                     it.SavePath,
		TargetStorage:                it.TargetStorage,
		Filter:                       it.Filter,
		FilterGroups:                 append([]string(nil), it.FilterGroups...),
		Include:                      it.Include,
		Exclude:                      it.Exclude,
		Quality:                      it.Quality,
		Resolution:                   it.Resolution,
		Effect:                       it.Effect,
		ReleaseGroup:                 it.ReleaseGroup,
		EpisodeOffset:                it.EpisodeOffset,
		UpgradeMinDelta:              it.UpgradeMinDelta,
		SkipLibraryCheck:             it.SkipLibraryCheck,
		IncludeVariants:              it.IncludeVariants,
		IncludeVariantTypes:          append([]string(nil), it.IncludeVariantTypes...),
		VersionMode:                  it.VersionMode,
		CustomWords:                  it.CustomWords,
		BestVersion:                  it.BestVersion,
		BestVersionFull:              it.BestVersionFull,
		BestVersionSatisfied:         it.BestVersionSatisfied,
		BestVersionSatisfiedEpisodes: append([]int(nil), it.BestVersionSatisfiedEpisodes...),
		HoldForBestVersion:           it.HoldForBestVersion,
		ReplaceOldOnUpgrade:          it.ReplaceOldOnUpgrade,
		SearchIMDBID:                 it.SearchIMDBID,
		MediaCategory:                it.MediaCategory,
		UserNote:                     it.UserNote,
		CompletedEpisodes:            append([]int(nil), it.CompletedEpisodes...),
		Username:                     it.Username,
		Date:                         it.Date,
		LastUpdate:                   it.LastUpdate,
	}
	if strings.TrimSpace(it.EpisodeGroup) != "" {
		eg := strings.TrimSpace(it.EpisodeGroup)
		rec.EpisodeGroup = &eg
	}
	if it.Season != nil {
		v := *it.Season
		// Neo v1.0.15 SubscribeItem 未暴露 explicit_season_zero：DB 默认 season=0 实际语义为 S1
		// （宿主内部 subscribeSeasonKey 对非显式 0 按 1 处理）；按 S1 归一，避免把常规剧集误当 S00 特典处理。
		if normalizeMediaType(it.Type) == MediaTypeTV && v == 0 {
			v = 1
		}
		rec.Season = &v
	}
	if it.TotalEpisode != nil {
		rec.TotalEpisode = *it.TotalEpisode
	}
	if it.StartEpisode != nil {
		rec.StartEpisode = *it.StartEpisode
	}
	if it.LackEpisode != nil {
		rec.LackEpisode = *it.LackEpisode
	}
	if it.BestVersionTimeoutDays != nil {
		d := *it.BestVersionTimeoutDays
		rec.BestVersionTimeoutDays = &d
	}
	return rec
}

// updateSubscribeRequestFromPatch 将内部 map patch 映射为宿主受控 UpdateSubscribeRequest。
// 返回支持的字段数与被宿主白名单禁止（需走受控 mutation 或旧 REST）的键列表。
func updateSubscribeRequestFromPatch(id int64, patch map[string]any) (pluginsdk.UpdateSubscribeRequest, int, []string) {
	req := pluginsdk.UpdateSubscribeRequest{ID: id}
	supported := 0
	var unsupported []string
	for rawKey, rawVal := range patch {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		// #603 洗版时限三态：nil/省略值 + Set=true 表示清空回继承全局默认；&0 表示不限；&N(>0) 表示天数。
		// 该字段为宿主受控白名单配置字段，绝不能落入 unsupported 触发必失败的本机 REST 回退。
		if key == "best_version_timeout_days" {
			days, ok := bestVersionTimeoutDaysPtr(rawVal)
			if !ok {
				unsupported = append(unsupported, key)
				continue
			}
			req.BestVersionTimeoutDays = days
			req.BestVersionTimeoutDaysSet = true
			supported++
			continue
		}
		if key == "best_version_timeout_days_set" {
			if rawVal == nil {
				unsupported = append(unsupported, key)
				continue
			}
			if boolFromAny(rawVal) {
				req.BestVersionTimeoutDaysSet = true
				supported++
			}
			continue
		}
		if rawVal == nil {
			unsupported = append(unsupported, key)
			continue
		}
		switch key {
		case "name":
			v := anyToString(rawVal)
			req.Name = &v
		case "year":
			v := anyToString(rawVal)
			req.Year = &v
		case "type":
			v := anyToString(rawVal)
			req.Type = &v
		case "keyword":
			v := anyToString(rawVal)
			req.Keyword = &v
		case "tmdbid", "tmdb_id":
			v := int(toInt64Any(rawVal))
			req.TMDBID = &v
		case "imdbid", "imdb_id":
			v := anyToString(rawVal)
			req.IMDBID = &v
		case "doubanid", "douban_id":
			v := anyToString(rawVal)
			req.DoubanID = &v
		case "bangumiid", "bangumi_id":
			v := int(toInt64Any(rawVal))
			req.BangumiID = &v
		case "season":
			v := int(toInt64Any(rawVal))
			req.Season = &v
		case "poster":
			v := anyToString(rawVal)
			req.Poster = &v
		case "backdrop":
			v := anyToString(rawVal)
			req.Backdrop = &v
		case "description":
			v := anyToString(rawVal)
			req.Description = &v
		case "vote":
			f, _ := strconv.ParseFloat(anyToString(rawVal), 64)
			req.Vote = &f
		case "total_episode":
			v := int(toInt64Any(rawVal))
			req.TotalEpisode = &v
		case "start_episode":
			v := int(toInt64Any(rawVal))
			req.StartEpisode = &v
		case "manual_total_episode":
			v := boolFromAny(rawVal)
			req.ManualTotalEpisode = &v
		case "save_path":
			v := anyToString(rawVal)
			req.SavePath = &v
		case "downloader":
			v := anyToString(rawVal)
			req.Downloader = &v
		case "target_storage":
			v := anyToString(rawVal)
			req.TargetStorage = &v
		case "best_version":
			v := boolFromAny(rawVal)
			req.BestVersion = &v
		case "best_version_full":
			v := boolFromAny(rawVal)
			req.BestVersionFull = &v
		case "hold_for_best_version":
			v := boolFromAny(rawVal)
			req.HoldForBestVersion = &v
		case "replace_old_on_upgrade":
			v := boolFromAny(rawVal)
			req.ReplaceOldOnUpgrade = &v
		case "upgrade_min_delta":
			v := int(toInt64Any(rawVal))
			req.UpgradeMinDelta = &v
		case "filter":
			v := anyToString(rawVal)
			req.Filter = &v
		case "filter_groups":
			if arr, ok := anyToStringSlice(rawVal); ok {
				req.FilterGroups = arr
				req.FilterGroupsSet = true
			} else {
				unsupported = append(unsupported, key)
				continue
			}
		case "include":
			v := anyToString(rawVal)
			req.Include = &v
		case "exclude":
			v := anyToString(rawVal)
			req.Exclude = &v
		case "quality":
			v := anyToString(rawVal)
			req.Quality = &v
		case "resolution":
			v := anyToString(rawVal)
			req.Resolution = &v
		case "effect":
			v := anyToString(rawVal)
			req.Effect = &v
		case "release_group":
			v := anyToString(rawVal)
			req.ReleaseGroup = &v
		case "episode_offset":
			v := anyToString(rawVal)
			req.EpisodeOffset = &v
		case "custom_words":
			v := anyToString(rawVal)
			req.CustomWords = &v
		case "episode_group":
			v := anyToString(rawVal)
			req.EpisodeGroup = &v
		case "sites":
			if arr, ok := anyToInt64Slice(rawVal); ok {
				req.Sites = arr
				req.SitesSet = true
			} else {
				unsupported = append(unsupported, key)
				continue
			}
		case "state":
			v := anyToString(rawVal)
			req.State = &v
		case "skip_library_check":
			v := boolFromAny(rawVal)
			req.SkipLibraryCheck = &v
		case "search_imdbid":
			v := boolFromAny(rawVal)
			req.SearchIMDBID = &v
		case "media_category":
			v := anyToString(rawVal)
			req.MediaCategory = &v
		case "include_variants":
			v := boolFromAny(rawVal)
			req.IncludeVariants = &v
		case "include_variant_types":
			if arr, ok := anyToStringSlice(rawVal); ok {
				req.IncludeVariantTypes = arr
			} else {
				unsupported = append(unsupported, key)
				continue
			}
		case "version_mode":
			v := anyToString(rawVal)
			req.VersionMode = &v
		case "user_note":
			v := anyToString(rawVal)
			req.UserNote = &v
		default:
			// episode_priority/current_priority/completed_episodes/username/lack_episode/note 等
			// 属于宿主受保护运行态字段或非白名单键，不能经 UpdateSubscribe 修改。
			unsupported = append(unsupported, key)
			continue
		}
		supported++
	}
	return req, supported, unsupported
}

// bestVersionTimeoutDaysPtr 解析洗版超期天数；rawVal==nil 返回 (nil,true) 表示清空为继承。
func bestVersionTimeoutDaysPtr(rawVal any) (*int, bool) {
	if rawVal == nil {
		return nil, true
	}
	var n int64
	switch v := rawVal.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" || strings.EqualFold(s, "null") {
			return nil, true
		}
		parsed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, false
		}
		n = parsed
	default:
		n = toInt64Any(rawVal)
	}
	if n < 0 {
		return nil, false
	}
	d := int(n)
	return &d, true
}

// addSubscribeRequestFromPayload 将内部 map payload 映射为宿主受控 AddSubscribeRequest（用于创建/重建订阅）。
func addSubscribeRequestFromPayload(payload map[string]any) (pluginsdk.AddSubscribeRequest, bool) {
	req := pluginsdk.AddSubscribeRequest{}
	if len(payload) == 0 {
		return req, false
	}
	for rawKey, rawVal := range payload {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if key == "best_version_timeout_days" {
			if days, ok := bestVersionTimeoutDaysPtr(rawVal); ok && days != nil {
				req.BestVersionTimeoutDays = days
			}
			continue
		}
		if rawVal == nil {
			continue
		}
		switch key {
		case "name", "title":
			if req.Title == "" {
				req.Title = anyToString(rawVal)
			}
		case "year":
			req.Year = anyToString(rawVal)
		case "type":
			req.Type = anyToString(rawVal)
		case "keyword":
			req.Keyword = anyToString(rawVal)
		case "tmdbid", "tmdb_id":
			v := int(toInt64Any(rawVal))
			if v > 0 {
				req.TMDBID = &v
			}
		case "imdbid", "imdb_id":
			req.IMDBID = anyToString(rawVal)
		case "doubanid", "douban_id":
			req.DoubanID = anyToString(rawVal)
		case "bangumiid", "bangumi_id":
			v := int(toInt64Any(rawVal))
			if v > 0 {
				req.BangumiID = &v
			}
		case "media_source":
			req.MediaSource = anyToString(rawVal)
		case "media_id":
			req.MediaID = anyToString(rawVal)
		case "episode_group":
			req.EpisodeGroup = anyToString(rawVal)
		case "season":
			v := int(toInt64Any(rawVal))
			req.Season = &v
		case "poster":
			req.Poster = anyToString(rawVal)
		case "backdrop":
			req.Backdrop = anyToString(rawVal)
		case "description":
			req.Description = anyToString(rawVal)
		case "vote":
			if f, err := strconv.ParseFloat(anyToString(rawVal), 64); err == nil {
				req.Vote = &f
			}
		case "total_episode":
			v := int(toInt64Any(rawVal))
			req.TotalEpisode = &v
		case "manual_total_episode":
			v := boolFromAny(rawVal)
			req.ManualTotalEpisode = &v
		case "start_episode":
			v := int(toInt64Any(rawVal))
			req.StartEpisode = &v
		case "sites":
			if arr, ok := anyToInt64Slice(rawVal); ok {
				req.Sites = arr
			}
		case "filter":
			req.Filter = anyToString(rawVal)
		case "filter_groups":
			if arr, ok := anyToStringSlice(rawVal); ok {
				req.FilterGroups = arr
			}
		case "downloader":
			req.Downloader = anyToString(rawVal)
		case "save_path":
			req.SavePath = anyToString(rawVal)
		case "target_storage":
			req.TargetStorage = anyToString(rawVal)
		case "quality":
			req.Quality = anyToString(rawVal)
		case "resolution":
			req.Resolution = anyToString(rawVal)
		case "effect":
			req.Effect = anyToString(rawVal)
		case "release_group":
			req.ReleaseGroup = anyToString(rawVal)
		case "episode_offset":
			req.EpisodeOffset = anyToString(rawVal)
		case "include":
			req.Include = anyToString(rawVal)
		case "exclude":
			req.Exclude = anyToString(rawVal)
		case "custom_words":
			req.CustomWords = anyToString(rawVal)
		case "best_version":
			if boolFromAny(rawVal) {
				req.BestVersion = 1
			}
		case "best_version_full":
			req.BestVersionFull = boolFromAny(rawVal)
		case "hold_for_best_version":
			req.HoldForBestVersion = boolFromAny(rawVal)
		case "replace_old_on_upgrade":
			req.ReplaceOldOnUpgrade = boolFromAny(rawVal)
		case "search_imdbid":
			req.SearchIMDBID = boolFromAny(rawVal)
		case "skip_library_check":
			req.SkipLibraryCheck = boolFromAny(rawVal)
		case "state":
			req.State = anyToString(rawVal)
		case "user_note":
			req.UserNote = anyToString(rawVal)
		case "username":
			req.Username = anyToString(rawVal)
		case "exist_ok":
			req.ExistOK = boolFromAny(rawVal)
		}
	}
	if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Type) == "" {
		return req, false
	}
	// 插件程序化创建订阅（洗版/自动纠错重建）必须跳过求片审批拦截，避免与审批类插件形成递归/被拦截失败。
	req.SkipIntercept = true
	return req, true
}

func subscribeDecisionSummaryFromHost(resp *pluginsdk.SubscribeDecisionsResponse) *SubscribeDecisionSummary {
	if resp == nil || len(resp.Rounds) == 0 {
		return nil
	}
	out := &SubscribeDecisionSummary{Rounds: make([]DecisionRound, 0, len(resp.Rounds))}
	for _, rd := range resp.Rounds {
		round := DecisionRound{RoundID: rd.RoundID, Trigger: rd.Trigger, Timestamp: rd.Timestamp}
		for _, cand := range rd.Candidates {
			round.Candidates = append(round.Candidates, DecisionCandidateBrief{
				Title:           cand.Title,
				Description:     cand.Description,
				SiteName:        cand.SiteName,
				InfoHash:        cand.InfoHash,
				Episodes:        append([]int(nil), cand.Episodes...),
				IsSeasonPack:    cand.IsSeasonPack,
				Outcome:         cand.Outcome,
				EncodedPriority: cand.EncodedPriority,
			})
		}
		out.Rounds = append(out.Rounds, round)
	}
	return out
}

func downloadHistoryRowsFromHost(items []pluginsdk.DownloadHistoryItem) []DownloadHistoryRow {
	out := make([]DownloadHistoryRow, 0, len(items))
	for _, it := range items {
		row := DownloadHistoryRow{
			ID:            it.ID,
			Type:          it.Type,
			Title:         it.Title,
			Year:          it.Year,
			TMDBID:        it.TMDBID,
			MediaSource:   strings.TrimSpace(it.MediaSource),
			MediaID:       strings.TrimSpace(it.MediaID),
			Seasons:       it.Seasons,
			Episodes:      it.Episodes,
			Date:          it.Date,
			Downloader:    it.Downloader,
			DownloadHash:  it.DownloadHash,
			TorrentName:   it.TorrentName,
			TorrentDesc:   it.TorrentDescription,
			TorrentSite:   it.TorrentSite,
			EpisodeGroup:  it.EpisodeGroup,
			Note:          it.Note,
			VersionRuleID: it.VersionRuleID,
		}
		if it.SubscribeID != nil {
			row.SubscribeID = *it.SubscribeID
		}
		out = append(out, row)
	}
	return out
}

func transferHistoryEntriesFromHost(items []pluginsdk.TransferHistoryEntry) []TransferHistoryEntry {
	out := make([]TransferHistoryEntry, 0, len(items))
	for _, it := range items {
		out = append(out, TransferHistoryEntry{
			ID:           it.ID,
			Src:          it.SrcPath,
			Dest:         it.DestPath,
			Type:         it.Type,
			Title:        it.Title,
			Year:         it.Year,
			TMDBID:       it.TMDBID,
			MediaSource:  strings.TrimSpace(it.MediaSource),
			MediaID:      strings.TrimSpace(it.MediaID),
			EpisodeGroup: strings.TrimSpace(it.EpisodeGroup),
			Seasons:      it.Season,
			Episodes:     it.Episode,
			DownloadHash: it.DownloadHash,
			Status:       it.Status,
			DestStorage:  strings.TrimSpace(it.DestStorage),
			StrmPath:     strings.TrimSpace(it.StrmPath),
		})
	}
	return out
}

func decisionCandidatesFromHost(resp *pluginsdk.LastSearchResultsResponse) []DecisionCandidateBrief {
	if resp == nil || len(resp.Items) == 0 {
		return nil
	}
	out := make([]DecisionCandidateBrief, 0, len(resp.Items))
	for _, it := range resp.Items {
		if strings.TrimSpace(it.Title) == "" {
			continue
		}
		out = append(out, DecisionCandidateBrief{
			Title:           it.Title,
			Description:     it.Description,
			SiteName:        it.SiteName,
			Episodes:        append([]int(nil), it.Episodes...),
			IsSeasonPack:    it.IsSeasonPack,
			TotalEpisode:    it.TotalEpisode,
			Season:          it.Season,
			SeasonList:      append([]int(nil), it.SeasonList...),
			TMDBID:          it.TMDBID,
			HasSiteMeta:     true,
			HasIdentityMeta: it.TMDBID > 0,
		})
	}
	return out
}

// createSubscribeFollowUpPatch 提取宿主 AddSubscribeRequest 尚未提供、但 UpdateSubscribeRequest
// 白名单已支持的 v1.0.15 订阅配置字段（upgrade_min_delta / include_variants / include_variant_types /
// version_mode），在宿主受控创建订阅成功后通过受控 UpdateSubscribe 补齐，避免洗版/纠错重建订阅时丢失多版本配置。
func createSubscribeFollowUpPatch(payload map[string]any) map[string]any {
	out := map[string]any{}
	for rawKey, rawVal := range payload {
		if rawVal == nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(rawKey)) {
		case "upgrade_min_delta":
			out["upgrade_min_delta"] = int(toInt64Any(rawVal))
		case "include_variants":
			out["include_variants"] = boolFromAny(rawVal)
		case "include_variant_types":
			if arr, ok := anyToStringSlice(rawVal); ok && len(arr) > 0 {
				out["include_variant_types"] = arr
			}
		case "version_mode":
			if v := strings.TrimSpace(anyToString(rawVal)); v != "" {
				out["version_mode"] = v
			}
		case "media_category":
			if v := strings.TrimSpace(anyToString(rawVal)); v != "" {
				out["media_category"] = v
			}
		}
	}
	return out
}
