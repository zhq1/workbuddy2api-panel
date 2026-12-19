package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

const gateUID = "u1"

func gateJWT(jti string, iat int64) string {
	p := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"jti":%q,"iat":%d}`, jti, iat)))
	return "hdr." + p + ".sig"
}

func gatePool(t *testing.T) *pool.Pool {
	t.Helper()
	p := pool.New("")
	p.Add(&auth.Auth{UID: gateUID, RefreshToken: gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix()), Domain: "www.codebuddy.cn"})
	return p
}

func gateWriteShift(t *testing.T, dir, ownerJSON, linksJSON string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if ownerJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "credential-owner.json"), []byte(ownerJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if linksJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "session_links.json"), []byte(linksJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func gateWriteClientAuth(t *testing.T, dir, uid string, lastRefresh time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "workbuddy-desktop.info")
	body := fmt.Sprintf(`{"account":{"uid":%q},"auth":{"expiresAt":%d,"lastRefreshTime":%d}}`,
		uid, time.Now().Add(24*time.Hour).UnixMilli(), lastRefresh.UnixMilli())
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func gateNew(enabled bool, p *pool.Pool, shiftDir string, authFiles ...string) *ownerGate {
	return &ownerGate{
		enabled: enabled, p: p, shiftDir: shiftDir, authFiles: authFiles,
		interval: time.Hour, logSeen: map[string]string{},
	}
}

// G-01：闸门关闭时零干预。
func TestOwnerGateDisabledPasses(t *testing.T) {
	root := t.TempDir()
	gateWriteShift(t, root,
		`{"accounts":{"acct-1":{"owner":"official_client","rtJtiPrefix":"aaaaaaaa"}}}`,
		`{"groups":[{"members":[{"accountId":"acct-1","uid":"u1"}]}]}`)
	g := gateNew(false, gatePool(t), root)
	if err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix())); err != nil {
		t.Fatalf("disabled gate should pass, got %v", err)
	}
}

// G-02：holdReady=false，首检未完成一律拒绝。
func TestOwnerGateHoldNotReadyBlocks(t *testing.T) {
	p := gatePool(t)
	p.SetHoldReady(false)
	g := gateNew(true, p, t.TempDir())
	if err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix())); !errors.Is(err, upstream.ErrRefreshOwnerBlocked) {
		t.Fatalf("holdReady=false err=%v want ErrRefreshOwnerBlocked", err)
	}
}

// G-03：冻结号拒绝（与 AllowDispatch 同口径，但更早生效）。
func TestOwnerGateHeldBlocks(t *testing.T) {
	p := gatePool(t)
	p.SetOfficialHeld(gateUID, true)
	g := gateNew(true, p, t.TempDir())
	if err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix())); !errors.Is(err, upstream.ErrRefreshOwnerBlocked) {
		t.Fatalf("held err=%v want ErrRefreshOwnerBlocked", err)
	}
}

// G-04：Shift owner=official_client，即便本号未被 desktop 检测冻结也拒绝。
func TestOwnerGateShiftOfficialOwnerBlocks(t *testing.T) {
	root := t.TempDir()
	gateWriteShift(t, root,
		`{"accounts":{"acct-1":{"owner":"official_client","rtJtiPrefix":"aaaaaaaa"}}}`,
		`{"groups":[{"members":[{"accountId":"acct-1","uid":"u1"}]}]}`)
	g := gateNew(true, gatePool(t), root)
	err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix()))
	if !errors.Is(err, upstream.ErrRefreshOwnerBlocked) {
		t.Fatalf("official owner err=%v want ErrRefreshOwnerBlocked", err)
	}
}

// G-05：Shift 记录的 rtJtiPrefix 与本方 RT 不同 → 上一代 RT，拒绝。
func TestOwnerGateJTIGenerationMismatchBlocks(t *testing.T) {
	root := t.TempDir()
	gateWriteShift(t, root,
		`{"accounts":{"acct-1":{"owner":"","rtJtiPrefix":"bbbbbbbb"}}}`,
		`{"groups":[{"members":[{"accountId":"acct-1","uid":"u1"}]}]}`)
	g := gateNew(true, gatePool(t), root)
	err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix()))
	if !errors.Is(err, upstream.ErrRefreshGenerationMismatch) {
		t.Fatalf("jti mismatch err=%v want ErrRefreshGenerationMismatch", err)
	}
}

// G-06：客户端 lastRefreshTime 晚于本方 RT iat → 本方 RT 是上一代，拒绝。
func TestOwnerGateClientLastRefreshAfterIatBlocks(t *testing.T) {
	root := t.TempDir()
	authFile := gateWriteClientAuth(t, filepath.Join(root, "auth"), gateUID, time.Now())
	g := gateNew(true, gatePool(t), filepath.Join(root, "shift"), authFile)
	err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Add(-time.Hour).Unix()))
	if !errors.Is(err, upstream.ErrRefreshGenerationMismatch) {
		t.Fatalf("client newer err=%v want ErrRefreshGenerationMismatch", err)
	}
}

// G-07 / G-11：无 Shift、无客户端认领 = 独占号，正常续期。
func TestOwnerGateUnclaimedPasses(t *testing.T) {
	root := t.TempDir()
	g := gateNew(true, gatePool(t), filepath.Join(root, "missing-shift"))
	if err := g.Check(gateUID, gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix())); err != nil {
		t.Fatalf("unclaimed err=%v want nil", err)
	}
}

// G-10：mtime 未变 + 未到复核间隔 → 复用内存快照，不重复读盘。
func TestOwnerGateUsesMtimeCache(t *testing.T) {
	root := t.TempDir()
	authFile := gateWriteClientAuth(t, filepath.Join(root, "auth"), gateUID, time.Now().Add(-time.Hour))
	rt := gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix())
	g := gateNew(true, gatePool(t), filepath.Join(root, "shift"), authFile)
	if err := g.Check(gateUID, rt); err != nil {
		t.Fatalf("first check: %v", err)
	}
	if g.loads != 1 {
		t.Fatalf("first check loads=%d want 1", g.loads)
	}
	if err := g.Check(gateUID, rt); err != nil {
		t.Fatalf("second check: %v", err)
	}
	if g.loads != 1 {
		t.Fatalf("cached check reloaded snapshot: loads=%d want 1", g.loads)
	}
}

// G-12：新配置缺省启用；显式 false 才能关闭。
func TestOwnerGateDefaultEnabled(t *testing.T) {
	if !Default().Pool.RefreshOwnerGate.Enabled {
		t.Fatal("默认配置必须启用刷新前 owner 闸门")
	}
}

// G-08 / G-09：闸门错误是父 sentinel、不是 *upstream.Error，调用方不会误判死号。
type gateCountingTransport struct{ n int }

func (tr *gateCountingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	tr.n++
	return nil, errors.New("network must not be touched")
}

func TestOwnerGateRefreshZeroUpstreamRequest(t *testing.T) {
	root := t.TempDir()
	gateWriteShift(t, root,
		`{"accounts":{"acct-1":{"owner":"official_client","rtJtiPrefix":"aaaaaaaa"}}}`,
		`{"groups":[{"members":[{"accountId":"acct-1","uid":"u1"}]}]}`)
	g := gateNew(true, gatePool(t), root)

	c := upstream.New()
	tr := &gateCountingTransport{}
	c.HTTP = &http.Client{Transport: tr, Timeout: time.Second}
	c.RefreshGuard = g.Check
	a := &auth.Auth{UID: gateUID, RefreshToken: gateJWT("aaaaaaaa-0000-0000-0000-000000000000", time.Now().Unix()), Domain: "www.codebuddy.cn"}
	err := c.RefreshToken(a)
	if !errors.Is(err, upstream.ErrRefreshBlocked) {
		t.Fatalf("refresh err=%v want ErrRefreshBlocked", err)
	}
	if tr.n != 0 {
		t.Fatalf("闸门拒绝仍发出 %d 个上游请求", tr.n)
	}
	var ue *upstream.Error
	if errors.As(err, &ue) {
		t.Fatalf("闸门错误不得是 *upstream.Error（会被调用方当判死）: %v", err)
	}
}

// jti 前缀解析：非 JWT / 非法 base64 不得误判为代次冲突。
func TestRefreshTokenJTIPrefixHelpers(t *testing.T) {
	if got := upstream.RefreshTokenJTIPrefix("not-a-jwt"); got != "" {
		t.Fatalf("non-JWT prefix=%q want empty", got)
	}
	if got := upstream.RefreshTokenJTIPrefix(gateJWT("82EF3406-bff5-4a76-b7d3-388f3c46a795", 1)); got != "82ef3406" {
		t.Fatalf("prefix=%q want 82ef3406", got)
	}
	if got := refreshTokenIssuedAt(gateJWT("aaa", 1700000000)); got.Unix() != 1700000000 {
		t.Fatalf("iat=%v want 1700000000", got.Unix())
	}
	if strings.Contains(upstream.RefreshTokenJTIPrefix(gateJWT("aaaaaaaa", 1)), ".") {
		t.Fatal("prefix 不应包含 JWT 分隔符")
	}
}

type revokeRoundTripper func(*http.Request) (*http.Response, error)

func (f revokeRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// RV-05：revoke 标记独立于 owner 闸门，命中后零 RT 请求。
func TestRevokedAccountRefreshZeroRequest(t *testing.T) {
	p := gatePool(t)
	defer p.Close()
	p.SetHoldReady(true)
	if !p.MarkRevokeBlocked(gateUID, "revoked", "invalid_grant", "aaaaaaaa") {
		t.Fatal("mark failed")
	}
	requests := 0
	c := &upstream.Client{
		ChatBaseCN: "https://fake-upstream.test",
		HTTP: &http.Client{Transport: revokeRoundTripper(func(r *http.Request) (*http.Response, error) {
			requests++
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		})},
	}
	gate := gateNew(false, p, t.TempDir())
	c.RefreshGuard = func(uid, rt string) error {
		if p.RevokeBlocked(uid) {
			return upstream.ErrRefreshRevoked
		}
		return gate.Check(uid, rt)
	}
	a := p.AuthByUID(gateUID)
	err := c.RefreshToken(a)
	if !errors.Is(err, upstream.ErrRefreshBlocked) {
		t.Fatalf("err=%v want ErrRefreshBlocked", err)
	}
	if requests != 0 {
		t.Fatalf("refresh requests=%d want 0", requests)
	}
}
