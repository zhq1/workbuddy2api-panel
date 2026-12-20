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

// 覆盖矩阵 SB-POOL-04：Shift 借用槽位/借用中账号必须被 CanTouch 拒绝（面板与后台
// 写任务不代操作），但网关选号（Pick，不走 CanTouch）仍可用；借用清除后恢复。
func TestCanTouchRejectsShiftBorrow(t *testing.T) {
	p := New("")
	defer p.Close()
	p.SetHoldReady(true)
	v := &auth.Auth{UID: "v-borrow", ShiftBorrowVirtual: true}
	p.Add(v)
	if !p.ShiftBorrowOnly("v-borrow") || p.CanTouch("v-borrow") {
		t.Fatalf("虚拟槽位（即使尚未借到 AT）也应拒绝 CanTouch: borrowOnly=%v canTouch=%v", p.ShiftBorrowOnly("v-borrow"), p.CanTouch("v-borrow"))
	}
	v.SetBorrowedAccessToken("shift-at")
	if !p.SetShiftBorrowed("v-borrow", true) {
		t.Fatal("set shift borrowed failed")
	}
	if !p.ShiftBorrowOnly("v-borrow") || p.CanTouch("v-borrow") {
		t.Fatalf("借用槽位必须拒绝 CanTouch: borrowOnly=%v canTouch=%v", p.ShiftBorrowOnly("v-borrow"), p.CanTouch("v-borrow"))
	}
	// 网关选号不经过 CanTouch：借用槽位仍必须可被 Pick 选中（推理能力不受影响）。
	if got := p.Pick(); got != v {
		t.Fatalf("借用槽位仍应可被网关选中: %+v", got)
	}
	// 主动配额扫描（真计费请求）也必须跳过借用号，只扫普通账号。
	normal := &auth.Auth{UID: "u-normal", AccessToken: "at-normal", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p.Add(normal)
	for _, tgt := range p.QuotaScanTargets([]string{"m-any"}, 8, time.Now()) {
		if tgt.UID == "v-borrow" {
			t.Fatalf("配额扫描不得命中 Shift 借用槽位: %+v", p.QuotaScanTargets([]string{"m-any"}, 8, time.Now()))
		}
	}
	// 非虚拟普通账号借用中：同样拒绝 CanTouch；清除借用后恢复。
	a := &auth.Auth{UID: "u-own", AccessToken: "own-at", RefreshToken: "own-rt", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p.Add(a)
	a.SetBorrowedAccessToken("shift-at-2")
	if !p.SetShiftBorrowed("u-own", true) {
		t.Fatal("set shift borrowed failed")
	}
	if !p.ShiftBorrowOnly("u-own") || p.CanTouch("u-own") {
		t.Fatalf("借用中账号必须拒绝 CanTouch: borrowOnly=%v canTouch=%v", p.ShiftBorrowOnly("u-own"), p.CanTouch("u-own"))
	}
	if !p.SetShiftBorrowed("u-own", false) {
		t.Fatal("clear shift borrowed failed")
	}
	a.ClearBorrowedAccessToken()
	if p.ShiftBorrowOnly("u-own") || !p.CanTouch("u-own") {
		t.Fatalf("解除借用后应恢复 CanTouch: borrowOnly=%v canTouch=%v", p.ShiftBorrowOnly("u-own"), p.CanTouch("u-own"))
	}
}

// 覆盖矩阵 SB-POOL-05：出站收口 Dispatchable 与任务守卫 CanTouch 职责分离——
// 借用号必须允许出站（网关推理/目录拉取，此前误用 CanTouch 导致 fetch models 报
// account held），但写任务仍被 CanTouch 拒绝；冻结/吊销/首检未就绪时出站一律拒绝。
// 编号 SB-POOL-05 | 场景 借用号出站放行 vs 任务拦截 | 输入 虚拟槽位/借用中/正常/frozen/revoked/holdReady=false |
// 预期 Dispatchable 放行借用号、拒绝冻结号；CanTouch 拒绝借用号与冻结号 | 实际 Pool 断言 | 覆盖目标 AllowDispatch 回归
func TestDispatchableAllowsShiftBorrow(t *testing.T) {
	p := New("")
	defer p.Close()
	p.SetHoldReady(true)
	v := &auth.Auth{UID: "v-borrow", ShiftBorrowVirtual: true}
	v.SetBorrowedAccessToken("shift-at")
	p.Add(v)
	if !p.SetShiftBorrowed("v-borrow", true) {
		t.Fatal("set shift borrowed failed")
	}
	if !p.Dispatchable("v-borrow") {
		t.Fatal("借用号出站（chat/目录拉取）必须放行 Dispatchable")
	}
	if p.CanTouch("v-borrow") {
		t.Fatal("借用号写任务必须仍被 CanTouch 拒绝")
	}
	// 借用号被官方占用冻结：出站同样拒绝。
	p.SetShiftHeld("v-borrow", true)
	if p.Dispatchable("v-borrow") {
		t.Fatal("冻结借用号不得出站")
	}
	p.SetShiftHeld("v-borrow", false)
	// 借用号吊销：出站拒绝。
	p.SetShiftState("v-borrow", ShiftStateRevoked)
	if p.Dispatchable("v-borrow") {
		t.Fatal("吊销借用号不得出站")
	}
	p.SetShiftState("v-borrow", ShiftStateNormal)
	if !p.Dispatchable("v-borrow") {
		t.Fatal("恢复 normal 后应允许出站")
	}
	// 普通号借用中：出站放行、CanTouch 拒绝。
	own := &auth.Auth{UID: "u-own", AccessToken: "own-at", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	own.SetBorrowedAccessToken("shift-at-2")
	p.Add(own)
	p.SetShiftBorrowed("u-own", true)
	if !p.Dispatchable("u-own") || p.CanTouch("u-own") {
		t.Fatalf("借用中普通号 dispatch=%v touch=%v want true/false", p.Dispatchable("u-own"), p.CanTouch("u-own"))
	}
	// 首检未就绪：出站与任务一律拒绝。
	p.SetHoldReady(false)
	if p.Dispatchable("u-own") || p.CanTouch("u-own") {
		t.Fatal("holdReady=false 必须拒绝出站与任务")
	}
	if p.Dispatchable("unknown-uid") {
		t.Fatal("unknown uid 不应放行")
	}
}
