package panel

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestPlatformLaunchFiles 逐平台启动文件存在性与关键内容断言。
// 覆盖：macOS 既有 command、Linux sh + systemd、Windows bat/ps1、Docker compose。
// 每个平台独立用例，缺一即失败——避免「只验 mac 就声称多端可用」。
func TestPlatformLaunchFiles(t *testing.T) {
	root := findRepoRoot(t)
	cases := []struct {
		id, file string
		needs    []string
	}{
		{"MAC-01", "start.command", []string{"#!/bin/bash", "wb2api", "config.json", "panel/"}},
		{"MAC-02", "stop.command", []string{"#!/bin/bash", "wb2api.pid", "kill"}},
		{"LNX-01", "start.sh", []string{"#!/usr/bin/env bash", "go build", "nohup", "wb2api.pid", "panel/"}},
		{"LNX-02", "stop.sh", []string{"#!/usr/bin/env bash", "wb2api.pid", "kill"}},
		{"LNX-03", "deploy/systemd/wb2api.service", []string{"[Unit]", "[Service]", "ExecStart=", "Restart=", "KillSignal=SIGTERM", "[Install]"}},
		{"WIN-01", "start.ps1", []string{"Start-Process", "wb2api.exe", "Get-NetTCPConnection", "config.json"}},
		{"WIN-02", "stop.ps1", []string{"Stop-Process", "wb2api.pid", "Get-NetTCPConnection"}},
		{"WIN-03", "start.bat", []string{"powershell.exe", "start.ps1", "ExecutionPolicy Bypass"}},
		{"WIN-04", "stop.bat", []string{"powershell.exe", "stop.ps1", "ExecutionPolicy Bypass"}},
		{"DKR-01", "Dockerfile", []string{"FROM golang:", "CGO_ENABLED=0", "HEALTHCHECK", "ENTRYPOINT"}},
		{"DKR-02", "docker-compose.yml", []string{"build:", "context: .", "WB2A_LISTEN=0.0.0.0", "8766:8766"}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			p := filepath.Join(root, tc.file)
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("缺少 %s: %v", tc.file, err)
			}
			s := string(raw)
			for _, need := range tc.needs {
				if !strings.Contains(s, need) {
					t.Errorf("%s 缺少 %q", tc.file, need)
				}
			}
		})
	}
}

// TestDockerComposeBuildsLocalSource 防止改回上游镜像：
// 本 fork 的功能必须来自源码构建，默认镜像会静默丢掉这些改动。
func TestDockerComposeBuildsLocalSource(t *testing.T) {
	root := findRepoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "build:") || !strings.Contains(s, "context: .") {
		t.Fatal("compose 默认必须从源码构建")
	}
	// image 只允许以注释形式出现（可选回退），不能是生效的顶层键。
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "image:") {
			t.Fatalf("compose 含生效的 image 键，会覆盖本地构建: %s", trimmed)
		}
	}
}

// TestLaunchScriptExecutable Unix 启停脚本必须有可执行位（Windows bat 不需要）。
func TestLaunchScriptExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不检查 POSIX 可执行位")
	}
	root := findRepoRoot(t)
	for _, name := range []string{"start.sh", "stop.sh", "start.command", "stop.command"} {
		st, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if st.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s 缺少可执行位: %v", name, st.Mode().Perm())
		}
	}
}

// TestShellVariableBoundary 防 bash 3.2（macOS 自带）把 "$VAR中文" 整个当变量名。
// 这类 bug 只在「命中该分支」时炸，正常启动路径测不出来。
func TestShellVariableBoundary(t *testing.T) {
	root := findRepoRoot(t)
	for _, name := range []string{"start.sh", "stop.sh", "start.command", "stop.command", "login.sh", "signin.sh", "credit.sh"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("读取 %s: %v", name, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			for j := 0; j < len(line)-1; j++ {
				if line[j] != '$' || j+1 >= len(line) {
					continue
				}
				c := line[j+1]
				if c != '_' && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
					continue
				}
				k := j + 1
				for k < len(line) && (line[k] == '_' || line[k] >= '0' && line[k] <= '9' ||
					line[k] >= 'A' && line[k] <= 'Z' || line[k] >= 'a' && line[k] <= 'z') {
					k++
				}
				if k >= len(line) {
					continue
				}
				// 变量名后紧跟中文/全角标点 → bash 3.2 会连成一整个变量名。
				r := []rune(line[k:])
				if len(r) > 0 && (r[0] >= 0x4e00 && r[0] <= 0x9fff || r[0] >= 0xff00 && r[0] <= 0xffef) {
					t.Errorf("%s:%d 变量后紧跟中文字符（bash 3.2 会解析失败）: %s", name, i+1, strings.TrimSpace(line))
				}
			}
		}
	}
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("找不到仓库根（从 %s 向上 6 层）", dir)
	return ""
}

// TestLaunchScriptsRebuildOnSourceChange 防止回到「二进制存在就永不重编译」。
// 三个启动脚本必须在源码比二进制新时自动重编译；否则改完源码后启动的仍是旧程序。
func TestLaunchScriptsRebuildOnSourceChange(t *testing.T) {
	root := findRepoRoot(t)
	cases := []struct {
		id, file string
		needs    []string
		// 旧实现直接在「二进制不存在」分支内编译，源码更新后永不重编译。
		forbidden []string
	}{
		{"MAC-BUILD", "start.command",
			[]string{"[ ! -x ./wb2api ]", "need_build=1", "-newer ./wb2api", "find cmd internal", "! -name '*_test.go'", "find go.mod go.sum", "源码已更新，编译中", "go build -ldflags=", "-X main.appVersion=", "-o wb2api ./cmd/server", "编译失败，已停止启动"},
			[]string{"echo \"[BUILD] 编译中...\"\n  go build -o wb2api", "go build -o wb2api ./cmd/server || exit 1"}},
		{"LNX-BUILD", "start.sh",
			[]string{"[ ! -x ./wb2api ]", "need_build=1", "-newer ./wb2api", "find cmd internal", "! -name '*_test.go'", "find go.mod go.sum", "源码已更新，编译中", "go build -ldflags=", "-X main.appVersion=", "-o wb2api ./cmd/server", "编译失败，已停止启动"},
			[]string{"echo \"[BUILD] 编译中...\"\n  go build -o wb2api", "go build -o wb2api ./cmd/server || exit 1"}},
		{"WIN-BUILD", "start.ps1",
			[]string{"$needBuild", "Test-Path $exe", "LastWriteTimeUtc", "Filter '*.go'", "notlike '*_test.go'", "@('go.mod', 'go.sum')", "源码已更新，编译中", "go build -ldflags=", "-X main.appVersion=", "-o wb2api.exe ./cmd/server", "编译失败，已停止启动"},
			[]string{"Write-Host '[BUILD] 编译中...'\n    go build -o wb2api.exe", "Write-Error '编译失败'; exit 1"}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(root, tc.file))
			if err != nil {
				t.Fatalf("缺少 %s: %v", tc.file, err)
			}
			s := string(raw)
			for _, need := range tc.needs {
				if !strings.Contains(s, need) {
					t.Errorf("%s 缺少重编译逻辑 %q", tc.file, need)
				}
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(s, bad) {
					t.Errorf("%s 仍含旧判定 %q", tc.file, bad)
				}
			}
		})
	}
}
