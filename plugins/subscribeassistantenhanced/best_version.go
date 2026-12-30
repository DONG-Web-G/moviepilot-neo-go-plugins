package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// ==================== 1. BestVersionOrchestrator (best_version/orchestrator.py) ====================

func bestVersionTypeMatches(mediaType, bestVersionType string) bool {
	if mediaType == MediaTypeUnknown || bestVersionType == "no" {
		return false
	}
	switch bestVersionType {
	case "all":
		return true
	case "movie":
		return mediaType == MediaTypeMovie
	case "tv", "tv_episode":
		return mediaType == MediaTypeTV
	default:
		return false
	}
}

func isFullPackDownloadHistory(row DownloadHistoryRow, totalEpisode int) bool {
	if totalEpisode <= 0 {
		return false
	}
	text := strings.TrimSpace(row.TorrentName + " " + row.TorrentDesc)
	if text == "" {
		return false
	}
	if eps := parseTitleEpisodes(text); len(eps) == totalEpisode {
		return true
	}
	n := strconv.Itoa(totalEpisode)
	for _, pat := range []string{
		fmt.Sprintf(`(?i)全\s*%s\s*集`, n),
		fmt.Sprintf(`(?i)complete\s*%s\s*(?:episodes?|eps?)`, n),
		fmt.Sprintf(`(?i)%s\s*(?:episodes?|eps?)\s*complete`, n),
	} {
		if re, err := regexp.Compile(pat); err == nil && re.MatchString(text) {
			return true
		}
	}
	return false
}

