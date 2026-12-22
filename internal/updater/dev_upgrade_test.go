package updater

import (
	"runtime"
	"testing"
)

// dev 版本必须允许升级：本机 go build / 启动脚本直出的二进制是 dev，
// 不应永远卡在「无法比较版本」。同时保留真实版本/容器/托管的门禁。
func TestDevBuildUpgradable(t *testing.T) {
	cases := []struct {
		id, version string
		dev         bool
	}{
		{"DEV-01", "dev", true},
		{"DEV-02", "vdev", true},
		{"DEV-03", "2026.11.1.905", false},
		{"DEV-04", "v1.2.3", false},
		{"DEV-05", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			m := New(tc.version, "o/r", "", Settings{})
			st := m.Status()
			if st.UpgradableDev != tc.dev {
				t.Fatalf("%s UpgradableDev=%v want %v", tc.version, st.UpgradableDev, tc.dev)
			}
			// 合法版本 current_known=true；dev/非法版本为 false。
			_, versioned := parseVersion(tc.version)
			if st.CurrentKnown != versioned {
				t.Fatalf("%s CurrentKnown=%v want %v", tc.version, st.CurrentKnown, versioned)
			}
			if tc.dev && !st.CanInstall {
				t.Fatalf("%s dev build must be installable on supported platform %s/%s", tc.version, runtime.GOOS, runtime.GOARCH)
			}
			// 非法非 dev 版本（v1.2.3/空）不可安装；合法版本由平台决定。
			if !tc.dev && !versioned && st.CanInstall {
				t.Fatalf("%s illegal version must not be installable", tc.version)
			}
		})
	}
}
