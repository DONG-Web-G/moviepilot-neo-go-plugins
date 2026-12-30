//go:build !unix && !windows

package encoding

import "errors"

// freeDiskBytes is unavailable on this platform; checkFreeSpace treats an
// unavailable quota report as "unknown" and lets ffmpeg report real I/O errors.
func freeDiskBytes(string) (int64, error) {
	return 0, errors.New("当前平台不支持查询磁盘剩余空间")
}
