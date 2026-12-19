package panel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cleanupUID = "aaaaaaaa-1111-2222-3333-444444444444"
const otherUID = "bbbbbbbb-1111-2222-3333-444444444444"

func writeCredFile(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(`{"auth":{"refreshToken":"plain-jwt"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// C-01 主文件 + .bak 必须一起删除（bak 含明文 refresh token）。
func TestRemoveAccountCredentialsAll(t *testing.T) {
	dir := t.TempDir()
	main := writeCredFile(t, dir, "workbuddy-"+cleanupUID+".json")
	bak := writeCredFile(t, dir, "workbuddy-"+cleanupUID+".json.bak")

	removed, errs := removeAccountCredentials(cleanupUID, main, dir)
	if len(errs) != 0 {
		t.Fatalf("errs=%v", errs)
	}
	if !exists(main) || !exists(bak) {
		if exists(main) {
			t.Fatal("主文件未删除")
		}
		if exists(bak) {
			t.Fatal("bak 未删除")
		}
	}
	if len(removed) < 2 {
		t.Fatalf("应报告至少 2 处删除, got %v", removed)
	}
}

// C-02 仅主文件存在。
func TestRemoveAccountCredentialsOnlyMain(t *testing.T) {
	dir := t.TempDir()
	main := writeCredFile(t, dir, "workbuddy-"+cleanupUID+".json")
	removed, errs := removeAccountCredentials(cleanupUID, main, dir)
	if len(errs) != 0 || exists(main) || len(removed) == 0 {
		t.Fatalf("removed=%v errs=%v mainExists=%v", removed, errs, exists(main))
	}
}

// C-03 仅 bak 存在（主文件已被外部删除）。
func TestRemoveAccountCredentialsOnlyBak(t *testing.T) {
	dir := t.TempDir()
	bak := writeCredFile(t, dir, "workbuddy-"+cleanupUID+".json.bak")
	removed, errs := removeAccountCredentials(cleanupUID, "", dir)
	if len(errs) != 0 || exists(bak) || len(removed) == 0 {
		t.Fatalf("removed=%v errs=%v bakExists=%v", removed, errs, exists(bak))
	}
}

// C-04 文件均不存在 → 幂等，无错误。
func TestRemoveAccountCredentialsIdempotent(t *testing.T) {
	dir := t.TempDir()
	removed, errs := removeAccountCredentials(cleanupUID, "", dir)
	if len(errs) != 0 || len(removed) != 0 {
		t.Fatalf("幂等删除应无错误无结果, removed=%v errs=%v", removed, errs)
	}
}

// C-05 同目录其它账号的凭据不得被误删。
func TestRemoveAccountCredentialsKeepsOtherUIDs(t *testing.T) {
	dir := t.TempDir()
	main := writeCredFile(t, dir, "workbuddy-"+cleanupUID+".json")
	other := writeCredFile(t, dir, "workbuddy-"+otherUID+".json")
	otherBak := writeCredFile(t, dir, "workbuddy-"+otherUID+".json.bak")

	if _, errs := removeAccountCredentials(cleanupUID, main, dir); len(errs) != 0 {
		t.Fatalf("errs=%v", errs)
	}
	if !exists(other) || !exists(otherBak) {
		t.Fatal("其它账号凭据被误删")
	}
}

// C-06 导入备份清单中该 uid 条目被剔除，其它账号条目保留。
func TestRemoveAccountCredentialsPrunesTransferBackup(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(dir, ".transfer-backups", "20261219-000000-test")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(backupDir, "manifest.json")
	body := `{"schema_version":1,"id":"20261219-000000-test","created_at":"x","operation":"import","entries":[
		{"uid":"` + cleanupUID + `","file":"workbuddy-` + cleanupUID + `.json","existed":false},
		{"uid":"` + otherUID + `","file":"workbuddy-` + otherUID + `.json","existed":false}]}`
	if err := os.WriteFile(manifest, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, errs := removeAccountCredentials(cleanupUID, "", dir)
	if len(errs) != 0 {
		t.Fatalf("errs=%v", errs)
	}
	foundManifest := false
	for _, p := range removed {
		if p == manifest {
			foundManifest = true
		}
	}
	if !foundManifest {
		t.Fatalf("未报告清单改写, removed=%v", removed)
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var m transferBackupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Entries) != 1 || m.Entries[0].UID != otherUID {
		t.Fatalf("清单条目不正确: %s", raw)
	}
}

// C-07 清单损坏时静默跳过，不影响凭据文件删除。
func TestRemoveAccountCredentialsBrokenManifest(t *testing.T) {
	dir := t.TempDir()
	main := writeCredFile(t, dir, "workbuddy-"+cleanupUID+".json")
	backupDir := filepath.Join(dir, ".transfer-backups", "broken")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(backupDir, "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{not json`), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, errs := removeAccountCredentials(cleanupUID, main, dir)
	if len(errs) != 0 || exists(main) {
		t.Fatalf("removed=%v errs=%v", removed, errs)
	}
	raw, _ := os.ReadFile(manifest)
	if string(raw) != `{not json` {
		t.Fatalf("损坏清单不应被改写: %s", raw)
	}
}

// C-08 非法 uid（含路径分隔符）不得越界删除。
func TestRemoveAccountCredentialsInvalidUID(t *testing.T) {
	dir := t.TempDir()
	victim := writeCredFile(t, dir, "workbuddy-keep.json")
	removed, errs := removeAccountCredentials("../../etc", victim, dir)
	if len(removed) != 0 || len(errs) == 0 || !exists(victim) {
		t.Fatalf("removed=%v errs=%v victimExists=%v", removed, errs, exists(victim))
	}
}

// C-09 目录不存在时无错误。
func TestRemoveAccountCredentialsMissingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	removed, errs := removeAccountCredentials(cleanupUID, "", dir)
	if len(removed) != 0 || len(errs) != 0 {
		t.Fatalf("removed=%v errs=%v", removed, errs)
	}
}

// C-10 清单仅含该 uid → 写回空 entries，不删别的记录字段。
func TestRemoveAccountCredentialsEmptyEntries(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(dir, ".transfer-backups", "only")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(backupDir, "manifest.json")
	body := `{"schema_version":1,"id":"only","created_at":"x","operation":"import","entries":[{"uid":"` + cleanupUID + `","file":"f","existed":false}]}`
	if err := os.WriteFile(manifest, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errs := removeAccountCredentials(cleanupUID, "", dir); len(errs) != 0 {
		t.Fatalf("errs=%v", errs)
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var m transferBackupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Entries) != 0 || m.ID != "only" || m.Operation != "import" {
		t.Fatalf("清单写回不正确: %s", raw)
	}
	if strings.Contains(string(raw), cleanupUID) {
		t.Fatalf("清单仍残留 uid: %s", raw)
	}
}
