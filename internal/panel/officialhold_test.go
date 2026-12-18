package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// 官方占用冻结必须透出到 overview：独立计数 + 账号行标志 + 功能开关（账户池徽标用）。
// 前端据此渲染「官方客户端占用」标签与顶部状态徽标，逐状态验证启用/关闭。
func TestOverviewExposesOfficialHeld(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "enabled"
		if !enabled {
			name = "disabled"
		}
		t.Run(name, func(t *testing.T) {
			p := pool.New("")
			defer p.Close()
			p.Add(&auth.Auth{UID: "held", Nickname: "H", AccessToken: "at1"})
			p.Add(&auth.Auth{UID: "free", Nickname: "F", AccessToken: "at2"})
			p.SetOfficialHeld("held", true)

			pn := New(Config{Version: "test", Pool: p, OfficialHoldEnabled: enabled})
			rec := httptest.NewRecorder()
			pn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/overview", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("overview code=%d", rec.Code)
			}
			var d struct {
				OfficialHeld        int  `json:"official_held"`
				OfficialHoldEnabled bool `json:"official_hold_enabled"`
				Accounts            []struct {
					UID          string `json:"uid"`
					OfficialHeld bool   `json:"official_held"`
				} `json:"accounts"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
				t.Fatal(err)
			}
			if d.OfficialHeld != 1 {
				t.Errorf("overview.official_held=%d want 1", d.OfficialHeld)
			}
			if d.OfficialHoldEnabled != enabled {
				t.Errorf("overview.official_hold_enabled=%v want %v", d.OfficialHoldEnabled, enabled)
			}
			if len(d.Accounts) != 2 {
				t.Fatalf("accounts len=%d", len(d.Accounts))
			}
			byUID := map[string]bool{}
			for _, a := range d.Accounts {
				byUID[a.UID] = a.OfficialHeld
			}
			if !byUID["held"] || byUID["free"] {
				t.Errorf("账号行 official_held 错误: %+v", byUID)
			}
		})
	}
}
