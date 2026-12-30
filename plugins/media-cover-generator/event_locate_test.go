package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func emptyExistsResponse() *pluginsdk.MediaExistsResponse {
	return &pluginsdk.MediaExistsResponse{
		Exists:     false,
		LibraryIDs: []string{},
		Locations:  []pluginsdk.MediaExistsLocation{},
	}
}

func locateResponse(serverID string, libraryIDs ...string) *pluginsdk.MediaExistsResponse {
	libs := append([]string(nil), libraryIDs...)
	return &pluginsdk.MediaExistsResponse{
		Exists:     true,
		ServerID:   serverID,
		LibraryIDs: libs,
		Locations:  []pluginsdk.MediaExistsLocation{{ServerID: serverID, LibraryIDs: append([]string(nil), libs...)}},
	}
}

// setupEventTargetFixture 构造 2 台启用 Emby/Jellyfin、各 2 个媒体库（电影/剧集）的事件定位假宿主。
func setupEventTargetFixture(t *testing.T, cfg map[string]any, features []string) (*fakeHost, *Plugin) {
	t.Helper()
	host := newFakeHost()
	host.servers = fixtureServers()
	host.libraries["s1"] = libraryFixture("s1")
	host.libraries["s2"] = libraryFixture("s2")
	type libItem struct{ server, library, item string }
	libs := []libItem{
		{"s1", "s1-movies", "s1-m1"},
		{"s1", "s1-tv", "s1-t1"},
		{"s2", "s2-movies", "s2-m1"},
		{"s2", "s2-tv", "s2-t1"},
	}
	byKey := map[string][]pluginsdk.MediaServerLibraryItem{}
	for _, l := range libs {
		byKey[l.server+"|"+l.library] = append(byKey[l.server+"|"+l.library], pluginsdk.MediaServerLibraryItem{
			ID: l.item, Name: l.item, HasPrimary: true, PrimaryTag: "ptag-" + l.item,
		})
		host.images[imageKey(l.server, l.item, "Primary")] = testJPEG(t, testColorYellow, 64, 64)
	}
	for key, items := range byKey {
		lib := strings.SplitN(key, "|", 2)[1]
		host.items[key] = &pluginsdk.MediaServerLibraryItemsResponse{
			LibraryID: lib, Total: len(items), SortBy: "Random", Items: items,
		}
	}
	base := map[string]any{
		"selected_servers": []any{"s1", "s2"},
		"cover_style_base": styleSingle,
		"resolution":       "custom", "custom_width": 160, "custom_height": 90,
		"source_limit": 1, "jpeg_quality": 70,
		"zh_font_size": 30, "en_font_size": 20,
		"background_grain": 0, "blur_radius": 4,
		"clean_images": true, "skip_unchanged": true, "max_libraries": 10,
		"trigger_event": "organizer.completed", "delay": 0,
		"title_config": "电影=电影|MOVIES",
	}
	for k, v := range cfg {
		base[k] = v
	}
	p := initTestPluginWithFeatures(t, host, base, features)
	return host, p
}

func eventWindowState(p *Plugin) (timer bool, keys, items int, fullRefresh bool) {
	p.eventMu.Lock()
	defer p.eventMu.Unlock()
	return p.eventTimer != nil, len(p.eventKeys), len(p.eventItems), p.eventFullRefresh
}

