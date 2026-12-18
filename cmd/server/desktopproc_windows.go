//go:build windows
// +build windows

package main

// desktopDetectProcProbe Windows 进程探测：tasklist 按映像名过滤，默认
// WorkBuddy.exe。不经 shell，proc_match 仅作为参数传给 /FI，无注入风险。
func desktopDetectProcProbe(cfg *Config) desktopProcProbe {
	name := desktopDetectProcMatch(cfg)
	if name == "" {
		name = "WorkBuddy.exe"
	}
	return desktopProcProbe{
		Command: "tasklist",
		Args:    []string{"/FO", "CSV", "/NH", "/FI", "IMAGENAME eq " + name},
		Parse:   func(out []byte, err error) (bool, error) { return parseTasklistResult(out, err, name) },
	}
}
