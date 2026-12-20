// refreshguard.go 刷新前 owner 闸门的错误类型。
//
// 这些错误不是 *upstream.Error：它们表示「本机拒绝刷新」，不是上游判死。
// 调用方必须用 errors.Is(err, upstream.ErrRefreshBlocked) 早退，
// 不得计 session dead / NoteError / Disable，也不得拿它当 token 已失效的证据。
package upstream

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrRefreshBlocked 是所有本地闸门拒绝的共同父错误。
	ErrRefreshBlocked = errors.New("refresh blocked by owner gate")
	// ErrRefreshOwnerBlocked owner 仍是官方客户端/Shift，web2api 不得续期。
	ErrRefreshOwnerBlocked = fmt.Errorf("%w: account owned by official client", ErrRefreshBlocked)
	// ErrRefreshGenerationMismatch 手上 RT 已不是当前 owner 的代次。
	ErrRefreshGenerationMismatch = fmt.Errorf("%w: token generation mismatch", ErrRefreshBlocked)
	// ErrRefreshRevoked 该号已被上游标记 revoke，重登并接回前永久停刷。
	ErrRefreshRevoked = fmt.Errorf("%w: upstream revoked token family", ErrRefreshBlocked)
	// ErrRefreshBorrowed 该号正借用 Shift 访问令牌：面板不持有可刷新凭据，
	// 刷新请求恒为 0（不是账号故障，调用方按「用现有 AT 继续」处理）。
	ErrRefreshBorrowed = fmt.Errorf("%w: borrowed Shift credentials (refresh disabled)", ErrRefreshBlocked)
)

// RefreshRevokeInfo 从 refresh 错误里识别真实 revoke。
// 本地闸门错误不是 *Error，必然返回 false；网络错误不带 revoke 标记也返回 false。
// 返回 kind 复用 RefreshDeadKind（revoked/expired/invalid_grant/12153/...），detail 保留原文。
func RefreshRevokeInfo(err error) (kind, detail string, ok bool) {
	if err == nil {
		return "", "", false
	}
	var ue *Error
	if !errors.As(err, &ue) {
		return "", "", false
	}
	msg := strings.ToLower(ue.Msg)
	marker := strings.Contains(msg, "invalid_grant") ||
		strings.Contains(msg, "revoked") ||
		strings.Contains(msg, "12153") ||
		strings.Contains(msg, "session has been revoked") ||
		strings.Contains(msg, "refresh token is invalid") ||
		strings.Contains(msg, "refresh token expired") ||
		strings.Contains(msg, "offline user session not found")
	if ue.Kind != ErrSessionDead && !marker {
		return "", "", false
	}
	return RefreshDeadKind(ue), ue.Msg, true
}

// RefreshTokenJTIPrefix 取 RT 的 JWT jti 前 8 位十六进制（去连字符），
// 与 Shift credential-owner.json 的 rtJtiPrefix 口径一致。非 JWT 返回空串。
func RefreshTokenJTIPrefix(rt string) string {
	parts := strings.Split(rt, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var payload struct {
		JTI string `json:"jti"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.JTI == "" {
		return ""
	}
	hex := strings.ReplaceAll(payload.JTI, "-", "")
	if len(hex) > 8 {
		hex = hex[:8]
	}
	return strings.ToLower(hex)
}
