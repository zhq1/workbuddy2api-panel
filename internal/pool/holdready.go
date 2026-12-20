// holdready.go 冻结判定就绪门 + 统一「该号能否触达上游」判定。
//
// 背景：desktopHeld 刻意不落盘（纯内存实时事实），进程重启后必然清零；而调度器
// 与配额扫描在启动早期就可能跑起来。若此时直接放行，会出现「官方客户端正在用
// 该号 + 网关保活/签到/余额刷新」双续期——上游据此判定多点激活并强制退出。
//
// 解决：服务器装配时把 holdReady 置 false，官方客户端检测首轮成功（含「客户端
// 未运行」这一确定结论）后才放行。检测命令失败/认证文件损坏时保持 false，
// 宁可停掉全部主动任务，也不在未知状态下续期。
package pool

import "sort"

// SetHoldReady 设置冻结判定就绪状态。仅服务器装配路径调用；库/测试用默认值 true。
func (p *Pool) SetHoldReady(ready bool) { p.holdReady.Store(ready) }

// HoldReady 报告首轮官方客户端检测是否已完成。false 时所有主动操作必须停手。
func (p *Pool) HoldReady() bool { return p.holdReady.Load() }

// Shift 侧实时状态（写入 Status.ShiftState，纯运行态）。
const (
	ShiftStateOfficial = "official_active" // 官方客户端正在使用 → 冻结
	ShiftStateRevoked  = "revoked"         // 已被吊销/需重新登录 → 冻结且不借用
	ShiftStateNormal   = "normal"          // 正常借用
)

// Held 报告该 uid 是否被任一冻结来源占用（人工标记 ∪ 客户端登录自动检测 ∪ Shift 归属冻结 ∪ Shift 已吊销）。
func (p *Pool) Held(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.officialHeld || e.desktopHeld || e.shiftHeld || e.shiftState == ShiftStateRevoked
	}
	return false
}

// SetShiftHeld 由 Shift 借用扫描器置位/清除「Shift 归属官方客户端」冻结。
// 与 desktopHeld 同为纯内存态，不落盘、不标脏；幂等。
func (p *Pool) SetShiftHeld(uid string, held bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok || e.shiftHeld == held {
		return false
	}
	e.shiftHeld = held
	return true
}

// ShiftHeld 报告该 uid 是否因 Shift 归属官方客户端被冻结。
func (p *Pool) ShiftHeld(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.shiftHeld
	}
	return false
}

// SetShiftBorrowed 由 Shift 借用扫描器置位/清除「正在借用 Shift AT」。
// 纯内存运行态，不落盘、不标脏；幂等。用于面板账号行实时展示借用来源。
func (p *Pool) SetShiftBorrowed(uid string, borrowed bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok || e.shiftBorrowed == borrowed {
		return false
	}
	e.shiftBorrowed = borrowed
	return true
}

// ShiftBorrowed 报告该 uid 当前是否正在借用 Shift AT。
func (p *Pool) ShiftBorrowed(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.shiftBorrowed
	}
	return false
}

// SetShiftState 由 Shift 借用扫描器写入 Shift 侧实时状态；幂等，纯内存不落盘。
func (p *Pool) SetShiftState(uid string, state string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok || e.shiftState == state {
		return false
	}
	e.shiftState = state
	return true
}

// ShiftStateOf 返回该 uid 当前的 Shift 侧状态（空 = 未参与借用）。
func (p *Pool) ShiftStateOf(uid string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.shiftState
	}
	return ""
}

// ShiftRevokedUIDs 返回当前 Shift 侧已吊销/需重新登录的 uid（排序稳定，面板徽标用）。
func (p *Pool) ShiftRevokedUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := []string{}
	for uid, e := range p.byUID {
		if e.shiftState == ShiftStateRevoked {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}

// Dispatchable 报告是否允许该 uid 的出站请求真正发到上游（upstream.Client.do 的
// AllowDispatch 收口）。只判「判定就绪 + 未被冻结」：包含 Shift 借用号（借用只服务
// 网关推理，chat 与 /v1/models 目录拉取的出站必须放行），不包含 ShiftBorrowOnly
// 限制——那是 CanTouch 的职责（禁止面板/后台写任务代操作）。
func (p *Pool) Dispatchable(uid string) bool {
	if !p.holdReady.Load() {
		return false
	}
	return !p.Held(uid)
}

// CanTouch 判断面板/后台任务是否允许对该 uid 发起写操作或主动探针。
// 冻结判定未就绪时一律拒绝；就绪后冻结号拒绝。这是所有入口守卫的统一判据，
// 禁止各调用方自行只判 Held 而漏掉 HoldReady。
//
// Shift 借用槽位/借用中账号同样拒绝：借用只服务网关推理的 AT，补领清扫、
// 签到、旅行、自动任务等写操作与面板探针都由 Shift 自身负责，面板不得代做
// （实测借用号被面板任务/请求使用后 1-2 分钟即被上游吊销 session）。
// 网关出站走 Dispatchable（AllowDispatch），因此推理不受本限制影响。
func (p *Pool) CanTouch(uid string) bool {
	if !p.Dispatchable(uid) {
		return false
	}
	return !p.ShiftBorrowOnly(uid)
}

// ShiftBorrowOnly 报告该 uid 是否属于 Shift 只读借用（虚拟槽位或正在借用 AT）。
// 仅内存态：借用解除且非虚拟槽位后自动恢复 false。
func (p *Pool) ShiftBorrowOnly(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return shiftBorrowOnlyEntry(p.byUID[uid])
}

// shiftBorrowOnlyEntry 无锁版判据（调用方需已持 p.mu）：CanTouch 与配额扫描共用。
func shiftBorrowOnlyEntry(e *entry) bool {
	return e != nil && (e.shiftBorrowed || (e.a != nil && e.a.ShiftBorrowVirtual))
}

// MarkShiftAuthFailed 借用号收到网关 401 且 Shift 重扫未换新 AT：本地立即冻结为
// revoked 并记住失效 AT（纯内存，不写 auths/、不发刷新）。scanOnce 在该 AT 未变化
// 前持续跳过，Shift 重登/续期换成新 AT 后清除标记并自动恢复借用。
func (p *Pool) MarkShiftAuthFailed(uid, at string) bool {
	if at == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	changed := e.shiftFailedAT != at || e.shiftState != ShiftStateRevoked || e.shiftBorrowed
	e.shiftFailedAT = at
	e.shiftState = ShiftStateRevoked
	e.shiftBorrowed = false
	return changed
}

// ShiftFailedAT 返回该 uid 上次被判失效的借用 AT（空 = 无）。
func (p *Pool) ShiftFailedAT(uid string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.shiftFailedAT
	}
	return ""
}

// ClearShiftFailedAT 清除失效标记（Shift 已提供新 AT）。
func (p *Pool) ClearShiftFailedAT(uid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok || e.shiftFailedAT == "" {
		return false
	}
	e.shiftFailedAT = ""
	return true
}

// ShiftHeldUIDs 返回当前因 Shift 归属官方客户端被冻结的 uid（排序稳定，面板徽标用）。
func (p *Pool) ShiftHeldUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := []string{}
	for uid, e := range p.byUID {
		if e.shiftHeld {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}

// ShiftBorrowedUIDs 返回当前正在借用 Shift AT 的 uid（排序稳定，面板徽标用）。
func (p *Pool) ShiftBorrowedUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := []string{}
	for uid, e := range p.byUID {
		if e.shiftBorrowed {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}
