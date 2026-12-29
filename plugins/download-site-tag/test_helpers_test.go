package main

import (
	"context"
	"encoding/json"
	"errors"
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
		histories:        map[string]pluginsdk.DownloadHistoryItem{},
		tmdb:             map[int]pluginsdk.TMDBMetadataResponse{},
		downloadContexts: map[string]pluginsdk.DownloadContextResponse{},
	}
}

func (f *fakeHost) ConfigGet(context.Context) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]any{}
	for k, v := range f.cfg {
		out[k] = v
	}
	return out, nil
}

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.configSaveErr != nil {
		return f.configSaveErr
	}
	cp := map[string]any{}
	for k, v := range cfg {
		cp[k] = v
	}
	f.configSaves = append(f.configSaves, cp)
	f.cfg = cp
	return nil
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

// fakeCleanerHost 在 fakeHost 基础上实现 tagDefinitionHost（模拟未来宿主扩展；当前宿主未提供）。
type fakeCleanerHost struct {
	*fakeHost
	cleanerMu  sync.Mutex
	tagLists   map[string][]string
	deleted    map[string][][]string
	cleanerErr error
	listCalls  int
}

func newFakeCleanerHost() *fakeCleanerHost {
	return &fakeCleanerHost{
		fakeHost: newFakeHost(),
		tagLists: map[string][]string{},
		deleted:  map[string][][]string{},
	}
}

func (f *fakeCleanerHost) ListDownloaderTags(_ context.Context, downloader string) ([]string, error) {
	f.cleanerMu.Lock()
	defer f.cleanerMu.Unlock()
	f.listCalls++
	if f.cleanerErr != nil {
		return nil, f.cleanerErr
	}
	return append([]string{}, f.tagLists[downloader]...), nil
}

func (f *fakeCleanerHost) DeleteDownloaderTags(_ context.Context, downloader string, tags []string) error {
	f.cleanerMu.Lock()
	defer f.cleanerMu.Unlock()
	if f.cleanerErr != nil {
		return f.cleanerErr
	}
	f.deleted[downloader] = append(f.deleted[downloader], append([]string{}, tags...))
	return nil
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

func siteSummaries(names ...string) []pluginsdk.SiteSummary {
	out := make([]pluginsdk.SiteSummary, 0, len(names))
	for _, n := range names {
		out = append(out, pluginsdk.SiteSummary{Name: n, Domain: strings.ToLower(n) + ".example", Enabled: true})
	}
	return out
}
