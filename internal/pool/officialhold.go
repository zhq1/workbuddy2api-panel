// officialhold.go 官方客户端占用冻结（标记文件驱动）。
//
// 背景：同一账号若同时被本网关与 WorkBuddy 官方客户端使用，上游可能识别为
// 单账号多点激活并强制退出该账号。本文件提供的冻结语义与 paused 不同：
//
//	paused       = 只退出选号，保号任务（签到/保活/余额/活跃/旅行/成长/配额扫描）照跑
//	officialHeld = 退出选号 + 跳过**全部**上游自动任务，标记消失即自动恢复
//
// 运行期状态以内存为权威：外部自动化通过面板 API 调 SetOfficialHeld 直接改内存，
// 状态变化只置 dirty 交 pool 既有 5s 防抖落盘（state.json），不产生任何按周期
// 的磁盘访问。磁盘标记文件仅用于「启动一次对账」与「按需扫描接口」两种场景，
// 目录下每个合法文件名的文件代表「该 uid 正在被官方客户端占用」。目录为空/
// 不存在/读失败一律视为「无人占用」（fail-safe：宁可多跑任务，也不能因为
// 扫描故障把整个池冻结核死）。冻结态权威高于人工 pause/resume——人工操作
// 无权解除占用冻结。
package pool

import (
	"os"
	"sort"
	"strings"
	"time"
)

// OfficialHoldMaxNameLen 标记文件名的最大字节数。uid 通常是几十字节的散列/数字，
// 超过 256 视为脏文件名忽略（防止误把无关大文件当成 uid）。
const OfficialHoldMaxNameLen = 256

// SetOfficialHeld 置位/清除某 uid 的官方客户端占用冻结。幂等：状态未变化时
// 不标脏、不触发落盘。uid 不存在返回 false。不碰冷却/熔断/disabled/paused——
// 冻结是外部占用事实，不是账号健康判罚。清除时一并清掉冷静期到期时刻与原因；
// 置位时保留调用方此前经 SetHoldUntil 写入的原因（若没有则记为 manual）。
func (p *Pool) SetOfficialHeld(uid string, held bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	if e.officialHeld == held {
		return true
	}
	e.officialHeld = held
	if held {
		if e.holdReason == "" {
			e.holdReason = "manual"
		}
	} else {
		e.holdUntil = time.Time{}
		e.holdReason = ""
	}
	p.dirty.Store(true)
	return true
}

// SetHoldUntil 设置官方客户端占用冻结 + 到期时刻 + 原因（添加账户时的冷静期用）。
// 到期由重检器复查；复查仍判被占用则续期，否则调 SetOfficialHeld(uid,false) 解除。
// reason 建议取 HoldReasonManual / HoldReasonRecentLogin / HoldReasonDesktopOnline。
// 持久化到 state.json：网关重启后冷静期不丢，避免重启窗口被当成「未冻结」。
func (p *Pool) SetHoldUntil(uid string, until time.Time, reason string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	if e.officialHeld && e.holdUntil.Equal(until) && e.holdReason == reason {
		return true
	}
	e.officialHeld = true
	e.holdUntil = until
	e.holdReason = reason
	p.dirty.Store(true)
	return true
}

// HoldDeadlines 返回所有「带到期时刻」的冻结 uid 及截止时刻（排序稳定，供重检器
// 精确安排复查；无到期的永久人工冻结不返回）。
func (p *Pool) HoldDeadlines() map[string]time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]time.Time)
	for uid, e := range p.byUID {
		if e.officialHeld && !e.holdUntil.IsZero() {
			out[uid] = e.holdUntil
		}
	}
	return out
}

// HoldReasonInfo 报告某 uid 的冻结原因与到期时刻（未冻结时返回空串/零值）。
func (p *Pool) HoldReasonInfo(uid string) (reason string, until time.Time) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok && e.officialHeld {
		return e.holdReason, e.holdUntil
	}
	return "", time.Time{}
}

const (
	HoldReasonManual        = "manual"
	HoldReasonRecentLogin   = "recent_login"
	HoldReasonDesktopOnline = "desktop_online"
)

// OfficialHeld 报告某 uid 当前是否处于官方客户端占用冻结。
func (p *Pool) OfficialHeld(uid string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.officialHeld
	}
	return false
}

// OfficialHeldUIDs 返回当前所有被冻结的 uid（排序稳定，供日志与自检）。
func (p *Pool) OfficialHeldUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, 0)
	for uid, e := range p.byUID {
		if e.officialHeld {
			out = append(out, uid)
		}
	}
	sort.Strings(out)
	return out
}

// ScanOfficialHoldDir 扫描标记目录，把池内每个账号的冻结态同步到「目录中有无
// 对应 uid 文件」这一权威事实。返回 (新冻结的 uid, 新解除的 uid, 错误)。
//
// 目录不存在 / 读失败：视为无标记，解除全部冻结（fail-safe）；错误原样返回供
// 调用方决定是否降频打日志。文件名为空/含路径分隔符/超长/以 '.' 开头的一律忽略
// （脏文件名不应当能冻结任何账号）。子目录同样忽略。
func (p *Pool) ScanOfficialHoldDir(dir string) (held, freed []string, err error) {
	marked := make(map[string]bool)
	if dir != "" {
		entries, e := os.ReadDir(dir)
		if e != nil {
			if os.IsNotExist(e) {
				// 目录尚未创建：正常态，静默当作无人占用。
				err = nil
			} else {
				err = e
			}
		} else {
			for _, de := range entries {
				name := de.Name()
				if !validHoldName(name) || de.IsDir() {
					continue
				}
				marked[name] = true
			}
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	for uid, e := range p.byUID {
		want := marked[uid]
		if e.officialHeld == want {
			continue
		}
		e.officialHeld = want
		p.dirty.Store(true)
		if want {
			held = append(held, uid)
		} else {
			freed = append(freed, uid)
		}
	}
	sort.Strings(held)
	sort.Strings(freed)
	return held, freed, err
}

// validHoldName 判定一个标记文件名能否作为 uid：非空、非点开头、无路径分隔符、
// 长度受限、无首尾空白。'/\\' 双检查兼容跨平台构造的样本。
func validHoldName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || len(name) > OfficialHoldMaxNameLen {
		return false
	}
	if strings.TrimSpace(name) != name {
		return false
	}
	return !strings.ContainsAny(name, `/\`)
}
