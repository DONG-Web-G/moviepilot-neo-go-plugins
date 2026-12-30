package main

import (
	"regexp"
	"strings"
	"unicode"
)

// parsedMeta 是本插件对上游 MediaInfo/MetaInfo 解析结果的近似投影，
// 仅用于 MediaTitleCacheV2 缓存身份（name/year/type）与传给宿主识别接口的类型提示。
type parsedMeta struct {
	Name string
	Year string
	Type string
}

var (
	reVideoExts = map[string]bool{
		".mkv": true, ".mp4": true, ".avi": true, ".ts": true, ".m2ts": true,
		".mov": true, ".wmv": true, ".flv": true, ".webm": true, ".rmvb": true,
		".m4v": true, ".iso": true, ".mpg": true, ".mpeg": true, ".vob": true,
		".mts": true, ".f4v": true, ".3gp": true, ".divx": true,
	}
	reAudioExts = map[string]bool{
		".flac": true, ".mp3": true, ".wav": true, ".m4a": true, ".ape": true,
		".ogg": true, ".aac": true, ".dsf": true, ".dff": true, ".wv": true,
		".alac": true, ".opus": true, ".cue": true,
	}

	// 年份/分辨率/剧集标记/资源标记（用于确定标题截止位置与类型判定）。
	reYearDigits = regexp.MustCompile(`(?:19|20)\d{2}`)
	reDimension  = regexp.MustCompile(`\d{3,4}\s*[xX×]\s*\d{3,4}`)
	reSxxExx     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s\d{1,2}(?:e\d{1,4})?(?:[^a-z0-9]|$)`)
	reSxxRange   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s\d{1,2}\s*[-~]\s*s?\d{1,2}(?:[^a-z0-9]|$)`)
	reEpisodeE   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:ep|e)\d{1,4}(?:[^a-z0-9]|$)`)
	reSeasonWord = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])season\s*\d{1,2}(?:[^a-z0-9]|$)`)
	reAnimeDash  = regexp.MustCompile(`(?i)(?:^|\s)-\s+\d{1,4}(?:\s|$|[\(\[【])`)
	reBracketEp  = regexp.MustCompile(`[\[【]\d{1,3}(?:v\d)?[\]】]`)
	reCNSeasonEp = regexp.MustCompile(`第\s*\d+\s*[季集]|全\s*\d+\s*集|\d+\s*集全`)
	reExplicitTV = regexp.MustCompile(`(?i)type\s*=\s*(?:tv|tvshow)`)
	reExplicitMV = regexp.MustCompile(`(?i)type\s*=\s*(?:movie|movies)`)

	reResolution = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:2160p|1080p|1080i|720p|480p|576p|4k|8k|uhd)(?:[^a-z0-9]|$)`)
	reSource     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:web-?dl|webrip|web-?rip|blu-?ray|bluray|bdrip|bdremux|remux|hdtv|hdrip|dvdrip|dvdscr|dvd-?rip|hdcam|hdtc|camrip)(?:[^a-z0-9]|$)`)
	reCodec      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:x264|x265|h\.?264|h\.?265|hevc|avc|av1|vp9|10bit|8bit|hdr10\+?|hdr|dovi|dolby\s*vision)(?:[^a-z0-9]|$)`)
	reAudio      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:dts(?:-hd)?|aac|ac3|eac3|truehd|atmos|flac|opus|lpcm|pcm)(?:[^a-z0-9]|$)`)
	reCNSubTag   = regexp.MustCompile(`中英字幕|中英双字|简繁字幕|内封字幕|特效字幕|中字|简中|繁中|国语|粤语|双语|无字`)

	reBracketGroup = regexp.MustCompile(`\[([^\]]*)\]|【([^】]*)】`)
	reParenGroup   = regexp.MustCompile(`\(([^)]*)\)`)
	reBracedTag    = regexp.MustCompile(`\{\[[^\]]*\]\}`)

	reYearOnlyToken = regexp.MustCompile(`^(?:19|20)\d{2}$`)
	reEpToken       = regexp.MustCompile(`(?i)^(?:\d{1,3}(?:v\d)?|s\d{1,2}(?:e\d{1,4})?|ep\d{1,4}|e\d{1,4}|season\s*\d{1,2})$`)
	reResToken      = regexp.MustCompile(`(?i)^(?:2160p|1080p|1080i|720p|480p|576p|4k|8k|uhd|hdr\d*|10bit|8bit)$`)
	reCRCToken      = regexp.MustCompile(`(?i)^[0-9a-f]{8}$`)
	// reBareMediaMarker 匹配“只有季/集标记、没有片名”的解析结果，避免把片名清洗成“第二季”/S01。
	reBareMediaMarker = regexp.MustCompile(`(?i)^(?:第\s*[0-9一二三四五六七八九十百零两]+\s*[季集话話期幕]|全\s*[0-9一二三四五六七八九十百零两]+\s*集|[0-9一二三四五六七八九十百零两]+\s*集全|s\d{1,2}(?:e\d{1,4})?|season\s*\d{1,2}|ep?\d{1,4})$`)
	// reTrailingTitleYear 匹配宿主 title_year 中显式附加的 “ (YYYY)” 年份后缀（如 “示例剧 (2026)”）。
	reTrailingTitleYear = regexp.MustCompile(`\((19|20)(\d{2})\)$`)
)

