package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 覆盖矩阵 SB-AUTH-01：借用令牌设置/更新/清除，AccessTokenValue 优先返回借用令牌。
func TestBorrowedAccessTokenAccessors(t *testing.T) {
	a := &Auth{AccessToken: "own-at", RefreshToken: "own-rt", UID: "u1"}
	if got := a.AccessTokenValue(); got != "own-at" {
		t.Fatalf("initial AT = %q", got)
	}
	if !a.SetBorrowedAccessToken("shift-at-1") {
		t.Fatal("first set should report changed")
	}
	if got := a.AccessTokenValue(); got != "shift-at-1" {
		t.Fatalf("borrowed AT = %q", got)
	}
	if got := a.RefreshTokenValue(); got != "own-rt" {
		t.Fatalf("refresh token must stay untouched: %q", got)
	}
	if a.SetBorrowedAccessToken("shift-at-1") {
		t.Fatal("same value should not report changed")
	}
	if !a.SetBorrowedAccessToken("shift-at-2") {
		t.Fatal("updated AT should report changed")
	}
	if got := a.AccessTokenValue(); got != "shift-at-2" {
		t.Fatalf("updated borrowed AT = %q", got)
	}
	if got := a.BorrowedAccessTokenValue(); got != "shift-at-2" {
		t.Fatalf("borrowed getter = %q", got)
	}
	if !a.ClearBorrowedAccessToken() {
		t.Fatal("clear should report changed")
	}
	if got := a.AccessTokenValue(); got != "own-at" {
		t.Fatalf("fallback AT = %q", got)
	}
}

// 覆盖矩阵 SB-AUTH-02：借用令牌绝不落盘。SaveAtomic 写回的是自有 AT。
func TestBorrowedAccessTokenNeverPersisted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workbuddy-u1.json")
	raw := []byte(`{"auth":{"accessToken":"own-at","refreshToken":"own-rt","expiresAt":1900000000,"domain":""},"account":{"uid":"u1"}}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	a.FilePath = path
	a.SetBorrowedAccessToken("SHIFT-BORROWED-AT-MUST-NOT-PERSIST")
	if err := a.SaveAtomic(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "SHIFT-BORROWED-AT-MUST-NOT-PERSIST") {
		t.Fatal("borrowed AT leaked into auth file")
	}
	if !strings.Contains(string(out), "own-at") {
		t.Fatal("own AT missing from saved auth file")
	}
}

// 覆盖矩阵 SB-AUTH-03：借用槽位/借用中的账号永不触发面板刷新（NeedsRefresh 恒 false），
// 清除借用后自有凭据恢复原判据。避免请求路径每请求撞一次 RefreshGuard 打噪音日志、
// 也让 401 路径不再误走 refresh 求证。
func TestBorrowedNeverNeedsRefresh(t *testing.T) {
	v := &Auth{UID: "v1", ShiftBorrowVirtual: true}
	if v.NeedsRefresh(time.Hour) {
		t.Fatal("虚拟借用槽位不得判定需要刷新")
	}
	a := &Auth{UID: "u1", AccessToken: "own-at", RefreshToken: "own-rt", ExpiresAt: 1}
	if !a.NeedsRefresh(time.Hour) {
		t.Fatal("自有凭据已过期应需要刷新")
	}
	if !a.SetBorrowedAccessToken("shift-at") {
		t.Fatal("set borrowed failed")
	}
	if a.NeedsRefresh(time.Hour) {
		t.Fatal("借用中的账号不得判定需要刷新")
	}
	if !a.ClearBorrowedAccessToken() {
		t.Fatal("clear borrowed failed")
	}
	if !a.NeedsRefresh(time.Hour) {
		t.Fatal("清除借用后自有过期凭据应恢复需要刷新")
	}
}
