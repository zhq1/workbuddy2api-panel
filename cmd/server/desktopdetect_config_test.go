package main

import (
	"slices"
	"testing"
)

// TC-CFG1 官方客户端占用冻结四项都只在启动装配期读取，保存后必须提示重启。
// 漏报的表现是面板说「已保存并立即生效」，实际仍按旧开关/旧周期跑。
func TestRestartRequiredIncludesDesktopDetectFields(t *testing.T) {
	current, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := ParseConfig([]byte(`{"pool":{"desktop_detect":{"enabled":false,"interval_seconds":30,"auth_file":"/custom/auth.info","proc_match":"custom"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	fields := restartRequiredFields(current, next)
	for _, want := range []string{
		"pool.desktop_detect.enabled",
		"pool.desktop_detect.interval_seconds",
		"pool.desktop_detect.auth_file",
		"pool.desktop_detect.proc_match",
	} {
		if !slices.Contains(fields, want) {
			t.Errorf("缺少需重启字段 %s，实际=%v", want, fields)
		}
	}
}

// TC-CFG2 默认值必须是开启；保存空对象不应把开关关掉（老配置兼容）。
func TestDesktopDetectDefaultEnabledAfterParse(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Pool.DesktopDetect.Enabled || cfg.Pool.DesktopDetect.IntervalSeconds != 20 {
		t.Fatalf("默认应开启且周期 20，实际=%+v", cfg.Pool.DesktopDetect)
	}
}
