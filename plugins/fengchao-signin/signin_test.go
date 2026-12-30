package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func baseAccount() map[string]any {
	return map[string]any{
		"uid": json.Number("12345"), "username": "alice", "displayName": "Alice",
		"level": json.Number("2"), "levelName": "Lv2", "levelIcon": "🌱", "points": json.Number("10"),
	}
}

func signinRouter() *forumRouter {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{
		"userId": 12345,
		"status": map[string]any{
			"ptCircle": true, "active": true, "connected": true,
			"account": baseAccount(),
			"checkIn": map[string]any{"currentStreak": json.Number("4")},
		},
	}})
	router.on("POST", pathCheckIn, 200, map[string]any{"data": map[string]any{
		"alreadyCheckedIn": false,
		"reward":           json.Number("5"),
		"currentStreak":    json.Number("5"),
		"date":             "2026-12-29",
		"checkIn": map[string]any{
			"checkedInToday":  true,
			"todayReward":     json.Number("5"),
			"todayIsMakeUp":   false,
			"currentStreak":   json.Number("5"),
			"maxStreak":       json.Number("10"),
			"lastCheckInDate": "2026-12-29",
		},
	}})
	router.on("GET", pathStatus, 200, map[string]any{"data": map[string]any{
		"ptCircle": true, "active": true, "connected": true,
		"account": baseAccount(),
		"checkIn": map[string]any{"currentStreak": json.Number("5")},
	}})
	return router
}

func TestSigninSuccessWithGapSnapshotStillSucceeds(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	ok := p.runSignin(context.Background(), "定时任务", false)
	if !ok {
		t.Fatal("签到应成功")
	}
	// 身份刷新（GET /me）+ 签到（POST check-in）；身份刷新后 cachedAt 新鲜，不再额外拉 status。
	paths := router.paths()
	wantPaths := []string{"GET " + pathMe, "POST " + pathCheckIn}
	if len(paths) != len(wantPaths) {
		t.Fatalf("请求序列=%v，期望=%v", paths, wantPaths)
	}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] {
			t.Errorf("请求[%d]=%s，期望=%s", i, paths[i], wantPaths[i])
		}
	}
	// 基线 fakeHost 不提供 site.userdata，快照失败但不影响签到结果。
	msgs := host.messagesCopy()
	if len(msgs) != 2 {
		t.Fatalf("应发送 2 条通知（圈子认证通过 + 签到成功），实际=%d: %+v", len(msgs), msgs)
	}
	if msgs[0].Title != "【✅ 蜂巢 PT 圈子认证通过】" {
		t.Errorf("第一条通知标题=%q", msgs[0].Title)
	}
	if msgs[0].Text != "你的 PT 人生已满足圈子认证规则，隐藏圈子权限已按后台规则开放。" {
		t.Errorf("圈子通知正文异常: %q", msgs[0].Text)
	}
	if msgs[1].Title != "【✅ 蜂巢签到成功】" {
		t.Errorf("签到通知标题=%q", msgs[1].Title)
	}
	wantText := "📢 执行结果\n━━━━━━━━━━\n🕐 时间：2026-12-29 10:00:00\n✨ 状态：签到成功\n🎁 奖励：5\n📆 连续签到：5\n📊 PT 同步：本次失败，将由独立同步任务重试\n━━━━━━━━━━"
	if msgs[1].Text != wantText {
		t.Errorf("签到成功通知正文异常:\nwant: %q\ngot:  %q", wantText, msgs[1].Text)
	}
	if msgs[1].MType != "站点" {
		t.Errorf("通知 MType=%q", msgs[1].MType)
	}
	// 历史与缓存。
	historyRaw, ok2 := host.kvValue(kvHistory)
	if !ok2 {
		t.Fatal("历史未写入")
	}
	var history []map[string]any
	if err := json.Unmarshal([]byte(historyRaw), &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 {
		t.Fatalf("历史条数=%d", len(history))
	}
	if history[0]["date"] != "2026-12-29 10:00:00" || history[0]["status"] != "签到成功" ||
		history[0]["failure_count"].(float64) != 0 || history[0]["siteCount"].(float64) != 0 {
		t.Errorf("历史记录异常: %#v", history[0])
	}
	statusRaw, ok3 := host.kvValue(kvLastStatus)
	if !ok3 {
		t.Fatal("last_status 未写入")
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(statusRaw), &status); err != nil {
		t.Fatal(err)
	}
	if status["ptCircle"] != true || status["active"] != true || status["connected"] != true {
		t.Errorf("last_status 标记异常: %#v", status)
	}
	if status["cachedAt"] != "2026-12-29T10:00:00+00:00" || status["identityRefreshedAt"] != "2026-12-29T10:00:00+00:00" {
		t.Errorf("last_status 时间戳异常: cachedAt=%v identityRefreshedAt=%v", status["cachedAt"], status["identityRefreshedAt"])
	}
	checkIn, _ := status["checkIn"].(map[string]any)
	if checkIn == nil || safeNonnegativeInt(checkIn["currentStreak"]) != 5 {
		t.Errorf("checkIn 未合并签到结果: %#v", status["checkIn"])
	}
	account, _ := status["account"].(map[string]any)
	if account == nil || account["username"] != "alice" || safeNonnegativeInt(account["uid"]) != 12345 {
		t.Errorf("account 缓存异常: %#v", account)
	}
	recent, _ := account["recentCheckIns"].([]any)
	if len(recent) != 1 {
		t.Fatalf("recentCheckIns 应追加今日记录: %#v", account["recentCheckIns"])
	}
	row, _ := recent[0].(map[string]any)
	if row["date"] != "2026-12-29" || safeNonnegativeInt(row["reward"]) != 5 {
		t.Errorf("recentCheckIns 首条异常: %#v", row)
	}
	if p.currentRetry != 0 {
		t.Errorf("成功后 currentRetry 应清零: %d", p.currentRetry)
	}
	if _, pending := p.nextRun(jobSigninRetry); pending {
		t.Error("成功后不应有重试任务")
	}
	if _, pending := p.nextRun(jobInfoRetry); pending {
		t.Error("签到中的快照失败不应自动安排 PT 同步重试")
	}
}

