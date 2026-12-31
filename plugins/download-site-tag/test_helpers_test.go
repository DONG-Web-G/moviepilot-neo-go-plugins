package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// fakeHost 实现 hostAPI，用于不依赖 UDS 桥的单元测试。
type fakeHost struct {
	mu sync.Mutex

	cfg           map[string]any
	configSaves   []map[string]any
	configSaveErr error
	// 配置 CAS（ConfigGetWithRevision / ConfigSaveIfMatch）模拟状态：
	// configRev 每次成功保存递增；configConflicts 为接下来要模拟的 412 冲突次数；
	// configGetErr 注入读取失败；configOmitRev 模拟宿主未返回修订版本。
	configRev       int
	configConflicts int
	configGetErr    error
	configGetCalls  int
	configOmitRev   bool

	kv       map[string][]byte
	kvGetErr error
	// kvGetErrOnce 为 true 时仅第一次 KVGet 返回 kvGetErr（模拟瞬时读取失败）。
	kvGetErrOnce bool
	kvGetCalls   int
	kvSetErr     error
	kvSets       int

	downloaders          []pluginsdk.DownloaderSnapshot
	listDownloadersErr   error
	listDownloadersCalls int
	listDownloadersHook  func(call int, snapshots []pluginsdk.DownloaderSnapshot) ([]pluginsdk.DownloaderSnapshot, error)

	// #533：qB 标签定义清册/删除与增量游标。
	tagLists     map[string][]string
	tagListErr   error
	tagListTrunc bool
	tagListTotal int
	tagListCalls []string
	tagListHook  func(downloader string, call int) (*pluginsdk.ListDownloaderTagsResponse, error)

	deleteTags     []pluginsdk.DeleteDownloaderTagsRequest
	deleteTagsErr  error
	deleteTagsHook func(req pluginsdk.DeleteDownloaderTagsRequest, call int) (*pluginsdk.DeleteDownloaderTagsResponse, error)

	syncCalls []pluginsdk.SyncDownloaderChangesRequest
	syncErr   error
	syncHook  func(req pluginsdk.SyncDownloaderChangesRequest, call int) (*pluginsdk.SyncDownloaderChangesResponse, error)

	histories  map[string]pluginsdk.DownloadHistoryItem
	historyErr error

	sites      []pluginsdk.SiteSummary
	sitesErr   error
	sitesCalls int

	metadataOptions pluginsdk.MetadataOptionsResponse
	metadataErr     error

	tmdb         map[int]pluginsdk.TMDBMetadataResponse
	tmdbErr      error
	tmdbCalls    []int
	tmdbAttempts int

	recognizeHook  func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error)
	recognizeCalls []pluginsdk.MediaRecognizeRequest

	downloadContexts map[string]pluginsdk.DownloadContextResponse
	contextErr       error
	contextCalls     int

	setTags      []pluginsdk.SetTorrentTagsRequest
	setTagsCalls int
	setTagsHook  func(pluginsdk.SetTorrentTagsRequest, int) error
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		cfg:              map[string]any{},
		kv:               map[string][]byte{},
		tagLists:         map[string][]string{},
		histories:        map[string]pluginsdk.DownloadHistoryItem{},
		tmdb:             map[int]pluginsdk.TMDBMetadataResponse{},
		downloadContexts: map[string]pluginsdk.DownloadContextResponse{},
	}
}

func (f *fakeHost) ConfigGetWithRevision(context.Context) (map[string]any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configGetCalls++
	if f.configGetErr != nil {
		return nil, "", f.configGetErr
	}
	out := map[string]any{}
	for k, v := range f.cfg {
		out[k] = v
	}
	if f.configOmitRev {
		return out, "", nil
	}
	if f.configConflicts > 0 {
		f.configConflicts--
		return out, "stale-rev", nil
	}
	return out, fmt.Sprintf("rev-%d", f.configRev), nil
}

func (f *fakeHost) ConfigSaveIfMatch(_ context.Context, cfg map[string]any, ifMatch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configSaveErr != nil {
		return "", f.configSaveErr
	}
	if strings.TrimSpace(ifMatch) != fmt.Sprintf("rev-%d", f.configRev) {
		return "", fmt.Errorf("config revision conflict: %w", pluginsdk.ErrConfigConflict)
	}
	cp := map[string]any{}
	for k, v := range cfg {
		cp[k] = v
	}
	f.configSaves = append(f.configSaves, cp)
	f.cfg = cp
	f.configRev++
	return fmt.Sprintf("rev-%d", f.configRev), nil
}

