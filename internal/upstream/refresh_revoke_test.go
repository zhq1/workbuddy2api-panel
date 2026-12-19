package upstream

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

func revokeResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// RV-01/RV-02：真实 revoke 必须触发回调；owner 闸门拒绝不得触发。
func TestOnRefreshRevokedOnlyForUpstreamRevoke(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"invalid_grant", `{"code":12153,"msg":"invalid_grant: refresh token revoked"}`, true},
		{"session revoked", `{"code":12153,"msg":"Session has been revoked"}`, true},
		{"generic client error", `{"code":400,"msg":"bad request"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := 0
			var gotKind, gotDetail string
			c := testClient(func(r *http.Request) (*http.Response, error) {
				return revokeResp(401, tc.body), nil
			})
			c.OnRefreshRevoked = func(uid, rt, kind, detail, prefix string) {
				called++
				gotKind, gotDetail = kind, detail
			}
			a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1}
			_ = c.RefreshToken(a)
			if tc.want && called != 1 {
				t.Fatalf("revoke callback called=%d want 1", called)
			}
			if !tc.want && called != 0 {
				t.Fatalf("non-revoke callback called=%d want 0", called)
			}
			if tc.want && gotKind == "" {
				t.Fatal("kind empty")
			}
			if tc.want && !strings.Contains(gotDetail, "12153") && !strings.Contains(gotDetail, "revoked") {
				t.Fatalf("detail=%q", gotDetail)
			}
		})
	}
}

// RV-03：本地 owner 闸门拒绝不该触发 revoke 回调，也不该发 RT 请求。
func TestOwnerBlockDoesNotTriggerRevokeCallback(t *testing.T) {
	requests := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		requests++
		return revokeResp(200, `{}`), nil
	})
	c.RefreshGuard = func(uid, rt string) error { return ErrRefreshOwnerBlocked }
	c.OnRefreshRevoked = func(uid, rt, kind, detail, prefix string) {
		t.Fatal("owner gate block must not trigger revoke callback")
	}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1}
	err := c.RefreshToken(a)
	if !errors.Is(err, ErrRefreshBlocked) {
		t.Fatalf("err=%v want ErrRefreshBlocked", err)
	}
	if requests != 0 {
		t.Fatalf("refresh requests=%d want 0", requests)
	}
}

// RV-04：并发期间别的线程已换 token，本次 revoke 错误是落败者，不得标记。
func TestConcurrentRefreshWinSkipsRevokeCallback(t *testing.T) {
	called := 0
	var a *auth.Auth
	c := testClient(func(r *http.Request) (*http.Response, error) {
		// 在网络返回前模拟另一刷新成功写回，applyRefresh 的双检应跳过本次错误。
		a.Lock()
		a.AccessToken = "new-at"
		a.RefreshToken = "new-rt"
		a.Unlock()
		return revokeResp(401, `{"code":12153,"msg":"invalid_grant: refresh token revoked"}`), nil
	})
	c.OnRefreshRevoked = func(uid, rt, kind, detail, prefix string) { called++ }
	a = &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1}
	_ = c.RefreshToken(a)
	if called != 0 {
		t.Fatalf("revoke callback called=%d want 0 (concurrent winner)", called)
	}
}

func TestRefreshRevokeInfoClassification(t *testing.T) {
	if _, _, ok := RefreshRevokeInfo(ErrRefreshOwnerBlocked); ok {
		t.Fatal("owner gate error must not be revoke")
	}
	if _, _, ok := RefreshRevokeInfo(errors.New("transport timeout")); ok {
		t.Fatal("transport error must not be revoke")
	}
	kind, _, ok := RefreshRevokeInfo(&Error{Status: 401, Kind: ErrSessionDead, Msg: `{"code":12153,"msg":"refresh token expired"}`})
	if !ok || kind != "expired" {
		t.Fatalf("kind=%q ok=%v want expired", kind, ok)
	}
}
