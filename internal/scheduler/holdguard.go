// holdguard.go 排程侧冻结判定的统一入口。
//
// 禁止各任务自行只判 OfficialHeld/DesktopHeld：重启后首轮检测未完成时
// desktopHeld 内存态必然为空，此时放行就是让官方客户端和网关双续期。
// 统一走 CanTouch，把「判定未就绪」和「该号被占用」一起挡住。
package scheduler

import "errors"

// ErrAccountHeldByClient 冻结号被排程拒绝。调用方据此区分「任务跳过」与「上游失败」，
// 禁止把它计入重试/连败。
var ErrAccountHeldByClient = errors.New("account held by official client")

// canTouch 判断排程是否允许对该 uid 发起任何上游操作。
// Pool 为 nil（纯单元测试的裸 Scheduler）时按「就绪且未冻结」处理，不改变旧行为。
func (s *Scheduler) canTouch(uid string) bool {
	if s.cfg.Pool == nil {
		return true
	}
	return s.cfg.Pool.CanTouch(uid)
}
