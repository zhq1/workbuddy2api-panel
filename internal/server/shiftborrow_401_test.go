package server

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// 覆盖矩阵 SB-401-01：Shift 借用号遇网关 401 不得走 refresh 求证、不得标「限流冷却」：
//   - 重扫发现 Shift 已吊销 → 立刻展示 revoked 冻结，不产生 cooldown；
//   - 重扫发现 Shift 已换新 AT → 不罚号、不冷却，下一请求用新 AT。
//
// 编号 SB-401-01 | 场景 借用号网关 401 | 输入 ErrSessionDead+401 HTML | 预期 rescan 触发、
// cooling=false、revoked 状态 | 实际 applyErrorPolicy + Pool.Status | 覆盖目标 401 误标修复
func TestGateway401ShiftBorrowNoRefreshNoCooldown(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.SetHoldReady(true)
	a := &auth.Auth{UID: "u-shift", ShiftBorrowVirtual: true}
	p.Add(a)
	if !a.SetBorrowedAccessToken("shift-at-1") {
		t.Fatal("set borrowed failed")
	}
	if !p.SetShiftBorrowed("u-shift", true) {
		t.Fatal("set shift borrowed failed")
	}

	rescans := 0
	renewed := false
	h := NewHandler(Config{
		Pool:         p,
		SoftCooldown: 600 * time.Second,
		ShiftBorrowRescan: func() map[string]any {
			rescans++
			if renewed {
				// 模拟 Shift 重扫拿到了新 AT
				a.SetBorrowedAccessToken("shift-at-2")
				p.SetShiftBorrowed("u-shift", true)
			}
			return map[string]any{"ok": true}
		},
	})
	body := "<html><head><title>401 Authorization Required</title></head><body>openresty</body></html>"
	h.applyErrorPolicy("u-shift", upstream.ErrSessionDead, body, "m", &upstream.Error{Status: 401})
	st, ok := p.Status("u-shift")
	if !ok {
		t.Fatal("account missing")
	}
	if rescans != 1 {
		t.Fatalf("rescan calls=%d want 1", rescans)
	}
	if st.Cooling || st.CoolRemaining > 0 {
		t.Fatalf("借用号 401 不得标限流冷却: cooling=%v rem=%d kind=%q", st.Cooling, st.CoolRemaining, st.CoolKind)
	}
	if st.ShiftState != pool.ShiftStateRevoked || !p.Held("u-shift") {
		t.Fatalf("重扫未换新 AT 时应本地冻结为吊销: state=%q held=%v", st.ShiftState, p.Held("u-shift"))
	}
	if st.Disabled {
		t.Fatalf("借用号不应被当成普通死号禁用（需保留 Shift 重登后自愈）: %+v", st)
	}
	if got := a.BorrowedAccessTokenValue(); got != "" {
		t.Fatalf("失效借用 AT 应清除: %q", got)
	}
	if p.ShiftFailedAT("u-shift") != "shift-at-1" {
		t.Fatalf("failed AT marker=%q want shift-at-1", p.ShiftFailedAT("u-shift"))
	}

	// Shift 换新 AT 后重扫：不罚号、不冷却，新 AT 生效。
	renewed = true
	h.applyErrorPolicy("u-shift", upstream.ErrSessionDead, body, "m", &upstream.Error{Status: 401})
	st, _ = p.Status("u-shift")
	if rescans != 2 {
		t.Fatalf("rescan calls=%d want 2", rescans)
	}
	if st.Cooling || st.CoolRemaining > 0 || st.Disabled {
		t.Fatalf("Shift 换新后不得冷却/禁用: %+v", st)
	}
	if got := a.AccessTokenValue(); got != "shift-at-2" {
		t.Fatalf("new borrowed AT=%q", got)
	}
}
