package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func findByComponent(tree any, comp string) []map[string]any {
	out := []map[string]any{}
	walkNodes(tree, func(node map[string]any) {
		if c, _ := node["component"].(string); c == comp {
			out = append(out, node)
		}
	})
	return out
}

func allTexts(tree any) []string {
	return collectStrings(tree)
}

func hasText(tree any, want string) bool {
	for _, s := range allTexts(tree) {
		if s == want {
			return true
		}
	}
	return false
}

func pageFixturePlugin(t *testing.T) *Plugin {
	t.Helper()
	p := newTestPlugin(t, newFakeHost(), nil)
	return p
}

func setPageState(p *Plugin, history []map[string]any, status map[string]any, snapshot map[string]any, lastPushTime string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.history = history
	p.lastStatus = status
	p.lastPushResult = snapshot
	p.lastPushTime = lastPushTime
}

func TestPageTreeEmptyState(t *testing.T) {
	p := pageFixturePlugin(t)
	tree := p.buildPageTree()
	if len(tree) != 2 {
		t.Fatalf("无记录时应返回 main card + VAlert，实际 %d 个组件", len(tree))
	}
	if tree[0].(map[string]any)["component"] != "VCard" || tree[1].(map[string]any)["component"] != "VAlert" {
		t.Fatalf("组件类型异常: %v %v", tree[0].(map[string]any)["component"], tree[1].(map[string]any)["component"])
	}
	alertProps := tree[1].(map[string]any)["props"].(map[string]any)
	if alertProps["text"] != "暂无签到记录" || alertProps["type"] != "info" || alertProps["variant"] != "tonal" ||
		alertProps["density"] != "compact" || alertProps["prepend-icon"] != "mdi-information-outline" {
		t.Errorf("VAlert 属性异常: %#v", alertProps)
	}
	for _, want := range []string{
		"蜂巢", "等待 MP 专用 Key 完成首次连接",
		"完成首次连接后展示六维画像", "完成首次连接后展示论坛勋章",
		"2026 年 12 月", "0 天 · 连签 0",
		"成功", "已签 / 补签", "未签", "无数据", "数据更新：—",
	} {
		if !hasText(tree, want) {
			t.Errorf("空状态缺少文案 %q", want)
		}
	}
	if len(findByComponent(tree, "VTable")) != 0 {
		t.Error("无历史记录时不应渲染签到记录表")
	}
	if len(findByComponent(tree, "VIcon")) == 0 {
		t.Error("缺少图标节点")
	}
}

// TestPageTreeEmptyAccountPlaceholder 验证 account:{} 不会被渲染为全零身份卡；
// 上游 get_page 使用 if account:，空对象按未连接占位处理。
func TestPageTreeEmptyAccountPlaceholder(t *testing.T) {
	p := pageFixturePlugin(t)
	setPageState(p, nil, map[string]any{
		"ptCircle": true, "active": true, "connected": true,
		"account": map[string]any{},
	}, nil, "")
	tree := p.buildPageTree()
	for _, want := range []string{"蜂巢", "等待 MP 专用 Key 完成首次连接", "完成首次连接后展示六维画像", "完成首次连接后展示论坛勋章"} {
		if !hasText(tree, want) {
			t.Errorf("空 account 应显示上游占位文案 %q", want)
		}
	}
	for _, unwanted := range []string{"蜂巢用户", "圈内用户", "MP 已接通", "等待同步"} {
		if hasText(tree, unwanted) {
			t.Errorf("空 account 不应渲染身份卡状态 %q", unwanted)
		}
	}
}

