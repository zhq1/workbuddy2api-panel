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
 {"accountId":"acct-a","model":"hy4flash-free","resetAt":` + strconv.FormatInt(now+6*60*60*1000, 10) + `,"source":"workbuddy-cn","hitCount":1,"requestAt":` + strconv.FormatInt(now-30*60*1000, 10) + `},
 {"accountId":"acct-a","model":"hy4flash","resetAt":` + strconv.FormatInt(now+5*60*60*1000, 10) + `,"source":"workbuddy-cn","hitCount":2,"requestAt":` + strconv.FormatInt(now-20*60*1000, 10) + `},
 {"accountId":"acct-b","model":"hy4flash-free","resetAt":` + strconv.FormatInt(now+2*60*60*1000, 10) + `,"source":"workbuddy-cn","hitCount":3,"requestAt":` + strconv.FormatInt(now-10*60*1000, 10) + `}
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
 {"accountId":"acct-a","model":"expired","resetAt":` + strconv.FormatInt(now-1000, 10) + `,"source":"workbuddy-cn","requestAt":` + strconv.FormatInt(now-2000, 10) + `},
 {"accountId":"acct-a","model":"future","resetAt":` + strconv.FormatInt(now+time.Hour.Milliseconds(), 10) + `,"source":"workbuddy-cn","requestAt":` + strconv.FormatInt(now-1000, 10) + `}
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
			strconv.FormatInt(now+int64(i+1)*time.Hour.Milliseconds(), 10)+`,"source":"workbuddy-cn","requestAt":`+
			strconv.FormatInt(now-1000, 10)+`}`)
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

// SD-12：对齐 Shift 0.10.21+ 限流采集口径——来源标签、命中/请求时刻、
// requestAt 缺失丢弃、同账号同模型取更晚 resetAt。
func TestShiftDisplayReaderRateSemantics(t *testing.T) {
	now := time.Now().UnixMilli()
	ms := func(d time.Duration) string { return strconv.FormatInt(now+int64(d/time.Millisecond), 10) }
	rates := `{"events":[
 {"accountId":"acct-a","model":"m-cn","resetAt":` + ms(time.Hour) + `,"source":"workbuddy-cn","hitCount":2,"requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-ai","resetAt":` + ms(2*time.Hour) + `,"source":"workbuddy-ai","hitCount":1,"requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-cli","resetAt":` + ms(3*time.Hour) + `,"source":"codebuddy-cli","requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-ide","resetAt":` + ms(4*time.Hour) + `,"source":"codebuddy-cn-ide","requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-vscode","resetAt":` + ms(5*time.Hour) + `,"source":"vscode-ext","requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-quota","resetAt":` + ms(6*time.Hour) + `,"source":"quota-api","requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-weird","resetAt":` + ms(7*time.Hour) + `,"source":"new-client","requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-legacy","resetAt":` + ms(8*time.Hour) + `,"requestAt":0},
 {"accountId":"acct-a","model":"m-merge","resetAt":` + ms(9*time.Hour) + `,"source":"workbuddy-cn","requestAt":` + ms(-time.Hour) + `},
 {"accountId":"acct-a","model":"m-merge","resetAt":` + ms(10*time.Hour) + `,"source":"workbuddy-ai","requestAt":` + ms(-time.Hour) + `}
]}`

	t.Run("SD-12-01..07 来源标签与命中/请求时刻", func(t *testing.T) {
		cfg, dir := shiftDisplayTestCfg(t)
		writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, `[]`, rates, shiftDisplayLinks)
		a := newShiftDisplayReader(cfg).Info("uid-a")
		if a == nil {
			t.Fatal("info nil")
		}
		want := map[string]string{
			"m-cn":     "来自 WorkBuddy · 命中 2 次",
			"m-ai":     "来自 WorkBuddy 国际版",
			"m-cli":    "来自 CodeBuddy CLI",
			"m-ide":    "来自 CodeBuddy CN IDE",
			"m-vscode": "来自 VS Code 插件",
			"m-quota":  "来自 官方额度",
			"m-weird":  "来自 其它客户端",
		}
		if len(a.RateLimited) != len(want)+1 { // +1 = m-merge 合并后的一条
			t.Fatalf("rows=%d want %d: %+v", len(a.RateLimited), len(want)+1, a.RateLimited)
		}
		for _, row := range a.RateLimited {
			prefix, ok := want[row.Model]
			if row.Model == "m-merge" {
				if !strings.HasPrefix(row.Reason, "来自 WorkBuddy 国际版") {
					t.Errorf("merge must keep later resetAt row, reason=%q", row.Reason)
				}
				continue
			}
			if !ok || !strings.HasPrefix(row.Reason, prefix) {
				t.Errorf("%s reason=%q want prefix %q", row.Model, row.Reason, prefix)
			}
			if !strings.Contains(row.Reason, " · 请求 ") {
				t.Errorf("%s reason must contain request time: %q", row.Model, row.Reason)
			}
		}
	})

	t.Run("SD-12-08 requestAt 缺失丢弃", func(t *testing.T) {
		cfg, dir := shiftDisplayTestCfg(t)
		writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, `[]`, rates, shiftDisplayLinks)
		a := newShiftDisplayReader(cfg).Info("uid-a")
		for _, row := range a.RateLimited {
			if row.Model == "m-legacy" {
				t.Fatalf("legacy entry without requestAt must be dropped: %+v", a.RateLimited)
			}
		}
	})

	t.Run("SD-12-09 同模型保留更晚 resetAt", func(t *testing.T) {
		cfg, dir := shiftDisplayTestCfg(t)
		writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, `[]`, rates, shiftDisplayLinks)
		a := newShiftDisplayReader(cfg).Info("uid-a")
		var merges int
		for _, row := range a.RateLimited {
			if row.Model == "m-merge" {
				merges++
				want := time.UnixMilli(now + int64(10*time.Hour/time.Millisecond))
				if !row.ResetAt.Equal(want) {
					t.Errorf("merge resetAt=%v want %v", row.ResetAt, want)
				}
			}
		}
		if merges != 1 {
			t.Fatalf("m-merge rows=%d want 1", merges)
		}
	})

	t.Run("SD-12-13 来源标签映射完备", func(t *testing.T) {
		cases := map[string]string{
			"workbuddy-cn":     "WorkBuddy",
			"workbuddy-ai":     "WorkBuddy 国际版",
			"codebuddy-cli":    "CodeBuddy CLI",
			"codebuddy-ide":    "CodeBuddy IDE",
			"codebuddy-cn-ide": "CodeBuddy CN IDE",
			"vscode-ext":       "VS Code 插件",
			"quota-api":        "官方额度",
			"":                 "Shift 台账",
			"unknown-src":      "其它客户端",
		}
		for src, want := range cases {
			if got := shiftRateSourceLabel(src); got != want {
				t.Errorf("label(%q)=%q want %q", src, got, want)
			}
		}
	})
}