func TestSigninAlreadyCheckedInStatusAndNotification(t *testing.T) {
	router := signinRouter()
	router.on("POST", pathCheckIn, 200, map[string]any{"data": map[string]any{
		"alreadyCheckedIn": true,
		"reward":           json.Number("3"),
		"currentStreak":    json.Number("6"),
		"date":             "2026-12-29",
	}})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	if !p.runSignin(context.Background(), "手动执行", false) {
		t.Fatal("已签到也应视为成功")
	}
	msgs := host.messagesCopy()
	if len(msgs) < 2 {
		t.Fatalf("通知数量=%d", len(msgs))
	}
	last := msgs[len(msgs)-1]
	if last.Title != "【✅ 蜂巢已签到】" {
		t.Errorf("标题=%q", last.Title)
	}
	mustContain(t, last.Text, "✨ 状态：已签到")
	mustContain(t, last.Text, "🎁 奖励：3")
	mustContain(t, last.Text, "📆 连续签到：6")
	// 无 checkIn 摘要时使用兜底 summary。
	statusRaw, _ := host.kvValue(kvLastStatus)
	var status map[string]any
	_ = json.Unmarshal([]byte(statusRaw), &status)
	checkIn, _ := status["checkIn"].(map[string]any)
	if checkIn == nil || checkIn["checkedInToday"] != true || safeNonnegativeInt(checkIn["todayReward"]) != 3 ||
		checkIn["lastCheckInDate"] != "2026-12-29" {
		t.Errorf("checkIn 兜底摘要异常: %#v", checkIn)
	}
}