func TestPageTreeFullState(t *testing.T) {
	p := pageFixturePlugin(t)
	account := map[string]any{
		"uid":               json.Number("12345"),
		"username":          "alice",
		"displayName":       "爱丽丝",
		"avatarPath":        "/avatars/a.png",
		"vipLevel":          json.Number("2"),
		"level":             json.Number("3"),
		"levelName":         "进阶会员",
		"levelIcon":         "🌱",
		"points":            json.Number("880"),
		"postCount":         json.Number("12"),
		"commentCount":      json.Number("34"),
		"likeReceivedCount": json.Number("56"),
		"favoriteCount":     json.Number("7"),
		"followerCount":     json.Number("8"),
		"joinedAt":          "2026-01-02T03:04:05Z",
		"lastLoginAt":       "2026-12-28T10:00:00Z",
		"radar": []any{
			map[string]any{"key": "upload", "label": "上传", "score": json.Number("8"), "displayScore": json.Number("9")},
			map[string]any{"key": "download", "label": "下载", "score": json.Number("5")},
			map[string]any{"key": "ratio", "label": "分享率", "score": json.Number("7")},
			map[string]any{"key": "seeding", "label": "做种", "score": json.Number("3")},
			map[string]any{"key": "bonus", "label": "魔力", "score": json.Number("6")},
			map[string]any{"key": "active", "label": "活跃", "score": json.Number("4")},
		},
		"badges": []any{
			map[string]any{"name": "初来乍到", "category": "社区成就", "iconText": "🎉", "description": "注册即得"},
			map[string]any{"name": "分享达人", "category": "社区成就", "iconText": "https://cdn.example.com/ignored.png", "description": "分享很多"},
			map[string]any{"name": "尊贵会员", "category": "特殊身份", "imageUrl": "https://cdn.fengchao.chat/badge/vip.png", "description": "尊贵身份"},
			map[string]any{"name": "本地勋章", "category": "特殊身份", "iconPath": "/badges/local.png"},
		},
		"recentCheckIns": []any{
			map[string]any{"date": "2026-12-26", "reward": json.Number("2"), "isMakeUp": false},
			map[string]any{"date": "2026-12-25", "reward": json.Number("3"), "isMakeUp": true},
		},
	}
	status := map[string]any{
		"ptCircle": true, "active": true, "connected": true,
		"cachedAt": "2026-12-29T09:00:00Z",
		"account":  account,
		"checkIn":  map[string]any{"currentStreak": json.Number("5")},
	}
	history := []map[string]any{
		{"date": "2026-12-28 08:30:00", "status": "签到成功", "reward": json.Number("5"), "currentStreak": json.Number("4"), "siteCount": json.Number("12"), "failure_count": json.Number("0")},
		{"date": "2026-12-27 08:30:00", "status": "签到失败", "reason": "boom", "failure_count": json.Number("1")},
		{"date": "2026-12-26 08:30:00", "status": "签到成功", "reward": json.Number("2"), "siteCount": json.Number("11"), "failure_count": json.Number("0")},
		{"date": "2026-11-30 08:30:00", "status": "已签到", "reward": json.Number("1"), "siteCount": json.Number("10"), "failure_count": json.Number("0")},
	}
	snapshot := map[string]any{
		"siteCount":        json.Number("12"),
		"totalUpload":      json.Number("1610612736"),
		"totalDownload":    json.Number("536870912"),
		"ratio":            "2.35",
		"totalSeeding":     json.Number("42"),
		"totalSeedingSize": json.Number("1099511627776"),
	}
	setPageState(p, history, status, snapshot, "2026-12-29 03:10:00")

	tree := p.buildPageTree()
	if len(tree) != 2 {
		t.Fatalf("有记录时应返回 main card + 历史记录卡，实际 %d", len(tree))
	}
	if len(findByComponent(tree, "VAlert")) != 0 {
		t.Error("有记录时不应出现空状态 VAlert")
	}
	for _, want := range []string{
		"爱丽丝", "@alice", "🌱 Lv.3 进阶会员", "VIP 2", "圈内用户",
		"UID 12345", "注册 2026-01-02 03:04", "最后访问 2026-12-28 10:00", "勋章 4",
		"积分", "880", "主题", "12", "回复", "34", "收藏", "7", "获赞", "56", "粉丝", "8",
		"2026 年 12 月", "4 天 · 连签 5", "数据更新：2026-12-29 09:00",
		"成功", "已签 / 补签", "未签", "无数据",
		"我的勋章", "4 枚", "社区成就 · 2", "特殊身份 · 2",
		"初来乍到", "分享达人", "尊贵会员", "本地勋章",
		"PT 人生", "12 个站点", "同步于 2026-12-29 03:10:00",
		"上传", "1.5 GiB", "下载", "512 MiB", "分享率", "2.35", "做种", "42", "做种体积", "1 TiB",
		"签到记录", "最近 5 / 共 5",
	} {
		if !hasText(tree, want) {
			t.Errorf("页面缺少文案 %q", want)
		}
	}
	// 账号头像：相对路径应拼接到 API base。
	imgs := findByComponent(tree, "VImg")
	avatarFound := false
	radarData := ""
	for _, img := range imgs {
		props := img["props"].(map[string]any)
		src, _ := props["src"].(string)
		if src == "https://fengchao.test/avatars/a.png" {
			avatarFound = true
		}
		if strings.HasPrefix(src, "data:image/svg+xml;base64,") {
			radarData = src
		}
	}
	if !avatarFound {
		t.Error("头像相对路径未按上游 asset_url 拼接到 API base")
	}
	if radarData == "" {
		t.Fatal("缺少雷达图 data URI")
	}
	svgBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(radarData, "data:image/svg+xml;base64,"))
	if err != nil {
		t.Fatalf("雷达 data URI 非法 base64: %v", err)
	}
	svg := string(svgBytes)
	for _, want := range []string{"<svg", "上传 9", "下载 5", "分享率 7", "做种 3", "魔力 6", "活跃 4"} {
		if !strings.Contains(svg, want) {
			t.Errorf("雷达 SVG 缺少 %q", want)
		}
	}
	// 勋章图片：imageUrl 保留 https；iconPath 相对路径拼接；iconText 为 URL 时降级为勋章图标。
	badgeTitles := map[string]bool{}
	for _, node := range findByComponent(tree, "div") {
		props, _ := node["props"].(map[string]any)
		if props == nil {
			continue
		}
		if title, ok := props["title"].(string); ok {
			badgeTitles[title] = true
		}
	}
	for _, title := range []string{"注册即得", "分享很多", "尊贵身份", "本地勋章"} {
		if !badgeTitles[title] || badgeTitles[title] == false {
			// 勋章 cell 的 title 为 description 或 name；本地勋章无 description 时用 name。
			if !badgeTitles[title] {
				t.Errorf("勋章 cell 缺少 title %q", title)
			}
		}
	}
	badgeImageFound := false
	for _, img := range imgs {
		props := img["props"].(map[string]any)
		if props["src"] == "https://cdn.fengchao.chat/badge/vip.png" && props["width"] == 40 && props["height"] == 40 && props["contain"] == true {
			badgeImageFound = true
		}
	}
	if !badgeImageFound {
		t.Error("勋章图片属性异常")
	}

	// 签到记录表：5 行（含 overlay 的 12-25 补签），按日期倒序。
	tables := findByComponent(tree, "VTable")
	if len(tables) != 1 {
		t.Fatalf("VTable 数量=%d", len(tables))
	}
	tableProps := tables[0]["props"].(map[string]any)
	if tableProps["hover"] != true || tableProps["density"] != "comfortable" || tableProps["fixed-header"] != true || tableProps["style"] != "min-width: 680px;" {
		t.Errorf("VTable 属性异常: %#v", tableProps)
	}
	var rows []map[string]any
	for _, child := range tables[0]["content"].([]any) {
		if c := child.(map[string]any); c["component"] == "tbody" {
			for _, r := range c["content"].([]any) {
				rows = append(rows, r.(map[string]any))
			}
		}
	}
	if len(rows) != 5 {
		t.Fatalf("表格行数=%d，期望 5", len(rows))
	}
	rowText := func(row map[string]any) []string {
		return collectStrings(row)
	}
	if got := rowText(rows[0]); !strings.Contains(strings.Join(got, "|"), "2026-12-28 08:30:00") || !strings.Contains(strings.Join(got, "|"), "签到成功") {
		t.Errorf("第 1 行异常: %v", got)
	}
	// 12-26 行由论坛记录覆盖为“已签到/论坛记录”，并保留插件记录的 siteCount=11。
	third := strings.Join(rowText(rows[2]), "|")
	if !strings.Contains(third, "2026-12-26 08:30:00") || !strings.Contains(third, "已签到") || !strings.Contains(third, "论坛记录") || !strings.Contains(third, "11") {
		t.Errorf("12-26 合并行异常: %s", third)
	}
	fourth := strings.Join(rowText(rows[3]), "|")
	if !strings.Contains(fourth, "2026-12-25") || !strings.Contains(fourth, "补签") || !strings.Contains(fourth, "3") || !strings.Contains(fourth, "论坛记录") {
		t.Errorf("12-25 补签行异常: %s", fourth)
	}
	if got := rowText(rows[1]); !strings.Contains(strings.Join(got, "|"), "签到失败") || !strings.Contains(strings.Join(got, "|"), "—") {
		t.Errorf("失败行异常: %v", got)
	}

	// 日历：12 月共 31 个日期单元格；12-28 显示 +5；12-27 失败不显示 +0。
	calendar := findCalendarNode(tree)
	if calendar == nil {
		t.Fatal("未找到签到日历")
	}
	calTexts := collectStrings(calendar)
	dayCount := 0
	for _, s := range calTexts {
		if s != "" && s[0] >= '0' && s[0] <= '9' {
			dayCount++
		}
	}
	if dayCount < 31 {
		t.Errorf("日历日期单元格数量=%d，期望至少 31", dayCount)
	}
	if !hasText(calendar, "+5") || !hasText(calendar, "+2") || !hasText(calendar, "+3") {
		t.Errorf("日历奖励标记缺失: %v", calTexts)
	}
	if hasText(calendar, "+0") || hasText(calendar, "+—") {
		t.Error("日历不应显示 +0 或 +—")
	}
	// 历史表来源 chip 颜色。
	chips := findByComponent(tree, "VChip")
	colors := map[string]bool{}
	for _, c := range chips {
		props, _ := c["props"].(map[string]any)
		if col, ok := props["color"].(string); ok {
			colors[col] = true
		}
	}
	for _, wantColor := range []string{"success", "error", "secondary", "primary", "info", "purple", "default"} {
		if !colors[wantColor] {
			t.Errorf("缺少 VChip 颜色 %s", wantColor)
		}
	}
}