// stripMediaExtension 去掉常见影视/音频扩展名，返回去扩展后的名称与是否音频。
func stripMediaExtension(name string) (string, bool) {
	trimmed := strings.TrimSpace(name)
	idx := strings.LastIndex(trimmed, ".")
	if idx <= 0 || idx == len(trimmed)-1 {
		return trimmed, false
	}
	ext := strings.ToLower(trimmed[idx:])
	if reVideoExts[ext] {
		return strings.TrimSpace(trimmed[:idx]), false
	}
	if reAudioExts[ext] {
		return strings.TrimSpace(trimmed[:idx]), true
	}
	return trimmed, false
}

// parseTorrentMeta 近似 MoviePilot V3 MetaInfo 对资源名的 name/year/type 解析。
// 说明：本函数只决定缓存身份与识别类型提示；实际识别由宿主 NeoLex/媒体链完成。
func parseTorrentMeta(torrentName string) parsedMeta {
	name, isAudio := stripMediaExtension(torrentName)
	if strings.TrimSpace(name) == "" {
		return parsedMeta{}
	}
	original := name

	// 显式类型标签（上游 {[type=movie]} / {[type=tv]} 语法）优先。
	explicitType := ""
	if reExplicitTV.MatchString(original) {
		explicitType = "电视剧"
	} else if reExplicitMV.MatchString(original) {
		explicitType = "电影"
	}

	// 提取方括号/斜角括号内容，同时用等长（按字节）空格替换，保留字节位置用于标题截止。
	// 注意：必须按字节替换而非 rune 索引，否则中文标题后的年份位置会错位。
	// 先屏蔽 {[...]} 显式媒体标签块（如 {[type=tv]}），与上游 _find_metainfo_python 的剥离一致。
	maskedOriginal := reBracedTag.ReplaceAllStringFunc(original, func(s string) string {
		return strings.Repeat(" ", len(s))
	})
	textBytes := []byte(maskedOriginal)
	bracketContents := make([]string, 0, 4)
	for _, loc := range reBracketGroup.FindAllStringSubmatchIndex(maskedOriginal, -1) {
		content := ""
		if loc[2] >= 0 && loc[3] >= 0 {
			content = maskedOriginal[loc[2]:loc[3]]
		} else if loc[4] >= 0 && loc[5] >= 0 {
			content = maskedOriginal[loc[4]:loc[5]]
		}
		bracketContents = append(bracketContents, strings.TrimSpace(content))
		for i := loc[0]; i < loc[1] && i < len(textBytes); i++ {
			textBytes[i] = ' '
		}
	}
	// 圆括号同样不参与标题文本（但内容仍在 original 中参与年份/类型判定）。
	for _, loc := range reParenGroup.FindAllStringSubmatchIndex(maskedOriginal, -1) {
		for i := loc[0]; i < loc[1] && i < len(textBytes); i++ {
			textBytes[i] = ' '
		}
	}
	text := string(textBytes)

	// 统一分隔符为空格（保留连字符以支持 Spider-Man / 剧集 "- 01" 模式）。
	separatorReplacer := strings.NewReplacer(
		".", " ", "_", " ", "/", " ", "\\", " ", "|", " ", "+", " ", ",", " ", ";", " ", ":", " ", "~", " ",
	)
	text = separatorReplacer.Replace(text)
	text = strings.Join(strings.Fields(text), " ")

	// 年份：在原始串上查找，屏蔽分辨率尺寸（如 1920x1080）避免误判。
	masked := reDimension.ReplaceAllStringFunc(original, func(s string) string {
		return strings.Repeat(" ", len(s))
	})
	yearMatches := findYears(masked)
	year := ""
	yearStopIdx := -1
	if len(yearMatches) > 0 {
		pick := yearMatches[0]
		if len(yearMatches) > 1 && pick.start == 0 {
			// "2001 A Space Odyssey 1968" 之类：忽略开头年份，取后面的真实年份。
			pick = yearMatches[1]
		}
		year = pick.value
		yearStopIdx = pick.start
	}

	// 类型判定（基于原始串，屏蔽尺寸）。
	isTV := reSxxExx.MatchString(masked) || reSxxRange.MatchString(masked) ||
		reEpisodeE.MatchString(masked) || reSeasonWord.MatchString(masked) ||
		reAnimeDash.MatchString(masked) || reBracketEp.MatchString(masked) ||
		reCNSeasonEp.MatchString(masked)

	// 标题截止位置：年份、季集、分辨率、来源、编码、音轨、中文字幕/语音标签中的最早者。
	stopIdx := len(text)
	maskedText := reDimension.ReplaceAllStringFunc(text, func(s string) string {
		return strings.Repeat(" ", len(s))
	})
	consider := func(idx int) {
		if idx >= 0 && idx < stopIdx {
			stopIdx = idx
		}
	}
	if yearStopIdx >= 0 {
		// 年份位于 original 的位置；在 text 中相同位置（等长替换）可直接复用。
		consider(yearStopIdx)
	}
	for _, re := range []*regexp.Regexp{reSxxExx, reSxxRange, reEpisodeE, reSeasonWord, reAnimeDash, reCNSeasonEp, reResolution, reSource, reCodec, reAudio, reCNSubTag} {
		if loc := re.FindStringIndex(maskedText); loc != nil {
			consider(loc[0])
		}
	}

	titleRaw := ""
	if stopIdx > 0 && stopIdx <= len(text) {
		titleRaw = text[:stopIdx]
	}
	titleRaw = strings.Trim(titleRaw, " \t-._:/|~")
	tokens := strings.Fields(titleRaw)

	// 全部为方括号内容（如 [字幕组][剧名][01][1080p]）时，从括号内容中选标题。
	if len(tokens) == 0 {
		tokens = titleTokensFromBrackets(bracketContents)
	}

	parsedName := composeName(tokens)
	parsedType := "未知"
	if explicitType != "" {
		parsedType = explicitType
	} else if isTV {
		parsedType = "电视剧"
	} else if isAudio {
		parsedType = "音乐"
	}
	return parsedMeta{Name: parsedName, Year: year, Type: parsedType}
}

