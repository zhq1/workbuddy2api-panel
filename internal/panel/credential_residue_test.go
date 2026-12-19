package panel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// R-01 池外已删号：主凭证 + bak + 备份条目全清。
func TestCleanResidueFilesOrphanAll(t *testing.T) {
	dir := t.TempDir()
	uid := "uid-orphan"
	os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json"), []byte(`{"uid":"`+uid+`"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json.bak"), []byte(`{"uid":"`+uid+`"}`), 0o644)
	mkManifest(t, dir, uid)

	removed, errs := cleanResidueFiles(dir, uid, false)
	if len(errs) != 0 {
		t.Fatalf("errs=%v", errs)
	}
	if len(removed) != 3 {
		t.Fatalf("want 3 removed (json+bak+manifest), got %v", removed)
	}
	for _, n := range []string{"workbuddy-" + uid + ".json", "workbuddy-" + uid + ".json.bak"} {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Fatalf("%s 仍存在", n)
		}
	}
	if c := residueBackupCount(dir, uid); c != 0 {
		t.Fatalf("backup refs 未清: %d", c)
	}
}

// R-02 池内在用号：保留主凭证，只删 bak + 备份条目。
func TestCleanResidueFilesInPoolKeepsPrimary(t *testing.T) {
	dir := t.TempDir()
	uid := "uid-inpool"
	primary := filepath.Join(dir, "workbuddy-"+uid+".json")
	os.WriteFile(primary, []byte(`{"uid":"`+uid+`"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json.bak"), []byte(`{}`), 0o644)
	mkManifest(t, dir, uid)

	removed, errs := cleanResidueFiles(dir, uid, true)
	if len(errs) != 0 {
		t.Fatalf("errs=%v", errs)
	}
	if _, err := os.Stat(primary); err != nil {
		t.Fatalf("主凭证被误删: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "workbuddy-"+uid+".json.bak")); !os.IsNotExist(err) {
		t.Fatalf("bak 未删")
	}
	if c := residueBackupCount(dir, uid); c != 0 {
		t.Fatalf("backup refs 未清: %d", c)
	}
	if len(removed) != 2 {
		t.Fatalf("want 2 removed, got %v", removed)
	}
}

// R-03 幂等：重复清理无错误、无残留。
func TestCleanResidueFilesIdempotent(t *testing.T) {
	dir := t.TempDir()
	uid := "uid-idem"
	os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json.bak"), []byte(`{}`), 0o644)
	first, e1 := cleanResidueFiles(dir, uid, false)
	second, e2 := cleanResidueFiles(dir, uid, false)
	if len(e1) != 0 || len(e2) != 0 {
		t.Fatalf("errs=%v %v", e1, e2)
	}
	if len(first) != 1 || len(second) != 0 {
		t.Fatalf("first=%v second=%v", first, second)
	}
}

// R-04 他号保留：清 A 不动 B。
func TestCleanResidueFilesKeepsOthers(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "workbuddy-uid-a.json"), []byte(`{}`), 0o644)
	os.WriteFile(filepath.Join(dir, "workbuddy-uid-b.json"), []byte(`{}`), 0o644)
	os.WriteFile(filepath.Join(dir, "workbuddy-uid-b.json.bak"), []byte(`{}`), 0o644)
	cleanResidueFiles(dir, "uid-a", false)
	if _, err := os.Stat(filepath.Join(dir, "workbuddy-uid-b.json")); err != nil {
		t.Fatalf("他号主凭证被删: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "workbuddy-uid-b.json.bak")); err != nil {
		t.Fatalf("他号 bak 被删: %v", err)
	}
}

// R-05 非法 uid：路径分隔符 / .. / 空，全部拒绝。
func TestCleanResidueFilesInvalidUID(t *testing.T) {
	dir := t.TempDir()
	for _, uid := range []string{"", "..", ".", "a/b", `a\b`, "../outside"} {
		removed, errs := cleanResidueFiles(dir, uid, false)
		if len(removed) != 0 || len(errs) == 0 || errs[0] != "invalid uid" {
			t.Fatalf("uid=%q removed=%v errs=%v", uid, removed, errs)
		}
	}
}

// R-06 目录不存在：幂等返回空。
func TestCleanResidueFilesNoDir(t *testing.T) {
	removed, errs := cleanResidueFiles(filepath.Join(t.TempDir(), "missing"), "uid-x", false)
	if len(removed) != 0 || len(errs) != 0 {
		t.Fatalf("removed=%v errs=%v", removed, errs)
	}
}

// R-07 扫描：池内/池外标记 + 文件清单 + 备份计数。
func TestScanCredentialResidues(t *testing.T) {
	dir := t.TempDir()
	for _, uid := range []string{"uid-a", "uid-b", "uid-c"} {
		os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json"), []byte(`{}`), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "workbuddy-uid-a.json.bak"), []byte(`{}`), 0o644)
	mkManifest(t, dir, "uid-b")
	os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte(`x`), 0o644)

	list := scanCredentialResidues(dir, func(uid string) bool { return uid == "uid-a" })
	if len(list) != 3 {
		t.Fatalf("want 3 residues, got %d: %v", len(list), list)
	}
	byUID := map[string]credentialResidue{}
	for _, r := range list {
		byUID[r.UID] = r
	}
	if !byUID["uid-a"].InPool || byUID["uid-b"].InPool || byUID["uid-c"].InPool {
		t.Fatalf("in_pool 标记错误: %v", byUID)
	}
	if len(byUID["uid-a"].Files) != 2 {
		t.Fatalf("uid-a files=%v", byUID["uid-a"].Files)
	}
	if byUID["uid-b"].BackupCount != 1 {
		t.Fatalf("uid-b backup=%d", byUID["uid-b"].BackupCount)
	}
}

// R-08 扫描：仅备份清单里的 uid 也列出（文件已删干净）。
func TestScanCredentialResiduesBackupOnly(t *testing.T) {
	dir := t.TempDir()
	mkManifest(t, dir, "uid-manifest-only")
	list := scanCredentialResidues(dir, nil)
	if len(list) != 1 || list[0].UID != "uid-manifest-only" || list[0].BackupCount != 1 {
		t.Fatalf("list=%v", list)
	}
	if len(list[0].Files) != 0 {
		t.Fatalf("files 应为空: %v", list[0].Files)
	}
}

// R-09 扫描：空目录返回空。
func TestScanCredentialResiduesEmpty(t *testing.T) {
	list := scanCredentialResidues(t.TempDir(), nil)
	if len(list) != 0 {
		t.Fatalf("list=%v", list)
	}
}

// R-10 清单损坏：跳过不误删。
func TestCleanResidueFilesBadManifest(t *testing.T) {
	dir := t.TempDir()
	uid := "uid-bad"
	os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json.bak"), []byte(`{}`), 0o644)
	root := filepath.Join(dir, ".transfer-backups", "bad")
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(root, "manifest.json"), []byte(`not-json`), 0o644)

	removed, errs := cleanResidueFiles(dir, uid, false)
	if len(errs) != 0 || len(removed) != 1 {
		t.Fatalf("removed=%v errs=%v", removed, errs)
	}
}

func mkManifest(t *testing.T, dir, uid string) {
	t.Helper()
	root := filepath.Join(dir, ".transfer-backups", "bak-"+uid)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	m := transferBackupManifest{
		SchemaVersion: 1,
		Entries: []transferBackupEntry{{
			UID: uid, File: "workbuddy-" + uid + ".json", Existed: true,
		}},
	}
	raw, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}
