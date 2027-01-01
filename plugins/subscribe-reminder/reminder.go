package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"regexp"
	"sort"
	"strconv"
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

	allMetadataEmptyMessage  = "所有元数据来源均未返回结果"
	unmatchedMetadataMessage = "未匹配到对应影视条目"
)

var (
	httpStatusPattern    = regexp.MustCompile(`(?i)http(?:\s+status)?\s*[:=]?\s*(\d{3})`)
	statusCodePattern    = regexp.MustCompile(`(?i)\bstatus(?:\s+code|_code)?\s*[:=]?\s*(\d{3})`)
	standaloneEOFPattern = regexp.MustCompile(`(?i)\beof\b`)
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
// "invalid identity" (TV) / "no mediainfo" (movie) paths.
//
// Host v1.0.17 reports metadata.ErrNoMetadataResult as HTTP 500, so a legacy
// no-match can surface as 500 with either the bare "所有元数据来源均未返回结果"
// text or the same prefix wrapping per-source errors. Only an explicit
// not-found/no-match signal without real fault evidence is treated as
// unresolved; 503, real 5xx, timeouts, connection failures and unknown wrapped
// errors stay per-subscription failures (deliberate observability deviation
// from V3's swallowed module errors).
func isUnresolvedIdentityError(err error) bool {
	if err == nil {
		return false
	}
	if pluginsdk.IsHostStatus(err, http.StatusBadRequest, http.StatusNotFound) ||
		errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
		return true
	}
	// 503 explicitly means the provider/gateway is unavailable; keep it as a
	// per-subscription failure even if its message happens to contain wording
	// that looks like a miss. The legacy no-match wrapper is always HTTP 500.
	if pluginsdk.IsHostStatus(err, http.StatusServiceUnavailable) {
		return false
	}
	return isNoResultErrorText(err.Error())
}

// isHostNotFound reports a definitive host 404 (missing TMDB/douban entry or
// missing season/episode group). A capability-endpoint 404 wrapped as
// ErrUnsupportedCapability is not treated as "no result".
func isHostNotFound(err error) bool {
	return err != nil &&
		pluginsdk.IsHostStatus(err, http.StatusNotFound) &&
		!errors.Is(err, pluginsdk.ErrUnsupportedCapability)
}

// hostStatuses extracts only explicit HTTP/status codes from an error text.
// Bare digits are never interpreted as codes, so media IDs or paths such as
// /v0/subjects/500001 cannot fake a 5xx fault.
func hostStatuses(msg string) []int {
	var codes []int
	for _, pattern := range []*regexp.Regexp{httpStatusPattern, statusCodePattern} {
		for _, match := range pattern.FindAllStringSubmatch(msg, -1) {
			if len(match) < 2 {
				continue
			}
			code, err := strconv.Atoi(match[1])
			if err != nil {
				continue
			}
			codes = append(codes, code)
		}
	}
	return codes
}

// hasRealFaultEvidence reports transient/provider/configuration failures that
// must never be downgraded to "no result" just because the aggregate error
// also contains a source-level 404 or "未找到" text.
func hasRealFaultEvidence(msg string) bool {
	for _, code := range hostStatuses(msg) {
		if code == http.StatusUnauthorized ||
			code == http.StatusForbidden ||
			code == http.StatusTooManyRequests ||
			code >= http.StatusInternalServerError {
			return true
		}
	}
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"timeout",
		"timed out",
		"deadline",
		"connection",
		"context canceled",
		"context cancelled",
		"rate_limit",
		"rate limit",
		"ratelimit",
		"too many requests",
		"限流",
		"未配置",
		"不可用",
		"未初始化",
		"not configured",
		"unavailable",
		"no such host",
		"broken pipe",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return standaloneEOFPattern.MatchString(msg)
}

