package server

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// OG-1：chat 预刷新撞 owner 闸门时必须不罚号、不换号、不发 refresh 请求。
// 用现有 AT 继续本次请求；闸门错误不是上游判死。
func TestChatRefreshOwnerGateBlockDoesNotPenalize(t *testing.T) {
	var mu sync.Mutex
	refreshN := 0
	c := &upstream.Client{
		ChatBaseCN: "https://fake-upstream.test",
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/refresh") {
				mu.Lock()
				refreshN++
				mu.Unlock()
			}
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(okChatSSE)),
			}, nil
		})},
		RefreshGuard: func(uid, rt string) error { return upstream.ErrRefreshOwnerBlocked },
	}
	p := testPoolWith(&auth.Auth{UID: "gate1", AccessToken: "at-gate1", RefreshToken: "rt-gate1", ExpiresAt: 1})
	h := NewHandler(Config{Pool: p, Upstream: c, MaxRotate: 1})

	rec := doFallbackChat(h, "model-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("chat status=%d want 200（闸门拒绝不该打断现有 AT）", rec.Code)
	}
	mu.Lock()
	n := refreshN
	mu.Unlock()
	if n != 0 {
		t.Fatalf("闸门拒绝仍发出 %d 个 refresh 请求", n)
	}
	st, ok := p.Status("gate1")
	if !ok {
		t.Fatal("account missing")
	}
	if st.SessionDeadFails != 0 || st.Disabled || st.RenewDead {
		t.Fatalf("闸门拒绝被误罚: sessionDead=%d disabled=%v renewDead=%v", st.SessionDeadFails, st.Disabled, st.RenewDead)
	}
}
