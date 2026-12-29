package main

import (
	"context"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostAPI 是插件实际使用的宿主能力子集，便于单元测试注入假宿主；生产环境始终
// 由 pluginsdk.HostClient 经 UDS 实现，插件不会直接访问宿主文件系统或数据库。
type hostAPI interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	ConfigSave(ctx context.Context, cfg map[string]any) error
	ListDownloaders(ctx context.Context) ([]pluginsdk.DownloaderSnapshot, error)
	MoveStorage(ctx context.Context, req pluginsdk.StorageMoveRequest) (*pluginsdk.StorageMoveResponse, error)
	DeleteTorrent(ctx context.Context, req pluginsdk.DeleteTorrentRequest) (bool, string, error)
	GetHostCapabilities(ctx context.Context) (*pluginsdk.HostCapabilitiesResponse, error)
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
	ListTransferHistory(ctx context.Context, req pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error)
	DeleteTransferHistory(ctx context.Context, req pluginsdk.DeleteTransferHistoryRequest) (*pluginsdk.DeleteTransferHistoryResponse, error)
	GetDownloadContext(ctx context.Context, hash string) (*pluginsdk.DownloadContextResponse, error)
	ListDirectories(ctx context.Context) ([]pluginsdk.DirectoryMapping, error)
	ListStorageFiles(ctx context.Context, storage, dirPath string) ([]pluginsdk.StorageEntry, error)
	DeleteStorageDirectory(ctx context.Context, req pluginsdk.DeleteStorageDirectoryRequest) (*pluginsdk.StorageDeleteResponse, error)
}

// refreshHostCapabilities 合并初始化握手与运行时探测结果。旧宿主没有 capabilities
// 端点时回退到 InitRequest.HostFeatures；两者都没有时按“不支持”处理，绝不臆测放行。
func (p *Plugin) refreshHostCapabilities(ctx context.Context) *pluginsdk.HostCapabilitiesResponse {
	p.mu.RLock()
	h := p.host
	cached := append([]string(nil), p.hostFeatures...)
	granted := append([]string(nil), p.grantedPermissions...)
	p.mu.RUnlock()
	if h != nil {
		if caps, err := h.GetHostCapabilities(ctx); err == nil && caps != nil {
			features := append([]string(nil), caps.Features...)
			p.mu.Lock()
			p.hostFeatures = features
			p.grantedPermissions = append([]string(nil), caps.GrantedPermissions...)
			p.hostCapabilitiesKnown = true
			p.mu.Unlock()
			caps.Features = features
			return caps
		} else if err != nil && pluginsdk.IsUnsupportedCapability(err) {
			// Old hosts without a capabilities endpoint may still provide the
			// handshake feature snapshot; retain that compatibility fallback.
			return &pluginsdk.HostCapabilitiesResponse{Features: cached, GrantedPermissions: granted}
		} else {
			// A failed capability probe must fail closed for high-risk actions;
			// retaining the old feature list would allow moves/deletes after a
			// revoked permission or a transient host state change.
			p.mu.Lock()
			p.hostCapabilitiesKnown = false
			p.mu.Unlock()
			return &pluginsdk.HostCapabilitiesResponse{}
		}
	}
	return &pluginsdk.HostCapabilitiesResponse{Features: cached, GrantedPermissions: granted}
}

