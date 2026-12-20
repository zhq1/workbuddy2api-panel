package pool

import (
	"slices"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// 覆盖矩阵 SB-POOL-01：Shift 归属冻结与既有冻结来源等价——退出选号/任务，
// CanTouch=false，状态与 HeldUIDs 可见；解除后恢复。
func TestShiftHeldFreezesAccount(t *testing.T) {
	p := New("")
	a := &auth.Auth{UID: "u-shift", AccessToken: "at", RefreshToken: "rt"}
	p.Add(a)

	if !p.SetShiftHeld("u-shift", true) {
		t.Fatal("set shift hold failed")
	}
	if !p.ShiftHeld("u-shift") || !p.Held("u-shift") || p.CanTouch("u-shift") {
		t.Fatalf("hold state inconsistent: shift=%v held=%v touch=%v",
			p.ShiftHeld("u-shift"), p.Held("u-shift"), p.CanTouch("u-shift"))
	}
	st, ok := p.Status("u-shift")
	if !ok || !st.ShiftHeld {
		t.Fatalf("status missing shift held: %+v %v", st, ok)
	}
	if !slices.Contains(p.HeldUIDs(), "u-shift") {
		t.Fatalf("HeldUIDs missing uid: %v", p.HeldUIDs())
	}
	if !p.SetShiftHeld("u-shift", false) {
		t.Fatal("clear shift hold failed")
	}
	if p.ShiftHeld("u-shift") || p.Held("u-shift") || !p.CanTouch("u-shift") {
		t.Fatal("account should be usable after release")
	}
}

// 覆盖矩阵 SB-POOL-02：对不存在的 uid 置位不改变任何状态（幂等、无副作用）。
func TestShiftHeldUnknownUID(t *testing.T) {
	p := New("")
	if p.SetShiftHeld("not-exist", true) {
		t.Fatal("unknown uid should not be held")
	}
	if p.ShiftHeld("not-exist") || p.Held("not-exist") {
		t.Fatal("unknown uid must stay unheld")
	}
}

// 覆盖矩阵 SB-POOL-03：Shift 已吊销状态独立于官方占用：同样冻结（Held/CanTouch），
// 状态透出 revoked，可由 ShiftRevokedUIDs 单独列出；清除后恢复。
func TestShiftRevokedStateBlocksAccount(t *testing.T) {
	p := New("")
	a := &auth.Auth{UID: "u-revoked", AccessToken: "at", RefreshToken: "rt"}
	p.Add(a)
	if !p.SetShiftState("u-revoked", ShiftStateRevoked) {
		t.Fatal("set revoked state failed")
	}
	if p.ShiftHeld("u-revoked") {
		t.Fatal("revoked must not be mixed into official held")
	}
	if !p.Held("u-revoked") || p.CanTouch("u-revoked") {
		t.Fatalf("revoked state must freeze account: held=%v touch=%v", p.Held("u-revoked"), p.CanTouch("u-revoked"))
	}
	if got := p.Pick(); got != nil {
		t.Fatalf("revoked account must not be picked: %+v", got)
	}
	if got := p.QuotaScanTargets([]string{"m"}, 8, time.Now()); len(got) != 0 {
		t.Fatalf("revoked account must not be quota-scanned: %+v", got)
	}
	st, ok := p.Status("u-revoked")
	if !ok || st.ShiftState != ShiftStateRevoked {
		t.Fatalf("status shift_state mismatch: %+v %v", st, ok)
	}
	if ids := p.ShiftRevokedUIDs(); len(ids) != 1 || ids[0] != "u-revoked" {
		t.Fatalf("ShiftRevokedUIDs = %v", ids)
	}
	if !slices.Contains(p.HeldUIDs(), "u-revoked") {
		t.Fatalf("HeldUIDs missing revoked account: %v", p.HeldUIDs())
	}
	if !p.SetShiftState("u-revoked", ShiftStateNormal) {
		t.Fatal("clear revoked state failed")
	}
	if p.Held("u-revoked") || !p.CanTouch("u-revoked") {
		t.Fatal("account should recover after leaving revoked state")
	}
	if got := p.Pick(); got != a {
		t.Fatalf("account should be pickable after recovery: %+v", got)
	}
	if got := p.QuotaScanTargets([]string{"m"}, 8, time.Now()); len(got) == 0 {
		t.Fatal("recovered account should be quota-scannable")
	}
	if len(p.ShiftRevokedUIDs()) != 0 {
		t.Fatalf("revoked list should be empty: %v", p.ShiftRevokedUIDs())
	}
}
