package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

// 覆盖矩阵 API-SB-02：扫描清单端点未注入 501；注入后返回脱敏账号数组。
// 编号 API-SB-02 | 场景 未注入/已注入 | 输入 GET /panel/api/shift_borrow/accounts |
// 预期 501 / 200+accounts 数组且无令牌字段 | 实际 httptest | 覆盖目标 添加账号弹窗数据源
func TestShiftBorrowAccountsAPI(t *testing.T) {
	p := New(Config{})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/shift_borrow/accounts", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("uninjected accounts status = %d", rec.Code)
	}

	p = New(Config{ShiftBorrowAccounts: func() []map[string]any {
		return []map[string]any{{"uid": "u1", "nickname": "甲", "in_pool": true, "token_status": "ready"}}
	}})
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/shift_borrow/accounts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("accounts status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "access_token") || strings.Contains(rec.Body.String(), "refresh_token") {
		t.Fatalf("accounts API must not expose tokens: %s", rec.Body.String())
	}
	var out struct {
		Accounts []struct {
			UID         string `json:"uid"`
			Nickname    string `json:"nickname"`
			InPool      bool   `json:"in_pool"`
			TokenStatus string `json:"token_status"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Accounts) != 1 || out.Accounts[0].UID != "u1" || out.Accounts[0].Nickname != "甲" || !out.Accounts[0].InPool || out.Accounts[0].TokenStatus != "ready" {
		t.Fatalf("accounts payload mismatch: %+v", out)
	}
}

// 覆盖矩阵 API-SB-03：入池端点覆盖 501 / 坏 JSON / 空勾选 / 回调失败 / 正常。
// 编号 API-SB-03 | 场景 参数异常与正常路径 | 输入 POST /panel/api/shift_borrow/accounts |
// 预期 501/400/400/400/200+uids 透传 | 实际 httptest | 覆盖目标 勾选入池接口
func TestShiftBorrowAddAPI(t *testing.T) {
	p := New(Config{})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/shift_borrow/accounts", strings.NewReader(`{"uids":["u1"]}`)))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("uninjected add status = %d", rec.Code)
	}

	got := []string{}
	p = New(Config{ShiftBorrowAdd: func(uids []string) map[string]any {
		got = append([]string{}, uids...)
		if len(uids) == 1 && uids[0] == "bad" {
			return map[string]any{"ok": false, "error": "uid 不存在"}
		}
		return map[string]any{"ok": true, "added": len(uids)}
	}})
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"bad json", `{`, http.StatusBadRequest},
		{"empty uids", `{"uids":[]}`, http.StatusBadRequest},
		{"callback error", `{"uids":["bad"]}`, http.StatusBadRequest},
		{"ok", `{"uids":["u1","u2"]}`, http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/shift_borrow/accounts", strings.NewReader(tc.body)))
		if rec.Code != tc.want {
			t.Fatalf("%s status = %d want %d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
	if len(got) != 2 || got[0] != "u1" || got[1] != "u2" {
		t.Fatalf("callback uids = %v", got)
	}
}
