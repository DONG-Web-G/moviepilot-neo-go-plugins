package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/bencode"
)

// sourceUnselectedFileCount 读取 qBittorrent .fastresume 中的 file_priority，识别未勾选（优先级为 0）的文件。
// 仅在宿主不支持 downloader.file_selection.v1（TransferTorrent 不继承未勾选文件）或直连转种时作为兜底防护调用。
// 返回 ok=true 表示确实检测到至少一个未勾选文件；文件不存在、未挂载、读取/解析失败或优先级字段缺失时
// 一律返回 ok=false（fail-open，仅在没有正面证据时不拦截），避免未挂载 BT_backup 的环境无法转移任何任务。
func sourceUnselectedFileCount(fromTorrentPath, hash string) (zeroCount, totalFiles int, ok bool) {
	root := strings.TrimSpace(fromTorrentPath)
	hash = strings.TrimSpace(hash)
	if root == "" || hash == "" {
		return 0, 0, false
	}
	resumePath := filepath.Join(root, hash+".fastresume")
	fi, err := os.Stat(resumePath)
	if err != nil || fi.IsDir() || fi.Size() <= 0 || fi.Size() > maxTorrentBytes {
		return 0, 0, false
	}
	raw, err := os.ReadFile(resumePath)
	if err != nil || len(raw) == 0 || len(raw) > maxTorrentBytes {
		return 0, 0, false
	}
	decoded, err := bencode.Decode(raw)
	if err != nil {
		return 0, 0, false
	}
	resume, isMap := decoded.(map[string]any)
	if !isMap {
		return 0, 0, false
	}
	return unselectedFromFilePriority(resume["file_priority"])
}

func unselectedFromFilePriority(raw any) (zeroCount, totalFiles int, ok bool) {
	prios, isList := raw.([]any)
	if !isList || len(prios) == 0 {
		return 0, 0, false
	}
	totalFiles = len(prios)
	for _, v := range prios {
		isZero := false
		switch n := v.(type) {
		case int64:
			isZero = n == 0
		case int:
			isZero = n == 0
		case float64:
			isZero = n == 0
		}
		if isZero {
			zeroCount++
		}
	}
	return zeroCount, totalFiles, zeroCount > 0
}
