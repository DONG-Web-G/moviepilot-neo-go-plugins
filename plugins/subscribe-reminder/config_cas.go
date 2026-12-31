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

// configCASHost 是宿主配置乐观锁接口（最新宿主 *pluginsdk.HostClient 原生实现）。
type configCASHost interface {
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)
}

func cloneConfigMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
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

// saveConfigPreserving 只面向最新宿主（v1.0.19+）：强制使用 ConfigGetWithRevision +
// ConfigSaveIfMatch（If-Match）乐观锁保存已知配置键并保留宿主配置中的未知键。
// 冲突最多重试 3 次；冲突耗尽、ETag 缺失或读取失败时直接返回错误，绝不回退无条件
// ConfigSave 整表盲写覆盖并发修改或冲掉未知键。
func saveConfigPreserving(ctx context.Context, host hostAPI, known map[string]any) error {
	if host == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cas, ok := host.(configCASHost)
	if !ok {
		return errors.New("宿主配置桥不支持乐观锁接口 ConfigGetWithRevision/ConfigSaveIfMatch")
	}
	overlay := func(base map[string]any) map[string]any {
		out := cloneConfigMap(base)
		for k, v := range known {
			out[k] = v
		}
		return out
	}

	var lastConflictErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur, rev, err := cas.ConfigGetWithRevision(ctx)
		if err != nil {
			// 读取失败（网络/权限/5xx）：不盲写整表覆盖宿主现有配置。
			return err
		}
		if strings.TrimSpace(rev) == "" {
			return errors.New("宿主未返回配置修订版本 ETag，无法执行乐观锁保存")
		}
		_, serr := cas.ConfigSaveIfMatch(ctx, overlay(cur), rev)
		if serr == nil {
			return nil
		}
		if isConfigCASConflict(serr) {
			lastConflictErr = serr
			if attempt+1 < 3 {
				// 短退避让并发写方先完成，避免三次立即连发全部撞同一修订号。
				delay := time.Duration(25*(1<<attempt)) * time.Millisecond
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
			continue
		}
		return serr
	}
	return fmt.Errorf("配置保存冲突（CAS 重试 3 次仍冲突，请稍后重试）: %w", lastConflictErr)
}
