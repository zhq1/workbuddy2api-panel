package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func shiftCreditTestCfg(t *testing.T) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{}
	cfg.Pool.ShiftBorrow.Enabled = true
	cfg.Pool.ShiftBorrow.CreditSnapshotEnabled = true
	cfg.Pool.ShiftBorrow.CreditSnapshotMaxAgeMinutes = 30
	cfg.Pool.ShiftBorrow.ShiftDir = dir
	return cfg, dir
}

func writeShiftCreditFixtures(t *testing.T, dir, snaps, links string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "credit_usage_snapshots.json"), []byte(snaps), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session_links.json"), []byte(links), 0o600); err != nil {
		t.Fatal(err)
	}
}

const shiftCreditLinks = `{"version":1,"groups":[{"members":[
 {"accountId":"acct-a","uid":"uid-a"},{"accountId":"acct-b","uid":"uid-b"}
]}]}`

// SC-01/SC-02/SC-06：accountId→uid 精确映射，取最新快照，浮点取非负整数。
func TestShiftCreditReaderMapsAndReturnsLatest(t *testing.T) {
	cfg, dir := shiftCreditTestCfg(t)
	now := time.Now().UnixMilli()
	snaps := `[{"accountId":"acct-a","remaining":181.76,"total":4755.0,"ts":` + strconv.FormatInt(now-1000, 10) + `},
{"accountId":"acct-a","remaining":334.09,"total":3915.0,"ts":` + strconv.FormatInt(now, 10) + `},
{"accountId":"acct-b","remaining":247.05,"total":9294.0,"ts":` + strconv.FormatInt(now, 10) + `}]`
	writeShiftCreditFixtures(t, dir, snaps, shiftCreditLinks)
	r := newShiftCreditReader(cfg)
	if r == nil {
		t.Fatal("reader nil")
	}
	remain, total, ok := r.Credit("uid-a")
	if !ok || remain != 334 || total != 3915 {
		t.Fatalf("uid-a=%d/%d ok=%v want 334/3915", remain, total, ok)
	}
	remain, total, ok = r.Credit("uid-b")
	if !ok || remain != 247 || total != 9294 {
		t.Fatalf("uid-b=%d/%d ok=%v want 247/9294", remain, total, ok)
	}
	if _, _, ok := r.Credit("uid-c"); ok {
		t.Fatal("unmapped uid must not resolve")
	}
}

// SC-03/SC-04：快照缺失或过期 → ok=false（非冻结号回落上游）。
func TestShiftCreditReaderMissingAndStale(t *testing.T) {
	cfg, dir := shiftCreditTestCfg(t)
	writeShiftCreditFixtures(t, dir, `[]`, shiftCreditLinks)
	r := newShiftCreditReader(cfg)
	if _, _, ok := r.Credit("uid-a"); ok {
		t.Fatal("empty snapshot must not resolve")
	}
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	snaps := `[{"accountId":"acct-a","remaining":100,"total":200,"ts":` + strconv.FormatInt(old, 10) + `}]`
	writeShiftCreditFixtures(t, dir, snaps, shiftCreditLinks)
	r2 := newShiftCreditReader(cfg)
	if _, _, ok := r2.Credit("uid-a"); ok {
		t.Fatal("stale snapshot must not resolve")
	}
	// 开关关闭：不创建 reader。
	cfg.Pool.ShiftBorrow.CreditSnapshotEnabled = false
	if newShiftCreditReader(cfg) != nil {
		t.Fatal("disabled reader must be nil")
	}
}

// SC-08：JSON 损坏不 panic，不返回快照。
func TestShiftCreditReaderCorruptJSON(t *testing.T) {
	cfg, dir := shiftCreditTestCfg(t)
	writeShiftCreditFixtures(t, dir, `{not json`, shiftCreditLinks)
	r := newShiftCreditReader(cfg)
	if _, _, ok := r.Credit("uid-a"); ok {
		t.Fatal("corrupt snapshot must not resolve")
	}
	writeShiftCreditFixtures(t, dir, `[]`, `{broken`)
	if _, _, ok := r.Credit("uid-a"); ok {
		t.Fatal("corrupt links must not resolve")
	}
}

// SC-09：文件 mtime/size 未变时零重复读盘（内容改了也不认）。
func TestShiftCreditReaderCachesByFingerprint(t *testing.T) {
	cfg, dir := shiftCreditTestCfg(t)
	now := time.Now().UnixMilli()
	snaps := `[{"accountId":"acct-a","remaining":10,"total":20,"ts":` + strconv.FormatInt(now, 10) + `}]`
	writeShiftCreditFixtures(t, dir, snaps, shiftCreditLinks)
	r := newShiftCreditReader(cfg)
	if _, _, ok := r.Credit("uid-a"); !ok {
		t.Fatal("initial load failed")
	}
	sig := r.sig
	snapsPath := filepath.Join(dir, "credit_usage_snapshots.json")
	// 改成等长内容（10→99）但保持 mtime/size：缓存必须命中，仍返回旧值 10。
	changed := strings.Replace(snaps, `remaining":10`, `remaining":99`, 1)
	if len(changed) != len(snaps) {
		t.Fatal("fixture lengths must match")
	}
	st, err := os.Stat(snapsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapsPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(snapsPath, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	remain, _, ok := r.Credit("uid-a")
	if !ok || remain != 10 {
		t.Fatalf("cached snapshot must survive unchanged fingerprint: remain=%d ok=%v", remain, ok)
	}
	if r.sig != sig {
		t.Fatal("fingerprint must not change when mtime/size identical")
	}
	// mtime 变化后指纹变化：缓存失效，读到新值 99。
	if err := os.Chtimes(snapsPath, st.ModTime().Add(2*time.Hour), st.ModTime().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	remain, _, ok = r.Credit("uid-a")
	if r.sig == sig {
		t.Fatal("fingerprint must change after mtime update")
	}
	if !ok || remain != 99 {
		t.Fatalf("reloaded snapshot=%d ok=%v want 99", remain, ok)
	}
}

// SC-10：负数/NaN 类浮点/超大值钳制为 0。
func TestShiftCreditNonNegativeInt64(t *testing.T) {
	for _, tc := range []struct {
		v    float64
		want int64
	}{
		{-1, 0}, {0, 0}, {0.49, 0}, {0.5, 1}, {181.76, 182}, {1e16, 0},
	} {
		if got := nonNegInt64(tc.v); got != tc.want {
			t.Fatalf("nonNegInt64(%v)=%d want %d", tc.v, got, tc.want)
		}
	}
	var raw shiftCreditRow
	if err := json.Unmarshal([]byte(`{"remaining":-5,"total":1e20}`), &raw); err != nil {
		t.Fatal(err)
	}
	if nonNegInt64(raw.Remaining) != 0 || nonNegInt64(raw.Total) != 0 {
		t.Fatal("negative/huge values must clamp to 0")
	}
}
