package panel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 实机冒烟工作流回归：Windows/Linux 必须在对应标准 runner 上原生构建并启动
// 真实二进制，而不是交叉编译产物。逐平台、逐断言检查，禁止 larger runner。
func TestSmokeNativeWorkflowCoversPlatforms(t *testing.T) {
	root := findRepoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "smoke-native.yml"))
	if err != nil {
		t.Fatalf("缺少 smoke-native.yml: %v", err)
	}
	s := string(raw)

	// 逐平台：runner + 二进制名 + 原生构建 + 冒烟调用。
	cases := []struct {
		id, runner, binary string
	}{
		{"WIN", "windows-latest", "wb2api.exe"},
		{"LNX", "ubuntu-latest", "wb2api"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			for _, need := range []string{tc.runner, tc.binary} {
				if !strings.Contains(s, need) {
					t.Errorf("smoke-native.yml 缺少 %s 的 %q", tc.id, need)
				}
			}
		})
	}

	// 禁止大规格/自托管 runner（公开仓红线）。
	for _, bad := range []string{"self-hosted", "ubuntu-latest-4cores", "windows-latest-4cores", "macos-14-large"} {
		if strings.Contains(s, bad) {
			t.Errorf("smoke-native.yml 含禁用 runner %q", bad)
		}
	}

	// 必须原生构建（不指定 GOOS/GOARCH）并调用脚本。
	if !strings.Contains(s, "go build -o") {
		t.Error("未原生构建二进制")
	}
	if strings.Contains(s, "GOOS=") || strings.Contains(s, "GOARCH=") {
		t.Error("实机冒烟不应交叉编译")
	}
	if !strings.Contains(s, "python scripts/smoke_native.py") {
		t.Error("未调用跨平台冒烟脚本")
	}
}

// 冒烟脚本断言矩阵：逐接口、逐状态检查，不能只测面板正常态。
func TestSmokeNativeScriptAssertions(t *testing.T) {
	root := findRepoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "scripts", "smoke_native.py"))
	if err != nil {
		t.Fatalf("缺少 smoke_native.py: %v", err)
	}
	s := string(raw)
	for _, need := range []string{
		`("panel=200", results["panel"] == 200)`,
		`("models_nokey=401", results["models_nokey"] == 401)`,
		`("models_withkey=200", results["models_withkey"] == 200)`,
		`("no panic/fatal", not bad)`,
		`("api_key present", bool(api_key))`,
		"proc.terminate()",
		"shutil.rmtree(tmp, ignore_errors=True)",
	} {
		if !strings.Contains(s, need) {
			t.Errorf("smoke_native.py 缺少断言/清理 %q", need)
		}
	}
}
