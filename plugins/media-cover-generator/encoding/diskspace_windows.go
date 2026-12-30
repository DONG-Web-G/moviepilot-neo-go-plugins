//go:build windows

package encoding

import (
	"syscall"
	"unsafe"
)

var (
	kernel32DLL        = syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceEx = kernel32DLL.NewProc("GetDiskFreeSpaceExW")
)

// freeDiskBytes reports the free bytes available to the current user on the
// volume containing path, using GetDiskFreeSpaceExW without any external
// dependency.
func freeDiskBytes(path string) (int64, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var freeAvailable, total, totalFree uint64
	r1, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvailable)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		if callErr != nil {
			return 0, callErr
		}
		return 0, syscall.EINVAL
	}
	return int64(freeAvailable), nil
}
