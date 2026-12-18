// addedhold.go 新账号入池时的官方客户端占用检测钩子。
//
// 需求：新添加账户时若该 uid 正被本机 WorkBuddy 客户端占用，或最近 30 分钟内
// 登录过客户端，先冻结该号（选号 + 全部上游任务），避免刚入池就签到/保活造成
// 同一账号多点激活被上游强制退出。检测逻辑在 main 注入（需要读客户端认证文件，
// 属于 cmd/server 职责），panel 只负责在入池后调用并透出结果。
package panel

import "time"

// AddedHoldResult 新账号入池检测结果，仅用于接口提示（不参与冻结判定，冻结态在 pool）。
type AddedHoldResult struct {
	Held   bool
	Reason string
	Until  time.Time
}

// checkAddedAccountHold 调注入的检测钩子。nil / 未命中均返回零值，不阻断入池。
func (p *Panel) checkAddedAccountHold(uid string) AddedHoldResult {
	if p.cfg.OnAccountAdded == nil || uid == "" {
		return AddedHoldResult{}
	}
	held, reason, until := p.cfg.OnAccountAdded(uid)
	return AddedHoldResult{Held: held, Reason: reason, Until: until}
}
