package main

import (
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	pluginID      = "HardDiskGuard"
	pluginVersion = "0.4.8"
	jobID         = "HardDiskGuardJob"

	// defaultDirPairs 与上游 1.7.3 DEFAULT_DIR_PAIRS 一致；插件仍默认未启用且仅预演。
	defaultDirPairs = "电视剧 | tv | /media1/downloads/seed => /media1/downloads/115\n电影 | movie | /media2/downloads/seed => /media2/downloads/115"

	kvStateKey         = "state_v1"
	kvHistoryKey       = "history_v1"
	kvLastRunKey       = "last_run_v1"
	kvLastScheduledKey = "last_scheduled_v1"
	kvConfigBackupKey  = "config_backup_v1"
	kvHandledHistory   = "cleanup_handled_v1"

	historyKeepLimit       = 100
	movedStateKeepLimit    = 200
	handledHistoryLimit    = 1000
	cleanupHistoryMaxPages = 10
	// Neo 宿主 transfer history 过滤分页单页上限为 200（上游 CC 接口为 500）。
	cleanupHistoryPageSize = 200
)

type Config struct {
	Enabled               bool     `json:"enabled"`
	DryRun                bool     `json:"dry_run"`
	NotificationEnabled   bool     `json:"notification_enabled"`
	DashboardWidget       bool     `json:"dashboard_widget"`
	Downloaders           []string `json:"downloaders"`
	DirPairs              string   `json:"dir_pairs"`
	MinSeedHours          int      `json:"min_seed_hours"`
	CheckIntervalMin      int      `json:"check_interval_minutes"`
	RequiredTags          string   `json:"required_tags"`
	ExcludeTags           string   `json:"exclude_tags"`
	RunOnce               bool     `json:"run_once"`
	CleanupHistoryEnabled bool     `json:"cleanup_history_enabled"`
	CleanupDeleteScope    string   `json:"cleanup_delete_scope"`
	CleanupEmptyParents   bool     `json:"cleanup_empty_parents"`
	DeleteTaskAfterMove   bool     `json:"delete_task_after_move"`
}

type DirPair struct {
	Name       string `json:"name"`
	MediaType  string `json:"media_type"`
	SeedRoot   string `json:"seed_root"`
	UploadRoot string `json:"upload_root"`
}

// ConfigBackup 是迁移自上游的配置保护：Neo 插件配置被清空/重装后可一键恢复。
// 备份只存在插件自己的 KV 命名空间，不会读取或写入宿主其他配置。
type ConfigBackup struct {
	SavedAt    string         `json:"saved_at"`
	RestoredAt string         `json:"restored_at,omitempty"`
	Config     map[string]any `json:"config,omitempty"`
}

var cleanupScopes = []string{"history", "history_media", "history_source_media", "history_source_media_strm"}

func defaultConfig() Config {
	return Config{DirPairs: defaultDirPairs, DryRun: true, MinSeedHours: 72, CheckIntervalMin: 30, CleanupDeleteScope: "history_media", CleanupEmptyParents: true}
}

func (c Config) ToMap() map[string]any {
	d := append([]string(nil), c.Downloaders...)
	if d == nil {
		d = []string{}
	}
	scope := c.CleanupDeleteScope
	if scope == "" {
		scope = "history_media"
	}
	return map[string]any{
		"enabled": c.Enabled, "dry_run": c.DryRun, "notification_enabled": c.NotificationEnabled,
		"dashboard_widget": c.DashboardWidget, "downloaders": d, "dir_pairs": c.DirPairs,
		"min_seed_hours": c.MinSeedHours, "check_interval_minutes": c.CheckIntervalMin,
		"required_tags": c.RequiredTags, "exclude_tags": c.ExcludeTags, "run_once": false,
		"cleanup_history_enabled": c.CleanupHistoryEnabled, "cleanup_delete_scope": scope,
		"cleanup_empty_parents": c.CleanupEmptyParents, "delete_task_after_move": c.DeleteTaskAfterMove,
	}
}

