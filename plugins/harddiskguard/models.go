package main

import "github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"

const (
	stageWaiting = "waiting"
	stageMoved   = "moved"
	stageFailed  = "failed"
	stageDry     = "dry_run"
	stageSkipped = "skipped"
)

type TaskState struct {
	Key             string  `json:"key"`
	Stage           string  `json:"stage"`
	Name            string  `json:"name"`
	Downloader      string  `json:"downloader"`
	Hash            string  `json:"hash"`
	PairName        string  `json:"pair_name,omitempty"`
	PairMediaType   string  `json:"pair_media_type,omitempty"`
	MediaType       string  `json:"media_type,omitempty"`
	SavePath        string  `json:"save_path,omitempty"`
	SourcePath      string  `json:"source_path,omitempty"`
	SourceRoot      string  `json:"source_root,omitempty"`
	MovedAt         string  `json:"moved_at,omitempty"`
	CleanupError    string  `json:"cleanup_error,omitempty"`
	ParentChecked   bool    `json:"parent_checked,omitempty"`
	ParentRemoved   bool    `json:"parent_removed,omitempty"`
	ParentWarning   string  `json:"parent_warning,omitempty"`
	Destination     string  `json:"destination,omitempty"`
	Detail          string  `json:"detail,omitempty"`
	SeedSeconds     float64 `json:"seed_seconds"`
	AddedOn         int64   `json:"added_on,omitempty"`
	CompletedOn     int64   `json:"completed_on,omitempty"`
	FirstSeen       int64   `json:"first_seen,omitempty"`
	Cleanup         string  `json:"cleanup,omitempty"` // 空/failed 待清理；done 已完成；review/superseded 不自动处理
	SourceRemaining bool    `json:"source_remaining,omitempty"`
	TaskDeleted     bool    `json:"task_deleted,omitempty"`
	TaskDeleteError string  `json:"task_delete_error,omitempty"`
	UpdatedAt       string  `json:"updated_at"`
}

type RunSummary struct {
	Time              string         `json:"time"`
	Trigger           string         `json:"trigger"`
	DryRun            bool           `json:"dry_run"`
	Scanned           int            `json:"scanned"`
	Waiting           int            `json:"waiting"`
	Moved             int            `json:"moved"`
	Skipped           int            `json:"skipped"`
	Failed            int            `json:"failed"`
	TasksDeleted      int            `json:"tasks_deleted,omitempty"`
	SourceRemaining   int            `json:"source_remaining,omitempty"`
	EmptyDirsRemoved  int            `json:"empty_dirs_removed"`
	ParentWarnings    int            `json:"parent_warnings,omitempty"`
	DeleteFailed      int            `json:"delete_failed,omitempty"`
	GenerationResets  int            `json:"generation_resets,omitempty"`
	Planned           int            `json:"planned"`
	Downloaders       []string       `json:"downloaders"`
	MinSeedHours      int            `json:"min_seed_hours"`
	StaleTasksRemoved int            `json:"stale_tasks_removed,omitempty"`
	DownloaderErrors  []string       `json:"downloader_errors,omitempty"`
	Cleanup           *CleanupResult `json:"cleanup_history,omitempty"`
	Records           []TaskState    `json:"records,omitempty"`
	Message           string         `json:"message,omitempty"`
}

type CleanupResult struct {
	Enabled    bool   `json:"enabled"`
	Supported  bool   `json:"supported"`
	DryRun     bool   `json:"dry_run,omitempty"`
	Scope      string `json:"scope,omitempty"`
	Matched    int    `json:"matched"`
	Deleted    int    `json:"deleted"`
	Failed     int    `json:"failed"`
	MarkedDone int    `json:"marked_done,omitempty"`
	Message    string `json:"message,omitempty"`
	Error      string `json:"error,omitempty"`
}

type OverviewRow struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type CapabilityStatus struct {
	Supported bool   `json:"supported"`
	Feature   string `json:"feature,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type CapabilitySet struct {
	StorageMove         CapabilityStatus `json:"storage_move"`
	CleanupHistory      CapabilityStatus `json:"cleanup_history"`
	PreviewCleanup      CapabilityStatus `json:"preview_cleanup"`
	BrowseDirectories   CapabilityStatus `json:"browse_directories"`
	CleanupEmptyParents CapabilityStatus `json:"cleanup_empty_parents"`
	DeleteTaskAfterMove CapabilityStatus `json:"delete_task_after_move"`
	MediaTypeContext    CapabilityStatus `json:"media_type_context"`
	DashboardWidgets    CapabilityStatus `json:"dashboard_widgets"`
	LegacyEmptyParents  CapabilityStatus `json:"legacy_empty_parent_cleanup"`
	HostFeatures        []string         `json:"host_features,omitempty"`
	GrantedPermissions  []string         `json:"granted_permissions,omitempty"`
}

func capabilityFeatureStatus(caps *pluginsdk.HostCapabilitiesResponse, feature string) bool {
	return caps != nil && caps.HasFeature(feature)
}