func TestSigninFailureSchedulesRetryThenRetrySucceeds(t *testing.T) {
	router := signinRouter()
	allowCheckin := false
	router.onFunc("POST", pathCheckIn, func(req pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		if !allowCheckin {
			return 401, map[string]string{"Content-Type": "application/json"}, `{"message":"key invalid"}`
		}
		return 200, map[string]string{"Content-Type": "application/json"}, `{"data":{"alreadyCheckedIn":false,"reward":5,"currentStreak":5,"date":"2026-12-29","checkIn":{"todayReward":5,"currentStreak":5}}}`
	})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{
		"api_key": testAPIKey, "retry_count": 2, "retry_interval": 3,
		"mp_push_enabled": false, "timed_update_enabled": false,
	}))
	// 预置新鲜缓存，避免身份刷新与状态刷新。
	p.mu.Lock()
	p.lastStatus = map[string]any{"account": map[string]any{"username": "alice"}, "identityRefreshedAt": "2026-12-29T09:00:00+00:00", "cachedAt": "2026-12-29T09:00:00+00:00"}
	p.mu.Unlock()

	if ok := p.runSignin(context.Background(), "定时任务", false); ok {
		t.Fatal("签到应失败")
	}
	if p.currentRetry != 1 {
		t.Errorf("失败后 currentRetry=%d，期望 1", p.currentRetry)
	}
	due, pending := p.nextRun(jobSigninRetry)
	if !pending {
		t.Fatal("失败后应安排重试")
	}
	if want := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC); !due.Equal(want) {
		t.Errorf("重试时间=%v，期望 %v", due, want)
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 {
		t.Fatalf("失败应发送 1 条通知，实际=%d", len(msgs))
	}
	if msgs[0].Title != "【❌ 蜂巢签到失败】" {
		t.Errorf("标题=%q", msgs[0].Title)
	}
	wantText := "📢 执行结果\n━━━━━━━━━━\n🕐 时间：2026-12-29 10:00:00\n❌ 状态：签到请求失败\n💬 原因：key invalid\n━━━━━━━━━━\n🔄 重试信息\n• 下次重试：2026-12-29 13:00:00\n• 重试进度：1/2\n━━━━━━━━━━\n"
	if msgs[0].Text != wantText {
		t.Errorf("失败通知正文异常:\nwant: %q\ngot:  %q", wantText, msgs[0].Text)
	}
	historyRaw, _ := host.kvValue(kvHistory)
	var history []map[string]any
	_ = json.Unmarshal([]byte(historyRaw), &history)
	if len(history) != 1 || history[0]["status"] != "签到失败" || history[0]["reason"] != "key invalid" ||
		safeNonnegativeInt(history[0]["failure_count"]) != 1 {
		t.Errorf("失败历史异常: %#v", history)
	}
	retry, _ := history[0]["retry"].(map[string]any)
	if retry == nil || retry["enabled"] != true || safeNonnegativeInt(retry["current"]) != 1 || safeNonnegativeInt(retry["max"]) != 2 || safeNonnegativeInt(retry["interval"]) != 3 {
		t.Errorf("失败历史的 retry 信息异常: %#v", retry)
	}

	// 模拟延迟重试成功：同日记录应被成功记录覆盖并保留累计失败次数。
	allowCheckin = true
	if ok := p.runSignin(context.Background(), "延迟重试", true); !ok {
		t.Fatal("重试应成功")
	}
	if p.currentRetry != 0 {
		t.Errorf("成功后 currentRetry=%d", p.currentRetry)
	}
	if _, pending := p.nextRun(jobSigninRetry); pending {
		t.Error("成功后应移除重试任务")
	}
	historyRaw, _ = host.kvValue(kvHistory)
	history = nil
	_ = json.Unmarshal([]byte(historyRaw), &history)
	if len(history) != 1 || history[0]["status"] != "签到成功" || safeNonnegativeInt(history[0]["failure_count"]) != 1 {
		t.Errorf("重试成功后的合并历史异常: %#v", history)
	}
	if _, hasRetry := history[0]["retry"]; hasRetry {
		t.Error("成功记录不应携带 retry 信息")
	}
}

func TestSigninFailureStopsRetryingAtLimit(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{}})
	router.on("POST", pathCheckIn, 500, map[string]any{"message": "boom"})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{
		"api_key": testAPIKey, "retry_count": 1, "retry_interval": 2,
		"mp_push_enabled": false, "timed_update_enabled": false,
	}))
	p.mu.Lock()
	p.lastStatus = map[string]any{"account": map[string]any{"username": "alice"}, "identityRefreshedAt": "2026-12-29T09:00:00+00:00", "cachedAt": "2026-12-29T09:00:00+00:00"}
	p.mu.Unlock()
	p.sleepFn = func(time.Duration) {}

	if p.runSignin(context.Background(), "定时任务", false) {
		t.Fatal("应失败")
	}
	if p.currentRetry != 1 {
		t.Fatalf("currentRetry=%d", p.currentRetry)
	}
	if _, pending := p.nextRun(jobSigninRetry); !pending {
		t.Fatal("首次失败应安排重试")
	}
	// 第二次失败（上限 1）：不再安排重试；历史累计 2。
	if p.runSignin(context.Background(), "延迟重试", true) {
		t.Fatal("第二次也应失败")
	}
	if p.currentRetry != 1 {
		t.Errorf("达到上限后 currentRetry 不应继续增加: %d", p.currentRetry)
	}
	// 直接模拟定时器触发后的场景：移除重试任务，验证不再安排新任务。
	p.cancelTask(jobSigninRetry)
	if p.runSignin(context.Background(), "延迟重试", true) {
		t.Fatal("第三次也应失败")
	}
	if _, pending := p.nextRun(jobSigninRetry); pending {
		t.Error("达到重试上限后不应再安排重试")
	}
	msgs := host.messagesCopy()
	if len(msgs) != 3 {
		t.Fatalf("通知数量=%d", len(msgs))
	}
	if strings.Contains(msgs[2].Text, "重试信息") {
		t.Errorf("达到上限后失败通知不应包含重试信息: %q", msgs[2].Text)
	}
	historyRaw, _ := host.kvValue(kvHistory)
	var history []map[string]any
	_ = json.Unmarshal([]byte(historyRaw), &history)
	if len(history) != 1 || safeNonnegativeInt(history[0]["failure_count"]) != 3 {
		t.Errorf("失败次数累计异常: %#v", history)
	}
}

