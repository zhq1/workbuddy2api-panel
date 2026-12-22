package ramdisk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withCands(t *testing.T, cs ...candidate) {
	t.Helper()
	old := extraCands
	extraCands = append([]candidate{}, cs...)
	Invalidate()
	t.Cleanup(func() {
		extraCands = old
		Invalidate()
	})
}

// RD-01: 有可用内存盘 → 临时文件落内存盘。
func TestTempFileUsesRAMWhenAvailable(t *testing.T) {
	ram := t.TempDir()
	disk := t.TempDir()
	withCands(t, candidate{path: ram, reserve: 0})

	f, usedRAM, err := TempFile(disk, ".wb2api-test-*", 1)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)

	if !usedRAM {
		t.Fatal("expected RAM temp file")
	}
	if !strings.HasPrefix(name, filepath.Join(ram, tmpSubdir)) {
		t.Fatalf("unexpected path: %s", name)
	}
	if _, err := os.Stat(filepath.Join(disk, filepath.Base(name))); err == nil {
		t.Fatal("disk should not receive temp file")
	}
}

// RD-02: 无内存盘 → 回退磁盘，行为与旧版一致。
func TestTempFileFallsBackWithoutRAM(t *testing.T) {
	disk := t.TempDir()
	withCands(t)

	f, usedRAM, err := TempFile(disk, ".wb2api-fallback-*", 1)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)

	if usedRAM {
		t.Fatal("expected disk fallback")
	}
	if filepath.Dir(name) != disk {
		t.Fatalf("expected disk dir, got %s", name)
	}
}

// RD-03: 内存盘存在但剩余不足 / 不可写 → 回退磁盘。
func TestTempFileFallsBackOnInsufficientHeadroom(t *testing.T) {
	ram := t.TempDir()
	disk := t.TempDir()
	withCands(t, candidate{path: ram, reserve: 1 << 40}) // 1 TiB 保留，必然不足

	f, usedRAM, err := TempFile(disk, ".wb2api-headroom-*", 1)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if usedRAM {
		t.Fatal("should fall back when headroom insufficient")
	}
}

// RD-04: 内存盘运行中消失 → Invalidate 后回退磁盘，无错误。
func TestTempFileFallsBackWhenRAMDisappears(t *testing.T) {
	ram := t.TempDir()
	disk := t.TempDir()
	withCands(t, candidate{path: ram, reserve: 0})

	if !Available() {
		t.Fatal("RAM should be available initially")
	}
	_ = os.RemoveAll(ram)
	Invalidate()
	if Available() {
		t.Fatal("RAM should be unavailable after removal")
	}

	f, usedRAM, err := TempFile(disk, ".wb2api-gone-*", 1)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if usedRAM {
		t.Fatal("should fall back to disk")
	}
}

// RD-05: WB2A_RAMDISK=0 强制关闭。
func TestDisableByEnv(t *testing.T) {
	ram := t.TempDir()
	withCands(t, candidate{path: ram, reserve: 0})
	t.Setenv("WB2A_RAMDISK", "0")
	if Available() {
		t.Fatal("env=0 should disable RAM")
	}
}

// RD-06: needBytes 超过内存盘余量 → 回退磁盘。
func TestTempFileRespectsNeedBytes(t *testing.T) {
	ram := t.TempDir()
	disk := t.TempDir()
	withCands(t, candidate{path: ram, reserve: 0})

	f, usedRAM, err := TempFile(disk, ".wb2api-need-*", 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if usedRAM {
		t.Fatal("should fall back for oversized write")
	}
}

// RD-07: CleanupStale 只清理过期残留，不动新文件。
func TestCleanupStale(t *testing.T) {
	ram := t.TempDir()
	withCands(t, candidate{path: ram, reserve: 0})
	sub := filepath.Join(ram, tmpSubdir)
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(sub, ".wb2api-old")
	fresh := filepath.Join(sub, ".wb2api-fresh")
	_ = os.WriteFile(old, []byte("x"), 0o600)
	_ = os.WriteFile(fresh, []byte("x"), 0o600)
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(old, oldTime, oldTime)

	CleanupStale(1 * time.Hour)
	if _, err := os.Stat(old); err == nil {
		t.Fatal("stale file should be removed")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh file should survive")
	}
}
