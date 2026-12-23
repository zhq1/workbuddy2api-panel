// Package ramdisk 提供「检测可用内存盘 → 临时文件优先写内存盘 → 失败透明回退磁盘」的能力。
//
// 设计约束（与本机 chrome_ram_disk.sh 方案对齐）：
//   - 只检测并复用已有内存盘，绝不创建/卸载卷，避免干扰其它应用的 LaunchAgent 与内存管理。
//   - 内存盘是「最佳努力加速层」，随时可能消失（可用内存 <2GiB 时 chrome_ram_disk.sh 会卸载）；
//     任何探测或写入失败都回退磁盘，调用方无需特殊错误处理。
//   - 共享卷设保守余量阈值，避免把 Chrome 缓存挤爆；专用卷阈值更宽松。
//   - WB2A_RAMDISK=0 关闭；WB2A_RAMDISK_DIR 指定自定义内存盘路径；
//     WB2A_RAMDISK_RESERVE_MB 覆盖最小保留余量（MiB）。
package ramdisk

import (
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

const (
	// 共享卷保留余量：8 MiB，既留出 Chrome 缓存缓冲，又能在共享卷占用较高时继续复用。
	sharedReserveBytes int64 = 8 << 20
	// 专用卷保留余量：4 MiB。
	dedicatedReserveBytes int64 = 4 << 20
	// 探针缓存 TTL：避免每次原子写都 fsstat。
	probeTTL = 10 * time.Second
	// 内存盘内的隔离子目录（点开头，Finder 默认隐藏）。
	tmpSubdir = ".wb2api-tmp"
)

type candidate struct {
	path    string
	reserve int64
}

var (
	mu          sync.Mutex
	cachedDir   string
	cachedAt    time.Time
	cachedFree  int64
	probeNow    = time.Now
	extraCands  []candidate // 仅测试注入
)

// candidates 返回当前平台的候选内存盘及最小保留空间。
func candidates() []candidate {
	if extraCands != nil {
		return append([]candidate(nil), extraCands...)
	}
	var cs []candidate
	if custom := os.Getenv("WB2A_RAMDISK_DIR"); custom != "" {
		cs = []candidate{{path: custom, reserve: dedicatedReserveBytes}}
	} else {
		switch runtime.GOOS {
		case "darwin":
			cs = []candidate{
				{path: "/Volumes/WB2APIRamCache", reserve: dedicatedReserveBytes},
				{path: "/Volumes/ChromeRAMCache", reserve: sharedReserveBytes},
			}
		case "linux":
			cs = []candidate{{path: "/dev/shm", reserve: dedicatedReserveBytes}}
		}
	}
	if mb, ok := reserveOverrideMB(); ok {
		for i := range cs {
			cs[i].reserve = mb << 20
		}
	}
	return cs
}

// reserveOverrideMB 解析 WB2A_RAMDISK_RESERVE_MB（正整数，上限 4096 MiB）。
func reserveOverrideMB() (int64, bool) {
	s := os.Getenv("WB2A_RAMDISK_RESERVE_MB")
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > 4096 {
		return 0, false
	}
	return n, true
}

// Invalidate 使缓存失效。写入失败时调用，下一次检测重新判断。
func Invalidate() {
	mu.Lock()
	cachedDir = ""
	cachedAt = time.Time{}
	cachedFree = 0
	mu.Unlock()
}

// Available 返回当前是否检测到可用内存盘。
func Available() bool { return Dir() != "" }

// Dir 返回可用内存盘根路径；无可用内存盘返回空串。
func Dir() string {
	dir, _ := probe()
	return dir
}

// probe 带 TTL 缓存地探测内存盘，同时返回其可用字节数。
func probe() (string, int64) {
	if os.Getenv("WB2A_RAMDISK") == "0" {
		return "", 0
	}
	mu.Lock()
	defer mu.Unlock()
	now := probeNow()
	if cachedDir != "" && now.Sub(cachedAt) < probeTTL {
		return cachedDir, cachedFree
	}
	for _, c := range candidates() {
		free, ok := freeBytes(c.path)
		if !ok || free < c.reserve {
			continue
		}
		f, err := os.CreateTemp(c.path, ".wb2api-probe-*")
		if err != nil {
			continue
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
		cachedDir, cachedAt, cachedFree = c.path, now, free
		return cachedDir, free
	}
	cachedDir, cachedAt, cachedFree = "", now, 0
	return "", 0
}

// TempFile 优先在内存盘创建临时文件；无内存盘、空间不足或创建失败时回退 targetDir。
// needBytes 为本次预计写入大小；返回 usedRAM 标明实际落点，便于调用方统计与清理。
func TempFile(targetDir, pattern string, needBytes int64) (*os.File, bool, error) {
	dir, free := probe()
	if dir != "" {
		if c := reserveFor(dir); c != nil && needBytes >= 0 && free >= *c+needBytes {
			ramDir := filepath.Join(dir, tmpSubdir)
			if err := os.MkdirAll(ramDir, 0o700); err == nil {
				if f, err := os.CreateTemp(ramDir, pattern); err == nil {
					log.Printf("[ramdisk] 临时文件写入内存盘 %s（可用 %.1f MiB）", filepath.Base(f.Name()), float64(free)/(1<<20))
					return f, true, nil
				}
			}
			Invalidate()
		}
	}
	f, err := os.CreateTemp(targetDir, pattern)
	return f, false, err
}

// CleanupStale 清理内存盘隔离目录内的残留临时文件（早于 maxAge）。
func CleanupStale(maxAge time.Duration) {
	dir := Dir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(filepath.Join(dir, tmpSubdir))
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, tmpSubdir, e.Name()))
	}
}

func reserveFor(path string) *int64 {
	for i := range extraCands {
		if extraCands[i].path == path {
			return &extraCands[i].reserve
		}
	}
	for _, c := range candidates() {
		if c.path == path {
			r := c.reserve
			return &r
		}
	}
	return nil
}
