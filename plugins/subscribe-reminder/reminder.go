package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	reminderBatchSize  = 8
	tvReminderTitle    = "电视剧更新"
	movieReminderTitle = "电影更新"
	tvPrefix           = "\U0001F4FA\uFE0E" // 📺︎
	moviePrefix        = "\U0001F4FD\uFE0E" // 📽︎
)

type reminderItem struct {
	Name    string
	Season  string
	Episode string
	Image   string
}

// errInvalidIdentityConversion marks a completed conversion that did not
// produce a usable TMDB ID (upstream logs "无法转换为有效 TMDB 身份" and skips),
// as opposed to a transport/host error during conversion.
var errInvalidIdentityConversion = errors.New("媒体身份转换未得到有效 TMDB ID")

func (p *Plugin) currentDate() string {
	now := time.Now()
	if p.now != nil {
		now = p.now()
	}
	return currentDateIn(now, p.loc)
}

func (p *Plugin) defaultRandIndex(n int) int {
	if n <= 0 {
		return 0
	}
	return rand.Intn(n)
}

func (p *Plugin) pickImage(images []string) string {
	if len(images) == 0 {
		return ""
	}
	idx := 0
	if p.randIndex != nil {
		idx = p.randIndex(len(images))
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(images) {
		idx = len(images) - 1
	}
	return images[idx]
}

// sendReminder mirrors SubscribeReminder.__send_notify.
func (p *Plugin) sendReminder(ctx context.Context) error {
	host := p.currentHost()
	if host == nil {
		return errors.New("宿主未连接")
	}
	subscribes, err := host.ListAllSubscribes(ctx, "")
	if err != nil {
		return fmt.Errorf("获取订阅列表失败: %w", err)
	}
	if len(subscribes) == 0 {
		pluginsdk.LogInfo("当前没有订阅，跳过处理", nil)
		return nil
	}

	types := selectedTypes(p.currentConfig().Subtype)
	if len(types) == 0 {
		pluginsdk.LogWarn("订阅类型不能为空", nil)
		return nil
	}

	currentDate := p.currentDate()
	messageType := resolveMessageType(p.currentConfig().MsgType)
	tvItems := make([]reminderItem, 0)
	movieItems := make([]reminderItem, 0)
	for i := range subscribes {
		subscribe := subscribes[i]
		switch subscribe.Type {
		case mediaTypeTV:
			if !types["tv"] {
				continue
			}
			item, itemErr := p.tvReminder(ctx, host, &subscribe, currentDate)
			if itemErr != nil {
				pluginsdk.LogError(fmt.Sprintf("订阅 %s 更新查询失败：%v", subscribe.Name, itemErr), nil)
				continue
			}
			if item != nil {
				tvItems = append(tvItems, *item)
			}
		case mediaTypeMovie:
			if !types["movie"] {
				continue
			}
			item, itemErr := p.movieReminder(ctx, host, &subscribe, currentDate)
			if itemErr != nil {
				pluginsdk.LogError(fmt.Sprintf("订阅 %s 更新查询失败：%v", subscribe.Name, itemErr), nil)
				continue
			}
			if item != nil {
				movieItems = append(movieItems, *item)
			}
		}
	}

	if len(tvItems) > 0 {
		if err := p.sendBatches(ctx, host, tvItems, tvReminderTitle, tvPrefix, messageType.Value, true); err != nil {
			return err
		}
	}
	if len(movieItems) > 0 {
		if err := p.sendBatches(ctx, host, movieItems, movieReminderTitle, moviePrefix, messageType.Value, false); err != nil {
			return err
		}
	}
	return nil
}

// tvMatchNames returns the candidate names used for the season-aware TMDB
// fallback, mirroring V3's projection matching that passes the subscription
// season into TMDB matching.
func tvMatchNames(candidate *pluginsdk.MediaCandidate) []string {
	if candidate == nil {
		return nil
	}
	names := make([]string, 0, 2)
	for _, value := range []string{candidate.Title, candidate.OriginalTitle} {
		name := strings.TrimSpace(value)
		if name == "" {
			continue
		}
		duplicate := false
		for _, existing := range names {
			if existing == name {
				duplicate = true
				break
			}
		}
		if !duplicate {
			names = append(names, name)
		}
	}
	return names
}

func (p *Plugin) convertTVToTMDB(ctx context.Context, host hostAPI, source, mediaID string, season *int) (int, error) {
	if source == "themoviedb" {
		if id, ok := parsePositiveID(mediaID); ok {
			return id, nil
		}
		return 0, errInvalidIdentityConversion
	}
	resp, err := host.SearchMedia(ctx, pluginsdk.MediaSearchRequest{
		Source:  source,
		MediaID: mediaID,
		Type:    mediaTypeTV,
	})
	if err != nil {
		return 0, err
	}
	if resp == nil || len(resp.Items) == 0 {
		return 0, errInvalidIdentityConversion
	}
	var candidate *pluginsdk.MediaCandidate
	for i := range resp.Items {
		if resp.Items[i].TMDBID > 0 {
			candidate = &resp.Items[i]
			break
		}
	}
	if candidate == nil {
		candidate = &resp.Items[0]
	}
	// V3's async_convert_media_identity receives the subscription season and
	// uses it for Douban/Bangumi/AniList -> TMDB projection matching. Neo's
	// SearchMedia has no season parameter (host gap), so use the host's
	// season-aware MatchTMDBMetadata for those sources, and as a fallback when
	// SearchMedia produced no TMDB ID.
	if season != nil {
		seasonAware := source == "douban" || source == "bangumi" || source == "anilist"
		if seasonAware || candidate.TMDBID <= 0 {
			var matchErr error
			for _, name := range tvMatchNames(candidate) {
				matched, err := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
					Name:      name,
					Year:      candidate.Year,
					MediaType: mediaTypeTV,
					Season:    season,
				})
				if err != nil {
					matchErr = err
					continue
				}
				if matched != nil && matched.TMDBID > 0 {
					return matched.TMDBID, nil
				}
			}
			if candidate.TMDBID <= 0 {
				if matchErr != nil {
					return 0, fmt.Errorf("%w: %v", errInvalidIdentityConversion, matchErr)
				}
				return 0, errInvalidIdentityConversion
			}
			if matchErr != nil {
				pluginsdk.LogWarn("媒体身份按季匹配 TMDB 失败，回退到来源候选", map[string]any{
					"source": source, "error": matchErr.Error(),
				})
			}
		}
	}
	if candidate.TMDBID > 0 {
		return candidate.TMDBID, nil
	}
	return 0, errInvalidIdentityConversion
}

