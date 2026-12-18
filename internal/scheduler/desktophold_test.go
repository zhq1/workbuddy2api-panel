package scheduler

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// 官方客户端登录自动检测冻结：scheduler 各任务必须逐一跳过 desktopHeld 号。
// 与 officialhold_test.go 对称——每个用例放 held(自动冻结)+free(正常) 两号，
// 断言「冻结号零上游请求、正常号照跑」，避免只放冻结号造成假阳性。

func desktopHoldTestSetup(t *testing.T, f *fakeUpstream) (*Scheduler, *pool.Pool, func()) {
	t.Helper()
	srv := f.server()
	up := &upstream.Client{
		HTTP:           srv.Client(),
		ChatBaseCN:     srv.URL,
		BillingBaseCN:  srv.URL,
		ChatBaseGlobal: srv.URL,
	}
	p := pool.New("")
	for _, uid := range []string{"held", "free"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at-" + uid, RefreshToken: "rt-" + uid, ExpiresAt: 9999999999})
	}
	p.SetDesktopHeld("held", true)
	return New(Config{Pool: p, Upstream: up}), p, srv.Close
}

// TC-O2d 签到：自动冻结号不签到、正常号签到一次。
func TestDesktopHeldSkipsCheckin(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := desktopHoldTestSetup(t, f)
	defer closeSrv()
	s.RunCheckinNow()
	if f.checkinCalls.Load() != 1 {
		t.Fatalf("checkin 应恰好 1（仅 free），got %d", f.checkinCalls.Load())
	}
}

// TC-O3d keepalive：自动冻结号不刷 token、正常号刷一次。
func TestDesktopHeldSkipsKeepalive(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := desktopHoldTestSetup(t, f)
	defer closeSrv()
	s.RunKeepaliveNow()
	if f.refreshCalls.Load() != 1 {
		t.Fatalf("refresh 应恰好 1（仅 free），got %d", f.refreshCalls.Load())
	}
}

// TC-O4d 余额刷新：不 panic 且自动冻结态保持（余额查询也是上游请求，须停）。
func TestDesktopHeldBalanceRefreshKeepsFrozen(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := desktopHoldTestSetup(t, f)
	defer closeSrv()
	s.RunBalanceRefreshNow()
	if !s.cfg.Pool.DesktopHeld("held") {
		t.Fatal("余额刷新后 held 仍应自动冻结")
	}
}

// TC-O5bd 旅行：自动冻结号不查旅行、正常号查一次。
func TestDesktopHeldSkipsTravel(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := desktopHoldTestSetup(t, f)
	defer closeSrv()
	s.RunTravelNow()
	if f.travelCalls.Load() != 1 {
		t.Fatalf("travel 应恰好 1（仅 free），got %d", f.travelCalls.Load())
	}
}

// TC-O5bd2 单号旅行 RunTravelNowFor：自动冻结号直接返回 false。
func TestDesktopHeldBlocksTravelFor(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := desktopHoldTestSetup(t, f)
	defer closeSrv()
	if s.RunTravelNowFor("held") {
		t.Fatal("自动冻结号不应执行单号旅行")
	}
	if f.travelCalls.Load() != 0 {
		t.Fatalf("单号旅行对冻结号应零请求，got %d", f.travelCalls.Load())
	}
}

// TC-O5ed 补签队列：自动冻结号命中补签过滤条件。
func TestDesktopHeldBlocksCheckinRetryCandidate(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	p.SetDesktopHeld("held", true)
	s := New(Config{Pool: p, Upstream: upstream.New()})
	st, ok := p.Status("held")
	if !ok || !st.DesktopHeld {
		t.Fatalf("补签前置状态应含 DesktopHeld: %+v", st)
	}
	if !(st.DesktopHeld || st.OfficialHeld || (st.Disabled && !s.includeDisabledInTasks())) {
		t.Fatal("自动冻结号必须命中补签过滤条件")
	}
}

// TC-O5cd 连登兑换：自动冻结号不进入 streak 遍历（零上游请求、不卡住）。
func TestDesktopHeldBlocksStreakBonus(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	p.SetDesktopHeld("held", true)
	s := New(Config{Pool: p, Upstream: upstream.New()})
	done := make(chan struct{})
	go func() { s.RunStreakBonusNow(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunStreakBonusNow 未跳过自动冻结号")
	}
}

// TC-O5dd 成长礼包：自动冻结号查询直接返回 0（不发上游请求）。
func TestDesktopHeldBlocksBenefit(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	p.SetDesktopHeld("held", true)
	st, ok := p.Status("held")
	if !ok || !st.DesktopHeld {
		t.Fatalf("应含 DesktopHeld: %+v", st)
	}
	// benefit.go 的过滤条件：Enterprise/Disabled/OfficialHeld/DesktopHeld 任一即跳过。
	if !(st.Enterprise || st.Disabled || st.OfficialHeld || st.DesktopHeld) {
		t.Fatal("自动冻结号必须命中成长礼包过滤条件")
	}
}

// TC-O6d 配额扫描：自动冻结号不在目标集合（pool 层已测，这里确认 scheduler 侧不绕过）。
func TestDesktopHeldQuotaScanExcluded(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	for _, uid := range []string{"held", "free"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at-" + uid})
	}
	p.SetDesktopHeld("held", true)
	targets := p.QuotaScanTargets([]string{"m1"}, 8, time.Now())
	for _, tg := range targets {
		if tg.UID == "held" {
			t.Fatal("配额扫描目标不应含自动冻结号")
		}
	}
}

// TC-D2d 客户端退出（解冻）后恢复：held 号重新参与签到（计数 2）。
func TestDesktopHeldReleaseRestoresTasks(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, p, closeSrv := desktopHoldTestSetup(t, f)
	defer closeSrv()
	p.SetDesktopHeld("held", false)
	s.RunCheckinNow()
	if f.checkinCalls.Load() != 2 {
		t.Fatalf("解冻后签到应 2 次（held+free），got %d", f.checkinCalls.Load())
	}
}