func TestSigninWithoutAPIKeyFailsHonestly(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": "", "retry_count": 1, "mp_push_enabled": false, "timed_update_enabled": false}))
	if p.runSignin(context.Background(), "定时任务", false) {
		t.Fatal("未配置 Key 应失败")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("未配置 Key 不应发请求")
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【❌ 蜂巢签到失败】" {
		t.Fatalf("通知异常: %+v", msgs)
	}
	mustContain(t, msgs[0].Text, "未配置 MP 专用 API Key")
	if _, pending := p.nextRun(jobSigninRetry); pending {
		// 未配置 Key 时上游仍按失败重试配置调度重试。
		t.Log("未配置 Key 时按配置安排了签到重试（与上游一致）")
	} else {
		t.Error("未配置 Key 也应按 retry_count 安排重试（上游行为）")
	}
}

func TestSigninSkipsWhenAlreadyRunning(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.signinMu.Lock()
	defer p.signinMu.Unlock()
	if p.runSignin(context.Background(), "手动执行", false) {
		t.Error("已有签到执行时应跳过并返回 false")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("跳过时不应发请求")
	}
}

func TestSigninStatusRefreshWhenCacheStale(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey, "mp_push_enabled": false}))
	p.mu.Lock()
	p.lastStatus = map[string]any{
		"account":             map[string]any{"username": "alice"},
		"identityRefreshedAt": "2026-12-29T09:00:00+00:00",
		"cachedAt":            "2026-12-28T20:00:00+00:00", // 14 小时前 → 需要刷新资格状态
		"ptCircle":            false,
	}
	p.mu.Unlock()
	if !p.runSignin(context.Background(), "定时任务", false) {
		t.Fatal("签到应成功")
	}
	paths := router.paths()
	want := []string{"POST " + pathCheckIn, "GET " + pathStatus}
	if len(paths) != len(want) {
		t.Fatalf("请求序列=%v，期望=%v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Errorf("请求[%d]=%s，期望=%s", i, paths[i], want[i])
		}
	}
	// 首次拿到 ptCircle=true 应触发圈子认证通过通知（此外还有签到成功通知）。
	titles := []string{}
	for _, m := range host.messagesCopy() {
		titles = append(titles, m.Title)
	}
	if len(titles) != 2 || titles[0] != "【✅ 蜂巢 PT 圈子认证通过】" || titles[1] != "【✅ 蜂巢签到成功】" {
		t.Errorf("通知标题序列=%v", titles)
	}
}

