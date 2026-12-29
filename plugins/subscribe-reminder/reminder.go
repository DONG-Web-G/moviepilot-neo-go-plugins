package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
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

// errInvalidIdentityConversion marks a conversion that did not produce a usable
// TMDB ID (upstream logs "无法转换为有效 TMDB 身份" and skips), as opposed to a
// transport/host failure during conversion.
var errInvalidIdentityConversion = errors.New("媒体身份转换未得到有效 TMDB ID")

// isUnresolvedIdentityError reports whether err means the subscribed identity
// could not be resolved to a TMDB entry (invalid input, no match, or no
// converter for a dynamic MediaSource) rather than a transient host/metadata
// failure. Host 400/404 and unsupported capability map to the upstream
// "invalid identity" (TV) / "no mediainfo" (movie) paths; every other error is
// reported as a per-subscription query failure.
func isUnresolvedIdentityError(err error) bool {
	if err == nil {
		return false
	}
	if pluginsdk.IsHostStatus(err, http.StatusBadRequest, http.StatusNotFound) ||
		errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
		return true
	}
	// v1.0.17 host: built-in non-IMDB SearchMedia no-match surfaces
	// metadata.ErrNoMetadataResult through the bridge as HTTP 500 instead of
	// 404/empty (host issue tracked separately). Treat those explicit
	// no-result messages as unresolved identity so TV takes the upstream
	// "无法转换为有效 TMDB 身份" WARN path and movies skip silently.
	msg := err.Error()
	return strings.Contains(msg, "所有元数据来源均未返回结果") ||
		strings.Contains(msg, "未匹配到对应影视条目")
}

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
		logInfo("当前没有订阅，跳过处理", nil)
		return nil
	}

	types := selectedTypes(p.currentConfig().Subtype)
	if len(types) == 0 {
		logWarn("订阅类型不能为空", nil)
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
				logError(fmt.Sprintf("订阅 %s 更新查询失败：%v", subscribe.Name, itemErr), nil)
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
				logError(fmt.Sprintf("订阅 %s 更新查询失败：%v", subscribe.Name, itemErr), nil)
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

// convertTVToTMDB resolves the TMDB ID for a TV subscription. Upstream passes
// the complete identity plus the subscription season to
// async_convert_media_identity; Neo mirrors that with ConvertMediaIdentity,
// which accepts Season for built-in non-TMDB sources and dispatches the
// media.recognize_convert hook for dynamic MediaSources. The host performs the
// season-aware matching, so no manual MatchTMDBMetadata fallback is needed.
func (p *Plugin) convertTVToTMDB(ctx context.Context, host hostAPI, source, mediaID string, season *int) (int, error) {
	if source == "themoviedb" {
		if id, ok := parsePositiveID(mediaID); ok {
			return id, nil
		}
		return 0, errInvalidIdentityConversion
	}
	candidate, err := host.ConvertMediaIdentity(ctx, pluginsdk.MediaIdentityConvertRequest{
		Source:       source,
		MediaID:      mediaID,
		TargetSource: "tmdb",
		Type:         mediaTypeTV,
		Season:       season,
	})
	if err != nil {
		if isUnresolvedIdentityError(err) {
			return 0, fmt.Errorf("%w: %w", errInvalidIdentityConversion, err)
		}
		return 0, err
	}
	if candidate == nil || candidate.TMDBID <= 0 {
		return 0, errInvalidIdentityConversion
	}
	return candidate.TMDBID, nil
}

// tvReminder mirrors __tv_reminder: resolve the TMDB ID, query the requested
// season (passing the subscription episode_group so the host returns the
// grouped season/episode layout), and merge episodes airing today.
func (p *Plugin) tvReminder(ctx context.Context, host hostAPI, subscribe *pluginsdk.SubscribeItem, currentDate string) (*reminderItem, error) {
	if subscribe.Season == nil {
		return nil, nil
	}
	source, mediaID := resolveMediaIdentity(subscribe.MediaSource, subscribe.MediaID)
	if source == "" || mediaID == "" {
		logWarn(fmt.Sprintf("订阅 %s 缺少有效媒体身份，跳过电视剧提醒", subscribe.Name), nil)
		return nil, nil
	}
	tmdbID, convErr := p.convertTVToTMDB(ctx, host, source, mediaID, subscribe.Season)
	if convErr != nil {
		if errors.Is(convErr, errInvalidIdentityConversion) {
			logWarn(fmt.Sprintf("订阅 %s 无法转换为有效 TMDB 身份，跳过电视剧提醒", subscribe.Name), map[string]any{
				"source": source,
				"error":  convErr.Error(),
			})
			return nil, nil
		}
		// Upstream lets conversion exceptions bubble up to the per-subscription
		// try/except, which logs "订阅 X 更新查询失败：...". Return the error so
		// sendReminder does the same; only an unresolvable identity keeps the
		// WARN path above.
		return nil, fmt.Errorf("电视剧媒体身份转换失败（来源 %s）: %w", source, convErr)
	}

	season := *subscribe.Season
	resp, err := host.GetTMDBTVEpisodesWithOptions(ctx, tmdbID, pluginsdk.TMDBTVEpisodesOptions{
		Season:       &season,
		EpisodeGroup: strings.TrimSpace(subscribe.EpisodeGroup),
	})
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
// response. The single-season query and the grouped (episode_group) query both
// populate Seasons with the requested season plus a flat Episodes slice, while
// the all-seasons form may populate several Seasons; all shapes are accepted.
// Grouped responses are already filtered by the host using the group's season
// numbers, so the same extraction applies; the Season entry is preferred so
// group-renumbered episodes are kept even when an item carries a different
// season_number.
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

// releaseDateFromTMDB prefers the normalized structured ReleaseDate
// (YYYY-MM-DD) and falls back to Raw aliases. Empty or blank values are skipped
// so an empty first key never blocks the alias fallback.
func releaseDateFromTMDB(meta *pluginsdk.TMDBMetadataResponse) string {
	if meta == nil {
		return ""
	}
	if strings.TrimSpace(meta.ReleaseDate) != "" {
		return meta.ReleaseDate
	}
	if meta.Raw == nil {
		return ""
	}
	for _, key := range []string{"release_date", "releaseDate", "ReleaseDate", "premiere_date"} {
		if text, ok := meta.Raw[key].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

// movieReleaseDate resolves the movie's release date without fabricating a
// fallback. Douban has a native ReleaseDate field; TMDB exposes the normalized
// ReleaseDate (with Raw aliases as fallback); every other identity (including
// IMDB and dynamic MediaSources) is converted to TMDB first via
// ConvertMediaIdentity, then read through GetTMDBMetadata. A missing value
// becomes a silent skip, matching upstream __movie_reminder.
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
		candidate, err := host.ConvertMediaIdentity(ctx, pluginsdk.MediaIdentityConvertRequest{
			Source:       source,
			MediaID:      mediaID,
			TargetSource: "tmdb",
			Type:         mediaTypeMovie,
		})
		if err != nil {
			if isUnresolvedIdentityError(err) {
				// Upstream __movie_reminder skips silently when no mediainfo is
				// returned; host 400/404 and dynamic sources without a converter
				// are treated as "no result" rather than failures.
				return "", nil
			}
			return "", fmt.Errorf("电影媒体身份转换失败（来源 %s）: %w", source, err)
		}
		if candidate == nil || candidate.TMDBID <= 0 {
			return "", nil
		}
		meta, metaErr := host.GetTMDBMetadata(ctx, "movie", candidate.TMDBID, "")
		if metaErr != nil {
			return "", metaErr
		}
		return releaseDateFromTMDB(meta), nil
	}
}

// movieReminder mirrors __movie_reminder. A missing or non-matching release
// date is skipped silently (upstream has no mediainfo or a different date).
func (p *Plugin) movieReminder(ctx context.Context, host hostAPI, subscribe *pluginsdk.SubscribeItem, currentDate string) (*reminderItem, error) {
	source, mediaID := resolveMediaIdentity(subscribe.MediaSource, subscribe.MediaID)
	if source == "" || mediaID == "" {
		logWarn(fmt.Sprintf("订阅 %s 缺少有效媒体身份，跳过电影提醒", subscribe.Name), nil)
		return nil, nil
	}
	releaseDate, err := p.movieReleaseDate(ctx, host, source, mediaID)
	if err != nil {
		return nil, err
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
			logWarn(fmt.Sprintf("推送%s未送达：%s", title, reason), map[string]any{
				"mtype": mtype,
				"batch": offset/reminderBatchSize + 1,
				"title": title,
			})
			continue
		}
		logInfo(fmt.Sprintf("推送%s：%s", title, payload), nil)
	}
	return nil
}