type yearMatch struct {
	start int
	value string
}

// findYears 返回所有合法 4 位年份（1900-2099）及其起始下标，要求前后不邻接数字。
func findYears(s string) []yearMatch {
	locs := reYearDigits.FindAllStringIndex(s, -1)
	out := make([]yearMatch, 0, len(locs))
	for _, loc := range locs {
		if loc[0] > 0 && s[loc[0]-1] >= '0' && s[loc[0]-1] <= '9' {
			continue
		}
		if loc[1] < len(s) && s[loc[1]] >= '0' && s[loc[1]] <= '9' {
			continue
		}
		out = append(out, yearMatch{start: loc[0], value: s[loc[0]:loc[1]]})
	}
	return out
}

// titleTokensFromBrackets 从全括号资源名中挑选标题片段：
// 对每个括号内容先截取“年份/季集/分辨率/来源/编码/音轨/字幕标签”之前的文本（如 [Dune.2021.2160p] → Dune），
// 过滤纯年份/集数/分辨率/CRC 等元数据括号；剩余多个候选时跳过首个（通常是字幕组/发布组），取第二个。
func titleTokensFromBrackets(contents []string) []string {
	candidates := make([]string, 0, len(contents))
	for _, raw := range contents {
		content := strings.TrimSpace(raw)
		if content == "" {
			continue
		}
		normalized := strings.TrimSpace(separatorReplace(content))
		if normalized == "" {
			continue
		}
		// 纯数字/集数/年份/分辨率/CRC 不是标题。
		compact := strings.ReplaceAll(normalized, " ", "")
		if reYearOnlyToken.MatchString(compact) || reEpToken.MatchString(compact) || reResToken.MatchString(compact) || reCRCToken.MatchString(compact) {
			continue
		}
		stop := len(normalized)
		consider := func(idx int) {
			if idx >= 0 && idx < stop {
				stop = idx
			}
		}
		for _, ym := range findYears(normalized) {
			consider(ym.start)
		}
		padded := " " + normalized + " "
		for _, re := range []*regexp.Regexp{reSxxExx, reSxxRange, reEpisodeE, reSeasonWord, reAnimeDash, reCNSeasonEp, reResolution, reSource, reCodec, reAudio, reCNSubTag} {
			if loc := re.FindStringIndex(padded); loc != nil {
				idx := loc[0] - 1
				if idx < 0 {
					idx = 0
				}
				consider(idx)
			}
		}
		prefix := strings.TrimSpace(normalized[:stop])
		if prefix == "" {
			continue
		}
		if !containsLetterOrCJK(prefix) {
			continue
		}
		candidates = append(candidates, prefix)
	}
	if len(candidates) == 0 {
		return nil
	}
	chosen := candidates[0]
	if len(candidates) >= 2 {
		chosen = candidates[1]
	}
	return strings.Fields(chosen)
}

