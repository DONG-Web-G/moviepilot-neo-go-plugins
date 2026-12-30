//go:build unix

package encoding

import "syscall"

// freeDiskBytes reports the free bytes available to the current user on the
// filesystem containing path.
func freeDiskBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
