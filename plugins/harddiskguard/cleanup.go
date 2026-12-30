package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// cleanupMovedHistories 查找已 moved 任务的本地硬链接整理记录，并按配置的
// cleanup_delete_scope 调用宿主受控 DeleteTransferHistory。调用方必须持有 runMu。
//
// 清理故意比移动流程更保守：
//   - 只有状态成功、源为 local、动作是 link/hardlink（或旧记录 mode 为空）且
//     目标不是云盘/STRM 的记录可进入候选；
//   - 每个任务先做 source path 的边界精确匹配，精确命中为零时才允许完整任务名
//     兜底；兜底只接受 save_path 下的第一层任务目录，不能命中同名兄弟目录；
//   - hash 两边都有时必须相等；历史记录没有 hash 时只能走精确路径，不能
//     因为一个名称扩大到其他任务；名称兜底只在历史仍有同 hash 代际证据时启用；
//   - 分页、查询、删除返回只要不完整或不确定，就保持 pending，不标记 done；
//   - 预演只读取历史并统计，不调用删除、不标记 done。
func (p *Plugin) cleanupMovedHistories(ctx context.Context, dry bool) (CleanupResult, error) {
	caps := p.capabilities(ctx)
	p.mu.RLock()
	c := p.cfg
	h := p.host
	priorHandled := make(map[int64]bool)
	for id, ok := range p.handledHistory {
		if ok {
			priorHandled[id] = true
		}
	}
	pending := make([]TaskState, 0)
	for key, st := range p.states {
		st.Key = key
		if cleanupStateEligible(st) {
			pending = append(pending, st)
		}
	}
	p.mu.RUnlock()
	// 上游 _delete_history_records 在真实删除时排除 cleanup_handled_v1 中的 ID；
	// 预演仍展示完整匹配，不扣除已处理集合。
	if dry {
		priorHandled = map[int64]bool{}
	}

	scope := strings.TrimSpace(c.CleanupDeleteScope)
	if scope == "" {
		scope = "history_media"
	}
	res := CleanupResult{Enabled: true, DryRun: dry, Scope: scope}
	if dry {
		res.Supported = caps.PreviewCleanup.Supported
		if !caps.PreviewCleanup.Supported {
			res.Message = caps.PreviewCleanup.Reason
			res.Error = res.Message
			return res, errors.New(res.Error)
		}
	} else {
		res.Supported = caps.CleanupHistory.Supported
		if !caps.CleanupHistory.Supported {
			res.Message = caps.CleanupHistory.Reason
			res.Error = res.Message
			return res, errors.New(res.Error)
		}
	}
	if h == nil {
		res.Message = "宿主未初始化"
		res.Error = res.Message
		return res, errors.New(res.Message)
	}
	if len(pending) == 0 {
		res.Message = "没有待联动清理的已移动任务"
		return res, nil
	}

	dirs, err := parseDirPairs(c.DirPairs)
	if err != nil {
		res.Message = err.Error()
		res.Error = res.Message
		return res, err
	}
	seedRoots := make([]string, 0, len(dirs))
	for _, pair := range dirs {
		if root := cleanupSafePath(pair.SeedRoot); root != "" {
			seedRoots = append(seedRoots, root)
		}
	}
	if len(seedRoots) == 0 {
		res.Message = "未配置保种目录，无法匹配整理记录"
		return res, nil
	}
	// 预演只需要 transfer:read；真实删除才需要 storage:delete。不要因为旧宿主
	// 没有删除权限而阻断只读预览。
	manifest := p.Manifest()
	if !dry {
		_, deleteDest, _ := deleteScopeFlags(scope)
		if deleteDest && !manifest.HasPermission(pluginsdk.PermStorageDelete) {
			res.Supported = false
			res.Message = "当前删除范围需要 storage:delete 权限"
			res.Error = res.Message
			return res, errors.New(res.Error)
		}
	}

	allHistoryLoaded := false
	var allHistory []pluginsdk.TransferHistoryEntry
	loadAll := func() ([]pluginsdk.TransferHistoryEntry, error) {
		if allHistoryLoaded {
			return allHistory, nil
		}
		entries, loadErr := p.listAllLocalHistory(ctx, h, seedRoots)
		if loadErr != nil {
			return nil, loadErr
		}
		allHistory = entries
		allHistoryLoaded = true
		return allHistory, nil
	}

	// 先按 state 分组，稍后再处理同一个 history id 被多个任务同时命中的歧义。
	stateMatches := make(map[string]map[int64]pluginsdk.TransferHistoryEntry, len(pending))
	stateReady := make(map[string]bool, len(pending))
	stateErrors := make(map[string]string, len(pending))
	var queryErrs []string
	for _, st := range pending {
		key := st.Key
		stateReady[key] = false
		var entries []pluginsdk.TransferHistoryEntry
		var qerr error
		if allHistoryLoaded {
			entries = allHistory
		} else {
			entries, qerr = p.listHistoryForState(ctx, h, strings.TrimSpace(st.Hash))
			if strings.TrimSpace(st.Hash) == "" {
				entries, qerr = loadAll()
			} else if qerr != nil && isHistoryQueryUnsupported(qerr) {
				// download_hash 过滤是优化而不是安全边界。只有明确的旧宿主
				// “端点/功能不存在”（ErrUnsupportedCapability、501 或
				// NotImplemented）才允许回退完整游标；权限、超时、500、坏响应
				// 均直接 pending，避免用不完整结果扩大删除范围。
				entries, qerr = loadAll()
			}
		}
		if qerr != nil {
			msg := fmt.Sprintf("读取任务 %s 的整理历史失败: %v", cleanupStateLabel(st), qerr)
			stateErrors[key] = msg
			queryErrs = append(queryErrs, msg)
			continue
		}
		// 即使 hash 过滤已经命中，也必须再完整读取一次游标历史，发现同一
		// source path 的无 hash 旧记录；否则仅凭过滤结果就标 done 会把旧记录
		// 留在宿主而误报清理完成。完整读取失败时本次全部保持 pending。
		if strings.TrimSpace(st.Hash) != "" && !allHistoryLoaded {
			var allErr error
			entries, allErr = loadAll()
			if allErr != nil {
				msg := fmt.Sprintf("读取任务 %s 的全部整理历史失败: %v", cleanupStateLabel(st), allErr)
				stateErrors[key] = msg
				queryErrs = append(queryErrs, msg)
				continue
			}
		}
		// 先做 source path 精确匹配；只有精确零命中才允许严格名称兜底。
		exact := cleanupMatchHistory(entries, st, seedRoots, false)
		matches := exact
		if len(exact) == 0 {
			// 只有精确路径零命中才允许这个严格兜底；它只接受历史缺 hash，
			// 且 source 必须位于 state.SavePath 下的第一层完整任务目录。
			matches = cleanupMatchHistory(entries, st, seedRoots, true)
		}
		stateReady[key] = true
		if len(matches) > 0 {
			m := make(map[int64]pluginsdk.TransferHistoryEntry, len(matches))
			for _, e := range matches {
				if e.ID > 0 {
					m[e.ID] = e
				}
			}
			stateMatches[key] = m
		}
	}

	// 已从历史批次中成功处理过的 ID 不再参与重复删除或歧义竞争，但仍计入所属
	// 任务的完成判定（部分失败后的下一轮必须把先前成功项算入 all_done）。
	priorByState := make(map[string][]int64)
	for key, entries := range stateMatches {
		for id := range entries {
			if priorHandled[id] {
				priorByState[key] = append(priorByState[key], id)
				delete(stateMatches[key], id)
			}
		}
	}

	// 一个历史记录同时匹配多个 moved 状态时无法判断归属，宁可全部留 pending，
	// 也不把一个任务的记录误删后把另一个任务标成 done。
	idOwners := make(map[int64][]string)
	for key, entries := range stateMatches {
		for id := range entries {
			idOwners[id] = append(idOwners[id], key)
		}
	}
	matched := make(map[int64]pluginsdk.TransferHistoryEntry)
	idsByState := make(map[string][]int64)
	for id, owners := range idOwners {
		if len(owners) != 1 {
			msg := fmt.Sprintf("整理记录 #%d 同时匹配多个任务，已拒绝自动清理", id)
			for _, key := range owners {
				stateErrors[key] = msg
				stateReady[key] = false
			}
			queryErrs = append(queryErrs, msg)
			continue
		}
		key := owners[0]
		matched[id] = stateMatches[key][id]
		idsByState[key] = append(idsByState[key], id)
	}
	res.Matched = len(matched)
	if len(queryErrs) > 0 {
		for key, msg := range stateErrors {
			p.setCleanupError(key, msg)
		}
		res.Error = strings.Join(uniqueStrings(queryErrs), "；")
		if res.Matched == 0 {
			res.Message = "联动清理查询未完成，已移动任务保持待清理"
		} else {
			res.Message = fmt.Sprintf("已匹配 %d 条，但查询不完整，未执行删除", res.Matched)
		}
		return res, errors.New(res.Error)
	}
	if dry {
		res.Message = fmt.Sprintf("预演：匹配到 %d 条本地硬链接整理记录，未执行删除", res.Matched)
		return res, nil
	}

	handledSet := make(map[int64]bool, len(priorHandled)+len(matched))
	for id := range priorHandled {
		handledSet[id] = true
	}
	requiredByState := make(map[string][]int64, len(idsByState))
	for key, stateIDs := range idsByState {
		requiredByState[key] = append([]int64(nil), stateIDs...)
	}
	for key, stateIDs := range priorByState {
		requiredByState[key] = append(requiredByState[key], stateIDs...)
	}
	markCompleted := func() {
		marked := 0
		for key, stateIDs := range requiredByState {
			if !stateReady[key] || len(stateIDs) == 0 {
				continue
			}
			allDone := true
			for _, id := range stateIDs {
				if !handledSet[id] {
					allDone = false
					break
				}
			}
			if !allDone {
				continue
			}
			p.mu.Lock()
			if st, ok := p.states[key]; ok && st.Stage == stageMoved && cleanupStateEligible(st) {
				st.Cleanup = "done"
				st.CleanupError = ""
				st.UpdatedAt = nowText()
				p.states[key] = st
				marked++
			}
			p.mu.Unlock()
		}
		res.MarkedDone += marked
	}

	if res.Matched == 0 {
		markCompleted()
		if res.MarkedDone > 0 {
			res.Message = fmt.Sprintf("此前已处理的整理记录已确认完成，标记完成 %d 个任务", res.MarkedDone)
		} else {
			res.Message = "未找到匹配的本地硬链接整理记录，已移动任务保持待清理"
		}
		return res, nil
	}

	ids := make([]int64, 0, len(matched))
	for id := range matched {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	deleteSrc, deleteDest, deleteSTRM := deleteScopeFlags(scope)
	handledNow := make([]int64, 0, len(ids))
	var deleteErrs []string
	for _, id := range ids {
		delRes, derr := h.DeleteTransferHistory(ctx, pluginsdk.DeleteTransferHistoryRequest{
			ID: id, DeleteSrc: deleteSrc, DeleteDest: deleteDest, DeleteSTRM: deleteSTRM,
		})
		if derr != nil {
			// 幂等删除兜底：宿主仅在整理历史记录不存在时返回 404 ErrTransferNotFound
			// （adapters_phase2.go -> ErrTransferNotFound -> HTTP 404）。记录已被并发清理或
			// 先前批次删除时视为已达成删除目标，避免任务永久卡在 pending 反复重试。
			if pluginsdk.IsHostStatus(derr, http.StatusNotFound) || isTransferNotFound(derr) {
				handledSet[id] = true
				handledNow = append(handledNow, id)
				res.Deleted++
				continue
			}
			msg := fmt.Sprintf("删除整理记录 #%d 失败: %v", id, derr)
			res.Failed++
			deleteErrs = append(deleteErrs, msg)
			continue
		}
		// 仅 Success + RecordDeleted 才算成功；RecordDeleted 但伴随 warnings
		// 也属于部分失败，不能写入 handled 或把任务标 done。
		if delRes != nil && delRes.Success && delRes.RecordDeleted && len(delRes.Warnings) == 0 {
			handledSet[id] = true
			handledNow = append(handledNow, id)
			res.Deleted++
			continue
		}
		res.Failed++
		msg := "宿主返回删除失败或未确认记录已删除"
		if delRes != nil && strings.TrimSpace(delRes.Message) != "" {
			msg = delRes.Message
		}
		deleteErrs = append(deleteErrs, fmt.Sprintf("删除整理记录 #%d 失败: %s", id, msg))
	}
	if len(handledNow) > 0 {
		p.rememberHandled(handledNow)
	}

	markCompleted()
	for key, msg := range stateErrors {
		p.setCleanupError(key, msg)
	}
	for key, stateIDs := range idsByState {
		if len(stateIDs) == 0 {
			continue
		}
		failed := false
		for _, id := range stateIDs {
			if !handledSet[id] {
				failed = true
				break
			}
		}
		if failed && len(deleteErrs) > 0 {
			p.setCleanupError(key, strings.Join(deleteErrs, "；"))
		}
	}
	if len(deleteErrs) > 0 {
		res.Error = strings.Join(uniqueStrings(deleteErrs), "；")
	}
	res.Message = fmt.Sprintf("匹配 %d 条，删除 %d 条，失败 %d 条，标记完成 %d 个任务", res.Matched, res.Deleted, res.Failed, res.MarkedDone)
	if res.Error != "" {
		res.Message += "；" + res.Error
		return res, errors.New(res.Error)
	}
	return res, nil
}

func cleanupStateEligible(st TaskState) bool {
	if st.Stage != stageMoved || st.Cleanup == "done" || st.Cleanup == "superseded" || st.Cleanup == "review" {
		return false
	}
	// 目标已落位但源仍残留时，历史清理可能触发宿主额外删种/删源，不能自动参与。
	return !st.SourceRemaining
}

func cleanupStateLabel(st TaskState) string {
	if name := strings.TrimSpace(st.Name); name != "" {
		return name
	}
	return strings.TrimSpace(st.Key)
}

func (p *Plugin) setCleanupError(key, msg string) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(msg) == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if st, ok := p.states[key]; ok && st.Stage == stageMoved && st.Cleanup != "done" {
		st.CleanupError = msg
		st.UpdatedAt = nowText()
		p.states[key] = st
	}
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

// cleanupMatchHistory performs either the exact path pass or the strict name pass.
// A fallback pass must only be called after the exact pass returned zero entries.
func cleanupMatchHistory(entries []pluginsdk.TransferHistoryEntry, st TaskState, seedRoots []string, fallback bool) []pluginsdk.TransferHistoryEntry {
	root, source, save, ok := cleanupStatePaths(st, seedRoots)
	if !ok {
		return nil
	}
	matched := make([]pluginsdk.TransferHistoryEntry, 0)
	for _, e := range entries {
		if !cleanupHistoryEntryUsable(e) {
			continue
		}
		src := cleanupSafePath(e.SrcPath)
		if src == "" || pathEqualPortable(src, root) || !pathWithinPortable(src, root) {
			continue
		}
		if fallback {
			if cleanupStrictNameFallback(e, st, src, save, source) {
				matched = append(matched, e)
			}
			continue
		}
		if !cleanupHistoryHashMatches(e, st, false) {
			continue
		}
		if source != "" && pathWithinPortable(src, source) {
			matched = append(matched, e)
		}
	}
	return matched
}

func cleanupStatePaths(st TaskState, seedRoots []string) (root, source, save string, ok bool) {
	save = cleanupSafePath(st.SavePath)
	source = cleanupSafePath(st.SourcePath)
	root = cleanupSafePath(st.SourceRoot)
	if root != "" {
		found := false
		for _, candidate := range seedRoots {
			if pathEqualPortable(root, cleanupSafePath(candidate)) {
				found = true
				break
			}
		}
		if !found {
			return "", "", "", false
		}
	}
	if root == "" {
		// 兼容旧 state：SourceRoot 缺失时只允许从当前映射严格推断 SavePath
		// 所在的最长保种根，绝不让历史记录自行选择另一个根。
		bestLen := -1
		for _, candidate := range seedRoots {
			candidate = cleanupSafePath(candidate)
			if candidate == "" {
				continue
			}
			if save != "" && pathWithinPortable(save, candidate) && len(candidate) > bestLen {
				root, bestLen = candidate, len(candidate)
			}
		}
	}
	if root == "" {
		return "", "", "", false
	}
	if source == "" && save != "" {
		name := strings.TrimSpace(st.Name)
		if name != "" && !strings.ContainsAny(name, `/\`) && name != "." && name != ".." {
			source = cleanupSafePath(path.Join(save, name))
		}
	}
	if source == "" || pathEqualPortable(source, root) || !pathWithinPortable(source, root) {
		return "", "", "", false
	}
	if save != "" && (pathEqualPortable(save, root) || !pathWithinPortable(save, root) || !pathWithinPortable(source, save)) {
		return "", "", "", false
	}
	return root, source, save, true
}

func cleanupHistoryHashMatches(e pluginsdk.TransferHistoryEntry, st TaskState, fallback bool) bool {
	sh := strings.ToLower(strings.TrimSpace(st.Hash))
	eh := strings.ToLower(strings.TrimSpace(e.DownloadHash))
	if fallback {
		// 名称兜底必须仍有同 hash 代际证据；无 hash 老记录只允许上面的
		// source path 精确命中，绝不靠名称扩大删除范围。
		return sh != "" && eh != "" && eh == sh
	}
	if sh == "" {
		// 缺少任务 hash 时只接受同样缺 hash 的精确路径记录。
		return eh == ""
	}
	return eh == "" || eh == sh
}

func cleanupStrictNameFallback(e pluginsdk.TransferHistoryEntry, st TaskState, src, save, source string) bool {
	if !cleanupHistoryHashMatches(e, st, true) || save == "" {
		return false
	}
	// SourcePath 存在时精确路径已经失败；兜底仍必须留在同一 SavePath，且
	// 只能匹配其第一层完整任务目录，避免 /Other/Show/ 与 /Show/ 兄弟串线。
	rel := relativeWithin(src, save)
	if rel == "" || rel == "." {
		return false
	}
	first := strings.Split(rel, "/")[0]
	keys := []string{}
	if name := strings.TrimSpace(st.Name); name != "" {
		keys = append(keys, name)
	}
	if base := path.Base(source); base != "." && base != "/" && base != "" {
		keys = append(keys, base)
	}
	for _, key := range keys {
		if strings.ContainsAny(key, `/\`) || episodeNamePattern.MatchString(key) {
			continue
		}
		if strings.EqualFold(first, key) {
			return true
		}
	}
	return false
}

func cleanupHistoryEntryUsable(e pluginsdk.TransferHistoryEntry) bool {
	mode := strings.ToLower(strings.TrimSpace(e.Mode))
	if mode != "" && mode != "link" && mode != "hardlink" {
		return false
	}
	srcStorage := strings.ToLower(strings.TrimSpace(e.SrcStorage))
	if srcStorage != "" && srcStorage != "local" {
		return false
	}
	if !e.Status || strings.TrimSpace(e.ErrMsg) != "" {
		return false
	}
	if e.CloudUploaded || strings.TrimSpace(e.CloudPath) != "" || strings.TrimSpace(e.StrmPath) != "" {
		return false
	}
	destStorage := strings.ToLower(strings.TrimSpace(e.DestStorage))
	if destStorage != "" && destStorage != "local" {
		return false
	}
	if cleanupSafePath(e.DestPath) == "" {
		return false
	}
	typ := strings.ToLower(strings.TrimSpace(e.Type))
	if strings.Contains(typ, "strm") || strings.Contains(typ, "cloud") || typ == "u115" || typ == "u139" {
		return false
	}
	return cleanupSafePath(e.SrcPath) != ""
}

// cleanupSafePath validates the raw path before path.Clean can erase a traversal
// segment. It intentionally accepts both Linux and Windows absolute paths because
// plugin state may have been produced on either side of the host/container boundary.
func cleanupSafePath(raw string) string {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") || raw != strings.TrimSpace(raw) {
		return ""
	}
	raw = strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return ""
		}
	}
	if !isPortableAbsPath(raw) {
		return ""
	}
	clean := portableCleanPath(raw)
	if clean == "" || clean == "." || isFilesystemRoot(clean) {
		return ""
	}
	return clean
}

// listAllLocalHistory 是 download_hash 过滤无命中/不可用时的兼容回退：通过页码
// 分页读取整理历史。宿主的 since_id 是“向后增量”游标，不能用于回溯更早历史，
// 因此这里明确使用 page/count；空页、重复页、total 不足或达到页数上限仍有更多
// 数据时都视为不完整，调用方不得执行删除。
func (p *Plugin) listAllLocalHistory(ctx context.Context, h hostAPI, seedRoots []string) ([]pluginsdk.TransferHistoryEntry, error) {
	var out []pluginsdk.TransferHistoryEntry
	seen := map[int64]bool{}
	expectedTotal := 0
	// cleanupHistoryEntryUsable 强制要求 e.Status==true（失败整理记录永不参与清理），
	// 服务端 status=true 过滤与匹配口径完全等价，可显著减少全量分页扫描量并降低触及
	// 上游页数安全上限的概率。宿主页码查询（page/count）走 ListTransferHistoryFiltered，
	// Total 与 HasMore 均基于同一 status 过滤条件精确计算。
	statusOK := true
	for page := 1; page <= cleanupHistoryMaxPages; page++ {
		pg, err := h.ListTransferHistory(ctx, pluginsdk.ListTransferHistoryRequest{Status: &statusOK, Page: page, Count: cleanupHistoryPageSize})
		if err != nil {
			return nil, err
		}
		if pg == nil {
			return nil, errors.New("宿主返回空整理历史分页")
		}
		if len(pg.Items) == 0 {
			if pg.HasMore {
				return nil, errors.New("整理历史分页不完整：空页仍宣告有更多记录")
			}
			break
		}
		if pg.Total > expectedTotal {
			expectedTotal = pg.Total
		}
		newIDs := 0
		for _, e := range pg.Items {
			if e.ID <= 0 {
				continue
			}
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			newIDs++
			src := cleanupSafePath(e.SrcPath)
			if src == "" {
				continue
			}
			for _, root := range seedRoots {
				root = cleanupSafePath(root)
				if root != "" && !pathEqualPortable(src, root) && pathWithinPortable(src, root) {
					out = append(out, e)
					break
				}
			}
		}
		if !pg.HasMore {
			if expectedTotal > 0 && len(seen) < expectedTotal {
				return nil, fmt.Errorf("整理历史分页不完整：已读 %d/%d 条", len(seen), expectedTotal)
			}
			break
		}
		if newIDs == 0 {
			return nil, errors.New("整理历史分页重复，无法确认读取完整")
		}
		if page == cleanupHistoryMaxPages {
			return nil, errors.New("整理历史分页超过安全上限，未确认读取完整")
		}
	}
	return out, nil
}

// listHistoryForState 使用宿主 download_hash 过滤分页读取；即使过滤查询只返回
// 空页，也必须尊重 has_more/total，不能把未读完的结果当成“没有记录”。
func (p *Plugin) listHistoryForState(ctx context.Context, h hostAPI, hash string) ([]pluginsdk.TransferHistoryEntry, error) {
	if strings.TrimSpace(hash) == "" {
		return nil, errors.New("任务缺少 download hash")
	}
	var out []pluginsdk.TransferHistoryEntry
	seen := map[int64]bool{}
	expectedTotal := 0
	statusOK := true
	for page := 1; page <= cleanupHistoryMaxPages; page++ {
		pg, err := h.ListTransferHistory(ctx, pluginsdk.ListTransferHistoryRequest{
			DownloadHash: hash, Status: &statusOK, Page: page, Count: cleanupHistoryPageSize,
		})
		if err != nil {
			return nil, err
		}
		if pg == nil {
			return nil, errors.New("宿主返回空整理历史分页")
		}
		if pg.Total > expectedTotal {
			expectedTotal = pg.Total
		}
		if len(pg.Items) == 0 && pg.HasMore {
			return nil, errors.New("整理历史分页不完整：空页仍宣告有更多记录")
		}
		newIDs := 0
		for _, e := range pg.Items {
			if e.ID <= 0 {
				continue
			}
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			out = append(out, e)
			newIDs++
		}
		if !pg.HasMore {
			if expectedTotal > 0 && len(out) < expectedTotal {
				return nil, fmt.Errorf("整理历史分页不完整：已读 %d/%d 条", len(out), expectedTotal)
			}
			return out, nil
		}
		if newIDs == 0 {
			return nil, errors.New("整理历史分页重复，无法确认读取完整")
		}
		if page == cleanupHistoryMaxPages {
			return nil, errors.New("整理历史分页超过安全上限，未确认读取完整")
		}
	}
	return nil, errors.New("整理历史分页未完成")
}

func isTransferNotFound(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not found") || strings.Contains(text, "不存在") ||
		strings.Contains(text, "未找到") || strings.Contains(text, "no rows") ||
		strings.Contains(text, "404")
}

func isHistoryQueryUnsupported(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
		return true
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	if strings.Contains(text, "unsupported capability") || strings.Contains(text, "不支持该能力") {
		return true
	}
	return (strings.Contains(text, "501") && (strings.Contains(text, "http") || strings.Contains(text, "status") || strings.Contains(text, "not implemented"))) ||
		strings.Contains(text, "not implemented")
}