func (p *Plugin) relatedNonPackDownloadHistories(ctx context.Context, sub *SubscribeRecord) ([]DownloadHistoryRow, error) {
	if sub == nil || p.api == nil {
		return nil, nil
	}
	rows, err := p.api.ListDownloadHistory(ctx, 200)
	if err != nil {
		return nil, err
	}
	mt := resolveSubscribeMediaType(sub)
	subDate, hasSubDate := parseDateTimeFlex(sub.Date)
	subSeasonStr := ""
	if mt == MediaTypeTV && sub.Season != nil {
		subSeasonStr = fmt.Sprintf("S%02d", *sub.Season)
	}
	epGroup := subscribeEpisodeGroup(sub)
	var out []DownloadHistoryRow
	for _, r := range rows {
		if normalizeMediaType(r.Type) != mt {
			continue
		}
		// Match by Neo subscribe_id, else source JSON (upstream Subscribe|<json>), else TMDBID/title + season.
		// subscribe_id/source are authoritative: a mismatch must not fall through to the TMDBID/title heuristic.
		matched := false
		authoritative := false
		if r.SubscribeID > 0 {
			authoritative = true
			matched = r.SubscribeID == sub.ID
		}
		if !authoritative {
			if noteMap, ok := r.Note.(map[string]any); ok {
				if srcStr, ok := noteMap["source"].(string); ok && strings.HasPrefix(srcStr, "Subscribe|") {
					var srcObj map[string]any
					if json.Unmarshal([]byte(strings.TrimPrefix(srcStr, "Subscribe|")), &srcObj) == nil {
						if srcID := int64(parseFlexInt(srcObj, "id", 0)); srcID > 0 {
							authoritative = true
							matched = srcID == sub.ID
						}
					}
				}
			}
		}
		if !authoritative {
			if sub.TMDBID > 0 && r.TMDBID == sub.TMDBID {
				matched = true
			} else if strings.EqualFold(strings.TrimSpace(r.Title), strings.TrimSpace(sub.Name)) {
				matched = true
			}
			if matched {
				if sy := extractYearStr(sub.Year); sy != "" {
					if ry := extractYearStr(r.Year); ry != "" && ry != sy {
						continue
					}
				}
			}
		}
		if !matched {
			continue
		}
		if hasSubDate {
			if hDate, ok := parseDateTimeFlex(r.Date); ok && !hDate.After(subDate) {
				continue
			}
		}
		if mt == MediaTypeTV {
			if subSeasonStr != "" && !historySeasonIncludes(r.Seasons, subSeasonStr) {
				continue
			}
			if epGroup != "" && r.EpisodeGroup != "" && r.EpisodeGroup != epGroup {
				continue
			}
			if isFullPackDownloadHistory(r, sub.TotalEpisode) {
				continue
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// startBestVersionOnComplete mirrors BestVersionOrchestrator.start_best_version().
// splitStoragePrefix 拆分 "<storage>:/path" 形式的存储前缀；普通绝对路径返回空存储。
func splitStoragePrefix(value string) (storage, pathPart string) {
	idx := strings.Index(value, ":/")
	if idx > 0 && !strings.ContainsAny(value[:idx], "/") {
		return value[:idx], value[idx+1:]
	}
	return "", value
}

func sameStorage(a, b string) bool {
	la := strings.ToLower(strings.TrimSpace(a))
	lb := strings.ToLower(strings.TrimSpace(b))
	if la == "" {
		la = "local"
	}
	if lb == "" {
		lb = "local"
	}
	return la == lb
}

// matchDownloadDirectorySavePath 按主程序下载目录配置校验并规范化洗版保存路径：
// 1) 与目录名称（别名）精确匹配时返回该目录根路径；2) 否则按路径规则匹配已配置根目录及其子路径。
// 返回值保留输入是否携带存储前缀的书写风格；不在允许目录范围内返回 false。
func matchDownloadDirectorySavePath(dirs []DownloadDirectory, value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	for _, d := range dirs {
		if d.Enabled != nil && !*d.Enabled {
			continue
		}
		name := strings.TrimSpace(d.Name)
		if name == "" || name != value {
			continue
		}
		root := strings.TrimSpace(d.DownloadPath)
		if root == "" {
			root = strings.TrimSpace(d.SavePath)
		}
		if root == "" {
			return "", false
		}
		rst, rp := splitStoragePrefix(root)
		if rst == "" {
			rst = strings.TrimSpace(d.Storage)
		}
		rp = path.Clean(rp)
		if rst != "" && !strings.EqualFold(rst, "local") && !strings.Contains(root, ":/") {
			return rst + ":" + rp, true
		}
		return rp, true
	}
	inputStorage, inputPath := splitStoragePrefix(value)
	storage := inputStorage
	if storage == "" {
		storage = "local"
	}
	if !strings.HasPrefix(inputPath, "/") {
		return "", false
	}
	normalized := path.Clean(inputPath)
	if normalized == "." || normalized == "/" {
		return "", false
	}
	for _, d := range dirs {
		if d.Enabled != nil && !*d.Enabled {
			continue
		}
		dirStorage := strings.TrimSpace(d.Storage)
		if dirStorage == "" {
			dirStorage = "local"
		}
		if !sameStorage(dirStorage, storage) {
			continue
		}
		for _, candidate := range []string{d.DownloadPath, d.SavePath} {
			candidate = strings.TrimSpace(candidate)
			if candidate == "" {
				continue
			}
			rst, rp := splitStoragePrefix(candidate)
			if rst != "" && !sameStorage(rst, storage) {
				continue
			}
			rp = path.Clean(rp)
			if rp == "/" || !strings.HasPrefix(rp, "/") {
				continue
			}
			if normalized == rp || strings.HasPrefix(normalized, rp+"/") {
				if inputStorage != "" {
					return inputStorage + ":" + normalized, true
				}
				return normalized, true
			}
		}
	}
	return "", false
}

// resolveBestVersionSavePath 校验并规范化洗版下载保存路径；空白或校验失败时降级沿用原订阅保存路径（返回空串）。
func (p *Plugin) resolveBestVersionSavePath(ctx context.Context, rawPath, scene string) string {
	value := strings.TrimSpace(rawPath)
	if value == "" {
		return ""
	}
	dirs, err := p.api.DownloadDirectories(ctx)
	if err != nil {
		p.recordAudit(ctx, "订阅洗版", scene, "读取下载目录失败，已沿用原订阅保存路径", fmt.Sprintf("配置值=%s；原因=%v", value, err))
		return ""
	}
	if resolved, ok := matchDownloadDirectorySavePath(dirs, value); ok {
		return resolved
	}
	p.recordAudit(ctx, "订阅洗版", scene, "洗版下载保存路径校验失败，已沿用原订阅保存路径",
		fmt.Sprintf("配置值=%s 不在主程序下载目录范围内", value))
	return ""
}

func (p *Plugin) startBestVersionOnComplete(ctx context.Context, cfg Config, sub *SubscribeRecord, mi *MediaInfo) {
	if sub == nil || mi == nil || sub.BestVersion {
		return
	}
	mt := resolveSubscribeMediaType(sub)
	if !bestVersionTypeMatches(mt, cfg.BestVersionType) {
		return
	}
	// Movie top-priority skip & priority inheritance
	if mt == MediaTypeMovie && movieBestVersionTopTier(sub) {
		p.recordAudit(ctx, "订阅洗版", formatSubscribeDesc(sub), "已达顶档跳过洗版", "current_priority >= 100 或 best_version_satisfied")
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 已达顶档，跳过洗版订阅", formatSubscribeDesc(sub)), "跳过洗版", "", false, 0)
		}
		return
	}
	// tv_episode multi-episode download gate
	if cfg.BestVersionType == "tv_episode" && mt == MediaTypeTV {
		dls, err := p.relatedNonPackDownloadHistories(ctx, sub)
		if err != nil || len(dls) <= 1 {
			return
		}
	}

	payload := map[string]any{
		"name":                 sub.Name,
		"year":                 sub.Year,
		"type":                 mt,
		"tmdbid":               sub.TMDBID,
		"doubanid":             sub.DoubanID,
		"imdbid":               sub.IMDBID,
		"bangumiid":            sub.BangumiID,
		"best_version":         true,
		"manual_total_episode": false,
		"state":                "N",
	}
	if src, id := subscribeMediaIdentity(sub); src != "" && id != "" {
		payload["media_source"] = src
		payload["media_id"] = id
	}
	if u := strings.TrimSpace(sub.Username); u != "" {
		// 保留原订阅归属，避免插件创建的洗版订阅变成无主/管理员专属订阅。
		payload["username"] = u
	}
	if strings.TrimSpace(sub.TargetStorage) != "" {
		payload["target_storage"] = sub.TargetStorage
	}
	if strings.TrimSpace(sub.ReleaseGroup) != "" {
		payload["release_group"] = sub.ReleaseGroup
	}
	if mt == MediaTypeTV {
		payload["best_version_full"] = true
		if sub.Season != nil {
			payload["season"] = *sub.Season
		}
		if eg := subscribeEpisodeGroup(sub); eg != "" {
			payload["episode_group"] = eg
		}
	} else {
		payload["current_priority"] = sub.CurrentPriority
	}
	overrideSavePath := ""
	if mt == MediaTypeMovie {
		overrideSavePath = p.resolveBestVersionSavePath(ctx, cfg.BestVersionMovieSavePath, "电影洗版")
	} else if mt == MediaTypeTV {
		overrideSavePath = p.resolveBestVersionSavePath(ctx, cfg.BestVersionTVSavePath, "剧集洗版")
	}
	if overrideSavePath != "" {
		payload["save_path"] = overrideSavePath
	} else if sub.SavePath != "" {
		payload["save_path"] = sub.SavePath
	}
	if len(sub.Sites) > 0 {
		payload["sites"] = sub.Sites
	}
	if sub.Filter != "" {
		payload["filter"] = sub.Filter
	}
	if len(sub.FilterGroups) > 0 {
		payload["filter_groups"] = sub.FilterGroups
	}
	// 洗版订阅与原订阅是同一媒体目标，必须继承原订阅的检索/过滤约束与集数偏移，
	// 否则原本的 include/exclude/quality/resolution/keyword 等限制会被丢弃，导致洗版匹配到错误资源。
	if kw := strings.TrimSpace(sub.Keyword); kw != "" {
		payload["keyword"] = kw
	}
	if dl := strings.TrimSpace(sub.Downloader); dl != "" {
		payload["downloader"] = dl
	}
	if inc := strings.TrimSpace(sub.Include); inc != "" {
		payload["include"] = inc
	}
	if exc := strings.TrimSpace(sub.Exclude); exc != "" {
		payload["exclude"] = exc
	}
	if q := strings.TrimSpace(sub.Quality); q != "" {
		payload["quality"] = q
	}
	if r := strings.TrimSpace(sub.Resolution); r != "" {
		payload["resolution"] = r
	}
	if ef := strings.TrimSpace(sub.Effect); ef != "" {
		payload["effect"] = ef
	}
	if cw := strings.TrimSpace(sub.CustomWords); cw != "" {
		payload["custom_words"] = cw
	}
	if sub.SearchIMDBID {
		payload["search_imdbid"] = true
	}
	if mc := strings.TrimSpace(sub.MediaCategory); mc != "" {
		payload["media_category"] = mc
	}
	if eo := strings.TrimSpace(sub.EpisodeOffset); eo != "" {
		payload["episode_offset"] = eo
	}
	if sub.UpgradeMinDelta > 0 {
		payload["upgrade_min_delta"] = sub.UpgradeMinDelta
	}
	if sub.SkipLibraryCheck {
		payload["skip_library_check"] = true
	}
	if sub.IncludeVariants {
		payload["include_variants"] = true
	}
	if len(sub.IncludeVariantTypes) > 0 {
		payload["include_variant_types"] = append([]string(nil), sub.IncludeVariantTypes...)
	}
	if vm := strings.TrimSpace(sub.VersionMode); vm != "" {
		payload["version_mode"] = vm
	}

	newID, err := p.api.CreateSubscribe(ctx, payload)
	if err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribeDesc(sub), "创建洗版订阅失败", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 添加洗版订阅失败", formatSubscribeDesc(sub)), err.Error(), "请检查订阅创建错误", true, 0)
		}
		return
	}
	auditReason := "普通订阅完成后自动开启洗版"
	if overrideSavePath != "" {
		auditReason += "，保存路径=" + overrideSavePath
	}
	p.recordAudit(ctx, "订阅洗版", formatSubscribeDesc(sub), fmt.Sprintf("已添加洗版订阅 (#%d)", newID), auditReason)
	if cfg.Notify {
		p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 已添加洗版订阅", formatSubscribeDesc(sub)), fmt.Sprintf("新订阅 #%d", newID), "", false, 0)
	}
}

// ==================== 2. BestVersionConverter (best_version/converter.py) ====================

func (p *Plugin) convertEpisodeBestVersionToFullIfReady(ctx context.Context, cfg Config, sub *SubscribeRecord, trigger string) bool {
	if !cfg.BestVersionEpisodeToFull || !isTVEpisodeBestVersionSub(sub) || sub == nil || sub.ID <= 0 {
		return false
	}
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	if sub.TotalEpisode < start {
		return false
	}
	target := targetEpisodeRange(sub)
	if len(target) == 0 {
		return false
	}
	if p.hasActiveDownloads(ctx, sub.ID) {
		return false
	}
	exists, existing, missing, err := p.api.CheckMediaExists(ctx, sub)
	if err != nil || !exists || len(missing) > 0 || !isIntSubset(target, existing) {
		return false
	}
	epHists, err := p.relatedNonPackDownloadHistories(ctx, sub)
	if err != nil {
		return false // abort on error, retry next round
	}
	fullPriority := sub.CurrentPriority
	if len(epHists) > 1 {
		fullPriority = 0
	}
	mi, _ := p.api.FetchMediaInfo(ctx, sub)
	if mi == nil {
		return false
	}

	// Step 0: 上游 BestVersionConverter.convert_to_full 顺序固定为「先登记完成快照 → 写订阅历史 → 原地更新」；
	// 快照写入失败时上游立即中止并发送失败通知，绝不先归档再漏记完成快照。
	if err := saveCompletionSnapshot(ctx, p.store, sub, mi, "", p.now()); err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集完成快照登记失败", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 转为全集洗版订阅失败", formatSubscribeDescWithMedia(sub, mi)), err.Error(), "请检查订阅状态", true, 0)
		}
		return false
	}

	// Step 1: Archive original episode best-version subscription to history
	if err := p.api.ArchiveSubscribeHistory(ctx, sub); err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集归档失败", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 转为全集洗版订阅失败", formatSubscribeDescWithMedia(sub, mi)), err.Error(), "请检查订阅状态", true, 0)
		}
		return false
	}

	// Step 3: In-place patch preserving subscribe ID, completed_episodes & episode_priority
	// current_priority 属宿主保护字段（写入必 422/部分成功假失败）；仅在需要归零基线时
	// 在更新成功后经宿主受控 rollback 动作清零优先级，其余情况保持宿主原 CurrentPriority 不变。
	overrideSavePath := p.resolveBestVersionSavePath(ctx, cfg.BestVersionTVSavePath, "分集转全集洗版")
	patch := map[string]any{
		"best_version":         true,
		"best_version_full":    true,
		"manual_total_episode": false,
		"state":                "N",
	}
	if overrideSavePath != "" {
		patch["save_path"] = overrideSavePath
	}
	if err := p.api.UpdateSubscribe(ctx, sub.ID, patch); err != nil {
		p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集更新失败（保留原订阅）", err.Error())
		if cfg.Notify {
			p.notifyBestVersion(ctx, sub, mi, fmt.Sprintf("%s 转为全集洗版订阅失败", formatSubscribeDescWithMedia(sub, mi)), err.Error(), "请检查订阅状态", true, 0)
		}
		return false
	}
	if fullPriority == 0 {
		if applied, herr := p.hostMutateBestVersionWithVersion(ctx, sub, "rollback", nil, false, ""); herr != nil || !applied {
			detail := "宿主未应用受控回滚"
			if herr != nil {
				detail = herr.Error()
			}
			p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集优先级基线回滚未完成（非致命）", detail)
		}
	}
	sub.CurrentPriority = fullPriority
	// 受控 UpdateSubscribe 仅保存白名单配置字段，不重算派生进度；转换后显式刷新宿主进度与缺集口径。
	_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
	// Step 4: Clean plugin tasks (non-fatal)
	p.store.ClearTasks(ctx, sub.ID)

	// Step 5: Audit & Notify
	convertReason := fmt.Sprintf("触发来源：%s，优先级基线=%d", trigger, fullPriority)
	if overrideSavePath != "" {
		convertReason += "，保存路径=" + overrideSavePath
	}
	p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集转全集洗版成功", convertReason)
	if cfg.Notify {
		p.notifyBestVersion(ctx, sub, mi,
			fmt.Sprintf("%s 分集洗版集数已符合目标集数，已从分集洗版转为全集洗版订阅", formatSubscribeDescWithMedia(sub, mi)),
			"已转为全集洗版", "", false, 0)
	}
	return true
}

