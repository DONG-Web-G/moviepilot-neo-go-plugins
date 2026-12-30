package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// refresh611SimHost 按宿主最新 #611（PR #621 + ec5c187）契约模拟媒体服刷新：
//   - mode=library 且 library_id 非空 -> RefreshLibrary(原值，拒绝已编码的 % 或路径分隔符)；
//   - mode=library 且 library_id 为空 -> RefreshRoot；
//   - mode=by_path -> ScheduleRefresh。
//
// 同时记录每类实际命中的刷新次数，用于验证 MSR 不多刷全库、不把 ID 当 Name 或重复编码 library_id。
type refresh611SimHost struct {
	*fakeRefreshHost
	lister []pluginsdk.MediaServerSummary

	rootCalls    int
	libraryIDs   []string
	byPathCalls  int
	libraryErr   error
	libraryFalse bool
}

func (s *refresh611SimHost) ListMediaServers(context.Context) ([]pluginsdk.MediaServerSummary, error) {
	return append([]pluginsdk.MediaServerSummary(nil), s.lister...), nil
}

func (s *refresh611SimHost) RefreshMediaServer(_ context.Context, req pluginsdk.MediaServerRefreshRequest) (*pluginsdk.MediaServerRefreshResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, refreshCall{req: req})
	switch req.Mode {
	case pluginsdk.RefreshModeByPath:
		if req.LibraryID != "" || strings.TrimSpace(req.Path) == "" {
			return nil, errors.New("by_path 不应携带 library_id 且 path 必填")
		}
		s.byPathCalls++
	case pluginsdk.RefreshModeLibrary:
		if req.LibraryID == "" {
			s.rootCalls++
		} else {
			if strings.ContainsAny(req.LibraryID, "%/?#") {
				return nil, errors.New("非法或被二次编码的 library_id")
			}
			s.libraryIDs = append(s.libraryIDs, req.LibraryID)
		}
		if s.libraryErr != nil {
			return nil, s.libraryErr
		}
		if s.libraryFalse {
			return &pluginsdk.MediaServerRefreshResponse{Success: false, Server: req.Server, Mode: req.Mode, Message: "mock root failure"}, nil
		}
		return &pluginsdk.MediaServerRefreshResponse{Success: true, Server: req.Server, Mode: req.Mode, Message: "ok"}, nil
	default:
		return nil, errors.New("MSR 不应调用其它刷新 mode: " + req.Mode)
	}
	return &pluginsdk.MediaServerRefreshResponse{Success: true, Server: req.Server, Mode: req.Mode, Message: "ok"}, nil
}

func newRefresh611SimHost(lister []pluginsdk.MediaServerSummary) *refresh611SimHost {
	annual := make([]pluginsdk.AnnualMediaServerOverview, 0, len(lister))
	for _, item := range lister {
		annual = append(annual, pluginsdk.AnnualMediaServerOverview{Name: item.Name, Type: item.Type, Enabled: item.Enabled})
	}
	return &refresh611SimHost{
		fakeRefreshHost: newFakeRefreshHost(annual...),
		lister:          lister,
	}
}

func TestMSRRefreshContractOnFixed611Host(t *testing.T) {
	lister := []pluginsdk.MediaServerSummary{
		{ID: "id-emby-1", Name: "Emby-A", Type: "emby", Enabled: true},
		{ID: "id-jf-2", Name: "Jellyfin-B", Type: "jellyfin", Enabled: true},
		{ID: "id-plex-3", Name: "Plex-C", Type: "plex", Enabled: true},
	}
	host := newRefresh611SimHost(lister)
	p := newTestPlugin(host, Config{
		Enabled:      true,
		MediaServers: []string{"Emby-A", "Jellyfin-B", "Plex-C"},
	})
	if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	calls := host.callsSnapshot()
	// 3 个目标各 1 次刷新：Emby/Plex 各一次 by_path，Jellyfin 一次 library（空 library_id 走 RefreshRoot）。
	// 没有额外全库刷新、没有 library_id 传值、server 全部按 Name 传。
	if len(calls) != 3 || host.byPathCalls != 2 || host.rootCalls != 1 || len(host.libraryIDs) != 0 {
		t.Fatalf("刷新次数/模式契约不符: total=%d byPath=%d root=%d libIDs=%v", len(calls), host.byPathCalls, host.rootCalls, host.libraryIDs)
	}
	byServer := map[string]pluginsdk.MediaServerRefreshRequest{}
	for _, c := range calls {
		byServer[c.req.Server] = c.req
	}
	for _, name := range []string{"Emby-A", "Jellyfin-B", "Plex-C"} {
		req, ok := byServer[name]
		if !ok {
			t.Fatalf("server 必须传 Name=%s（而非 ID）: %+v", name, calls)
		}
		if req.LibraryID != "" || req.ItemID != "" {
			t.Fatalf("MSR 上游 1.3.3 语义不应携带 library_id/item_id: %+v", req)
		}
	}
	if req := byServer["Jellyfin-B"]; req.Mode != pluginsdk.RefreshModeLibrary || req.Path != "" {
		t.Fatalf("Jellyfin 应为 library 根刷新（对齐上游 refresh_root_library）: %+v", req)
	}

	// 模拟 Jellyfin RefreshRoot 失败（err != nil 与 Success:false 两种宿主返回）：只记失败，不追加全库重刷。
	host.libraryErr = errors.New("500 媒体服务器 Jellyfin-B 刷新根库失败")
	for _, falseMode := range []bool{false, true} {
		if falseMode {
			host.libraryErr = nil
			host.libraryFalse = true
		}
		beforeCalls := len(host.callsSnapshot())
		beforeRoot := host.rootCalls
		if err := p.OnEvent(context.Background(), transferEvent(basePayload())); err != nil {
			t.Fatalf("second OnEvent: %v", err)
		}
		if host.rootCalls-beforeRoot != 1 {
			t.Fatalf("Jellyfin 根刷新失败不应重试或多刷全库: root delta=%d", host.rootCalls-beforeRoot)
		}
		afterCalls := host.callsSnapshot()
		if len(afterCalls)-beforeCalls != 3 {
			t.Fatalf("部分失败时其余服务器仍各刷新一次且不重复: delta=%d", len(afterCalls)-beforeCalls)
		}
	}
}
