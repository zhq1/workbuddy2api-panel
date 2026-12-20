// shiftborrow.go 面板侧 Shift 凭据借用策略的只读快照接口。
// 只展示运行态统计，不提供启停/写回——策略开关在账户池配置里，改完需重启。
package panel

import (
	"net/http"
)

// shiftBorrowStatus GET /panel/api/shift_borrow：借用策略运行快照。
// 未注入（库调用/旧装配）时返回 501，与本项目其他可选能力一致。
func (p *Panel) shiftBorrowStatus(w http.ResponseWriter, r *http.Request) {
	if p.cfg.ShiftBorrowStats == nil {
		writeErr(w, http.StatusNotImplemented, "shift borrow stats not available")
		return
	}
	writeJSON(w, http.StatusOK, p.cfg.ShiftBorrowStats())
}

// shiftBorrowRescan POST /panel/api/shift_borrow/scan：立即触发一轮本地只读扫描。
// 与定时扫描走同一个 scanOnce，语义一致（只读、零上游请求、不写 Shift 目录）。
// 未注入（库调用/旧装配/策略关闭）时返回 501。
func (p *Panel) shiftBorrowRescan(w http.ResponseWriter, r *http.Request) {
	if p.cfg.ShiftBorrowRescan == nil {
		writeErr(w, http.StatusNotImplemented, "shift borrow rescan not available")
		return
	}
	writeJSON(w, http.StatusOK, p.cfg.ShiftBorrowRescan())
}
