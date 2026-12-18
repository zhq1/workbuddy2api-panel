//go:build !windows
// +build !windows

package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TC-P1 Unix pgrep 退出码语义：0=在跑，1=无匹配，2=系统错误 fail-safe。
func TestParsePgrepResultExitCodes(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   bool
		fail   bool
	}{
		{"退出 0 = 在线", "exit 0", true, false},
		{"退出 1 = 无匹配", "exit 1", false, false},
		{"退出 2 = 系统错误", "exit 2", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := exec.Command("sh", "-c", c.script).Run()
			got, parseErr := parsePgrepResult(nil, err)
			if c.fail && parseErr == nil {
				t.Fatal("退出码 2 应返回 error（fail-safe）")
			}
			if !c.fail && parseErr != nil {
				t.Fatalf("不应报错: %v", parseErr)
			}
			if got != c.want {
				t.Errorf("running=%v want %v", got, c.want)
			}
		})
	}
}

// TC-P3 home 含正则元字符时必须转义，且保留经典安装目录兜底。
func TestDesktopDetectProcPatternForHome(t *testing.T) {
	got := desktopDetectProcPatternForHome("/Users/a+b(c)")
	if !strings.Contains(got, `a\+b\(c\)`) {
		t.Errorf("home 正则元字符未转义: %q", got)
	}
	if !strings.Contains(got, "CodeBuddyExtension") {
		t.Errorf("经典路径兜底缺失: %q", got)
	}
	if got := desktopDetectProcPatternForHome(""); !strings.Contains(got, "CodeBuddyExtension") {
		t.Errorf("home 缺失时兜底模式错误: %q", got)
	}
}
