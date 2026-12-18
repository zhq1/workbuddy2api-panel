// holdguard.go 面板侧冻结判定统一入口。
//
// 面板的每个「立即执行 / 单账号操作」按钮都会打上游；官方客户端占用的号必须
// 一律拒绝，否则点了按钮就等于在客户端会话之外又续期一次。判定未就绪时同样拒绝。
package panel

// canTouch 判断面板是否允许对该 uid 发起任何上游操作。
// Pool 为 nil（纯测试上下文）时按就绪处理，不改变旧行为。
func (p *Panel) canTouch(uid string) bool {
	if p.cfg.Pool == nil {
		return true
	}
	return p.cfg.Pool.CanTouch(uid)
}

// heldMessage 冻结号在面板上的统一提示。
const heldMessage = "该账号被 WorkBuddy 官方客户端占用（或冻结判定尚未完成），已暂停全部上游操作"
