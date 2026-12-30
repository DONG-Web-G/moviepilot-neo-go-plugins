package main

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// configCASHost 是 issue502 配置乐观锁接口（*pluginsdk.HostClient 天然实现）。
// 通过可选接口断言使用，避免迫使旧宿主适配层或测试 fake 实现额外方法。
type configCASHost interface {
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)
}

// configGetOnlyHost 是仅支持读取宿主当前配置的接口。
type configGetOnlyHost interface {
	ConfigGet(ctx context.Context) (map[string]any, error)
}

func cloneConfigMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func isConfigCASUnsupported(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, pluginsdk.ErrUnsupportedCapability) ||
		pluginsdk.IsHostStatus(err, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented)
}

// saveConfigPreserving 保存已知配置键并保留宿主配置中未由插件 ToMap 列出的扩展键。
// 优先使用 ConfigGetWithRevision + ConfigSaveIfMatch（If-Match）做最多 3 次 CAS 重试，
// 避免整表覆盖冲掉并发写入或宿主扩展键；旧宿主/mock 不支持 CAS 时回退到合并后 ConfigSave。
func saveConfigPreserving(ctx context.Context, host hostAPI, known map[string]any) error {
	if host == nil {
		return nil
	}
	overlay := func(base map[string]any) map[string]any {
		out := cloneConfigMap(base)
		for k, v := range known {
			out[k] = v
		}
		return out
	}

	var lastReadBase map[string]any
	if cas, ok := host.(configCASHost); ok {
		for attempt := 0; attempt < 3; attempt++ {
			cur, rev, err := cas.ConfigGetWithRevision(ctx)
			if err == nil && cur != nil {
				lastReadBase = cur
			}
			if err != nil || strings.TrimSpace(rev) == "" {
				// 宿主未返回修订版本或读取失败时回退原有保存路径。
				break
			}
			_, serr := cas.ConfigSaveIfMatch(ctx, overlay(cur), rev)
			if serr == nil {
				return nil
			}
			if pluginsdk.IsConfigConflict(serr) || errors.Is(serr, pluginsdk.ErrConfigConflict) || pluginsdk.IsHostStatus(serr, http.StatusPreconditionFailed) {
				continue
			}
			if isConfigCASUnsupported(serr) {
				break
			}
			return serr
		}
	}

	base := map[string]any{}
	if lastReadBase != nil {
		base = lastReadBase
	} else if getter, ok := host.(configGetOnlyHost); ok {
		if cur, err := getter.ConfigGet(ctx); err == nil && cur != nil {
			base = cur
		}
	}
	return host.ConfigSave(ctx, overlay(base))
}