// findCalendarNode 通过 “数据更新：” 所在祖先定位日历面板。
func findCalendarNode(tree any) map[string]any {
	var found map[string]any
	var walk func(node any, parent map[string]any)
	walk = func(node any, parent map[string]any) {
		m, ok := node.(map[string]any)
		if !ok {
			if arr, ok := node.([]any); ok {
				for _, child := range arr {
					walk(child, parent)
				}
			}
			return
		}
		if t, _ := m["text"].(string); strings.HasPrefix(t, "数据更新：") && parent != nil {
			found = parent
			return
		}
		if content, ok := m["content"].([]any); ok {
			for _, child := range content {
				walk(child, m)
			}
		}
	}
	walk(tree, nil)
	return found
}

func TestPageTreeHistoryLimitAndRetentionShape(t *testing.T) {
	p := pageFixturePlugin(t)
	history := make([]map[string]any, 0, 95)
	for i := 0; i < 95; i++ {
		day := time.Date(2026, 12, 29, 8, 30, 0, 0, time.UTC).AddDate(0, 0, -i)
		history = append(history, map[string]any{
			"date": day.Format("2006-01-02 15:04:05"), "status": "签到成功", "reward": json.Number("1"),
			"siteCount": json.Number("3"), "failure_count": json.Number("0"),
		})
	}
	setPageState(p, history, map[string]any{}, map[string]any{}, "")
	tree := p.buildPageTree()
	var rows []map[string]any
	for _, child := range findByComponent(tree, "VTable")[0]["content"].([]any) {
		if c := child.(map[string]any); c["component"] == "tbody" {
			for _, r := range c["content"].([]any) {
				rows = append(rows, r.(map[string]any))
			}
		}
	}
	if len(rows) != 90 {
		t.Fatalf("表格最多展示 90 行，实际=%d", len(rows))
	}
	if !hasText(tree, "最近 90 / 共 95") {
		t.Error("缺少 最近 90 / 共 95 提示")
	}
	if len(findByComponent(tree, "VAlert")) != 0 {
		t.Error("有历史记录不应出现空状态提示")
	}
}

