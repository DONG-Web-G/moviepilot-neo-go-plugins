package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// 规则文件来自上游 plugins.v2/ptdepilermp/site_rules（PT-depiler 站点等级规则）。
// 使用 embed 保证二进制自包含；同时支持 MP_PLUGIN_DATA_DIR/site_rules 下的 overlay 覆盖，
// 便于管理员在不重新打包的情况下增加/修改规则（见 README）。
//
//go:embed site_rules/*.json
var embeddedRules embed.FS

const (
	sizeB   = 1.0
	sizeKB  = 1000.0
	sizeMB  = 1000.0 * 1000.0
	sizeGB  = 1000.0 * 1000.0 * 1000.0
	sizeTB  = 1000.0 * 1000.0 * 1000.0 * 1000.0
	sizePB  = 1000.0 * 1000.0 * 1000.0 * 1000.0 * 1000.0
	sizeKiB = 1024.0
	sizeMiB = 1024.0 * 1024.0
	sizeGiB = 1024.0 * 1024.0 * 1024.0
	sizeTiB = 1024.0 * 1024.0 * 1024.0 * 1024.0
	sizePiB = 1024.0 * 1024.0 * 1024.0 * 1024.0 * 1024.0
)

var standardUserLevels = []string{
	"User", "Power User", "Elite User", "Crazy User", "Insane User",
	"Veteran User", "Extreme User", "Ultimate User", "Nexus Master",
}

var specialLevelKeywords = map[string][]string{
	"manager": {
		"retiree", "养老", "退休", "uploader", "发布", "发种", "helper", "assistant",
		"助手", "助理", "forum", "版主", "moderator", "admin", "管理", "sys", "coder",
		"开发", "staff", "主管",
	},
	"vip": {"vip", "贵宾", "honor", "荣誉", "donor", "捐赠"},
}

var sizeFields = []struct {
	RuleKey string
	UserKey string
}{
	{"totalTraffic", ""},
	{"downloaded", "download"},
	{"trueDownloaded", "true_download"},
	{"uploaded", "upload"},
	{"trueUploaded", "true_upload"},
	{"seedingSize", "seeding_size"},
	{"specialSeedingSize", "special_seeding_size"},
}

var numberFields = []struct {
	RuleKey string
	UserKey string
}{
	{"bonus", "bonus"},
	{"bonusPerHour", "bonus_per_hour"},
	{"seedingBonus", "seeding_bonus"},
	{"seedingBonusPerHour", "seeding_bonus_per_hour"},
	{"seeding", "seeding"},
	{"uploads", "uploads"},
	{"leeching", "leeching"},
	{"snatches", "snatches"},
	{"posts", "posts"},
	{"adoptions", "adoptions"},
	{"perfectFlacs", "perfect_flacs"},
	{"groups", "groups"},
}

var durationFields = []struct {
	RuleKey string
	UserKey string
}{
	{"seedingTime", "seeding_time"},
	{"averageSeedingTime", "average_seeding_time"},
}

var inferableRequirementKeys = func() map[string]struct{} {
	out := map[string]struct{}{
		"interval":       {},
		"ratio":          {},
		"trueRatio":      {},
		"hnrUnsatisfied": {},
		"alternative":    {},
	}
	for _, f := range sizeFields {
		out[f.RuleKey] = struct{}{}
	}
	for _, f := range durationFields {
		out[f.RuleKey] = struct{}{}
	}
	for _, f := range numberFields {
		if f.RuleKey != "seedingBonus" {
			out[f.RuleKey] = struct{}{}
		}
	}
	return out
}()

// RuleLevel 是规则中的一个等级项；保留为通用 map 以兼容上游 JSON 中
// 可选字段/数字或容量字符串混用（规则评估与展示按字段名读取）。
type RuleLevel map[string]any

// RuleOverride 对应 rules.py resolve_rule 的 levelRequirementOverrides 项。
type RuleOverride struct {
	JoinBefore   string
	RemoveFields []string
}

// Rule 是单个站点规则。
type Rule struct {
	Name      string
	IsDead    bool
	Levels    []RuleLevel
	Overrides []RuleOverride
}

// RuleLoadError 记录加载失败的规则文件。
type RuleLoadError struct {
	File string
	Err  string
}

// RuleRepository 负责加载并索引全部站点规则。
type RuleRepository struct {
	overlayDir string
	rules      map[string]*Rule
	nameIndex  map[string]string
	loadErrors []RuleLoadError
}

// NewRuleRepository 创建规则仓库；overlayDir 非空且存在时会在内置规则之上覆盖/扩展。
func NewRuleRepository(overlayDir string) *RuleRepository {
	repo := &RuleRepository{overlayDir: strings.TrimSpace(overlayDir)}
	repo.Reload()
	return repo
}

