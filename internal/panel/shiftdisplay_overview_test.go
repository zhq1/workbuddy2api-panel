package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

type overviewShiftAccount struct {
	UID               string `json:"uid"`
	Nickname          string `json:"nickname"`
	Credits           int64  `json:"credits"`
	CreditsTotal      int64  `json:"credits_total"`
	RateLimitedModels []struct {
		Model   string `json:"model"`
		Kind    string `json:"kind"`
		Reason  string `json:"reason"`
		ResetAt string `json:"reset_at"`
	} `json:"rate_limited_models"`
	ShiftDisplay *struct {
		Source        string `json:"source"`
		Nickname      string `json:"nickname"`
		CreditsRemain int64  `json:"credits_remain"`
		LastUsedAt    int64  `json:"last_used_at"`
	} `json:"shift_display"`
}

func overviewShiftAccounts(t *testing.T, pn *Panel) map[string]overviewShiftAccount {
	t.Helper()
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("overview code=%d", rec.Code)
	}
	var d struct {
		Accounts []overviewShiftAccount `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	out := map[string]overviewShiftAccount{}
	for _, a := range d.Accounts {
		out[a.UID] = a
	}
	return out
}

// SD-08/09/10：借用号用 Shift 展示补充覆盖；普通号不受影响；无补充时保留网关值。
func TestOverviewShiftDisplayCoversBorrowedOnly(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "borrowed", Nickname: "网关名", AccessToken: "at1"})
	p.Add(&auth.Auth{UID: "held", Nickname: "网关冻结名", AccessToken: "at2"})
	p.Add(&auth.Auth{UID: "ordinary", Nickname: "普通号", AccessToken: "at3"})
	p.SetShiftBorrowed("borrowed", true)
	p.SetShiftHeld("held", true)

	reset := time.Now().Add(5 * time.Hour).UTC().Truncate(time.Second)
	info := func(uid string) *ShiftAccountDisplay {
		if uid == "borrowed" {
			return &ShiftAccountDisplay{
				Nickname:      "Shift借用号",
				CreditsRemain: 182,
				CreditsTotal:  4755,
				RateLimited: []pool.RateLimitedModel{{
					Model: "hy4flash", Kind: "rate_limit", Reason: "来自 WorkBuddy", ResetAt: reset, Until: reset,
				}},
				Source:     "来自 WorkBuddy",
				LastUsedAt: 1797841533153,
			}
		}
		return nil // held / ordinary 无 Shift 补充 → 回落
	}

	pn := New(Config{Version: "test", Pool: p, ShiftAccountInfo: info})
	got := overviewShiftAccounts(t, pn)
	if len(got) != 3 {
		t.Fatalf("accounts len=%d want 3", len(got))
	}

	b := got["borrowed"]
	if b.Nickname != "Shift借用号" || b.Credits != 182 || b.CreditsTotal != 4755 {
		t.Errorf("borrowed not covered: %+v", b)
	}
	if b.ShiftDisplay == nil || b.ShiftDisplay.Source != "来自 WorkBuddy" || b.ShiftDisplay.CreditsRemain != 182 {
		t.Errorf("borrowed shift_display missing: %+v", b.ShiftDisplay)
	}
	if len(b.RateLimitedModels) != 1 || b.RateLimitedModels[0].Model != "hy4flash" ||
		b.RateLimitedModels[0].Reason != "来自 WorkBuddy" {
		t.Errorf("borrowed rate limits not covered: %+v", b.RateLimitedModels)
	}

	// 冻结号虽是展示目标，但 reader 无数据 → 必须保留网关自身值。
	h := got["held"]
	if h.Nickname != "网关冻结名" || h.ShiftDisplay != nil {
		t.Errorf("held must fall back: %+v", h)
	}
	o := got["ordinary"]
	if o.Nickname != "普通号" || o.ShiftDisplay != nil {
		t.Errorf("ordinary must be untouched: %+v", o)
	}
}

// 展示覆盖不得写回 pool：连续两次 overview 读到的网关 Nickname/Credits 不变。
func TestOverviewShiftDisplayDoesNotMutatePool(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "b1", Nickname: "网关名", AccessToken: "at1"})
	p.SetShiftBorrowed("b1", true)

	pn := New(Config{Version: "test", Pool: p, ShiftAccountInfo: func(uid string) *ShiftAccountDisplay {
		return &ShiftAccountDisplay{Nickname: "Shift名", CreditsRemain: 999, CreditsTotal: 1000, Source: "来自 WorkBuddy"}
	}})
	_ = overviewShiftAccounts(t, pn)
	st := p.List()[0]
	if st.Nickname != "网关名" {
		t.Fatalf("pool nickname mutated: %q", st.Nickname)
	}
	if st.Credits != 0 || st.CreditsTotal != 0 {
		t.Fatalf("pool credits mutated: %d/%d", st.Credits, st.CreditsTotal)
	}
}

// 无 ShiftAccountInfo 回调时 overview 结构保持兼容（无 shift_display 字段）。
func TestOverviewWithoutShiftInfoUnchanged(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", Nickname: "原样", AccessToken: "at1"})
	pn := New(Config{Version: "test", Pool: p})
	a := overviewShiftAccounts(t, pn)["u1"]
	if a.Nickname != "原样" || a.ShiftDisplay != nil {
		t.Fatalf("unexpected shift_display: %+v", a)
	}
}
