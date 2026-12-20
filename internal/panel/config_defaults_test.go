package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 覆盖矩阵 API-DEF-01：预设默认值接口只读返回 program defaults，未注入时 501。
func TestConfigDefaultsAPI(t *testing.T) {
	p := New(Config{})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/config/defaults", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("uninjected defaults status = %d", rec.Code)
	}
	p = New(Config{LoadDefaults: func() map[string]any {
		return map[string]any{"pool": map[string]any{"shift_borrow": map[string]any{"enabled": true, "scan_interval_seconds": 30}}}
	}})
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/config/defaults", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("defaults status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK     bool `json:"ok"`
		Config struct {
			Pool struct {
				ShiftBorrow struct {
					Enabled bool `json:"enabled"`
				} `json:"shift_borrow"`
			} `json:"pool"`
		} `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || !out.Config.Pool.ShiftBorrow.Enabled {
		t.Fatalf("defaults payload = %+v", out)
	}
}
