package main

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// SiteRow 是内存中的数据行（原始评估结果），页面/仪表盘展示由 rowView 投影。
type SiteRow struct {
	SiteID   int64
	SiteName string
	SiteURL  string
	User     *User
	RuleID   string
	Rule     *Rule
	Result   SiteResult
	Stale    bool
}

// metricView 是“当前：”摘要中的一项。
type metricView struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Class string `json:"class"`
}

// levelView 是展开面板/仪表盘中的一个等级项。
type levelView struct {
	ID              int      `json:"id"`
	Name            string   `json:"name"`
	Reached         bool     `json:"reached"`
	IsRetention     bool     `json:"is_retention"`
	Color           string   `json:"color"`
	Icon            string   `json:"icon"`
	RequirementText string   `json:"requirement_text"`
	RequirementList []string `json:"requirement_list"`
}

// RowView 是页面/仪表盘/前端使用的脱敏展示模型。
type RowView struct {
	SiteID   int64  `json:"site_id"`
	SiteName string `json:"site_name"`
	SiteURL  string `json:"site_url"`
	// SiteLinkStyle: default（已保号，继承色）、warning（未保号）、grey（无法判断）
	SiteLinkStyle    string       `json:"site_link_style"`
	Retained         *bool        `json:"retained"`
	StatusKey        string       `json:"status_key"`
	StatusText       string       `json:"status_text"`
	StatusColor      string       `json:"status_color"`
	CurrentName      string       `json:"current_name"`
	RetainedName     string       `json:"retained_name"`
	CurrentUpload    string       `json:"current_upload"`
	CurrentDownload  string       `json:"current_download"`
	CurrentRatio     string       `json:"current_ratio"`
	RetainedUpload   string       `json:"retained_upload"`
	RetainedDownload string       `json:"retained_download"`
	RetainedRatio    string       `json:"retained_ratio"`
	Summary          string       `json:"summary"`
	UpdateText       string       `json:"update_text"`
	Stale            bool         `json:"stale"`
	CurrentMetrics   []metricView `json:"current_metrics"`
	Levels           []levelView  `json:"levels"`
	RuleReason       string       `json:"rule_reason"`
	HasRule          bool         `json:"has_rule"`
	// 供客户端排序/调试的原始值（不展示）。
	UploadBytes float64 `json:"upload_bytes,omitempty"`
	RatioValue  float64 `json:"ratio_value,omitempty"`
	JoinAt      string  `json:"join_at,omitempty"`
}

// Summary 是摘要卡计数（unknown 已按上游口径包含 stale）。
type Summary struct {
	All        int `json:"all"`
	Retained   int `json:"retained"`
	Unretained int `json:"unretained"`
	Unknown    int `json:"unknown"`
	Stale      int `json:"stale"`
}

