package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
)

// expandSingleTorrentHash 与 SDK expandSingleHashCandidates 及宿主 TorrentHashCandidates 规则一致：
// 小写去空白、过滤空串/"all"/复合哨兵，并在 64 位 v2 hash 时附加前 40 位截断形式。
func expandSingleTorrentHash(raw string) []string {
	nh := strings.ToLower(strings.TrimSpace(raw))
	if nh == "" || nh == "all" || strings.Contains(nh, "|") {
		return nil
	}
	if len(nh) == 64 && validTorrentHash(nh) {
		return []string{nh, nh[:40]}
	}
	return []string{nh}
}

// torrentHashCandidates 汇总种子的全部规范化身份 hash（主 hash + infohash_v1/v2 备选 + 64->40 截断）。
func torrentHashCandidates(tr downloader.Torrent) []string {
	raws := make([]string, 0, len(tr.AltHashes)+1)
	raws = append(raws, tr.Hash)
	raws = append(raws, tr.AltHashes...)
	seen := make(map[string]struct{}, 4)
	out := make([]string, 0, 4)
	for _, raw := range raws {
		for _, cand := range expandSingleTorrentHash(raw) {
			if _, ok := seen[cand]; ok {
				continue
			}
			seen[cand] = struct{}{}
			out = append(out, cand)
		}
	}
	return out
}

// snapshotAltHashes 从宿主快照行提取 infohash_v1/infohash_v2 备选身份，用于 BEP-52 Hybrid 跨下载器预检。
func snapshotAltHashes(m map[string]any) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, k := range []string{"infohash_v1", "infohash_v2"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.ToLower(strings.TrimSpace(s)))
		}
	}
	return out
}

// diffConfigMaps 计算 after 相对 before 实际变更的键值对，避免整表覆盖并发写入的其它配置字段。
func diffConfigMaps(before, after map[string]any) map[string]any {
	patch := make(map[string]any)
	for k, v := range after {
		bv, ok := before[k]
		if !ok || !reflect.DeepEqual(bv, v) {
			patch[k] = v
		}
	}
	return patch
}

// persistConfigPatch 使用宿主配置 CAS（ConfigGetWithRevision + ConfigSaveIfMatch）做增量补丁合并：
// 只把本次实际修改的 patch 覆盖到宿主最新配置上，既保留宿主侧未在插件 configMap 中声明的未知键，
// 也避免用旧快照整表覆盖其它入口刚写入的配置；412 冲突最多重新读取合并重试 4 次。
// 仅面向支持配置 CAS 的宿主（min_core_version 1.0.19+）：不再回退无条件整表 ConfigSave，
// GET 失败、缺失 revision 或 If-Match 非法（400）均直接报错，由调用方保持原内存配置不变。
func persistConfigPatch(ctx context.Context, host *pluginsdk.HostClient, patch map[string]any, _ map[string]any) error {
	if host == nil || len(patch) == 0 {
		return nil
	}
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	baseCtx = context.WithoutCancel(baseCtx)
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		getCtx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		cur, rev, err := host.ConfigGetWithRevision(getCtx)
		cancel()
		if err != nil {
			return err
		}
		rev = strings.TrimSpace(rev)
		if rev == "" {
			return errors.New("宿主配置接口未返回修订版本号，拒绝执行非 CAS 覆盖保存")
		}
		if cur == nil {
			cur = map[string]any{}
		}
		merged := make(map[string]any, len(cur)+len(patch))
		for k, v := range cur {
			merged[k] = v
		}
		for k, v := range patch {
			merged[k] = v
		}
		saveCtx, saveCancel := context.WithTimeout(baseCtx, 15*time.Second)
		_, saveErr := host.ConfigSaveIfMatch(saveCtx, merged, rev)
		saveCancel()
		if saveErr == nil {
			return nil
		}
		lastErr = saveErr
		if errors.Is(saveErr, pluginsdk.ErrConfigConflict) {
			continue
		}
		return saveErr
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("%w", pluginsdk.ErrConfigConflict)
}
