package panel

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// TC-B-panel1 注入回调被入池钩子调用；nil 回调不 panic。
func TestCheckAddedAccountHoldHook(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u", AccessToken: "at"})

	// nil 回调：降级不检测
	pn := New(Config{Pool: p})
	if got := pn.checkAddedAccountHold("u"); got.Held || got.Reason != "" {
		t.Fatalf("nil 回调应返回零值: %+v", got)
	}

	// 注入回调：命中则冻结，结果透出
	until := time.Now().Add(30 * time.Minute)
	called := ""
	pn2 := New(Config{
		Pool: p,
		OnAccountAdded: func(uid string) (bool, string, time.Time) {
			called = uid
			p.SetHoldUntil(uid, until, pool.HoldReasonRecentLogin)
			return true, pool.HoldReasonRecentLogin, until
		},
	})
	got := pn2.checkAddedAccountHold("u")
	if called != "u" || !got.Held || got.Reason != pool.HoldReasonRecentLogin || !got.Until.Equal(until) {
		t.Fatalf("回调未正确注入/透出: called=%q got=%+v", called, got)
	}
	if pn2.canTouch("u") {
		t.Fatal("回调冻结后 canTouch 应拒绝")
	}
}
