package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ScrapeItem 描述一个待刮削目标及其本地 NFO 身份（若存在）。
//
// TargetType 为 "dir"（剧集/季/电影目录）或 "file"（单集媒体文件）：
// 宿主本地刮削对目录只写剧集级/季级资产，单集 NFO 与缩略图需要以单集文件为目标；
// 因此电视剧会同时产生剧集目录、各季目录与单集文件目标。
type ScrapeItem struct {
	Path         string `json:"path"`
	Type         string `json:"type"`
	TargetType   string `json:"target_type"`
	MediaSource  string `json:"media_source,omitempty"`
	MediaID      string `json:"media_id,omitempty"`
	Season       *int   `json:"season,omitempty"`
	Episode      *int   `json:"episode,omitempty"`
	EpisodeGroup string `json:"episode_group,omitempty"`
}

func (p *Plugin) scan() []ScrapeItem { return p.scanWithConfig(p.currentConfig()) }

// scanWithConfig 仅做本地扫描（不访问宿主），按配置根目录发现电影目录、电视剧目录/季目录与单集文件。
// 输出顺序固定为：先所有目录目标（剧集根 → 季目录 → 电影目录），再所有单集文件目标，
// 使宿主在 missing_only 模式下先落盘剧集/季级资产，单集请求即可快速跳过已存在资产。
func (p *Plugin) scanWithConfig(cfg Config) []ScrapeItem {
	ex := splitLines(cfg.ExcludePaths)
	var dirItems []ScrapeItem
	var fileItems []ScrapeItem
	seenDir := map[string]bool{}
	seenFile := map[string]bool{}

	addDir := func(path, mtype string, season *int) {
		key := path + "|" + mtype + "|" + seasonKey(season)
		if seenDir[key] {
			return
		}
		seenDir[key] = true
		src, id := nfoIdentityForTarget(path, mtype)
		it := ScrapeItem{Path: path, Type: mtype, TargetType: "dir", MediaSource: src, MediaID: id}
		if season != nil {
			s := *season
			it.Season = &s
		}
		dirItems = append(dirItems, it)
	}
	addFile := func(path, mtype string, season, episode *int, src, id string) {
		if seenFile[path] {
			return
		}
		seenFile[path] = true
		it := ScrapeItem{Path: path, Type: mtype, TargetType: "file", MediaSource: src, MediaID: id}
		if season != nil {
			s := *season
			it.Season = &s
		}
		if episode != nil {
			e := *episode
			it.Episode = &e
		}
		fileItems = append(fileItems, it)
	}

	for _, line := range splitLines(cfg.ScraperPaths) {
		// 对齐上游：仅当路径行中恰好有一个 # 时按 #媒体类型 后缀切分，避免路径内多个 # 被误截断。
		path := strings.TrimSpace(line)
		forced := ""
		if strings.Count(line, "#") == 1 {
			head, tail, _ := strings.Cut(line, "#")
			path = strings.TrimSpace(head)
			forced = parseForcedType(tail)
		}
		if path == "" {
			continue
		}
		path = filepath.Clean(path)
		info, statErr := os.Stat(path)
		if statErr != nil {
			pluginsdk.LogWarn("LibraryScraper 配置的刮削路径不可访问", map[string]any{"path": path, "error": statErr.Error()})
			continue
		}
		// 上游支持扫描单个媒体文件路径；文件目标按后缀与类型直接收录。
		if !info.IsDir() {
			if isMedia(path) && !isExcluded(path, ex) && !isTrickplay(path) {
				p.collectScannedFile(path, path, forced, addDir, addFile)
			}
			continue
		}
		if isExcluded(path, ex) {
			continue
		}
		walkErr := filepath.WalkDir(path, func(full string, d fs.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			if d.IsDir() {
				// 对齐上游 trickplay 目录排除并提前剪枝，避免深入 Jellyfin 预览缓存目录。
				if full != path && (strings.HasSuffix(strings.ToLower(d.Name()), ".trickplay") || isExcluded(full, ex)) {
					return filepath.SkipDir
				}
				return nil
			}
			if isExcluded(full, ex) || isTrickplay(full) {
				return nil
			}
			if !isMedia(full) {
				return nil
			}
			p.collectScannedFile(full, path, forced, addDir, addFile)
			return nil
		})
		if walkErr != nil {
			pluginsdk.LogWarn("LibraryScraper 扫描目录失败", map[string]any{"path": path, "error": walkErr.Error()})
		}
	}
	out := make([]ScrapeItem, 0, len(dirItems)+len(fileItems))
	out = append(out, dirItems...)
	out = append(out, fileItems...)
	return out
}

