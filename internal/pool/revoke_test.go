package pool

import (
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// RV-01/RV-05/RV-06：revoke 标记只停刷，不禁用；清标记后可恢复。
func TestRevokeBlockedLifecycle(t *testing.T) {
	p := New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})

	if p.RevokeBlocked("u1") {
		t.Fatal("initial state must not be blocked")
	}
	if !p.MarkRevokeBlocked("u1", "revoked", "invalid_grant: refresh token revoked", "3c583e14") {
		t.Fatal("first mark should report changed")
	}
	if p.MarkRevokeBlocked("u1", "revoked", "invalid_grant: refresh token revoked", "3c583e14") {
		t.Fatal("duplicate mark should be idempotent")
	}
	if !p.RevokeBlocked("u1") {
		t.Fatal("account must be blocked")
	}
	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("account missing")
	}
	if st.Disabled || st.SessionDeadFails != 0 {
		t.Fatalf("revoke must not disable/count session dead: disabled=%v fails=%d", st.Disabled, st.SessionDeadFails)
	}
	if !st.RenewDead || st.RenewDeadKind != "revoked" {
		t.Fatalf("renewDead=%v kind=%q", st.RenewDead, st.RenewDeadKind)
	}
	if !st.RevokeBlocked || st.RevokeKind != "revoked" || st.RevokeJTIPrefix != "3c583e14" {
		t.Fatalf("status missing revoke fields: %+v", st)
	}
	if st.RevokeAt.IsZero() || st.RevokeDetail == "" {
		t.Fatalf("revoke evidence missing: %+v", st)
	}
	if !p.ClearRevokeBlocked("u1") {
		t.Fatal("clear should report changed")
	}
	if p.RevokeBlocked("u1") || p.ClearRevokeBlocked("u1") {
		t.Fatal("clear must be idempotent")
	}
	st, _ = p.Status("u1")
	if st.RenewDead || st.RevokeBlocked {
		t.Fatalf("after clear: %+v", st)
	}
}

func TestRevokeBlockedUnknownUID(t *testing.T) {
	p := New("")
	defer p.Close()
	if p.MarkRevokeBlocked("missing", "x", "y", "z") {
		t.Fatal("unknown uid should not be marked")
	}
	if p.RevokeBlocked("missing") {
		t.Fatal("unknown uid should not be blocked")
	}
}
