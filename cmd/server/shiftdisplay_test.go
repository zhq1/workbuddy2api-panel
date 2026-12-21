package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const shiftDisplayLinks = `{"version":1,"groups":[{"members":[
 {"accountId":"acct-a","uid":"uid-a"},{"accountId":"acct-b","uid":"uid-b"}
]}]}`

const shiftDisplayAccounts = `[
 {"id":"acct-a","uid":"uid-a","nickname":"Shift甲","domain":"www.codebuddy.cn","variant":"cn",
  "expiresAt":1800264607180,"lastUsedAt":1797841533153,"lastUsedClient":"workbuddy"},
 {"id":"acct-b","uid":"uid-b","nickname":"Shift乙","domain":"www.codebuddy.cn","variant":"cn",
  "expiresAt":1800264607180,"lastUsedAt":1797841533153,"lastUsedClient":"workbuddy"}
]`

func shiftDisplayTestCfg(t *testing.T) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{}
	cfg.Pool.ShiftBorrow.Enabled = true
	cfg.Pool.ShiftBorrow.CreditSnapshotEnabled = true
	cfg.Pool.ShiftBorrow.CreditSnapshotMaxAgeMinutes = 30
	cfg.Pool.ShiftBorrow.ShiftDir = dir
	return cfg, dir
}

func writeShiftDisplayFixtures(t *testing.T, dir, accounts, snaps, rates, links string) {
	t.Helper()
	for name, content := range map[string]string{
		"accounts.json":               accounts,
		"credit_usage_snapshots.json": snaps,
		"rate_limit_state.json":       rates,
		"session_links.json":          links,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func shiftDisplaySnaps(now int64) string {
	return `[{"accountId":"acct-a","remaining":181.76,"total":4755.0,"ts":` + strconv.FormatInt(now, 10) + `}]`
}

func shiftDisplayRates(now int64) string {
	return `{"events":[
 {"accountId":"acct-a","model":"hy4flash-free","resetAt":` + strconv.FormatInt(now+6*60*60*1000, 10) + `,"source":"workbuddy-cn","hitCount":1},
 {"accountId":"acct-a","model":"hy4flash","resetAt":` + strconv.FormatInt(now+5*60*60*1000, 10) + `,"source":"workbuddy-cn","hitCount":2},
 {"accountId":"acct-b","model":"hy4flash-free","resetAt":` + strconv.FormatInt(now+2*60*60*1000, 10) + `,"source":"workbuddy-cn","hitCount":3}
]}`
}

// SD-01/02/03/04/07：accountId→uid 映射、未过期限流行、按恢复时刻排序、积分与状态填充。
func TestShiftDisplayReaderFullInfo(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	now := time.Now().UnixMilli()
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, shiftDisplaySnaps(now), shiftDisplayRates(now), shiftDisplayLinks)
	r := newShiftDisplayReader(cfg)
	if r == nil {
		t.Fatal("reader nil")
	}

	a := r.Info("uid-a")
	if a == nil {
		t.Fatal("uid-a info nil")
	}
	if a.Nickname != "Shift甲" || a.Domain != "www.codebuddy.cn" || a.Variant != "cn" {
		t.Errorf("uid-a profile=%+v", a)
	}
	if a.ExpiresAt != 1800264607180 || a.LastUsedAt != 1797841533153 || a.LastUsedClient != "workbuddy" {
		t.Errorf("uid-a status=%+v", a)
	}
	if a.CreditsRemain != 182 || a.CreditsTotal != 4755 {
		t.Errorf("uid-a credits=%d/%d want 182/4755", a.CreditsRemain, a.CreditsTotal)
	}
	if a.Source != "来自 WorkBuddy" {
		t.Errorf("source=%q", a.Source)
	}
	if len(a.RateLimited) != 2 {
		t.Fatalf("uid-a limited=%d want 2", len(a.RateLimited))
	}
	if a.RateLimited[0].Model != "hy4flash" || a.RateLimited[1].Model != "hy4flash-free" {
		t.Errorf("uid-a sorted=%v %v", a.RateLimited[0].Model, a.RateLimited[1].Model)
	}
	for _, row := range a.RateLimited {
		if row.Kind != "rate_limit" || !strings.HasPrefix(row.Reason, "来自 WorkBuddy") || row.ResetAt.IsZero() {
			t.Errorf("row=%+v", row)
		}
		if !row.Until.Equal(row.ResetAt) {
			t.Errorf("until must equal resetAt, row=%+v", row)
		}
	}

	b := r.Info("uid-b")
	if b == nil || len(b.RateLimited) != 1 || b.RateLimited[0].Model != "hy4flash-free" {
		t.Fatalf("uid-b limited=%+v", b)
	}
	if b.CreditsRemain != 0 || b.CreditsTotal != 0 {
		t.Errorf("uid-b has no snapshot, want zeros: %+v", b)
	}
	if r.Info("uid-unknown") != nil {
		t.Fatal("unmapped uid must not resolve")
	}
}

// SD-03：已过期的 resetAt 不展示；恢复后限流行自然消失。
func TestShiftDisplayReaderSkipsExpiredRows(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	now := time.Now().UnixMilli()
	rates := `{"events":[
 {"accountId":"acct-a","model":"expired","resetAt":` + strconv.FormatInt(now-1000, 10) + `,"source":"workbuddy-cn"},
 {"accountId":"acct-a","model":"future","resetAt":` + strconv.FormatInt(now+time.Hour.Milliseconds(), 10) + `,"source":"workbuddy-cn"}
]}`
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, `[]`, rates, shiftDisplayLinks)
	r := newShiftDisplayReader(cfg)
	a := r.Info("uid-a")
	if a == nil || len(a.RateLimited) != 1 || a.RateLimited[0].Model != "future" {
		t.Fatalf("expired row leaked: %+v", a)
	}
}

