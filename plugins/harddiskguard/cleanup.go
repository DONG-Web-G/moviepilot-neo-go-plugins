package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// cleanupMovedHistories 查找已 moved 任务的本地硬链接整理记录，并按配置的
// cleanup_delete_scope 调用宿主受控 DeleteTransferHistory。调用方必须持有 runMu。
//
// 安全约定：
//   - 仅删除 mode=link/hardlink 且源位于保种根目录内的整理记录；
//   - 必须同时匹配下载 hash（双方都有时）与源路径/严格名称兜底；
//   - 预演只统计匹配数，不删除、不标记 done；
//   - 删除失败或剩余待删记录保持 pending，下次自动/手动继续；
//   - 宿主能力缺失时明确返回 unsupported，绝不绕过 UDS 直接写库或删文件。
func (p *Plugin) cleanupMovedHistories(ctx context.Context, dry bool) (CleanupResult, error) {
	caps := p.capabilities(ctx)
	p.mu.RLock()
	c := p.cfg
	h := p.host
	pending := make([]TaskState, 0)
	for _, st := range p.states {
		if st.Stage == stageMoved && st.Cleanup != "done" {
			pending = append(pending, st)
		}
	}
	already := make(map[int64]bool, len(p.handledHistory))
	for id, ok := range p.handledHistory {
		if ok {
			already[id] = true
		}
	}
	p.mu.RUnlock()

	scope := c.CleanupDeleteScope
	if scope == "" {
		scope = "history_media"
	}
	res := CleanupResult{Enabled: true, Supported: caps.CleanupHistory.Supported, DryRun: dry, Scope: scope}
	if !caps.CleanupHistory.Supported {
		res.Message = caps.CleanupHistory.Reason
		res.Error = caps.CleanupHistory.Reason
		return res, errors.New(caps.CleanupHistory.Reason)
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
		if pair.SeedRoot != "" {
			seedRoots = append(seedRoots, pair.SeedRoot)
		}
	}
	if len(seedRoots) == 0 {
		res.Message = "未配置保种目录，无法匹配整理记录"
		return res, nil
	}
	// 只有配置的清理范围对应的权限/特性就绪时才继续；capabilities 已做整体判断，
	// 这里额外按当前 scope 检查 storage:delete，避免历史更新后权限被收紧。
	manifest := p.Manifest()
	if _, delDest := deleteScopeFlags(scope); delDest && !manifest.HasPermission(pluginsdk.PermStorageDelete) {
		res.Supported = false
		res.Message = "当前删除范围需要 storage:delete 权限"
		res.Error = res.Message
		return res, errors.New(res.Message)
	}

	matched := make(map[int64]pluginsdk.TransferHistoryEntry)
	idsByState := make(map[string][]int64)
	var queryErrs []string
	var allHistory []pluginsdk.TransferHistoryEntry
	allHistoryLoaded := false
	loadAll := func() error {
		if allHistoryLoaded {
			return nil
		}
		allHistoryLoaded = true
		entries, lerr := p.listAllLocalHistory(ctx, h, seedRoots)
		if lerr != nil {
			return lerr
		}
		allHistory = entries
		return nil
	}
	for _, st := range pending {
		if strings.TrimSpace(st.Hash) == "" {
			continue
		}
		entries, qerr := p.listHistoryForState(ctx, h, st.Hash)
		if qerr != nil {
			// 哈希过滤不可用时回退到游标全量历史（只在本次清理内加载一次）。
			if lerr := loadAll(); lerr != nil {
				queryErrs = append(queryErrs, fmt.Sprintf("读取任务 %s 的整理历史失败: %v", st.Name, qerr))
				continue
			}
			entries = allHistory
		}
		matchedThisState := 0
		for _, e := range entries {
			if e.ID <= 0 || !historySourceMatches(e, st, seedRoots) {
				continue
			}
			matched[e.ID] = e
			idsByState[st.Key] = append(idsByState[st.Key], e.ID)
			matchedThisState++
		}
		if matchedThisState > 0 {
			continue
		}
		// 某些历史迁移/旧数据可能没有 download_hash：按上游做法回退到全量本地硬链接
		// 历史，再用源路径与严格名称兜底匹配，避免清理永久停在 pending。
		if lerr := loadAll(); lerr != nil {
			queryErrs = append(queryErrs, fmt.Sprintf("读取全部整理历史失败: %v", lerr))
			continue
		}
		for _, e := range allHistory {
			if e.ID <= 0 || !historySourceMatches(e, st, seedRoots) {
				continue
			}
			matched[e.ID] = e
			idsByState[st.Key] = append(idsByState[st.Key], e.ID)
		}
	}
	res.Matched = len(matched)
	if res.Matched == 0 {
		res.Message = "未找到匹配的本地硬链接整理记录，已移动任务保持待清理"
		if len(queryErrs) > 0 {
			res.Error = strings.Join(queryErrs, "；")
			return res, errors.New(res.Error)
		}
		return res, nil
	}
	if dry {
		res.Message = fmt.Sprintf("预演：匹配到 %d 条本地硬链接整理记录，未执行删除", res.Matched)
		return res, nil
	}

	ids := make([]int64, 0, len(matched))
	for id := range matched {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	deleteSrc, deleteDest := deleteScopeFlags(scope)
	handledNow := make([]int64, 0, len(ids))
	handledSet := make(map[int64]bool, len(already)+len(ids))
	for id, ok := range already {
		handledSet[id] = ok
	}
	var deleteErrs []string
	for _, id := range ids {
		if handledSet[id] {
			continue
		}
		delRes, derr := h.DeleteTransferHistory(ctx, pluginsdk.DeleteTransferHistoryRequest{
			ID: id, DeleteSrc: deleteSrc, DeleteDest: deleteDest,
		})
		switch {
		case derr != nil:
			if isTransferNotFound(derr) {
				// 记录已不在（可能前一次已删只差成功回执），视为已完成，避免永久 pending。
				handledSet[id] = true
				handledNow = append(handledNow, id)
				continue
			}
			res.Failed++
			deleteErrs = append(deleteErrs, fmt.Sprintf("删除整理记录 #%d 失败: %v", id, derr))
		case delRes != nil && delRes.Success:
			handledSet[id] = true
			handledNow = append(handledNow, id)
			res.Deleted++
		case delRes != nil && delRes.RecordDeleted:
			// 历史记录已删除，但源/目标文件清理有告警。记录已无法再次匹配，标记已完成
			// 同时把失败计入结果，避免静默丢失文件清理失败。
			handledSet[id] = true
			handledNow = append(handledNow, id)
			res.Failed++
			msg := strings.TrimSpace(delRes.Message)
			if msg == "" {
				msg = "文件清理失败"
			}
			deleteErrs = append(deleteErrs, fmt.Sprintf("整理记录 #%d 已删除但文件清理失败: %s", id, msg))
		default:
			res.Failed++
			msg := "宿主返回删除失败"
			if delRes != nil && strings.TrimSpace(delRes.Message) != "" {
				msg = delRes.Message
			}
			deleteErrs = append(deleteErrs, fmt.Sprintf("删除整理记录 #%d 失败: %s", id, msg))
		}
	}
	if len(handledNow) > 0 {
		p.rememberHandled(handledNow)
	}

	// 每个 moved 任务仅当它匹配到的全部历史记录均已处理时才标记 done；部分失败或
	// 仍有未匹配记录时保持 pending，等待下一轮自动或手动重试。
	marked := 0
	for key, stateIDs := range idsByState {
		if len(stateIDs) == 0 {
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
		if st, ok := p.states[key]; ok && st.Stage == stageMoved {
			st.Cleanup = "done"
			st.UpdatedAt = nowText()
			p.states[key] = st
			marked++
		}
		p.mu.Unlock()
	}
	res.MarkedDone = marked
	if len(deleteErrs) > 0 || len(queryErrs) > 0 {
		all := append(append([]string(nil), queryErrs...), deleteErrs...)
		res.Error = strings.Join(all, "；")
	}
	if res.Deleted == 0 && res.Failed == 0 && res.MarkedDone == 0 && res.Error != "" {
		res.Message = "联动清理未完成，已移动任务保持待清理"
		return res, errors.New(res.Error)
	}
	res.Message = fmt.Sprintf("匹配 %d 条，删除 %d 条，失败 %d 条，标记完成 %d 个任务", res.Matched, res.Deleted, res.Failed, res.MarkedDone)
	if res.Error != "" {
		res.Message += "；" + res.Error
		return res, errors.New(res.Error)
	}
	return res, nil
}

// listAllLocalHistory 是 download_hash 过滤无命中/不可用时的兼容回退：通过游标
// 分页读取整理历史（每页 200，最多 10 页），只保留本地硬链接记录。它不会扩大删除范围，
// 后续仍须通过 historySourceMatches 的保种根、hash、源路径/严格名称三重匹配。
func (p *Plugin) listAllLocalHistory(ctx context.Context, h hostAPI, seedRoots []string) ([]pluginsdk.TransferHistoryEntry, error) {
	var out []pluginsdk.TransferHistoryEntry
	seen := map[int64]bool{}
	var since int64
	for page := 0; page < cleanupHistoryMaxPages; page++ {
		pg, err := h.ListTransferHistory(ctx, pluginsdk.ListTransferHistoryRequest{SinceID: since, Limit: 200})
		if err != nil {
			return nil, err
		}
		if pg == nil || len(pg.Items) == 0 {
			break
		}
		for _, e := range pg.Items {
			if e.ID <= 0 || seen[e.ID] || !isLocalHardlinkHistory(e) {
				continue
			}
			src := portableCleanPath(e.SrcPath)
			inRoot := false
			for _, root := range seedRoots {
				if pathWithinPortable(src, root) {
					inRoot = true
					break
				}
			}
			if !inRoot {
				continue
			}
			seen[e.ID] = true
			out = append(out, e)
		}
		next := pg.LastID
		if next <= since {
			for _, e := range pg.Items {
				if e.ID > next {
					next = e.ID
				}
			}
		}
		if !pg.HasMore || next <= since {
			break
		}
		since = next
	}
	return out, nil
}

// listHistoryForState 使用宿主 /host/v1/transfer/history 的 download_hash 过滤分页读取。
// 每条历史限制 10 页，防止异常宿主重复返回同一页导致无限循环。
func (p *Plugin) listHistoryForState(ctx context.Context, h hostAPI, hash string) ([]pluginsdk.TransferHistoryEntry, error) {
	var out []pluginsdk.TransferHistoryEntry
	for page := 1; page <= cleanupHistoryMaxPages; page++ {
		pg, err := h.ListTransferHistory(ctx, pluginsdk.ListTransferHistoryRequest{
			DownloadHash: hash, Page: page, Count: cleanupHistoryPageSize,
		})
		if err != nil {
			return nil, err
		}
		if pg == nil {
			break
		}
		if len(pg.Items) > 0 {
			out = append(out, pg.Items...)
		}
		if !pg.HasMore {
			break
		}
	}
	return out, nil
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
