package panel

import (
	"encoding/json"
	"log"
	"net/http"
)

// 官方客户端占用冻结的面板接口。运行期状态只存在 pool 内存中：
//
//	POST /panel/api/accounts/{uid}/official_hold  {"held":true|false}  设置/解除
//	GET  /panel/api/official_hold                                      查询当前冻结列表
//	POST /panel/api/official_hold/scan                                 按需对账标记文件目录
//
// 前两个接口零磁盘访问；第三个接口只在外部仍用「touch/rm 标记文件」工作流时
// 手动调用一次，替代原来的 30s 定时轮询。状态变化仍由 pool 既有 dirty 机制
// 5s 防抖写 state.json（无变化不写）。

// accountOfficialHold 设置/解除某 uid 的官方客户端占用冻结。
// held 必须显式给出（用 *bool 区分缺省 false），缺字段/非法 JSON 一律 400。
func (p *Panel) accountOfficialHold(w http.ResponseWriter, r *http.Request) {
	if !p.cfg.OfficialHoldEnabled || p.cfg.Pool == nil {
		writeErr(w, http.StatusNotImplemented, "official hold disabled")
		return
	}
	uid := r.PathValue("uid")
	var req struct {
		Held *bool `json:"held"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Held == nil {
		writeErr(w, http.StatusBadRequest, "held must be a boolean")
		return
	}
	if !p.cfg.Pool.SetOfficialHeld(uid, *req.Held) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	log.Printf("panel: official-hold uid=%s held=%v（内存态，选号+全部自动任务%s）", uid, *req.Held, map[bool]string{true: "已冻结", false: "已恢复"}[*req.Held])
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "official_held": *req.Held})
}

// officialHoldList 返回当前内存中的冻结 uid 列表（供自动化对账）。
func (p *Panel) officialHoldList(w http.ResponseWriter, r *http.Request) {
	held := []string{}
	if p.cfg.Pool != nil {
		held = p.cfg.Pool.OfficialHeldUIDs()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": p.cfg.OfficialHoldEnabled,
		"held":    held,
	})
}

// officialHoldScan 按需读一次标记目录并对账内存状态。
// 这是兼容旧工作流的显式入口：不注册任何定时器，调用一次才读一次盘。
func (p *Panel) officialHoldScan(w http.ResponseWriter, r *http.Request) {
	if !p.cfg.OfficialHoldEnabled || p.cfg.Pool == nil {
		writeErr(w, http.StatusNotImplemented, "official hold disabled")
		return
	}
	if p.cfg.OfficialHoldDir == "" {
		writeErr(w, http.StatusBadRequest, "official hold dir not configured")
		return
	}
	held, freed, err := p.cfg.Pool.ScanOfficialHoldDir(p.cfg.OfficialHoldDir)
	if err != nil {
		log.Printf("WARN: panel: official-hold 按需对账失败 dir=%s: %v", p.cfg.OfficialHoldDir, err)
	}
	log.Printf("panel: official-hold 按需对账 dir=%s held=%v freed=%v", p.cfg.OfficialHoldDir, held, freed)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "held": held, "freed": freed})
}
