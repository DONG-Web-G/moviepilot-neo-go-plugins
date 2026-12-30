package main

import (
	"context"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostAPI 收敛本插件使用的宿主能力，便于用 fake 宿主做契约测试。
// *pluginsdk.HostClient 直接满足该接口。
type hostAPI interface {
	ConfigGet(ctx context.Context) (map[string]any, error)
	ConfigSave(ctx context.Context, cfg map[string]any) error

	ListMediaServers(ctx context.Context) ([]pluginsdk.MediaServerSummary, error)
	ListMediaServerLibraries(ctx context.Context, server string) ([]pluginsdk.MediaServerLibrary, error)
	ListMediaServerLibraryItems(ctx context.Context, server, libraryID string, query pluginsdk.MediaServerLibraryItemsQuery) (*pluginsdk.MediaServerLibraryItemsResponse, error)
	GetMediaServerItemImage(ctx context.Context, server, itemID string, query pluginsdk.MediaServerItemImageQuery) (*pluginsdk.MediaServerItemImageResponse, error)
	SetMediaServerLibraryPrimaryImage(ctx context.Context, server, libraryID string, data []byte, contentType string) (*pluginsdk.SetMediaServerLibraryPrimaryImageResponse, error)
	// CheckMediaExists 在宿主支持 mediaserver.exists.libraries.v1 时返回受影响媒体的 Emby/Jellyfin 脱敏媒体库定位结果。
	CheckMediaExists(ctx context.Context, req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error)
}
