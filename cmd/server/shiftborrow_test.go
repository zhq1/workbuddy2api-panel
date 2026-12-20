package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// 覆盖矩阵 SB-CFG-01：缺省开启；显式关闭保留；非法周期回落 30。
func TestShiftBorrowConfigDefaultsAndValidation(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Pool.ShiftBorrow.Enabled {
		t.Fatal("shift borrow must default to enabled")
	}
	if cfg.Pool.ShiftBorrow.ScanIntervalSeconds != 30 {
		t.Fatalf("default interval = %d", cfg.Pool.ShiftBorrow.ScanIntervalSeconds)
	}
	if !cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner {
		t.Fatal("freeze on official owner must default on")
	}

	off, err := ParseConfig([]byte(`{"pool":{"shift_borrow":{"enabled":false}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if off.Pool.ShiftBorrow.Enabled {
		t.Fatal("explicit disabled not honored")
	}

	bad, err := ParseConfig([]byte(`{"pool":{"shift_borrow":{"scan_interval_seconds":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if bad.Pool.ShiftBorrow.ScanIntervalSeconds != 30 {
		t.Fatalf("invalid interval should fall back: %d", bad.Pool.ShiftBorrow.ScanIntervalSeconds)
	}
}

// 覆盖矩阵 SB-CFG-02：所有借用参数变化都进重启清单（装配期注入，不热切换）。
func TestShiftBorrowFieldsRequireRestart(t *testing.T) {
	cur, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := ParseConfig([]byte(`{"pool":{"shift_borrow":{"enabled":false,"shift_dir":"/tmp/s","accounts_file":"/tmp/a.json","owner_file":"/tmp/o.json","links_file":"/tmp/l.json","scan_interval_seconds":60,"freeze_on_official_owner":false}}}`))
	if err != nil {
		t.Fatal(err)
	}
	fields := restartRequiredFields(cur, next)
	for _, want := range []string{
		"pool.shift_borrow.enabled",
		"pool.shift_borrow.shift_dir",
		"pool.shift_borrow.accounts_file",
		"pool.shift_borrow.owner_file",
		"pool.shift_borrow.links_file",
		"pool.shift_borrow.scan_interval_seconds",
		"pool.shift_borrow.freeze_on_official_owner",
	} {
		if !containsString(fields, want) {
			t.Errorf("missing restart field %q in %v", want, fields)
		}
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// 覆盖矩阵 SB-PARSE-01：账号库支持顶层数组与对象两种形态，忽略空令牌/重复 uid。
func TestLoadShiftAccountsShapes(t *testing.T) {
	dir := t.TempDir()
	arr := filepath.Join(dir, "arr.json")
	if err := os.WriteFile(arr, []byte(`[{"uid":"u1","access_token":"at1"},{"uid":"u2","access_token":""},{"uid":"u1","access_token":"dup"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := loadShiftAccounts(arr)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows["u1"].AccessToken != "at1" {
		t.Fatalf("array parse = %+v", rows)
	}
	obj := filepath.Join(dir, "obj.json")
	if err := os.WriteFile(obj, []byte(`{"accounts":[{"uid":"u1","access_token":"at1"}],"items":[{"uid":"u3","access_token":"at3"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err = loadShiftAccounts(obj)
	if err != nil || len(rows) != 2 || rows["u3"].AccessToken != "at3" {
		t.Fatalf("object parse = %+v %v", rows, err)
	}
}

// 覆盖矩阵 SB-PARSE-02：文件缺失 = 正常回退；格式损坏 = 报错（调用方降级回退）。
func TestLoadShiftAccountsMissingAndBroken(t *testing.T) {
	dir := t.TempDir()
	rows, err := loadShiftAccounts(filepath.Join(dir, "missing.json"))
	if err != nil || len(rows) != 0 {
		t.Fatalf("missing should degrade to empty: %+v %v", rows, err)
	}
	broken := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(broken, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadShiftAccounts(broken); err == nil {
		t.Fatal("broken JSON must report error")
	}
}

// 覆盖矩阵 SB-OWNER-01：accountId→uid 映射后只认 official_client 为冻结来源。
func TestLoadShiftOfficialOwners(t *testing.T) {
	dir := t.TempDir()
	owner := filepath.Join(dir, "owner.json")
	links := filepath.Join(dir, "links.json")
	if err := os.WriteFile(owner, []byte(`{"accounts":{"aid-1":{"owner":"official_client"},"aid-2":{"owner":"shift"},"u3":{"owner":"official_client"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(links, []byte(`{"groups":[{"members":[{"accountId":"aid-1","uid":"u1"},{"accountId":"aid-2","uid":"u2"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadShiftOfficialOwners(owner, links)
	if !isOfficialOwner(got["u1"]) {
		t.Fatalf("u1 should freeze: %+v", got)
	}
	if isOfficialOwner(got["u2"]) || isOfficialOwner(got["nope"]) {
		t.Fatalf("shift/unknown must not freeze: %+v", got)
	}
	if !isOfficialOwner(got["u3"]) {
		t.Fatal("direct uid key should be supported")
	}
}

func newBorrowTestRig(t *testing.T) (*shiftBorrower, *pool.Pool, *auth.Auth, string) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Pool.ShiftBorrow.ShiftDir = dir
	p := pool.New("")
	authPath := filepath.Join(dir, "auth-u1.json")
	rawAuth := []byte(`{"auth":{"accessToken":"own-at","refreshToken":"own-rt","expiresAt":1900000000,"domain":""},"account":{"uid":"u1"}}`)
	if err := os.WriteFile(authPath, rawAuth, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := auth.Parse(rawAuth)
	if err != nil {
		t.Fatal(err)
	}
	a.FilePath = authPath
	p.Add(a)
	return newShiftBorrower(cfg, p), p, a, dir
}

// 覆盖矩阵 SB-SCAN-01：命中 uid → 借用 AT + 官方归属冻结 + Guard 零刷新。
func TestShiftBorrowScanBorrowAndFreeze(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(`[{"uid":"u1","access_token":"shift-at-1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(`{"accounts":{"u1":{"owner":"official_client"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()

	if got := a.AccessTokenValue(); got != "shift-at-1" {
		t.Fatalf("borrowed AT not used: %q", got)
	}
	if !b.IsBorrowed("u1") || !p.ShiftHeld("u1") || p.CanTouch("u1") {
		t.Fatal("borrow/freeze state inconsistent")
	}
	if err := b.Guard("u1", "rt-any"); !errors.Is(err, upstream.ErrRefreshBorrowed) || !errors.Is(err, upstream.ErrRefreshBlocked) {
		t.Fatalf("borrowed refresh must be blocked: %v", err)
	}
	st := b.Stats()
	if st["borrowed"] != 1 || st["frozen"] != 1 {
		t.Fatalf("stats = %+v", st)
	}
	if strings.Contains(string(mustReadAuth(t, a)), "shift-at-1") {
		t.Fatal("borrowed AT must not be persisted")
	}
}

// 覆盖矩阵 SB-SCAN-02：Shift 续期后新 AT 一个周期内跟上，冻结解除同步生效。
func TestShiftBorrowFollowsShiftRenewal(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	accounts := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(accounts, []byte(`[{"uid":"u1","access_token":"shift-at-1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(`{"accounts":{"u1":{"owner":"official_client"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if err := os.WriteFile(accounts, []byte(`[{"uid":"u1","access_token":"shift-at-2"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(`{"accounts":{"u1":{"owner":"shift"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if got := a.AccessTokenValue(); got != "shift-at-2" {
		t.Fatalf("AT did not follow renewal: %q", got)
	}
	if p.ShiftHeld("u1") || !p.CanTouch("u1") {
		t.Fatal("official owner release should unfreeze")
	}
}

// 覆盖矩阵 SB-SCAN-03：Shift 无对应 uid → 清除借用、解冻、回退自有 AT，
// Guard 不再拦（自有号仍走原有 owner 闸门）。
func TestShiftBorrowFallbackToOwnAuth(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	accounts := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(accounts, []byte(`[{"uid":"u1","access_token":"shift-at"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !b.IsBorrowed("u1") {
		t.Fatal("setup: should be borrowed")
	}
	if err := os.WriteFile(accounts, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if b.IsBorrowed("u1") || p.ShiftHeld("u1") {
		t.Fatal("borrow/hold should be cleared")
	}
	if got := a.AccessTokenValue(); got != "own-at" {
		t.Fatalf("fallback AT = %q", got)
	}
	if err := b.Guard("u1", "rt"); err != nil {
		t.Fatalf("own account must not be blocked by borrow guard: %v", err)
	}
	if b.Stats()["fallback"] != 1 {
		t.Fatalf("fallback stat = %+v", b.Stats())
	}
}

// 覆盖矩阵 SB-SCAN-04：显式关闭策略时 Guard 放行、Start 不启动扫描（零回归）。
func TestShiftBorrowDisabledNoop(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"pool":{"shift_borrow":{"enabled":false}}}`))
	if err != nil {
		t.Fatal(err)
	}
	p := pool.New("")
	a := &auth.Auth{UID: "u1", AccessToken: "own-at", RefreshToken: "own-rt"}
	p.Add(a)
	b := newShiftBorrower(cfg, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx)
	if err := b.Guard("u1", "rt"); err != nil {
		t.Fatalf("disabled guard must pass through: %v", err)
	}
	if b.IsBorrowed("u1") || p.ShiftHeld("u1") || a.AccessTokenValue() != "own-at" {
		t.Fatal("disabled strategy changed state")
	}
}

// 覆盖矩阵 SB-401-01：借用拒绝在 401 复核里落到「不确定」，不判死、不罚号。
func TestBorrowedGuardIsInconclusiveOnVerify(t *testing.T) {
	b, _, a, _ := newBorrowTestRig(t)
	if !a.SetBorrowedAccessToken("shift-at") {
		t.Fatal("set borrowed AT failed")
	}
	up := &upstream.Client{RefreshGuard: b.Guard}
	if got := up.VerifySessionByRefresh(a); got != upstream.VerifyInconclusive {
		t.Fatalf("borrowed refresh verdict = %v, want inconclusive", got)
	}
}

func mustReadAuth(t *testing.T, a *auth.Auth) []byte {
	t.Helper()
	b, err := os.ReadFile(a.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 覆盖矩阵 SB-EXP-01：令牌已过期（含提前量）→ 不借用、回退自有 AT，过期计数 +1。
// 用例编号 SB-EXP-01 | 场景 AT expiresAt 在过去 | 输入 expiresAt=now-1h(ms) |
// 预期 借用清空+回退+expired=1 | 实际 见下方断言 | 覆盖目标 过期凭据零读取/零注入
func TestShiftBorrowExpiredTokenFallback(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	expired := time.Now().Add(-time.Hour).UnixMilli()
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"),
		[]byte(`[{"uid":"u1","access_token":"shift-expired","expiresAt":`+strconv.FormatInt(expired, 10)+`}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if b.IsBorrowed("u1") || p.ShiftBorrowed("u1") || p.ShiftHeld("u1") {
		t.Fatal("expired AT must not be borrowed or held")
	}
	if got := a.AccessTokenValue(); got != "own-at" {
		t.Fatalf("expired AT fallback = %q", got)
	}
	if got := b.Stats()["expired"]; got != 1 {
		t.Fatalf("expired stat = %v", got)
	}
}

// 覆盖矩阵 SB-EXP-02：令牌还有效但未到提前量窗口内 → 正常借用。
func TestShiftBorrowValidTokenStillBorrowed(t *testing.T) {
	b, _, _, dir := newBorrowTestRig(t)
	future := time.Now().Add(24 * time.Hour).UnixMilli()
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"),
		[]byte(`[{"uid":"u1","access_token":"shift-ok","expiresAt":`+strconv.FormatInt(future, 10)+`}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !b.IsBorrowed("u1") {
		t.Fatal("valid AT should be borrowed")
	}
}

// 覆盖矩阵 SB-IO-01：文件 mtime/size 未变时重复扫描不读盘（FilesRead=0），
// 变更后再扫能跟上新 AT；stat 指纹对缺失文件也生效。
func TestShiftBorrowStatCacheSkipsDiskReads(t *testing.T) {
	b, _, a, dir := newBorrowTestRig(t)
	acc := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(acc, []byte(`[{"uid":"u1","access_token":"at-1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if got := b.Stats()["files_read"]; got != 3 {
		t.Fatalf("first scan should read 3 files (accounts+owner+links), got %v", got)
	}
	b.scanOnce()
	if got := b.Stats()["files_read"]; got != 0 {
		t.Fatalf("unchanged files should skip reads, got %v", got)
	}
	if got := a.AccessTokenValue(); got != "at-1" {
		t.Fatalf("cached AT = %q", got)
	}
	// 用 os.Chtimes 制造 mtime 变化，不依赖文件系统纳秒精度。
	old, _ := os.Stat(acc)
	when := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(acc, when, when)
	if got := statShiftFile(acc); got.modTime == statShiftFileFromInfo(old).modTime {
		t.Fatal("test setup: mtime should change")
	}
	b.scanOnce()
	if got := b.Stats()["files_read"]; got != 1 {
		t.Fatalf("changed mtime should re-read accounts only: %v", got)
	}
	if err := os.WriteFile(acc, []byte(`[{"uid":"u1","access_token":"at-2"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if got := a.AccessTokenValue(); got != "at-2" {
		t.Fatalf("AT did not follow file change: %q", got)
	}
}

func statShiftFileFromInfo(st os.FileInfo) shiftFileSig {
	return shiftFileSig{exist: true, modTime: st.ModTime().UnixNano(), size: st.Size()}
}

// 覆盖矩阵 SB-INHERIT-01：ShiftHeld 被 Held/CanTouch 继承，与 official/desktop 冻结同效果。
func TestShiftBorrowFreezeInheritsHeldSemantics(t *testing.T) {
	_, p, _, _ := newBorrowTestRig(t)
	p.SetShiftHeld("u1", true)
	if !p.Held("u1") || p.CanTouch("u1") {
		t.Fatal("shift hold must inherit Held/CanTouch freeze")
	}
}

// 覆盖矩阵 SB-EXP-03：expiresAt 为零值（旧数据）按未知处理，仍借用（零回归）。
func TestShiftBorrowUnknownExpiryStillBorrows(t *testing.T) {
	b, _, _, dir := newBorrowTestRig(t)
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"),
		[]byte(`[{"uid":"u1","access_token":"at-unknown","expiresAt":0}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !b.IsBorrowed("u1") {
		t.Fatal("unknown expiry must not block borrow")
	}
}

// 覆盖矩阵 SB-EXP-04：到期fast-path 用缓存判过期，零磁盘读也能清掉借用。
func TestShiftBorrowExpireCachedWithoutDiskRead(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	acc := filepath.Join(dir, "accounts.json")
	future := time.Now().Add(10 * time.Second).UnixMilli() // 在提前量窗口内 → 直接判过期
	if err := os.WriteFile(acc, []byte(`[{"uid":"u1","access_token":"soon-expired","expiresAt":`+strconv.FormatInt(future, 10)+`}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce() // 过期窗口内，首轮就不借用
	if b.IsBorrowed("u1") {
		t.Fatal("token inside skew window must not be borrowed")
	}
	// 改成长期有效并扫描 → 建立借用；随后把缓存里的到期时间手工改回去，模拟无需读盘的到期。
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	if err := os.WriteFile(acc, []byte(`[{"uid":"u1","access_token":"valid","expiresAt":`+strconv.FormatInt(far, 10)+`}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !b.IsBorrowed("u1") || a.AccessTokenValue() != "valid" {
		t.Fatal("setup: should be borrowed")
	}
	b.cacheMu.Lock()
	b.accRows["u1"] = shiftAccountRow{UID: "u1", AccessToken: "valid", ExpiresAt: json.Number(strconv.FormatInt(future, 10))}
	b.cacheMu.Unlock()
	b.expireCached(time.Now())
	if b.IsBorrowed("u1") || p.ShiftBorrowed("u1") || a.AccessTokenValue() != "own-at" {
		t.Fatal("expireCached must clear borrow without disk read")
	}
}
