// revoke.go 上游 token family revoke 的运行态闸门。
//
// 与 official/desktop hold 不同，revoke 只停「刷新与重试」：access token 仍有效时
// chat/余额照常可用；一旦需要续期，RefreshGuard 在发出任何 RT 请求前直接拒绝。
// 标记只在内存中：重启后下一轮 refresh 会重新求证，避免陈旧标记挡住已接回的新凭证。
package pool

import "time"

// MarkRevokeBlocked 记录一次上游明确 revoke。返回 true 表示状态发生变化。
// 不做 Disable、不写冷却：那会重罚仍可用的 access token。
func (p *Pool) MarkRevokeBlocked(uid, kind, detail, jtiPrefix string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	changed := !e.revokeBlocked || e.revokeKind != kind || e.revokeDetail != detail ||
		e.revokeJTIPrefix != jtiPrefix
	e.revokeBlocked = true
	e.revokeKind = kind
	e.revokeAt = time.Now()
	e.revokeDetail = detail
	e.revokeJTIPrefix = jtiPrefix
	// 与 renewDead 同口径：RT 已死，但 AT 可能还能用；不碰 disabled/sessionDeadFails。
	e.renewDead = true
	e.renewDeadKind = kind
	return changed
}

// RevokeBlocked 供 refresh 闸门在事务最前判定。
func (p *Pool) RevokeBlocked(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e, ok := p.byUID[uid]
	return ok && e.revokeBlocked
}

// ClearRevokeBlocked 重登接回后调用，清除停刷标记与同口径 renewDead。
func (p *Pool) ClearRevokeBlocked(uid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok || !e.revokeBlocked {
		return false
	}
	e.revokeBlocked = false
	e.revokeKind = ""
	e.revokeAt = time.Time{}
	e.revokeDetail = ""
	e.revokeJTIPrefix = ""
	e.renewDead = false
	e.renewDeadKind = ""
	return true
}