func seasonKey(season *int) string {
	if season == nil {
		return "-"
	}
	return strconv.Itoa(*season)
}

func splitLines(s string) []string {
	var out []string
	for _, v := range strings.Split(s, "\n") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// dirTargetAdder / fileTargetAdder 是 scanWithConfig 内部目标收集回调。
type dirTargetAdder func(path, mtype string, season *int)
type fileTargetAdder func(path, mtype string, season, episode *int, src, id string)

func (p *Plugin) collectScannedFile(full, root, forced string, addDir dirTargetAdder, addFile fileTargetAdder) {
	m := detectType(full, root, forced)
	if m == "" || (forced != "" && !matchForcedTypePath(full, root, forced)) {
		return
	}
	if m != "电视剧" {
		parent := filepath.Dir(full)
		// 对齐上游 __get_scrape_item 的扁平目录回退：文件直接平铺在扫描根且根目录无电影 NFO 时，
		// 以单文件为目标，避免同一目录下多部平铺电影被合并成一个根目录目标。
		if full == filepath.Clean(root) || (filepath.Clean(parent) == filepath.Clean(root) && !hasMovieDirNFO(root)) {
			src, id := nfoIdentityForTarget(full, "电影")
			addFile(full, "电影", nil, nil, src, id)
			return
		}
		addDir(parent, "电影", nil)
		return
	}

	parent := filepath.Dir(full)
	parentSeason, parentIsSeason := parseSeasonDirName(filepath.Base(parent))
	showDir := parent
	if parentIsSeason {
		showDir = filepath.Dir(parent)
	}
	// 剧集根目录用于 tvshow.nfo 与剧集级图片；季目录用于季级资产与季级剧集组。
	addDir(showDir, "电视剧", nil)
	if parentIsSeason {
		s := parentSeason
		addDir(parent, "电视剧", &s)
	}
	fs, fe, ok := parseEpisodeFromFilename(filepath.Base(full))
	if !ok || fe == nil {
		pluginsdk.LogWarn("LibraryScraper 单集文件无法识别集号，仅保留目录级刮削", map[string]any{"path": full})
		return
	}
	if fs == nil && parentIsSeason {
		s := parentSeason
		fs = &s
	}
	src, id := nfoIdentityForTarget(showDir, "电视剧")
	addFile(full, "电视剧", fs, fe, src, id)
}

func hasMovieDirNFO(dir string) bool {
	for _, name := range []string{"movie.nfo", filepath.Base(filepath.Clean(dir)) + ".nfo"} {
		if fileExists(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

func parseForcedType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "电影", "movie", "film":
		return "电影"
	case "电视剧", "tv", "series":
		return "电视剧"
	}
	return ""
}

// matchForcedTypePath 对齐上游 __match_forced_type_path：强制类型时，若扫描根下同时存在
// “电影/电视剧”分类目录，则只处理匹配类型的目录。
func matchForcedTypePath(filePath, root, forced string) bool {
	f := parseForcedType(forced)
	if f == "" {
		return true
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(filePath))
	if err != nil {
		return true
	}
	parts := strings.Split(rel, string(os.PathSeparator))
	foundMovie, foundTV := false, false
	for _, part := range parts {
		switch strings.TrimSpace(part) {
		case "电影":
			foundMovie = true
		case "电视剧":
			foundTV = true
		}
	}
	if !foundMovie && !foundTV {
		return true
	}
	if f == "电影" {
		return foundMovie
	}
	return foundTV
}

func isExcluded(full string, ex []string) bool {
	cleanFull := filepath.Clean(full)
	for _, e := range ex {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		cleanE := filepath.Clean(e)
		if rel, err := filepath.Rel(cleanE, cleanFull); err == nil {
			if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
				return true
			}
		} else if cleanFull == cleanE || strings.HasPrefix(cleanFull, cleanE+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func isTrickplay(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.HasSuffix(strings.ToLower(part), ".trickplay") {
			return true
		}
	}
	return false
}

func isMedia(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".wmv", ".ts", ".m2ts", ".rmvb", ".flv", ".webm", ".iso",
		".strm", ".mpg", ".mpeg", ".m4v", ".vob", ".asf":
		return true
	}
	return false
}

// detectType 对齐上游“先按文件名/路径识别媒体类型，再回退到根目录下分类层推断”的优先级。
// 修复旧实现仅按路径子串判断导致不含“电视剧/TV”目录名的剧集目录被默认当作电影的问题。
func detectType(path, root, forced string) string {
	if f := parseForcedType(forced); f != "" {
		return f
	}
	base := filepath.Base(path)
	// 1. 文件名带明确季集/集号标记：与 MetaInfoPath 的电视剧识别优先一致。
	if _, _, ok := parseEpisodeFromFilename(base); ok {
		return "电视剧"
	}
	// 2. 扫描根相对目录中的精确分类层名称（避免子串误伤，兼容大小写英文目录）。
	dirParts := []string(nil)
	if rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path)); err == nil {
		relParts := strings.Split(rel, string(os.PathSeparator))
		if len(relParts) > 1 {
			dirParts = relParts[:len(relParts)-1]
		}
	}
	for _, part := range dirParts {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "电视剧", "tv", "series", "shows":
			return "电视剧"
		}
	}
	for _, part := range dirParts {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "电影", "movie", "movies":
			return "电影"
		}
	}
	// 3. 位于显式季目录下的媒体文件同样视为电视剧。
	if _, ok := parseSeasonDirName(filepath.Base(filepath.Dir(path))); ok {
		return "电视剧"
	}
	return "电影"
}

