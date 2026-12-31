package main

import (
	"context"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostAPI 是插件实际使用的宿主能力面（*pluginsdk.HostClient 全部实现）。
// 独立接口便于单测注入假宿主；不得伪造任何宿主没有的数据。
type hostAPI interface {
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	ListDownloaders(ctx context.Context) ([]pluginsdk.DownloaderSnapshot, error)
	ListDownloaderTags(ctx context.Context, downloader string) (*pluginsdk.ListDownloaderTagsResponse, error)
	DeleteDownloaderTags(ctx context.Context, req pluginsdk.DeleteDownloaderTagsRequest) (*pluginsdk.DeleteDownloaderTagsResponse, error)
	SyncDownloaderChanges(ctx context.Context, req pluginsdk.SyncDownloaderChangesRequest) (*pluginsdk.SyncDownloaderChangesResponse, error)
	ListDownloadHistory(ctx context.Context, req pluginsdk.ListDownloadHistoryRequest) (*pluginsdk.DownloadHistoryPage, error)
	ListSites(ctx context.Context) ([]pluginsdk.SiteSummary, error)
	SetTorrentTags(ctx context.Context, req pluginsdk.SetTorrentTagsRequest) (*pluginsdk.SetTorrentTagsResponse, error)
	RecognizeMedia(ctx context.Context, req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error)
	GetTMDBMetadata(ctx context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
	GetDownloadContext(ctx context.Context, hash string) (*pluginsdk.DownloadContextResponse, error)
	GetMetadataOptions(ctx context.Context) (*pluginsdk.MetadataOptionsResponse, error)
}

// downloaderService 对应上游 service_infos 中的单个下载器服务（仅已配置且已连接）。
type downloaderService struct {
	Name     string
	Type     string
	Snapshot pluginsdk.DownloaderSnapshot
}

func (s *downloaderService) torrents() []torrentView {
	if s == nil {
		return nil
	}
	return torrentsFromSnapshot(s.Snapshot)
}

func (s *downloaderService) isQB() bool {
	return s != nil && isQBType(s.Type)
}

// loadServices 对应上游 service_infos 属性：
//   - 未配置 downloaders：告警“尚未配置下载器，请检查配置”；
//   - 取不到下载器快照：告警“获取下载器实例失败，请检查配置”；
//   - 单实例 Error 非空视为未连接，告警并跳过；
//   - 没有任何已连接实例：告警“没有已连接的下载器，请检查配置”。
func (p *Plugin) loadServices(ctx context.Context, api hostAPI, cfg Config) ([]*downloaderService, bool) {
	if len(cfg.Downloaders) == 0 {
		pluginsdk.LogWarn(logTag+"尚未配置下载器，请检查配置", nil)
		return nil, false
	}
	if api == nil {
		pluginsdk.LogWarn(logTag+"尚未连接宿主能力，请检查插件运行状态", nil)
		return nil, false
	}
	snapshots, err := api.ListDownloaders(ctx)
	if err != nil {
		pluginsdk.LogWarn(logTag+"获取下载器实例失败，请检查配置", map[string]any{"error": err.Error()})
		return nil, false
	}
	byName := make(map[string]pluginsdk.DownloaderSnapshot, len(snapshots))
	for _, snap := range snapshots {
		name := strings.TrimSpace(snap.Name)
		if name == "" {
			continue
		}
		byName[name] = snap
	}
	services := make([]*downloaderService, 0, len(cfg.Downloaders))
	for _, name := range cfg.Downloaders {
		snap, ok := byName[name]
		if !ok {
			continue
		}
		if strings.TrimSpace(snap.Error) != "" {
			pluginsdk.LogWarn(logTag+"下载器 "+name+" 未连接，请检查配置", nil)
			continue
		}
		services = append(services, &downloaderService{
			Name:     name,
			Type:     strings.TrimSpace(snap.Type),
			Snapshot: snap,
		})
	}
	if len(services) == 0 {
		pluginsdk.LogWarn(logTag+"没有已连接的下载器，请检查配置", nil)
		return nil, false
	}
	return services, true
}

// findService 返回按名称匹配的已配置且已连接下载器（事件路径用）。
func (p *Plugin) findService(ctx context.Context, api hostAPI, cfg Config, name string) (*downloaderService, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, false
	}
	services, ok := p.loadServices(ctx, api, cfg)
	if !ok {
		return nil, false
	}
	for _, svc := range services {
		if svc.Name == name {
			return svc, true
		}
	}
	return nil, false
}
