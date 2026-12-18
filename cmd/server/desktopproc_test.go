package main

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

// TC-P2 Windows tasklist 解析：命中/大小写/未运行/其他进程/命令错误逐实例。
func TestParseTasklistResult(t *testing.T) {
	cases := []struct {
		name string
		out  string
		err  error
		want bool
		fail bool
	}{
		{"命中默认映像名", `"WorkBuddy.exe","1234","Console","1","50,000 K"`, nil, true, false},
		{"命中大小写不同", `"workbuddy.EXE","1234","Console","1","50,000 K"`, nil, true, false},
		{"仅其他进程", `"explorer.exe","1234","Console","1","50,000 K"`, nil, false, false},
		{"无匹配 INFO", "INFO: No tasks are running which match the specified criteria.", nil, false, false},
		{"命令错误", "", errors.New("tasklist missing"), false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseTasklistResult([]byte(c.out), c.err, "WorkBuddy.exe")
			if c.fail && err == nil {
				t.Fatal("命令错误应返回 error（fail-safe）")
			}
			if !c.fail && err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if got != c.want {
				t.Errorf("running=%v want %v", got, c.want)
			}
		})
	}
}

// TC-P4 平台探测构造：Unix=pgrep -f，Windows=tasklist /FI；proc_match 覆盖默认值。
func TestDesktopProcProbeByPlatform(t *testing.T) {
	cfg := Default()
	probe := desktopDetectProcProbe(cfg)
	switch runtime.GOOS {
	case "windows":
		if probe.Command != "tasklist" {
			t.Fatalf("Windows 应探测 tasklist，实际 %q", probe.Command)
		}
		if !containsArg(probe.Args, "IMAGENAME eq WorkBuddy.exe") {
			t.Errorf("默认映像名缺失: %v", probe.Args)
		}
	default:
		if probe.Command != "pgrep" {
			t.Fatalf("Unix 应探测 pgrep，实际 %q", probe.Command)
		}
		if !containsArg(probe.Args, "CodeBuddyExtension") {
			t.Errorf("经典安装目录兜底模式缺失: %v", probe.Args)
		}
	}
	cfg.Pool.DesktopDetect.ProcMatch = "custom-match"
	probe = desktopDetectProcProbe(cfg)
	if !containsArg(probe.Args, "custom-match") {
		t.Errorf("proc_match 覆写未生效: %v", probe.Args)
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if strings.Contains(a, want) {
			return true
		}
	}
	return false
}

// TC-P5 命令执行器注入：不依赖真机 pgrep/tasklist 也能验证探测链路。
func TestDesktopProcessRunningWithInjectedRunner(t *testing.T) {
	old := desktopProcRunner
	defer func() { desktopProcRunner = old }()
	probe := desktopProcProbe{
		Command: "fake",
		Args:    []string{"x"},
		Parse: func(out []byte, err error) (bool, error) {
			if err != nil {
				return false, err
			}
			return string(out) == "running", nil
		},
	}
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return []byte("running"), nil }
	if ok, err := desktopProcessRunning(probe); err != nil || !ok {
		t.Fatalf("在线应 true，got=%v err=%v", ok, err)
	}
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return []byte("idle"), nil }
	if ok, err := desktopProcessRunning(probe); err != nil || ok {
		t.Fatalf("未运行应 false，got=%v err=%v", ok, err)
	}
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return nil, errors.New("boom") }
	if _, err := desktopProcessRunning(probe); err == nil {
		t.Fatal("探测命令失败应返回 error")
	}
}