// ==================== 季号 / 季集解析 ====================

var (
	reSeasonDirTier1 = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^season[\s._-]*(\d{1,4})$`),
		regexp.MustCompile(`(?i)^s(\d{1,2})$`),
		regexp.MustCompile(`^第\s*(\d{1,4})\s*季$`),
	}
	reSeasonDirTier2 = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^season[\s._-]*(\d{1,4})[\s._\-\[\(（【].+$`),
		regexp.MustCompile(`(?i)^s(\d{1,2})[\s._\-\[\(（【].+$`),
		regexp.MustCompile(`^第\s*(\d{1,4})\s*季[\s._\-\[\(（【].+$`),
	}
	reSpecialDirTier2 = regexp.MustCompile(`(?i)^(?:specials|sps?)[\s._\-\[\(（【].+$`)

	reFilenameSE      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[\s._-]*e(\d{1,3})(?:[^0-9]|$)`)
	reFilenameSxE     = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{1,2})x(\d{1,3})(?:[^0-9]|$)`)
	reFilenameCN      = regexp.MustCompile(`第\s*(\d{1,4})\s*季.*?第\s*(\d{1,4})\s*集`)
	reFilenameSeason  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})(?:[^0-9a-z]|$)`)
	reFilenameEpisode = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:e|ep)[\s._-]*(\d{1,3})(?:[^0-9]|$)`)
	reFilenameCNEp    = regexp.MustCompile(`第\s*(\d{1,4})\s*集`)
)

// parseSeasonDirName 识别季目录名（Season 01 / S01 / 第1季 / Specials，兼容带发布后缀的季目录）。
func parseSeasonDirName(name string) (int, bool) {
	n := strings.TrimSpace(name)
	if n == "" {
		return 0, false
	}
	lower := strings.ToLower(n)
	switch lower {
	case "specials", "special", "sp", "sps":
		return 0, true
	}
	for _, re := range reSeasonDirTier1 {
		if m := re.FindStringSubmatch(n); len(m) == 2 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				return v, true
			}
		}
	}
	for _, re := range reSeasonDirTier2 {
		if m := re.FindStringSubmatch(n); len(m) == 2 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				return v, true
			}
		}
	}
	if reSpecialDirTier2.MatchString(n) {
		return 0, true
	}
	return 0, false
}

// parseEpisodeFromFilename 从单集文件名解析季号（可选）与集号。
// 支持 S01E02 / S01.E02 / 1x02 / 第1季第2集 / E02 / EP02 / 第2集；找不到集号时返回 ok=false。
func parseEpisodeFromFilename(name string) (*int, *int, bool) {
	if m := reFilenameSE.FindStringSubmatch(name); len(m) == 3 {
		s, err1 := strconv.Atoi(m[1])
		e, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil {
			return &s, &e, true
		}
	}
	if m := reFilenameSxE.FindStringSubmatch(name); len(m) == 3 {
		s, err1 := strconv.Atoi(m[1])
		e, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil {
			return &s, &e, true
		}
	}
	if m := reFilenameCN.FindStringSubmatch(name); len(m) == 3 {
		s, err1 := strconv.Atoi(m[1])
		e, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil {
			return &s, &e, true
		}
	}
	var season *int
	if m := reFilenameSeason.FindStringSubmatch(name); len(m) == 2 {
		if s, err := strconv.Atoi(m[1]); err == nil {
			season = &s
		}
	}
	if m := reFilenameEpisode.FindStringSubmatch(name); len(m) == 2 {
		if e, err := strconv.Atoi(m[1]); err == nil && e >= 0 {
			return season, &e, true
		}
	}
	if m := reFilenameCNEp.FindStringSubmatch(name); len(m) == 2 {
		if e, err := strconv.Atoi(m[1]); err == nil && e >= 0 {
			return season, &e, true
		}
	}
	return nil, nil, false
}

