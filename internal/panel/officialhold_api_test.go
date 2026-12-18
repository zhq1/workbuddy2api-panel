package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// TC-IO2/IO3：设置/解除冻结走内存，不产生任何磁盘扫描；参数错误逐项 400。
func TestOfficialHoldAPISetAndClear(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", Nickname: "A", AccessToken: "at1"})
	p.Add(&auth.Auth{UID: "u2", Nickname: "B", AccessToken: "at2"})
	pn := New(Config{Version: "test", Pool: p, OfficialHoldEnabled: true})

	call := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	path := "/panel/api/accounts/u1/official_hold"

	if rec := call(http.MethodPost, path, `{"held":true}`); rec.Code != http.StatusOK {
		t.Fatalf("set code=%d body=%s", rec.Code, rec.Body.String())
	}
	if st, _ := p.Status("u1"); !st.OfficialHeld {
		t.Fatalf("Status.OfficialHeld 应为 true: %+v", st)
	}
	if got := p.Pick(); got == nil || got.UID != "u2" {
		t.Fatalf("冻结后应只可选 u2，got %+v", got)
	}
	if rec := call(http.MethodPost, path, `{"held":false}`); rec.Code != http.StatusOK {
		t.Fatalf("clear code=%d body=%s", rec.Code, rec.Body.String())
	}
	if st, _ := p.Status("u1"); st.OfficialHeld {
		t.Fatalf("解除后 OfficialHeld 应为 false: %+v", st)
	}

	cases := []struct {
		name, body string
	}{
		{"缺字段", `{}`},
		{"类型错误", `{"held":"yes"}`},
		{"非法 JSON", `{"held":`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if rec := call(http.MethodPost, path, c.body); rec.Code != http.StatusBadRequest {
				t.Errorf("code=%d want 400 body=%s", rec.Code, rec.Body.String())
			}
		})
	}
	if rec := call(http.MethodPost, "/panel/api/accounts/nope/official_hold", `{"held":true}`); rec.Code != http.StatusNotFound {
		t.Errorf("未知 uid code=%d want 404", rec.Code)
	}
}

// TC-IO4：列表接口回显内存中的冻结 uid（含空态）。
func TestOfficialHoldAPIList(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a1"})
	p.Add(&auth.Auth{UID: "u2", AccessToken: "a2"})
	pn := New(Config{Version: "test", Pool: p, OfficialHoldEnabled: true})
	p.SetOfficialHeld("u2", true)

	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/official_hold", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	var got struct {
		Enabled bool     `json:"enabled"`
		Held    []string `json:"held"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || len(got.Held) != 1 || got.Held[0] != "u2" {
		t.Fatalf("want enabled=true held=[u2], got %+v", got)
	}
}

// TC-IO5：按需扫描——调用一次才读一次目录；标记增删后由显式接口同步内存态。
func TestOfficialHoldAPIScanOnDemand(t *testing.T) {
	dir := t.TempDir()
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a1"})
	p.Add(&auth.Auth{UID: "u2", AccessToken: "a2"})
	pn := New(Config{Version: "test", Pool: p, OfficialHoldEnabled: true, OfficialHoldDir: dir})
	scan := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/official_hold/scan", nil))
		return rec
	}

	if rec := scan(); rec.Code != http.StatusOK {
		t.Fatalf("空目录 scan code=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := p.OfficialHeldUIDs(); len(got) != 0 {
		t.Fatalf("空目录不应冻结任何号: %v", got)
	}

	if err := os.WriteFile(filepath.Join(dir, "u1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := scan(); rec.Code != http.StatusOK {
		t.Fatalf("加标记 scan code=%d", rec.Code)
	}
	if !p.OfficialHeld("u1") {
		t.Fatal("标记文件应冻结 u1")
	}

	if err := os.Remove(filepath.Join(dir, "u1")); err != nil {
		t.Fatal(err)
	}
	if rec := scan(); rec.Code != http.StatusOK {
		t.Fatalf("删标记 scan code=%d", rec.Code)
	}
	if p.OfficialHeld("u1") {
		t.Fatal("标记移除应恢复 u1")
	}
}

// TC-IO6：功能关闭时接口整体不可用；列表仍可查询（enabled=false + 空集）。
func TestOfficialHoldAPIWhenDisabled(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a1"})
	pn := New(Config{Version: "test", Pool: p})

	for _, path := range []string{"/panel/api/accounts/u1/official_hold", "/panel/api/official_hold/scan"} {
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"held":true}`)))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s code=%d want 501", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/official_hold", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list code=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("禁用态列表应回显 enabled=false: %s", rec.Body.String())
	}
}