// Meaningful 判断配置是否包含用户数据，避免用空配置覆盖已有备份。
func (c Config) Meaningful() bool {
	d := defaultConfig()
	dirPairs := strings.TrimSpace(c.DirPairs)
	return c.Enabled || c.Downloaders != nil && len(c.Downloaders) > 0 ||
		(dirPairs != "" && dirPairs != d.DirPairs) || strings.TrimSpace(c.RequiredTags) != "" ||
		strings.TrimSpace(c.ExcludeTags) != "" || c.NotificationEnabled || c.CleanupHistoryEnabled ||
		c.CleanupEmptyParents != d.CleanupEmptyParents || c.DeleteTaskAfterMove || !c.DryRun || c.DashboardWidget ||
		c.MinSeedHours != d.MinSeedHours || c.CheckIntervalMin != d.CheckIntervalMin ||
		c.CleanupDeleteScope != d.CleanupDeleteScope
}

func parseConfigMap(m map[string]any) (Config, error) {
	c := defaultConfig()
	if m == nil {
		return c, nil
	}
	c.Enabled = mapBool(m, "enabled", c.Enabled)
	c.DryRun = mapBool(m, "dry_run", c.DryRun)
	c.NotificationEnabled = mapBool(m, "notification_enabled", c.NotificationEnabled)
	c.DashboardWidget = mapBool(m, "dashboard_widget", c.DashboardWidget)
	downloaders, err := configText(m, "downloaders")
	if err != nil {
		return c, err
	}
	c.Downloaders = splitTagValues(downloaders)
	if c.DirPairs, err = configDirPairs(m); err != nil {
		return c, err
	}
	c.MinSeedHours = mapInt(m, "min_seed_hours", c.MinSeedHours)
	c.CheckIntervalMin = mapInt(m, "check_interval_minutes", c.CheckIntervalMin)
	if c.RequiredTags, err = configText(m, "required_tags"); err != nil {
		return c, err
	}
	if c.ExcludeTags, err = configText(m, "exclude_tags"); err != nil {
		return c, err
	}
	c.RunOnce = mapBool(m, "run_once", false)
	c.CleanupHistoryEnabled = mapBool(m, "cleanup_history_enabled", c.CleanupHistoryEnabled)
	c.CleanupDeleteScope = strings.ToLower(strings.TrimSpace(mapString(m, "cleanup_delete_scope", c.CleanupDeleteScope)))
	c.CleanupEmptyParents = mapBool(m, "cleanup_empty_parents", c.CleanupEmptyParents)
	c.DeleteTaskAfterMove = mapBool(m, "delete_task_after_move", c.DeleteTaskAfterMove)
	if c.MinSeedHours < 1 {
		return c, errors.New("最短保种时间必须不小于 1 小时")
	}
	if c.CheckIntervalMin < 5 {
		return c, errors.New("检查间隔必须不小于 5 分钟")
	}
	if c.CheckIntervalMin > math.MaxInt64/int(time.Minute) {
		return c, errors.New("检查间隔过大")
	}
	if c.CleanupDeleteScope == "" {
		c.CleanupDeleteScope = "history_media"
	}
	if !validCleanupScope(c.CleanupDeleteScope) {
		return c, fmt.Errorf("联动删除范围无效: %s", c.CleanupDeleteScope)
	}
	return c, nil
}

func validCleanupScope(scope string) bool {
	for _, s := range cleanupScopes {
		if s == scope {
			return true
		}
	}
	return false
}

// configDirPairs 只在新版字段缺失时迁移旧配置，显式清空不得复活旧目录。
// 旧版优先使用 path_mappings，否则按原顺序配对；不能跳过无效项后错位配对。
func configDirPairs(m map[string]any) (string, error) {
	if _, ok := m["dir_pairs"]; ok {
		raw, err := configText(m, "dir_pairs")
		if err != nil {
			return "", err
		}
		_, err = parseDirPairs(raw)
		return raw, err
	}
	lines, err := legacyLines(m, "path_mappings")
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		seeds, err := legacyLines(m, "seed_paths")
		if err != nil {
			return "", err
		}
		uploads, err := legacyLines(m, "upload_paths")
		if err != nil {
			return "", err
		}
		if len(seeds) != len(uploads) {
			return "", errors.New("旧配置 seed_paths 和 upload_paths 必须逐项对应")
		}
		for i, seed := range seeds {
			lines = append(lines, seed+" => "+uploads[i])
		}
	}
	if len(lines) == 0 {
		// 上游 _normalize_config 在无 dir_pairs 且无可迁移旧映射时保留默认目录对；
		// 显式 dir_pairs="" 仍在上文原样返回空，不复活默认值。
		return defaultDirPairs, nil
	}
	pairs, err := parseDirPairs(strings.Join(lines, "\n"))
	if err != nil {
		return "", err
	}
	for i, p := range pairs {
		lines[i] = p.SeedRoot + " => " + p.UploadRoot
	}
	return strings.Join(lines, "\n"), nil
}