func waitForCondition(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForUploads(t *testing.T, host *fakeHost, n int, timeout time.Duration) []uploadCall {
	t.Helper()
	waitForCondition(t, timeout, fmt.Sprintf("%d uploads", n), func() bool { return len(host.uploads()) >= n })
	return host.uploads()
}

func uploadSet(uploads []uploadCall) map[string]bool {
	out := map[string]bool{}
	for _, u := range uploads {
		out[u.server+"/"+u.library] = true
	}
	return out
}

func TestEventTargetsFromPayload(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		want    []eventMediaTarget
	}{
		{
			name: "transfer movie identity",
			payload: map[string]any{
				"transfer_id": float64(1), "media_source": "tmdb", "media_id": "100", "tmdb_id": float64(100),
				"title": "电影A", "year": "2024", "media_type": "电影", "success": true,
			},
			want: []eventMediaTarget{{MediaSource: "tmdb", MediaID: "100", TMDBID: 100, Title: "电影A", Year: "2024", MediaType: "电影"}},
		},
		{
			name: "transfer tv infers media type from season",
			payload: map[string]any{
				"title": "剧集B", "year": "2023", "season": float64(1), "episode": float64(2),
			},
			want: []eventMediaTarget{{Title: "剧集B", Year: "2023", MediaType: "电视剧"}},
		},
		{
			name: "scraped items plus top-level dedupe",
			payload: map[string]any{
				"items": []any{
					map[string]any{"media_source": "tmdb", "media_id": "100", "tmdb_id": float64(100), "title": "电影A", "year": "2024", "media_type": "电影"},
					map[string]any{"media_source": "douban", "media_id": "200", "title": "剧集C", "year": "2022", "media_type": "电视剧"},
				},
				"media_source": "tmdb", "media_id": "100", "tmdb_id": float64(100),
				"title": "电影A", "year": "2024", "media_type": "电影", "generated_files": []any{"poster.jpg"},
			},
			want: []eventMediaTarget{
				{MediaSource: "tmdb", MediaID: "100", TMDBID: 100, Title: "电影A", Year: "2024", MediaType: "电影"},
				{MediaSource: "douban", MediaID: "200", Title: "剧集C", Year: "2022", MediaType: "电视剧"},
			},
		},
		{
			name: "scraped items typed slice",
			payload: map[string]any{
				"items": []pluginsdk.MediaScrapedItem{{MediaSource: "tmdb", MediaID: "7", Title: "T", Year: "2020", MediaType: "电影"}},
			},
			want: []eventMediaTarget{{MediaSource: "tmdb", MediaID: "7", Title: "T", Year: "2020", MediaType: "电影"}},
		},
		{
			name:    "path fallback for tv episode",
			payload: map[string]any{"dest_path": `D:\media\Show Name (2021)\Season 02\Show.Name.S02E03.1080p.mkv`},
			want:    []eventMediaTarget{{Title: "Show Name", Year: "2021", MediaType: "电视剧"}},
		},
		{
			name:    "path fallback for movie",
			payload: map[string]any{"dest_path": "/media/Movie (2024)/Movie.2024.mkv"},
			want:    []eventMediaTarget{{Title: "Movie", Year: "2024"}},
		},
		{
			name: "same identity different titles dedupe",
			payload: map[string]any{
				"items": []any{
					map[string]any{"media_source": "tmdb", "media_id": "100", "title": "标题一"},
					map[string]any{"media_source": "tmdb", "media_id": "100", "title": "标题二"},
				},
			},
			want: []eventMediaTarget{{MediaSource: "tmdb", MediaID: "100", Title: "标题一"}},
		},
		{
			name:    "no identity",
			payload: map[string]any{"transfer_id": float64(3), "success": true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := eventTargetsFromPayload(tc.payload)
			if len(tc.want) == 0 {
				if len(got) != 0 {
					t.Fatalf("got %#v, want none", got)
				}
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestGeneratedFileCount(t *testing.T) {
	cases := []struct {
		name    string
		raw     any
		want    int
		present bool
	}{
		{"nil", nil, 0, false},
		{"zero", float64(0), 0, true},
		{"positive", float64(2), 2, true},
		{"numeric string", "3", 3, true},
		{"bad string", "abc", 0, true},
		{"empty list", []string{}, 0, true},
		{"string list", []string{"tvshow.nfo", "poster.jpg"}, 2, true},
		{"any list", []any{"poster.jpg"}, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, present := generatedFileCount(tc.raw)
			if got != tc.want || present != tc.present {
				t.Fatalf("generatedFileCount(%#v) = (%d,%v), want (%d,%v)", tc.raw, got, present, tc.want, tc.present)
			}
		})
	}
}

func TestOnEventGeneratedFilePolicy(t *testing.T) {
	baseCfg := map[string]any{
		"trigger_event": "metadata.scrape.completed", "selected_servers": []any{"s1"}, "delay": 3600,
	}
	identity := map[string]any{
		"media_source": "tmdb", "media_id": "100", "title": "电影A", "year": "2024", "media_type": "电影",
	}
	withFiles := func(extra map[string]any) map[string]any {
		out := map[string]any{"generated_files": []any{"poster.jpg"}}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	identityWithEmptyFiles := map[string]any{"generated_files": []any{}}
	for k, v := range identity {
		identityWithEmptyFiles[k] = v
	}
	cases := []struct {
		name      string
		features  []string
		payload   map[string]any
		wantTimer bool
		wantKeys  int
		wantItems int
		wantFull  bool
	}{
		{"new host missing generated_files skips", testEventFeatures(), identity, false, 0, 0, false},
		{"new host empty generated_files skips", testEventFeatures(), identityWithEmptyFiles, false, 0, 0, false},
		{"new host files and identity targets", testEventFeatures(), withFiles(identity), true, 1, 1, false},
		{"new host files without identity falls back", testEventFeatures(), map[string]any{"generated_files": []any{"poster.jpg"}}, true, 1, 0, true},
		{"legacy host missing generated_files schedules", testFeatures(), identity, true, 1, 0, false},
		{"legacy host zero generated_files skips", testFeatures(), map[string]any{"generated_files": float64(0), "title": "x"}, false, 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, p := setupEventTargetFixture(t, baseCfg, tc.features)
			if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: tc.payload}); err != nil {
				t.Fatalf("OnEvent: %v", err)
			}
			timer, keys, items, full := eventWindowState(p)
			if timer != tc.wantTimer || keys != tc.wantKeys || items != tc.wantItems || full != tc.wantFull {
				t.Fatalf("window state: timer=%v keys=%d items=%d full=%v, want timer=%v keys=%d items=%d full=%v",
					timer, keys, items, full, tc.wantTimer, tc.wantKeys, tc.wantItems, tc.wantFull)
			}
			if len(host.existsRequests()) != 0 {
				t.Fatalf("delayed event must not locate before timer fires")
			}
		})
	}
}

func TestOnEventCollectsTargetsAndDedupes(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 3600, "selected_servers": []any{"s1"},
	}, testEventFeatures())
	ev1 := pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"transfer_id": float64(1), "media_source": "tmdb", "media_id": "100", "tmdb_id": float64(100),
			"title": "电影A", "year": "2024", "media_type": "电影", "success": true,
		},
	}
	ev2 := pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"transfer_id": float64(2), "media_source": "tmdb", "media_id": "100", "tmdb_id": float64(100),
			"title": "电影A", "year": "2024", "media_type": "电影", "success": true,
		},
	}
	ev3 := pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: map[string]any{"transfer_id": float64(3), "title": "电影B", "year": "2023", "media_type": "电影", "success": true},
	}
	evNoIdentity := pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: map[string]any{"transfer_id": float64(4), "success": true},
	}
	for _, ev := range []pluginsdk.PluginEvent{ev1, ev1, ev2, ev3, evNoIdentity} {
		if err := p.OnEvent(context.Background(), ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	timer, keys, items, full := eventWindowState(p)
	if !timer || keys != 4 || items != 2 || !full {
		t.Fatalf("window state: timer=%v keys=%d items=%d full=%v, want timer=true keys=4 items=2 full=true", timer, keys, items, full)
	}
	if len(host.existsRequests()) != 0 {
		t.Fatalf("delayed events must not call media/exists before timer fires")
	}
	p.Stop(context.Background())
	timer, keys, items, full = eventWindowState(p)
	if timer || keys != 0 || items != 0 || full {
		t.Fatalf("Stop must clear event window: timer=%v keys=%d items=%d full=%v", timer, keys, items, full)
	}

	host2, p2 := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "metadata.scrape.completed", "delay": 3600, "selected_servers": []any{"s1"},
	}, testEventFeatures())
	payload := map[string]any{
		"generated_files": []string{"poster.jpg"},
		"items": []any{
			map[string]any{"media_source": "tmdb", "media_id": "100", "title": "电影A", "year": "2024", "media_type": "电影"},
			map[string]any{"media_source": "douban", "media_id": "200", "title": "剧集C", "year": "2022", "media_type": "电视剧"},
		},
		"media_source": "tmdb", "media_id": "100", "title": "电影A", "year": "2024", "media_type": "电影",
	}
	if err := p2.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: payload}); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	timer, keys, items, full = eventWindowState(p2)
	if !timer || keys != 1 || items != 2 || full {
		t.Fatalf("scrape window state: timer=%v keys=%d items=%d full=%v, want timer=true keys=1 items=2 full=false", timer, keys, items, full)
	}
	if len(host2.existsRequests()) != 0 {
		t.Fatalf("delayed scrape must not call media/exists before timer fires")
	}
}

