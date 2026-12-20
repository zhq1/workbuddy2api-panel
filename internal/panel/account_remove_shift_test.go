// account_remove_shift_test.go 面板「移除账号」与 Shift 借用清单的联动边界。
// 编号 PR-01 | 场景 借用槽位移除 | 输入 u1 在池且回调返回 removed=true |
// 预期 200、响应 shift_borrow_removed=true、回调先于 Pool.Remove 调用 |
// 实际 ServeHTTP 断言 | 覆盖目标 移除后扫描不复活
// 编号 PR-02 | 场景 回调报错/未命中 | 输入 回调返回 error / removed=false |
// 预期 仍 200 且 shift_borrow_removed=false，账号正常出池 | 实际 ServeHTTP 断言 | 覆盖目标 清单失败不阻断移除
// 编号 PR-03 | 场景 账号不存在 | 输入 未知 uid | 预期 404 且不调用回调 | 实际 ServeHTTP 断言 | 覆盖目标 异常路径
package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

func newRemovePanel(t *testing.T, pl *pool.Pool, cb func(uid string) map[string]any) (*Panel, string) {
	t.Helper()
	dir := t.TempDir()
	authPath := filepath.Join(dir, "workbuddy-u1.json")
	if err := os.WriteFile(authPath, []byte(`{"auth":{"accessToken":"at","refreshToken":"rt","expiresAt":1900000000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", FilePath: authPath}
	pl.Add(a)
	pn := New(Config{Version: "test", Pool: pl, AuthDir: dir, ShiftBorrowRemove: cb})
	return pn, dir
}

func postRemove(pn *Panel, uid string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/"+uid+"/remove", nil))
	return rec
}

func TestAccountRemoveShiftBorrowHook(t *testing.T) {
	t.Run("PR-01 removed", func(t *testing.T) {
		called := ""
		inPoolAtCall := false
		pl := pool.New("")
		pn, _ := newRemovePanel(t, pl, func(uid string) map[string]any {
			called = uid
			inPoolAtCall = pl.AuthByUID(uid) != nil
			return map[string]any{"ok": true, "removed": true}
		})
		rec := postRemove(pn, "u1")
		if rec.Code != http.StatusOK {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if called != "u1" || !inPoolAtCall {
			t.Fatalf("hook must run for u1 before Pool.Remove: called=%q inPool=%v", called, inPoolAtCall)
		}
		if body["shift_borrow_removed"] != true || body["ok"] != true {
			t.Fatalf("body=%+v", body)
		}
		if pl.AuthByUID("u1") != nil {
			t.Fatal("u1 should be removed from pool")
		}
	})

	t.Run("PR-02 hook error still removes", func(t *testing.T) {
		pl := pool.New("")
		pn, _ := newRemovePanel(t, pl, func(uid string) map[string]any {
			return map[string]any{"ok": false, "removed": false, "error": "disk full"}
		})
		rec := postRemove(pn, "u1")
		if rec.Code != http.StatusOK {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["shift_borrow_removed"] != false {
			t.Fatalf("shift_borrow_removed should be false: %+v", body)
		}
		if pl.AuthByUID("u1") != nil {
			t.Fatal("account must still be removed despite hook error")
		}
	})

	t.Run("PR-03 missing uid", func(t *testing.T) {
		hookCalled := false
		pn, _ := newRemovePanel(t, pool.New(""), func(uid string) map[string]any {
			hookCalled = true
			return map[string]any{"ok": true, "removed": true}
		})
		rec := postRemove(pn, "nope")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("code=%d want 404", rec.Code)
		}
		if hookCalled {
			t.Fatal("hook must not run for unknown uid")
		}
	})
}