// ==================== 3. PriorityManager & Periodic BestVersion Check (best_version/priority.py) ====================

func (p *Plugin) capturePriorityBaseline(ctx context.Context, sub *SubscribeRecord, enclosure string, episodes []int, contributedPri int) {
	if sub == nil || !sub.BestVersion || strings.TrimSpace(enclosure) == "" {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	eps := normalizePositiveInts(episodes)
	if len(eps) == 0 && isTVSub(sub) {
		eps = targetEpisodeRange(sub)
	}
	epBase := map[string]int{}
	for _, ep := range eps {
		k := strconv.Itoa(ep)
		epBase[k] = sub.EpisodePriority[k]
	}
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t := m[sid]
		if t.PriorityBaselines == nil {
			t.PriorityBaselines = map[string]PriorityBaseline{}
		}
		t.PriorityBaselines[enclosure] = PriorityBaseline{
			EpisodePriorityBaseline: epBase,
			ContributedPriority:     contributedPri,
			CurrentPriorityBaseline: sub.CurrentPriority,
		}
		m[sid] = t
		return true
	})
}

var (
	errMultiVersionRollbackMissingVersionID = errors.New("多版本订阅缺少版本标识(version_id)，已跳过宿主受控洗版回滚以避免误清其它版本优先级/达标标记")
	errVersionedMutationUnsupported         = errors.New("当前宿主桥接不支持 version_id 透传，已跳过多版本订阅的宿主受控洗版动作")
)

