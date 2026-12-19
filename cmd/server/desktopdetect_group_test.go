package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeAuthFixture 写一个最小认证文件；uid 为空表示"已登出"；损坏内容单独写。
func writeAuthFixture(t *testing.T, dir, name, uid string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	body := fmt.Sprintf(`{"account":{"uid":%q},"auth":{"expiresAt":%d,"lastRefreshTime":%d}}`,
		uid, time.Now().Add(24*time.Hour).UnixMilli(), time.Now().UnixMilli())
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// D1/D2/D6：新版目录有有效 uid 时，经典目录的历史会话不得胜出（即便其 expiresAt 未过期）。
func TestDesktopReadActiveUIDPrefersNewDir(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "new")
	classicDir := filepath.Join(root, "classic")
	newF := writeAuthFixture(t, newDir, "workbuddy-desktop.info", "uid-current")
	classicF := writeAuthFixture(t, classicDir, "workbuddy-desktop.info", "uid-history")

	// 让经典文件 mtime 更新，验证不是靠 mtime 取胜，而是靠目录优先级。
	future := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(classicF, future, future); err != nil {
		t.Fatal(err)
	}

	d := &desktopHoldDetector{authFiles: []string{newF, classicF}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "uid-current" {
		t.Fatalf("应取新版目录 uid-current, got uid=%q err=%v", uid, err)
	}
}

// D3：新版文件存在但损坏 → fail-safe 返回错误，绝不降级读经典目录历史会话。
func TestDesktopReadActiveUIDNoFallbackOnCorrupt(t *testing.T) {
	root := t.TempDir()
	newF := writeAuthFixture(t, filepath.Join(root, "new"), "workbuddy-desktop.info", "uid-current")
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-history")
	if err := os.WriteFile(newF, []byte(`{"account":`), 0o644); err != nil {
		t.Fatal(err)
	}

	d := &desktopHoldDetector{authFiles: []string{newF, classicF}}
	uid, err := d.readActiveUID()
	if err == nil {
		t.Fatalf("损坏应返回错误保持现状（不降级），got uid=%q err=nil", uid)
	}
	if uid != "" {
		t.Fatalf("损坏时不应返回 uid，got %q", uid)
	}
}

// D3b：新版文件有效但 uid 空（确定登出）→ 返回空 uid 且不降级，全解冻。
func TestDesktopReadActiveUIDNoFallbackOnLogout(t *testing.T) {
	root := t.TempDir()
	newF := writeAuthFixture(t, filepath.Join(root, "new"), "workbuddy-desktop.info", "")
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-history")

	d := &desktopHoldDetector{authFiles: []string{newF, classicF}}
	uid, err := d.readActiveUID()
	if err != nil {
		t.Fatalf("确定登出不应报错, err=%v", err)
	}
	if uid != "" {
		t.Fatalf("确定登出不应降级读历史账号, got %q", uid)
	}
}

// D4：新版目录完全无文件 → 才允许降级到经典目录。
func TestDesktopReadActiveUIDFallbackWhenAbsent(t *testing.T) {
	root := t.TempDir()
	newF := filepath.Join(root, "new", "workbuddy-desktop.info") // 不创建
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-history")

	d := &desktopHoldDetector{authFiles: []string{newF, classicF}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "uid-history" {
		t.Fatalf("新版目录不存在应降级, got uid=%q err=%v", uid, err)
	}
}

// D9（回归）：新版目录存在但 auth 文件被登出清理，经典目录残留未过期历史会话
// → 必须返回空 uid，不得降级冻结历史账号。对应 2026-12-19 09:40:53 登出后
// 09:41:08 网关误冻唐(d806c7bf) 的事故。
func TestDesktopReadActiveUIDNoFallbackWhenNewDirEmpty(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "new")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	newF := filepath.Join(newDir, "workbuddy-desktop.info") // 目录存在，文件已删除
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-history")

	d := &desktopHoldDetector{authFiles: []string{newF, classicF}}
	uid, err := d.readActiveUID()
	if err != nil {
		t.Fatalf("登出清理不应报错, err=%v", err)
	}
	if uid != "" {
		t.Fatalf("新版目录存在但文件被删时不得降级读历史账号, got %q", uid)
	}
}

// D10：新版文件删除后重新登录 → 同一 detector 能读到新 uid（缓存不污染恢复路径）。
func TestDesktopReadActiveUIDRecoversAfterLogout(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "new")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	newF := filepath.Join(newDir, "workbuddy-desktop.info")
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-history")

	d := &desktopHoldDetector{authFiles: []string{newF, classicF}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "" {
		t.Fatalf("登出态期望空 uid, got uid=%q err=%v", uid, err)
	}

	writeAuthFixture(t, newDir, "workbuddy-desktop.info", "uid-current")
	uid, err = d.readActiveUID()
	if err != nil || uid != "uid-current" {
		t.Fatalf("重新登录后应读到新 uid, got uid=%q err=%v", uid, err)
	}
}

// D11：经典目录存在但无文件（且新版目录不存在）→ 空 uid、无错误。
func TestDesktopReadActiveUIDClassicDirEmpty(t *testing.T) {
	root := t.TempDir()
	classicDir := filepath.Join(root, "classic")
	if err := os.MkdirAll(classicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	d := &desktopHoldDetector{authFiles: []string{
		filepath.Join(root, "new", "workbuddy-desktop.info"),
		filepath.Join(classicDir, "workbuddy-desktop.info"),
	}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "" {
		t.Fatalf("经典目录空应空 uid 无错误, got uid=%q err=%v", uid, err)
	}
}

// D5：全部无文件 → 空 uid、无错误。
func TestDesktopReadActiveUIDNoFiles(t *testing.T) {
	root := t.TempDir()
	d := &desktopHoldDetector{authFiles: []string{
		filepath.Join(root, "new", "workbuddy-desktop.info"),
		filepath.Join(root, "classic", "workbuddy-desktop.info"),
	}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "" {
		t.Fatalf("无文件应空 uid 无错误, got uid=%q err=%v", uid, err)
	}
}

// D6：同目录 default + ai 双文件，按 mtime 取最新。
func TestDesktopReadActiveUIDSameDirNewest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	older := writeAuthFixture(t, dir, "workbuddy-desktop.info", "uid-older")
	newer := writeAuthFixture(t, dir, "workbuddy-desktop-ai.info", "uid-newer")
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(older, past, past); err != nil {
		t.Fatal(err)
	}
	d := &desktopHoldDetector{authFiles: []string{older, newer}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "uid-newer" {
		t.Fatalf("同目录应取 mtime 最新, got uid=%q err=%v", uid, err)
	}
}

// D7：显式单文件（authFiles 长度 1）正常工作。
func TestDesktopReadActiveUIDSingleFile(t *testing.T) {
	f := writeAuthFixture(t, t.TempDir(), "custom.info", "uid-single")
	d := &desktopHoldDetector{authFiles: []string{f}}
	uid, err := d.readActiveUID()
	if err != nil || uid != "uid-single" {
		t.Fatalf("单文件应正常, got uid=%q err=%v", uid, err)
	}
}

// D8：添加账户检测同样不得降级读经典目录历史会话。
func TestAddedAuthCurrentAuthNoFallback(t *testing.T) {
	root := t.TempDir()
	newF := writeAuthFixture(t, filepath.Join(root, "new"), "workbuddy-desktop.info", "uid-history-2")
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-old")
	if err := os.WriteFile(newF, []byte(`not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &addedAccountDetector{authFiles: []string{newF, classicF}}
	uid, _, err := d.currentAuth()
	if err != nil || uid != "" {
		t.Fatalf("新版损坏不得降级读历史账号, got uid=%q err=%v", uid, err)
	}

	// 新版目录不存在时允许降级。
	missing := filepath.Join(root, "absent", "workbuddy-desktop.info")
	d2 := &addedAccountDetector{authFiles: []string{missing, classicF}}
	uid2, _, err := d2.currentAuth()
	if err != nil || uid2 != "uid-old" {
		t.Fatalf("新版目录不存在应降级, got uid=%q err=%v", uid2, err)
	}
}

// D12（回归）：添加账户检测遇到「新版目录存在但 auth 文件被登出清理」时，
// 不得降级读经典目录残留历史会话，避免新账户被误判为占用。
func TestAddedAuthCurrentAuthNoFallbackWhenNewDirEmpty(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "new")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	newF := filepath.Join(newDir, "workbuddy-desktop.info") // 目录存在，文件已删除
	classicF := writeAuthFixture(t, filepath.Join(root, "classic"), "workbuddy-desktop.info", "uid-old")

	d := &addedAccountDetector{authFiles: []string{newF, classicF}}
	uid, _, err := d.currentAuth()
	if err != nil || uid != "" {
		t.Fatalf("新版目录空不得降级读历史账号, got uid=%q err=%v", uid, err)
	}
}