func TestEventLocateOnlyAffectedLibraries(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 0, "selected_servers": []any{"s1", "s2"},
	}, testEventFeatures())
	host.existsFn = func(req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error) {
		if req.Title == "受影响电影A" {
			return locateResponse("s1", "s1-movies"), nil
		}
		return emptyExistsResponse(), nil
	}
	ev := pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"transfer_id": float64(1), "media_source": "tmdb", "media_id": "100", "tmdb_id": float64(100),
			"title": "受影响电影A", "year": "2024", "media_type": "电影", "success": true,
		},
	}
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitForUploads(t, host, 1, 30*time.Second)
	time.Sleep(250 * time.Millisecond)
	uploads := host.uploads()
	if len(uploads) != 1 || uploads[0].server != "s1" || uploads[0].library != "s1-movies" {
		t.Fatalf("unexpected uploads: %+v", uploads)
	}
	reqs := host.existsRequests()
	if len(reqs) != 1 {
		t.Fatalf("media/exists calls=%d, want 1", len(reqs))
	}
	got := reqs[0]
	if got.Type != "电影" || got.MediaType != "电影" || got.MediaSource != "tmdb" || got.MediaID != "100" ||
		got.Title != "受影响电影A" || got.Year != "2024" || got.TMDBID != 100 {
		t.Fatalf("unexpected media/exists request: %+v", got)
	}
	if rec, ok := p.state.Get("s1", "s1-movies"); !ok || rec.Status != "updated" {
		t.Fatalf("target library state: %+v ok=%v", rec, ok)
	}
	for _, pair := range [][2]string{{"s1", "s1-tv"}, {"s2", "s2-movies"}, {"s2", "s2-tv"}} {
		if rec, ok := p.state.Get(pair[0], pair[1]); ok {
			t.Fatalf("unaffected library %s/%s was refreshed: %+v", pair[0], pair[1], rec)
		}
	}
}