func TestSigninSuccessWithProviderSnapshot(t *testing.T) {
	router := signinRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 2}})
	base := snapshotHost(router,
		// 宿主 #531 只提供规范化 Domain（没有上游 indexer.url）；provider 已过滤错误行/未受管站点。
		pluginsdk.SiteUserDataItem{SiteID: 101, Name: "站点A", Domain: "a.example", SiteUserID: "12345", Username: "alice", UserLevel: "Power User", JoinAt: "2020-01-02", Upload: 1073741824, Download: 536870912, Bonus: 1234.5, Seeding: 10, SeedingSize: 2147483648, UpdatedDay: "2026-12-29"},
		pluginsdk.SiteUserDataItem{SiteID: 102, Name: "站点B", Domain: "b.example", SiteUserID: "9", Username: "bob", Upload: 1, Download: 2, Bonus: 3, Seeding: 4, SeedingSize: 5, UpdatedDay: "2026-12-29"},
	)
	p := newTestPlugin(t, base, cfgWith(map[string]any{"api_key": testAPIKey}))
	if !p.runSignin(context.Background(), "定时任务", false) {
		t.Fatal("签到应成功")
	}
	reqs := router.requestsCopy()
	var snapshotReq *pluginsdk.NetFetchRequest
	for i := range reqs {
		if reqs[i].Method == "PUT" && strings.HasSuffix(reqs[i].URL, pathSnapshot) {
			snapshotReq = &reqs[i]
		}
	}
	if snapshotReq == nil {
		t.Fatal("未上传 PT 人生快照")
	}
	body := decodeMap(t, snapshotReq.Body)
	if safeNonnegativeInt(body["schemaVersion"]) != 2 || body["instanceId"] != testInstanceID ||
		body["pluginVersion"] != pluginVersion || body["moviePilotVersion"] != "1.0.17" {
		t.Errorf("快照元数据异常: %v", body)
	}
	batchID, _ := body["clientBatchId"].(string)
	if !strings.HasPrefix(batchID, testInstanceID+"-") || len(batchID) != len(testInstanceID)+1+14+1+12 {
		t.Errorf("签到快照应使用签到批次号: %q", batchID)
	}
	collectedAt, _ := body["collectedAt"].(string)
	if !strings.HasSuffix(collectedAt, "+00:00") {
		t.Errorf("collectedAt 应为 Python isoformat UTC: %q", collectedAt)
	}
	sites := body["sites"].([]any)
	if len(sites) != 2 {
		t.Fatalf("sites 数量=%d", len(sites))
	}
	first := sites[0].(map[string]any)
	wantStrings := map[string]any{
		"name": "站点A", "domain": "a.example", "mpSiteId": "101", "siteUserId": "12345",
		"username": "alice", "userLevel": "Power User", "bonus": "1234.5", "joinAt": "2020-01-02",
	}
	for k, want := range wantStrings {
		if first[k] != want {
			t.Errorf("snapshot site[0].%s=%#v，期望 %#v", k, first[k], want)
		}
	}
	wantInts := map[string]int{
		"upload": 1073741824, "download": 536870912, "seeding": 10, "seedingSize": 2147483648,
	}
	for k, want := range wantInts {
		if got := safeNonnegativeInt(first[k]); got != want {
			t.Errorf("snapshot site[0].%s=%d，期望 %d", k, got, want)
		}
	}
	// 签到通知的同步行应显示成功站点数。
	msgs := hostMessages(base)
	last := msgs[len(msgs)-1]
	mustContain(t, last.Text, "📊 PT 站点：2 个")
	// 快照结果与时间持久化。
	lastPushRaw, ok := base.kvValue(kvLastPushResult)
	if !ok || !strings.Contains(lastPushRaw, "siteCount") {
		t.Errorf("last_push_result 未写入: %q", lastPushRaw)
	}
	timeRaw, ok := base.kvValue(kvLastPushTime)
	if !ok || timeRaw != `"2026-12-29 10:00:00"` {
		t.Errorf("last_push_time 异常: %q", timeRaw)
	}
}

// TestCachedStatusReturnsDetachedCopy 验证 cachedStatus 返回深拷贝：调用方修改（含嵌套 map/slice）
// 不会污染插件缓存；空缓存返回非 nil 空 map。
func TestCachedStatusReturnsDetachedCopy(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.mu.Lock()
	p.lastStatus = map[string]any{
		"ptCircle": true,
		"account": map[string]any{
			"username":       "alice",
			"recentCheckIns": []any{map[string]any{"date": "2026-12-29"}},
		},
		"checkIn": map[string]any{"currentStreak": 5},
	}
	p.mu.Unlock()

	first := p.cachedStatus()
	first["ptCircle"] = false
	first["injected"] = true
	account := first["account"].(map[string]any)
	account["username"] = "mallory"
	account["recentCheckIns"].([]any)[0].(map[string]any)["date"] = "1999-01-01"

	second := p.cachedStatus()
	if second["ptCircle"] != true || second["injected"] != nil {
		t.Errorf("顶层缓存被调用方修改污染: %#v", second)
	}
	account2 := second["account"].(map[string]any)
	if account2["username"] != "alice" {
		t.Errorf("嵌套账号缓存被污染: %#v", account2)
	}
	if got := account2["recentCheckIns"].([]any)[0].(map[string]any)["date"]; got != "2026-12-29" {
		t.Errorf("嵌套数组缓存被污染: %v", got)
	}

	empty := (&Plugin{}).cachedStatus()
	if empty == nil || len(empty) != 0 {
		t.Errorf("空缓存应返回非 nil 空 map，实际=%#v", empty)
	}
}

// TestCachedStatusConcurrentReadWrite 验证签到结果原地写缓存时，cachedStatus 的副本读取、
// 到期判断与 notifyStatusTransition 可并发执行（配合 -race 覆盖；无 CGO 时仍能检出共享 map 崩溃）。
func TestCachedStatusConcurrentReadWrite(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.mu.Lock()
	p.lastStatus = map[string]any{
		"account": map[string]any{"username": "alice", "recentCheckIns": []any{}},
		"checkIn": map[string]any{"currentStreak": 1, "todayReward": 1},
	}
	p.mu.Unlock()
	ctx := context.Background()
	const iterations = 50

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			p.cacheCheckinResult(ctx, map[string]any{
				"date": "2026-12-29", "reward": 1, "currentStreak": i,
				"checkIn": map[string]any{"checkedInToday": true, "todayReward": 1, "currentStreak": i},
			})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			st := p.cachedStatus()
			if acc, ok := st["account"].(map[string]any); ok {
				_ = pyStrOrEmpty(acc["username"])
				_ = asMapSlice(acc["recentCheckIns"])
			}
			_ = p.identityRefreshDue()
			_ = p.statusRefreshDue()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			p.notifyStatusTransition(ctx, map[string]any{"ptCircle": false, "active": true, "connected": true})
		}
	}()
	wg.Wait()
	if st := p.cachedStatus(); st == nil {
		t.Error("并发结束后缓存不应为 nil")
	}
}

