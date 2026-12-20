package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if !cfg.Pool.ShiftBorrow.AlignClientIdentity {
		t.Fatal("align client identity must default on")
	}
	if !cfg.Pool.ShiftBorrow.AlignAutoSync {
		t.Fatal("align auto sync must default on")
	}
	if cfg.Pool.ShiftBorrow.ShiftAppPath != "" || cfg.Pool.ShiftBorrow.AlignSyncBaseURL != "" {
		t.Fatalf("sync override defaults must be empty: %q / %q", cfg.Pool.ShiftBorrow.ShiftAppPath, cfg.Pool.ShiftBorrow.AlignSyncBaseURL)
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
	next, err := ParseConfig([]byte(`{"pool":{"shift_borrow":{"enabled":false,"shift_dir":"/tmp/s","accounts_file":"/tmp/a.json","owner_file":"/tmp/o.json","links_file":"/tmp/l.json","scan_interval_seconds":60,"freeze_on_official_owner":false,"align_client_identity":false,"align_auto_sync":false,"shift_app_path":"/tmp/Shift.app","align_sync_base_url":"https://mirror.example/shift/main"}}}`))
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
		"pool.shift_borrow.align_client_identity",
		"pool.shift_borrow.align_auto_sync",
		"pool.shift_borrow.shift_app_path",
		"pool.shift_borrow.align_sync_base_url",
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
	if !got["u1"].isOfficialCandidate() {
		t.Fatalf("u1 should be official candidate: %+v", got)
	}
	if got["u2"].isOfficialCandidate() || got["nope"].isOfficialCandidate() {
		t.Fatalf("shift/unknown must not freeze: %+v", got)
	}
	if !got["u3"].isOfficialCandidate() {
		t.Fatal("direct uid key should be supported")
	}
}

