package panel

import (
	"encoding/base64"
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

func reattachJWT(jti string) string {
	p := base64.RawURLEncoding.EncodeToString([]byte(`{"jti":"` + jti + `","iat":` + "1700000000" + `}`))
	return "hdr." + p + ".sig"
}

func reattachDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	links := `{"version":1,"groups":[{"members":[{"accountId":"acct-1","uid":"u1","state":"active"},{"accountId":"acct-2","uid":"u2","state":"active"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "session_links.json"), []byte(links), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func reattachWriteOwner(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func reattachReadOwner(t *testing.T, dir string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "credential-owner.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// RV-07/RV-08/RV-12：按 uid 精确写回，保留 owner 与未知字段，生成备份。
func TestReattachShiftProfilePreservesOwnerAndFields(t *testing.T) {
	dir := reattachDir(t)
	original := `{"schemaVersion":1,"accounts":{"acct-1":{"fingerprint":"aa","generation":3,"owner":"official_client","reason":"switch","rtJtiPrefix":"old1234","updatedAt":1,"updatedBy":"switch","custom":"keep"}}}`
	reattachWriteOwner(t, dir, original)

	ids, owner, err := reattachShiftProfile(dir, "u1", "abcd1234", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "acct-1" {
		t.Fatalf("ids=%v want [acct-1]", ids)
	}
	if owner != "official_client" {
		t.Fatalf("owner=%q want preserved official_client", owner)
	}
	doc := reattachReadOwner(t, dir)
	entry := doc["accounts"].(map[string]any)["acct-1"].(map[string]any)
	if entry["owner"] != "official_client" || entry["rtJtiPrefix"] != "abcd1234" {
		t.Fatalf("entry=%v", entry)
	}
	if entry["fingerprint"] != "aa" || entry["custom"] != "keep" {
		t.Fatalf("unknown fields lost: %v", entry)
	}
	if entry["generation"] != float64(4) {
		t.Fatalf("generation=%v want 4", entry["generation"])
	}
	if entry["updatedBy"] != "web2api-revoke-reattach" {
		t.Fatalf("updatedBy=%v", entry["updatedBy"])
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "credential-owner.json.bak-web2api-*"))
	if len(matches) != 1 {
		t.Fatalf("backup files=%v want 1", matches)
	}
}

// RV-09：显式 web2api 覆盖 owner；其它账号不变。
func TestReattachShiftProfileExplicitWeb2API(t *testing.T) {
	dir := reattachDir(t)
	reattachWriteOwner(t, dir, `{"schemaVersion":1,"accounts":{"acct-1":{"owner":"official_client","rtJtiPrefix":"old"},"acct-2":{"owner":"official_client","rtJtiPrefix":"keep"}}}`)
	_, owner, err := reattachShiftProfile(dir, "u1", "new1234", "web2api")
	if err != nil {
		t.Fatal(err)
	}
	if owner != "web2api" {
		t.Fatalf("owner=%q", owner)
	}
	accts := reattachReadOwner(t, dir)["accounts"].(map[string]any)
	if accts["acct-1"].(map[string]any)["owner"] != "web2api" {
		t.Fatalf("acct-1 not updated: %v", accts["acct-1"])
	}
	if accts["acct-2"].(map[string]any)["rtJtiPrefix"] != "keep" {
		t.Fatalf("acct-2 must not change: %v", accts["acct-2"])
	}
}

// RV-10/RV-11：uid 不存在 / JSON 损坏时不写任何文件。
func TestReattachShiftProfileFailsClosed(t *testing.T) {
	dir := reattachDir(t)
	original := `{"schemaVersion":1,"accounts":{}}`
	reattachWriteOwner(t, dir, original)
	if _, _, err := reattachShiftProfile(dir, "missing", "abcd1234", ""); err == nil {
		t.Fatal("missing uid must fail")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "credential-owner.json"))
	if string(raw) != original {
		t.Fatal("missing uid must not modify file")
	}

	reattachWriteOwner(t, dir, `{broken`)
	if _, _, err := reattachShiftProfile(dir, "u1", "abcd1234", ""); err == nil {
		t.Fatal("corrupt JSON must fail")
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "credential-owner.json"))
	if string(raw) != `{broken` {
		t.Fatal("corrupt JSON must not be overwritten")
	}
}

// RV-06/API：接回成功后清 revoke 标记；confirm=false 不改文件。
func TestAccountRevokeReattachAPI(t *testing.T) {
	dir := reattachDir(t)
	reattachWriteOwner(t, dir, `{"schemaVersion":1,"accounts":{"acct-1":{"owner":"official_client","rtJtiPrefix":"old"}}}`)
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: reattachJWT("abcdef12-0000-0000-0000-000000000000")})
	p.MarkRevokeBlocked("u1", "revoked", "invalid_grant", "old1234")
	pn := New(Config{Pool: p, ReattachShiftDir: dir})

	bad := httptest.NewRecorder()
	pn.ServeHTTP(bad, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/u1/revoke_reattach", strings.NewReader(`{"confirm":false}`)))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("confirm=false status=%d want 400", bad.Code)
	}
	if !p.RevokeBlocked("u1") {
		t.Fatal("confirm=false must not clear revoke")
	}

	rec := httptest.NewRecorder()
	body := `{"confirm":true,"owner":"web2api"}`
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/u1/revoke_reattach", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out revokeReattachResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Owner != "web2api" || out.JTIPrefix != "abcdef12" || !out.RevokeClear {
		t.Fatalf("result=%+v", out)
	}
	if p.RevokeBlocked("u1") {
		t.Fatal("revoke marker must be cleared")
	}
	st, _ := p.Status("u1")
	if st.SessionDeadFails != 0 {
		t.Fatalf("session dead fails=%d", st.SessionDeadFails)
	}
}

func TestAccountRevokeReattachRequiresProfileDir(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", RefreshToken: reattachJWT("abcdef12")})
	pn := New(Config{Pool: p})
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/u1/revoke_reattach",
		strings.NewReader(`{"confirm":true}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", rec.Code)
	}
}

// RV-12：备份写失败时原文件保持不变。
func TestWriteJSONWithBackupFailsWithoutTouchingOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credential-owner.json")
	original := []byte(`{"keep":true}`)
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	if err := writeJSONWithBackup(path, []byte(`{"bad":true}`)); err == nil {
		t.Fatal("write must fail on read-only dir")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != string(original) {
		t.Fatalf("original changed: %s", raw)
	}
}
