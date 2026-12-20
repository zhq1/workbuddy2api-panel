package pool

import (
	"slices"
	"testing"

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
