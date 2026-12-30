package main

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// isCompleted 完成状态优先使用 completed 字段；缺省时按 qB/TR 原始任务的
// progress/amount_left 与下载器状态判断，保持上游 seed-upload-after-seed 的下载器字段语义。
func isCompleted(task map[string]any) bool {
	if v, ok := task["completed"]; ok && v != nil {
		return anyBool(v)
	}
	progress := anyFloat(task["progress"])
	amountRaw, hasAmount := task["amount_left"]
	amount := anyFloat(amountRaw)
	if progress >= 99.99 && (!hasAmount || amount <= 0) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(anyString(task["state"]))) {
	case "seeding", "completed", "stalledup", "uploading":
		return true
	}
	return false
}

// seedingSeconds 尽量还原真实保种时长。有明确做种秒数时优先使用；上游兼容
// seed_hours/seeding_seconds/seed_seconds/seedTime/seeding_time/secondsSeeding。
// 第二个返回值表示任务是否显式给出了做种时长，避免把 0 秒误当成“缺失”。
func seedingSeconds(task map[string]any) (float64, bool) {
	for _, key := range []string{"seed_hours", "seeding_seconds", "seed_seconds", "seedTime", "seeding_time", "secondsSeeding"} {
		v, ok := task[key]
		if !ok || v == nil {
			continue
		}
		n, valid := parseFloatOK(v)
		if !valid || n < 0 {
			continue
		}
		if key == "seed_hours" {
			n *= 3600
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			continue
		}
		return n, true
	}
	return 0, false
}

// completedTimestamp 获取完成时间（Unix 秒）；兼容 qB/TR/旧快照字段。
func completedTimestamp(task map[string]any) int64 {
	for _, key := range []string{"completed_on", "completion_on", "doneDate", "completed_at"} {
		v, ok := task[key]
		if !ok || v == nil {
			continue
		}
		if n, valid := parseFloatOK(v); valid && n > 0 {
			return int64(n)
		}
	}
	return 0
}

// resolvedSeedSeconds 计算本次展示的保种时长：
// 显式做种时长 > completed_on 推算 > 首次发现时间推算。
func resolvedSeedSeconds(task map[string]any, firstSeen, now int64) float64 {
	if sec, ok := seedingSeconds(task); ok {
		return math.Max(0, sec)
	}
	if done := completedTimestamp(task); done > 0 {
		return math.Max(0, float64(now-done))
	}
	if firstSeen <= 0 {
		firstSeen = now
	}
	return math.Max(0, float64(now-firstSeen))
}

func parseFloatOK(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32:
		f := float64(x)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// addedOn returns a safe positive Unix-second generation marker.  A missing,
// fractional, non-finite, zero or negative value is unusable for a guarded
// downloader delete and therefore returns zero.
func addedOn(task map[string]any) int64 {
	v, ok := task["added_on"]
	if !ok || v == nil {
		return 0
	}
	if n, ok := parseFloatOK(v); ok && n > 0 && n < float64(math.MaxInt64) && math.Trunc(n) == n {
		return int64(n)
	}
	return 0
}

// taskMediaType 优先读取任务自带媒体类型，其次下载元数据；Neo 快照暂无媒体类型
// 时返回空，后续按目录配置推断或保守放行（不会仅凭片名猜测而误跳过）。
func taskMediaType(task map[string]any) string {
	// 上游 _task_media_type 对任务/媒体对象字段只认 movie/tv（大小写不敏感）；
	// 配置行与宿主 GetDownloadContext 的中文别名仍由 normalizeMediaType 单独转换。
	for _, key := range []string{"media_type", "type"} {
		switch v := strings.ToLower(strings.TrimSpace(anyString(task[key]))); v {
		case "movie", "tv":
			return v
		}
	}
	if media, ok := task["media"].(map[string]any); ok {
		for _, key := range []string{"media_type", "type"} {
			switch v := strings.ToLower(strings.TrimSpace(anyString(media[key]))); v {
			case "movie", "tv":
				return v
			}
		}
	}
	return ""
}

// taskSourcePath 对齐上游 _source_path：content_path 优先，缺失时仅用
// save_path + 无路径分隔符的任务名兜底，绝不把包含多任务的共享目录当任务内容。
func taskSourcePath(task map[string]any) string {
	saveRaw, contentRaw := anyString(task["save_path"]), anyString(task["content_path"])
	if (saveRaw != "" && !safePathText(saveRaw)) || (contentRaw != "" && !safePathText(contentRaw)) {
		return ""
	}
	saveRaw, contentRaw = strings.TrimSpace(saveRaw), strings.TrimSpace(contentRaw)
	if contentRaw != "" && !safeAbsolutePath(contentRaw) {
		return ""
	}
	if saveRaw != "" && !safeAbsolutePath(saveRaw) {
		return ""
	}
	save := portableCleanPath(saveRaw)
	content := portableCleanPath(contentRaw)
	if content != "" {
		return content
	}
	name := strings.TrimSpace(anyString(task["name"]))
	if save != "" && name != "" && safeTaskName(name) {
		return path.Join(save, name)
	}
	return ""
}

func safeTaskName(name string) bool {
	return safePathText(name) && name != "." && name != ".." && !strings.ContainsAny(name, `/\\`)
}

func taskKey(downloader, hash string) string {
	return strings.ToLower(strings.TrimSpace(downloader) + "|" + strings.TrimSpace(hash))
}

func tagSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			out[v] = true
		}
	}
	return out
}