func separatorReplace(s string) string {
	// 与解析主流程相同的分隔符归一（保留连字符）。
	return strings.NewReplacer(
		".", " ", "_", " ", "/", " ", "\\", " ", "|", " ", "+", " ", ",", " ", ";", " ", ":", " ", "~", " ",
	).Replace(s)
}

// composeName 复刻上游 MetaBase.name 的取法：
// 若标题切片中存在“纯中文（可含数字/符号）片段”，取首个连续中文片段（cn_name）；
// 否则取完整英文片名（以空格连接）。注意上游 MetaBase.name 优先 cn_name。
func composeName(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	start := -1
	for i, tok := range tokens {
		if containsCJK(tok) && !containsLatin(tok) {
			start = i
			break
		}
	}
	if start >= 0 {
		seg := make([]string, 0, 4)
		for i := start; i < len(tokens); i++ {
			tok := tokens[i]
			if containsLatin(tok) {
				break
			}
			if containsCJK(tok) || isMostlyDigits(tok) {
				seg = append(seg, tok)
				continue
			}
			break
		}
		if len(seg) > 0 {
			return strings.TrimSpace(strings.Join(seg, " "))
		}
	}
	return strings.TrimSpace(strings.Join(tokens, " "))
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func containsLatin(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func containsLetterOrCJK(s string) bool {
	return containsLatin(s) || containsCJK(s)
}

func isMostlyDigits(s string) bool {
	if s == "" {
		return false
	}
	hasDigit := false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			hasDigit = true
			continue
		}
		if r == '-' || r == '.' || r == '+' || r == '&' {
			continue
		}
		return false
	}
	return hasDigit
}

// cleanFallbackMediaTitle 对宿主“用种子资源名回退 title”的媒体标题做保守清洗。
// 仅当 title 与种子名（历史 torrent_name / 事件 torrent_title）完全一致且非空时，
// 使用本地解析出的片名；解析为空或仅得到季/集标记时保留原值，
// 以近似上游未识别路径的 `metainfo.name or torrent.title`，不修改正常媒体标题。
func cleanFallbackMediaTitle(title, torrentName string) string {
	if strings.TrimSpace(title) == "" {
		return title
	}
	if strings.TrimSpace(torrentName) == "" {
		return title
	}
	if strings.TrimSpace(title) != strings.TrimSpace(torrentName) {
		return title
	}
	name := strings.TrimSpace(parseTorrentMeta(title).Name)
	if name == "" || reBareMediaMarker.MatchString(name) {
		return title
	}
	return name
}

// resolveEventMediaTitle 解析 download.added 的媒体标题（宿主 #562 title_is_fallback）。
//   - title_is_fallback=false（含旧宿主字段缺失）：保持原有保守清洗逻辑（仅 title==torrent_title 时清洗）；
//   - title_is_fallback=true：title 不是真实元数据标题（可能是宿主解析器兜底片名或原始种子名），
//     优先使用 torrent_title 本地解析出的干净片名；解析为空或仅得到季/集标记时保留 title
//     （与上游 `metainfo.name or torrent.title` 一致，不凭空丢弃媒体标题）。
//
// 事件分类仍优先使用媒体身份/tmdbid 与 title_year；本函数只决定剧名标签与识别兜底使用的标题文本。
func resolveEventMediaTitle(title, torrentTitle string, titleIsFallback bool) string {
	if !titleIsFallback {
		return cleanFallbackMediaTitle(title, torrentTitle)
	}
	title = strings.TrimSpace(title)
	if torrentTitle = strings.TrimSpace(torrentTitle); torrentTitle != "" {
		if name := strings.TrimSpace(parseTorrentMeta(torrentTitle).Name); name != "" && !reBareMediaMarker.MatchString(name) {
			return name
		}
	}
	return title
}

// eventRecognizeYear 为题材识别兜底提供年份提示：优先 payload title_year 的 “ (YYYY)” 后缀，
// 其次从 torrent_title 本地解析；都没有时返回空串（旧宿主无 title_year 时行为不变）。
func eventRecognizeYear(titleYear, torrentTitle string) string {
	if m := reTrailingTitleYear.FindStringSubmatch(strings.TrimSpace(titleYear)); len(m) == 3 {
		return m[1] + m[2]
	}
	return strings.TrimSpace(parseTorrentMeta(torrentTitle).Year)
}