func (p *Plugin) capabilities(ctx context.Context) CapabilitySet {
	caps := p.refreshHostCapabilities(ctx)
	set := CapabilitySet{
		StorageMove: CapabilityStatus{
			Feature: pluginsdk.HostFeatureStorageMove,
		},
		CleanupHistory: CapabilityStatus{
			Feature: pluginsdk.HostFeatureTransferHistoryDelete,
		},
		DeleteTaskAfterMove: CapabilityStatus{
			Feature: pluginsdk.HostFeatureDownloaderDeleteGuard,
		},
		MediaTypeContext: CapabilityStatus{
			Feature: pluginsdk.HostFeatureDownloadContext,
		},
		PreviewCleanup: CapabilityStatus{
			Feature: pluginsdk.HostFeatureHistoryRead,
		},
		BrowseDirectories: CapabilityStatus{
			Feature: pluginsdk.HostFeatureStorageBridge,
		},
		CleanupEmptyParents: CapabilityStatus{Feature: pluginsdk.HostFeatureStorageMove},
		DashboardWidgets:    CapabilityStatus{Feature: pluginsdk.HostFeatureDashboardWidgets},
		LegacyEmptyParents:  CapabilityStatus{Feature: "storage.read+delete"},
		HostFeatures:        append([]string(nil), caps.Features...),
		GrantedPermissions:  append([]string(nil), caps.GrantedPermissions...),
	}

	// 真实移动：必须同时满足宿主特性 + 插件声明独立高危权限。
	switch {
	case !capabilityFeatureStatus(caps, pluginsdk.HostFeatureStorageMove):
		set.StorageMove.Reason = "宿主未宣告 storage.move.v1（需要 Neo 1.0.16+）；实际移动暂不可用，当前只能预演"
	case !p.permissionAvailable(caps, pluginsdk.PermStorageMove):
		set.StorageMove.Reason = "宿主支持 storage.move.v1，但当前插件包尚未声明 storage:move 权限"
	default:
		set.StorageMove.Supported = true
		set.StorageMove.Reason = "宿主受控移动能力已就绪"
	}

	// 整理历史联动删除：Neo v1.0.16 起遵循 transfer.history_delete_guard.v1 安全契约
	// （delete_src 不再隐式删种、关联 STRM 需显式 delete_strm），按配置范围声明权限与守卫要求。
	cleanupScope := p.cleanupScope()
	needStorageDelete := cleanupScope != "history"
	needDeleteGuard := cleanupScope == "history_media" || cleanupScope == "history_source_media" || cleanupScope == "history_source_media_strm"
	switch {
	case !capabilityFeatureStatus(caps, pluginsdk.HostFeatureTransferHistoryDelete):
		set.CleanupHistory.Reason = "宿主未宣告 transfer.history_delete.v1，无法联动删除整理历史"
	case !p.permissionAvailable(caps, pluginsdk.PermTransferRead) || !p.permissionAvailable(caps, pluginsdk.PermTransferWrite):
		set.CleanupHistory.Reason = "当前插件包缺少 transfer:read / transfer:write 权限，无法匹配或删除整理历史"
	case needStorageDelete && (!capabilityFeatureStatus(caps, pluginsdk.HostFeatureStorageDelete) || !p.permissionAvailable(caps, pluginsdk.PermStorageDelete)):
		set.CleanupHistory.Reason = "当前删除范围需要宿主 storage.delete.v1 与插件 storage:delete 权限"
	case needDeleteGuard && !capabilityFeatureStatus(caps, pluginsdk.HostFeatureTransferHistoryDeleteGuard):
		set.CleanupHistory.Reason = "宿主未宣告 transfer.history_delete_guard.v1；旧宿主会隐式删种或静默忽略 delete_strm，当前删除范围已拒绝自动执行，请升级宿主至 Neo 1.0.16+"
	default:
		set.CleanupHistory.Supported = true
		set.CleanupHistory.Reason = "宿主整理历史受控删除能力已就绪（delete_src 不删种，关联 STRM 显式删除；默认关闭，需显式开启）"
	}

	// 移动后删任务：宿主必须支持 added_on 代际校验，且插件声明 downloader:write。
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureDownloaderDeleteGuard) && p.permissionAvailable(caps, pluginsdk.PermDownloaderWrite) {
		set.DeleteTaskAfterMove.Supported = true
		set.DeleteTaskAfterMove.Reason = "宿主已提供 added_on 代际校验"
	} else if !capabilityFeatureStatus(caps, pluginsdk.HostFeatureDownloaderDeleteGuard) {
		set.DeleteTaskAfterMove.Reason = "宿主未宣告 downloader.delete_guard.v1（需要 Neo 1.0.16+），当前拒绝自动删任务"
	} else {
		set.DeleteTaskAfterMove.Reason = "宿主已支持代际校验，但当前插件包尚未声明 downloader:write"
	}
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureDownloadContext) && p.permissionAvailable(caps, pluginsdk.PermDownloaderRead) {
		set.MediaTypeContext.Supported = true
		set.MediaTypeContext.Reason = "可通过宿主下载上下文读取任务媒体类型"
	} else {
		set.MediaTypeContext.Reason = "宿主未提供 download.context.v1 或 downloader:read 权限；任务媒体类型未知时按目录推断或保守放行"
	}
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureHistoryRead) && p.permissionAvailable(caps, pluginsdk.PermTransferRead) {
		set.PreviewCleanup.Supported = true
		set.PreviewCleanup.Reason = "可读取整理历史做预演匹配，不会删除记录或文件"
	} else {
		set.PreviewCleanup.Reason = "未获得整理历史读取能力，无法预演匹配"
	}
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureStorageBridge) && p.permissionAvailable(caps, pluginsdk.PermStorageRead) {
		set.BrowseDirectories.Supported = true
		set.BrowseDirectories.Reason = "可读取宿主白名单目录"
	} else {
		set.BrowseDirectories.Reason = "未获得宿主目录读取能力"
	}
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureStorageMove) && p.permissionAvailable(caps, pluginsdk.PermStorageMove) {
		set.CleanupEmptyParents.Supported = true
		set.CleanupEmptyParents.Reason = "可通过宿主受控非递归删除清理空源父目录"
	} else {
		set.CleanupEmptyParents.Reason = "宿主未提供受控空目录删除能力"
	}
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureDashboardWidgets) {
		set.DashboardWidgets.Supported = true
		set.DashboardWidgets.Reason = "宿主支持声明式主仪表盘组件"
	} else {
		set.DashboardWidgets.Reason = "宿主未宣告 ui.dashboard_widgets.v1；dashboard_widget 配置仅保存，不显示组件"
	}
	if capabilityFeatureStatus(caps, pluginsdk.HostFeatureStorageDelete) &&
		capabilityFeatureStatus(caps, pluginsdk.HostFeatureStorageBridge) &&
		p.permissionAvailable(caps, pluginsdk.PermStorageDelete) &&
		p.permissionAvailable(caps, pluginsdk.PermStorageRead) {
		set.LegacyEmptyParents.Supported = true
		set.LegacyEmptyParents.Reason = "可读目录并受控清理历史遗留的空任务父目录"
	} else {
		set.LegacyEmptyParents.Reason = "缺少 storage.bridge.v1 / storage.delete.v1 或 storage:read / storage:delete 权限"
	}
	return set
}