// Rules 返回规则数量（测试/诊断）。
func (r *RuleRepository) Rules() []*Rule {
	if r == nil {
		return nil
	}
	out := make([]*Rule, 0, len(r.rules))
	for _, rule := range r.rules {
		out = append(out, rule)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// LoadErrors 返回加载失败明细（测试/诊断）。
func (r *RuleRepository) LoadErrors() []RuleLoadError {
	if r == nil {
		return nil
	}
	return append([]RuleLoadError(nil), r.loadErrors...)
}

// Reload 重新扫描内置规则与 overlay 目录；与上游一样每次重算都会重读，使规则文件修改即时生效。
func (r *RuleRepository) Reload() {
	rules := make(map[string]*Rule)
	index := make(map[string]string)
	var loadErrors []RuleLoadError
	seenBase := make(map[string]struct{})

	entries, err := embeddedRules.ReadDir("site_rules")
	if err != nil {
		loadErrors = append(loadErrors, RuleLoadError{File: "site_rules", Err: err.Error()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		data, readErr := embeddedRules.ReadFile("site_rules/" + entry.Name())
		if readErr != nil {
			loadErrors = append(loadErrors, RuleLoadError{File: entry.Name(), Err: readErr.Error()})
			continue
		}
		rule, parseErr := parseRuleFile(entry.Name(), data)
		if parseErr != nil {
			loadErrors = append(loadErrors, RuleLoadError{File: entry.Name(), Err: parseErr.Error()})
			continue
		}
		key := strings.ToLower(rule.Name)
		if _, dup := seenBase[key]; dup {
			loadErrors = append(loadErrors, RuleLoadError{File: entry.Name(), Err: "规则 name 忽略大小写后必须唯一"})
			continue
		}
		seenBase[key] = struct{}{}
		rules[rule.Name] = rule
		index[key] = rule.Name
	}

	// overlay：MP_PLUGIN_DATA_DIR/site_rules 下的同名规则覆盖内置规则，新规则追加；
	// 非法 overlay 文件只记录并跳过，不影响内置规则可用性。
	if r.overlayDir != "" {
		if dirEntries, dirErr := os.ReadDir(r.overlayDir); dirErr == nil {
			sort.Slice(dirEntries, func(i, j int) bool { return dirEntries[i].Name() < dirEntries[j].Name() })
			seenOverlay := make(map[string]struct{})
			for _, entry := range dirEntries {
				if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
					continue
				}
				data, readErr := os.ReadFile(filepath.Join(r.overlayDir, entry.Name()))
				if readErr != nil {
					loadErrors = append(loadErrors, RuleLoadError{File: "overlay/" + entry.Name(), Err: readErr.Error()})
					continue
				}
				rule, parseErr := parseRuleFile(entry.Name(), data)
				if parseErr != nil {
					loadErrors = append(loadErrors, RuleLoadError{File: "overlay/" + entry.Name(), Err: parseErr.Error()})
					continue
				}
				key := strings.ToLower(rule.Name)
				if _, dup := seenOverlay[key]; dup {
					loadErrors = append(loadErrors, RuleLoadError{File: "overlay/" + entry.Name(), Err: "overlay 规则 name 忽略大小写后必须唯一"})
					continue
				}
				seenOverlay[key] = struct{}{}
				if oldName, exists := index[key]; exists && oldName != rule.Name {
					delete(rules, oldName)
				}
				rules[rule.Name] = rule
				index[key] = rule.Name
			}
		}
	}

	r.rules = rules
	r.nameIndex = index
	r.loadErrors = loadErrors
}

func parseRuleFile(filename string, data []byte) (*Rule, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, fmt.Errorf("规则必须是 JSON 对象")
	}
	levelsRaw, ok := raw["levels"].([]any)
	if !ok {
		return nil, fmt.Errorf("规则必须是对象且包含 levels 数组")
	}
	// 上游 rules.py:387 对 path.stem 做 strip(); 文件名首尾空白不应影响 name 比对。
	fileStem := strings.TrimSpace(strings.TrimSuffix(filename, filepath.Ext(filename)))
	ruleID := strings.TrimSpace(valueString(raw["name"]))
	if ruleID == "" || !strings.EqualFold(ruleID, fileStem) {
		return nil, fmt.Errorf("规则 name 必须与文件名一致（忽略大小写）")
	}
	rule := &Rule{
		Name:   ruleID,
		IsDead: truthyAny(raw["is_dead"]),
		Levels: make([]RuleLevel, 0, len(levelsRaw)),
	}
	for _, item := range levelsRaw {
		level, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("levels 中的等级项必须是对象")
		}
		rule.Levels = append(rule.Levels, RuleLevel(level))
	}
	if overridesRaw, ok := raw["levelRequirementOverrides"].([]any); ok {
		for _, item := range overridesRaw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			override := RuleOverride{JoinBefore: strings.TrimSpace(valueString(m["joinBefore"]))}
			if fields, ok := m["removeFields"].([]any); ok {
				for _, f := range fields {
					// rules.py resolve_rule：str(field) 非空即保留，不去除首尾空白。
					if s := valueString(f); s != "" {
						override.RemoveFields = append(override.RemoveFields, s)
					}
				}
			}
			rule.Overrides = append(rule.Overrides, override)
		}
	}
	return rule, nil
}