// hostMutateBestVersionWithVersion 调用宿主受控洗版动作，并在多版本订阅上透传目标版本 ID。
// 宿主对空 version_id 的 rollback 会清除全部启用版本的优先级与显式达标标记，因此多版本订阅
// 缺少 version_id 时保守跳过（绝不落入无版本语义）；单版本订阅不透传历史版本标识，避免宿主以
// “该订阅未配置多版本规则”拒绝请求。
func (p *Plugin) hostMutateBestVersionWithVersion(ctx context.Context, sub *SubscribeRecord, action string, episodes []int, archiveIfComplete bool, versionID string) (bool, error) {
	mut, ok := p.api.(hostSubscribeMutationAPI)
	if !ok {
		return false, nil
	}
	vid := ""
	if p.isLikelyMultiVersionSubscribe(sub) {
		vid = strings.TrimSpace(versionID)
		if vid == "" && action == "rollback" {
			return false, errMultiVersionRollbackMissingVersionID
		}
	}
	if vm, ok := p.api.(hostSubscribeVersionedMutationAPI); ok {
		return vm.HostMutateBestVersionVersioned(ctx, sub.ID, action, episodes, vid, archiveIfComplete)
	}
	if vid != "" {
		// 旧桥接无法透传 version_id，多版本受控动作不能安全降级为无版本调用。
		return false, errVersionedMutationUnsupported
	}
	return mut.HostMutateBestVersion(ctx, sub.ID, action, episodes, archiveIfComplete)
}