func TestEventTargetOverflowFallsBackToFullRefresh(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "metadata.scrape.completed", "delay": 3600, "selected_servers": []any{"s1"},
	}, testEventFeatures())
	items := make([]any, 0, maxEventMediaTargets+1)
	for i := 0; i < maxEventMediaTargets+1; i++ {
		items = append(items, map[string]any{
			"media_source": "tmdb", "media_id": strconv.Itoa(1000 + i), "title": fmt.Sprintf("媒体%d", i), "media_type": "电影",
		})
	}
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type:    pluginsdk.EventMediaScraped,
		Payload: map[string]any{"generated_files": []any{"poster.jpg"}, "items": items},
	}); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	timer, keys, gotItems, full := eventWindowState(p)
	if !timer || keys != 1 || gotItems != maxEventMediaTargets || !full {
		t.Fatalf("overflow window state: timer=%v keys=%d items=%d full=%v, want timer=true keys=1 items=%d full=true",
			timer, keys, gotItems, full, maxEventMediaTargets)
	}
	if len(host.existsRequests()) != 0 {
		t.Fatalf("overflow fallback must not call media/exists before timer fires")
	}
}

func TestEventLocateRespectsSelectedServersAndTargets(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 0,
		"selected_servers": []any{"s1", "s2"},
		"library_targets":  []any{`["s1","s1-movies"]`, `["s2","s2-tv"]`},
	}, testEventFeatures())
	host.existsFn = func(req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error) {
		return &pluginsdk.MediaExistsResponse{
			Exists:     true,
			ServerID:   "s1",
			LibraryIDs: []string{"s1-movies", "s1-tv"},
			Locations: []pluginsdk.MediaExistsLocation{
				{ServerID: "s1", LibraryIDs: []string{"s1-movies", "s1-tv"}},
				{ServerID: "s2", LibraryIDs: []string{"s2-tv"}},
				{ServerID: "plex", LibraryIDs: []string{"plex-movies"}},
				{ServerID: "off", LibraryIDs: []string{"off-movies"}},
			},
		}, nil
	}
	ev := pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: map[string]any{"transfer_id": float64(1), "title": "电影A", "year": "2024", "media_type": "电影", "success": true},
	}
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitForUploads(t, host, 2, 30*time.Second)
	time.Sleep(250 * time.Millisecond)
	gotSet := uploadSet(host.uploads())
	wantSet := map[string]bool{"s1/s1-movies": true, "s2/s2-tv": true}
	if !reflect.DeepEqual(gotSet, wantSet) {
		t.Fatalf("uploaded libraries=%v, want %v", gotSet, wantSet)
	}
}

