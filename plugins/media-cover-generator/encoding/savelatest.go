package encoding

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	// saveLatestMu serializes writes in this process so the last completed
	// SaveLatest deterministically wins. The temp+rename sequence already
	// guarantees readers never observe a partially written file.
	saveLatestMu sync.Mutex
	// renameFile is a test seam for simulating a failed atomic replace.
	renameFile = os.Rename
)

// SaveLatest atomically stores the latest rendered cover for a server/library
// pair and returns its path. The filename is
// sha256(server + "\x00" + library)[:24] + "." + suffix, matching upstream
// encoding.py. server and library are used only as hash input, never as path
// components, so values containing slashes or ".." cannot escape outputDir.
//
// suffix must be one of jpg, png, gif, webp. data is written to a temp file in
// outputDir, fsynced, and renamed over the target: readers see either the old
// complete file or the new complete file. On any failure the previous file is
// preserved and the temp file is removed.
func SaveLatest(outputDir, server, library, suffix string, data []byte) (string, error) {
	switch suffix {
	case "jpg", "png", "gif", "webp":
	default:
		return "", fmt.Errorf("不支持的封面后缀：%q", suffix)
	}
	if strings.TrimSpace(outputDir) == "" {
		return "", errors.New("封面输出目录不能为空")
	}
	sum := sha256.Sum256([]byte(server + "\x00" + library))
	// 12 bytes = 24 hex characters, like upstream's hexdigest()[:24].
	name := hex.EncodeToString(sum[:12]) + "." + suffix

	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return "", fmt.Errorf("创建封面输出目录失败: %w", err)
	}
	target := filepath.Join(outputDir, name)

	saveLatestMu.Lock()
	defer saveLatestMu.Unlock()

	tmp, err := os.CreateTemp(outputDir, ".cover-*.tmp")
	if err != nil {
		return "", fmt.Errorf("创建封面临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("写入封面临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("同步封面临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("关闭封面临时文件失败: %w", err)
	}
	if err := renameFile(tmpName, target); err != nil {
		return "", fmt.Errorf("替换最新封面失败（原成品保留）: %w", err)
	}
	cleanup = false

	// Best-effort directory sync so the rename is durable after a crash. Some
	// filesystems do not support syncing a directory handle; ignore those.
	if d, err := os.Open(outputDir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return target, nil
}
