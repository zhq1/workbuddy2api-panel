package pool

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// 覆盖矩阵 SB-POOL-06：Shift 借用号只有「余额未知」（creditsTotal=0，虚拟槽位零探针）
// 才豁免积分保底；余额已知的真实账号即使正在借用 AT，也必须按 credit_floor 治理。
// 编号 SB-POOL-06 | 场景 借用号收费模型保底边界 | 输入 floor=10 + 目录倍率 x1.0 +
// (虚拟槽位 0/0, 借用真实号 0/100, 借用真实号 0/0, 解除借用 0/100) |
// 预期 虚拟槽位与未知余额豁免、已知触底借用号仍被拦、解除借用仍被拦 | 实际 floorBlockedForModel/Pick 断言 | 覆盖目标 治理参数对借用号不失效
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
	p.SetCredits("v-borrow", 0, 0) // 虚拟槽位：余额未知
	if p.floorBlockedForModel(p.byUID["v-borrow"], "paid-model", time.Now()) {
		t.Fatal("借用槽位（余额未知）不得被积分保底拦截")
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
	// 真实账号借用 AT 但余额已知且触底：治理参数不失效，仍被保底拦截。
	own := &auth.Auth{UID: "u-own", AccessToken: "own-at", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	own.SetBorrowedAccessToken("shift-at")
	p.Add(own)
	p.SetShiftBorrowed("u-own", true)
	p.SetCredits("u-own", 0, 100)
	if !p.floorBlockedForModel(p.byUID["u-own"], "paid-model", time.Now()) {
		t.Fatal("余额已知的借用号必须照常按 credit_floor 拦截")
	}
	// 借用真实号但余额未知（creditsTotal=0）：与虚拟槽位同口径豁免。
	own.ClearBorrowedAccessToken()
	p.SetShiftBorrowed("u-own", false)
	p.SetCredits("u-own", 0, 0)
	own.SetBorrowedAccessToken("shift-at")
	p.SetShiftBorrowed("u-own", true)
	if p.floorBlockedForModel(p.byUID["u-own"], "paid-model", time.Now()) {
		t.Fatal("余额未知的借用号不应被本地余额保底误杀")
	}
	// 解除借用后，普通触底号恢复既有拦截口径（本来就拦，显式钉住）。
	p.SetShiftBorrowed("u-own", false)
	own.ClearBorrowedAccessToken()
	p.SetCredits("u-own", 0, 100)
	if !p.floorBlockedForModel(p.byUID["u-own"], "paid-model", time.Now()) {
		t.Fatal("解除借用后普通触底号必须恢复被保底拦截")
	}
}
