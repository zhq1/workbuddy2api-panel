// shiftborrow.go 面板侧 Shift 凭据借用策略的只读快照接口。
// 只展示运行态统计，不提供启停/写回——策略开关在账户池配置里，改完需重启。
package panel

import (
	"encoding/json"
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

// shiftBorrowAccounts GET /panel/api/shift_borrow/accounts：脱敏扫描清单。
// 只回名称/uid/id/积分/状态，不回 access_token/refresh_token。
func (p *Panel) shiftBorrowAccounts(w http.ResponseWriter, r *http.Request) {
	if p.cfg.ShiftBorrowAccounts == nil {
		writeErr(w, http.StatusNotImplemented, "shift borrow accounts not available")
		return
	}
	rows := p.cfg.ShiftBorrowAccounts()
	if rows == nil {
		rows = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": rows})
}

// shiftBorrowAdd POST /panel/api/shift_borrow/accounts：勾选的 uid 挂进池。
// 只写借用槽位清单，不复制任何令牌；回调返回 ok=false 时按 400 回给前端。
func (p *Panel) shiftBorrowAdd(w http.ResponseWriter, r *http.Request) {
	if p.cfg.ShiftBorrowAdd == nil {
		writeErr(w, http.StatusNotImplemented, "shift borrow add not available")
		return
	}
	var body struct {
		UIDs []string `json:"uids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if len(body.UIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "请至少勾选一个账号")
		return
	}
	res := p.cfg.ShiftBorrowAdd(body.UIDs)
	if ok, _ := res["ok"].(bool); !ok {
		errMsg, _ := res["error"].(string)
		if errMsg == "" {
			errMsg = "添加失败"
		}
		writeErr(w, http.StatusBadRequest, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