// 覆盖矩阵 SB-OWNER-02：handoff_snapshot 不算官方占用；revoked 不算官方占用且标记吊销。
func TestLoadShiftOfficialOwnerReasons(t *testing.T) {
	dir := t.TempDir()
	owner := filepath.Join(dir, "owner.json")
	links := filepath.Join(dir, "links.json")
	raw := `{"accounts":{
		"aid-1":{"owner":"official_client","reason":"handoff_snapshot","updatedBy":"switch_handoff","updatedAt":400},
		"aid-2":{"owner":"revoked","reason":"revoked","updatedBy":"refresh","updatedAt":500},
		"aid-3":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}
	}}`
	if err := os.WriteFile(owner, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(links, []byte(`{"groups":[{"members":[{"accountId":"aid-1","uid":"u1"},{"accountId":"aid-2","uid":"u2"},{"accountId":"aid-3","uid":"u3"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadShiftOfficialOwners(owner, links)
	if got["u1"].isOfficialCandidate() {
		t.Fatalf("handoff_snapshot must not be active official: %+v", got["u1"])
	}
	if !got["u2"].isRevoked() || got["u2"].isOfficialCandidate() {
		t.Fatalf("revoked record misclassified: %+v", got["u2"])
	}
	if !got["u3"].isOfficialCandidate() {
		t.Fatalf("switch record should be official candidate: %+v", got["u3"])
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
	cfg.StateFile = filepath.Join(dir, "state.json")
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
	if p.ShiftHeld("u1") || p.Held("u1") {
		t.Fatal("official owner release should unfreeze")
	}
	// 借用仍在进行（shift-at-2）：面板任务/探针不得代操作，CanTouch 必须保持 false。
	if p.CanTouch("u1") {
		t.Fatal("借用中的账号应拒绝 CanTouch（只读借用不代做任务）")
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
// 覆盖矩阵 SB-VIEW-01：添加账号弹窗的扫描列表脱敏并带名称/uid/id/令牌/池内状态。
// 编号 SB-VIEW-01 | 场景 脱敏清单 | 输入 accounts.json 含元数据 + 一条已在池账号 |
// 预期 昵称/id/令牌状态/池内状态可见，access_token 与 refresh_token 绝不出现 | 实际 Accounts() JSON 断言 | 覆盖目标 前端展示数据源
func TestShiftAccountsViewRedactedAndEnriched(t *testing.T) {
	b, _, _, dir := newBorrowTestRig(t)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	raw := `[{"uid":"u1","id":"aid-1","nickname":"海梅","variant":"cn","domain":"www.codebuddy.cn","access_token":"SECRET_AT_MUST_NOT_LEAK","refresh_token":"SECRET_RT_MUST_NOT_LEAK","expiresAt":` + strconv.FormatInt(far, 10) + `,"profile_raw":{"phoneNumber":"181****6517"}},
	{"uid":"u2","id":"aid-2","nickname":"呦","access_token":"AT2","expiresAt":` + strconv.FormatInt(far, 10) + `}]`
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := b.Accounts()
	if len(rows) != 2 {
		t.Fatalf("accounts = %d, want 2", len(rows))
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"SECRET_AT_MUST_NOT_LEAK", "SECRET_RT_MUST_NOT_LEAK", "AT2", "access_token", "refresh_token"} {
		if strings.Contains(string(encoded), leak) {
			t.Fatalf("scan view leaked %q: %s", leak, encoded)
		}
	}
	byUID := map[string]map[string]any{}
	for _, r := range rows {
		byUID[fmt.Sprint(r["uid"])] = r
	}
	u1 := byUID["u1"]
	if u1 == nil || u1["nickname"] != "海梅" || u1["id"] != "aid-1" || u1["token_status"] != "ready" {
		t.Fatalf("u1 metadata missing: %+v", u1)
	}
	if u1["phone"] != "181****6517" || u1["variant"] != "cn" {
		t.Fatalf("u1 display fields missing: %+v", u1)
	}
	if u1["in_pool"] != true { // rig 里 u1 是真实凭据账号
		t.Fatalf("u1 should be in pool: %+v", u1)
	}
	if byUID["u2"]["in_pool"] != false {
		t.Fatalf("u2 should not be in pool: %+v", byUID["u2"])
	}
	if byUID["u2"]["credits"] != nil || byUID["u2"]["credits_total"] != nil {
		t.Fatalf("unpooled account credits must be null, not 0: %+v", byUID["u2"])
	}
}

// 覆盖矩阵 SB-VIRT-01：勾选入池只写 uid 清单，取消勾选移除槽位，重启可恢复。
// 编号 SB-VIRT-01 | 场景 借用槽位增删/持久化 | 输入 勾选 u1/u2 → 再只勾 u2 → 新 borrower 重建 |
// 预期 added=2、无 auth 文件、取消后 u1 出池、重建后 u2 仍在 | 实际 内存+磁盘断言 | 覆盖目标 添加账号入池闭环
func TestShiftAddVirtualAccountsRoundTrip(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	// rig 已有一个真实 u1：用 u2/u3 验证槽位，避免覆盖真实凭据。
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(`[
		{"uid":"u2","id":"aid-2","nickname":"槽位二","domain":"www.codebuddy.cn","access_token":"AT2"},
		{"uid":"u3","id":"aid-3","nickname":"槽位三","domain":"www.codebuddy.cn","access_token":"AT3"}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := b.AddVirtualAccounts([]string{"u2", "u3"})
	if res["ok"] != true || res["added"] != 2 {
		t.Fatalf("add result = %+v", res)
	}
	for _, uid := range []string{"u2", "u3"} {
		a := p.AuthByUID(uid)
		if a == nil || !a.ShiftBorrowVirtual {
			t.Fatalf("%s should be virtual slot", uid)
		}
		if got := a.AccessTokenValue(); got != "AT"+uid[1:] {
			t.Fatalf("%s should borrow AT immediately, got %q", uid, got)
		}
	}
	if _, err := os.Stat(b.manifestPath()); err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "workbuddy-u2.json")); !os.IsNotExist(err) {
		t.Fatalf("borrow slot must not create auth file: %v", err)
	}
	// 取消勾选 u2：槽位移除；u3 保留。
	res = b.AddVirtualAccounts([]string{"u3"})
	if res["ok"] != true || p.AuthByUID("u2") != nil || p.AuthByUID("u3") == nil {
		t.Fatalf("uncheck result = %+v, u2=%v u3=%v", res, p.AuthByUID("u2"), p.AuthByUID("u3"))
	}
	// 重启：state.json 的占位账号应被清单重建为借用槽位。
	p2 := pool.New("")
	b2 := newShiftBorrower(b.cfg, p2)
	p2.Add(&auth.Auth{UID: "u3"}) // 模拟 pool.load 从 state.json 恢复的占位
	b2.scanOnce()
	a2 := p2.AuthByUID("u3")
	if a2 == nil || !a2.ShiftBorrowVirtual || a2.AccessTokenValue() != "AT3" {
		t.Fatalf("restart restore failed: %+v", a2)
	}
}

// 覆盖矩阵 SB-VIRT-02：借用槽位未借到 AT 时不可选、刷新被拒；借到后可选。
// 编号 SB-VIRT-02 | 场景 槽位选号/刷新守卫 | 输入 手工虚拟账号 → 置位借用 |
// 预期 Pick nil + Guard 拒绝 → Pick 命中 | 实际 Pool.Pick/Guard 断言 | 覆盖目标 空 token 不出站
func TestShiftVirtualSlotNotSelectableUntilBorrowed(t *testing.T) {
	b, p, _, _ := newBorrowTestRig(t)
	p.Remove("u1") // 清空 rig 里的真实账号，只观察虚拟槽位
	a := &auth.Auth{UID: "v1", ShiftBorrowVirtual: true}
	p.Add(a)
	if err := b.Guard("v1", "rt-any"); !errors.Is(err, upstream.ErrRefreshBorrowed) {
		t.Fatalf("virtual refresh must be blocked: %v", err)
	}
	if got := p.Pick(); got != nil {
		t.Fatalf("virtual slot without AT must not be picked: %+v", got)
	}
	a.SetBorrowedAccessToken("shift-at")
	p.SetShiftBorrowed("v1", true)
	if got := p.Pick(); got != a {
		t.Fatalf("borrowed virtual slot should be pickable, got %+v", got)
	}
}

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

// 覆盖矩阵 SB-OWNER-03：官方客户端同时只认定一个活跃账号；handoff_snapshot 不冻结；
// 多候选取 updatedAt 最新者；revoked 不注入令牌并冻结；Shift 重登后自动恢复借用。
// 编号 SB-OWNER-03 | 场景 四账号官方/交接快照/吊销/旧残留 | 输入 accounts+owner JSON |
// 预期 仅唐冻结、zhq/旧残留正常借用、呦 revoked 冻结不借用、重登恢复 | 实际 scanOnce 状态断言 | 覆盖目标 真实状态映射
func TestShiftBorrowOnlyActiveOfficialOwnerFreezes(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	rowsJSON := `[
		{"uid":"u1","id":"aid-1","nickname":"唐","access_token":"shift-at-1","expiresAt":` + strconv.FormatInt(far, 10) + `},
		{"uid":"u2","id":"aid-2","nickname":"zhq","access_token":"shift-at-2","expiresAt":` + strconv.FormatInt(far, 10) + `},
		{"uid":"u3","id":"aid-3","nickname":"呦","access_token":"shift-at-3","expiresAt":` + strconv.FormatInt(far, 10) + `,"needs_relogin":true,"needs_relogin_reason":"refresh token revoked"},
		{"uid":"u4","id":"aid-4","nickname":"旧残留","access_token":"shift-at-4","expiresAt":` + strconv.FormatInt(far, 10) + `}
	]`
	ownerJSON := `{"accounts":{
		"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300},
		"u2":{"owner":"official_client","reason":"handoff_snapshot","updatedBy":"switch_handoff","updatedAt":400},
		"u3":{"owner":"revoked","reason":"revoked","updatedBy":"refresh","updatedAt":500},
		"u4":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":100}
	}}`
	accountsPath := filepath.Join(dir, "accounts.json")
	ownerPath := filepath.Join(dir, "credential-owner.json")
	if err := os.WriteFile(accountsPath, []byte(rowsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerPath, []byte(ownerJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.saveManifest(map[string]bool{"u2": true, "u3": true, "u4": true}); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()

	if !p.ShiftHeld("u1") || p.ShiftStateOf("u1") != pool.ShiftStateOfficial || !b.IsBorrowed("u1") {
		t.Fatalf("u1 official active should be frozen+borrowed: held=%v state=%q borrowed=%v", p.ShiftHeld("u1"), p.ShiftStateOf("u1"), b.IsBorrowed("u1"))
	}
	for _, uid := range []string{"u2", "u4"} {
		if p.ShiftHeld(uid) || p.ShiftStateOf(uid) != pool.ShiftStateNormal || !b.IsBorrowed(uid) {
			t.Fatalf("%s should be normal borrowed (not official): held=%v state=%q borrowed=%v", uid, p.ShiftHeld(uid), p.ShiftStateOf(uid), b.IsBorrowed(uid))
		}
		if got := p.AuthByUID(uid).AccessTokenValue(); got == "" || strings.HasPrefix(got, "own-") {
			t.Fatalf("%s should use Shift AT, got %q", uid, got)
		}
	}
	if p.ShiftHeld("u3") || p.ShiftStateOf("u3") != pool.ShiftStateRevoked || !p.Held("u3") || p.CanTouch("u3") {
		t.Fatalf("u3 revoked state mismatch: held=%v state=%q heldAny=%v touch=%v", p.ShiftHeld("u3"), p.ShiftStateOf("u3"), p.Held("u3"), p.CanTouch("u3"))
	}
	if b.IsBorrowed("u3") || p.AuthByUID("u3").AccessTokenValue() != "" {
		t.Fatalf("revoked u3 must not borrow Shift AT: borrowed=%v at=%q", b.IsBorrowed("u3"), p.AuthByUID("u3").AccessTokenValue())
	}
	if held := p.ShiftHeldUIDs(); len(held) != 1 || held[0] != "u1" {
		t.Fatalf("only one official active expected, got %v", held)
	}
	st := b.Stats()
	if st["frozen"] != 1 || st["borrowed"] != 3 || st["revoked"] != 1 {
		t.Fatalf("stats mismatch: %+v", st)
	}

	// Shift 重新登录后：吊销标记消失，下一轮自动恢复借用并解冻。
	if err := os.WriteFile(accountsPath, []byte(`[
		{"uid":"u1","access_token":"shift-at-1","expiresAt":`+strconv.FormatInt(far, 10)+`},
		{"uid":"u2","access_token":"shift-at-2","expiresAt":`+strconv.FormatInt(far, 10)+`},
		{"uid":"u3","access_token":"shift-at-3-new","expiresAt":`+strconv.FormatInt(far, 10)+`},
		{"uid":"u4","access_token":"shift-at-4","expiresAt":`+strconv.FormatInt(far, 10)+`}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerPath, []byte(`{"accounts":{
		"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300},
		"u2":{"owner":"shift","reason":"oauth_relogin","updatedBy":"oauth_relogin","updatedAt":400},
		"u3":{"owner":"shift","reason":"oauth_relogin","updatedBy":"oauth_relogin","updatedAt":500},
		"u4":{"owner":"shift","reason":"oauth_relogin","updatedBy":"oauth_relogin","updatedAt":100}
	}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if p.Held("u3") || p.ShiftStateOf("u3") != pool.ShiftStateNormal || !b.IsBorrowed("u3") {
		t.Fatalf("u3 should recover after relogin: held=%v state=%q borrowed=%v", p.Held("u3"), p.ShiftStateOf("u3"), b.IsBorrowed("u3"))
	}
	if got := p.AuthByUID("u3").AccessTokenValue(); got != "shift-at-3-new" {
		t.Fatalf("u3 borrowed AT after relogin = %q", got)
	}
}

// 覆盖矩阵 SB-VIEW-02：扫描清单暴露真实状态（官方使用/正常/吊销），无令牌字段。
// 编号 SB-VIEW-02 | 场景 三账号官方/交接快照/吊销 | 输入 accounts+owner JSON |
// 预期 u1 official_active、u2 normal、u3 revoked+token_status revoked | 实际 Accounts() 断言 | 覆盖目标 添加账号弹窗状态列
func TestShiftAccountsViewStates(t *testing.T) {
	b, _, _, dir := newBorrowTestRig(t)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	rowsJSON := `[
		{"uid":"u1","nickname":"唐","access_token":"AT1","expiresAt":` + strconv.FormatInt(far, 10) + `},
		{"uid":"u2","nickname":"zhq","access_token":"AT2","expiresAt":` + strconv.FormatInt(far, 10) + `},
		{"uid":"u3","nickname":"呦","access_token":"AT3","expiresAt":` + strconv.FormatInt(far, 10) + `,"needs_relogin":true}
	]`
	ownerJSON := `{"accounts":{
		"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300},
		"u2":{"owner":"official_client","reason":"handoff_snapshot","updatedBy":"switch_handoff","updatedAt":400},
		"u3":{"owner":"revoked","reason":"revoked","updatedBy":"refresh","updatedAt":500}
	}}`
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(rowsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(ownerJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := b.Accounts()
	byUID := map[string]map[string]any{}
	for _, r := range rows {
		byUID[fmt.Sprint(r["uid"])] = r
	}
	if byUID["u1"]["shift_state"] != pool.ShiftStateOfficial || byUID["u1"]["token_status"] != "ready" || byUID["u1"]["owner"] != "official_client" {
		t.Fatalf("u1 official state mismatch: %+v", byUID["u1"])
	}
	if byUID["u2"]["shift_state"] != pool.ShiftStateNormal {
		t.Fatalf("u2 snapshot should be normal: %+v", byUID["u2"])
	}
	if byUID["u3"]["shift_state"] != pool.ShiftStateRevoked || byUID["u3"]["token_status"] != "revoked" || byUID["u3"]["owner"] != "revoked" {
		t.Fatalf("u3 revoked state mismatch: %+v", byUID["u3"])
	}
	raw, _ := json.Marshal(rows)
	for _, leak := range []string{"AT1", "AT2", "AT3", "access_token", "refresh_token"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("view leaked %q: %s", leak, raw)
		}
	}
}

// 覆盖矩阵 SB-VIRT-02：已吊销账号不允许新加入账号池；混选时跳过吊销号并返回列表。
// 编号 SB-VIRT-02 | 场景 吊销号/混合勾选 | 输入 accounts 含 revoked + ready |
// 预期 纯吊销报错；混合只加可用号并回传 revoked | 实际 AddVirtualAccounts 断言 | 覆盖目标 入池边界
func TestShiftAddVirtualAccountsSkipsRevoked(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	accounts := `[
		{"uid":"u2","nickname":"呦","access_token":"AT2","needs_relogin":true},
		{"uid":"u3","nickname":"海梅","access_token":"AT3"}
	]`
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(accounts), 0o600); err != nil {
		t.Fatal(err)
	}
	owners := `{"accounts":{"u2":{"owner":"revoked","reason":"revoked","updatedAt":500}}}`
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(owners), 0o600); err != nil {
		t.Fatal(err)
	}
	onlyRevoked := b.AddVirtualAccounts([]string{"u2"})
	if onlyRevoked["ok"] != false || !strings.Contains(fmt.Sprint(onlyRevoked["error"]), "吊销") {
		t.Fatalf("adding revoked only must fail: %+v", onlyRevoked)
	}
	res := b.AddVirtualAccounts([]string{"u2", "u3"})
	if res["ok"] != true || res["added"] != 1 {
		t.Fatalf("mixed add result = %+v", res)
	}
	revoked, _ := res["revoked"].([]string)
	if len(revoked) != 1 || revoked[0] != "u2" {
		t.Fatalf("revoked skipped list = %+v", res)
	}
	if p.AuthByUID("u2") != nil || p.AuthByUID("u3") == nil || !p.AuthByUID("u3").ShiftBorrowVirtual {
		t.Fatalf("pool membership mismatch: u2=%v u3=%v", p.AuthByUID("u2"), p.AuthByUID("u3"))
	}
}

// 覆盖矩阵 SB-SCAN-05：借用 AT 被网关 401 判失效后的本地隔离——Shift 文件仍是同一
// 枚 AT 时持续保持 revoked、不借用；Shift 换成新 AT（重登/续期）后自动清标记并恢复。
// 编号 SB-SCAN-05 | 场景 401 失效 AT 未更新/已换新 | 输入 accounts.json 同 AT→新 AT |
// 预期 同 AT 保持 revoked 不借用；新 AT 恢复 normal+借用+清 failed 标记 | 实际 scanOnce 断言 | 覆盖目标 防同一坏 AT 反复 401
func TestShiftBorrowFailedATQuarantineUntilNewAT(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	accounts := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(accounts, []byte(`[{"uid":"u1","access_token":"shift-at-1"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !p.ShiftBorrowed("u1") || a.AccessTokenValue() != "shift-at-1" {
		t.Fatalf("initial borrow mismatch: borrowed=%v at=%q", p.ShiftBorrowed("u1"), a.AccessTokenValue())
	}
	// 模拟网关 401 后 handler 的本地隔离动作
	p.MarkShiftAuthFailed("u1", "shift-at-1")
	a.ClearBorrowedAccessToken()
	// scanOnce 重读相同 AT：不得恢复借用/选号。
	b.scanOnce()
	if st, _ := p.Status("u1"); st.ShiftState != pool.ShiftStateRevoked {
		t.Fatalf("same failed AT should stay revoked: %q", st.ShiftState)
	}
	if b.IsBorrowed("u1") || p.CanTouch("u1") || p.Pick() != nil {
		t.Fatalf("failed AT must stay frozen: borrowed=%v touch=%v pick=%v", b.IsBorrowed("u1"), p.CanTouch("u1"), p.Pick())
	}
	if p.ShiftFailedAT("u1") != "shift-at-1" {
		t.Fatalf("failed AT marker=%q", p.ShiftFailedAT("u1"))
	}
	// Shift 换新 AT：自动解除隔离并恢复借用。
	if err := os.WriteFile(accounts, []byte(`[{"uid":"u1","access_token":"shift-at-2"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	st, _ := p.Status("u1")
	if st.ShiftState != pool.ShiftStateNormal || !b.IsBorrowed("u1") || a.AccessTokenValue() != "shift-at-2" {
		t.Fatalf("new AT should recover borrow: state=%q borrowed=%v at=%q", st.ShiftState, b.IsBorrowed("u1"), a.AccessTokenValue())
	}
	if p.ShiftFailedAT("u1") != "" {
		t.Fatalf("failed AT marker not cleared: %q", p.ShiftFailedAT("u1"))
	}
}

// 覆盖矩阵 SB-LOG-01：Shift 自身 error.log 的 401（当前 AT 被鉴权拒绝）视同吊销——
// 不借用、冻结、列表/添加均判吊销；Shift 续期（refreshedAt 更新）后自动恢复。
// 编号 SB-LOG-01 | 场景 error.log 401 证据判定/恢复 | 输入 accounts refreshedAt + error.log |
// 预期 401 晚于 refreshedAt→revoked 不借用且加池被拒；refreshedAt 更新→恢复借用 | 实际 scanOnce/Accounts/AddVirtualAccounts 断言 | 覆盖目标 面板与 Shift 异常状态同步
func TestShiftBorrowErrorLog401MarksRevokedUntilRenewed(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	acc := filepath.Join(dir, "accounts.json")
	writeAcc := func(at string, refreshedAt int64) {
		t.Helper()
		raw := `[{"uid":"u1","id":"aid-1","nickname":"唐","access_token":"` + at + `","expiresAt":` +
			strconv.FormatInt(far, 10) + `,"refreshedAt":` + strconv.FormatInt(refreshedAt, 10) + `}]`
		if err := os.WriteFile(acc, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAcc("shift-at-old", 1000)
	errLog := filepath.Join(dir, "error.log")
	line := `{"appVersion":"0.10.8","detail":"account=1 source=credits hop=summary http_status=401 response_code=401","kind":"backend","message":"上游接口返回鉴权拒绝","ts":2000}` + "\n"
	if err := os.WriteFile(errLog, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if b.IsBorrowed("u1") || a.BorrowedAccessTokenValue() != "" {
		t.Fatalf("401-invalid AT must not be borrowed: borrowed=%v at=%q", b.IsBorrowed("u1"), a.BorrowedAccessTokenValue())
	}
	if p.ShiftStateOf("u1") != pool.ShiftStateRevoked || !p.Held("u1") || p.CanTouch("u1") || p.Pick() != nil {
		t.Fatalf("401-invalid account must freeze: state=%q held=%v touch=%v pick=%v", p.ShiftStateOf("u1"), p.Held("u1"), p.CanTouch("u1"), p.Pick())
	}
	if b.Stats()["revoked"] != 1 {
		t.Fatalf("revoked stat = %+v", b.Stats())
	}
	rows := b.Accounts()
	if len(rows) != 1 || rows[0]["shift_state"] != pool.ShiftStateRevoked || rows[0]["token_status"] != "revoked" {
		t.Fatalf("scan view should show revoked: %+v", rows)
	}
	if res := b.AddVirtualAccounts([]string{"u1"}); res["ok"] != false || !strings.Contains(fmt.Sprint(res["error"]), "吊销") {
		t.Fatalf("adding log-revoked account must be rejected: %+v", res)
	}
	// Shift 续期/重登后 refreshedAt 晚于旧 401：旧证据失效，恢复借用新 AT。
	writeAcc("shift-at-new", 3000)
	b.scanOnce()
	if !b.IsBorrowed("u1") || a.AccessTokenValue() != "shift-at-new" || p.ShiftStateOf("u1") != pool.ShiftStateNormal {
		t.Fatalf("renewed AT should recover: borrowed=%v at=%q state=%q", b.IsBorrowed("u1"), a.AccessTokenValue(), p.ShiftStateOf("u1"))
	}
}

// 覆盖矩阵 SB-LOG-02：gateway-rejections（按 accountId）与 refresh-audit revoked
// 同样作为吊销证据，仅当时间晚于 refreshedAt；旧证据不得误伤正常借用。
// 编号 SB-LOG-02 | 场景 旧证据过滤 + 双来源证据 | 输入 gateway-rejections / refresh-audit |
// 预期 900≤1000 不吊销→2000 吊销→续期 3000 恢复→audit 4000 再吊销 | 实际 scanOnce/stat 变更断言 | 覆盖目标 证据时效与来源完整
func TestShiftBorrowGatewayRejectAndAuditRevoked(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	acc := filepath.Join(dir, "accounts.json")
	writeAcc := func(at string, refreshedAt int64) {
		t.Helper()
		raw := `[{"uid":"u1","id":"aid-1","access_token":"` + at + `","expiresAt":` +
			strconv.FormatInt(far, 10) + `,"refreshedAt":` + strconv.FormatInt(refreshedAt, 10) + `}]`
		if err := os.WriteFile(acc, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAcc("shift-at-1", 1000)
	gw := filepath.Join(dir, "gateway-rejections.json")
	// 旧于 refreshedAt 的拒绝证据：忽略，正常借用。
	if err := os.WriteFile(gw, []byte(`{"aid-1":900}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !b.IsBorrowed("u1") || p.ShiftStateOf("u1") != pool.ShiftStateNormal {
		t.Fatalf("stale gateway rejection must be ignored: borrowed=%v state=%q", b.IsBorrowed("u1"), p.ShiftStateOf("u1"))
	}
	// 新于 refreshedAt：吊销。
	if err := os.WriteFile(gw, []byte(`{"aid-1":2000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !b.filesChanged() {
		t.Fatal("gateway-rejections change must trigger rescan")
	}
	b.scanOnce()
	if b.IsBorrowed("u1") || p.ShiftStateOf("u1") != pool.ShiftStateRevoked {
		t.Fatalf("fresh gateway rejection must revoke: borrowed=%v state=%q", b.IsBorrowed("u1"), p.ShiftStateOf("u1"))
	}
	if b.filesChanged() {
		t.Fatal("filesChanged must be false after scan consumed new stat")
	}
	// Shift 续期：refreshedAt=3000 覆盖两条旧证据 → 恢复。
	writeAcc("shift-at-2", 3000)
	b.scanOnce()
	if !b.IsBorrowed("u1") || a.AccessTokenValue() != "shift-at-2" || p.ShiftStateOf("u1") != pool.ShiftStateNormal {
		t.Fatalf("renewal should recover from gateway evidence: borrowed=%v at=%q state=%q", b.IsBorrowed("u1"), a.AccessTokenValue(), p.ShiftStateOf("u1"))
	}
	// refresh-audit revoked（account=1 序号对应 u1）晚于 refreshedAt：吊销。
	aud := filepath.Join(dir, "refresh-audit.jsonl")
	if err := os.WriteFile(aud, []byte(`{"ts":4000,"account":1,"trigger":"travel","outcome":"revoked","httpStatus":401}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !b.filesChanged() {
		t.Fatal("refresh-audit change must trigger rescan")
	}
	b.scanOnce()
	if b.IsBorrowed("u1") || p.ShiftStateOf("u1") != pool.ShiftStateRevoked {
		t.Fatalf("audit revoked must revoke: borrowed=%v state=%q", b.IsBorrowed("u1"), p.ShiftStateOf("u1"))
	}
	// error.log 变化同样触发 5 秒级探测（无文件时为 false，创建后为 true）。
	if err := os.WriteFile(filepath.Join(dir, "error.log"), []byte(`{"ts":5000,"detail":"account=1 http_status=401"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !b.filesChanged() {
		t.Fatal("error.log change must trigger rescan")
	}
}

// 覆盖矩阵 SB-LOG-03：证据文件缺失/损坏/无关行时零误伤且不 panic；损坏行被忽略。
// 编号 SB-LOG-03 | 场景 证据缺失与坏行 | 输入 空目录 / 坏 gateway JSON / 坏行 JSONL |
// 预期 正常借用、无吊销 | 实际 scanOnce 断言 | 覆盖目标 降级零回归
func TestShiftBorrowEvidenceMissingOrBroken(t *testing.T) {
	b, _, a, dir := newBorrowTestRig(t)
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(`[{"uid":"u1","id":"aid-1","access_token":"at-ok","refreshedAt":1000}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gateway-rejections.json"), []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "error.log"), []byte("not-json\n{\"ts\":2000,\"detail\":\"account=1 http_status=500\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "refresh-audit.jsonl"), []byte("{\"ts\":2000,\"account\":1,\"outcome\":\"refreshed\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()
	if !b.IsBorrowed("u1") || a.AccessTokenValue() != "at-ok" {
		t.Fatalf("broken/missing evidence must not block borrow: borrowed=%v at=%q", b.IsBorrowed("u1"), a.AccessTokenValue())
	}
}

// 覆盖矩阵 SB-VIRT-03：面板移除借用槽位 → 清单删 uid、内存借用态清除、扫描不再加回、
// Shift 目录零改动。修复「移除=删 Shift 凭据」误判的真实根因（移除不删清单被扫描器复活）。
// 编号 SB-VIRT-03 | 场景 移除借用槽位防复活与幂等 | 输入 入池 u2 → RemoveVirtualAccount(u2)
// → 模拟面板 Pool.Remove → scanOnce → 再次 RemoveVirtualAccount |
// 预期 removed=true→false、清单不含 u2、池内无 u2、accounts.json 字节不变 |
// 实际 磁盘+内存断言 | 覆盖目标 面板移除闭环 + Shift 只读保证
func TestShiftRemoveVirtualAccountNoResurrect(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	accPath := filepath.Join(dir, "accounts.json")
	accRaw := `[{"uid":"u2","id":"aid-2","nickname":"槽位二","domain":"www.codebuddy.cn","access_token":"AT2"}]`
	if err := os.WriteFile(accPath, []byte(accRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := b.AddVirtualAccounts([]string{"u2"}); res["ok"] != true || res["added"] != 1 {
		t.Fatalf("setup add = %+v", res)
	}
	if !b.IsBorrowed("u2") || p.AuthByUID("u2") == nil {
		t.Fatal("setup: u2 should be borrowed slot")
	}

	res := b.RemoveVirtualAccount("u2")
	if res["ok"] != true || res["removed"] != true {
		t.Fatalf("remove result = %+v", res)
	}
	if b.loadManifest()["u2"] {
		t.Fatal("manifest still contains u2 after remove")
	}
	if a := p.AuthByUID("u2"); a != nil {
		if a.BorrowedAccessTokenValue() != "" {
			t.Fatalf("borrowed AT not cleared: %q", a.BorrowedAccessTokenValue())
		}
	}
	if p.ShiftHeld("u2") || b.IsBorrowed("u2") {
		t.Fatal("borrow/hold flags not cleared")
	}

	// 面板随后 Pool.Remove；扫描器不得按旧清单把槽位加回。
	p.Remove("u2")
	b.scanOnce()
	if p.AuthByUID("u2") != nil {
		t.Fatal("removed slot resurrected by scanner")
	}

	// 幂等：已不在清单时返回 removed=false 且不动池。
	if res = b.RemoveVirtualAccount("u2"); res["ok"] != true || res["removed"] != false {
		t.Fatalf("second remove = %+v", res)
	}
	// Shift 目录只读：accounts.json 字节不变，清单文件在面板数据目录。
	after, err := os.ReadFile(accPath)
	if err != nil || string(after) != accRaw {
		t.Fatalf("Shift accounts.json was modified: %q err=%v", after, err)
	}
	if strings.HasPrefix(b.manifestPath(), dir+string(os.PathSeparator)) {
		// manifestPath 与 state.json 同目录，rig 里 state.json 也在 dir；这里只确认
		// 写的是面板数据文件而不是 Shift 目录的 accounts.json。
		if filepath.Base(b.manifestPath()) == "accounts.json" {
			t.Fatalf("manifest path collides with Shift accounts.json: %s", b.manifestPath())
		}
	}
}
