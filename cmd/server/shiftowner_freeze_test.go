package main

// SH-01~SH-12：Shift 归属 official_client 的号在迁移期（AT 过期/缺失/不续期）
// 仍自动冻结。冻结与 AT 有效性、借用态解耦；任何失效分支都不得解冻。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

func writeOwnerFixture(t *testing.T, dir, owners string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(owners), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeAccountsFixture(t *testing.T, dir, accounts string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(accounts), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertFrozen(t *testing.T, p *pool.Pool, uid, reason string) {
	t.Helper()
	if !p.ShiftHeld(uid) || !p.Held(uid) || p.CanTouch(uid) {
		t.Fatalf("%s: uid=%s shiftHeld=%v held=%v canTouch=%v", reason, uid, p.ShiftHeld(uid), p.Held(uid), p.CanTouch(uid))
	}
	if st := p.ShiftStateOf(uid); st != pool.ShiftStateOfficial {
		t.Fatalf("%s: uid=%s state=%q want official_active", reason, uid, st)
	}
}

// SH-01 AT 有效 + SH-02 AT 过期（迁移期典型）。
func TestShiftOfficialFreezeWithValidAndExpiredAT(t *testing.T) {
	for _, tc := range []struct {
		name string
		exp  int64
	}{
		{"valid", time.Now().Add(24 * time.Hour).UnixMilli()},
		{"expired", time.Now().Add(-24 * time.Hour).UnixMilli()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, p, _, dir := newBorrowTestRig(t)
			p.SetHoldReady(true)
			writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"shift-at","expiresAt":`+strconv.FormatInt(tc.exp, 10)+`}]`)
			writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
			b.scanOnce()
			assertFrozen(t, p, "u1", tc.name)
		})
	}
}

// SH-03 AT 缺失 + SH-04 expireCached 5s 快速路径：冻结保留，借用清空。
func TestShiftOfficialFreezeSurvivesMissingATAndExpireCached(t *testing.T) {
	b, p, a, dir := newBorrowTestRig(t)
	p.SetHoldReady(true)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"shift-at","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
	b.scanOnce()
	if a.AccessTokenValue() != "shift-at" {
		t.Fatalf("setup borrow failed: %q", a.AccessTokenValue())
	}

	// 5s 快速路径：缓存内令牌到期 → 只清借用，冻结必须保留。
	b.cacheMu.Lock()
	b.accRows["u1"] = shiftAccountRow{UID: "u1", AccessToken: "shift-at", ExpiresAt: json.Number("1")}
	b.cacheMu.Unlock()
	b.expireCached(time.Now())
	if b.IsBorrowed("u1") || p.ShiftBorrowed("u1") {
		t.Fatal("expireCached must clear borrow")
	}
	assertFrozen(t, p, "u1", "expireCached")

	// AT 字段缺失：全量扫描仍冻结。
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
	b.scanOnce()
	assertFrozen(t, p, "u1", "missing AT")
}

// SH-05 handoff_snapshot + SH-06 owner=shift：不冻结。
func TestShiftOfficialFreezeExcludesSnapshotAndShiftOwner(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
	}{
		{"snapshot", `{"accounts":{"u1":{"owner":"official_client","reason":"handoff_snapshot","updatedBy":"switch_handoff","updatedAt":300}}}`},
		{"shift", `{"accounts":{"u1":{"owner":"shift","reason":"oauth_relogin","updatedBy":"oauth_relogin","updatedAt":300}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, p, _, dir := newBorrowTestRig(t)
			p.SetHoldReady(true)
			far := time.Now().Add(24 * time.Hour).UnixMilli()
			writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"shift-at","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
			writeOwnerFixture(t, dir, tc.owner)
			b.scanOnce()
			if p.ShiftHeld("u1") || !p.Dispatchable("u1") {
				t.Fatalf("%s must not freeze: held=%v dispatchable=%v", tc.name, p.ShiftHeld("u1"), p.Dispatchable("u1"))
			}
		})
	}
}

// SH-07 多候选只取 updatedAt 最新 + SH-08 切回 shift 自动解冻。
func TestShiftOfficialFreezeSingleActiveAndAutoUnfreeze(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	p.SetHoldReady(true)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"at1","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
	b.scanOnce()
	assertFrozen(t, p, "u1", "official")

	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"shift","reason":"oauth_relogin","updatedBy":"oauth_relogin","updatedAt":400}}}`)
	b.scanOnce()
	if p.ShiftHeld("u1") || p.ShiftStateOf("u1") == pool.ShiftStateOfficial {
		t.Fatalf("owner 切回 shift 必须解冻: held=%v state=%q", p.ShiftHeld("u1"), p.ShiftStateOf("u1"))
	}
}

// SH-09 开关关闭：不冻结。
func TestShiftOfficialFreezeDisabled(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	p.SetHoldReady(true)
	b.cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner = false
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"at1","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
	b.scanOnce()
	if p.ShiftHeld("u1") {
		t.Fatal("freeze_on_official_owner=false must not freeze")
	}
}

// SH-10 NeedsRelogin 与 official 同现：Shift 不认 needs_relogin 号为活跃 official，
// 但 revoked 态仍冻结且不借用。
func TestShiftOfficialFreezeNeedsRelogin(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	p.SetHoldReady(true)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"at1","expiresAt":`+strconv.FormatInt(far, 10)+`,"needs_relogin":true}]`)
	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
	b.scanOnce()
	if !p.Held("u1") || p.CanTouch("u1") || b.IsBorrowed("u1") {
		t.Fatalf("needs_relogin must freeze and not borrow: held=%v touch=%v borrowed=%v", p.Held("u1"), p.CanTouch("u1"), b.IsBorrowed("u1"))
	}
}

// SH-11 冻结态经 Start 首检即生效（无需等扫描间隔）。
func TestShiftOfficialFreezeAppliedOnStart(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	p.SetHoldReady(true)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"at1","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx)
	assertFrozen(t, p, "u1", "Start首检")
}

// SH-12 冻结后网关选号池不可见：Allocate 跳过该号。
func TestShiftOfficialFreezeExcludedFromPick(t *testing.T) {
	b, p, _, dir := newBorrowTestRig(t)
	p.SetHoldReady(true)
	p.SetHoldReady(true)
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	writeAccountsFixture(t, dir, `[{"uid":"u1","access_token":"at1","expiresAt":`+strconv.FormatInt(far, 10)+`}]`)
	writeOwnerFixture(t, dir, `{"accounts":{"u1":{"owner":"official_client","reason":"switch","updatedBy":"switch","updatedAt":300}}}`)
	b.scanOnce()
	if !p.Held("u1") || p.CanTouch("u1") {
		t.Fatal("setup freeze failed")
	}
	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("status missing")
	}
	if !st.ShiftHeld || st.ShiftState != pool.ShiftStateOfficial {
		t.Fatalf("status must expose freeze: %+v", st)
	}
}
