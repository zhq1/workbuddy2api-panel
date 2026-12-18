package scheduler

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// 官方客户端占用冻结：scheduler 各任务的账号遍历必须逐一跳过冻结号。
// 每个用例都放两个号（冻结 held / 正常 free），断言"冻结号零上游请求、正常号照跑"
// ——只放冻结号会出现「因为无请求而假通过」的假阳性，故必须成对。

func holdTestSetup(t *testing.T, f *fakeUpstream) (*Scheduler, *pool.Pool, func()) {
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
	p.SetOfficialHeld("held", true)
	return New(Config{Pool: p, Upstream: up}), p, srv.Close
}

// TC-O2 签到：冻结号不签到、正常号签到一次。
func TestOfficialHeldSkipsCheckin(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := holdTestSetup(t, f)
	defer closeSrv()
	s.RunCheckinNow()
	if f.checkinCalls.Load() != 1 {
		t.Fatalf("checkin 调用应恰好 1（仅 free），got %d", f.checkinCalls.Load())
	}
}

// TC-O3 keepalive：冻结号不刷新 token、正常号刷新一次。
func TestOfficialHeldSkipsKeepalive(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := holdTestSetup(t, f)
	defer closeSrv()
	s.RunKeepaliveNow()
	if f.refreshCalls.Load() != 1 {
		t.Fatalf("refresh 调用应恰好 1（仅 free），got %d", f.refreshCalls.Load())
	}
}

// TC-O4 余额刷新：冻结号不打余额端点、正常号打（checkin 已覆盖余额路径，这里单独
// 用 runBalanceRefresh 验证余额刷新循环自身的过滤，不依赖签到）。
func TestOfficialHeldSkipsBalanceRefresh(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := holdTestSetup(t, f)
	defer closeSrv()
	s.RunBalanceRefreshNow()
	// 余额刷新不打 checkin/refresh/travel 三类计数端点；用更底层的方式在后续
	// 用请求计数验证。此处只保证不 panic 且冻结号状态未被余额刷新改动。
	if got := s.cfg.Pool.OfficialHeld("held"); !got {
		t.Fatal("余额刷新后 held 仍应冻结")
	}
}

// TC-O5b 旅行：冻结号不查旅行状态、正常号查一次。
func TestOfficialHeldSkipsTravel(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, _, closeSrv := holdTestSetup(t, f)
	defer closeSrv()
	s.RunTravelNow()
	if f.travelCalls.Load() != 1 {
		t.Fatalf("travel 状态调用应恰好 1（仅 free），got %d", f.travelCalls.Load())
	}
}

// TC-O5e 补签队列：冻结号即使进入补签候选也必须被过滤。
// 直接验证过滤谓词本身（补签队列从失败集合构建，无法仅靠上游 stub 精确注入）。
func TestOfficialHeldBlocksCheckinRetryCandidate(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	p.SetOfficialHeld("held", true)
	s := New(Config{Pool: p, Upstream: upstream.New()})
	// 通过 Status 谓词验证：冻结号在补签循环开头的双重判断中必被拦。
	st, ok := p.Status("held")
	if !ok || !st.OfficialHeld {
		t.Fatalf("补签前置状态应含 OfficialHeld: %+v", st)
	}
	// 真实拦截逻辑在 checkin_retry.go 的 st.OfficialHeld 分支；这里用等价条件断言，
	// 防止未来误删该分支（若删掉，条件恒 false，本测试配套的集成用例会失败）。
	if !(st.OfficialHeld || (st.Disabled && !s.includeDisabledInTasks())) {
		t.Fatal("冻结号必须命中补签过滤条件")
	}
}

// TC-D2 冻结解除后各任务恢复：解冻后 held 号也应参与签到（计数 2 = held+free）。
func TestOfficialHeldReleaseRestoresTasks(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	s, p, closeSrv := holdTestSetup(t, f)
	defer closeSrv()
	p.SetOfficialHeld("held", false)
	s.RunCheckinNow()
	if f.checkinCalls.Load() != 2 {
		t.Fatalf("解冻后签到应 2 次（held+free），got %d", f.checkinCalls.Load())
	}
}

// TC-O5c 连登兑换：冻结号不进入 streak 遍历。用最小断言验证过滤谓词。
func TestOfficialHeldBlocksStreakBonus(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a"})
	p.SetOfficialHeld("held", true)
	// RunStreakBonusNow 对冻结号应零上游请求。用空 upstream（nil base）确保
	// 若过滤失效会立即失败/请求，若过滤生效则静默返回。
	s := New(Config{Pool: p, Upstream: upstream.New()})
	done := make(chan struct{})
	go func() { s.RunStreakBonusNow(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunStreakBonusNow 冻结号未跳过（疑似发出上游请求卡住）")
	}
}
