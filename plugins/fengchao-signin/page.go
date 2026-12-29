package main

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"
)

// buildPageTree 逐项复刻上游 get_page() 的 Vuetify JSON 组件树：
// 身份卡 + 六维能力画像（SVG data URI） + 论坛数据统计 + 勋章分组 + 签到日历 + PT 人生 + 签到记录表。
func (p *Plugin) buildPageTree() []any {
	cfg := p.currentConfig()
	history := asMapSlice(p.historySnapshot())
	status := cloneJSONMap(p.cachedStatus())
	if status == nil {
		status = map[string]any{}
	}
	account, _ := status["account"].(map[string]any)
	checkIn, _ := status["checkIn"].(map[string]any)
	if checkIn == nil {
		checkIn = map[string]any{}
	}
	snapshot := p.lastPushResultSnapshot()
	if snapshot == nil {
		snapshot = map[string]any{}
	}
	apiBase := p.apiBase()
	loc := p.loc
	now := p.nowLocal()

	// 合并论坛侧最近签到记录（论坛记录优先覆盖插件本地记录）。
	if len(account) > 0 {
		byDay := map[string]map[string]any{}
		order := make([]string, 0)
		for _, item := range history {
			day := truncateRunes(pyStrOrEmpty(item["date"]), 10)
			if day == "" {
				continue
			}
			if _, ok := byDay[day]; !ok {
				order = append(order, day)
			}
			byDay[day] = item
		}
		for _, item := range asMapSlice(account["recentCheckIns"]) {
			day := truncateRunes(pyStrOrEmpty(item["date"]), 10)
			if day == "" {
				continue
			}
			existing := byDay[day]
			merged := map[string]any{}
			for k, v := range existing {
				merged[k] = v
			}
			date := pyStrOrEmpty(existing["date"])
			if date == "" {
				date = day
			}
			merged["date"] = date
			if pyTruthy(item["isMakeUp"]) {
				merged["status"] = "补签"
			} else {
				merged["status"] = "已签到"
			}
			merged["reward"] = safeNonnegativeInt(item["reward"])
			merged["failure_count"] = 0
			merged["forumVerified"] = true
			if existing == nil {
				order = append(order, day)
			}
			byDay[day] = merged
		}
		history = make([]map[string]any, 0, len(order))
		for _, day := range order {
			history = append(history, byDay[day])
		}
	}

	assetURL := func(value any) string {
		text := strings.TrimSpace(pyStrOrEmpty(value))
		if text == "" || strings.HasPrefix(text, "data:") {
			return ""
		}
		if strings.HasPrefix(text, "http://") || strings.HasPrefix(text, "https://") {
			source, err1 := url.Parse(apiBase)
			target, err2 := url.Parse(text)
			if err1 != nil || err2 != nil {
				return ""
			}
			if target.Scheme != "http" && target.Scheme != "https" {
				return ""
			}
			if source.Scheme == "https" && target.Scheme != "https" {
				return ""
			}
			return text
		}
		return apiBase + "/" + strings.TrimLeft(text, "/")
	}

	surface := "background-color: rgb(var(--v-theme-surface)); color: rgb(var(--v-theme-on-surface)); border: 1px solid rgba(var(--v-theme-on-surface), 0.12); border-radius: 8px;"
	glass := "background-color: rgba(var(--v-theme-surface), 0.72); color: rgb(var(--v-theme-on-surface)); border: 1px solid rgba(var(--v-theme-on-surface), 0.10); border-radius: 10px;"

	stat := func(icon, label, value, color string, cols, md int) map[string]any {
		props := map[string]any{"cols": cols, "class": "pa-1"}
		if md > 0 {
			props["md"] = md
		}
		iconProps := map[string]any{"size": 15, "class": "flex-shrink-0"}
		if color != "" {
			iconProps["style"] = "color: " + color + ";"
		} else {
			iconProps["style"] = "color: rgb(var(--v-theme-primary));"
		}
		return map[string]any{
			"component": "VCol",
			"props":     props,
			"content": []any{
				map[string]any{
					"component": "div",
					"props":     map[string]any{"class": "d-flex flex-column align-center justify-center pa-1", "style": glass},
					"content": []any{
						map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center justify-center ga-1"}, "content": []any{
							map[string]any{"component": "VIcon", "props": iconProps, "text": icon},
							map[string]any{"component": "span", "props": map[string]any{"class": "text-subtitle-2 font-weight-bold", "style": "line-height: 1.15;"}, "text": value},
						}},
						map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis mt-1", "style": "line-height: 1.2;"}, "text": label},
					},
				},
			},
		}
	}

	sectionTitle := func(icon, text string, extra any) map[string]any {
		content := []any{
			map[string]any{"component": "VIcon", "props": map[string]any{"size": "small", "class": "mr-2", "style": "color: rgb(var(--v-theme-primary));"}, "text": icon},
			map[string]any{"component": "span", "props": map[string]any{"class": "font-weight-bold"}, "text": text},
			map[string]any{"component": "VSpacer"},
		}
		if extra != nil {
			content = append(content, extra)
		}
		return map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center mb-2"}, "content": content}
	}

	// ==================== 签到日历 ====================
	monthKey := now.Format("2006-01")
	signedDays := map[int]map[string]string{}
	for _, record := range history {
		dateText := pyStrOrEmpty(record["date"])
		if !strings.HasPrefix(dateText, monthKey) {
			continue
		}
		dayNumber := 0
		if len(dateText) >= 10 {
			var y, m, d int
			if _, err := fmt.Sscanf(dateText[:10], "%d-%d-%d", &y, &m, &d); err == nil {
				dayNumber = d
			}
		}
		if dayNumber == 0 {
			continue
		}
		rawStatus := pyStrOrEmpty(record["status"])
		tone := "success"
		if strings.Contains(rawStatus, "失败") {
			tone = "error"
		} else if strings.Contains(rawStatus, "已签到") || strings.Contains(rawStatus, "补签") {
			tone = "info"
		}
		reward := record["reward"]
		if _, ok := record["reward"]; !ok {
			if v, ok := record["lastCheckinMoney"]; ok {
				reward = v
			} else if v, ok := record["money"]; ok {
				reward = v
			} else {
				reward = 0
			}
		}
		signedDays[dayNumber] = map[string]string{"tone": tone, "reward": formatReward(reward)}
	}
	calendarRows := []any{
		map[string]any{"component": "div", "props": map[string]any{"class": "d-flex justify-space-between mb-1"}, "content": func() []any {
			cells := make([]any, 0, 7)
			for _, label := range []string{"日", "一", "二", "三", "四", "五", "六"} {
				cells = append(cells, map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-center text-medium-emphasis", "style": "width: 14.285%;"}, "text": label})
			}
			return cells
		}()},
	}
	for _, week := range monthDaysCalendar(now.Year(), int(now.Month())) {
		cells := make([]any, 0, len(week))
		for _, day := range week {
			if day == 0 {
				cells = append(cells, map[string]any{"component": "div", "props": map[string]any{"style": "width: 14.285%; height: 38px;"}})
				continue
			}
			item, signed := signedDays[day]
			tone := ""
			if signed {
				tone = item["tone"]
			}
			dayStyle := "width: 30px; height: 34px; border-radius: 6px; border: 1px solid rgba(var(--v-theme-on-surface), 0.10);"
			if tone != "" {
				dayStyle += fmt.Sprintf(" background-color: rgba(var(--v-theme-%s), 0.12); color: rgb(var(--v-theme-%s)); border-color: rgba(var(--v-theme-%s), 0.28);", tone, tone, tone)
			} else if day == now.Day() {
				dayStyle += " border-color: rgb(var(--v-theme-primary));"
			}
			content := []any{
				map[string]any{"component": "div", "props": map[string]any{"class": "text-caption", "style": "line-height: 1;"}, "text": fmt.Sprintf("%d", day)},
			}
			reward := ""
			if signed {
				reward = item["reward"]
			}
			if reward != "" && reward != "0" && reward != "—" {
				content = append(content, map[string]any{"component": "div", "props": map[string]any{"class": "font-weight-bold", "style": "font-size: 9px; line-height: 1; white-space: nowrap;"}, "text": "+" + reward})
			}
			cells = append(cells, map[string]any{
				"component": "div",
				"props":     map[string]any{"class": "d-flex align-center justify-center", "style": "width: 14.285%; height: 38px;"},
				"content": []any{
					map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-column align-center justify-center", "style": dayStyle}, "content": content},
				},
			})
		}
		calendarRows = append(calendarRows, map[string]any{"component": "div", "props": map[string]any{"class": "d-flex justify-space-between mb-1"}, "content": cells})
	}
	updateTime := firstTruthy(status["cachedAt"], p.lastPushTimeValue(), "")
	streakValue := any(0)
	if v, ok := checkIn["currentStreak"]; ok {
		streakValue = v
	}
	calendarPanel := map[string]any{
		"component": "div",
		"props":     map[string]any{"class": "pa-3", "style": surface + " height: 100%;"},
		"content": []any{
			map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center mb-2"}, "content": []any{
				map[string]any{"component": "VIcon", "props": map[string]any{"size": "small", "class": "mr-2", "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-calendar-month-outline"},
				map[string]any{"component": "span", "props": map[string]any{"class": "font-weight-bold"}, "text": fmt.Sprintf("%d 年 %d 月", now.Year(), int(now.Month()))},
				map[string]any{"component": "VSpacer"},
				map[string]any{"component": "span", "props": map[string]any{"class": "text-caption text-medium-emphasis"}, "text": fmt.Sprintf("%d 天 · 连签 %s", len(signedDays), pyStr(streakValue))},
			}},
			map[string]any{"component": "VDivider", "props": map[string]any{"class": "mb-2"}},
		},
	}
	calendarPanel["content"] = append(calendarPanel["content"].([]any), calendarRows...)
	calendarPanel["content"] = append(calendarPanel["content"].([]any),
		map[string]any{"component": "div", "props": map[string]any{"class": "d-flex justify-center flex-wrap ga-2 mt-2"}, "content": []any{
			map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": "success"}, "text": "成功"},
			map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": "info"}, "text": "已签 / 补签"},
			map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": "error"}, "text": "未签"},
			map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": "default"}, "text": "无数据"},
		}},
		map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis mt-2", "style": "text-align: right;"}, "text": "数据更新：" + formatISO(updateTime, loc)},
	)

	// ==================== 身份 / 统计 / 雷达 / 勋章 ====================
	var identityBlock []any
	var statCards []any
	var radarImg string
	var badgePanels []any
	badgeCount := 0
	accountState := "等待同步"
	var identityContent []any

	if len(account) > 0 {
		displayName := pyStrOrEmpty(account["displayName"])
		if displayName == "" {
			displayName = pyStrOrEmpty(account["username"])
		}
		if displayName == "" {
			displayName = "蜂巢用户"
		}
		username := pyStrOrEmpty(account["username"])
		if username == "" {
			username = "—"
		}
		avatar := assetURL(account["avatarPath"])
		var avatarContent []any
		if avatar != "" {
			avatarContent = []any{map[string]any{"component": "VImg", "props": map[string]any{"src": avatar, "alt": displayName, "cover": true}}}
		} else {
			avatarContent = []any{map[string]any{"component": "VIcon", "props": map[string]any{"size": 46, "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-account"}}
		}
		if !cfg.MPPushEnabled {
			accountState = "PT 同步已关闭"
		} else if pyTruthy(status["ptCircle"]) {
			accountState = "圈内用户"
		} else if pyTruthy(status["active"]) {
			accountState = "MP 已接通"
		} else {
			accountState = "等待同步"
		}
		level := safeNonnegativeInt(account["level"])
		levelName := pyStrOrEmpty(account["levelName"])
		levelIcon := pyStrOrEmpty(account["levelIcon"])
		if levelIcon == "" {
			levelIcon = "⭐"
		}
		vipLevel := safeNonnegativeInt(account["vipLevel"])
		uid := pyStrOrEmpty(account["uid"])
		if uid == "" {
			uid = "—"
		}
		joinedAt := formatISO(account["joinedAt"], loc)
		lastLogin := formatISO(account["lastLoginAt"], loc)

		badgeItems := asMapSlice(account["badges"])
		categoryOf := func(badge map[string]any) string {
			cat := strings.TrimSpace(pyStrOrEmpty(badge["category"]))
			if cat == "" {
				cat = "社区成就"
			}
			return cat
		}
		sort.SliceStable(badgeItems, func(i, j int) bool {
			return categoryOf(badgeItems[i]) < categoryOf(badgeItems[j])
		})
		badgeCount = len(badgeItems)

		radarItems := asMapSlice(account["radar"])
		if len(radarItems) > 6 {
			radarItems = radarItems[:6]
		}
		if len(radarItems) > 0 {
			radarImg = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(buildRadarSVG(radarItems)))
		}

		nameChips := []any{
			map[string]any{"component": "VChip", "props": map[string]any{"size": "small", "variant": "tonal", "color": "primary", "class": "mr-1 mb-1", "title": "论坛等级"}, "text": strings.TrimSpace(fmt.Sprintf("%s Lv.%d %s", levelIcon, level, levelName))},
		}
		if vipLevel > 0 {
			nameChips = append(nameChips, map[string]any{
				"component": "VChip",
				"props":     map[string]any{"size": "small", "variant": "tonal", "color": "purple", "class": "mr-1 mb-1", "title": "VIP 等级"},
				"content": []any{
					map[string]any{"component": "VIcon", "props": map[string]any{"size": 14, "class": "mr-1"}, "text": "mdi-crown"},
					map[string]any{"component": "span", "text": fmt.Sprintf("VIP %d", vipLevel)},
				},
			})
		}
		nameChips = append(nameChips, map[string]any{"component": "VChip", "props": map[string]any{"size": "small", "variant": "tonal", "color": "primary", "class": "mr-1 mb-1"}, "text": accountState})

		infoChip := func(icon, color, text, title string) map[string]any {
			return map[string]any{
				"component": "VChip",
				"props":     map[string]any{"size": "small", "variant": "outlined", "class": "mr-1 mb-1", "title": title, "color": color},
				"content": []any{
					map[string]any{"component": "VIcon", "props": map[string]any{"size": 14, "class": "mr-1", "style": "color: " + color + ";"}, "text": icon},
					map[string]any{"component": "span", "props": map[string]any{"class": "text-caption"}, "text": text},
				},
			}
		}
		infoChips := []any{
			infoChip("mdi-identifier", "#7c3aed", "UID "+uid, "用户 UID"),
			infoChip("mdi-calendar-account", "#16a34a", "注册 "+joinedAt, "注册时间"),
			infoChip("mdi-clock-outline", "#2563eb", "最后访问 "+lastLogin, "最后访问"),
			infoChip("mdi-medal-outline", "#ea580c", fmt.Sprintf("勋章 %d", badgeCount), "勋章总数"),
		}
		identityContent = []any{
			map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-column pa-3", "style": glass + " height: 100%;"}, "content": []any{
				map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center ga-4"}, "content": []any{
					map[string]any{"component": "VAvatar", "props": map[string]any{"size": 84, "color": "surface-variant", "class": "flex-shrink-0"}, "content": avatarContent},
					map[string]any{"component": "div", "props": map[string]any{"class": "min-w-0"}, "content": []any{
						map[string]any{"component": "div", "props": map[string]any{"class": "text-h5 font-weight-bold", "style": "overflow-wrap: anywhere;"}, "text": displayName},
						map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis mt-1"}, "text": "@" + username},
						map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-wrap align-center mt-2"}, "content": nameChips},
					}},
				}},
				map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-wrap mt-auto pt-3"}, "content": infoChips},
			}},
		}
		identityBlock = identityContent

		statValue := func(key string, def any) string {
			if v, ok := account[key]; ok {
				return pyStr(v)
			}
			return pyStr(def)
		}
		statCards = []any{
			stat("mdi-coins", "积分", statValue("points", "—"), "#0d9488", 6, 0),
			stat("mdi-file-document-outline", "主题", statValue("postCount", "—"), "#4f46e5", 6, 0),
			stat("mdi-message-reply-outline", "回复", statValue("commentCount", "—"), "#0891b2", 6, 0),
			stat("mdi-star-outline", "收藏", statValue("favoriteCount", "—"), "#9333ea", 6, 0),
			stat("mdi-thumb-up-outline", "获赞", statValue("likeReceivedCount", "—"), "#db2777", 6, 0),
			stat("mdi-account-heart-outline", "粉丝", statValue("followerCount", "—"), "#14b8a6", 6, 0),
		}

		// 勋章按分类分组后按最短列贪心分为 3 列（与上游列高估算完全一致）。
		grouped := map[string][]map[string]any{}
		groupOrder := make([]string, 0)
		for _, badge := range badgeItems {
			cat := categoryOf(badge)
			if _, ok := grouped[cat]; !ok {
				groupOrder = append(groupOrder, cat)
			}
			grouped[cat] = append(grouped[cat], badge)
		}
		if len(groupOrder) > 0 {
			columns := [][]any{{}, {}, {}}
			heights := []float64{0, 0, 0}
			for _, cat := range groupOrder {
				items := grouped[cat]
				badgeCells := make([]any, 0, len(items))
				for _, badge := range items {
					iconPath := assetURL(badge["imageUrl"])
					if iconPath == "" {
						iconPath = assetURL(badge["iconPath"])
					}
					var icon map[string]any
					if iconPath != "" {
						icon = map[string]any{"component": "VImg", "props": map[string]any{"src": iconPath, "alt": firstTruthyString(badge["name"], "勋章"), "width": 40, "height": 40, "contain": true}}
					} else if pyTruthy(badge["iconText"]) {
						iconText := pyStr(badge["iconText"])
						if strings.HasPrefix(iconText, "http://") || strings.HasPrefix(iconText, "https://") || strings.HasPrefix(iconText, "//") {
							icon = map[string]any{"component": "VIcon", "props": map[string]any{"size": 32, "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-medal-outline"}
						} else {
							icon = map[string]any{"component": "span", "props": map[string]any{"style": "font-size: 26px; line-height: 1;"}, "text": iconText}
						}
					} else {
						icon = map[string]any{"component": "VIcon", "props": map[string]any{"size": 32, "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-medal-outline"}
					}
					badgeCells = append(badgeCells, map[string]any{
						"component": "div",
						"props": map[string]any{
							"class": "d-flex flex-column align-center justify-start",
							"style": "box-sizing: border-box; padding: 6px 4px; border-radius: 8px; border: 1px solid rgba(var(--v-theme-on-surface), 0.10); overflow: hidden; flex: 1 1 76px; min-width: 76px;",
							"title": firstTruthyString(firstTruthy(badge["description"], badge["name"]), "勋章"),
						},
						"content": []any{
							map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center justify-center flex-shrink-0", "style": "width: 40px; height: 40px;"}, "content": []any{icon}},
							map[string]any{"component": "div", "props": map[string]any{"class": "text-center", "style": "font-size: 11px; line-height: 1.25; margin-top: 3px; max-width: 100%; overflow: hidden; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; word-break: break-all;"}, "text": firstTruthyString(badge["name"], "勋章")},
						},
					})
				}
				card := map[string]any{
					"component": "div",
					"props":     map[string]any{"style": glass + " padding: 10px;", "title": cat},
					"content": []any{
						map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis mb-1"}, "text": fmt.Sprintf("%s · %d", cat, len(items))},
						map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-wrap ga-2"}, "content": badgeCells},
					},
				}
				idx := 0
				for i := 1; i < 3; i++ {
					if heights[i] < heights[idx] {
						idx = i
					}
				}
				columns[idx] = append(columns[idx], card)
				rows := (len(items) + 1) / 2
				heights[idx] += 26 + 20 + 12 + float64(rows)*78 + float64(rows-1)*8
			}
			for _, col := range columns {
				badgePanels = append(badgePanels, map[string]any{
					"component": "div",
					"props":     map[string]any{"class": "d-flex flex-column", "style": "flex: 1 1 240px; min-width: 240px; gap: 12px;"},
					"content":   col,
				})
			}
		}
	} else {
		identityBlock = []any{
			map[string]any{
				"component": "div",
				"props":     map[string]any{"class": "d-flex align-center ga-3 pa-3", "style": glass + " height: 100%;"},
				"content": []any{
					map[string]any{"component": "VAvatar", "props": map[string]any{"size": 64, "color": "surface-variant"}, "content": []any{
						map[string]any{"component": "VIcon", "props": map[string]any{"size": 34, "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-hexagon-multiple-outline"},
					}},
					map[string]any{"component": "div", "content": []any{
						map[string]any{"component": "div", "props": map[string]any{"class": "text-h6 font-weight-bold"}, "text": "蜂巢"},
						map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis"}, "text": "等待 MP 专用 Key 完成首次连接"},
					}},
				},
			},
		}
	}

	var radarBody any = map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis text-center"}, "text": "完成首次连接后展示六维画像"}
	if radarImg != "" {
		radarBody = map[string]any{"component": "VImg", "props": map[string]any{
			"src": radarImg, "alt": "能力画像", "width": "100%", "height": "100%", "contain": true,
			"max-width": "100%", "max-height": "100%",
		}}
	}
	radarPanel := map[string]any{
		"component": "div",
		"props":     map[string]any{"style": glass + " position: absolute; top: 4px; right: 4px; bottom: 4px; left: 4px; overflow: hidden;"},
		"content": []any{
			map[string]any{"component": "div", "props": map[string]any{
				"class": "d-flex align-center",
				"style": "position: absolute; top: 8px; left: 10px; z-index: 1; padding: 2px 8px; border-radius: 99px; background-color: rgba(var(--v-theme-surface), 0.78); border: 1px solid rgba(var(--v-theme-on-surface), 0.10);",
			}, "content": []any{
				map[string]any{"component": "VIcon", "props": map[string]any{"size": "small", "class": "mr-1", "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-radar"},
				map[string]any{"component": "span", "props": map[string]any{"class": "font-weight-bold", "style": "font-size: 12px;"}, "text": "能力画像"},
			}},
			map[string]any{"component": "div", "props": map[string]any{"class": "d-flex justify-center align-center", "style": "height: 100%; min-height: 0;"}, "content": []any{radarBody}},
		},
	}

	mainContent := []any{
		map[string]any{"component": "VRow", "props": map[string]any{"class": "ma-0"}, "content": []any{
			map[string]any{"component": "VCol", "props": map[string]any{"cols": 12, "md": 4, "class": "pa-3"}, "content": identityBlock},
			map[string]any{"component": "VCol", "props": map[string]any{"cols": 12, "md": 4, "class": "pa-3", "style": "position: relative;"}, "content": []any{radarPanel}},
			map[string]any{"component": "VCol", "props": map[string]any{"cols": 12, "md": 4, "class": "pa-3"}, "content": []any{
				map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-column pa-3", "style": glass + " height: 100%;"}, "content": []any{
					sectionTitle("mdi-chart-box-outline", "论坛数据", nil),
					map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-grow-1 flex-column justify-center"}, "content": []any{
						map[string]any{"component": "VRow", "props": map[string]any{"dense": true, "class": "mx-n1"}, "content": statCards},
					}},
				}},
			}},
		}},
	}

	var badgeContent []any
	if len(badgePanels) > 0 {
		badgeContent = badgePanels
	} else {
		badgeContent = []any{map[string]any{"component": "div", "props": map[string]any{"class": "text-caption text-medium-emphasis"}, "text": "完成首次连接后展示论坛勋章"}}
	}
	mainContent = append(mainContent, map[string]any{"component": "VRow", "props": map[string]any{"class": "ma-0"}, "content": []any{
		map[string]any{"component": "VCol", "props": map[string]any{"cols": 12, "md": 8, "class": "pa-3"}, "content": []any{
			sectionTitle("mdi-medal-outline", "我的勋章", map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": "primary"}, "text": fmt.Sprintf("%d 枚", badgeCount)}),
			map[string]any{"component": "div", "props": map[string]any{"class": "d-flex flex-wrap align-start", "style": "gap: 12px; max-height: 340px; overflow-y: auto; scrollbar-width: thin; padding-right: 4px;"}, "content": badgeContent},
		}},
		map[string]any{"component": "VCol", "props": map[string]any{"cols": 12, "md": 4, "class": "pa-3"}, "content": []any{calendarPanel}},
	}})

	if len(snapshot) > 0 {
		snapshotValue := func(key string, def any) any {
			if v, ok := snapshot[key]; ok {
				return v
			}
			return def
		}
		syncTime := p.lastPushTimeValue()
		if syncTime == "" {
			syncTime = "—"
		}
		mainContent = append(mainContent,
			map[string]any{"component": "VDivider"},
			map[string]any{"component": "div", "props": map[string]any{"class": "pa-3"}, "content": []any{
				map[string]any{"component": "div", "props": map[string]any{"class": "d-flex align-center flex-wrap ga-2 mb-2"}, "content": []any{
					map[string]any{"component": "VIcon", "props": map[string]any{"size": "small", "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-chart-box-outline"},
					map[string]any{"component": "span", "props": map[string]any{"class": "font-weight-bold"}, "text": "PT 人生"},
					map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": "primary"}, "text": fmt.Sprintf("%s 个站点", pyStr(snapshotValue("siteCount", 0)))},
					map[string]any{"component": "VSpacer"},
					map[string]any{"component": "span", "props": map[string]any{"class": "text-caption text-medium-emphasis"}, "text": "同步于 " + syncTime},
				}},
				map[string]any{"component": "VRow", "props": map[string]any{"dense": true, "class": "mx-n1"}, "content": []any{
					stat("mdi-upload", "上传", formatBytes(snapshotValue("totalUpload", "0")), "#10b981", 6, 3),
					stat("mdi-download", "下载", formatBytes(snapshotValue("totalDownload", "0")), "#3b82f6", 6, 3),
					stat("mdi-swap-vertical-bold", "分享率", pyStr(snapshotValue("ratio", "—")), "#f59e0b", 6, 2),
					stat("mdi-seed-outline", "做种", pyStr(snapshotValue("totalSeeding", 0)), "#14b8a6", 6, 2),
					stat("mdi-database-outline", "做种体积", formatBytes(snapshotValue("totalSeedingSize", "0")), "#8b5cf6", 6, 2),
				}},
			}},
		)
	}

	components := []any{
		map[string]any{
			"component": "VCard",
			"props":     map[string]any{"variant": "outlined", "class": "mb-4", "style": surface},
			"content": []any{
				map[string]any{"component": "VCardText", "props": map[string]any{"class": "pa-0"}, "content": mainContent},
			},
		},
	}

	if len(history) == 0 {
		components = append(components, map[string]any{
			"component": "VAlert",
			"props":     map[string]any{"type": "info", "variant": "tonal", "density": "compact", "text": "暂无签到记录", "prepend-icon": "mdi-information-outline"},
		})
		return components
	}

	sort.SliceStable(history, func(i, j int) bool {
		return pyStrOrEmpty(history[i]["date"]) > pyStrOrEmpty(history[j]["date"])
	})
	total := len(history)
	if len(history) > 90 {
		history = history[:90]
	}
	rows := make([]any, 0, len(history))
	for _, record := range history {
		state := pyStrOrEmpty(record["status"])
		if state == "" {
			state = "未知"
		}
		tone := "success"
		if strings.Contains(state, "失败") {
			tone = "error"
		} else if strings.Contains(state, "已签到") || strings.Contains(state, "补签") {
			tone = "info"
		}
		reward := record["reward"]
		if _, ok := record["reward"]; !ok {
			if v, ok := record["lastCheckinMoney"]; ok {
				reward = v
			} else if v, ok := record["money"]; ok {
				reward = v
			} else {
				reward = 0
			}
		}
		siteCount := "—"
		if v, ok := record["siteCount"]; ok {
			siteCount = pyStr(v)
		}
		sourceColor := "secondary"
		sourceText := "插件记录"
		if pyTruthy(record["forumVerified"]) {
			sourceColor = "success"
			sourceText = "论坛记录"
		}
		rows = append(rows, map[string]any{"component": "tr", "content": []any{
			map[string]any{"component": "td", "props": map[string]any{"style": "white-space: nowrap;"}, "text": pyStrOrEmpty(record["date"])},
			map[string]any{"component": "td", "content": []any{
				map[string]any{"component": "VChip", "props": map[string]any{"size": "small", "variant": "tonal", "color": tone}, "text": state},
			}},
			map[string]any{"component": "td", "props": map[string]any{"style": "white-space: nowrap;"}, "text": formatReward(reward)},
			map[string]any{"component": "td", "content": []any{
				map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal", "color": sourceColor}, "text": sourceText},
			}},
			map[string]any{"component": "td", "props": map[string]any{"style": "white-space: nowrap;"}, "text": siteCount},
		}})
	}
	components = append(components, map[string]any{
		"component": "VCard",
		"props":     map[string]any{"variant": "outlined", "class": "mb-4"},
		"content": []any{
			map[string]any{"component": "VCardTitle", "props": map[string]any{"class": "d-flex align-center py-3"}, "content": []any{
				map[string]any{"component": "VIcon", "props": map[string]any{"size": "small", "class": "mr-2", "style": "color: rgb(var(--v-theme-primary));"}, "text": "mdi-history"},
				map[string]any{"component": "span", "props": map[string]any{"class": "text-subtitle-1 font-weight-bold"}, "text": "签到记录"},
				map[string]any{"component": "VSpacer"},
				map[string]any{"component": "VChip", "props": map[string]any{"size": "x-small", "variant": "tonal"}, "text": fmt.Sprintf("最近 %d / 共 %d", len(rows), total)},
			}},
			map[string]any{"component": "VDivider"},
			map[string]any{"component": "div", "props": map[string]any{"style": "max-height: 520px; overflow: auto; scrollbar-width: thin;"}, "content": []any{
				map[string]any{"component": "VTable", "props": map[string]any{"hover": true, "density": "comfortable", "fixed-header": true, "style": "min-width: 680px;"}, "content": []any{
					map[string]any{"component": "thead", "content": []any{
						map[string]any{"component": "tr", "content": []any{
							map[string]any{"component": "th", "text": "时间"},
							map[string]any{"component": "th", "text": "状态"},
							map[string]any{"component": "th", "text": "奖励"},
							map[string]any{"component": "th", "text": "来源"},
							map[string]any{"component": "th", "text": "同步站点"},
						}},
					}},
					map[string]any{"component": "tbody", "content": rows},
				}},
			}},
		},
	})
	return components
}

// lastPushTimeValue 读取最近一次快照同步时间（本地字符串）。
func (p *Plugin) lastPushTimeValue() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastPushTime
}

