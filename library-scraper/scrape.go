package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type scrapeResult struct {
	Path     string `json:"path"`
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
	Response string `json:"response,omitempty"`
}

// scrapeRequestBody 对齐宿主 REST POST /api/v1/media/scrape/{storage} 的请求字段。
type scrapeRequestBody struct {
	Path         string `json:"path"`
	TypeName     string `json:"type_name,omitempty"`
	MediaSource  string `json:"media_source,omitempty"`
	MediaID      string `json:"media_id,omitempty"`
	TMDBID       int    `json:"tmdbid,omitempty"`
	Season       *int   `json:"season,omitempty"`
	Episode      *int   `json:"episode,omitempty"`
	EpisodeGroup string `json:"episode_group,omitempty"`
	Mode         string `json:"mode,omitempty"`
}

// scrapeEnvelope 是宿主 REST APIResponse 的最小投影。
type scrapeEnvelope struct {
	Success *bool           `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func effectiveScrapeMode(cfg Config) string {
	if strings.EqualFold(strings.TrimSpace(cfg.Mode), "force_all") {
		return pluginsdk.LocalScrapeModeForceAll
	}
	return pluginsdk.LocalScrapeModeMissingOnly
}

func mapTypeName(t string) string {
	if t == "电视剧" {
		return "tv"
	}
	return "movie"
}

type resolvedScrapeIdentity struct {
	TypeName    string
	MediaSource string
	MediaID     string
	TMDBID      int
}

// resolveScrapeIdentity 把扫描目标的 NFO 身份映射为宿主本地刮削请求身份。
// TMDB/Douban/Bangumi/AniList 直接提交；IMDb/TVDB 经宿主 ConvertMediaIdentity 转 TMDB；
// 转换失败/未命中时回退为不传显式身份（由宿主按路径识别）并记录 WARN。
func (p *Plugin) resolveScrapeIdentity(ctx context.Context, it ScrapeItem) resolvedScrapeIdentity {
	out := resolvedScrapeIdentity{TypeName: mapTypeName(it.Type)}
	src := normalizeSource(it.MediaSource)
	mid := strings.TrimSpace(it.MediaID)
	if src == "" || mid == "" {
		return out
	}
	switch src {
	case "tmdb":
		if n, err := strconv.Atoi(mid); err == nil && n > 0 {
			out.TMDBID = n
			out.MediaSource = "themoviedb"
			out.MediaID = strconv.Itoa(n)
		}
	case "douban", "bangumi", "anilist":
		if n, err := strconv.Atoi(mid); err == nil && n > 0 {
			out.MediaSource = src
			out.MediaID = strconv.Itoa(n)
		}
	case "imdb", "tvdb":
		tmdb := p.lookupTMDBConverted(ctx, src, mid, it.Type, it.Season)
		if tmdb <= 0 {
			pluginsdk.LogWarn("LibraryScraper NFO 身份转换失败或未命中，回退路径识别", map[string]any{
				"path": it.Path, "source": src, "media_id": mid,
			})
			return out
		}
		out.TMDBID = tmdb
		out.MediaSource = "themoviedb"
		out.MediaID = strconv.Itoa(tmdb)
	}
	return out
}

func (p *Plugin) buildScrapeBody(ctx context.Context, it ScrapeItem, mode string) scrapeRequestBody {
	id := p.resolveScrapeIdentity(ctx, it)
	body := scrapeRequestBody{
		Path:         it.Path,
		TypeName:     id.TypeName,
		MediaSource:  id.MediaSource,
		MediaID:      id.MediaID,
		TMDBID:       id.TMDBID,
		EpisodeGroup: strings.TrimSpace(it.EpisodeGroup),
		Mode:         mode,
	}
	if it.Season != nil {
		s := *it.Season
		body.Season = &s
	}
	if it.Episode != nil && !hasMultiEpisodeRange(it.Path) {
		e := *it.Episode
		body.Episode = &e
	}
	return body
}

func (p *Plugin) buildLocalScrapeRequest(ctx context.Context, it ScrapeItem, mode string) pluginsdk.LocalMediaScrapeRequest {
	id := p.resolveScrapeIdentity(ctx, it)
	req := pluginsdk.LocalMediaScrapeRequest{
		Path:         it.Path,
		Type:         id.TypeName,
		TypeName:     id.TypeName,
		MediaSource:  id.MediaSource,
		MediaID:      id.MediaID,
		TMDBID:       id.TMDBID,
		EpisodeGroup: strings.TrimSpace(it.EpisodeGroup),
		Mode:         mode,
	}
	if it.Season != nil {
		s := *it.Season
		req.Season = &s
	}
	// 多集文件（如 S01E01-E02）不传单一 episode，交由宿主解析完整集号列表生成多集 NFO。
	if it.Episode != nil && !hasMultiEpisodeRange(it.Path) {
		e := *it.Episode
		req.Episode = &e
	}
	return req
}

var (
	reMultiEpisodeDash = regexp.MustCompile(`(?i)(?:s\d{1,3}[\s._-]*)?e\d{1,4}[\s._-]*-[\s._-]*(?:s\d{1,3}[\s._-]*)?e?\d{1,4}(?:[^0-9]|$)`)
	reMultiEpisodeJoin = regexp.MustCompile(`(?i)s\d{1,3}[\s._-]*e\d{1,4}[\s._-]*e\d{1,4}`)
)

func hasMultiEpisodeRange(path string) bool {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return reMultiEpisodeDash.MatchString(base) || reMultiEpisodeJoin.MatchString(base)
}

// orderBridgeItems 调整桥请求的本地执行顺序（不改变请求总数与目标集合）：
// 宿主 #582 起电视剧目录请求会递归刮削目录下全部单集，且单条目录请求的 episode_group 对整目录生效：
//   - missing_only：先执行带剧集组的季目录目标与单集目标，再执行未指定季/剧集组的剧集根目录目标补齐遗漏，
//     避免根目录递归先用默认编排写入单集 NFO、导致后续季目录按 missing_only 跳过后丢失剧集组；
//   - force_all：先执行剧集根目录，再执行各季目录与单集目标，使后执行的季级剧集组覆盖回正确编排。
func orderBridgeItems(items []ScrapeItem, mode string) []ScrapeItem {
	if len(items) < 2 {
		return items
	}
	type group struct {
		root    string
		tv      bool
		members []ScrapeItem
	}
	var groups []*group
	groupIdx := map[string]*group{}
	showRootOf := func(it ScrapeItem) string {
		if it.TargetType == "dir" {
			if it.Season != nil {
				return filepath.Dir(it.Path)
			}
			return it.Path
		}
		parent := filepath.Dir(it.Path)
		if _, ok := parseSeasonDirName(filepath.Base(parent)); ok {
			return filepath.Dir(parent)
		}
		return parent
	}
	for _, it := range items {
		if it.Type != "电视剧" {
			g := &group{tv: false, members: []ScrapeItem{it}}
			groups = append(groups, g)
			continue
		}
		root := showRootOf(it)
		g := groupIdx[root]
		if g == nil {
			g = &group{root: root, tv: true}
			groupIdx[root] = g
			groups = append(groups, g)
		}
		g.members = append(g.members, it)
	}
	out := make([]ScrapeItem, 0, len(items))
	for _, g := range groups {
		if !g.tv || len(g.members) < 2 {
			out = append(out, g.members...)
			continue
		}
		var showRoot, seasonDirs, others []ScrapeItem
		var files []ScrapeItem
		for _, it := range g.members {
			switch {
			case it.TargetType == "dir" && it.Season == nil:
				showRoot = append(showRoot, it)
			case it.TargetType == "dir" && it.Season != nil:
				seasonDirs = append(seasonDirs, it)
			case it.TargetType == "file":
				files = append(files, it)
			default:
				others = append(others, it)
			}
		}
		if strings.EqualFold(strings.TrimSpace(mode), "force_all") {
			out = append(out, showRoot...)
			out = append(out, others...)
			out = append(out, seasonDirs...)
			out = append(out, files...)
		} else {
			out = append(out, others...)
			out = append(out, seasonDirs...)
			out = append(out, files...)
			out = append(out, showRoot...)
		}
	}
	return out
}

// runScrape 是旧宿主/桥不可用时的 REST 回退实现（需要管理员配置 api_url 与 api_token）。
func (p *Plugin) runScrape(ctx context.Context, items []ScrapeItem, apiURL, token string) []scrapeResult {
	out := make([]scrapeResult, 0, len(items))
	client := &http.Client{}
	endpoint := strings.TrimRight(apiURL, "/") + scrapeAPIEndpoint
	mode := effectiveScrapeMode(p.currentConfig())
	for _, it := range items {
		if ctx != nil && ctx.Err() != nil {
			pluginsdk.LogWarn("LibraryScraper REST 刮削已取消或超时，停止后续目标", map[string]any{"processed": len(out)})
			break
		}
		res := scrapeResult{Path: it.Path}
		body := p.buildScrapeBody(ctx, it, mode)
		raw, merr := json.Marshal(body)
		if merr != nil {
			res.Message = "构造刮削请求失败: " + merr.Error()
			out = append(out, res)
			continue
		}
		reqCtx, cancel := ensureDeadline(ctx, defaultRunTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			cancel()
			res.Message = err.Error()
			out = append(out, res)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("X-API-KEY", token)
		}
		resp, derr := client.Do(req)
		cancel()
		if derr != nil {
			res.Message = derr.Error()
			pluginsdk.LogWarn("LibraryScraper REST 刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		rawBody, rerr := io.ReadAll(io.LimitReader(resp.Body, maxScrapeBody))
		_ = resp.Body.Close()
		if rerr != nil {
			res.Message = "读取宿主响应失败: " + rerr.Error()
			pluginsdk.LogWarn("LibraryScraper REST 刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		res.Response = truncateText(strings.TrimSpace(string(rawBody)), 4096)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			res.Message = fmt.Sprintf("宿主返回 HTTP %d: %s", resp.StatusCode, truncateText(res.Response, 300))
			pluginsdk.LogWarn("LibraryScraper REST 刮削目标失败", map[string]any{"path": it.Path, "status": resp.StatusCode, "message": res.Message})
			out = append(out, res)
			continue
		}
		var env scrapeEnvelope
		if uerr := json.Unmarshal(rawBody, &env); uerr != nil {
			res.Message = "宿主响应不是有效 JSON: " + truncateText(string(rawBody), 200)
			pluginsdk.LogWarn("LibraryScraper REST 刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		if env.Success != nil && !*env.Success {
			res.Message = env.Message
			if res.Message == "" {
				res.Message = "宿主刮削失败（未返回原因）"
			}
			pluginsdk.LogWarn("LibraryScraper REST 刮削目标失败", map[string]any{"path": it.Path, "message": res.Message})
			out = append(out, res)
			continue
		}
		res.OK = true
		res.Message = env.Message
		pluginsdk.LogInfo("LibraryScraper REST 刮削目标完成", map[string]any{
			"path": it.Path, "type": it.Type, "target_type": it.TargetType,
			"media_source": body.MediaSource, "media_id": body.MediaID, "mode": mode,
			"season": ptrIntValue(body.Season), "episode": ptrIntValue(body.Episode), "episode_group": it.EpisodeGroup,
		})
		out = append(out, res)
	}
	return out
}

// runScrapeBridge 通过宿主受控本地刮削桥（media.scrape.local.v1）执行，无需 API Token 或宿主地址。
func (p *Plugin) runScrapeBridge(ctx context.Context, items []ScrapeItem) []scrapeResult {
	out := make([]scrapeResult, 0, len(items))
	h := p.currentHost()
	cfg := p.currentConfig()
	mode := effectiveScrapeMode(cfg)
	items = orderBridgeItems(items, cfg.Mode)
	for _, it := range items {
		if ctx != nil && ctx.Err() != nil {
			pluginsdk.LogWarn("LibraryScraper 桥刮削已取消或超时，停止后续目标", map[string]any{"processed": len(out)})
			break
		}
		res := scrapeResult{Path: it.Path}
		if h == nil {
			res.Message = "宿主桥未连接"
			out = append(out, res)
			continue
		}
		req := p.buildLocalScrapeRequest(ctx, it, mode)
		reqCtx, cancel := ensureDeadline(ctx, defaultRunTimeout)
		resp, err := h.ScrapeLocalMedia(reqCtx, req)
		cancel()
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				res.Message = "刮削任务已取消或超时: " + err.Error()
			} else {
				res.Message = "宿主本地刮削桥调用失败: " + err.Error()
			}
			pluginsdk.LogWarn("LibraryScraper 桥刮削目标失败", map[string]any{"path": it.Path, "error": err.Error()})
			out = append(out, res)
			continue
		}
		if resp == nil {
			res.Message = "宿主本地刮削未返回有效结果"
			pluginsdk.LogWarn("LibraryScraper 桥刮削目标失败", map[string]any{"path": it.Path, "error": res.Message})
			out = append(out, res)
			continue
		}
		res.Response = summarizeLocalScrapeResponse(resp)
		if !resp.Success {
			res.Message = resp.Message
			if res.Message == "" {
				res.Message = "宿主刮削失败（未返回原因）"
			}
			pluginsdk.LogWarn("LibraryScraper 桥刮削目标失败", map[string]any{"path": it.Path, "message": res.Message})
			out = append(out, res)
			continue
		}
		res.OK = true
		res.Message = resp.Message
		if res.Message == "" {
			res.Message = "刮削完成"
		}
		pluginsdk.LogInfo("LibraryScraper 桥刮削目标完成", map[string]any{
			"path": it.Path, "type": it.Type, "target_type": it.TargetType,
			"media_source": req.MediaSource, "media_id": req.MediaID, "mode": mode,
			"season": ptrIntValue(req.Season), "episode": ptrIntValue(req.Episode), "episode_group": it.EpisodeGroup,
			"written": len(resp.WrittenFiles), "skipped": len(resp.SkippedFiles), "warnings": len(resp.Warnings),
		})
		out = append(out, res)
	}
	return out
}

func summarizeLocalScrapeResponse(resp *pluginsdk.LocalMediaScrapeResponse) string {
	if resp == nil {
		return ""
	}
	summary := map[string]any{
		"success":           resp.Success,
		"message":           resp.Message,
		"mode":              resp.Mode,
		"written_files":     resp.WrittenFiles,
		"skipped_files":     resp.SkippedFiles,
		"warnings":          resp.Warnings,
		"errors":            resp.Errors,
		"nfo_path":          resp.NFOPath,
		"nfo_files":         resp.NFOFiles,
		"poster_path":       resp.PosterPath,
		"poster_downloaded": resp.PosterDownloaded,
		"media":             resp.Media,
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return ""
	}
	return truncateText(string(raw), 4096)
}

func ptrIntValue(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

// filterExistingEpisodeTargets 在非 force_all 模式下跳过单集 NFO 与缩略图都已存在的单集文件目标，
// 避免对已完整刮削的剧集重复发起桥请求；剧集/季目录目标仍保留（宿主会快速跳过已存在资产）。
func filterExistingEpisodeTargets(items []ScrapeItem, mode string) ([]ScrapeItem, int) {
	if strings.EqualFold(strings.TrimSpace(mode), "force_all") {
		return items, 0
	}
	out := make([]ScrapeItem, 0, len(items))
	skipped := 0
	for _, it := range items {
		if it.Type == "电视剧" && it.TargetType == "file" {
			base := strings.TrimSuffix(it.Path, filepath.Ext(it.Path))
			if fileExists(base+".nfo") && fileExists(base+"-thumb.jpg") {
				skipped++
				continue
			}
		}
		out = append(out, it)
	}
	return out, skipped
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func ensureDeadline(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}

func truncateText(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
