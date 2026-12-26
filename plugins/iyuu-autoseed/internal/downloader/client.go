package downloader

import "strings"

// Torrent 表示从宿主下载器快照归一化后的种子条目（仅保留插件实际使用的字段）。
type Torrent struct {
	Hash        string   `json:"hash"`
	Name        string   `json:"name"`
	SavePath    string   `json:"save_path"`
	ContentPath string   `json:"content_path"`
	Category    string   `json:"category"`
	Tags        []string `json:"tags"`
	Size        int64    `json:"size"`
	Progress    float64  `json:"progress"`
	State       string   `json:"state"`
	AddedOn     int64    `json:"added_on"`
}

// AddOptions 指定通过宿主桥接添加种子时的参数。
type AddOptions struct {
	TorrentBytes []byte
	FileName     string
	SavePath     string
	Category     string
	Tags         []string
	Paused       bool
	SkipChecking bool
}

// NormalizeType 归一化下载器类型别名；无法识别时返回空串。
func NormalizeType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "qb", "qbittorrent":
		return "qbittorrent"
	case "tr", "transmission":
		return "transmission"
	default:
		return ""
	}
}

// IsQBit 判断下载器类型是否为 qBittorrent（兼容 qb/qbittorrent 及大小写）。
func IsQBit(t string) bool { return NormalizeType(t) == "qbittorrent" }