func tagsAllowed(c Config, tags []string) bool {
	has := tagSet(tags)
	if c.RequiredTags != "" {
		for _, x := range splitTagValues(c.RequiredTags) {
			if !has[strings.ToLower(x)] {
				return false
			}
		}
	}
	for _, x := range splitTagValues(c.ExcludeTags) {
		if has[strings.ToLower(x)] {
			return false
		}
	}
	return true
}

// matchPair 对齐上游 _pair_meta_for_save_path：
// 先筛出保种目录是 save_path 前缀的行；任务类型已知时优先同行类型，其次不限类型行，
// 最后取保种目录最长者。类型未知时也先匹配最长目录，再由调用方推断/保守放行。
func matchPair(ps []DirPair, save, media string) *DirPair {
	save = portableCleanPath(save)
	if save == "" {
		return nil
	}
	var matched []DirPair
	for _, p := range ps {
		if pathWithinPortable(save, p.SeedRoot) {
			matched = append(matched, p)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	if media != "" {
		var typed, untyped []DirPair
		for _, p := range matched {
			if p.MediaType == media {
				typed = append(typed, p)
			} else if p.MediaType == "" {
				untyped = append(untyped, p)
			}
		}
		if len(typed) > 0 {
			matched = typed
		} else if len(untyped) > 0 {
			matched = untyped
		}
	}
	best := 0
	bestLen := -1
	for i, p := range matched {
		// 目录更长者优先；长度相同时保持配置先后顺序。
		if l := len(portableCleanPath(p.SeedRoot)); l > bestLen {
			best, bestLen = i, l
		}
	}
	p := matched[best]
	return &p
}

// inferMediaTypeFromSavePath 同一保种目录下仅配置了一种媒体类型时才反推，
// 避免多类型混合目录被错误归类。
func inferMediaTypeFromSavePath(save string, ps []DirPair) string {
	save = portableCleanPath(save)
	if save == "" {
		return ""
	}
	types := map[string]bool{}
	for _, p := range ps {
		if p.MediaType != "" && pathWithinPortable(save, p.SeedRoot) {
			types[p.MediaType] = true
		}
	}
	if len(types) != 1 {
		return ""
	}
	for t := range types {
		return t
	}
	return ""
}

func hasTypedPairs(ps []DirPair) bool {
	for _, p := range ps {
		if p.MediaType != "" {
			return true
		}
	}
	return false
}

func mediaTypeAllowed(media, rowMedia string) bool {
	if rowMedia == "" || media == "" {
		return true
	}
	return media == rowMedia
}

func pathKey(p string) string {
	q := portableCleanPath(p)
	if isWindowsAbsPath(q) {
		return strings.ToLower(q)
	}
	return q
}

func isWindowsAbsPath(p string) bool {
	p = portableCleanPath(p)
	return len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && p[2] == '/'
}

func pathWithinPortable(p, root string) bool {
	p, root = pathKey(p), pathKey(root)
	if p == "" || root == "" {
		return false
	}
	root = strings.TrimRight(root, "/")
	if root == "" && strings.HasPrefix(p, "/") {
		return true
	}
	return p == root || strings.HasPrefix(p, root+"/")
}

func pathEqualPortable(a, b string) bool {
	a, b = pathKey(a), pathKey(b)
	return a != "" && a == b
}

func relativeWithin(source, root string) string {
	source, root = portableCleanPath(source), strings.TrimRight(portableCleanPath(root), "/")
	if source == "" || root == "" || pathEqualPortable(source, root) {
		return ""
	}
	if isWindowsAbsPath(source) || isWindowsAbsPath(root) {
		if !strings.HasPrefix(strings.ToLower(source), strings.ToLower(root)+"/") {
			return ""
		}
		return source[len(root)+1:]
	} else if !strings.HasPrefix(source, root+"/") {
		return ""
	}
	// Slice the original cleaned spelling, not pathKey: pathKey deliberately
	// folds Windows paths for comparison, but destination names must retain case.
	return strings.TrimPrefix(source, root+"/")
}

func hasDotDotSegment(raw string) bool {
	raw = strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// planMove 是移动前的纯安全规划，对齐上游 _move_task_files 的关键约束：
// 源必须位于保种目录和任务保存目录内、不得是根/保存目录本身、目标保留相对层级，
// 源/目标不得相同或互相包含。真实路径穿越、符号链接与冲突仍由宿主 MoveStorage 二次校验。
func planMove(source, seedRoot, uploadRoot, savePath string) (string, string) {
	sourceRaw, seedRaw, uploadRaw, saveRaw := source, seedRoot, uploadRoot, savePath
	if !safePathText(sourceRaw) || !safePathText(seedRaw) || !safePathText(uploadRaw) || !safePathText(saveRaw) {
		return "", "路径包含 NUL 或换行，拒绝移动"
	}
	sourceRaw, seedRaw, uploadRaw, saveRaw = strings.TrimSpace(sourceRaw), strings.TrimSpace(seedRaw), strings.TrimSpace(uploadRaw), strings.TrimSpace(saveRaw)
	if sourceRaw == "" {
		return "", "任务源路径为空"
	}
	if hasDotDotSegment(sourceRaw) || hasDotDotSegment(seedRaw) || hasDotDotSegment(uploadRaw) || hasDotDotSegment(saveRaw) {
		return "", "路径包含 .. 穿越段，拒绝移动"
	}
	if !safeAbsolutePath(sourceRaw) || !safeAbsolutePath(seedRaw) || !safeAbsolutePath(uploadRaw) || (saveRaw != "" && !safeAbsolutePath(saveRaw)) {
		return "", "移动路径必须为绝对路径"
	}
	src, seed, upload, save := portableCleanPath(sourceRaw), portableCleanPath(seedRaw), portableCleanPath(uploadRaw), portableCleanPath(saveRaw)
	if seed == "" || upload == "" || isFilesystemRoot(src) || isFilesystemRoot(seed) || isFilesystemRoot(upload) {
		return "", "拒绝移动文件系统根目录"
	}
	if pathEqualPortable(src, seed) || (save != "" && pathEqualPortable(src, save)) {
		return "", "拒绝移动保种根目录或任务保存目录本身"
	}
	if !pathWithinPortable(src, seed) {
		return "", "源路径不在保种目录内"
	}
	if save != "" && !pathWithinPortable(src, save) {
		return "", "源路径不在任务保存目录内"
	}
	if pathWithinPortable(src, upload) {
		return "", "源路径位于上传目录内，拒绝移动"
	}
	rel := relativeWithin(src, seed)
	if rel == "" || rel == "." || strings.HasPrefix(rel, "../") {
		return "", "无法计算保种目录内的相对路径"
	}
	dest := path.Join(upload, rel)
	if !pathWithinPortable(dest, upload) || pathEqualPortable(dest, upload) {
		return "", "目标路径不在上传目录内"
	}
	if pathEqualPortable(src, dest) {
		return "", "目标与源路径相同"
	}
	if pathWithinPortable(dest, src) || pathWithinPortable(src, dest) {
		return "", "目标与源路径存在包含关系，拒绝移动"
	}
	return dest, ""
}

// gcTaskStates 清理已从下载器消失的任务状态。严格对齐上游：
//   - 只清理本次成功读取的下载器；读取失败/未选中的下载器状态保留；
//   - 仍存在的任务保留；
//   - moved 状态在联动清理未完成时始终保留，避免移动后删种导致状态/清理丢失；
//   - moved 且 cleanup=done 的已完成状态按最近更新时间仅保留上限条。
func gcTaskStates(states map[string]TaskState, readable map[string]bool, live map[string]bool) int {
	removed := 0
	type stateRef struct {
		key string
		st  TaskState
	}
	movedDone := make([]stateRef, 0)
	for key, st := range states {
		dl := strings.ToLower(strings.TrimSpace(st.Downloader))
		if dl == "" {
			if name, _, ok := strings.Cut(key, "|"); ok {
				dl = strings.ToLower(strings.TrimSpace(name))
			}
		}
		if !readable[dl] || live[strings.ToLower(key)] {
			continue
		}
		if st.Stage == "moved" {
			if st.Cleanup == "done" {
				movedDone = append(movedDone, stateRef{key: key, st: st})
			}
			continue
		}
		delete(states, key)
		removed++
	}
	if len(movedDone) > movedStateKeepLimit {
		sort.SliceStable(movedDone, func(i, j int) bool { return movedDone[i].st.UpdatedAt > movedDone[j].st.UpdatedAt })
		for _, ref := range movedDone[movedStateKeepLimit:] {
			delete(states, ref.key)
			removed++
		}
	}
	return removed
}

// ---- 整理历史联动删除匹配 ----

var episodeNamePattern = regexp.MustCompile(`(?i)(?:^|[.\s_\-\[\(])(?:s\d{1,2}[.\s_\-]?e\d{1,3}|e\d{2,3})(?:$|[.\s_\-\]\)])`)

func strictPrefixMatch(candidate, key string) bool {
	if candidate == "" || key == "" || !strings.HasPrefix(candidate, key) {
		return false
	}
	if len(candidate) == len(key) {
		return true
	}
	rest := []rune(candidate[len(key):])
	if len(rest) == 0 {
		return true
	}
	return !(unicode.IsLetter(rest[0]) || unicode.IsDigit(rest[0]))
}

func isLocalHardlinkHistory(e pluginsdk.TransferHistoryEntry) bool {
	mode := strings.ToLower(strings.TrimSpace(e.Mode))
	if mode != "link" && mode != "hardlink" {
		return false
	}
	srcStorage := strings.ToLower(strings.TrimSpace(e.SrcStorage))
	if srcStorage != "" && srcStorage != "local" {
		return false
	}
	return true
}

func historyFallbackKeys(st TaskState) []string {
	keys := []string{}
	name := strings.TrimSpace(st.Name)
	if name != "" && !episodeNamePattern.MatchString(name) {
		keys = append(keys, name)
	}
	base := path.Base(portableCleanPath(st.SourcePath))
	if base != "" && base != "." && base != "/" && base != name && !episodeNamePattern.MatchString(base) {
		keys = append(keys, base)
	}
	return keys
}

func historySourceMatches(e pluginsdk.TransferHistoryEntry, st TaskState, seedRoots []string) bool {
	if !isLocalHardlinkHistory(e) {
		return false
	}
	src := portableCleanPath(e.SrcPath)
	if src == "" {
		return false
	}
	inRoot := false
	for _, root := range seedRoots {
		if pathWithinPortable(src, root) && !pathEqualPortable(src, root) {
			inRoot = true
			break
		}
	}
	if !inRoot {
		return false
	}
	// 下载 hash 是最强任务标识；两边都有 hash 且不同则绝不交叉删除。
	eh, sh := strings.ToLower(strings.TrimSpace(e.DownloadHash)), strings.ToLower(strings.TrimSpace(st.Hash))
	if eh != "" && sh != "" && eh != sh {
		return false
	}
	source := portableCleanPath(st.SourcePath)
	if source != "" && pathWithinPortable(src, source) {
		return true
	}
	for _, key := range historyFallbackKeys(st) {
		base := path.Base(src)
		if strings.EqualFold(base, key) || strictPrefixMatch(base, key) {
			return true
		}
		for _, seg := range strings.Split(src, "/") {
			if strings.EqualFold(seg, key) || strictPrefixMatch(seg, key) {
				return true
			}
		}
	}
	return false
}

func deleteScopeFlags(scope string) (deleteSrc, deleteDest, deleteSTRM bool) {
	switch scope {
	case "history_source_media_strm":
		return true, true, true
	case "history_source_media":
		return true, true, false
	case "history_media":
		// Neo v1.0.16 起 delete_strm 需显式传入，delete_dest 不再隐式删除 .strm。
		return false, true, true
	default:
		return false, false, false
	}
}

func formatSeedDuration(seconds float64) string {
	if seconds <= 0 {
		return "0 分钟"
	}
	hours := seconds / 3600
	if hours >= 24 {
		return fmt.Sprintf("%.1f 天", hours/24)
	}
	if hours >= 1 {
		return fmt.Sprintf("%.1f 小时", hours)
	}
	return fmt.Sprintf("%.0f 分钟", seconds/60)
}
