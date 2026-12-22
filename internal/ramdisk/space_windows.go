//go:build windows

package ramdisk

// Windows 无等效内存盘机制，一律回退磁盘。
func freeBytes(string) (int64, bool) { return 0, false }
