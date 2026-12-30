package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// isStoragePathGone 判断 storage.list / storage.delete-dir 的错误是否明确表示目录已不存在。
// 宿主 storage/list 把 EvalSymlinks 的所有失败都包装为 403“目标路径不存在或不可访问”，
// 因此不能仅凭“不存在”或“403”字样判断；只有 HTTP 404 或底层明确的缺失错误才算目录消失，
// 权限不足、符号链接循环等其它错误必须保留告警并继续重试。
func isStoragePathGone(err error) bool {
	if err == nil {
		return false
	}
	if pluginsdk.IsHostStatus(err, http.StatusNotFound) {
		return true
	}
	text := strings.ToLower(err.Error())
	for _, blocked := range []string{
		"permission denied", "operation not permitted",
		"too many levels of symbolic links", "invalid argument",
	} {
		if strings.Contains(text, blocked) {
			return false
		}
	}
	for _, missing := range []string{
		"no such file or directory", "no such file", "not exist", "not found",
		"cannot find the file", "cannot find path",
	} {
		if strings.Contains(text, missing) {
			return true
		}
	}
	return false
}

// isStoragePolicyBlocked 判断错误是否为宿主存储删除/列举的确定性安全策略拒绝（HTTP 403 policy）。
// 与 #610 对齐：目标等于允许根、目标本身是符号链接、越出白名单严格子路径均返回 403 policy
// （HeaderHostRejectReason=policy，SDK 映射为 ErrPolicyBlocked）；这类错误除非用户改动宿主目录配置
// 否则每次重试结果完全相同，不应按“目录暂不可访问”每分钟无限重试。普通 permission denied（无策略头）
// 仍保留原有可重试告警语义，兼容权限临时调整场景。
func isStoragePolicyBlocked(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pluginsdk.ErrPolicyBlocked) {
		return true
	}
	if pluginsdk.IsHostStatus(err, http.StatusForbidden) {
		text := strings.ToLower(err.Error())
		for _, marker := range []string{
			"禁止通过符号链接执行删除", "禁止删除已授权根目录本身",
			"不在已授权", "严格子路径", "宿主未配置允许删除",
			"宿主安全策略拒绝", "errstoragepolicydenied",
		} {
			if strings.Contains(text, marker) {
				return true
			}
		}
		return false
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{
		"禁止通过符号链接执行删除", "禁止删除已授权根目录本身",
		"目标路径不在宿主已授权本地根目录范围之内", "不在已授权下载/媒体/转移根目录的严格子路径范围内",
		"宿主未配置允许删除的本地下载/媒体/转移根目录", "errstoragepolicydenied",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// isStorageDirNonEmpty 识别宿主非递归删除空目录时的“目录非空”400 响应。
// storage/list 会过滤符号链接与敏感路径条目，因此插件看到 0 个条目不代表磁盘目录一定为空；
// 宿主 os.ReadDir 复核返回 400 非空时，保留后续轮次重试（上游语义），但不得计为每轮告警刷屏。
func isStorageDirNonEmpty(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	if !pluginsdk.IsHostStatus(err, http.StatusBadRequest) &&
		!strings.Contains(text, "400") {
		return false
	}
	return strings.Contains(text, "非空") || strings.Contains(text, "directory not empty") ||
		strings.Contains(text, "enotempty") ||
		(strings.Contains(text, "recursive=true") && strings.Contains(text, "confirm_token"))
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
		if ctx.Err() != nil {
			break
		}
		if st.Stage != stageMoved || st.ParentChecked ||
			st.Cleanup == "superseded" || st.Cleanup == "review" {
			continue
		}
		source := cleanupSafePath(st.SourcePath)
		save := cleanupSafePath(st.SavePath)
		if source == "" || save == "" {
			continue
		}
		root := cleanupSafePath(st.SourceRoot)
		seedRoot := root
		if seedRoot == "" {
			// 旧状态缺少 SourceRoot 时才回退当前目录配置。状态里已保存的
			// SourceRoot 不依赖当前 dir_pairs，删除映射行后仍可回收历史空目录。
			var pair *DirPair
			for i := range dirs {
				candidate := dirs[i]
				if !pathWithinPortable(save, candidate.SeedRoot) {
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
			if pair != nil {
				seedRoot = cleanupSafePath(pair.SeedRoot)
			}
		}
		if seedRoot == "" || !pathWithinPortable(save, seedRoot) ||
			!pathWithinPortable(source, seedRoot) || !pathWithinPortable(source, save) {
			continue
		}
		parent := cleanupSafePath(path.Dir(source))
		if parent == "" || pathEqualPortable(parent, seedRoot) || pathEqualPortable(parent, save) ||
			!pathWithinPortable(parent, seedRoot) || !pathWithinPortable(parent, save) {
			continue
		}
		// 绝不删除任何其它映射行的保种根目录（嵌套保种根场景下 parent 可能命中其它行 SeedRoot）。
		isOtherSeedRoot := false
		for _, pair := range dirs {
			if pr := cleanupSafePath(pair.SeedRoot); pr != "" && pathEqualPortable(parent, pr) {
				isOtherSeedRoot = true
				break
			}
		}
		if isOtherSeedRoot {
			p.stopParentRetryWithNote(key, "")
			continue
		}
		entries, err := h.ListStorageFiles(ctx, "local", parent)
		if err != nil {
			if isStoragePathGone(err) {
				p.updateParentState(key, true, false, "")
				continue
			}
			if isStoragePolicyBlocked(err) {
				p.stopParentRetryWithNote(key, "宿主策略拒绝读取该空源父目录（白名单边界/符号链接），已停止自动重试")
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
			if isStoragePathGone(err) {
				p.updateParentState(key, true, false, "")
				continue
			}
			if isStoragePolicyBlocked(err) {
				p.stopParentRetryWithNote(key, "宿主策略拒绝删除该空源父目录（符号链接/根目录边界），已停止自动重试")
				continue
			}
			if isStorageDirNonEmpty(err) {
				// 目录实际非空（含 storage/list 过滤掉的符号链接项）：后续轮次仍可重试，但不刷告警。
				p.updateParentState(key, false, false, "")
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

// stopParentRetryWithNote 收敛一个不会再因重试而改变的父目录清理状态（如宿主确定性 403 策略拒绝）。
// 保留 ParentRemoved 已确认事实，用固定说明覆盖旧动态错误文本，保证后续轮次不再访问宿主接口或累加告警。
func (p *Plugin) stopParentRetryWithNote(key, note string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.states[key]
	if !ok || st.Stage != stageMoved || st.ParentChecked {
		return
	}
	st.ParentChecked = true
	st.ParentWarning = strings.TrimSpace(note)
	st.UpdatedAt = nowText()
	p.states[key] = st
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
	prevWarning := strings.TrimSpace(st.ParentWarning)
	newWarning := strings.TrimSpace(warning)
	switch {
	case newWarning != "":
		if prevWarning != "" && prevWarning != newWarning && !strings.Contains(prevWarning, newWarning) {
			combined := prevWarning + "；" + newWarning
			if len([]rune(combined)) > 600 {
				combined = newWarning
			}
			st.ParentWarning = combined
		} else {
			st.ParentWarning = newWarning
		}
	case checked && removed:
		// Only a confirmed successful deletion resolves and clears prior warnings.
		st.ParentWarning = ""
	default:
		// A directory that is already gone confirms there is nothing left to retry,
		// but must not erase an earlier host warning (e.g. failure on a higher ancestor).
		st.ParentWarning = prevWarning
	}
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