func (f *fakeHost) KVGet(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kvGetCalls++
	if f.kvGetErr != nil && (!f.kvGetErrOnce || f.kvGetCalls == 1) {
		return false, f.kvGetErr
	}
	raw, ok := f.kv[key]
	if !ok {
		return false, nil
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (f *fakeHost) KVSet(_ context.Context, key string, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kvSetErr != nil {
		return f.kvSetErr
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.kv[key] = raw
	f.kvSets++
	return nil
}

func (f *fakeHost) ListDownloaders(context.Context) ([]pluginsdk.DownloaderSnapshot, error) {
	f.mu.Lock()
	if f.listDownloadersErr != nil {
		f.mu.Unlock()
		return nil, f.listDownloadersErr
	}
	f.listDownloadersCalls++
	call := f.listDownloadersCalls
	out := make([]pluginsdk.DownloaderSnapshot, len(f.downloaders))
	copy(out, f.downloaders)
	hook := f.listDownloadersHook
	f.mu.Unlock()
	if hook != nil {
		return hook(call, out)
	}
	return out, nil
}

func (f *fakeHost) ListDownloaderTags(_ context.Context, downloader string) (*pluginsdk.ListDownloaderTagsResponse, error) {
	f.mu.Lock()
	f.tagListCalls = append(f.tagListCalls, downloader)
	call := len(f.tagListCalls)
	hook := f.tagListHook
	err := f.tagListErr
	tags := append([]string{}, f.tagLists[downloader]...)
	truncated := f.tagListTrunc
	total := f.tagListTotal
	f.mu.Unlock()
	if hook != nil {
		return hook(downloader, call)
	}
	if err != nil {
		return nil, err
	}
	if total < len(tags) {
		total = len(tags)
	}
	return &pluginsdk.ListDownloaderTagsResponse{
		Downloader: downloader,
		Tags:       tags,
		Total:      total,
		Truncated:  truncated,
	}, nil
}

func (f *fakeHost) DeleteDownloaderTags(_ context.Context, req pluginsdk.DeleteDownloaderTagsRequest) (*pluginsdk.DeleteDownloaderTagsResponse, error) {
	f.mu.Lock()
	f.deleteTags = append(f.deleteTags, req)
	call := len(f.deleteTags)
	hook := f.deleteTagsHook
	err := f.deleteTagsErr
	f.mu.Unlock()
	if hook != nil {
		return hook(req, call)
	}
	if err != nil {
		return nil, err
	}
	return &pluginsdk.DeleteDownloaderTagsResponse{
		Success:    true,
		Downloader: req.Downloader,
		Deleted:    append([]string{}, req.Tags...),
		Message:    "ok",
	}, nil
}

func (f *fakeHost) SyncDownloaderChanges(_ context.Context, req pluginsdk.SyncDownloaderChangesRequest) (*pluginsdk.SyncDownloaderChangesResponse, error) {
	f.mu.Lock()
	f.syncCalls = append(f.syncCalls, req)
	call := len(f.syncCalls)
	hook := f.syncHook
	err := f.syncErr
	f.mu.Unlock()
	if hook != nil {
		return hook(req, call)
	}
	if err != nil {
		return nil, err
	}
	// 默认仅模拟首次 cursor=0 建立基线；增量/重置语义由测试通过 syncHook 注入。
	next := req.Cursor
	fullUpdate := false
	if req.Cursor == 0 {
		next = 1
		fullUpdate = true
	}
	return &pluginsdk.SyncDownloaderChangesResponse{
		Downloader:    req.Downloader,
		NextCursor:    next,
		FullUpdate:    fullUpdate,
		RemovedHashes: []string{},
	}, nil
}

func (f *fakeHost) ListDownloadHistory(_ context.Context, req pluginsdk.ListDownloadHistoryRequest) (*pluginsdk.DownloadHistoryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	items := []pluginsdk.DownloadHistoryItem{}
	hash := strings.ToLower(strings.TrimSpace(req.DownloadHash))
	for key, item := range f.histories {
		if hash != "" && key != hash {
			continue
		}
		if req.Type != "" && item.Type != req.Type {
			continue
		}
		items = append(items, item)
	}
	count := req.Count
	if count <= 0 {
		count = 30
	}
	if len(items) > count {
		items = items[:count]
	}
	return &pluginsdk.DownloadHistoryPage{Items: items, Total: len(items), Page: 1, Count: count}, nil
}

func (f *fakeHost) ListSites(context.Context) ([]pluginsdk.SiteSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sitesCalls++
	if f.sitesErr != nil {
		return nil, f.sitesErr
	}
	out := make([]pluginsdk.SiteSummary, len(f.sites))
	copy(out, f.sites)
	return out, nil
}

func (f *fakeHost) SetTorrentTags(_ context.Context, req pluginsdk.SetTorrentTagsRequest) (*pluginsdk.SetTorrentTagsResponse, error) {
	f.mu.Lock()
	f.setTagsCalls++
	call := f.setTagsCalls
	f.setTags = append(f.setTags, req)
	hook := f.setTagsHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(req, call); err != nil {
			return nil, err
		}
	}
	return &pluginsdk.SetTorrentTagsResponse{Success: true, Downloader: req.Downloader, Affected: len(req.Hashes)}, nil
}

func (f *fakeHost) RecognizeMedia(_ context.Context, req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
	f.mu.Lock()
	f.recognizeCalls = append(f.recognizeCalls, req)
	hook := f.recognizeHook
	f.mu.Unlock()
	if hook != nil {
		return hook(req)
	}
	return nil, errors.New("recognize not configured")
}

func (f *fakeHost) GetTMDBMetadata(_ context.Context, mediaType string, tmdbID int, _ string) (*pluginsdk.TMDBMetadataResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tmdbAttempts++
	if f.tmdbErr != nil {
		return nil, f.tmdbErr
	}
	f.tmdbCalls = append(f.tmdbCalls, tmdbID)
	resp, ok := f.tmdb[tmdbID]
	if !ok {
		return nil, nil
	}
	return &resp, nil
}

func (f *fakeHost) GetDownloadContext(_ context.Context, hash string) (*pluginsdk.DownloadContextResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contextCalls++
	if f.contextErr != nil {
		return nil, f.contextErr
	}
	resp, ok := f.downloadContexts[strings.ToLower(strings.TrimSpace(hash))]
	if !ok {
		return nil, nil
	}
	return &resp, nil
}

func (f *fakeHost) GetMetadataOptions(context.Context) (*pluginsdk.MetadataOptionsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.metadataErr != nil {
		return nil, f.metadataErr
	}
	if len(f.metadataOptions.Downloaders) > 0 {
		resp := f.metadataOptions
		return &resp, nil
	}
	names := make([]string, 0, len(f.downloaders))
	for _, snap := range f.downloaders {
		names = append(names, snap.Name)
	}
	return &pluginsdk.MetadataOptionsResponse{Downloaders: names}, nil
}

// ==================== 测试构造辅助 ====================

func torrentRow(hash, name string, size int64, addedOn int64, tags []string, category string, tracker string) map[string]any {
	row := map[string]any{
		"hash":     hash,
		"name":     name,
		"size":     size,
		"added_on": addedOn,
		"tags":     tags,
		"tracker":  tracker,
	}
	if category != "" {
		row["category"] = category
	}
	return row
}

func snapshot(name, typ string, rows ...map[string]any) pluginsdk.DownloaderSnapshot {
	items := make([]map[string]any, len(rows))
	copy(items, rows)
	return pluginsdk.DownloaderSnapshot{Name: name, Type: typ, Torrents: items}
}

func testConfig() Config {
	return Config{
		Enabled:               true,
		EnabledTag:            true,
		EnabledMediaTag:       false,
		EnabledMediaRecognize: false,
		EnabledCategory:       false,
		CategoryMovie:         defaultCategoryMovie,
		CategoryTV:            defaultCategoryTV,
		CategoryAnime:         defaultCategoryAnime,
		Downloaders:           []string{"qb"},
		Interval:              "计划任务",
		IntervalCron:          defaultIntervalCron,
		IntervalTime:          defaultIntervalTime,
		IntervalTimeRaw:       "6",
		IntervalUnit:          "小时",
		TrackerMappingsStr:    trackerMappingsDefault,
	}
}

// newTestPlugin 直接注入配置/宿主，避免触发 Init 的异步调度。
func newTestPlugin(host hostAPI, cfg Config) *Plugin {
	p := NewPlugin()
	p.host = host
	p.cfg = cfg
	return p
}

func historyItem(site, typ, title string, tmdbID int) pluginsdk.DownloadHistoryItem {
	return pluginsdk.DownloadHistoryItem{
		TorrentSite: site,
		Type:        typ,
		Title:       title,
		TMDBID:      tmdbID,
	}
}

// historyItemWithIdentity 构造带显式 media_source/media_id 的下载历史（宿主 v1.0.17 #537 投影）。
func historyItemWithIdentity(site, typ, title string, tmdbID int, source, mediaID string) pluginsdk.DownloadHistoryItem {
	item := historyItem(site, typ, title, tmdbID)
	item.MediaSource = source
	item.MediaID = mediaID
	return item
}

func siteSummaries(names ...string) []pluginsdk.SiteSummary {
	out := make([]pluginsdk.SiteSummary, 0, len(names))
	for _, n := range names {
		out = append(out, pluginsdk.SiteSummary{Name: n, Domain: strings.ToLower(n) + ".example", Enabled: true})
	}
	return out
}
