package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	eventLocateTimeout     = 2 * time.Minute
	eventLocateCallTimeout = 30 * time.Second
	eventLocateWorkers     = 2
)

// locateEventTargetLibraries 通过宿主 media/exists 的库定位字段，将事件中的受影响媒体映射到
// 已选媒体服务器/已选媒体库范围内的去重目标集合。
// 最新宿主原生返回 locations 库定位字段；单条失败只记录并跳过失败条目，未命中库时由调用方跳过本次事件刷新（不回退全量刷新）。
func (p *Plugin) locateEventTargetLibraries(ctx context.Context, cfg Config, items []eventMediaTarget) (map[string]map[string]bool, error) {
	api := p.hostAPI()
	if api == nil {
		return nil, errors.New("宿主尚未就绪")
	}
	selected := map[string]bool{}
	for _, id := range cfg.SelectedServers {
		if id = strings.TrimSpace(id); id != "" {
			selected[id] = true
		}
	}
	if len(selected) == 0 || len(items) == 0 {
		return nil, nil
	}
	selectedTargets, err := cfg.SelectedTargets()
	if err != nil {
		return nil, err
	}
	if len(items) > maxEventMediaTargets {
		items = items[:maxEventMediaTargets]
	}
	locateCtx, cancel := context.WithTimeout(ctx, eventLocateTimeout)
	defer cancel()

	jobs := make(chan eventMediaTarget, len(items))
	for _, item := range items {
		jobs <- item
	}
	close(jobs)

	type outcome struct {
		resp *pluginsdk.MediaExistsResponse
		err  error
	}
	results := make(chan outcome, len(items))
	workers := eventLocateWorkers
	if workers > len(items) {
		workers = len(items)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				callCtx, callCancel := context.WithTimeout(locateCtx, eventLocateCallTimeout)
				resp, callErr := api.CheckMediaExists(callCtx, mediaExistsRequestForTarget(item))
				callCancel()
				results <- outcome{resp: resp, err: callErr}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	located := map[string]map[string]bool{}
	failed := 0
	queryFailed := 0
	firstErr := ""
	for out := range results {
		if out.err != nil {
			failed++
			if firstErr == "" {
				firstErr = out.err.Error()
			}
			continue
		}
		if out.resp != nil && out.resp.QueryFailed {
			queryFailed++
		}
		mergeEventLocations(located, out.resp, selected, selectedTargets)
	}
	pluginsdk.LogInfo(logTag+"事件受影响媒体库定位完成", map[string]any{
		"media_items": len(items), "failed": failed, "query_failed": queryFailed,
		"target_servers": len(located), "target_libraries": countTargetLibraries(located),
	})
	if failed > 0 {
		pluginsdk.LogWarn(logTag+"事件媒体库定位查询失败，已跳过失败条目", map[string]any{
			"failed": failed, "error": firstErr,
		})
	}
	if queryFailed > 0 {
		pluginsdk.LogWarn(logTag+"媒体库实时查询部分失败，相关媒体按未定位处理", map[string]any{
			"query_failed": queryFailed,
		})
	}
	return located, nil
}

func mediaExistsRequestForTarget(target eventMediaTarget) pluginsdk.MediaExistsRequest {
	mediaType := strings.TrimSpace(target.MediaType)
	req := pluginsdk.MediaExistsRequest{
		Title:       strings.TrimSpace(target.Title),
		Year:        strings.TrimSpace(target.Year),
		TMDBID:      target.TMDBID,
		IMDBID:      strings.TrimSpace(target.IMDBID),
		MediaSource: strings.TrimSpace(target.MediaSource),
		MediaID:     strings.TrimSpace(target.MediaID),
	}
	if mediaType != "" {
		// type 为宿主主字段，media_type 为 SDK 同义字段，保持一致。
		req.Type = mediaType
		req.MediaType = mediaType
	}
	return req
}

// mergeEventLocations 将 media/exists 的 locations（及顶层便捷字段）合并进目标集合：
// 仅保留已选媒体服务器；配置了 library_targets 时再与所选媒体库求交。
func mergeEventLocations(out map[string]map[string]bool, resp *pluginsdk.MediaExistsResponse, selected map[string]bool, selectedTargets map[string]map[string]bool) {
	if resp == nil || out == nil {
		return
	}
	add := func(serverID string, libraryIDs []string) {
		sid := strings.TrimSpace(serverID)
		if sid == "" || !selected[sid] {
			return
		}
		var allowed map[string]bool
		if len(selectedTargets) > 0 {
			allowed = selectedTargets[sid]
			if len(allowed) == 0 {
				return
			}
		}
		for _, raw := range libraryIDs {
			lid := strings.TrimSpace(raw)
			if lid == "" {
				continue
			}
			if allowed != nil && !allowed[lid] {
				continue
			}
			set := out[sid]
			if set == nil {
				set = map[string]bool{}
				out[sid] = set
			}
			set[lid] = true
		}
	}
	locs := resp.Locations
	if len(locs) == 0 && strings.TrimSpace(resp.ServerID) != "" && len(resp.LibraryIDs) > 0 {
		add(resp.ServerID, resp.LibraryIDs)
	}
	for _, loc := range locs {
		add(loc.ServerID, loc.LibraryIDs)
	}
}

func countTargetLibraries(targets map[string]map[string]bool) int {
	total := 0
	for _, libs := range targets {
		total += len(libs)
	}
	return total
}