func hostMessages(h *fakeHost) []pluginsdk.NotifyMessageRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]pluginsdk.NotifyMessageRequest, len(h.messages))
	copy(out, h.messages)
	return out
}

func TestCacheCheckinResultAndRefreshDue(t *testing.T) {
	p := newTestPlugin(t, newFakeHost(), nil)
	// 空缓存时所有刷新判定都应为 true。
	if !p.identityRefreshDue() || !p.statusRefreshDue() || !p.snapshotRefreshDue() {
		t.Error("空缓存时刷新判定应全部为 true")
	}
	p.mu.Lock()
	p.lastStatus = map[string]any{
		"account":             map[string]any{"username": "alice", "recentCheckIns": []any{}},
		"identityRefreshedAt": "2026-12-29T09:00:00+00:00",
		"cachedAt":            "2026-12-29T09:00:00+00:00",
	}
	p.lastPushTime = "2026-12-28 20:00:00"
	p.mu.Unlock()
	if p.identityRefreshDue() || p.statusRefreshDue() || p.snapshotRefreshDue() {
		t.Error("新鲜缓存不应触发刷新")
	}
	p.mu.Lock()
	p.lastStatus["identityRefreshedAt"] = "2026-12-28T09:00:00+00:00"
	p.lastStatus["cachedAt"] = "2026-12-28T09:00:00+00:00"
	p.lastPushTime = "2026-12-28 15:00:00"
	p.mu.Unlock()
	if !p.identityRefreshDue() || !p.statusRefreshDue() || !p.snapshotRefreshDue() {
		t.Error("过期缓存应触发刷新")
	}
	p.mu.Lock()
	p.lastStatus["identityRefreshedAt"] = "bad-time"
	p.lastStatus["cachedAt"] = "bad-time"
	p.lastPushTime = "bad-time"
	p.mu.Unlock()
	if !p.identityRefreshDue() || !p.statusRefreshDue() || !p.snapshotRefreshDue() {
		t.Error("非法时间应视为需要刷新")
	}

	// cacheCheckinResult：账户 recentCheckIns 去重后置顶、上限 31。
	rows := make([]any, 0, 40)
	for i := 0; i < 40; i++ {
		rows = append(rows, map[string]any{"date": dateNDaysAgo(2026, 12, 29, i+1), "reward": i})
	}
	rows = append(rows, map[string]any{"date": "2026-12-29", "reward": 1})
	p.mu.Lock()
	p.lastStatus = map[string]any{"account": map[string]any{"username": "alice", "recentCheckIns": rows}, "cachedAt": "2026-12-29T09:00:00+00:00"}
	p.mu.Unlock()
	p.cacheCheckinResult(context.Background(), map[string]any{
		"date": "2026-12-29", "reward": json.Number("7"),
		"checkIn": map[string]any{"todayReward": json.Number("7"), "currentStreak": json.Number("8")},
	})
	st := p.cachedStatus()
	account := st["account"].(map[string]any)
	recent := account["recentCheckIns"].([]any)
	if len(recent) != 31 {
		t.Fatalf("recentCheckIns 应截断为 31，实际=%d", len(recent))
	}
	top := recent[0].(map[string]any)
	if top["date"] != "2026-12-29" || safeNonnegativeInt(top["reward"]) != 7 || top["isMakeUp"] != false {
		t.Errorf("当日记录未去重后置顶: %#v", top)
	}
	for _, item := range recent[1:] {
		if item.(map[string]any)["date"] == "2026-12-29" {
			t.Error("同日记录出现重复")
		}
	}
	checkIn, _ := st["checkIn"].(map[string]any)
	if checkIn == nil || safeNonnegativeInt(checkIn["todayReward"]) != 7 || safeNonnegativeInt(checkIn["currentStreak"]) != 8 {
		t.Errorf("checkIn 更新异常: %#v", st["checkIn"])
	}
}

func dateNDaysAgo(year int, month time.Month, day, ago int) string {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -ago).Format("2006-01-02")
}

