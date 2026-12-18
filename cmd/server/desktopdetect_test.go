package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// TC-D4 认证文件解析：正常 uid、token 过期、uid 空、损坏 JSON、无 expiresAt 逐实例。
func TestDesktopReadActiveUID(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"正常", `{"account":{"uid":"u-login"},"auth":{"expiresAt":9999999999999}}`, "u-login"},
		{"token 过期", `{"account":{"uid":"u-expired"},"auth":{"expiresAt":1}}`, ""},
		{"uid 空", `{"account":{"uid":""},"auth":{"expiresAt":9999999999999}}`, ""},
		{"无 expiresAt 字段", `{"account":{"uid":"u-noexp"}}`, "u-noexp"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fp := filepath.Join(t.TempDir(), "auth.info")
			if err := os.WriteFile(fp, []byte(c.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			d := &desktopHoldDetector{authFile: fp}
			got, err := d.readActiveUID()
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("uid=%q want %q", got, c.want)
			}
		})
	}
}

// TC-C1 mtime 缓存：文件未改时第二次读取不真正读盘（篡改内容但保持 mtime，仍返回缓存）。
func TestDesktopReadActiveUIDMtimeCache(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "auth.info")
	raw := `{"account":{"uid":"u-cached"},"auth":{"expiresAt":9999999999999}}`
	if err := os.WriteFile(fp, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &desktopHoldDetector{authFiles: []string{fp}}
	first, err := d.readActiveUID()
	if err != nil || first != "u-cached" {
		t.Fatalf("首次读取 uid=%q err=%v", first, err)
	}
	// 保持 mtime 不变改写内容为别的 uid（模拟无变化场景不应重新解析）。
	st, _ := os.Stat(fp)
	changed := `{"account":{"uid":"u-changed"},"auth":{"expiresAt":9999999999999}}`
	if err := os.WriteFile(fp, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(fp, st.ModTime(), st.ModTime())
	second, err := d.readActiveUID()
	if err != nil || second != "u-cached" {
		t.Fatalf("mtime 未变应返回缓存 uid=%q err=%v", second, err)
	}
	// mtime 变化后重新读取到新值。
	future := time.Now().Add(time.Hour)
	os.Chtimes(fp, future, future)
	third, err := d.readActiveUID()
	if err != nil || third != "u-changed" {
		t.Fatalf("mtime 变化应重读 uid=%q err=%v", third, err)
	}
}

// TC-E1 损坏 JSON：返回错误（调用方 fail-safe 保持现状）。
func TestDesktopReadActiveUIDCorrupt(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "auth.info")
	if err := os.WriteFile(fp, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &desktopHoldDetector{authFile: fp}
	if _, err := d.readActiveUID(); err == nil {
		t.Fatal("损坏 JSON 应返回错误")
	}
}

// TC-D1/D2 端到端 tick 同步：命中 uid 冻结、空 uid 全解冻（不依赖真实进程探测）。
func TestDesktopTickAppliesAndClears(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "auth.info")
	raw := `{"account":{"uid":"held"},"auth":{"expiresAt":9999999999999}}`
	if err := os.WriteFile(fp, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	p.Add(&auth.Auth{UID: "free", AccessToken: "b"})
	d := &desktopHoldDetector{pool: p, authFile: fp}

	uid, err := d.readActiveUID()
	if err != nil {
		t.Fatal(err)
	}
	d.applyActive(map[string]bool{uid: true})
	if !p.DesktopHeld("held") || p.DesktopHeld("free") {
		t.Fatal("应仅冻结 held")
	}
	// 客户端退出：空集合全解冻。
	d.applyActive(nil)
	if p.DesktopHeld("held") {
		t.Fatal("空集合应全解冻")
	}
}

// TC-S1–S3 tick 进程门控：探测失败保持现状；未运行解冻；在线冻结。
func TestDesktopTickProcessGate(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "auth.info")
	if err := os.WriteFile(fp, []byte(`{"account":{"uid":"held"},"auth":{"expiresAt":9999999999999}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	probe := desktopProcProbe{
		Command: "fake",
		Parse: func(out []byte, err error) (bool, error) {
			if err != nil {
				return false, err
			}
			return bytes.Equal(out, []byte("on")), nil
		},
	}
	state := []byte("off")
	d := &desktopHoldDetector{pool: p, authFiles: []string{fp}, probe: probe}
	old := desktopProcRunner
	defer func() { desktopProcRunner = old }()
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return state, nil }

	// 未运行：解冻。
	d.tick()
	if p.DesktopHeld("held") {
		t.Fatal("客户端未运行应解冻")
	}
	// 在线：冻结。
	state = []byte("on")
	d.tick()
	if !p.DesktopHeld("held") {
		t.Fatal("客户端在线且 uid 命中应冻结")
	}
	// 探测命令失败：保持冻结（fail-safe）。
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return nil, errors.New("boom") }
	d.tick()
	if !p.DesktopHeld("held") {
		t.Fatal("进程探测失败不应解冻")
	}
	if !strings.Contains(d.cache.lastWarnText, "进程检测失败") {
		t.Fatal("探测失败应记录去重 WARN")
	}
}

// TC-F1 默认值与周期钳制：默认启用、周期 20、无路径/进程覆写；非法周期回落 20。
func TestDesktopDetectDefaultsAndNormalize(t *testing.T) {
	cfg := Default()
	if !cfg.Pool.DesktopDetect.Enabled || cfg.Pool.DesktopDetect.IntervalSeconds != 20 ||
		cfg.Pool.DesktopDetect.AuthFile != "" || cfg.Pool.DesktopDetect.ProcMatch != "" {
		t.Fatalf("默认值错误: %+v", cfg.Pool.DesktopDetect)
	}
	for _, bad := range []int{0, -1, 301} {
		cfg.Pool.DesktopDetect.IntervalSeconds = bad
		if err := cfg.normalize(); err != nil {
			t.Fatal(err)
		}
		if cfg.Pool.DesktopDetect.IntervalSeconds != 20 {
			t.Errorf("周期 %d 应回落 20，实际 %d", bad, cfg.Pool.DesktopDetect.IntervalSeconds)
		}
	}
}

// TC-A7 认证文件路径解析：显式配置优先且覆盖平台默认；留空走候选列表。
func TestDesktopDetectAuthFileResolution(t *testing.T) {
	cfg := Default()
	cfg.Pool.DesktopDetect.AuthFile = "/custom/auth.info"
	got := desktopDetectAuthFiles(cfg)
	if len(got) != 1 || got[0] != "/custom/auth.info" {
		t.Errorf("显式路径应唯一优先: %v", got)
	}
	cfg.Pool.DesktopDetect.AuthFile = ""
	files := desktopDetectAuthFiles(cfg)
	if len(files) == 0 {
		t.Fatal("平台默认候选不应为空")
	}
	found := false
	for _, f := range files {
		if filepath.Base(f) == "workbuddy-desktop.info" && filepath.IsAbs(f) {
			found = true
		}
	}
	if !found {
		t.Errorf("默认列表应含 home/平台目录下绝对路径认证文件: %v", files)
	}
}

// TC-A1–A6 三端默认候选路径：按当前 GOOS 验证新路径与经典路径均被覆盖。
func TestDesktopDefaultAuthFilePathsByPlatform(t *testing.T) {
	has := func(paths []string, suffix string) bool {
		want := filepath.FromSlash(suffix)
		for _, p := range paths {
			if strings.HasSuffix(p, want) {
				return true
			}
		}
		return false
	}
	home, _ := os.UserHomeDir()
	paths := desktopDefaultAuthFilePaths()
	switch runtime.GOOS {
	case "darwin":
		if !has(paths, ".workbuddy/auth/workbuddy-desktop.info") {
			t.Errorf("macOS 新版路径缺失: %v", paths)
		}
		if home != "" && !has(paths, "Library/Application Support/CodeBuddyExtension/Data/Public/auth/workbuddy-desktop.info") {
			t.Errorf("macOS 经典路径缺失: %v", paths)
		}
	case "windows":
		local, roaming := filepath.Join(t.TempDir(), "Local"), filepath.Join(t.TempDir(), "Roaming")
		t.Setenv("LOCALAPPDATA", local)
		t.Setenv("APPDATA", roaming)
		paths = desktopDefaultAuthFilePaths()
		if !has(paths, filepath.Join(local, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info")) {
			t.Errorf("Windows LOCALAPPDATA 经典路径缺失: %v", paths)
		}
		if !has(paths, filepath.Join(roaming, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info")) {
			t.Errorf("Windows APPDATA 经典路径缺失: %v", paths)
		}
	case "linux":
		xdg := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", xdg)
		paths = desktopDefaultAuthFilePaths()
		if !has(paths, filepath.Join(xdg, "CodeBuddyExtension", "Data", "Public", "auth", "workbuddy-desktop.info")) {
			t.Errorf("Linux XDG_CONFIG_HOME 路径缺失: %v", paths)
		}
		t.Setenv("XDG_CONFIG_HOME", "")
		paths = desktopDefaultAuthFilePaths()
		if !has(paths, ".config/CodeBuddyExtension/Data/Public/auth/workbuddy-desktop.info") {
			t.Errorf("Linux ~/.config 回落路径缺失: %v", paths)
		}
	default:
		t.Skip("当前平台无专属经典路径断言")
	}
}

// TC-A8/A9/P9 多候选：mtime 最新有效 uid 胜出；更新但损坏的候选跳过；过期候选不算在用。
func TestDesktopMultiCandidateNewestValidUID(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "workbuddy-desktop.info")
	mid := filepath.Join(dir, "workbuddy-desktop-ai.info")
	newer := filepath.Join(dir, "workbuddy-desktop-ai-new.info")
	base := time.Now().Add(-3 * time.Hour)
	write := func(path, raw string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	valid := func(uid string) string {
		return `{"account":{"uid":"` + uid + `"},"auth":{"expiresAt":9999999999999}}`
	}
	write(old, valid("old"), base)
	write(mid, valid("mid"), base.Add(time.Hour))
	write(newer, "{not-json", base.Add(2*time.Hour))

	d := &desktopHoldDetector{authFiles: []string{old, mid, newer}}
	if got, err := d.readActiveUID(); err != nil || got != "mid" {
		t.Fatalf("最新且有效的 uid 应为 mid，got=%q err=%v", got, err)
	}

	// 到期候选不阻断旧候选；空 uid 写入缓存后再读仍为空。
	expired := filepath.Join(dir, "expired.info")
	write(expired, `{"account":{"uid":"exp"},"auth":{"expiresAt":1}}`, base.Add(3*time.Hour))
	d2 := &desktopHoldDetector{authFiles: []string{expired}}
	if got, err := d2.readActiveUID(); err != nil || got != "" {
		t.Fatalf("过期 token 应视为未登录，got=%q err=%v", got, err)
	}
}

// TC-A10 无任何候选文件：返回空 uid，不报错（可安全全解冻）。
func TestDesktopNoAuthFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "not-there.info")
	d := &desktopHoldDetector{authFiles: []string{missing}}
	got, err := d.readActiveUID()
	if err != nil || got != "" {
		t.Fatalf("无认证文件应返回空 uid，got=%q err=%v", got, err)
	}
}

// TC-G5c：首检信号。只有拿到确定结论才返回 true，调用方据此放行 holdReady。
// 探测失败 / 认证文件损坏时必须返回 false 且不误解冻。
func TestDesktopTickReadySignal(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "auth.info")
	good := `{"account":{"uid":"held"},"auth":{"expiresAt":9999999999999}}`
	if err := os.WriteFile(fp, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	probe := desktopProcProbe{
		Command: "fake",
		Parse: func(out []byte, err error) (bool, error) {
			if err != nil {
				return false, err
			}
			return bytes.Equal(out, []byte("on")), nil
		},
	}
	d := &desktopHoldDetector{pool: p, authFiles: []string{fp}, probe: probe}
	old := desktopProcRunner
	defer func() { desktopProcRunner = old }()

	// 1) 进程探测失败 → 未就绪，冻结态不动。
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return nil, errors.New("boom") }
	if d.tick() {
		t.Fatal("探测失败不应报告就绪")
	}
	if p.DesktopHeld("held") {
		t.Fatal("探测失败不应产生冻结")
	}

	// 2) 客户端未运行 → 确定结论，就绪且全解冻。
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return []byte("off"), nil }
	if !d.tick() {
		t.Fatal("客户端未运行应报告就绪")
	}
	if p.DesktopHeld("held") {
		t.Fatal("客户端未运行应解冻")
	}

	// 3) 在线且 uid 命中 → 确定结论，就绪且冻结。
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return []byte("on"), nil }
	if !d.tick() {
		t.Fatal("命中应报告就绪")
	}
	if !p.DesktopHeld("held") {
		t.Fatal("命中应冻结")
	}

	// 4) 已冻结 + 认证文件损坏 → 未就绪，且不能误解冻。
	if err := os.WriteFile(fp, []byte(`{"account":`), 0o644); err != nil {
		t.Fatal(err)
	}
	d.cache = desktopHoldCache{} // 让 mtime 缓存失效，强制重读
	if d.tick() {
		t.Fatal("认证文件损坏不应报告就绪")
	}
	if !p.DesktopHeld("held") {
		t.Fatal("认证文件损坏时不能误解冻")
	}
}