func TestPageAccountStateWhenPushDisabled(t *testing.T) {
	p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{"mp_push_enabled": false}))
	account := map[string]any{"username": "bob", "level": json.Number("1"), "levelName": "新手", "points": json.Number("1")}
	setPageState(p, nil, map[string]any{"ptCircle": true, "active": true, "account": account}, nil, "")
	tree := p.buildPageTree()
	if !hasText(tree, "PT 同步已关闭") {
		t.Error("关闭 PT 同步时应显示“PT 同步已关闭”")
	}
	if !hasText(tree, "bob") {
		t.Error("缺少用户名")
	}
	if len(findByComponent(tree, "VAlert")) != 1 {
		t.Error("无历史时应出现空状态 VAlert")
	}
	if !hasText(tree, "勋章 0") {
		t.Error("无勋章时应显示勋章 0")
	}
}

func TestPageActiveStateFallbacks(t *testing.T) {
	p := pageFixturePlugin(t)
	account := map[string]any{"username": "carol", "level": json.Number("2"), "points": json.Number("5"), "uid": json.Number("0")}
	setPageState(p, nil, map[string]any{"active": true, "account": account}, nil, "")
	tree := p.buildPageTree()
	if !hasText(tree, "MP 已接通") {
		t.Error("active=true 且未入圈时应显示 MP 已接通")
	}
	if !hasText(tree, "—") {
		t.Error("uid=0 应按上游逻辑显示 —")
	}
	if !hasText(tree, "UID —") {
		t.Error("缺少 UID — 信息 chip")
	}
	if hasText(tree, "🌱 Lv.2 ") || hasText(tree, "⭐ Lv.2") == false {
		// levelIcon 缺省应为 ⭐
		if !hasText(tree, "⭐ Lv.2") {
			t.Error("levelIcon 缺省应为 ⭐")
		}
	}
	setPageState(p, nil, map[string]any{"account": account}, nil, "")
	tree = p.buildPageTree()
	if !hasText(tree, "等待同步") {
		t.Error("未连接时应显示等待同步")
	}
}