// Match 按上游规则精确按站点名称（去首尾空白、忽略大小写）匹配；无域名/id/别名兜底。
func (r *RuleRepository) Match(siteName string) (string, *Rule, bool) {
	if r == nil {
		return "", nil, false
	}
	name, ok := r.nameIndex[strings.ToLower(strings.TrimSpace(siteName))]
	if !ok {
		return "", nil, false
	}
	return name, r.rules[name], true
}

// RuleForUser 在入站时间早于 joinBefore 时删除指定等级字段（对应 rules.py resolve_rule）。
// 当前内置规则没有使用该字段；保留完整实现以便 overlay 规则使用。
func (r *Rule) RuleForUser(joinAt string) *Rule {
	if r == nil || len(r.Overrides) == 0 {
		return r
	}
	joined, joinedZoned, ok := parseDateTimeZoned(joinAt, time.Local)
	if !ok {
		return r
	}
	levels := r.Levels
	changed := false
	for _, override := range r.Overrides {
		// 与 rules.py:437-441 一致：一方带时区、一方不带时，把不带时区的一方按对方的时区解释。
		joinBefore, beforeZoned, ok := parseDateTimeZoned(override.JoinBefore, joined.Location())
		if !ok || len(override.RemoveFields) == 0 {
			continue
		}
		compared := joined
		if !joinedZoned && beforeZoned {
			if reparsed, okReparse := parseDateTime(joinAt, joinBefore.Location()); okReparse {
				compared = reparsed
			}
		}
		if !compared.Before(joinBefore) {
			continue
		}
		remove := make(map[string]struct{}, len(override.RemoveFields))
		for _, field := range override.RemoveFields {
			remove[field] = struct{}{}
		}
		next := make([]RuleLevel, len(levels))
		for i, level := range levels {
			copied := make(RuleLevel, len(level))
			for k, v := range level {
				if _, drop := remove[k]; !drop {
					copied[k] = v
				}
			}
			next[i] = copied
		}
		levels = next
		changed = true
	}
	if !changed {
		return r
	}
	return &Rule{Name: r.Name, IsDead: r.IsDead, Levels: levels, Overrides: r.Overrides}
}

// User 是从宿主 SiteUserDataItem 投影出的评估输入。
// Fields 只包含“已知”的数值字段；缺失键保持 unknown（不回落为 0）。
type User struct {
	UserLevel   string
	JoinAt      string
	Fields      map[string]any
	UpdatedDay  string
	UpdatedTime string
	ErrMsg      string
	IsDonor     bool
}

func newUser() *User {
	return &User{Fields: map[string]any{}}
}

// ReqResult 是单个等级条件的三态结果。
type ReqResult struct {
	Status  string
	Gaps    map[string]any
	Unknown []string
}

// SiteResult 是单站保号评估结果（对应 rules.py SiteLevelResult）。
type SiteResult struct {
	RuleID        string
	Rule          *Rule
	Current       *RuleLevel
	CurrentGroup  string
	Next          *RuleLevel
	NextReq       *ReqResult
	Retained      *bool
	Reason        string
	RetentionType string
}

var durationPattern = regexp.MustCompile(`^P(?:(\d+)Y)?(?:(\d+)M)?(?:(\d+)W)?(?:(\d+)D)?$`)
var sizePattern = regexp.MustCompile(`(?i)^\s*([+-]?[\d.]+)\s*([kmgtp]?i?b)?\s*$`)

// unicodeDecimalZeros 为 Unicode Nd 各数字块的起始码点（与 Python \d / float 数字口径一致）。
var unicodeDecimalZeros = []rune{0x30, 0x660, 0x6F0, 0x7C0, 0x966, 0x9E6, 0xA66, 0xAE6, 0xB66, 0xBE6, 0xC66, 0xCE6, 0xD66, 0xDE6, 0xE50, 0xED0, 0xF20, 0x1040, 0x1090, 0x17E0, 0x1810, 0x1946, 0x19D0, 0x1A80, 0x1A90, 0x1B50, 0x1BB0, 0x1C40, 0x1C50, 0xA620, 0xA8D0, 0xA900, 0xA9D0, 0xA9F0, 0xAA50, 0xABF0, 0xFF10, 0x104A0, 0x10D30, 0x11066, 0x110F0, 0x11136, 0x111D0, 0x112F0, 0x11450, 0x114D0, 0x11650, 0x116C0, 0x11730, 0x118E0, 0x11950, 0x11C50, 0x11D50, 0x11DA0, 0x11F50, 0x16A60, 0x16AC0, 0x16B50, 0x1D7CE, 0x1D7D8, 0x1D7E2, 0x1D7EC, 0x1D7F6, 0x1E140, 0x1E2F0, 0x1E4F0, 0x1E950, 0x1FBF0}