func TestSaveHistoryMergeRules(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"history_days": 30, "retry_count": 2, "retry_interval": 2}))
	ctx := context.Background()

	// 1) 失败追加并带 retry 信息。
	p.mu.Lock()
	p.currentRetry = 1
	p.mu.Unlock()
	p.saveHistory(ctx, map[string]any{"date": "2026-12-29 10:00:00", "status": "签到失败", "reason": "first", "failure_count": 1})
	h := p.historySnapshot()
	if len(h) != 1 {
		t.Fatalf("history=%v", h)
	}
	first := h[0].(map[string]any)
	retry, _ := first["retry"].(map[string]any)
	if retry == nil || retry["enabled"] != true || safeNonnegativeInt(retry["current"]) != 1 || safeNonnegativeInt(retry["max"]) != 2 || safeNonnegativeInt(retry["interval"]) != 2 {
		t.Errorf("追加失败记录的 retry 异常: %#v", first)
	}

	// 2) 同日再失败：累计 failure_count，更新 reason/date；新传入记录不进入历史。
	p.mu.Lock()
	p.currentRetry = 2
	p.mu.Unlock()
	p.saveHistory(ctx, map[string]any{"date": "2026-12-29 11:00:00", "status": "签到失败", "reason": "second", "failure_count": 2})
	h = p.historySnapshot()
	if len(h) != 1 {
		t.Fatalf("同日失败应合并: %v", h)
	}
	merged := h[0].(map[string]any)
	if safeNonnegativeInt(merged["failure_count"]) != 2 || merged["reason"] != "second" || merged["date"] != "2026-12-29 11:00:00" {
		t.Errorf("失败累计异常: %#v", merged)
	}
	// 上游只在新增记录时加 retry；合并旧失败记录不会刷新 retry。
	if oldRetry, _ := merged["retry"].(map[string]any); oldRetry == nil || safeNonnegativeInt(oldRetry["current"]) != 1 {
		t.Errorf("旧失败记录 retry 应保持首次值: %#v", merged["retry"])
	}

	// 3) 同日成功覆盖失败记录，并保留累计 failure_count。
	p.saveHistory(ctx, map[string]any{"date": "2026-12-29 12:00:00", "status": "签到成功", "reward": json.Number("5"), "siteCount": json.Number("2"), "failure_count": 0})
	h = p.historySnapshot()
	if len(h) != 1 || h[0].(map[string]any)["status"] != "签到成功" || safeNonnegativeInt(h[0].(map[string]any)["failure_count"]) != 2 {
		t.Errorf("成功覆盖失败记录异常: %#v", h)
	}
	if _, hasRetry := h[0].(map[string]any)["retry"]; hasRetry {
		t.Error("成功记录不应保留 retry")
	}

	// 4) 已有成功记录时忽略新失败记录。
	p.saveHistory(ctx, map[string]any{"date": "2026-12-29 13:00:00", "status": "签到失败", "reason": "late", "failure_count": 1})
	h = p.historySnapshot()
	if len(h) != 1 || h[0].(map[string]any)["status"] != "签到成功" || h[0].(map[string]any)["date"] != "2026-12-29 12:00:00" {
		t.Errorf("成功后应忽略新失败: %#v", h)
	}

	// 5) 历史按保留天数清理。
	p.saveHistory(ctx, map[string]any{"date": "2026-11-01 08:00:00", "status": "签到成功", "reward": 1, "failure_count": 0})
	p.saveHistory(ctx, map[string]any{"date": "2026-12-28 08:00:00", "status": "签到成功", "reward": 1, "failure_count": 0})
	// 先塞入一条超期记录（直接改写内存中的历史），再触发保存以执行清理。
	p.mu.Lock()
	p.history = append([]map[string]any{{"date": "2026-10-01 08:00:00", "status": "签到成功", "reward": 1}}, p.history...)
	p.mu.Unlock()
	p.saveHistory(ctx, map[string]any{"date": "2026-12-30 08:00:00", "status": "签到成功", "reward": 1, "failure_count": 0})
	h = p.historySnapshot()
	for _, item := range h {
		if item.(map[string]any)["date"] == "2026-10-01 08:00:00" {
			t.Error("超期历史未被清理")
		}
	}

	// 6) 历史中日期非法时，上游 try/except 会放弃本次清理而不是丢弃全部记录。
	p.mu.Lock()
	p.history = []map[string]any{
		{"date": "not-a-time", "status": "签到成功"},
		{"date": "2026-12-29 12:00:00", "status": "签到成功"},
	}
	p.mu.Unlock()
	p.saveHistory(ctx, map[string]any{"date": "2026-12-31 08:00:00", "status": "签到成功", "failure_count": 0})
	h = p.historySnapshot()
	if len(h) != 3 {
		t.Errorf("日期非法时应跳过清理并保留全部记录，实际=%d", len(h))
	}
}

