package pool

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// 覆盖矩阵 SB-POOL-06：Shift 借用号本地积分恒 0（余额未知、面板零探针不刷新），
// 不得被积分保底（credit floor）按收费模型拦死；普通触底号仍被拦；解除借用后恢复拦截。
// 编号 SB-POOL-06 | 场景 借用号收费模型保底豁免 | 输入 floor=10 + 目录倍率 x1.0 + credits=0 |
// 预期 借用号可选/floorBlocked=false，普通触底号被拦，解除借用后恢复被拦 | 实际 PickExcludingForRealm 断言 | 覆盖目标 借用号不被本地余额保底误杀
func TestShiftBorrowExemptFromCreditFloor(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	defer p.Close()
	p.SetHoldReady(true)
	p.SetCreditFloor(10)
	p.SetModelRateOf(func(realm, model string) string { return "1.0" })
	v := &auth.Auth{UID: "v-borrow", ShiftBorrowVirtual: true}
	p.Add(v)
	v.SetBorrowedAccessToken("shift-at")
	p.SetShiftBorrowed("v-borrow", true)
	p.SetCredits("v-borrow", 0, 0)
	if p.floorBlockedForModel(p.byUID["v-borrow"], "paid-model", time.Now()) {
		t.Fatal("借用号（余额未知）不得被积分保底拦截")
	}
	if got := p.PickExcludingForRealm(nil, "paid-model", "cn"); got == nil || got.UID != "v-borrow" {
		t.Fatalf("借用号应可选收费模型: %+v", got)
	}
	// 普通触底号同模型仍被保底拦截。
	normal := &auth.Auth{UID: "u-poor", AccessToken: "at", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p.Add(normal)
	p.SetCredits("u-poor", 0, 100)
	if !p.floorBlockedForModel(p.byUID["u-poor"], "paid-model", time.Now()) {
		t.Fatal("普通触底号必须仍被积分保底拦截")
	}
	// 借用解除后，同一账号（非虚拟普通号）恢复保底拦截。
	own := &auth.Auth{UID: "u-own", AccessToken: "own-at", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	own.SetBorrowedAccessToken("shift-at")
	p.Add(own)
	p.SetShiftBorrowed("u-own", true)
	p.SetCredits("u-own", 0, 100)
	if p.floorBlockedForModel(p.byUID["u-own"], "paid-model", time.Now()) {
		t.Fatal("借用中的普通号同样豁免保底")
	}
	p.SetShiftBorrowed("u-own", false)
	own.ClearBorrowedAccessToken()
	if !p.floorBlockedForModel(p.byUID["u-own"], "paid-model", time.Now()) {
		t.Fatal("解除借用后普通触底号必须恢复被保底拦截")
	}
}
