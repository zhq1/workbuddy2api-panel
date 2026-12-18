package main

import (
	"os"
	"path/filepath"
)

// maybeChdirToBinaryDir 处理「双击 exe / 从任意 cwd 启动」场景：
// 未显式 -config、且当前目录没有 config.json 时，若二进制所在目录有 config.json，
// 则把工作目录切到二进制目录，让 config.json / auths/ / data/ 全部按二进制目录解析。
//
// 这样 macOS Finder 双击 wb2api（cwd 被系统设为 home）也能读到项目自带的配置与密钥，
// 不必依赖 start.command 先 cd。显式 -config 或 cwd 已有 config.json 时完全不动，
// 保持 Docker bind mount / 从项目目录启动等既有行为。
//
// binDir 由调用方传入 os.Executable() 的目录，便于测试。
func maybeChdirToBinaryDir(binDir string, cfgExplicit bool) (bool, error) {
	if cfgExplicit || binDir == "" {
		return false, nil
	}
	// cwd 已有 config.json：尊重现状（项目目录启动 / Docker bind mount / 自定义部署）
	if _, err := os.Stat("config.json"); err == nil {
		return false, nil
	}
	// 二进制目录也没有 config：交给原有「首次运行自动生成」逻辑，不切目录
	if _, err := os.Stat(filepath.Join(binDir, "config.json")); err != nil {
		return false, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false, nil
	}
	if sameDir(cwd, binDir) {
		return false, nil
	}
	if err := os.Chdir(binDir); err != nil {
		return false, err
	}
	return true, nil
}

// sameDir 比较两个路径是否指向同一目录（解析符号链接，兼容 macOS /var → /private/var）。
func sameDir(a, b string) bool {
	ca, errA := filepath.EvalSymlinks(a)
	cb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return filepath.Clean(ca) == filepath.Clean(cb)
}

// binaryDir 返回二进制所在目录；解析失败返回空串（调用方据此跳过自动切换）。
func binaryDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}