// TestEmptyAccountFromMeAndStatusTreatedAsAbsent 覆盖 /me 与 /status 均返回
// account:{} 的完整签到路径：不得生成有效账号缓存、不得抑制身份刷新、数据页显示占位。
func TestEmptyAccountFromMeAndStatusTreatedAsAbsent(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{
		"userId": 12345,
		"status": map[string]any{
			"ptCircle": false, "active": true, "connected": true,
			"account": map[string]any{},
			"checkIn": map[string]any{"currentStreak": json.Number("1")},
		},
	}})
	router.on("POST", pathCheckIn, 200, map[string]any{"data": map[string]any{
		"alreadyCheckedIn": false,
		"reward":           json.Number("5"),
		"currentStreak":    json.Number("1"),
		"date":             "2026-12-29",
		"checkIn": map[string]any{
			"checkedInToday": true, "todayReward": json.Number("5"),
			"currentStreak": json.Number("1"), "maxStreak": json.Number("1"),
		},
	}})
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	router.on("GET", pathStatus, 200, map[string]any{"data": map[string]any{
		"ptCircle": false, "active": true, "connected": true,
		"account": map[string]any{},
		"checkIn": map[string]any{"currentStreak": json.Number("1")},
	}})
	host := snapshotHost(router, pluginsdk.SiteUserDataItem{
		SiteID: 1, Name: "站点A", Domain: "a.example", Bonus: 1234.5, UpdatedDay: "2026-12-29",
	})
	p := newTestPlugin(t, host, cfgWith(map[string]any{
		"api_key": testAPIKey, "timed_update_enabled": false,
	}))
	if ok := p.runSignin(context.Background(), "定时任务", false); !ok {
		t.Fatal("签到应成功（空 account 不影响签到）")
	}
	paths := router.paths()
	wantPaths := []string{"GET " + pathMe, "POST " + pathCheckIn, "PUT " + pathSnapshot, "GET " + pathStatus}
	if len(paths) != len(wantPaths) {
		t.Fatalf("请求序列=%v，期望=%v（应覆盖 /me 与 /status）", paths, wantPaths)
	}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] {
			t.Errorf("请求[%d]=%s，期望=%s", i, paths[i], wantPaths[i])
		}
	}
	st := p.cachedStatus()
	if st["account"] != nil {
		t.Errorf("空 account 不应缓存为有效账号: %#v", st["account"])
	}
	if !p.identityRefreshDue() {
		t.Error("空 account 时 identityRefreshDue 应为 true")
	}
	if p.statusRefreshDue() {
		t.Error("刚读取 /status 后 statusRefreshDue 应为 false")
	}
	tree := p.buildPageTree()
	if !hasText(tree, "等待 MP 专用 Key 完成首次连接") || hasText(tree, "蜂巢用户") {
		t.Errorf("数据页应显示首次连接占位，而非全零身份卡")
	}
	// 签到仍应成功写入历史（空 account 只影响身份缓存）。
	if raw, ok := host.kvValue(kvHistory); !ok || !strings.Contains(raw, "签到成功") {
		t.Errorf("签到历史未写入: %q ok=%v", raw, ok)
	}
}

// TestCacheCheckinResultDoesNotPromoteEmptyAccount 验证缓存已有 account:{} 时，
// cacheCheckinResult 不会把空账号升级为含 recentCheckIns 的有效账号缓存。
func TestCacheCheckinResultDoesNotPromoteEmptyAccount(t *testing.T) {
	p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{"api_key": testAPIKey}))
	p.mu.Lock()
	p.lastStatus = map[string]any{"account": map[string]any{}, "cachedAt": "2026-12-29T09:00:00+00:00"}
	p.mu.Unlock()
	p.cacheCheckinResult(context.Background(), map[string]any{
		"date": "2026-12-29", "reward": json.Number("5"), "currentStreak": json.Number("1"),
		"checkIn": map[string]any{"todayReward": json.Number("5")},
	})
	st := p.cachedStatus()
	acc, _ := st["account"].(map[string]any)
	if len(acc) != 0 {
		t.Errorf("空 account 不应被 cacheCheckinResult 写入 recentCheckIns: %#v", acc)
	}
	if _, ok := st["checkIn"].(map[string]any); !ok {
		t.Errorf("cacheCheckinResult 仍应写入 checkIn: %#v", st)
	}
}