func TestEventLocateNoMatchOrAllFailedSkips(t *testing.T) {
	t.Run("no locations", func(t *testing.T) {
		host, p := setupEventTargetFixture(t, map[string]any{
			"trigger_event": "organizer.completed", "delay": 0, "selected_servers": []any{"s1", "s2"},
		}, testEventFeatures())
		host.existsFn = func(pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error) {
			return emptyExistsResponse(), nil
		}
		ev := pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: map[string]any{"transfer_id": float64(1), "title": "不存在的媒体", "success": true},
		}
		if err := p.OnEvent(context.Background(), ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		waitForCondition(t, 15*time.Second, "media/exists call", func() bool { return len(host.existsRequests()) >= 1 })
		time.Sleep(300 * time.Millisecond)
		if uploads := host.uploads(); len(uploads) != 0 {
			t.Fatalf("unexpected full refresh uploads: %+v", uploads)
		}
		if _, ok := p.state.Get("s1", "s1-movies"); ok {
			t.Fatalf("no state should be written when no library is located")
		}
	})

	t.Run("all locate requests fail", func(t *testing.T) {
		host, p := setupEventTargetFixture(t, map[string]any{
			"trigger_event": "organizer.completed", "delay": 0, "selected_servers": []any{"s1", "s2"},
		}, testEventFeatures())
		host.existsErr = errors.New("media server offline")
		ev := pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: map[string]any{"transfer_id": float64(1), "title": "电影A", "year": "2024", "media_type": "电影", "success": true},
		}
		if err := p.OnEvent(context.Background(), ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
		waitForCondition(t, 15*time.Second, "media/exists call", func() bool { return len(host.existsRequests()) >= 1 })
		time.Sleep(300 * time.Millisecond)
		if uploads := host.uploads(); len(uploads) != 0 {
			t.Fatalf("unexpected full refresh uploads after locate failure: %+v", uploads)
		}
	})
}

func TestEventAggregationAndPartialLocateFailure(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 1, "selected_servers": []any{"s1", "s2"},
	}, testEventFeatures())
	host.existsFn = func(req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error) {
		switch req.Title {
		case "有效媒体":
			return locateResponse("s2", "s2-tv"), nil
		case "损坏媒体":
			return nil, errors.New("boom")
		default:
			return emptyExistsResponse(), nil
		}
	}
	events := []pluginsdk.PluginEvent{
		{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{
			"transfer_id": float64(1), "media_source": "tmdb", "media_id": "11", "title": "有效媒体", "year": "2024", "media_type": "电影", "success": true,
		}},
		{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{
			"transfer_id": float64(2), "media_source": "tmdb", "media_id": "22", "title": "损坏媒体", "year": "2023", "media_type": "电影", "success": true,
		}},
	}
	for _, ev := range events {
		if err := p.OnEvent(context.Background(), ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	waitForUploads(t, host, 1, 30*time.Second)
	time.Sleep(300 * time.Millisecond)
	uploads := host.uploads()
	if len(uploads) != 1 || uploads[0].server != "s2" || uploads[0].library != "s2-tv" {
		t.Fatalf("unexpected uploads: %+v", uploads)
	}
	if reqs := host.existsRequests(); len(reqs) != 2 {
		t.Fatalf("media/exists calls=%d, want 2", len(reqs))
	}
}

func TestEventMissingIdentityFallsBackToFullRefresh(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 0, "selected_servers": []any{"s1", "s2"},
	}, testEventFeatures())
	ev := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{"transfer_id": float64(1), "success": true}}
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitForUploads(t, host, 4, 30*time.Second)
	time.Sleep(250 * time.Millisecond)
	gotSet := uploadSet(host.uploads())
	wantSet := map[string]bool{"s1/s1-movies": true, "s1/s1-tv": true, "s2/s2-movies": true, "s2/s2-tv": true}
	if !reflect.DeepEqual(gotSet, wantSet) {
		t.Fatalf("fallback uploaded libraries=%v, want %v", gotSet, wantSet)
	}
	if len(host.existsRequests()) != 0 {
		t.Fatalf("missing-identity fallback must not call media/exists")
	}
}

