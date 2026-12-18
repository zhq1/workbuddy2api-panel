package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// dashboardOverview 只读解码本次断言所需字段。
type desktopOverview struct {
	OfficialHeld         int  `json:"official_held"`
	DesktopHeld          int  `json:"desktop_held"`
	HeldTotal            int  `json:"held_total"`
	DesktopDetectEnabled bool `json:"desktop_detect_enabled"`
	Accounts             []struct {
		UID         string `json:"uid"`
		DesktopHeld bool   `json:"desktop_held"`
	} `json:"accounts"`
}

func getDesktopOverview(t *testing.T, p *Panel) desktopOverview {
	t.Helper()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("overview code=%d", rec.Code)
	}
	var d desktopOverview
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// TC-P2d overview 透出 desktop_held / held_total / desktop_detect_enabled 与账号行标志。
func TestOverviewExposesDesktopHeld(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	for _, uid := range []string{"auto", "manual", "free"} {
		p.Add(&auth.Auth{UID: uid, Nickname: uid, AccessToken: "at-" + uid})
	}
	p.SetDesktopHeld("auto", true)    // 自动冻结
	p.SetOfficialHeld("manual", true) // 手动冻结

	pn := New(Config{Version: "test", Pool: p, DesktopDetectEnabled: true})
	d := getDesktopOverview(t, pn)
	if d.DesktopHeld != 1 || d.OfficialHeld != 1 || d.HeldTotal != 2 {
		t.Errorf("计数错误: desktop=%d official=%d total=%d", d.DesktopHeld, d.OfficialHeld, d.HeldTotal)
	}
	if !d.DesktopDetectEnabled {
		t.Error("desktop_detect_enabled 应透出 true")
	}
	byUID := map[string]bool{}
	for _, a := range d.Accounts {
		byUID[a.UID] = a.DesktopHeld
	}
	if !byUID["auto"] || byUID["manual"] || byUID["free"] {
		t.Errorf("账号行 desktop_held 错误: %+v", byUID)
	}
}

// TC-P2d2 无冻结号：三个计数均为 0（不误报）。
func TestOverviewDesktopHeldZero(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "free", AccessToken: "at"})
	pn := New(Config{Version: "test", Pool: p, DesktopDetectEnabled: false})
	d := getDesktopOverview(t, pn)
	if d.DesktopHeld != 0 || d.OfficialHeld != 0 || d.HeldTotal != 0 {
		t.Errorf("无冻结应全 0: %+v", d)
	}
	if d.DesktopDetectEnabled {
		t.Error("desktop_detect_enabled 应透出 false")
	}
}
