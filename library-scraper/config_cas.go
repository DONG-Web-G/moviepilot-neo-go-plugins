package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	// configCASMaxAttempts 是配置乐观锁保存遇到 412 冲突时的最大尝试次数。
	configCASMaxAttempts = 3
	// configSaveTimeout 是单次配置 CAS 保存（读修订版本 + 条件写）的总预算。
	configSaveTimeout = 10 * time.Second
)

// retiredConfigKeys 是旧版本遗留、当前已不再使用的配置键。
// CAS 合并宿主现有配置时显式清理，避免 api_url/api_token 等旧凭据在宿主配置中长期残留。
var retiredConfigKeys = []string{"api_url", "api_token", "clear_api_token"}

func cloneConfigMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// mergeConfigForSave 以宿主当前持久化配置为基底叠加本次已知配置键，并清理退役键：
// 保留宿主中的未知键（不整表盲写），同时保证插件已知字段与退役键以本次保存为准。
func mergeConfigForSave(current, known map[string]any) map[string]any {
	out := cloneConfigMap(current)
	for _, k := range retiredConfigKeys {
		delete(out, k)
	}
	for k, v := range known {
		out[k] = v
	}
	return out
}

func isConfigCASConflict(err error) bool {
	if err == nil {
		return false
	}
	return pluginsdk.IsConfigConflict(err) || errors.Is(err, pluginsdk.ErrConfigConflict) ||
		pluginsdk.IsHostStatus(err, http.StatusPreconditionFailed, http.StatusConflict)
}

// saveConfigCAS 面向最新宿主，使用 ConfigGetWithRevision + ConfigSaveIfMatch（If-Match）乐观锁保存配置：
// 读取宿主当前配置与修订版本 → 合并已知字段并清理退役键 → 条件写入；412 冲突时重新读取重试（最多 3 次）。
// 绝不回退无条件 ConfigSave 整表盲写，避免冲掉并发修改或宿主侧未知键。
// host 为 nil（离线单元测试夹具）时仅返回内存配置，不做持久化。
func saveConfigCAS(ctx context.Context, host hostAPI, known map[string]any) (map[string]any, error) {
	if host == nil {
		return cloneConfigMap(known), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var lastConflictErr error
	for attempt := 0; attempt < configCASMaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cur, rev, err := host.ConfigGetWithRevision(ctx)
		if err != nil {
			return nil, err
		}
		rev = strings.TrimSpace(rev)
		if rev == "" {
			return nil, errors.New("宿主未返回配置修订版本（ETag/X-Config-Revision），拒绝无条件覆盖写入")
		}
		merged := mergeConfigForSave(cur, known)
		if _, err := host.ConfigSaveIfMatch(ctx, merged, rev); err != nil {
			if isConfigCASConflict(err) {
				lastConflictErr = err
				if attempt+1 < configCASMaxAttempts {
					timer := time.NewTimer(time.Duration(25*(1<<attempt)) * time.Millisecond)
					select {
					case <-ctx.Done():
						timer.Stop()
						return nil, ctx.Err()
					case <-timer.C:
					}
				}
				continue
			}
			return nil, err
		}
		return merged, nil
	}
	return nil, fmt.Errorf("配置保存冲突（CAS 重试 %d 次仍冲突，请稍后重试）: %w", configCASMaxAttempts, lastConflictErr)
}
