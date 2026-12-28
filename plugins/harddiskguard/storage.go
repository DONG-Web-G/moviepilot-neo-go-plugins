package main

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostParentCleanup extracts the native cleanup result. ParentChecked only means
// "no legacy cleanup retry is needed"; partial/failed cleanup stays retryable.
func hostParentCleanup(c Config, res *pluginsdk.StorageMoveResponse) (checked, removed bool, warning string) {
	if !c.CleanupEmptyParents || res == nil {
		return false, false, ""
	}
	removed = res.CleanedEmptyDirs > 0
	if len(res.Items) > 0 && len(res.Items[0].CleanupWarnings) > 0 {
		warning = strings.Join(res.Items[0].CleanupWarnings, "；")
	}
	return removed && warning == "", removed, warning
}

// cleanupLegacyEmptyParents 对齐上游 _cleanup_empty_parents_for_moved：
// 对旧版本已移动、尚未确认空目录状态的任务，经宿主受控读目录 + 非递归删除
// 清理保种根内变空的任务专属父目录。新移动由 storage.move 的
// cleanup_empty_parents 原生处理（ParentChecked 已为 true），不会重复删目录。
func (p *Plugin) cleanupLegacyEmptyParents(ctx context.Context, h hostAPI, c Config, dirs []DirPair, caps CapabilitySet) (int, int) {
	if h == nil || !c.CleanupEmptyParents || !caps.LegacyEmptyParents.Supported {
		return 0, 0
	}
	p.mu.RLock()
	states := make(map[string]TaskState, len(p.states))
	for key, st := range p.states {
		states[key] = st
	}
	p.mu.RUnlock()

	removed := 0
	warnings := 0
	for key, st := range states {
		if st.Stage != stageMoved || st.ParentChecked || st.SourceRemaining ||
			st.Cleanup == "superseded" || st.Cleanup == "review" {
			continue
		}
		source := cleanupSafePath(st.SourcePath)
		save := cleanupSafePath(st.SavePath)
		if source == "" || save == "" {
			continue
		}
		root := cleanupSafePath(st.SourceRoot)
		var pair *DirPair
		for i := range dirs {
			candidate := dirs[i]
			if !pathWithinPortable(save, candidate.SeedRoot) {
				continue
			}
			if root != "" && !pathEqualPortable(root, candidate.SeedRoot) {
				continue
			}
			if pair == nil || len(candidate.SeedRoot) > len(pair.SeedRoot) {
				cp := candidate
				pair = &cp
			}
		}
		if pair == nil {
			pair = matchPair(dirs, save, st.MediaType)
		}
		if pair == nil {
			continue
		}
		seedRoot := cleanupSafePath(pair.SeedRoot)
		if seedRoot == "" || !pathWithinPortable(save, seedRoot) ||
			!pathWithinPortable(source, seedRoot) || !pathWithinPortable(source, save) {
			continue
		}
		parent := cleanupSafePath(path.Dir(source))
		if parent == "" || pathEqualPortable(parent, seedRoot) || pathEqualPortable(parent, save) ||
			!pathWithinPortable(parent, seedRoot) || !pathWithinPortable(parent, save) {
			continue
		}
		entries, err := h.ListStorageFiles(ctx, "local", parent)
		if err != nil {
			if isTransferNotFound(err) {
				p.updateParentState(key, true, false, "")
				continue
			}
			p.updateParentState(key, false, false, "检查空源父目录失败: "+err.Error())
			warnings++
			continue
		}
		if len(entries) > 0 {
			// Still non-empty: retry on a later scan, matching upstream behavior.
			continue
		}
		res, err := h.DeleteStorageDirectory(ctx, pluginsdk.DeleteStorageDirectoryRequest{
			Storage: "local", Path: parent, Recursive: false,
		})
		if err != nil {
			if isTransferNotFound(err) {
				p.updateParentState(key, true, false, "")
				continue
			}
			p.updateParentState(key, false, false, "清理空源父目录失败: "+err.Error())
			warnings++
			continue
		}
		if res == nil || !res.Deleted {
			p.updateParentState(key, false, false, "宿主未确认空源父目录删除")
			warnings++
			continue
		}
		p.updateParentState(key, true, true, "")
		removed++
	}
	return removed, warnings
}

func (p *Plugin) updateParentState(key string, checked, removed bool, warning string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.states[key]
	if !ok || st.Stage != stageMoved {
		return
	}
	st.ParentChecked = checked
	// A host-native cleanup may already have removed some ancestors before this
	// legacy retry; never downgrade that confirmed fact on a later failure.
	st.ParentRemoved = st.ParentRemoved || (checked && removed)
	st.ParentWarning = strings.TrimSpace(warning)
	st.UpdatedAt = nowText()
	p.states[key] = st
}

func emptyParentWarningCount(states []TaskState) int {
	count := 0
	for _, st := range states {
		if strings.TrimSpace(st.ParentWarning) != "" {
			count++
		}
	}
	return count
}

func storageMoveDisplayError(res *pluginsdk.StorageMoveResponse) string {
	if res == nil {
		return "宿主返回空移动结果"
	}
	if strings.TrimSpace(res.Message) != "" {
		return res.Message
	}
	return fmt.Sprintf("移动失败（错误=%d，冲突=%d）", res.ErrorCount, res.ConflictCount)
}
