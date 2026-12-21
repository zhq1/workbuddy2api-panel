package scheduler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// SC-01/SC-02/SC-05/SC-11：借用号/冻结号用 Shift 快照，零上游余额请求；
// 快照缺失时冻结号仍零请求，非冻结号回落上游。
func TestShiftCreditsBalanceRefresh(t *testing.T) {
	for _, tc := range []struct {
		name       string
		uid        string
		freeze     bool
		borrow     bool
		virtual    bool
		snapshot   bool
		wantCalls  int32
		wantCredit int64
	}{
		{"frozen-with-snapshot", "frozen", true, false, false, true, 0, 334},
		{"borrowed-with-snapshot", "borrowed", false, true, false, true, 0, 247},
		{"virtual-with-snapshot", "virtual", false, false, true, true, 0, 124},
		{"frozen-no-snapshot", "frozen2", true, false, false, false, 0, 0},
		{"normal-no-snapshot", "normal", false, false, false, false, 1, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resourceCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/get-user-resource") {
					resourceCalls.Add(1)
					w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CycleCapacitySize":1000,"CycleCapacityRemain":500,"CycleCapacityUsed":0}]}}}}`))
					return
				}
				w.Write([]byte(`{"code":0,"data":{}}`))
			}))
			defer srv.Close()
			up := &upstream.Client{HTTP: srv.Client(), BillingBaseCN: srv.URL, ChatBaseCN: srv.URL}
			p := pool.New("")
			a := &auth.Auth{UID: tc.uid, AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}
			if tc.virtual {
				a.ShiftBorrowVirtual = true
			}
			p.Add(a)
			if tc.freeze {
				p.SetShiftHeld(tc.uid, true)
			}
			if tc.borrow {
				p.SetShiftBorrowed(tc.uid, true)
			}
			var shiftCredits func(string) (int64, int64, bool)
			if tc.snapshot {
				shiftCredits = func(uid string) (int64, int64, bool) {
					switch uid {
					case "frozen":
						return 334, 3915, true
					case "borrowed":
						return 247, 9294, true
					case "virtual":
						return 124, 3919, true
					}
					return 0, 0, false
				}
			}
			s := New(Config{Pool: p, Upstream: up, ShiftCredits: shiftCredits})
			s.RunBalanceRefreshNow()
			if got := resourceCalls.Load(); got != tc.wantCalls {
				t.Fatalf("resource calls=%d want %d", got, tc.wantCalls)
			}
			st, ok := p.Status(tc.uid)
			if !ok {
				t.Fatal("status missing")
			}
			if st.Credits != tc.wantCredit {
				t.Fatalf("credits=%d want %d", st.Credits, tc.wantCredit)
			}
		})
	}
}

// SC-12：非借用号即使有 Shift 快照也不使用（保持上游口径）。
func TestShiftCreditsNotUsedByOrdinaryAccount(t *testing.T) {
	var resourceCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/get-user-resource") {
			resourceCalls.Add(1)
			w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CycleCapacitySize":1000,"CycleCapacityRemain":500,"CycleCapacityUsed":0}]}}}}`))
			return
		}
		w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer srv.Close()
	up := &upstream.Client{HTTP: srv.Client(), BillingBaseCN: srv.URL, ChatBaseCN: srv.URL}
	p := pool.New("")
	p.Add(&auth.Auth{UID: "ordinary", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	s := New(Config{Pool: p, Upstream: up, ShiftCredits: func(string) (int64, int64, bool) {
		return 999, 999, true
	}})
	s.RunBalanceRefreshNow()
	if got := resourceCalls.Load(); got != 1 {
		t.Fatalf("ordinary account must query upstream: calls=%d", got)
	}
	st, _ := p.Status("ordinary")
	if st.Credits != 500 {
		t.Fatalf("credits=%d want 500 (upstream)", st.Credits)
	}
}