// hasNotFoundEvidence reports explicit per-source not-found signals. Status
// codes are read through hostStatuses, never via bare substring checks.
func hasNotFoundEvidence(msg string) bool {
	for _, code := range hostStatuses(msg) {
		if code == http.StatusNotFound {
			return true
		}
	}
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"未找到",
		"不存在",
		"not found",
		"豆瓣条目不存在",
		"豆瓣双通道均未找到",
		"页面不存在",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// isNoResultErrorText classifies explicit no-match texts while keeping real
// provider/transport failures as failures. Unknown or ambiguous texts fail
// closed (false).
func isNoResultErrorText(msg string) bool {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return false
	}
	if hasRealFaultEvidence(msg) {
		return false
	}
	if strings.Contains(msg, unmatchedMetadataMessage) {
		return true
	}
	if idx := strings.Index(msg, allMetadataEmptyMessage); idx >= 0 {
		rest := strings.TrimSpace(msg[idx+len(allMetadataEmptyMessage):])
		rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "："))
		// Bare metadata.ErrNoMetadataResult ("所有元数据来源均未返回结果") or
		// an empty aggregate map is a definitive miss.
		if rest == "" || rest == "map[]" {
			return true
		}
		return hasNotFoundEvidence(msg)
	}
	return hasNotFoundEvidence(msg)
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
// 直接依赖最新宿主的 ListAllSubscribes（include_inactive=true，返回 N/R/H/S/P
// 全部未归档订阅），不做旧宿主 ListSubscribes（仅 N/R/H）回退。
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
	// 解析到 Plugin 时给出 WARN：宿主「插件」分类默认仅管理员（Fail-Closed），
	// 不会广播 notice.message，MeowMsg 等转发插件收不到。
	p.warnIfPluginMessageType("send", messageType)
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
		// V3 module/event dispatch swallows provider exceptions and converts a
		// failed conversion to None, so upstream normally takes the WARN path.
		// This port intentionally keeps 503/5xx/timeout and other real
		// host/provider failures as per-subscription errors for observability;
		// only an unresolvable identity keeps the WARN path above.
		return nil, fmt.Errorf("电视剧媒体身份转换失败（来源 %s）: %w", source, convErr)
	}

	season := *subscribe.Season
	group := strings.TrimSpace(subscribe.EpisodeGroup)
	// 最新宿主原生支持 metadata.tmdb_episode_group.v1：直接按订阅原剧集组请求，
	// 不做 501/能力不支持的去分组重试，避免悄悄切换集号编号造成误报。
	resp, err := host.GetTMDBTVEpisodesWithOptions(ctx, tmdbID, pluginsdk.TMDBTVEpisodesOptions{
		Season:       &season,
		EpisodeGroup: group,
	})
	if err != nil {
		// A missing season or episode group is a data condition. Upstream
		// async_tmdb_episodes returns [] in that case, so skip silently.
		if isHostNotFound(err) {
			return nil, nil
		}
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
			if isHostNotFound(err) {
				return "", nil
			}
			return "", err
		}
		if resp == nil {
			return "", nil
		}
		if strings.TrimSpace(resp.Error) != "" {
			if resp.RateLimited {
				return "", fmt.Errorf("豆瓣接口限流: %s", resp.Error)
			}
			if isNoResultErrorText(resp.Error) {
				return "", nil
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
			if isHostNotFound(err) {
				return "", nil
			}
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
			if isHostNotFound(metaErr) {
				return "", nil
			}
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

// hostNoChannelReason reports whether the host rejected delivery because no
// matching notification channel is configured/registered. 注意：宿主 v1.0.19 实测
// 在未配置内置渠道、但存在运行中的 notice.message 外部转发插件（如 MeowMsg）时，
// 仍会广播 notice.message 事件给转发插件，却同时在 notify/send 响应里返回
// Success=false +「通知渠道未注册」（SendWithStats 的 ErrChannelNotFound 先于
// withExternalNoticeForwarder 分支返回，宿主侧待修）。因此「通知渠道未注册」不能
// 直接等同于未送达；仅用于识别宿主无内置渠道，并提示通知渠道/转发插件配置。
func hostNoChannelReason(reason string) bool {
	r := strings.TrimSpace(reason)
	if r == "" {
		return false
	}
	return hostChannelNotRegisteredReason(r) || strings.Contains(r, "没有匹配的可发送通知渠道")
}

// hostChannelNotRegisteredReason reports the host's ErrChannelNotFound message
// returned when no built-in notification channel is registered at all.
func hostChannelNotRegisteredReason(reason string) bool {
	return strings.Contains(strings.TrimSpace(reason), "通知渠道未注册")
}

// hostCapabilitiesAPI 是 HostClient 能力探测接口的可选子集（测试假宿主可不实现）。
type hostCapabilitiesAPI interface {
	GetHostCapabilities(ctx context.Context) (*pluginsdk.HostCapabilitiesResponse, error)
}

// hostHasIssue657Fix 判断宿主是否已包含 #657 修复（PR #659 / 8addcfc，随 v1.0.20+ 发布）：
// 修复后「无内置渠道但有运行中的 notice.message 外部转发插件」时 notify/send 返回
// Success=true, Delivered=0，不再返回 Success=false「通知渠道未注册」；也就是说在该类宿主上，
// Success=false +「通知渠道未注册」只在确实没有转发插件接管、消息未送达时出现。
func (p *Plugin) hostHasIssue657Fix(ctx context.Context, host hostAPI) bool {
	capsAPI, ok := host.(hostCapabilitiesAPI)
	if !ok {
		return false
	}
	caps, err := capsAPI.GetHostCapabilities(ctx)
	if err != nil || caps == nil {
		return false
	}
	return hostCoreVersionAtLeast(caps.CoreVersion, 1, 0, 20)
}

// hostCoreVersionAtLeast 解析宿主 CoreVersion（如 "v1.0.19"、"v1.0.19-local.651"、"1.0.20"）
// 并判断是否 >= wantMajor.wantMinor.wantPatch；无法解析时返回 false。
func hostCoreVersionAtLeast(version string, wantMajor, wantMinor, wantPatch int) bool {
	v := strings.TrimSpace(version)
	v = strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 3 {
		return false
	}
	nums := make([]int, 3)
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return false
		}
		nums[i] = n
	}
	if nums[0] != wantMajor {
		return nums[0] > wantMajor
	}
	if nums[1] != wantMinor {
		return nums[1] > wantMinor
	}
	return nums[2] >= wantPatch
}