// firstTruthyString 返回第一个真值的字符串形式。
func firstTruthyString(value any, fallback string) string {
	text := pyStrOrEmpty(value)
	if text == "" {
		return fallback
	}
	return text
}

// buildRadarSVG 与论坛 UserProfileRadarPanel 完全一致的六维雷达 SVG（论坛浅色主题色值）。
func buildRadarSVG(dimensions []map[string]any) string {
	const size = 198.0
	const center = size / 2.0
	const radius = 56.0
	const labelRadius = 62.0
	total := len(dimensions)
	if total == 0 {
		return ""
	}
	radarPoint := func(index int, distance float64) (float64, float64, float64) {
		angle := (-math.Pi / 2.0) + ((math.Pi * 2.0 * float64(index)) / float64(total))
		return angle, center + math.Cos(angle)*distance, center + math.Sin(angle)*distance
	}
	toPoints := func(points [][3]float64) string {
		parts := make([]string, 0, len(points))
		for _, p := range points {
			parts = append(parts, fmt.Sprintf("%.2f,%.2f", p[1], p[2]))
		}
		return strings.Join(parts, " ")
	}
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 198 198" width="198" height="198">`)
	for level := 1; level <= 4; level++ {
		ringRadius := radius * (float64(level) / 4.0)
		ringPoints := make([][3]float64, 0, total)
		for i := 0; i < total; i++ {
			_, x, y := radarPoint(i, ringRadius)
			ringPoints = append(ringPoints, [3]float64{0, x, y})
		}
		fill := ` fill="none"`
		if level == 4 {
			fill = ` fill="#f5f5f5" fill-opacity="0.35"`
		}
		b.WriteString(fmt.Sprintf(`<polygon points="%s" stroke="#e0e0e0" stroke-width="0.9"%s/>`, toPoints(ringPoints), fill))
	}
	for i := 0; i < total; i++ {
		_, x, y := radarPoint(i, radius)
		b.WriteString(fmt.Sprintf(`<line x1="%.2f" y1="%.2f" x2="%.2f" y2="%.2f" stroke="#e0e0e0" stroke-width="0.9"/>`, center, center, x, y))
	}
	valuePoints := make([][3]float64, 0, total)
	for i, dimension := range dimensions {
		score := safeNonnegativeInt(dimension["score"])
		if score > 10 {
			score = 10
		}
		_, x, y := radarPoint(i, (float64(score)/10.0)*radius)
		valuePoints = append(valuePoints, [3]float64{0, x, y})
	}
	b.WriteString(fmt.Sprintf(`<polygon points="%s" fill="#141414" fill-opacity="0.08" stroke="#141414" stroke-width="1.5"/>`, toPoints(valuePoints)))
	for _, p := range valuePoints {
		b.WriteString(fmt.Sprintf(`<circle cx="%.2f" cy="%.2f" r="3" fill="#ffffff" stroke="#141414" stroke-width="1.4"/>`, p[1], p[2]))
	}
	b.WriteString(fmt.Sprintf(`<circle cx="%.2f" cy="%.2f" r="6" fill="#ffffff" stroke="#e0e0e0" stroke-width="0.9"/>`, center, center))
	for i, dimension := range dimensions {
		angle, x, y := radarPoint(i, labelRadius)
		anchor := "start"
		if math.Abs(math.Cos(angle)) < 0.2 {
			anchor = "middle"
		} else if math.Cos(angle) < 0 {
			anchor = "end"
		}
		verticalOffset := 2.0
		if math.Sin(angle) > 0.85 {
			verticalOffset = 8
		} else if math.Sin(angle) < -0.85 {
			verticalOffset = -3
		}
		displayScore := dimension["score"]
		if v, ok := dimension["displayScore"]; ok {
			displayScore = v
		}
		labelText := firstTruthyString(dimension["label"], "—")
		label := fmt.Sprintf("%s %d", xmlEscape(labelText), safeNonnegativeInt(displayScore))
		b.WriteString(fmt.Sprintf(`<text x="%.2f" y="%.2f" text-anchor="%s" fill="#6b6b6b" font-size="10" font-weight="600">%s</text>`,
			x, y+verticalOffset, anchor, label))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func xmlEscape(value string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return replacer.Replace(value)
}

// monthDaysCalendar 对应 Python calendar.Calendar(firstweekday=6).monthdayscalendar(year, month)。
// 返回按周分组的日期（0 表示月外占位），每周从周日开始。
func monthDaysCalendar(year, month int) [][]int {
	first := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
	offset := int(first.Weekday()) // Sunday=0 ... Saturday=6
	daysInMonth := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
	days := make([]int, 0, 42)
	for i := 0; i < offset; i++ {
		days = append(days, 0)
	}
	for d := 1; d <= daysInMonth; d++ {
		days = append(days, d)
	}
	for len(days)%7 != 0 {
		days = append(days, 0)
	}
	weeks := make([][]int, 0, len(days)/7)
	for i := 0; i < len(days); i += 7 {
		week := make([]int, 7)
		copy(week, days[i:i+7])
		weeks = append(weeks, week)
	}
	return weeks
}
