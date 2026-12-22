package panel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 公开发布版权/出处回归：转 public 后上游署名、License、校验和随产物分发，
// 不得因为「清理」而删掉上游 MIT 声明或把 fork 宣称原创。逐实例、逐文件断言。
func TestPublicReleaseAttributionArtifacts(t *testing.T) {
	root := findRepoRoot(t)
	cases := []struct {
		id, file string
		needs    []string
		forbid   []string
	}{
		{"LIC-01", "LICENSE", []string{
			"MIT License", "Sliverkiss", "linguo2625469", "misakano7545", "github.com/Sliverkiss",
		}, nil},
		{"NTC-01", "NOTICE", []string{
			"fork/衍生", "Sliverkiss/workbuddy2api", "linguo2625469/workbuddy2api-panel",
			"misakano7545/workbuddy2api-panel", "Siqi Chen", "LICENSE",
		}, nil},
		{"RDM-01", "README.md", []string{
			"增强分支", "Sliverkiss/workbuddy2api", "linguo2625469", "misakano",
		}, nil},
		{"CIC-01", ".github/workflows/binaries.yml", []string{
			"runs-on: ubuntu-latest", "cp config.example.json README.md LICENSE NOTICE",
			"sha256sum *.zip > SHA256SUMS.txt", "actions/attest-build-provenance@v2",
			"dist/SHA256SUMS.txt", "id-token: write",
		}, []string{"runs-on: ubuntu-latest-4cores", "self-hosted", "macos-", "windows-latest"}},
		{"DKR-01", "Dockerfile", []string{"COPY LICENSE NOTICE /app/"}, nil},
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
					t.Errorf("%s 缺少 %q", tc.file, need)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(s, bad) {
					t.Errorf("%s 含禁用 runner %q", tc.file, bad)
				}
			}
		})
	}
}

// 上游 remote 必须保留（只 fetch，不推送）。
// 本地开发仓库保留 misakano；CI checkout 只恢复 origin，上游出处改由
// TestPublicReleaseAttributionArtifacts 对 README/NOTICE 的断言覆盖。
func TestPublicUpstreamRemotePreserved(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(findRepoRoot(t), ".git", "config"))
	if err != nil {
		t.Skipf("no .git/config: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, `[remote "origin"]`) {
		t.Error(`.git/config 缺少 [remote "origin"]`)
	}
	if !strings.Contains(s, `[remote "misakano"]`) {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Skip("CI checkout 不恢复本地 misakano remote；上游署名由 README/NOTICE 断言")
		}
		t.Error(`.git/config 缺少 [remote "misakano"]`)
	}
}

// 产物 zip 必须含 LICENSE/NOTICE/README（pack 函数逐个文件断言，不只测首个包）。
func TestBinaryPackIncludesAttributionForEachPlatform(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(findRepoRoot(t), ".github", "workflows", "binaries.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	// 六个目标平台各一个 pack 调用；pack 是统一函数，断言其内部 COPY 列表覆盖三类署名文件。
	if !strings.Contains(s, `cp config.example.json README.md LICENSE NOTICE "$dir/"`) {
		t.Fatal("pack 未把 LICENSE/NOTICE/README 放进每个平台产物")
	}
	for _, osArch := range []string{"windows-amd64", "windows-arm64", "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		if !strings.Contains(s, "wb2api-panel-${{ env.VERSION }}-"+osArch) {
			t.Errorf("缺少平台产物 %s", osArch)
		}
	}
}
