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

// saveConfigPreserving 只面向支持配置乐观锁的最新宿主（ConfigGetWithRevision +
// ConfigSaveIfMatch）：把已知配置键（known）叠加到宿主当前最新配置上再以 If-Match 保存。
//   - 宿主配置中未被 known 覆盖的扩展键原样保留，不会因整表 PUT 被冲掉；
//   - 读取失败、缺少修订版本或 If-Match 参数错误直接返回错误，绝不回退无条件 ConfigSave；
//   - 写入期间被其它路径并发修改（412/409 配置版本冲突）时重新读取最新配置重试，
//     最多 3 次，耗尽后返回冲突错误。
func saveConfigPreserving(ctx context.Context, host hostAPI, known map[string]any) error {
	if host == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var lastConflictErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur, rev, err := host.ConfigGetWithRevision(ctx)
		if err != nil {
			return err
		}
		rev = strings.TrimSpace(rev)
		if rev == "" {
			return errors.New("宿主未返回配置修订版本，拒绝执行非 CAS 覆盖保存")
		}
		merged := make(map[string]any, len(cur)+len(known))
		for k, v := range cur {
			merged[k] = v
		}
		for k, v := range known {
			merged[k] = v
		}
		_, saveErr := host.ConfigSaveIfMatch(ctx, merged, rev)
		if saveErr == nil {
			return nil
		}
		if isConfigCASConflict(saveErr) {
			lastConflictErr = saveErr
			if attempt < 2 {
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
		return saveErr
	}
	return fmt.Errorf("配置保存冲突（CAS 重试 3 次仍冲突，请稍后重试）: %w", lastConflictErr)
}

func isConfigCASConflict(err error) bool {
	if err == nil {
		return false
	}
	return pluginsdk.IsConfigConflict(err) || errors.Is(err, pluginsdk.ErrConfigConflict) ||
		pluginsdk.IsHostStatus(err, http.StatusPreconditionFailed, http.StatusConflict)
}
