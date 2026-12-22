//go:build !windows

package ramdisk

import "syscall"

// freeBytes 返回路径所在文件系统的可用字节数（非 root 可用口径）。
func freeBytes(path string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize)), true
}