func TestEventLegacyHostFallsBackToFullRefreshWithItems(t *testing.T) {
	host, p := setupEventTargetFixture(t, map[string]any{
		"trigger_event": "organizer.completed", "delay": 0, "selected_servers": []any{"s1", "s2"},
	}, testFeatures())
	ev := pluginsdk.PluginEvent{
		Type: pluginsdk.EventTransferComplete,
		Payload: map[string]any{
			"transfer_id": float64(1), "media_source": "tmdb", "media_id": "100", "title": "电影A", "year": "2024", "media_type": "电影", "success": true,
		},
	}
	if err := p.OnEvent(context.Background(), ev); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitForUploads(t, host, 4, 30*time.Second)
	time.Sleep(250 * time.Millisecond)
	if len(host.existsRequests()) != 0 {
		t.Fatalf("legacy host must not call media/exists")
	}
	gotSet := uploadSet(host.uploads())
	wantSet := map[string]bool{"s1/s1-movies": true, "s1/s1-tv": true, "s2/s2-movies": true, "s2/s2-tv": true}
	if !reflect.DeepEqual(gotSet, wantSet) {
		t.Fatalf("legacy fallback uploaded libraries=%v, want %v", gotSet, wantSet)
	}
}

func TestGenerationTargetLibraryFilter(t *testing.T) {
	t.Run("only targeted library", func(t *testing.T) {
		host, p := setupEventTargetFixture(t, map[string]any{"trigger_event": ""}, testEventFeatures())
		summary, err := p.runGeneration(context.Background(), "event", map[string]map[string]bool{"s1": {"s1-tv": true}})
		if err != nil {
			t.Fatalf("runGeneration: %v", err)
		}
		if summary.LibraryCount != 1 {
			t.Fatalf("library_count=%d, want 1", summary.LibraryCount)
		}
		uploads := host.uploads()
		if len(uploads) != 1 || uploads[0].server != "s1" || uploads[0].library != "s1-tv" {
			t.Fatalf("unexpected uploads: %+v", uploads)
		}
	})

	t.Run("unknown target library yields no_libraries", func(t *testing.T) {
		host, p := setupEventTargetFixture(t, map[string]any{"trigger_event": ""}, testEventFeatures())
		summary, err := p.runGeneration(context.Background(), "event", map[string]map[string]bool{"s1": {"does-not-exist": true}})
		if err != nil {
			t.Fatalf("runGeneration: %v", err)
		}
		if summary.Status != "skipped" || summary.Reason != "no_libraries" {
			t.Fatalf("summary=%+v, want skipped/no_libraries", summary)
		}
		if len(host.uploads()) != 0 {
			t.Fatalf("unexpected uploads: %+v", host.uploads())
		}
	})

	t.Run("target outside configured libraries is ignored", func(t *testing.T) {
		host, p := setupEventTargetFixture(t, map[string]any{
			"trigger_event":   "",
			"library_targets": []any{`["s1","s1-movies"]`},
		}, testEventFeatures())
		summary, err := p.runGeneration(context.Background(), "event", map[string]map[string]bool{"s1": {"s1-tv": true}})
		if err != nil {
			t.Fatalf("runGeneration: %v", err)
		}
		if summary.Status != "skipped" || summary.Reason != "no_libraries" {
			t.Fatalf("summary=%+v, want skipped/no_libraries", summary)
		}
		if len(host.uploads()) != 0 {
			t.Fatalf("unexpected uploads: %+v", host.uploads())
		}
	})
}

func TestInitCapabilityFlags(t *testing.T) {
	cases := []struct {
		name                               string
		features                           []string
		wantDetails, wantLocate, wantMedia bool
	}{
		{"v1.0.18 legacy", testFeatures(), false, false, true},
		{"host main with #592", testEventFeatures(), true, true, true},
		{"no feature list", nil, false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			p := initTestPluginWithFeatures(t, host, map[string]any{}, tc.features)
			if got := p.supportsEventDetails(); got != tc.wantDetails {
				t.Errorf("supportsEventDetails=%v, want %v", got, tc.wantDetails)
			}
			if got := p.supportsLocateLibraries(); got != tc.wantLocate {
				t.Errorf("supportsLocateLibraries=%v, want %v", got, tc.wantLocate)
			}
			if got := p.supportsMediaBridge(); got != tc.wantMedia {
				t.Errorf("supportsMediaBridge=%v, want %v", got, tc.wantMedia)
			}
		})
	}
}