// ==================== NFO 媒体身份 ====================

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// nfoIdentityForTarget 读取目标目录/文件的 NFO 身份。
// 电视剧目标会沿目标、父目录、祖父目录查找 tvshow.nfo，兼容“剧集根”与“季目录”两种目标。
func nfoIdentityForTarget(target, mtype string) (string, string) {
	info, err := os.Stat(target)
	if err != nil {
		return "", ""
	}
	if !info.IsDir() {
		return parseNFOIdentity(strings.TrimSuffix(target, filepath.Ext(target)) + ".nfo")
	}
	if mtype == "电视剧" {
		seen := map[string]bool{}
		dir := target
		for i := 0; i < 3; i++ {
			if dir == "" || seen[dir] || dir == "." {
				break
			}
			seen[dir] = true
			if src, id := parseNFOIdentity(filepath.Join(dir, "tvshow.nfo")); src != "" && id != "" {
				return src, id
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
		return "", ""
	}
	candidates := []string{
		filepath.Join(target, "movie.nfo"),
		filepath.Join(target, filepath.Base(target)+".nfo"),
	}
	for _, c := range candidates {
		if src, id := parseNFOIdentity(c); src != "" && id != "" {
			return src, id
		}
	}
	return "", ""
}

type nfoUniqueID struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type nfoIdentityDoc struct {
	UniqueIDs []nfoUniqueID `xml:"uniqueid"`
	TMDBID    string        `xml:"tmdbid"`
	IMDBID    string        `xml:"imdbid"`
	TVDBID    string        `xml:"tvdbid"`
	DoubanID  string        `xml:"doubanid"`
	BangumiID string        `xml:"bangumiid"`
	AniListID string        `xml:"anilistid"`
}

// parseNFOIdentity 从 NFO 读取可识别的媒体身份，返回规范化 source（tmdb/imdb/tvdb/douban/bangumi/anilist）与 ID。
func parseNFOIdentity(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxNFOFileBytes))
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return "", ""
	}
	var doc nfoIdentityDoc
	if xml.Unmarshal(data, &doc) != nil {
		return "", ""
	}
	order := []string{"tmdb", "imdb", "tvdb", "douban", "bangumi", "anilist"}
	found := map[string]string{}
	for _, u := range doc.UniqueIDs {
		src, id := normalizeNFOIdentity(u.Type, u.Value)
		if src != "" && found[src] == "" {
			found[src] = id
		}
	}
	legacy := map[string]string{
		"tmdb": doc.TMDBID, "imdb": doc.IMDBID, "tvdb": doc.TVDBID,
		"douban": doc.DoubanID, "bangumi": doc.BangumiID, "anilist": doc.AniListID,
	}
	for _, src := range order {
		if found[src] == "" {
			if _, id := normalizeNFOIdentity(src, legacy[src]); id != "" {
				found[src] = id
			}
		}
	}
	for _, src := range order {
		if id := found[src]; id != "" {
			return src, id
		}
	}
	return "", ""
}

func normalizeSource(raw string) string {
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

func normalizeNFOIdentity(rawSource, rawID string) (string, string) {
	src := normalizeSource(rawSource)
	id := strings.TrimSpace(rawID)
	if src == "" || id == "" {
		return "", ""
	}
	if src == "imdb" {
		norm, ok := normalizeIMDBID(id)
		if !ok {
			return "", ""
		}
		return src, norm
	}
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return "", ""
	}
	return src, strconv.Itoa(n)
}

func normalizeIMDBID(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "tt") {
		digits := s[2:]
		if digits == "" {
			return "", false
		}
		for _, r := range digits {
			if r < '0' || r > '9' {
				return "", false
			}
		}
		return "tt" + digits, true
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return "tt" + s, true
}
