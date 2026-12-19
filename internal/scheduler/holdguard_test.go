package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// TC-G1：排程统一门 canTouch 逐实例覆盖。
func TestSchedulerCanTouchMatrix(t *testing.T) {
	cases := []struct {
		name  string
		ready bool
		held  string
		want  bool
	}{
		{"就绪-空闲", true, "none", true},
		{"就绪-人工冻结", true, "official", false},
		{"就绪-客户端冻结", true, "desktop", false},
		{"未就绪-空闲", false, "none", false},
		{"未就绪-冻结", false, "desktop", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pool.New("")
			defer p.Close()
			p.Add(&auth.Auth{UID: "u", AccessToken: "at"})
			switch c.held {
			case "official":
				p.SetOfficialHeld("u", true)
			case "desktop":
				p.SetDesktopHeld("u", true)
			}
			p.SetHoldReady(c.ready)
			s := New(Config{Pool: p})
			if got := s.canTouch("u"); got != c.want {
				t.Errorf("canTouch=%v want %v", got, c.want)
			}
		})
	}
}

// TC-G1b：此前漏判的四个入口在冻结/未就绪时必须在发上游前返回。
// Upstream 故意为 nil——若守卫失效就会 panic，属于强断言。
func TestSchedulerHeldEntriesDoNotCallUpstream(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	s := New(Config{Pool: p}) // Upstream == nil
	a := p.AuthByUID("u")
	if a == nil {
		t.Fatal("auth missing")
	}

	entries := []struct {
		name string
		run  func()
	}{
		{"checkinGlobal", func() { s.checkinGlobal(a) }},
		{"claimGiftQuiet", func() { s.claimGiftQuiet(a) }},
		{"noteBalanceAuthFailure", func() { /* 见下一轮 fresh 状态 */ }},
	}
	for _, held := range []string{"official", "desktop", "notReady"} {
		t.Run(held, func(t *testing.T) {
			p.SetOfficialHeld("u", held == "official")
			p.SetDesktopHeld("u", held == "desktop")
			p.SetHoldReady(held != "notReady")
			for _, e := range entries {
				t.Run(e.name, func(t *testing.T) { e.run() }) // 不 panic 即通过
			}
			// 探针：冻结/未就绪时直接返回提示，不触碰 Upstream。
			_, _, _, detail := s.fireCapabilityProbe(nil, "u", "m")
			if detail == "" {
				t.Error("冻结时探针应返回暂停原因")
			}
			// 补签：返回哨兵错误，不能当作上游失败。
			if _, err := s.checkinOne(a, "u"); err != ErrAccountHeldByClient {
				t.Errorf("checkinOne err=%v want ErrAccountHeldByClient", err)
			}
		})
	}
}

// TC-G1c：noteBalanceAuthFailure 在冻结后不再 refresh（RT 轮换是凭据冲突高危动作）。
func TestBalance401HeldSkipsRefresh(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u", AccessToken: "at", RefreshToken: "rt"})
	p.SetDesktopHeld("u", true)
	s := New(Config{Pool: p}) // Upstream == nil：若仍 refresh 会 panic
	s.noteBalanceAuthFailure(p.AuthByUID("u"), "u", nil)
}

// TC-G1d：恢复就绪且解冻后，四个入口重新放行（Upstream nil 时会 panic，故只验 canTouch）。
func TestSchedulerCanTouchRestored(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u", AccessToken: "at"})
	p.SetDesktopHeld("u", true)
	p.SetHoldReady(false)
	s := New(Config{Pool: p})
	if s.canTouch("u") {
		t.Fatal("冻结+未就绪应拒绝")
	}
	p.SetDesktopHeld("u", false)
	p.SetHoldReady(true)
	if !s.canTouch("u") {
		t.Fatal("解冻+就绪后应放行")
	}
	_ = time.Now()
}

// TC-G2：owner 闸门拒绝的 refresh 不是上游判死——保活不得计 session dead / 禁用。
func TestKeepaliveOwnerGateBlockDoesNotPenalize(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1})
	c := upstream.New()
	c.RefreshGuard = func(uid, rt string) error { return upstream.ErrRefreshOwnerBlocked }
	s := New(Config{Pool: p, Upstream: c})
	s.runKeepalive(context.Background(), false, false, true)
	st, ok := p.Status("u")
	if !ok {
		t.Fatal("account missing")
	}
	if st.SessionDeadFails != 0 || st.Disabled || st.RenewDead {
		t.Fatalf("闸门拒绝被误罚: sessionDead=%d disabled=%v renewDead=%v", st.SessionDeadFails, st.Disabled, st.RenewDead)
	}
}

// TC-G3：余额 401 求证遇到 owner 闸门拒绝时直接返回，不记 backoff、不判死。
func TestBalance401OwnerGateBlockDoesNotPenalize(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u", AccessToken: "at", RefreshToken: "rt"})
	c := upstream.New()
	c.RefreshGuard = func(uid, rt string) error { return upstream.ErrRefreshOwnerBlocked }
	s := New(Config{Pool: p, Upstream: c})
	ue := &upstream.Error{Status: 401, Msg: "unauthorized"}
	s.noteBalanceAuthFailure(p.AuthByUID("u"), "u", ue)
	st, _ := p.Status("u")
	if st.SessionDeadFails != 0 || st.Disabled || st.RenewDead {
		t.Fatalf("闸门拒绝被误罚: sessionDead=%d disabled=%v renewDead=%v", st.SessionDeadFails, st.Disabled, st.RenewDead)
	}
	if !errors.Is(upstream.ErrRefreshOwnerBlocked, upstream.ErrRefreshBlocked) {
		t.Fatal("owner 错误必须归属父 sentinel")
	}
}