// applyHostBestVersionRollback 调用宿主受控洗版回滚（清除指定集优先级并解除顶档状态）。
// Neo v1.0.15 起 episode_priority/current_priority 属于受保护运行态字段，插件无法直接写回，
// 删种/基线缺失时必须通过该受控动作释放优先级，避免订阅永久卡在顶档无法重新洗版。
// versionID 仅在多版本订阅上透传，用于把回滚精确限定到该版本。
func (p *Plugin) applyHostBestVersionRollback(ctx context.Context, sub *SubscribeRecord, episodes []int, reason string, versionID ...string) bool {
	if sub == nil || sub.ID <= 0 {
		return false
	}
	vid := ""
	if len(versionID) > 0 {
		vid = strings.TrimSpace(versionID[0])
	}
	applied, err := p.hostMutateBestVersionWithVersion(ctx, sub, "rollback", episodes, false, vid)
	if err != nil {
		action := "洗版优先级回滚失败"
		if errors.Is(err, errMultiVersionRollbackMissingVersionID) || errors.Is(err, errVersionedMutationUnsupported) {
			action = "洗版优先级回滚跳过"
		}
		p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), action, err.Error())
		return false
	}
	if !applied {
		return false
	}
	p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "洗版优先级回滚", "宿主受控回滚（"+nonEmptyOr(reason, "运行态字段受限")+"）")
	if isTVSub(sub) {
		_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
	}
	return true
}

