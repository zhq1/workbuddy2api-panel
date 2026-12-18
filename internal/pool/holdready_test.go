package pool

import (
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// TC-G5：就绪门 × 冻结来源 × uid 存在性，逐实例验证统一判据 CanTouch。
func TestCanTouchMatrix(t *testing.T) {
	cases := []struct {
		name  string
		ready bool
		held  string // none / official / desktop / both / unknown
		uid   string
		want  bool
	}{
		{"就绪-空闲号", true, "none", "free", true},
		{"就绪-人工冻结", true, "official", "held", false},
		{"就绪-客户端冻结", true, "desktop", "held", false},
		{"就绪-双冻结", true, "both", "held", false},
		{"就绪-未知uid", true, "none", "missing", true},
		{"未就绪-空闲号", false, "none", "free", false},
		{"未就绪-人工冻结", false, "official", "held", false},
		{"未就绪-未知uid", false, "none", "missing", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := New("")
			defer p.Close()
			p.Add(&auth.Auth{UID: "free", AccessToken: "a1"})
			p.Add(&auth.Auth{UID: "held", AccessToken: "a2"})
			switch c.held {
			case "official":
				p.SetOfficialHeld("held", true)
			case "desktop":
				p.SetDesktopHeld("held", true)
			case "both":
				p.SetOfficialHeld("held", true)
				p.SetDesktopHeld("held", true)
			}
			p.SetHoldReady(c.ready)
			if got := p.CanTouch(c.uid); got != c.want {
				t.Errorf("CanTouch(%s)=%v want %v", c.uid, got, c.want)
			}
		})
	}
}

// TC-G5b：首检未完成时，选号 / 可用 uid 列表 / 配额扫描目标全部为空。
func TestHoldReadyBlocksAllPoolEntryPoints(t *testing.T) {
	p := New("")
	defer p.Close()
	for _, uid := range []string{"a", "b"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at-" + uid})
	}
	p.SetHoldReady(false)
	if got := p.Pick(); got != nil {
		t.Errorf("Pick=%+v want nil", got)
	}
	if got := p.AvailableUIDsForRealm(""); len(got) != 0 {
		t.Errorf("AvailableUIDsForRealm=%v want empty", got)
	}
	if got := p.QuotaScanTargets([]string{"m1"}, 8, time.Now()); len(got) != 0 {
		t.Errorf("QuotaScanTargets=%v want empty", got)
	}
	// 恢复就绪后全部入口放开，证明门只拦首检窗口，不改变正常行为。
	p.SetHoldReady(true)
	if got := p.Pick(); got == nil {
		t.Error("就绪后 Pick 不应为 nil")
	}
	if got := p.AvailableUIDsForRealm(""); len(got) != 2 {
		t.Errorf("就绪后 AvailableUIDsForRealm=%v want 2", got)
	}
	if got := p.QuotaScanTargets([]string{"m1"}, 8, time.Now()); len(got) != 2 {
		t.Errorf("就绪后 QuotaScanTargets=%v want 2", got)
	}
}
