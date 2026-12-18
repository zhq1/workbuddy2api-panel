package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// TC-G0：Client.do 冻结守卫逐实例覆盖。
// 每个用例独立计数上游收到的请求；拒绝时必须是 0，且不得走 BeforeDispatch。
func TestClientDoHoldGuard(t *testing.T) {
	cases := []struct {
		name     string
		guard    func(string) bool
		withAuth bool
		chat     bool
		wantHeld bool
		wantHits int32
		wantBeat int32
	}{
		{"无守卫-放行", nil, true, false, false, 1, 1},
		{"守卫允许", func(string) bool { return true }, true, false, false, 1, 1},
		{"守卫拒绝-普通出站", func(uid string) bool { return uid != "held" }, true, false, true, 0, 0},
		{"守卫拒绝-chat出站", func(uid string) bool { return false }, true, true, true, 0, 0},
		{"守卫拒绝-公共请求不参与", func(string) bool { return false }, false, false, false, 1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var hits, beats atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{}}`))
			}))
			defer srv.Close()

			cl := &Client{
				HTTP:          &http.Client{},
				ChatHTTP:      &http.Client{},
				AllowDispatch: c.guard,
				BeforeDispatch: func(ctx context.Context, uid string) time.Duration {
					beats.Add(1)
					return 0
				},
			}
			req, err := http.NewRequest(http.MethodGet, srv.URL+"/v3/config", nil)
			if err != nil {
				t.Fatal(err)
			}
			var a *auth.Auth
			if c.withAuth {
				a = &auth.Auth{UID: "held", AccessToken: "at"}
			}
			resp, err := cl.do(req, a, c.chat)
			if c.wantHeld {
				if !errors.Is(err, ErrAccountHeld) {
					t.Fatalf("err=%v want ErrAccountHeld", err)
				}
				if resp != nil {
					t.Fatal("拒绝时不应返回 response")
				}
			} else {
				if err != nil || resp == nil {
					t.Fatalf("want success, err=%v resp=%v", err, resp)
				}
				resp.Body.Close()
			}
			if got := hits.Load(); got != c.wantHits {
				t.Errorf("上游请求数=%d want %d", got, c.wantHits)
			}
			if got := beats.Load(); got != c.wantBeat {
				t.Errorf("节拍钩子调用数=%d want %d", got, c.wantBeat)
			}
		})
	}
}