func normalizeUnicodeDigits(text string) string {
	return strings.Map(func(r rune) rune {
		idx := sort.Search(len(unicodeDecimalZeros), func(i int) bool { return unicodeDecimalZeros[i] > r })
		if idx == 0 {
			return r
		}
		delta := r - unicodeDecimalZeros[idx-1]
		if delta >= 0 && delta < 10 {
			return '0' + delta
		}
		return r
	}, text)
}

func cleanLevelName(value any) string {
	// rules.py clean_level_name：str(value or "")，数字 0 / False 也折叠为空串。
	if !truthyAny(value) {
		return ""
	}
	s := valueString(value)
	var b strings.Builder
	for _, r := range s {
		if r == '_' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func guessGroup(levelName string) string {
	normalized := cleanLevelName(levelName)
	for _, group := range []string{"manager", "vip"} {
		for _, keyword := range specialLevelKeywords[group] {
			if kw := cleanLevelName(keyword); kw != "" && strings.Contains(normalized, kw) {
				return group
			}
		}
	}
	return "user"
}

func levelGroup(level RuleLevel) string {
	// 上游 level.get("groupType") or "user"：非空字符串（含空白）保持原值。
	raw, ok := level["groupType"]
	if !ok || !truthyAny(raw) {
		return "user"
	}
	return valueString(raw)
}

func levelName(level RuleLevel) string {
	return valueString(level["name"])
}

func levelNames(level RuleLevel) []string {
	out := make([]string, 0, 4)
	if name := strings.TrimSpace(levelName(level)); name != "" {
		out = append(out, name)
	}
	if aka, ok := level["nameAka"].([]any); ok {
		for _, item := range aka {
			if s := strings.TrimSpace(valueString(item)); s != "" {
				out = append(out, s)
			}
		}
	} else if aka, ok := level["nameAka"].([]string); ok {
		for _, item := range aka {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func levelID(level RuleLevel) int {
	if v, ok := level["id"]; ok {
		if n, ok2 := valueFloat(v); ok2 {
			return int(n)
		}
	}
	return -1
}

func levelIsKept(level RuleLevel) bool {
	return truthyAny(level["isKept"])
}

func sortedLevels(levels []RuleLevel) []RuleLevel {
	out := append([]RuleLevel(nil), levels...)
	sort.SliceStable(out, func(i, j int) bool { return levelID(out[i]) < levelID(out[j]) })
	return out
}

func ordinaryLevels(levels []RuleLevel) []RuleLevel {
	out := make([]RuleLevel, 0, len(levels))
	for _, level := range levels {
		if levelGroup(level) == "user" {
			out = append(out, level)
		}
	}
	return out
}

func standardLevelIndex(levelNameValue any) (int, bool) {
	normalized := cleanLevelName(levelNameValue)
	if normalized == "" {
		return 0, false
	}
	for i := len(standardUserLevels) - 1; i >= 0; i-- {
		if strings.Contains(normalized, cleanLevelName(standardUserLevels[i])) {
			return i, true
		}
	}
	return 0, false
}

func findLevel(rawLevelName string, levels []RuleLevel) (*RuleLevel, string) {
	normalized := cleanLevelName(rawLevelName)
	if normalized == "" {
		return nil, "user"
	}
	for i := range levels {
		for _, name := range levelNames(levels[i]) {
			if strings.Contains(cleanLevelName(name), normalized) {
				level := levels[i]
				return &level, levelGroup(level)
			}
		}
	}
	group := guessGroup(rawLevelName)
	if group != "user" {
		for i := range levels {
			if levelGroup(levels[i]) == group {
				level := levels[i]
				return &level, group
			}
		}
		return nil, group
	}
	standardIdx, ok := standardLevelIndex(rawLevelName)
	if !ok {
		return nil, "user"
	}
	ordinary := ordinaryLevels(levels)
	standardName := cleanLevelName(standardUserLevels[standardIdx])
	for i := range ordinary {
		for _, name := range levelNames(ordinary[i]) {
			if strings.Contains(cleanLevelName(name), standardName) {
				level := ordinary[i]
				return &level, "user"
			}
		}
	}
	if len(ordinary) >= len(standardUserLevels) && standardIdx < len(ordinary) {
		level := ordinary[standardIdx]
		return &level, "user"
	}
	return nil, "user"
}

func hasInferableRequirement(level RuleLevel) bool {
	for key := range inferableRequirementKeys {
		if _, ok := level[key]; ok {
			return true
		}
	}
	return false
}

func namesContainStandardName(level RuleLevel, standardIdx int) bool {
	standardName := cleanLevelName(standardUserLevels[standardIdx])
	for _, name := range levelNames(level) {
		if strings.Contains(cleanLevelName(name), standardName) {
			return true
		}
	}
	return false
}

// EvaluateSite 是 rules.py evaluate_site 的等价实现。
func EvaluateSite(user *User, ruleID string, rule *Rule, now time.Time) SiteResult {
	donor := user != nil && user.IsDonor
	if user == nil {
		user = newUser()
	}
	if rule == nil {
		if donor {
			retained := true
			return SiteResult{RuleID: ruleID, CurrentGroup: "user", Retained: &retained, RetentionType: "donor"}
		}
		return SiteResult{RuleID: ruleID, Reason: "未匹配等级规则"}
	}
	effective := rule.RuleForUser(user.JoinAt)
	if effective.IsDead {
		if donor {
			retained := true
			return SiteResult{RuleID: ruleID, Rule: effective, CurrentGroup: "user", Retained: &retained, RetentionType: "donor"}
		}
		return SiteResult{RuleID: ruleID, Rule: effective, Reason: "上游规则已标记站点失效"}
	}

	levels := sortedLevels(effective.Levels)
	ordinary := ordinaryLevels(levels)
	rawLevelName := user.UserLevel
	current, group := findLevel(rawLevelName, levels)

	var inferred []RuleLevel
	for _, level := range ordinary {
		if !hasInferableRequirement(level) {
			continue
		}
		if evaluateRequirement(user, level, now).Status == "met" {
			inferred = append(inferred, level)
		}
	}
	standardIdx, hasStandard := standardLevelIndex(rawLevelName)
	if current != nil && group == "user" && hasStandard {
		if !namesContainStandardName(*current, standardIdx) {
			if len(inferred) > 0 && levelID(inferred[len(inferred)-1]) > levelID(*current) {
				chosen := inferred[len(inferred)-1]
				current = &chosen
				group = "user"
			}
		}
	} else if current == nil && group == "user" && len(inferred) > 0 {
		chosen := inferred[len(inferred)-1]
		current = &chosen
		group = "user"
	}
	if current == nil && group == "user" {
		if donor {
			retained := true
			return SiteResult{RuleID: ruleID, Rule: effective, CurrentGroup: group, Retained: &retained, RetentionType: "donor"}
		}
		return SiteResult{RuleID: ruleID, Rule: effective, CurrentGroup: group, Reason: "无法识别当前等级"}
	}

	var retainedLevel *RuleLevel
	for i := range ordinary {
		if levelIsKept(ordinary[i]) {
			level := ordinary[i]
			retainedLevel = &level
			break
		}
	}
	retained := group == "vip" || group == "manager"
	if current != nil && group == "user" {
		retained = retainedLevel != nil && levelID(*current) >= levelID(*retainedLevel)
	}
	if donor {
		retained = true
	}

	var nextLevel *RuleLevel
	var nextReq *ReqResult
	if current != nil {
		currentID := levelID(*current)
		for i := range ordinary {
			if levelID(ordinary[i]) > currentID {
				level := ordinary[i]
				nextLevel = &level
				break
			}
		}
		if nextLevel != nil {
			req := evaluateRequirement(user, *nextLevel, now)
			nextReq = &req
		}
	}
	result := SiteResult{
		RuleID:       ruleID,
		Rule:         effective,
		Current:      current,
		CurrentGroup: group,
		Next:         nextLevel,
		NextReq:      nextReq,
		Retained:     &retained,
	}
	if donor {
		result.RetentionType = "donor"
	}
	return result
}

// EvaluateRequirement 是 rules.py evaluate_requirement 的等价实现。
func evaluateRequirement(user *User, requirement RuleLevel, now time.Time) ReqResult {
	if user == nil {
		user = newUser()
	}
	if now.IsZero() {
		now = time.Now()
	}
	gaps := map[string]any{}
	unknownSet := map[string]struct{}{}
	addUnknown := func(field string) { unknownSet[field] = struct{}{} }

	// interval：PT-depiler ISO 周期加到入站时间。
	if v, ok := requirement["interval"]; ok && truthyAny(v) {
		interval := valueString(v)
		joined, okJoin := parseDateTime(user.JoinAt, now.Location())
		if !okJoin {
			addUnknown("interval")
		} else {
			target, okTarget := addISODuration(joined, interval)
			if !okTarget {
				addUnknown("interval")
			} else if target.After(now) {
				secs := int(target.Sub(now).Seconds())
				if secs < 0 {
					secs = 0
				}
				gaps["interval"] = map[string]any{
					"seconds": secs,
					"target":  formatPythonISO(target),
				}
			}
		}
	}

	for _, field := range sizeFields {
		expectedRaw, ok := requirement[field.RuleKey]
		if !ok {
			continue
		}
		expected, okExpected := parseSizeValue(expectedRaw)
		current, okCurrent := knownNumber(user, field.UserKey)
		if !okExpected || !okCurrent {
			addUnknown(field.RuleKey)
		} else if current < expected {
			gaps[field.RuleKey] = expected - current
		}
	}

	for _, ratioKey := range []string{"ratio", "trueRatio"} {
		targetRaw, ok := requirement[ratioKey]
		if !ok {
			continue
		}
		current, okCurrent := knownRatio(user, ratioKey)
		if !okCurrent {
			addUnknown(ratioKey)
			continue
		}
		targets, okTarget := ratioTargets(targetRaw)
		if !okTarget {
			addUnknown(ratioKey)
			continue
		}
		minRatio := targets[0]
		var maxRatio *float64
		if len(targets) > 1 {
			maxRatio = &targets[1]
		}
		uploadedKey, downloadedKey := "upload", "download"
		uploadedField, downloadedField := "uploaded", "downloaded"
		if ratioKey == "trueRatio" {
			uploadedKey, downloadedKey = "true_upload", "true_download"
			uploadedField, downloadedField = "trueUploaded", "trueDownloaded"
		}
		uploaded, hasUpload := knownNumber(user, uploadedKey)
		downloaded, hasDownload := knownNumber(user, downloadedKey)
		if current < minRatio {
			gaps[ratioKey] = minRatio
			requiredDownload := 0.0
			if raw, ok := requirement[downloadedField]; ok {
				if parsed, okParsed := parseSizeValue(raw); okParsed {
					requiredDownload = parsed
				}
			}
			if hasUpload && hasDownload {
				uploadGap := math.Max(downloaded, requiredDownload)*minRatio - uploaded
				if uploadGap > 0 {
					existing, _ := gaps[uploadedField].(float64)
					gaps[uploadedField] = math.Max(existing, uploadGap)
				}
			}
		}
		if maxRatio != nil && current > *maxRatio {
			gaps[ratioKey] = *maxRatio
			if hasUpload && hasDownload && *maxRatio != 0 {
				downloadGap := uploaded/(*maxRatio) - downloaded
				if downloadGap > 0 {
					existing, _ := gaps[downloadedField].(float64)
					gaps[downloadedField] = math.Max(existing, downloadGap)
				}
			}
		}
	}

	for _, field := range durationFields {
		expectedRaw, ok := requirement[field.RuleKey]
		if !ok {
			continue
		}
		expected, okExpected := durationSeconds(expectedRaw)
		current, okCurrent := knownNumber(user, field.UserKey)
		if !okExpected || !okCurrent {
			addUnknown(field.RuleKey)
		} else if current < expected {
			gaps[field.RuleKey] = expected - current
		}
	}

	for _, field := range numberFields {
		if field.RuleKey == "seedingBonus" {
			// MoviePilot V2 SiteUserData 没有独立做种积分字段；上游显式按已满足处理，
			// 避免所有含 seedingBonus 的等级被误判为数据不足。
			continue
		}
		expectedRaw, ok := requirement[field.RuleKey]
		if !ok {
			continue
		}
		expected, okExpected := valueFloat(expectedRaw)
		current, okCurrent := knownNumber(user, field.UserKey)
		if !okExpected || !okCurrent {
			addUnknown(field.RuleKey)
		} else if current < expected {
			gaps[field.RuleKey] = expected - current
		}
	}

	if expectedRaw, ok := requirement["hnrUnsatisfied"]; ok {
		expected, okExpected := valueFloat(expectedRaw)
		current, okCurrent := knownNumber(user, "hnr_unsatisfied")
		if !okExpected || !okCurrent {
			addUnknown("hnrUnsatisfied")
		} else if current > expected {
			gaps["hnrUnsatisfied"] = current - expected
		}
	}

	if alternativesRaw, ok := requirement["alternative"]; ok {
		if alternatives, okList := toStringAnySlice(alternativesRaw); okList && len(alternatives) > 0 {
			results := make([]ReqResult, 0, len(alternatives))
			anyMet := false
			allUnmet := true
			for _, item := range alternatives {
				m, okMap := item.(map[string]any)
				if !okMap {
					continue
				}
				result := evaluateRequirement(user, RuleLevel(m), now)
				results = append(results, result)
				if result.Status == "met" {
					anyMet = true
				}
				if result.Status != "unmet" {
					allUnmet = false
				}
			}
			if !anyMet {
				if len(results) > 0 && allUnmet {
					subGaps := make([]map[string]any, 0, len(results))
					for _, result := range results {
						subGaps = append(subGaps, result.Gaps)
					}
					gaps["alternative"] = subGaps
				} else {
					addUnknown("alternative")
				}
			}
		}
	}

	unknown := make([]string, 0, len(unknownSet))
	for field := range unknownSet {
		unknown = append(unknown, field)
	}
	sort.Strings(unknown)
	status := "met"
	if len(gaps) > 0 {
		status = "unmet"
	} else if len(unknown) > 0 {
		status = "unknown"
	}
	return ReqResult{Status: status, Gaps: gaps, Unknown: unknown}
}

// ==================== 数值/时间解析（与 rules.py 对齐） ====================

func knownNumber(user *User, key string) (float64, bool) {
	if user == nil {
		return 0, false
	}
	if key == "" {
		upload, okUpload := knownNumber(user, "upload")
		download, okDownload := knownNumber(user, "download")
		if !okUpload || !okDownload {
			return 0, false
		}
		return upload + download, true
	}
	v, ok := user.Fields[key]
	if !ok || v == nil {
		return 0, false
	}
	return valueFloat(v)
}

func knownRatio(user *User, ratioKey string) (float64, bool) {
	if user == nil {
		return 0, false
	}
	directKey := "ratio"
	uploadedKey, downloadedKey := "upload", "download"
	if ratioKey == "trueRatio" {
		directKey = "true_ratio"
		uploadedKey, downloadedKey = "true_upload", "true_download"
	}
	if v, ok := knownNumber(user, directKey); ok {
		return v, true
	}
	uploaded, okUpload := knownNumber(user, uploadedKey)
	downloaded, okDownload := knownNumber(user, downloadedKey)
	if !okUpload || !okDownload {
		return 0, false
	}
	if downloaded == 0 {
		if uploaded > 0 {
			return math.Inf(1), true
		}
		return 0, false
	}
	return uploaded / downloaded, true
}

func ratioTargets(v any) ([]float64, bool) {
	if list, ok := toStringAnySlice(v); ok {
		if len(list) != 2 {
			// Python: 非二元列表走 targets=[list] → float(list) TypeError → unknown。
			return nil, false
		}
		// rules.py: targets = sorted(target_value)，先对原始元素排序再 float()。
		// 例如 ["2","10"] 按字符串排序为 ["10","2"] → min=10,max=2；
		// 混合不可比较类型（字符串与数值）在上游抛 TypeError，这里防御性返回 unknown。
		first, second := list[0], list[1]
		if !comparableRatioPair(first, second) {
			return nil, false
		}
		if ratioRawLess(second, first) {
			first, second = second, first
		}
		a, okA := pyFloatTarget(first)
		b, okB := pyFloatTarget(second)
		if !okA || !okB {
			return nil, false
		}
		return []float64{a, b}, true
	}
	single, ok := pyFloatTarget(v)
	if !ok {
		return nil, false
	}
	return []float64{single}, true
}

func isRatioString(v any) bool {
	_, ok := v.(string)
	return ok
}

func comparableRatioPair(a, b any) bool {
	// Python sorted() 对 bool 与数值可比较（bool 是 int 子类），字符串与数值不可比较。
	return isRatioString(a) == isRatioString(b)
}

func ratioRawLess(a, b any) bool {
	if as, ok := a.(string); ok {
		bs, _ := b.(string)
		return as < bs
	}
	af, aok := pyFloatTarget(a)
	bf, bok := pyFloatTarget(b)
	if !aok || !bok {
		return false
	}
	return af < bf
}

// pyFloatTarget 对应 rules.py 中目标值的 float(value)：接受 bool 与数值字符串
// （与 _known_number 拒绝 bool 的用户数值口径区分）。
func pyFloatTarget(v any) (float64, bool) {
	switch t := v.(type) {
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case string:
		text := normalizeUnicodeDigits(strings.TrimSpace(t))
		if strings.Contains(text, "_") {
			text = strings.ReplaceAll(text, "_", "")
		}
		f, err := strconv.ParseFloat(text, 64)
		return f, err == nil
	default:
		return valueFloat(v)
	}
}

// formatPythonISO 对应 datetime.isoformat()：无时区偏移输出 +00:00 而非 Z，
// 微秒非零时保留 6 位小数（auto 精度）。
func formatPythonISO(t time.Time) string {
	base := t.Format("2006-01-02T15:04:05")
	if t.Nanosecond() != 0 {
		micros := t.Nanosecond() / 1000
		base += fmt.Sprintf(".%06d", micros)
	}
	offsetSec := 0
	_, offsetSec = t.Zone()
	sign := "+"
	if offsetSec < 0 {
		sign = "-"
		offsetSec = -offsetSec
	}
	return fmt.Sprintf("%s%s%02d:%02d", base, sign, offsetSec/3600, (offsetSec%3600)/60)
}

func parseSizeValue(v any) (float64, bool) {
	// rules.py parse_size：数值类型（int/float，非 bool）直接取 float；字符串只走容量正则
	// （"[+-]?[\d.]+" + 可选单位），因此 "1e3"/"NaN"/"Inf"/"1,234" 在上游都解析失败。
	text, ok := v.(string)
	if ok {
		m := sizePattern.FindStringSubmatch(normalizeUnicodeDigits(text))
		if m == nil {
			return 0, false
		}
		number, okNumber := valueFloat(m[1])
		if !okNumber {
			return 0, false
		}
		unit := strings.ToUpper(m[2])
		if unit == "" {
			unit = "B"
		}
		multipliers := map[string]float64{
			"B": sizeB, "KB": sizeKB, "MB": sizeMB, "GB": sizeGB, "TB": sizeTB, "PB": sizePB,
			"KIB": sizeKiB, "MIB": sizeMiB, "GIB": sizeGiB, "TIB": sizeTiB, "PIB": sizePiB,
		}
		mult, okMult := multipliers[unit]
		if !okMult {
			return 0, false
		}
		return number * mult, true
	}
	if n, ok := valueFloat(v); ok {
		return n, true
	}
	return 0, false
}

func parseDateTime(raw string, loc *time.Location) (time.Time, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.Local
	}
	// 带时区的 RFC3339/空格形式。
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
	} {
		if t, err := time.Parse(layout, text); err == nil {
			return t, true
		}
	}
	// 无时区形式按给定 loc（now 的时区）解释，等价于 Python 的 replace(tzinfo=now.tzinfo)。
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02",
		"2006/01/02 15:04:05",
		"2006/01/02",
	} {
		if t, err := time.ParseInLocation(layout, text, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseDateTimeZoned 解析日期时间并报告字符串本身是否带时区（供 resolve_rule 的时区对齐）。
// 带时区形式先按 RFC3339/空格偏移解析；无时区形式按 loc 解释。
func parseDateTimeZoned(raw string, loc *time.Location) (time.Time, bool, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return time.Time{}, false, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
	} {
		if t, err := time.Parse(layout, text); err == nil {
			return t, true, true
		}
	}
	t, ok := parseDateTime(text, loc)
	return t, false, ok
}

func addISODuration(base time.Time, raw string) (time.Time, bool) {
	text := strings.ToUpper(strings.TrimSpace(raw))
	m := durationPattern.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	atoi := func(s string) int {
		n := 0
		for _, r := range s {
			if r < '0' || r > '9' {
				return 0
			}
			n = n*10 + int(r-'0')
		}
		return n
	}
	years, months, weeks, days := atoi(m[1]), atoi(m[2]), atoi(m[3]), atoi(m[4])
	monthIndex := int(base.Month()) - 1 + months + years*12
	targetYear := base.Year() + monthIndex/12
	targetMonth := monthIndex%12 + 1
	if targetMonth <= 0 {
		targetMonth += 12
		targetYear--
	}
	// 目标月天数，限制到 base.day（对应 calendar.monthrange）。
	lastDay := time.Date(targetYear, time.Month(targetMonth+1), 0, 0, 0, 0, 0, base.Location()).Day()
	targetDay := base.Day()
	if targetDay > lastDay {
		targetDay = lastDay
	}
	target := time.Date(targetYear, time.Month(targetMonth), targetDay,
		base.Hour(), base.Minute(), base.Second(), base.Nanosecond(), base.Location())
	return target.AddDate(0, 0, weeks*7+days), true
}

func durationSeconds(v any) (float64, bool) {
	// rules.py _seconds_from_duration：只有数值类型（int/float，非 bool）按秒数处理；
	// 字符串必须能解析成 ISO 周期（如 "P1D"），"123" 这类数字字符串会得到 unknown。
	if _, isString := v.(string); !isString {
		if n, ok := valueFloat(v); ok {
			return n, true
		}
	}
	text, ok := v.(string)
	if !ok {
		return 0, false
	}
	base := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	target, ok := addISODuration(base, text)
	if !ok {
		return 0, false
	}
	return target.Sub(base).Seconds(), true
}

func valueString(v any) string {
	switch s := v.(type) {
	case nil:
		return ""
	case string:
		return s
	case json.Number:
		return s.String()
	case float64:
		return formatFloatCompact(s)
	case float32:
		return formatFloatCompact(float64(s))
	case bool:
		if s {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(v)
	}
}

func valueFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(normalizeUnicodeDigits(strings.TrimSpace(n)), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func truthyAny(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		// Python 字符串非空即真，纯空白字符串也是 True。
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case []string:
		return len(t) > 0
	case json.Number:
		f, err := t.Float64()
		return err == nil && f != 0
	case []any:
		// Python 真值语义：空列表/空对象为 False（影响 isKept / interval 等字段的极端取值）。
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

func toStringAnySlice(v any) ([]any, bool) {
	switch list := v.(type) {
	case []any:
		return list, true
	case []string:
		out := make([]any, len(list))
		for i, item := range list {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func formatFloatCompact(v float64) string {
	if math.IsNaN(v) {
		return "nan"
	}
	if math.IsInf(v, 1) {
		return "inf"
	}
	if math.IsInf(v, -1) {
		return "-inf"
	}
	s := fmt.Sprintf("%v", v)
	return s
}