// clearPriorityBaselineForTask 在宿主受控回退成功后清理本地优先级基线缓存，避免后续回退再使用过期基线。
func (p *Plugin) clearPriorityBaselineForTask(ctx context.Context, subID int64, enclosure string) {
	if subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		t, ok := m[sid]
		if !ok {
			return false
		}
		changed := false
		if enclosure != "" && t.PriorityBaselines != nil {
			if _, exists := t.PriorityBaselines[enclosure]; exists {
				delete(t.PriorityBaselines, enclosure)
				if len(t.PriorityBaselines) == 0 {
					t.PriorityBaselines = nil
				}
				changed = true
			}
		}
		if t.PriorityBaseline != nil {
			t.PriorityBaseline = nil
			changed = true
		}
		if changed {
			m[sid] = t
		}
		return changed
	})
}

func (p *Plugin) rollbackBestVersionPriority(ctx context.Context, sub *SubscribeRecord, enclosure string, versionID ...string) {
	p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, enclosure, nil, versionID...)
}

// rollbackBestVersionPriorityWithEpisodes 同 rollbackBestVersionPriority，但允许调用方传入本次受影响集号；
// 分集洗版在无优先级基线/VIP 字段受限时仅回滚已知集，绝不把空集传给宿主（宿主空集语义=清空整部优先级）。
// versionID 可选：多版本订阅用于把宿主受控回滚限定到目标版本；缺失时保守跳过。
func (p *Plugin) rollbackBestVersionPriorityWithEpisodes(ctx context.Context, sub *SubscribeRecord, enclosure string, knownEpisodes []int, versionID ...string) {
	if sub == nil || sub.ID <= 0 || !sub.BestVersion {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	task, hasTask := p.store.GetSubscribeTask(ctx, sub.ID)
	var base *PriorityBaseline
	byEnclosure := false
	if hasTask && enclosure != "" && task.PriorityBaselines != nil {
		if b, exists := task.PriorityBaselines[enclosure]; exists {
			cp := b
			base = &cp
			byEnclosure = true
		}
	}
	if base == nil && hasTask && task.PriorityBaseline != nil {
		cp := *task.PriorityBaseline
		base = &cp
	}
	// 受控回滚的集号边界：电影/整部洗版传 nil 表示清空整部；分集洗版必须带非空集号，否则跳过避免误清。
	rollbackHost := func(eps []int, reason string) bool {
		if isTVSub(sub) && !isFullBestVersionSub(sub) {
			eps = normalizePositiveInts(eps)
			if len(eps) == 0 {
				return false
			}
		} else {
			eps = nil
		}
		return p.applyHostBestVersionRollback(ctx, sub, eps, reason, versionID...)
	}
	if base == nil {
		// v1.0.15 受控 SubscribeItem 不再下发优先级数值，基线通常缺失；直接走宿主受控回滚释放目标集优先级。
		rollbackHost(knownEpisodes, "缺少优先级基线")
		return
	}

	patch := map[string]any{}
	var affectedEps []int
	if isTVSub(sub) {
		epPri := map[string]int{}
		for k, v := range sub.EpisodePriority {
			epPri[k] = v
		}
		changedEp := false
		for epKey, oldVal := range base.EpisodePriorityBaseline {
			if !byEnclosure || epPri[epKey] == base.ContributedPriority {
				epPri[epKey] = oldVal
				changedEp = true
				if n, err := strconv.Atoi(strings.TrimSpace(epKey)); err == nil && n > 0 {
					affectedEps = append(affectedEps, n)
				}
			}
		}
		if changedEp {
			patch["episode_priority"] = epPri
		}
		if isFullBestVersionSub(sub) && (!byEnclosure || sub.CurrentPriority == base.ContributedPriority) {
			patch["current_priority"] = base.CurrentPriorityBaseline
		}
	} else if !byEnclosure || sub.CurrentPriority == base.ContributedPriority {
		patch["current_priority"] = base.CurrentPriorityBaseline
	}
	if len(patch) > 0 {
		if err := p.api.UpdateSubscribe(ctx, sub.ID, patch); err != nil {
			// Neo v1.0.15 起 PUT/受控 UpdateSubscribe 严格拒绝 episode_priority/current_priority 等运行态字段；
			// 当旧 REST/受控更新失败时回退宿主受控洗版回滚（清除受影响集优先级并解除顶档状态），避免优先级永久卡住。
			rollbackHost(affectedEps, "原更新失败: "+nonEmptyOr(err.Error(), "未知错误"))
		} else if isTVSub(sub) {
			_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
		}
	} else {
		// 基线存在但宿主路径缺少可写优先级字段时同样尝试受控回滚，避免空补丁直接跳过。
		eps := affectedEps
		if len(eps) == 0 && !isTVSub(sub) {
			eps = nil
		}
		rollbackHost(eps, "运行态字段受限")
	}
	if byEnclosure {
		_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
			t, exists := m[sid]
			if !exists || t.PriorityBaselines == nil {
				return false
			}
			delete(t.PriorityBaselines, enclosure)
			m[sid] = t
			return true
		})
	}
}

