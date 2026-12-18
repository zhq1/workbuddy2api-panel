//go:build !windows
// +build !windows

package main

import (
	"os"
	"path/filepath"
	"regexp"
)

// desktopDetectProcProbe Unix（macOS/Linux/其他）进程探测：pgrep -f 匹配
// 客户端 user-data-dir 特征，兼容新版 ~/.workbuddy/app 与经典 CodeBuddyExtension。
func desktopDetectProcProbe(cfg *Config) desktopProcProbe {
	pattern := desktopDetectProcMatch(cfg)
	if pattern == "" {
		pattern = desktopDetectProcPattern()
	}
	return desktopProcProbe{
		Command: "pgrep",
		Args:    []string{"-f", pattern},
		Parse:   func(out []byte, err error) (bool, error) { return parsePgrepResult(out, err) },
	}
}

// desktopDetectProcPattern 构造 pgrep ERE。home 做正则转义，避免路径含
// ".", "+", "(" 等字符时误匹配；用 alternation 兼容经典安装目录。
func desktopDetectProcPattern() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return desktopDetectProcPatternForHome(home)
}

// desktopDetectProcPatternForHome 抽离 home 参数便于逐实例验证转义与备选路径。
func desktopDetectProcPatternForHome(home string) string {
	if home == "" {
		return `\.workbuddy/app|CodeBuddyExtension`
	}
	return regexp.QuoteMeta(filepath.Join(home, ".workbuddy", "app")) + `|CodeBuddyExtension`
}