// tvReminder mirrors __tv_reminder. Host-side episode_group support is tracked
// in 4Nest/moviepilot-neo-go#534; non-empty groups degrade to standard season
// order with an explicit WARN per subscription rather than fabricating data.
func (p *Plugin) tvReminder(ctx context.Context, host hostAPI, subscribe *pluginsdk.SubscribeItem, currentDate string) (*reminderItem, error) {
	if subscribe.Season == nil {
		return nil, nil
	}
	source, mediaID := resolveMediaIdentity(subscribe.MediaSource, subscribe.MediaID)
	if source == "" || mediaID == "" {
		pluginsdk.LogWarn(fmt.Sprintf("订阅 %s 缺少有效媒体身份，跳过电视剧提醒", subscribe.Name), nil)
		return nil, nil
	}
	tmdbID, convErr := p.convertTVToTMDB(ctx, host, source, mediaID, subscribe.Season)
	if convErr != nil {
		if source == "imdb" || errors.Is(convErr, errInvalidIdentityConversion) {
			fields := map[string]any{"source": source, "error": convErr.Error()}
			if source == "imdb" {
				fields["host_issue"] = "https://github.com/4Nest/moviepilot-neo-go/issues/536"
			}
			pluginsdk.LogWarn(fmt.Sprintf("订阅 %s 无法转换为有效 TMDB 身份，跳过电视剧提醒", subscribe.Name), fields)
			return nil, nil
		}
		// Upstream lets conversion exceptions bubble up to the per-subscription
		// try/except, which logs "订阅 X 更新查询失败：...". Return the error so
		// sendReminder does the same; only a completed-but-invalid conversion
		// keeps the WARN path above.
		return nil, fmt.Errorf("电视剧媒体身份转换失败（来源 %s）: %w", source, convErr)
	}
	if tmdbID <= 0 {
		pluginsdk.LogWarn(fmt.Sprintf("订阅 %s 无法转换为有效 TMDB 身份，跳过电视剧提醒", subscribe.Name), map[string]any{"source": source})
		return nil, nil
	}

	if group := strings.TrimSpace(subscribe.EpisodeGroup); group != "" {
		pluginsdk.LogWarn(fmt.Sprintf("订阅 %s 配置了 episode_group=%s；当前宿主 TMDB 季集接口不支持 episode_group（宿主 Issue #534），已降级为标准季顺序，季集编号可能错位", subscribe.Name, group), nil)
	}

	season := *subscribe.Season
	resp, err := host.GetTMDBTVEpisodes(ctx, tmdbID, &season)
	if err != nil {
		return nil, err
	}
	episodes := episodesForSeason(resp, season)
	numberSet := make(map[int]struct{}, len(episodes))
	for _, episode := range episodes {
		// Upstream skips episodes whose episode_number is None. The Go DTO
		// cannot distinguish an omitted field from 0, and TMDB episode numbers
		// start at 1, so treat non-positive values as missing.
		if episode.EpisodeNumber <= 0 {
			continue
		}
		if dateMatches(episode.AirDate, currentDate) {
			numberSet[episode.EpisodeNumber] = struct{}{}
		}
	}
	if len(numberSet) == 0 {
		return nil, nil
	}
	numbers := make([]int, 0, len(numberSet))
	for n := range numberSet {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	episodeText := fmt.Sprintf("E%02d", numbers[0])
	if len(numbers) > 1 {
		episodeText = fmt.Sprintf("E%02d-E%02d", numbers[0], numbers[len(numbers)-1])
	}
	return &reminderItem{
		Name:    displayName(subscribe),
		Season:  fmt.Sprintf("S%02d", season),
		Episode: episodeText,
		Image:   imageFor(subscribe),
	}, nil
}

// episodesForSeason extracts the requested season's episodes from a host
// response. The host single-season query returns a flat Episodes slice, while
// the all-seasons form also populates Seasons; both shapes are accepted.
func episodesForSeason(resp *pluginsdk.TMDBTVEpisodesResponse, season int) []pluginsdk.TMDBEpisodeItem {
	if resp == nil {
		return nil
	}
	for _, item := range resp.Seasons {
		if item.SeasonNumber == season {
			if len(item.Episodes) > 0 {
				return append([]pluginsdk.TMDBEpisodeItem(nil), item.Episodes...)
			}
			break
		}
	}
	if resp.Season != nil && *resp.Season == season && len(resp.Episodes) > 0 {
		return append([]pluginsdk.TMDBEpisodeItem(nil), resp.Episodes...)
	}
	filtered := make([]pluginsdk.TMDBEpisodeItem, 0, len(resp.Episodes))
	for _, episode := range resp.Episodes {
		if episode.SeasonNumber == season {
			filtered = append(filtered, episode)
		}
	}
	if len(filtered) > 0 {
		return filtered
	}
	// Tolerate hosts that omit episode season numbers.
	allZero := len(resp.Episodes) > 0
	for _, episode := range resp.Episodes {
		if episode.SeasonNumber != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return append([]pluginsdk.TMDBEpisodeItem(nil), resp.Episodes...)
	}
	return nil
}

func releaseDateFromTMDB(meta *pluginsdk.TMDBMetadataResponse) string {
	if meta == nil || meta.Raw == nil {
		return ""
	}
	for _, key := range []string{"release_date", "releaseDate", "ReleaseDate", "premiere_date"} {
		value, ok := meta.Raw[key]
		if !ok {
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

// movieReleaseDate resolves the movie's release date without fabricating a
// fallback. Douban has a native ReleaseDate field; TMDB and other identities
// read Raw["release_date"], which the current host does not populate yet
// (4Nest/moviepilot-neo-go#534), so a missing value becomes an honest skip.
func (p *Plugin) movieReleaseDate(ctx context.Context, host hostAPI, source, mediaID string) (string, error) {
	switch source {
	case "douban":
		resp, err := host.GetDoubanMetadata(ctx, mediaID, "movie")
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", nil
		}
		if strings.TrimSpace(resp.Error) != "" {
			if resp.RateLimited {
				return "", fmt.Errorf("豆瓣接口限流: %s", resp.Error)
			}
			return "", errors.New(resp.Error)
		}
		return resp.ReleaseDate, nil
	case "themoviedb":
		tmdbID, ok := parsePositiveID(mediaID)
		if !ok {
			return "", errors.New("TMDB 媒体 ID 不是有效正整数")
		}
		meta, err := host.GetTMDBMetadata(ctx, "movie", tmdbID, "")
		if err != nil {
			return "", err
		}
		return releaseDateFromTMDB(meta), nil
	default:
		resp, err := host.SearchMedia(ctx, pluginsdk.MediaSearchRequest{
			Source:  source,
			MediaID: mediaID,
			Type:    mediaTypeMovie,
		})
		if err != nil {
			if source == "imdb" {
				return "", fmt.Errorf("IMDB 身份转换当前不可用（宿主 Issue #536）: %w", err)
			}
			return "", fmt.Errorf("电影媒体身份转换失败（来源 %s）: %w", source, err)
		}
		if resp == nil || len(resp.Items) == 0 {
			if source == "imdb" {
				return "", errors.New("IMDB 身份转换当前不可用（宿主 Issue #536）：未返回 TMDB 候选")
			}
			return "", errors.New("电影媒体身份无法转换为有效 TMDB 身份")
		}
		converted := false
		for i := range resp.Items {
			if resp.Items[i].TMDBID <= 0 {
				continue
			}
			converted = true
			meta, metaErr := host.GetTMDBMetadata(ctx, "movie", resp.Items[i].TMDBID, "")
			if metaErr != nil {
				return "", metaErr
			}
			return releaseDateFromTMDB(meta), nil
		}
		if source == "imdb" && !converted {
			return "", errors.New("IMDB 身份转换当前不可用（宿主 Issue #536）：候选缺少 TMDB ID")
		}
		return "", errors.New("电影媒体身份无法转换为有效 TMDB 身份")
	}
}

// movieReminder mirrors __movie_reminder.
func (p *Plugin) movieReminder(ctx context.Context, host hostAPI, subscribe *pluginsdk.SubscribeItem, currentDate string) (*reminderItem, error) {
	source, mediaID := resolveMediaIdentity(subscribe.MediaSource, subscribe.MediaID)
	if source == "" || mediaID == "" {
		pluginsdk.LogWarn(fmt.Sprintf("订阅 %s 缺少有效媒体身份，跳过电影提醒", subscribe.Name), nil)
		return nil, nil
	}
	releaseDate, err := p.movieReleaseDate(ctx, host, source, mediaID)
	if err != nil {
		return nil, err
	}
	if releaseDate == "" {
		fields := map[string]any{"source": source}
		var message string
		switch source {
		case "douban":
			message = fmt.Sprintf("订阅 %s 未获取到上映日期（豆瓣未返回 release_date），跳过电影提醒", subscribe.Name)
		case "imdb":
			fields["host_issue"] = "https://github.com/4Nest/moviepilot-neo-go/issues/536"
			message = fmt.Sprintf("订阅 %s 无法获取电影上映日期（IMDB 身份转换不可用，见 Issue #536），跳过电影提醒", subscribe.Name)
		default:
			message = fmt.Sprintf("订阅 %s 无法获取电影上映日期（宿主尚未提供 TMDB release_date，见 Issue #534），跳过电影提醒", subscribe.Name)
		}
		pluginsdk.LogWarn(message, fields)
		return nil, nil
	}
	if !dateMatches(releaseDate, currentDate) {
		return nil, nil
	}
	return &reminderItem{
		Name:  displayName(subscribe),
		Image: imageFor(subscribe),
	}, nil
}

// sendBatches mirrors __send_batches: at most eight items per message, random
// non-empty image from the current batch, TV lines carry SxxExx, movie lines do not.
func (p *Plugin) sendBatches(ctx context.Context, host hostAPI, items []reminderItem, title, prefix, mtype string, includeEpisodes bool) error {
	for offset := 0; offset < len(items); offset += reminderBatchSize {
		end := offset + reminderBatchSize
		if end > len(items) {
			end = len(items)
		}
		batch := items[offset:end]
		var text strings.Builder
		images := make([]string, 0, len(batch))
		for _, item := range batch {
			text.WriteString(prefix)
			text.WriteString(item.Name)
			if includeEpisodes {
				text.WriteString(" ")
				text.WriteString(item.Season)
				text.WriteString(item.Episode)
			}
			text.WriteString("\n")
			if item.Image != "" {
				images = append(images, item.Image)
			}
		}
		payload := text.String()
		image := p.pickImage(images)
		resp, err := host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			MType: mtype,
			Title: title,
			Text:  payload,
			Image: image,
		})
		if err != nil {
			return err
		}
		if resp != nil && !resp.Success {
			reason := strings.TrimSpace(resp.Message)
			if reason == "" {
				reason = "宿主未返回原因"
			}
			// Upstream post_message() does not return a delivery result and
			// keeps sending subsequent batches; log the host-reported reason
			// instead of claiming delivery, and keep the same flow.
			pluginsdk.LogWarn(fmt.Sprintf("推送%s未送达：%s", title, reason), map[string]any{
				"mtype": mtype,
				"batch": offset/reminderBatchSize + 1,
				"title": title,
			})
			continue
		}
		pluginsdk.LogInfo(fmt.Sprintf("推送%s：%s", title, payload), nil)
	}
	return nil
}
