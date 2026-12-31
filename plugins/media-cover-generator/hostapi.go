package main

import (
	"context"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostAPI 收敛本插件使用的宿主能力，便于用 fake 宿主做契约测试。
// *pluginsdk.HostClient 直接满足该接口。
type hostAPI interface {
	// ConfigGet 仅用于 Init 在宿主未内联配置时读取当前配置。
	ConfigGet(ctx context.Context) (map[string]any, error)
	// ConfigGetWithRevision / ConfigSaveIfMatch 是配置保存的 CAS 契约（If-Match 乐观锁），
	// 保存配置只走这两个接口，不再使用无条件整表覆盖的 ConfigSave。
	ConfigGetWithRevision(ctx context.Context) (map[string]any, string, error)
	ConfigSaveIfMatch(ctx context.Context, cfg map[string]any, ifMatch string) (string, error)

	ListMediaServers(ctx context.Context) ([]pluginsdk.MediaServerSummary, error)
	ListMediaServerLibraries(ctx context.Context, server string) ([]pluginsdk.MediaServerLibrary, error)
	ListMediaServerLibraryItems(ctx context.Context, server, libraryID string, query pluginsdk.MediaServerLibraryItemsQuery) (*pluginsdk.MediaServerLibraryItemsResponse, error)
	GetMediaServerItemImage(ctx context.Context, server, itemID string, query pluginsdk.MediaServerItemImageQuery) (*pluginsdk.MediaServerItemImageResponse, error)
	SetMediaServerLibraryPrimaryImage(ctx context.Context, server, libraryID string, data []byte, contentType string) (*pluginsdk.SetMediaServerLibraryPrimaryImageResponse, error)
	// CheckMediaExists 在宿主支持 mediaserver.exists.libraries.v1 时返回受影响媒体的 Emby/Jellyfin 脱敏媒体库定位结果。
	CheckMediaExists(ctx context.Context, req pluginsdk.MediaExistsRequest) (*pluginsdk.MediaExistsResponse, error)
}