func legacyLines(m map[string]any, key string) ([]string, error) {
	raw, err := configText(m, key)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.FieldsFunc(raw, valueSeparator) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.ContainsAny(line, "|｜") || (key != "path_mappings" && !safeAbsolutePath(line)) {
			return nil, fmt.Errorf("旧配置 %s 第 %d 项不是有效的绝对路径", key, len(lines)+1)
		}
		lines = append(lines, line)
	}
	return lines, nil
}

var dirPairSeparator = regexp.MustCompile(`=>|->|=`)

func parseDirPairs(raw string) ([]DirPair, error) {
	var out []DirPair
	seen := map[string]bool{}
	text := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p, err := parseDirPair(line)
		if err != nil {
			return nil, fmt.Errorf("目录对应第 %d 行：%w", i+1, err)
		}
		key := pathKey(p.SeedRoot) + "|" + p.MediaType
		if seen[key] {
			return nil, fmt.Errorf("目录对应第 %d 行：保种目录与媒体类型存在重复映射", i+1)
		}
		// 保种目录之间允许嵌套或按媒体类型复用；任何行的输出都不能重新进入保种范围。
		for _, prev := range out {
			if pathsOverlapPortable(p.SeedRoot, prev.UploadRoot) || pathsOverlapPortable(p.UploadRoot, prev.SeedRoot) {
				return nil, fmt.Errorf("目录对应第 %d 行：保种目录与其他行上传目录相同或互相包含", i+1)
			}
		}
		seen[key] = true
		out = append(out, p)
	}
	return out, nil
}