// eventForwardableMessageType reports whether mtype maps to a host category
// whose default global scope is All (下载/整理入库/订阅): such categories can be
// handed to a running notice.message forwarder (MeowMsg 等) instead of built-in
// channels, so the undelivered hint points at enabling a forwarder as well.
// Categories whose default scope is Admin (站点/媒体服务器/手动处理/插件/智能体等)
// must be explicitly enabled/allowed in the host notification settings.
func eventForwardableMessageType(mtype string) bool {
	switch resolveMessageType(mtype).Name {
	case "Download", "Organize", "Subscribe":
		return true
	}
	return false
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
			fields := map[string]any{
				"mtype": mtype,
				"batch": offset/reminderBatchSize + 1,
				"title": title,
			}
			// 旧宿主（v1.0.19 及之前，无 #657 修复）在「未配置内置通知渠道 + 存在 notice.message
			// 外部转发插件」时，会给转发插件广播事件（如 MeowMsg 实际已受理送达），但 notify/send
			// 仍返回 Success=false +「通知渠道未注册」。默认可广播分类遇到该文案时按宿主事件转发
			// 路径记 INFO（不宣称已送达，注明由转发插件负责），避免误报「未送达」WARN。
			// 含 #657 修复的新宿主（v1.0.20+）只有不存在运行中的 notice.message 转发插件时才返回
			// Success=false，因此继续走下方未送达 WARN 提示。
			if eventForwardableMessageType(mtype) && hostChannelNotRegisteredReason(reason) && !p.hostHasIssue657Fix(ctx, host) {
				logInfo(fmt.Sprintf("推送%s：宿主未配置内置通知渠道（%s），已交由 notice.message 事件广播，由 MeowMsg 等转发插件负责送达（未启用转发插件则不会收到）；如需内置渠道请到 Neo「设置 → 通知渠道」添加", title, reason), fields)
				continue
			}
			// 其余 Success=false 视为确实未送达（或无转发插件接管）：记录 WARN
			// （并给出排障提示），继续发送后续批次以保持上游 post_message 不因单批失败中断。
			hint := ""
			if hostNoChannelReason(reason) {
				if eventForwardableMessageType(mtype) {
					hint = "；请到 Neo「设置 → 通知渠道」添加/启用通知渠道并勾选对应消息分类，或启用订阅 notice.message 的转发插件（如 MeowMsg）"
				} else {
					hint = fmt.Sprintf("；消息分类「%s」默认仅管理员范围（Fail-Closed），请确认通知渠道已启用并勾选该分类且已配置管理员目标", mtype)
				}
			}
			logWarn(fmt.Sprintf("推送%s未送达：%s%s", title, reason, hint), fields)
			continue
		}
		// Success=true：已由内置渠道送达（Delivered>0），或宿主在存在 notice.message
		// 外部转发插件时直接放行（Delivered=0，实际由转发插件投递）。
		logInfo(fmt.Sprintf("推送%s：%s", title, payload), nil)
	}
	return nil
}
