package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 覆盖矩阵（双击 exe 自动切二进制目录）：
// C1 显式 -config            → 不切换
// C2 binDir 空               → 不切换
// C3 cwd 有 config.json     → 不切换（项目目录/Docker bind mount）
// C4 binDir 无 config.json  → 不切换（交回首次自动生成逻辑）
// C5 cwd == binDir          → 不切换（已在二进制目录）
// C6 cwd 无 + binDir 有     → 切换到 binDir
// C7 切换后相对路径解析正确  → config/auths/data 落在 binDir
func TestMaybeChdirToBinaryDir(t *testing.T) {
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()

	writeCfg := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		id          string
		scene       string
		input       string // 说明
		setupCwdCfg bool
		setupBinCfg bool
		emptyBin    bool
		cfgExplicit bool
		sameDir     bool
		wantSwitch  bool
		target      string // 覆盖目标
	}{
		{"C1", "显式 -config", "cfgExplicit=true", true, true, false, true, false, false, "显式指定优先，尊重用户路径"},
		{"C2", "binDir 空", "binDir=\"\"", false, false, true, false, false, false, "os.Executable 失败时安全跳过"},
		{"C3", "cwd 已有 config", "cwd/config.json 存在", true, true, false, false, false, false, "项目目录/Docker 启动行为不变"},
		{"C4", "binDir 无 config", "binDir 无 config.json", false, false, false, false, false, false, "首次运行交回自动生成逻辑"},
		{"C5", "cwd==binDir", "同目录", false, true, false, false, true, false, "已是二进制目录则无需 chdir"},
		{"C6", "cwd 无 + binDir 有", "典型双击场景", false, true, false, false, false, true, "双击 exe 读对配置"},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			cwdDir := t.TempDir()
			binDir := cwdDir
			if !tc.sameDir {
				binDir = t.TempDir()
			}
			if tc.setupCwdCfg {
				writeCfg(t, cwdDir)
			}
			if tc.setupBinCfg {
				writeCfg(t, binDir)
			}
			if err := os.Chdir(cwdDir); err != nil {
				t.Fatal(err)
			}
			bin := binDir
			if tc.emptyBin {
				bin = ""
			}

			got, err := maybeChdirToBinaryDir(bin, tc.cfgExplicit)
			if err != nil {
				t.Fatalf("实际: err=%v (%s)", err, tc.target)
			}
			if got != tc.wantSwitch {
				t.Errorf("实际: switch=%v, 预期=%v (%s)", got, tc.wantSwitch, tc.target)
			}
			now, _ := os.Getwd()
			wantDir := cwdDir
			if tc.wantSwitch {
				wantDir = binDir
			}
			if !sameDir(now, wantDir) {
				t.Errorf("实际: cwd=%s, 预期=%s (%s)", now, wantDir, tc.target)
			}
		})
	}
}

// C7：切换后相对路径 config/auths/data 均落在二进制目录
func TestMaybeChdirToBinaryDir_RelativePaths(t *testing.T) {
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()

	cwdDir := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "config.json"), []byte(`{"api_key":"test-placeholder"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(binDir, "auths"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(binDir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwdDir); err != nil {
		t.Fatal(err)
	}

	got, err := maybeChdirToBinaryDir(binDir, false)
	if err != nil || !got {
		t.Fatalf("实际: switch=%v err=%v, 预期 switch=true", got, err)
	}
	for _, rel := range []string{"config.json", "auths", "data"} {
		if _, err := os.Stat(rel); err != nil {
			t.Errorf("实际: %s 不可见 (%v), 预期落在二进制目录", rel, err)
		}
	}
}