// donorSiteNames 生成配置项 VSelect 的选项：启用站点、按名称忽略大小写去重、保持顺序。
func donorSiteNames(sites []pluginsdk.SiteSummary) []string {
	out := make([]string, 0, len(sites))
	seen := map[string]struct{}{}
	for _, site := range sites {
		if !site.Enabled {
			continue
		}
		name := strings.TrimSpace(site.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	return out
}

// buildUser 将 SiteUserDataItem 投影为评估输入。
// 关键约定：join_at 为空、seeding_size 未确认已知时保持 unknown（不能用 0 伪造）；
// 宿主提供 SeedingSizeKnown=true 时即使 0 也是真实已知值；LastRefreshOK=false /
// LastErrorCode 映射为上游 err_msg，使失败快照立即标记陈旧。
func buildUser(item *pluginsdk.SiteUserDataItem) *User {
	user := newUser()
	if item == nil {
		return user
	}
	user.UserLevel = strings.TrimSpace(item.UserLevel)
	user.JoinAt = strings.TrimSpace(item.JoinAt)
	// 宿主对「从未成功、仅最近失败」的行输出最小失败投影（无 UpdatedDay/UpdatedAt，
	// 数值字段全是 Go 零值）；不能把这些零值当成已知上传/下载/魔力误判门槛。
	minimalFailure := item.LastRefreshOK != nil && !*item.LastRefreshOK &&
		strings.TrimSpace(item.UpdatedDay) == "" && strings.TrimSpace(item.UpdatedAt) == ""
	user.UpdatedDay, user.UpdatedTime = snapshotDayTime(item)
	if !minimalFailure {
		user.Fields["upload"] = float64(item.Upload)
		user.Fields["download"] = float64(item.Download)
		user.Fields["ratio"] = item.Ratio
		user.Fields["bonus"] = item.Bonus
		user.Fields["seeding"] = float64(item.Seeding)
		user.Fields["leeching"] = float64(item.Leeching)
	}
	if item.SeedingSizeKnown != nil {
		if *item.SeedingSizeKnown {
			user.Fields["seeding_size"] = float64(item.SeedingSize)
		}
	} else if item.SeedingSize > 0 {
		user.Fields["seeding_size"] = float64(item.SeedingSize)
	}
	// 宿主已提供最后刷新状态与固定脱敏错误码（非原始 err_msg 文本，不含凭据）。
	if item.LastRefreshOK != nil && !*item.LastRefreshOK {
		user.ErrMsg = item.LastErrorCode
		if user.ErrMsg == "" {
			user.ErrMsg = "refresh_failed"
		}
	} else if item.LastErrorCode != "" && item.LastRefreshOK == nil {
		user.ErrMsg = item.LastErrorCode
	}
	return user
}

// snapshotDayTime 返回快照日期与时间；优先 updated_day/updated_time，
// 缺失时从 ISO 的 updated_at（或 last_refresh_at）回退提取。
func snapshotDayTime(item *pluginsdk.SiteUserDataItem) (string, string) {
	if item == nil {
		return "", ""
	}
	day := strings.TrimSpace(item.UpdatedDay)
	tm := strings.TrimSpace(item.UpdatedTime)
	if day == "" || tm == "" {
		for _, candidate := range []string{item.UpdatedAt, item.LastRefreshAt} {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" {
				continue
			}
			ct, err := time.Parse(time.RFC3339Nano, candidate)
			if err != nil {
				ct, err = time.Parse("2006-01-02 15:04:05", candidate)
			}
			if err == nil {
				if day == "" {
					day = ct.Format("2006-01-02")
				}
				if tm == "" {
					tm = ct.Format("15:04:05")
				}
				break
			}
		}
	}
	return day, tm
}

// siteSummaryURL 优先使用宿主脱敏完整地址 site.URL（含 http/https、端口与子路径），
// 老宿主未提供 URL 时回退 https://<domain>。
func siteSummaryURL(site pluginsdk.SiteSummary) string {
	if strings.TrimSpace(site.URL) != "" {
		if u := safeSiteURL(site.URL); u != "" {
			return u
		}
	}
	return safeSiteURL(site.Domain)
}

// collectRows 是上游 _calculate_rows 的等价实现：只读宿主快照，不访问站点。
func collectRows(ctx context.Context, api hostAPI, repo *RuleRepository, donorSites []string, now time.Time) ([]SiteRow, []pluginsdk.SiteSummary, error) {
	sites, err := api.ListSites(ctx)
	if err != nil {
		return nil, nil, err
	}
	userData, userDataErr := api.ListSiteUserData(ctx)
	items := []pluginsdk.SiteUserDataItem{}
	if userData != nil {
		items = userData.Items
	}
	byID := make(map[int64]*pluginsdk.SiteUserDataItem, len(items))
	byName := make(map[string]*pluginsdk.SiteUserDataItem, len(items))
	for i := range items {
		item := &items[i]
		if item.SiteID > 0 {
			// 同一 site_id 出现多行时按完整日期时间取最新（与上游 __init__.py:352-370 的名称分组取最新一致）。
			if prev := byID[item.SiteID]; prev == nil || userDataNewer(item, prev) {
				byID[item.SiteID] = item
			}
		}
		name := strings.ToLower(strings.TrimSpace(item.Name))
		if name != "" {
			if prev := byName[name]; prev == nil || userDataNewer(item, prev) {
				byName[name] = item
			}
		}
	}
	donorSet := map[string]struct{}{}
	for _, name := range donorSites {
		key := strings.ToLower(strings.TrimSpace(name))
		if key != "" {
			donorSet[key] = struct{}{}
		}
	}
	rows := make([]SiteRow, 0, len(sites))
	for _, site := range sites {
		// 上游 SiteOper().list_active() 只包含启用站点；ListSites 返回全部站点，需在此过滤。
		if !site.Enabled {
			continue
		}
		name := strings.TrimSpace(site.Name)
		if name == "" {
			name = strings.TrimSpace(site.Domain)
		}
		// 上游 _calculate_rows 统一按站点名称关联快照；仅名称未命中时回退 site_id。
		item := byName[strings.ToLower(strings.TrimSpace(site.Name))]
		if item == nil {
			item = byName[strings.ToLower(name)]
		}
		if item == nil {
			item = byID[site.ID]
		}
		user := buildUser(item)
		user.IsDonor = false
		if _, ok := donorSet[strings.ToLower(name)]; ok {
			user.IsDonor = true
		}
		ruleID, rule, _ := repo.Match(name)
		result := EvaluateSite(user, ruleID, rule, now)
		rows = append(rows, SiteRow{
			SiteID:   site.ID,
			SiteName: name,
			SiteURL:  siteSummaryURL(site),
			User:     user,
			RuleID:   ruleID,
			// 上游行数据里的 rule 是匹配到的原始规则（__init__.py:385），evaluate_site 内部
			// 应用的 levelRequirementOverrides 只影响判定结果，不影响展示（_retention_level /
			// _level_panel / _dashboard_rule_detail 均读取 row["rule"]）。
			Rule:   rule,
			Result: result,
			Stale:  snapshotStale(user, now),
		})
	}
	return rows, sites, userDataErr
}

// userDataNewer 复刻上游 __init__.py:361-369 的名称分组“取最新”比较：
// 先比 updated_day 再比 updated_time，相等时保留先出现的记录。
func userDataNewer(candidate, current *pluginsdk.SiteUserDataItem) bool {
	if candidate == nil {
		return false
	}
	if current == nil {
		return true
	}
	cDay, cTime := snapshotDayTime(candidate)
	pDay, pTime := snapshotDayTime(current)
	if cDay != pDay {
		return cDay > pDay
	}
	return cTime > pTime
}

// ==================== 展示投影 ====================

func minRetentionLevel(rule *Rule) *RuleLevel {
	if rule == nil {
		return nil
	}
	for _, level := range sortedLevels(rule.Levels) {
		if levelGroup(level) == "user" && levelIsKept(level) {
			l := level
			return &l
		}
	}
	return nil
}

// rowRetentionLevel 对应上游 _retention_level：黄星/VIP/管理组直接返回特殊等级，否则首个普通保号等级。
func rowRetentionLevel(row SiteRow) (name string, level *RuleLevel, donor bool) {
	result := row.Result
	if result.RetentionType == "donor" {
		return "黄星（特殊保号）", nil, true
	}
	if result.CurrentGroup == "vip" || result.CurrentGroup == "manager" {
		if result.Current != nil {
			// 上游 _retention_level 返回 result.current_level 本身（即使 name 为空，
			// 后续列展示再回退“未配置”），不回退到 user_level。
			return levelName(*result.Current), result.Current, false
		}
		if n := strings.TrimSpace(row.User.UserLevel); n != "" {
			return n, nil, false
		}
		return "VIP/管理等级", nil, false
	}
	if kept := minRetentionLevel(row.Rule); kept != nil {
		return levelName(*kept), kept, false
	}
	return "", nil, false
}

// displayedRetentionLevel 对应上游 _level_panel / _dashboard_rule_detail 的展示用保号等级：
// 黄星为无门槛的特殊等级；其余（含 VIP/管理）使用首个普通 isKept 等级。
func displayedRetentionLevel(row SiteRow) *RuleLevel {
	if row.Result.RetentionType == "donor" {
		return &RuleLevel{"name": "黄星（特殊保号）"}
	}
	return minRetentionLevel(row.Rule)
}

func levelOrdinary(level RuleLevel) bool { return levelGroup(level) == "user" }

func levelReached(row SiteRow, level RuleLevel) bool {
	currentID := -1
	if row.Result.Current != nil {
		currentID = levelID(*row.Result.Current)
	}
	if row.Result.CurrentGroup == "user" {
		return levelOrdinary(level) && row.Result.Current != nil && levelID(level) <= currentID
	}
	return row.Result.Current != nil && levelID(level) == currentID
}

func requirementSizeText(level RuleLevel, key string) string {
	if _, ok := level[key]; !ok {
		return "无要求"
	}
	return formatSizeValue(level[key])
}

func formatRequirementParts(level RuleLevel) []string {
	parts := []string{
		"上传 " + requirementSizeText(level, "uploaded"),
		"下载 " + requirementSizeText(level, "downloaded"),
		"注册时长 " + formatDurationRequirement(level["interval"]),
	}
	for _, key := range []string{"ratio", "bonus", "seedingBonus", "seeding", "seedingSize", "uploads"} {
		value, ok := level[key]
		if !ok {
			continue
		}
		if key == "seedingSize" {
			parts = append(parts, "做种量 "+formatSizeValue(value))
			continue
		}
		if list, ok := toStringAnySlice(value); ok && len(list) > 0 {
			formatted := make([]string, 0, len(list))
			for _, item := range list {
				formatted = append(formatted, formatNumberValue(item))
			}
			parts = append(parts, fieldLabelFor(key)+" "+strings.Join(formatted, "～"))
			continue
		}
		parts = append(parts, fieldLabelFor(key)+" "+formatNumberValue(value))
	}
	return parts
}

func fieldLabelFor(key string) string {
	switch key {
	case "bonus":
		return "魔力"
	case "seedingBonus":
		return "做种积分"
	case "ratio":
		return "分享率"
	case "seeding":
		return "做种数"
	case "seedingSize":
		return "做种量"
	case "uploads":
		return "发布数"
	case "alternative":
		return "可选条件"
	case "interval":
		return "注册时长"
	default:
		return key
	}
}

func formatRequirementText(parts []string) string {
	return strings.Join(parts, "；")
}

var gapKeyOrder = []string{
	"totalTraffic", "trueDownloaded", "trueUploaded", "seedingSize", "specialSeedingSize", "ratio", "trueRatio",
	"seedingTime", "averageSeedingTime", "bonus", "bonusPerHour", "seedingBonusPerHour",
	"seeding", "uploads", "leeching", "snatches", "posts", "adoptions", "perfectFlacs",
	"groups", "hnrUnsatisfied", "alternative",
}

// gapText 对应上游 _gap_text：以目标等级（保号等级）计算“还差什么”。
func gapText(next *RuleLevel, requirement *ReqResult) string {
	if next == nil {
		return "已是最高普通等级"
	}
	if requirement == nil {
		return "数据不足"
	}
	parts := []string{}
	appendGap := func(key, label string, value any) {
		if formatted := formatSizeValue(value); formatted != "数据不足" {
			parts = append(parts, label+" "+formatted)
		} else {
			parts = append(parts, label+" 数据不足")
		}
	}
	if value, ok := requirement.Gaps["uploaded"]; ok {
		appendGap("uploaded", "上传", value)
	}
	if value, ok := requirement.Gaps["downloaded"]; ok {
		appendGap("downloaded", "下载", value)
	}
	if raw, ok := requirement.Gaps["interval"]; ok {
		if interval, okMap := raw.(map[string]any); okMap {
			seconds := 0
			if f, okFloat := valueFloat(interval["seconds"]); okFloat {
				seconds = int(f)
			}
			days := int(float64(seconds)/86400.0 + 0.999)
			if days < 1 {
				days = 1
			}
			parts = append(parts, "时间 "+formatInt(days)+"天")
		}
	}
	otherKeys := make([]string, 0)
	for _, key := range gapKeyOrder {
		if key == "uploaded" || key == "downloaded" || key == "interval" {
			continue
		}
		if _, ok := requirement.Gaps[key]; ok {
			otherKeys = append(otherKeys, key)
		}
	}
	// 兜底：加入未列入顺序表的 gap 键，避免自定义规则字段丢失。
	for key := range requirement.Gaps {
		if key == "uploaded" || key == "downloaded" || key == "interval" {
			continue
		}
		found := false
		for _, existing := range otherKeys {
			if existing == key {
				found = true
				break
			}
		}
		if !found {
			otherKeys = append(otherKeys, key)
		}
	}
	if len(otherKeys) > 0 {
		labels := make([]string, 0, len(otherKeys))
		for _, key := range otherKeys {
			labels = append(labels, fieldLabelFor(key))
		}
		parts = append(parts, "其他条件 "+strings.Join(labels, "、"))
	}
	if len(requirement.Unknown) > 0 {
		labels := make([]string, 0, len(requirement.Unknown))
		for _, key := range requirement.Unknown {
			labels = append(labels, fieldLabelFor(key))
		}
		parts = append(parts, "数据不足："+strings.Join(labels, "、"))
	}
	if len(parts) == 0 {
		return "已满足已知条件"
	}
	return strings.Join(parts, "；")
}

func formatInt(v int) string {
	return strconv.Itoa(v)
}

func retentionFieldMet(level *RuleLevel, requirement *ReqResult, keys ...string) bool {
	if level == nil || requirement == nil {
		return false
	}
	configured := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, ok := (*level)[key]; ok {
			configured = append(configured, key)
		}
	}
	if len(configured) == 0 {
		return true
	}
	for _, key := range configured {
		if _, gap := requirement.Gaps[key]; gap {
			return false
		}
		for _, unknown := range requirement.Unknown {
			if unknown == key {
				return false
			}
		}
	}
	return true
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func currentDataMetrics(row SiteRow, now time.Time) []metricView {
	user := row.User
	level := displayedRetentionLevel(row)
	var requirement *ReqResult
	if level != nil {
		req := evaluateRequirement(user, *level, now)
		requirement = &req
	}
	metric := func(label string, value any, keys ...string) metricView {
		view := metricView{Label: label, Value: valueString(value)}
		if value == nil {
			view.Value = "数据不足"
		}
		if level != nil && requirement != nil {
			if retentionFieldMet(level, requirement, keys...) {
				view.Class = "text-success"
			} else {
				view.Class = "text-warning"
			}
		}
		return view
	}
	fieldOrNil := func(key string) any {
		if v, ok := user.Fields[key]; ok {
			return v
		}
		return nil
	}
	return []metricView{
		metric("上传", formatMaybeSize(fieldOrNil("upload")), "uploaded", "trueUploaded"),
		metric("下载", formatMaybeSize(fieldOrNil("download")), "downloaded", "trueDownloaded"),
		metric("注册时长", membershipWeeks(user.JoinAt, now), "interval"),
		metric("分享率", formatMaybeNumber(fieldOrNil("ratio")), "ratio", "trueRatio"),
		metric("魔力", formatMaybeNumber(fieldOrNil("bonus")), "bonus"),
	}
}

func formatMaybeSize(v any) string {
	if v == nil {
		return "数据不足"
	}
	return formatSizeValue(v)
}

func formatMaybeNumber(v any) string {
	if v == nil {
		return "数据不足"
	}
	return formatNumberValue(v)
}

func rowViewFor(row SiteRow, now time.Time) RowView {
	user := row.User
	result := row.Result
	retentionName, retainedLevel, donor := rowRetentionLevel(row)
	if donor {
		retentionName = "黄星（特殊保号）"
	}
	currentName := ""
	if result.Current != nil {
		currentName = levelName(*result.Current)
	}
	if currentName == "" {
		currentName = strings.TrimSpace(user.UserLevel)
	}
	if currentName == "" {
		currentName = "数据不足"
	}
	if retentionName == "" {
		retentionName = "未配置"
	}
	view := RowView{
		SiteID:          row.SiteID,
		SiteName:        row.SiteName,
		SiteURL:         row.SiteURL,
		Retained:        result.Retained,
		CurrentName:     currentName,
		RetainedName:    retentionName,
		CurrentUpload:   formatMaybeSize(fieldOrNil(user, "upload")),
		CurrentDownload: formatMaybeSize(fieldOrNil(user, "download")),
		CurrentRatio:    formatMaybeNumber(fieldOrNil(user, "ratio")),
		Stale:           row.Stale,
		RuleReason:      result.Reason,
		HasRule:         row.Rule != nil,
		JoinAt:          user.JoinAt,
	}
	if v, ok := user.Fields["upload"]; ok {
		if f, okFloat := valueFloat(v); okFloat {
			view.UploadBytes = f
		}
	}
	if v, ok := user.Fields["ratio"]; ok {
		if f, okFloat := valueFloat(v); okFloat {
			view.RatioValue = f
		}
	}
	if result.Retained != nil {
		switch {
		case *result.Retained:
			view.StatusKey, view.StatusText, view.StatusColor = "retained", "已保号", "success"
			view.SiteLinkStyle = "default"
		default:
			view.StatusKey, view.StatusText, view.StatusColor = "unretained", "未保号", "warning"
			view.SiteLinkStyle = "warning"
		}
	} else {
		view.StatusKey, view.StatusText, view.StatusColor = "unknown", "无法判断", "grey"
		view.SiteLinkStyle = "grey"
	}
	// 保号列的“上传/下载/分享率”：以保号等级（黄星/普通首个 isKept）为准；
	// VIP/管理组按当前特殊等级显示。
	reqLevel := retainedLevel
	if reqLevel == nil && !donor && result.Current != nil && (result.CurrentGroup == "vip" || result.CurrentGroup == "manager") {
		reqLevel = result.Current
	}
	if reqLevel != nil {
		view.RetainedUpload = requirementSizeText(*reqLevel, "uploaded")
		view.RetainedDownload = requirementSizeText(*reqLevel, "downloaded")
		if _, ok := (*reqLevel)["ratio"]; ok {
			view.RetainedRatio = formatNumberValue((*reqLevel)["ratio"])
		} else {
			view.RetainedRatio = "无要求"
		}
	} else {
		view.RetainedUpload, view.RetainedDownload, view.RetainedRatio = "无要求", "无要求", "无要求"
	}
	// 总结：围绕保号等级。
	switch {
	case donor:
		view.Summary = "黄星保号，已保号"
	case result.Reason != "":
		view.Summary = result.Reason
	case result.CurrentGroup == "vip" || result.CurrentGroup == "manager":
		view.Summary = "VIP/管理等级，已保号"
	case retainedLevel == nil:
		view.Summary = "站点无保号等级"
	case result.Retained != nil && *result.Retained:
		view.Summary = "已保号"
	default:
		req := evaluateRequirement(user, *retainedLevel, now)
		view.Summary = "目标：" + gapText(retainedLevel, &req)
	}
	update := strings.TrimSpace(strings.Join(nonEmptyStrings(user.UpdatedDay, user.UpdatedTime), " "))
	if update == "" {
		update = "无快照"
	}
	if row.Stale {
		update += "（陈旧/失败）"
	}
	view.UpdateText = update
	view.CurrentMetrics = currentDataMetrics(row, now)

	// 展开面板/仪表盘完整等级规则。
	if row.Rule != nil {
		levels := sortedLevels(row.Rule.Levels)
		minimumID := -1
		if kept := minRetentionLevel(row.Rule); kept != nil {
			minimumID = levelID(*kept)
		}
		views := make([]levelView, 0, len(levels))
		for _, level := range levels {
			reached := levelReached(row, level)
			id := levelID(level)
			isRetention := minimumID >= 0 && id == minimumID
			color := ""
			if isRetention {
				color = "success"
			} else if reached {
				color = "info"
			}
			name := levelName(level)
			if name == "" {
				name = "未命名等级"
			}
			if isRetention {
				name += "（保号等级）"
			}
			icon := "mdi-circle-outline"
			if reached {
				icon = "mdi-check-circle-outline"
			}
			parts := formatRequirementParts(level)
			views = append(views, levelView{
				ID: id, Name: name, Reached: reached, IsRetention: isRetention,
				Color: color, Icon: icon, RequirementText: formatRequirementText(parts),
				RequirementList: parts,
			})
		}
		view.Levels = views
	}
	return view
}

func fieldOrNil(user *User, key string) any {
	if user == nil {
		return nil
	}
	if v, ok := user.Fields[key]; ok {
		return v
	}
	return nil
}

func nonEmptyStrings(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	return out
}

func rowViews(rows []SiteRow, now time.Time) []RowView {
	views := make([]RowView, 0, len(rows))
	for _, row := range rows {
		views = append(views, rowViewFor(row, now))
	}
	return views
}

// summarize 统计口径与上游一致：unknown = retained is None or stale（页面/仪表盘）；
// stale 行可能同时计入 retained/unretained 与 unknown。
func summarize(views []RowView) Summary {
	summary := Summary{All: len(views)}
	for _, view := range views {
		if view.Retained != nil {
			if *view.Retained {
				summary.Retained++
			} else {
				summary.Unretained++
			}
		}
		if view.Retained == nil || view.Stale {
			summary.Unknown++
		}
		if view.Stale {
			summary.Stale++
		}
	}
	return summary
}

func filterViews(views []RowView, filter string) []RowView {
	out := make([]RowView, 0, len(views))
	for _, view := range views {
		switch filter {
		case "retained":
			if view.Retained != nil && *view.Retained {
				out = append(out, view)
			}
		case "unretained":
			if view.Retained != nil && !*view.Retained {
				out = append(out, view)
			}
		case "unknown":
			if view.Retained == nil || view.Stale {
				out = append(out, view)
			}
		default:
			out = append(out, view)
		}
	}
	return out
}

func joinAtSortKey(view RowView) (int, int64) {
	if strings.TrimSpace(view.JoinAt) == "" {
		return 1, 0
	}
	joined, ok := parseDateTime(view.JoinAt, time.Local)
	if !ok {
		return 1, 0
	}
	return 0, joined.UnixNano()
}

func descendingNumberKey(present bool, value float64) (int, float64) {
	if !present {
		return 1, 0
	}
	return 0, -value
}

// sortViews 对应上游 _sort_rows：同权重时按入站时间升序；缺失时间排最后。
func sortViews(views []RowView, sortKey string) []RowView {
	out := append([]RowView(nil), views...)
	stable := func(less func(a, b RowView) bool) {
		sort.SliceStable(out, func(i, j int) bool {
			return less(out[i], out[j])
		})
	}
	switch sortKey {
	case "join_at":
		stable(func(a, b RowView) bool {
			ka, va := joinAtSortKey(a)
			kb, vb := joinAtSortKey(b)
			if ka != kb {
				return ka < kb
			}
			return va < vb
		})
	case "upload":
		stable(func(a, b RowView) bool {
			ka, va := descendingNumberKey(hasUpload(a), a.UploadBytes)
			kb, vb := descendingNumberKey(hasUpload(b), b.UploadBytes)
			if ka != kb {
				return ka < kb
			}
			if va != vb {
				return va < vb
			}
			ja, jva := joinAtSortKey(a)
			jb, jvb := joinAtSortKey(b)
			if ja != jb {
				return ja < jb
			}
			return jva < jvb
		})
	case "ratio":
		stable(func(a, b RowView) bool {
			ka, va := descendingNumberKey(hasRatio(a), a.RatioValue)
			kb, vb := descendingNumberKey(hasRatio(b), b.RatioValue)
			if ka != kb {
				return ka < kb
			}
			if va != vb {
				return va < vb
			}
			ja, jva := joinAtSortKey(a)
			jb, jvb := joinAtSortKey(b)
			if ja != jb {
				return ja < jb
			}
			return jva < jvb
		})
	default:
		stable(func(a, b RowView) bool {
			ra := 0
			if a.Retained == nil || !*a.Retained {
				ra = 1
			}
			rb := 0
			if b.Retained == nil || !*b.Retained {
				rb = 1
			}
			if ra != rb {
				return ra < rb
			}
			ja, jva := joinAtSortKey(a)
			jb, jvb := joinAtSortKey(b)
			if ja != jb {
				return ja < jb
			}
			return jva < jvb
		})
	}
	return out
}

func hasUpload(view RowView) bool {
	return view.CurrentUpload != "" && view.CurrentUpload != "数据不足"
}

func hasRatio(view RowView) bool {
	return view.CurrentRatio != "" && view.CurrentRatio != "数据不足"
}

func sortAndFilterViews(views []RowView, sortKey, filter string) ([]RowView, Summary) {
	sorted := sortViews(views, sortKey)
	return filterViews(sorted, filter), summarize(sorted)
}