func parseDirPair(line string) (DirPair, error) {
	var p DirPair
	parts := dirPairSeparator.Split(line, 3)
	if len(parts) != 2 || strings.ContainsAny(parts[1], "|｜") || strings.ContainsRune(line, 0) {
		return p, errors.New("每行仅允许一组「名称 | 媒体类型 | 保种目录 => 上传目录」，不能包含 NUL")
	}
	fields := strings.Split(strings.ReplaceAll(parts[0], "｜", "|"), "|")
	cleanFields := make([]string, 0, len(fields))
	for _, field := range fields {
		if field = strings.TrimSpace(field); field != "" {
			cleanFields = append(cleanFields, field)
		}
	}
	fields = cleanFields
	if len(fields) == 0 {
		return p, errors.New("缺少保种目录")
	}
	switch len(fields) {
	case 1:
	case 2:
		if isEnglishMediaKeyword(fields[0]) {
			p.MediaType = normalizeMediaType(fields[0])
		} else {
			p.Name = fields[0]
		}
	case 3:
		p.Name = fields[0]
		p.MediaType = normalizeMediaType(fields[1])
		if fields[1] != "" && p.MediaType == "" {
			return p, errors.New("媒体类型无效，请填写 movie、tv 或留空")
		}
	default:
		return p, errors.New("保种目录前只能填写名称和媒体类型")
	}
	if strings.ContainsAny(p.Name, `/\`) || p.Name == ".." || p.Name == "." {
		return p, errors.New("名称位置不能填写路径")
	}
	src, dst := fields[len(fields)-1], strings.TrimSpace(parts[1])
	if !safeAbsolutePath(src) || !safeAbsolutePath(dst) {
		return p, errors.New("保种目录和上传目录必须是非根绝对路径，不能包含 .. 穿越段")
	}
	p.SeedRoot, p.UploadRoot = portableCleanPath(src), portableCleanPath(dst)
	if pathsOverlapPortable(p.SeedRoot, p.UploadRoot) {
		return p, errors.New("保种目录与上传目录不能相同或互相包含")
	}
	return p, nil
}

func isEnglishMediaKeyword(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "movie", "film", "tv", "series", "show":
		return true
	}
	return false
}

func portableCleanPath(p string) string {
	// 与上游 _norm_path 一样由 path.Clean 收敛无害的 "." 段；调用方安全校验
	// 仍在 Clean 前拒绝 ".." 穿越段，避免把越界路径洗成看似安全的路径。
	if !safePathText(p) {
		return ""
	}
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

func safePathText(p string) bool {
	return !strings.ContainsRune(p, 0) && !strings.ContainsAny(p, "\r\n")
}

// safeAbsolutePath validates the raw spelling before any Clean operation.
// Cleaning first would silently turn traversal input into an unrelated safe path.
func safeAbsolutePath(p string) bool {
	if !safePathText(p) || hasDotSegment(p, "..") || !isPortableAbsPath(p) {
		return false
	}
	clean := portableCleanPath(p)
	return clean != "" && !isFilesystemRoot(clean)
}

func pathsOverlapPortable(a, b string) bool {
	return pathWithinPortable(a, b) || pathWithinPortable(b, a)
}

func hasDotSegment(raw, want string) bool {
	raw = strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(raw, "/") {
		if seg == want {
			return true
		}
	}
	return false
}

func valueSeparator(r rune) bool {
	return r == ',' || r == '，' || r == '\n' || r == '\r'
}

// configText accepts the host's string and list encodings without fmt.Sprint-ing
// arbitrary maps/booleans into a path or tag value.
func configText(m map[string]any, key string) (string, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", nil
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), nil
	case []string:
		return strings.Join(x, "\n"), nil
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return "", fmt.Errorf("配置 %s 含有非字符串项", key)
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, "\n"), nil
	default:
		return "", fmt.Errorf("配置 %s 类型无效", key)
	}
}

// Neo runs in Linux containers while tests/builds may run on Windows; accept
// both Unix absolute paths and native Windows volume paths in configuration.
func isPortableAbsPath(p string) bool {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	return strings.HasPrefix(p, "/") || (len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && p[2] == '/')
}

func isFilesystemRoot(p string) bool {
	p = strings.TrimRight(portableCleanPath(p), "/")
	if p == "" {
		return true
	}
	return len(p) == 2 && p[1] == ':'
}

func normalizeMediaType(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "movie", "film", "电影":
		return "movie"
	case "tv", "series", "show", "电视剧", "剧集", "动漫", "番剧", "anime":
		return "tv"
	}
	return ""
}

func splitTagValues(v string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '，' || r == '\n' || r == '\r' }) {
		if s = strings.TrimSpace(s); s != "" {
			key := strings.ToLower(s)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}

func mapString(m map[string]any, k, d string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return d
}
func mapBool(m map[string]any, k string, d bool) bool {
	v, ok := m[k]
	if !ok || v == nil {
		return d
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on", "y", "t":
			return true
		case "0", "false", "no", "off", "n", "f", "":
			return false
		default:
			return d
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return d
		}
		return x != 0
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return d
		}
		return x != 0
	case int:
		return x != 0
	case int8:
		return x != 0
	case int16:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint:
		return x != 0
	case uint8:
		return x != 0
	case uint16:
		return x != 0
	case uint32:
		return x != 0
	case uint64:
		return x != 0
	}
	return d
}
func mapInt(m map[string]any, k string, d int) int {
	v, ok := m[k]
	if !ok || v == nil {
		return d
	}
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return d
		}
		return int(x)
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return d
		}
		return int(x)
	case string:
		text := strings.TrimSpace(x)
		n, e := strconv.ParseInt(text, 10, 64)
		if e == nil {
			if int64(int(n)) != n {
				return d
			}
			return int(n)
		}
		// 上游 _to_int 使用 int(float(value))，兼容 "48.0" 一类数值文本。
		if f, ferr := strconv.ParseFloat(text, 64); ferr == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= math.MinInt64 && f < math.MaxInt64 {
			return int(f)
		}
	}
	return d
}
func mapStringSlice(m map[string]any, k string) []string {
	v, ok := m[k]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []string:
		out := make([]string, 0, len(x))
		for _, s := range x {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, i := range x {
			if s := strings.TrimSpace(fmt.Sprint(i)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		for _, s := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '，' || r == '\n' || r == '\r' }) {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
