package safefile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWriteKeepSkipsUnchanged 内容未变时不得重写正文：临时文件 + fsync + rename
// 是真实磁盘写入，池状态 5s 一次、cachestat 5min 一次，同值覆盖本应零写盘。
func TestWriteKeepSkipsUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	body := []byte(`{"v":1}`)
	if err := WriteKeep(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	// 等一个明确的时钟差：若实现重写了文件，ModTime 必然变化（HFS+/APFS/ext4 均如此）。
	time.Sleep(10 * time.Millisecond)
	if err := WriteKeep(p, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("同内容写盘不应改动 mtime: before=%v after=%v", before.ModTime(), after.ModTime())
	}
	if got := read(t, p); !bytes.Equal(got, body) {
		t.Fatalf("正文被改坏: %s", got)
	}
	// 目录里不应残留临时文件（跳过路径根本不建临时文件）。
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".state.json.") {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
}

// TestWriteKeepBOMUnchanged 带 BOM 的同内容也应识别为未变（比较口径与 Read 一致）。
func TestWriteKeepBOMUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	body := []byte(`{"v":7}`)
	if err := os.WriteFile(p, append([]byte{0xEF, 0xBB, 0xBF}, body...), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteKeep(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("BOM 同内容不应触发写盘")
	}
}

// TestWriteKeepChangedStillWrites 内容真变化时仍走 fsync+rename，且 .bak 留上一份。
func TestWriteKeepChangedStillWrites(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	if err := WriteKeep(p, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteKeep(p, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(read(t, p))); got != `{"v":2}` {
		t.Fatalf("正文 = %s", got)
	}
	if got := strings.TrimSpace(string(read(t, Bak(p)))); got != `{"v":1}` {
		t.Fatalf(".bak = %s", got)
	}
}
