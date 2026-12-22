package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/ramdisk"
)

func fetchWithRAMSetting(t *testing.T, env string) string {
	t.Helper()
	archive := buildUpdateArchive(t)
	sum := sha256.Sum256(archive)
	m := New("2026.11.10.1200", "o/r", "", Settings{})
	m.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive)),
			ContentLength: int64(len(archive)), Header: make(http.Header)}, nil
	})
	asset := &releaseAsset{
		Name:               "pkg.zip",
		BrowserDownloadURL: "https://github.com/o/r/releases/download/v1/pkg.zip",
		Size:               int64(len(archive)),
		Digest:             "sha256:" + hex.EncodeToString(sum[:]),
	}
	if env != "" {
		t.Setenv("WB2A_RAMDISK_DIR", env)
	} else {
		t.Setenv("WB2A_RAMDISK", "0")
	}
	ramdisk.Invalidate()
	path, cleanup, err := m.fetchAsset(context.Background(), asset)
	if err != nil {
		t.Fatalf("fetchAsset 失败: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, archive) {
		t.Fatalf("内容不符: err=%v", err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cleanup 未删除临时文件: %s", path)
	}
	return path
}

// UP-01: 有内存盘 → 下载包优先写内存盘隔离目录，程序目录不产生 zip。
func TestFetchAssetUsesRAMDisk(t *testing.T) {
	ram := t.TempDir()
	path := fetchWithRAMSetting(t, ram)
	if !strings.HasPrefix(path, filepath.Join(ram, ".wb2api-tmp")) {
		t.Fatalf("下载包未落内存盘: %s", path)
	}
	if filepath.Dir(path) == filepath.Dir(mustExecutable(t)) {
		t.Fatal("程序目录不应产生下载临时文件")
	}
}

// UP-02: 内存盘关闭 → 回退程序目录，行为与旧版一致。
func TestFetchAssetFallsBackToDisk(t *testing.T) {
	path := fetchWithRAMSetting(t, "")
	if filepath.Dir(path) != filepath.Dir(mustExecutable(t)) {
		t.Fatalf("未回退程序目录: %s", path)
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return exe
	}
	return real
}