// SD-04：同一账号超出行数上限时截断，避免账户行超长。
func TestShiftDisplayReaderCapsRows(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	now := time.Now().UnixMilli()
	var events []string
	for i := 0; i < 12; i++ {
		events = append(events, `{"accountId":"acct-a","model":"m`+strconv.Itoa(i)+`","resetAt":`+
			strconv.FormatInt(now+int64(i+1)*time.Hour.Milliseconds(), 10)+`,"source":"workbuddy-cn"}`)
	}
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, `[]`, `{"events":[`+strings.Join(events, ",")+`]}`, shiftDisplayLinks)
	a := newShiftDisplayReader(cfg).Info("uid-a")
	if a == nil || len(a.RateLimited) != shiftDisplayMaxRows {
		t.Fatalf("rows=%d want %d", len(a.RateLimited), shiftDisplayMaxRows)
	}
}

// SD-05：任一源文件缺失/损坏 → 返回 nil，调用方保留网关自身展示值。
func TestShiftDisplayReaderMissingAndCorrupt(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	now := time.Now().UnixMilli()
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, shiftDisplaySnaps(now), shiftDisplayRates(now), shiftDisplayLinks)
	if err := os.Remove(filepath.Join(dir, "rate_limit_state.json")); err != nil {
		t.Fatal(err)
	}
	if newShiftDisplayReader(cfg).Info("uid-a") != nil {
		t.Fatal("missing rates file must return nil")
	}

	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, shiftDisplaySnaps(now), `{not json`, shiftDisplayLinks)
	if newShiftDisplayReader(cfg).Info("uid-a") != nil {
		t.Fatal("corrupt rates must return nil")
	}

	writeShiftDisplayFixtures(t, dir, `{broken`, shiftDisplaySnaps(now), shiftDisplayRates(now), shiftDisplayLinks)
	if newShiftDisplayReader(cfg).Info("uid-a") != nil {
		t.Fatal("corrupt accounts must return nil")
	}

	// 关闭开关不创建 reader。
	cfg.Pool.ShiftBorrow.CreditSnapshotEnabled = false
	if newShiftDisplayReader(cfg) != nil {
		t.Fatal("disabled reader must be nil")
	}
}

// SD-06：四个文件 mtime/size 未变时零重复读盘，指纹变化后重新加载。
func TestShiftDisplayReaderFingerprintCache(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	now := time.Now().UnixMilli()
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, shiftDisplaySnaps(now), shiftDisplayRates(now), shiftDisplayLinks)
	r := newShiftDisplayReader(cfg)
	if r.Info("uid-a") == nil {
		t.Fatal("initial load failed")
	}
	sig := r.sig

	// 等长改内容 + 恢复 mtime：缓存必须命中，仍返回旧值 182。
	oldSnaps := shiftDisplaySnaps(now)
	changed := strings.Replace(oldSnaps, `remaining":181`, `remaining":999`, 1)
	if len(changed) != len(oldSnaps) {
		t.Fatal("fixture lengths must match")
	}
	path := filepath.Join(dir, "credit_usage_snapshots.json")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	a := r.Info("uid-a")
	if a == nil || a.CreditsRemain != 182 {
		t.Fatalf("cached value must survive unchanged fingerprint: %+v", a)
	}
	if r.sig != sig {
		t.Fatal("fingerprint changed unexpectedly")
	}

	// mtime 变化后重新加载：999.76 四舍五入得 1000（不是缓存里的 182）。
	later := st.ModTime().Add(2 * time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	a = r.Info("uid-a")
	if a == nil || a.CreditsRemain != 1000 {
		t.Fatalf("stale cache after mtime change: %+v", a)
	}
	if r.sig == sig {
		t.Fatal("fingerprint must change after mtime update")
	}
}

// Info 返回副本：调用方改限流行不得污染缓存。
func TestShiftDisplayReaderInfoReturnsCopy(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	now := time.Now().UnixMilli()
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, shiftDisplaySnaps(now), shiftDisplayRates(now), shiftDisplayLinks)
	r := newShiftDisplayReader(cfg)
	a := r.Info("uid-a")
	if a == nil || len(a.RateLimited) == 0 {
		t.Fatal("no rows")
	}
	a.RateLimited[0].Model = "tampered"
	a.RateLimited = a.RateLimited[:1]
	b := r.Info("uid-a")
	if len(b.RateLimited) != 2 || b.RateLimited[0].Model == "tampered" {
		t.Fatalf("cache mutated by caller: %+v", b.RateLimited)
	}
}