func TestPageHistoryRowsSourceAndSiteCountDefaults(t *testing.T) {
	p := pageFixturePlugin(t)
	history := []map[string]any{
		{"date": "2026-12-29 08:00:00", "status": "已签到", "lastCheckinMoney": json.Number("9"), "forumVerified": true},
		{"date": "2026-12-28 08:00:00", "status": "未知状态", "money": json.Number("4"), "siteCount": json.Number("0")},
	}
	setPageState(p, history, map[string]any{}, map[string]any{}, "")
	tree := p.buildPageTree()
	var rows []map[string]any
	for _, child := range findByComponent(tree, "VTable")[0]["content"].([]any) {
		if c := child.(map[string]any); c["component"] == "tbody" {
			for _, r := range c["content"].([]any) {
				rows = append(rows, r.(map[string]any))
			}
		}
	}
	if len(rows) != 2 {
		t.Fatalf("rows=%d", len(rows))
	}
	first := strings.Join(collectStrings(rows[0]), "|")
	if !strings.Contains(first, "9") || !strings.Contains(first, "论坛记录") || !strings.Contains(first, "—") {
		t.Errorf("第一行异常（应取 lastCheckinMoney、论坛记录、缺省站点 —）: %s", first)
	}
	second := strings.Join(collectStrings(rows[1]), "|")
	if !strings.Contains(second, "未知状态") || !strings.Contains(second, "4") || !strings.Contains(second, "插件记录") || !strings.Contains(second, "0") {
		t.Errorf("第二行异常: %s", second)
	}
}

func TestPageRadarSortedDateAndBadgeColumns(t *testing.T) {
	p := pageFixturePlugin(t)
	// 95 条之外再验证排序稳定：按 date 字符串倒序。
	history := []map[string]any{
		{"date": "2026-12-01 08:00:00", "status": "签到成功", "reward": json.Number("1")},
		{"date": "2026-12-03 08:00:00", "status": "签到成功", "reward": json.Number("3")},
		{"date": "2026-12-02 08:00:00", "status": "签到成功", "reward": json.Number("2")},
	}
	setPageState(p, history, map[string]any{}, map[string]any{}, "")
	tree := p.buildPageTree()
	var rows []map[string]any
	for _, child := range findByComponent(tree, "VTable")[0]["content"].([]any) {
		if c := child.(map[string]any); c["component"] == "tbody" {
			for _, r := range c["content"].([]any) {
				rows = append(rows, r.(map[string]any))
			}
		}
	}
	if got := strings.Join(collectStrings(rows[0]), "|"); !strings.Contains(got, "2026-12-03") {
		t.Errorf("首行应为 12-03: %s", got)
	}
	if got := strings.Join(collectStrings(rows[2]), "|"); !strings.Contains(got, "2026-12-01") {
		t.Errorf("末行应为 12-01: %s", got)
	}
}

func TestPageTableTitlesAndBadgeCellStyle(t *testing.T) {
	p := pageFixturePlugin(t)
	account := map[string]any{
		"username": "x", "level": json.Number("1"), "levelName": "L1",
		"badges": []any{map[string]any{"name": "甲", "category": "", "iconText": "⭐"}},
	}
	setPageState(p, nil, map[string]any{"account": account}, nil, "")
	tree := p.buildPageTree()
	foundCell := false
	for _, n := range findByComponent(tree, "div") {
		props, _ := n["props"].(map[string]any)
		if props == nil {
			continue
		}
		style, _ := props["style"].(string)
		if strings.Contains(style, "flex: 1 1 76px; min-width: 76px;") {
			foundCell = true
			if props["title"] != "甲" {
				t.Errorf("勋章 cell title=%v，期望 甲", props["title"])
			}
		}
	}
	if !foundCell {
		t.Error("未找到勋章单元格样式")
	}
	if !hasText(tree, "社区成就 · 1") {
		t.Error("空分类应归入社区成就")
	}
}