func (p *Plugin) backfillExistingEpisodes(ctx context.Context, sub *SubscribeRecord) (updated bool, filledCount int) {
	if !isTVEpisodeBestVersionSub(sub) || sub == nil || sub.ID <= 0 || sub.TotalEpisode <= 0 {
		return false, 0
	}
	_, existing, _, err := p.api.CheckMediaExists(ctx, sub)
	if err != nil {
		existing = nil
	}
	unionSet := map[int]bool{}
	for _, ep := range existing {
		if ep >= 1 && ep <= sub.TotalEpisode {
			unionSet[ep] = true
		}
	}
	for ep := range subscribeDownloadedEpisodes(sub) {
		if ep >= 1 && ep <= sub.TotalEpisode {
			unionSet[ep] = true
		}
	}
	if len(unionSet) == 0 {
		return false, 0
	}
	epPri := map[string]int{}
	for k, v := range sub.EpisodePriority {
		epPri[k] = v
	}
	for ep := range unionSet {
		k := strconv.Itoa(ep)
		// 上游 filled_episodes 统计 episode_priority 中尚无键的集；已有键的集仍交给 backfill 提升到 100。
		if _, has := epPri[k]; !has {
			filledCount++
		}
		epPri[k] = 100
	}
	if filledCount == 0 {
		return false, 0
	}
	// 新版 Neo 提供宿主受控回填（同时写 completed_episodes/顶档优先级并重算缺集）；
	// 旧宿主无此端点时回退原有 PUT + recompute 路径。
	if mut, ok := p.api.(hostSubscribeMutationAPI); ok {
		applied, herr := mut.HostBackfillSubscribeEpisodes(ctx, sub.ID, setToSortedInts(unionSet), true)
		if herr == nil && applied {
			return true, filledCount
		}
		if herr != nil {
			p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "存量回填失败", herr.Error())
		}
	}
	if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"episode_priority": epPri}); err != nil {
		return false, 0
	}
	_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
	return true, filledCount
}

func (p *Plugin) runBackfillNow(ctx context.Context, cfg Config) (scanned, updated, skipped, filled int, err error) {
	// 与定时巡检串行，避免回填同时后台洗版/通用巡检并发写同一订阅优先级。
	p.runMu.Lock()
	defer p.runMu.Unlock()
	return p.runBackfillNowLocked(ctx, cfg)
}

// runBackfillNowLocked 在 p.runMu 已持有的前提下执行存量回填。
func (p *Plugin) runBackfillNowLocked(ctx context.Context, cfg Config) (scanned, updated, skipped, filled int, err error) {
	subs, lerr := p.api.ListAllSubscribes(ctx)
	if lerr != nil {
		p.recordAudit(ctx, "订阅洗版", "存量回填", "读取订阅列表失败", lerr.Error())
		return 0, 0, 0, 0, lerr
	}
	for _, sub := range subs {
		st := strings.ToUpper(strings.TrimSpace(sub.State))
		if (st != "N" && st != "R" && st != "P") || resolveSubscribeMediaType(sub) == MediaTypeUnknown || !sub.BestVersion {
			continue
		}
		scanned++
		if !isTVEpisodeBestVersionSub(sub) {
			skipped++
			continue
		}
		if ok, cnt := p.backfillExistingEpisodes(ctx, sub); ok {
			updated++
			filled += cnt
		}
	}
	p.recordAudit(ctx, "订阅洗版", "存量回填", fmt.Sprintf("扫描 %d，回填 %d，跳过 %d", scanned, updated, skipped), fmt.Sprintf("累计补写 %d 集顶档优先级", filled))
	if cfg.Notify {
		p.notifyMaintenanceBackfill(ctx, scanned, updated, skipped, filled)
	}
	return scanned, updated, skipped, filled, nil
}

