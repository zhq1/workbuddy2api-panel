// desktophold.go 官方客户端「登录自动检测」冻结（纯内存态）。
//
// 与 officialhold.go 的区别：
//
//	officialHeld = 人工/脚本显式标记（面板 API 或标记文件），持久化到 state.json
//	desktopHeld  = 本机 WorkBuddy 客户端进程在线且认证 uid 命中本号时由扫描器置位，
//	              进程退出/切号自动清除，**纯内存、不落盘**（重启后重新检测）
//
// 两者正交、效果叠加：任一为真即退出选号 + 跳过全部上游自动任务。desktopHeld
// 刻意不持久化——它是「客户端此刻是否在用」的实时事实，落盘会在进程退出后留下
// 过期冻结，重启又要清理，反而制造磁盘写。扫描器用 SyncDesktopHold 一次性把
// 「当前在用的 uid」同步成权威态，差异驱动，无变化写零内存、不标脏、不打日志。
package pool

import "sort"

// SetDesktopHeld 置位/清除某 uid 的自动检测冻结。幂等：状态未变化时不做任何事。
// 不写 state.json（纯内存），uid 不存在返回 false。与 officialHeld/暂停/禁用正交。
func (p *Pool) SetDesktopHeld(uid string, held bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	e.desktopHeld = held
	return true
}

// DesktopHeld 报告某 uid 当前是否因客户端登录被自动冻结。
func (p *Pool) DesktopHeld(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.desktopHeld
	}
	return false
}

// DesktopHeldUIDs 返回当前所有自动冻结的 uid（排序稳定，供日志与自检）。
func (p *Pool) DesktopHeldUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, 0)
	for uid, e := range p.byUID {
		if e.desktopHeld {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}

// HeldUIDs 返回所有因任一原因冻结的 uid（manual ∪ desktop ∪ Shift 归属 ∪ Shift 吊销），
// 去重排序。供 overview 展示「总冻结数」与运维核对，不参与选号/任务判定。
func (p *Pool) HeldUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, 0)
	for uid, e := range p.byUID {
		if e.officialHeld || e.desktopHeld || e.shiftHeld || e.shiftState == ShiftStateRevoked {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}

// SyncDesktopHold 把「当前客户端在用的 uid 集合」同步为权威态：集合内置位，
// 集合外清除。差异驱动——只改状态真正翻转的账号；无变化返回两个空切片。
//
// 不写 state.json（纯内存）。进程退出传空集合即全量解冻；切号 A→B 时 A 解冻、
// B 冻结。uid 不在池内静默忽略（客户端登的是别的号，与本网关无关）。
// 返回 (新冻结的 uid, 新解除的 uid)，均排序，供调用方打变更日志。
func (p *Pool) SyncDesktopHold(activeUIDs map[string]bool) (held, freed []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for uid, e := range p.byUID {
		want := activeUIDs[uid]
		if e.desktopHeld == want {
			continue
		}
		e.desktopHeld = want
		if want {
			held = append(held, uid)
		} else {
			freed = append(freed, uid)
		}
	}
	sort.Strings(held)
	sort.Strings(freed)
	return held, freed
}
