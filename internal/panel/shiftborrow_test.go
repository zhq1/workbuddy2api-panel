package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 覆盖矩阵 API-SB-01：立即扫描端点未注入返回 501，注入后触发回调并返回快照。
// 编号 API-SB-01 | 场景 未注入/已注入 | 输入 POST /panel/api/shift_borrow/scan |
// 预期 501 / 200+回调调用+快照含 pool_accounts | 实际 httptest | 覆盖目标 手动扫描端点
func TestShiftBorrowRescanAPI(t *testing.T) {
	p := New(Config{})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/shift_borrow/scan", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("uninjected rescan status = %d", rec.Code)
	}

	called := 0
	p = New(Config{ShiftBorrowRescan: func() map[string]any {
		called++
		return map[string]any{"borrowed": 2, "pool_accounts": 3, "accounts_found": 4}
	}})
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/shift_borrow/scan", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("rescan status = %d body=%s", rec.Code, rec.Body.String())
	}
	if called != 1 {
		t.Fatalf("rescan callback called %d times, want 1", called)
	}
	var out struct {
		Borrowed      int `json:"borrowed"`
		PoolAccounts  int `json:"pool_accounts"`
		AccountsFound int `json:"accounts_found"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Borrowed != 2 || out.PoolAccounts != 3 || out.AccountsFound != 4 {
		t.Fatalf("rescan snapshot mismatch: %+v", out)
	}
}