func (p *Plugin) markBestVersionComplete(ctx context.Context, sub *SubscribeRecord) error {
	if sub == nil || sub.ID <= 0 {
		return nil
	}
	// 新版 Neo 通过受控语义动作维护内部 EncodePriority/状态机，优先走宿主能力；
	// 旧宿主不支持时回退原有字段写回。
	if mut, ok := p.api.(hostSubscribeMutationAPI); ok {
		var eps []int
		if isTVEpisodeBestVersionSub(sub) {
			eps = targetEpisodeRange(sub)
		}
		// 全集洗版/电影传空 episodes，让宿主按整部订阅执行 mark_satisfied（含 top_tier_reached）。
		applied, herr := mut.HostMutateBestVersion(ctx, sub.ID, "mark_satisfied", eps, false)
		if herr == nil && applied {
			return nil
		}
		if herr != nil {
			return fmt.Errorf("宿主受控洗版达标失败: %w", herr)
		}
	}
	if isTVEpisodeBestVersionSub(sub) {
		target := targetEpisodeRange(sub)
		if len(target) == 0 {
			return nil
		}
		epPri := map[string]int{}
		for k, v := range sub.EpisodePriority {
			epPri[k] = v
		}
		for _, ep := range target {
			epPri[strconv.Itoa(ep)] = 100
		}
		if err := p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"episode_priority": epPri}); err != nil {
			return err
		}
		_ = p.api.RecomputeSubscribeProgress(ctx, sub.ID)
		return nil
	}
	return p.api.UpdateSubscribe(ctx, sub.ID, map[string]any{"current_priority": 100})
}

func (p *Plugin) runBestVersionCheck(ctx context.Context, cfg Config) (checked, converted, completed int, err error) {
	if cfg.BestVersionType == "no" {
		return 0, 0, 0, nil
	}
	subs, lerr := p.api.ListAllSubscribes(ctx)
	if lerr != nil {
		return 0, 0, 0, lerr
	}
	now := p.now()
	nowSec := float64(now.Unix())
	torrents := p.store.ReadTorrents(ctx)

	for _, sub := range subs {
		st := strings.ToUpper(strings.TrimSpace(sub.State))
		if (st != "N" && st != "R" && st != "P") || !sub.BestVersion || resolveSubscribeMediaType(sub) == MediaTypeUnknown {
			continue
		}
		checked++
		mi, _ := p.api.FetchMediaInfo(ctx, sub)
		if mi == nil {
			continue
		}
		if isTVEpisodeBestVersionSub(sub) {
			if p.convertEpisodeBestVersionToFullIfReady(ctx, cfg, sub, "洗版巡检") {
				converted++
				continue
			}
			// Check episode best-version remaining days (>=)
			if cfg.BestVersionEpisodeRemainingDays > 0 && !p.hasActiveDownloads(ctx, sub.ID) {
				target := targetEpisodeRange(sub)
				exists, existing, missing, err := p.api.CheckMediaExists(ctx, sub)
				if err == nil && exists && len(missing) == 0 && len(target) > 0 && isIntSubset(target, existing) {
					if baseTime, ok := parseDateTimeFlex(firstNonEmpty(sub.LastUpdate, sub.Date)); ok {
						if now.Sub(baseTime).Seconds() >= float64(cfg.BestVersionEpisodeRemainingDays)*86400 {
							if err := p.markBestVersionComplete(ctx, sub); err == nil {
								completed++
								p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集洗版超时标记完成",
									fmt.Sprintf("已达时限 %d 天", cfg.BestVersionEpisodeRemainingDays))
								if cfg.Notify {
									p.notifyBestVersion(ctx, sub, mi,
										fmt.Sprintf("%s 分集洗版超过时限（%d天），已标记洗版优先级为完成", formatSubscribe(sub), cfg.BestVersionEpisodeRemainingDays),
										"已标记洗版完成", "", false, cfg.BestVersionEpisodeRemainingDays)
								}
							} else {
								p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "分集洗版超时标记失败", err.Error())
							}
						}
					}
				}
			}
			continue
		}

		if isFullBestVersionSub(sub) {
			days := cfg.BestVersionTVRemainingDays
			if isMovieSub(sub) {
				days = cfg.BestVersionMovieRemainingDays
			}
			if days <= 0 {
				continue
			}
			sid := strconv.FormatInt(sub.ID, 10)
			anchor := nowSec
			_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
				t := m[sid]
				if t.BestVersionAnchor > 0 {
					anchor = t.BestVersionAnchor
					return false
				}
				t.BestVersionAnchor = nowSec
				m[sid] = t
				return true
			})
			lastActivity := anchor
			for _, tt := range torrents {
				if tt.SubscribeID == sub.ID && tt.Time > lastActivity {
					lastActivity = tt.Time
				}
			}
			if nowSec-lastActivity > float64(days)*86400 {
				if err := p.markBestVersionComplete(ctx, sub); err == nil {
					completed++
					p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "洗版超时标记完成", fmt.Sprintf("已达时限 %d 天", days))
					if cfg.Notify {
						p.notifyBestVersion(ctx, sub, mi,
							fmt.Sprintf("%s 洗版超过时限（%d天），已标记洗版优先级为完成", formatSubscribe(sub), days),
							"已标记洗版完成", "", false, days)
					}
				} else {
					p.recordAudit(ctx, "订阅洗版", formatSubscribe(sub), "洗版超时标记失败", err.Error())
				}
			}
		}
	}
	return checked, converted, completed, nil
}