func scopeForConfig(c Config) string {
	if s := strings.TrimSpace(c.CleanupDeleteScope); s != "" {
		return s
	}
	return "history_media"
}

func (p *Plugin) permissionAvailable(caps *pluginsdk.HostCapabilitiesResponse, perm string) bool {
	manifest := p.Manifest()
	if !manifest.HasPermission(perm) {
		return false
	}
	p.mu.RLock()
	known := p.hostCapabilitiesKnown
	p.mu.RUnlock()
	if caps == nil || !known {
		// 旧宿主没有 granted_permissions 时，manifest 声明即为兼容判断依据；
		// 新宿主会返回真实授权列表并在这里 fail-closed。
		return true
	}
	for _, granted := range caps.GrantedPermissions {
		if strings.EqualFold(strings.TrimSpace(granted), perm) {
			return true
		}
	}
	return false
}

// cleanupScope 返回当前配置的清理范围；加锁读取，供能力判断与动作使用。
func (p *Plugin) cleanupScope() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	scope := strings.TrimSpace(p.cfg.CleanupDeleteScope)
	if scope == "" {
		return "history_media"
	}
	return scope
}

// deleteTaskAfterMoveSafely 使用宿主真实删任务能力。只有宿主宣告
// downloader.delete_guard.v1、插件声明 downloader:write 且任务 added_on>0 时才执行；
// 绝不降级为 hash-only 删除，避免 hash 复用后误删新任务。
func (p *Plugin) deleteTaskAfterMoveSafely(ctx context.Context, h hostAPI, downloader, hash string, addedOn int64, caps CapabilitySet) (bool, string) {
	if !caps.DeleteTaskAfterMove.Supported {
		return false, caps.DeleteTaskAfterMove.Reason
	}
	if addedOn <= 0 {
		return false, "缺少任务 added_on，无法安全删除（拒绝 hash-only 删除）"
	}
	if h == nil {
		return false, "宿主未初始化"
	}
	req := pluginsdk.DeleteTorrentRequest{
		Downloader:  downloader,
		Hash:        hash,
		DeleteFiles: false,
		AddedOn:     &addedOn,
	}
	ok, msg, err := h.DeleteTorrent(ctx, req)
	if err != nil {
		return false, err.Error()
	}
	if !ok {
		if strings.TrimSpace(msg) == "" {
			msg = "下载器拒绝删除任务"
		}
		return false, msg
	}
	return true, ""
}
