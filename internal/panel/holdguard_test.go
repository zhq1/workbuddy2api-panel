package panel

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// TC-G3：面板统一门 canTouch 逐实例覆盖。
func TestPanelCanTouchMatrix(t *testing.T) {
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
			pn := New(Config{Pool: p})
			if got := pn.canTouch("u"); got != c.want {
				t.Errorf("canTouch=%v want %v", got, c.want)
			}
		})
	}
}

// TC-G3b：单账号入口在冻结时统一返回 423，且不会触碰 Upstream（这里故意为 nil）。
func TestPanelHeldEndpointsReturnLocked(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "at1"})
	p.Add(&auth.Auth{UID: "free", AccessToken: "at2"})
	p.SetDesktopHeld("held", true)
	pn := New(Config{Pool: p}) // Upstream == nil

	cases := []struct{ method, path string }{
		{http.MethodGet, "/panel/api/accounts/held/tasks"},
		{http.MethodPost, "/panel/api/accounts/held/checkin"},
		{http.MethodPost, "/panel/api/accounts/held/balance"},
		{http.MethodPost, "/panel/api/accounts/held/travel"},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(c.method, c.path, nil)
			req.SetPathValue("uid", "held")
			pn.ServeHTTP(rec, req)
			if rec.Code != http.StatusLocked {
				t.Errorf("code=%d want 423 body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}
