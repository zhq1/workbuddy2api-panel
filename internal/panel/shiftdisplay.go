package panel

import "github.com/misakano7545/workbuddy2api-panel/internal/pool"

// ShiftAccountDisplay 是 Shift 侧账户信息的**只读展示补充**。
//
// 只用于 /panel/api/overview 的账户行展示：借用 Shift AT 的号在网关内没有
// 可刷新凭据，自己的状态/余额/模型限流往往过期或为空。Shift 自己维护的
// JSON 快照更权威。本结构不写回 pool、不参与选号/限流/模型调用判定。
type ShiftAccountDisplay struct {
	Nickname       string `json:"nickname,omitempty"`
	Domain         string `json:"domain,omitempty"`
	Variant        string `json:"variant,omitempty"`
	ExpiresAt      int64  `json:"expires_at,omitempty"`   // 毫秒
	LastUsedAt     int64  `json:"last_used_at,omitempty"` // 毫秒
	LastUsedClient string `json:"last_used_client,omitempty"`
	CreditsRemain  int64  `json:"credits_remain,omitempty"`
	CreditsTotal   int64  `json:"credits_total,omitempty"`
	// RateLimited 未过期的模型限额（来自 Shift rate_limit_state.json）。
	RateLimited []pool.RateLimitedModel `json:"rate_limited_models,omitempty"`
	Source      string                  `json:"source,omitempty"` // 展示来源，如「来自 WorkBuddy」
	// Quota 官方免费额度进度（剩余百分比 + 重置时刻）。数据源见 quota_source：
	// shift = Shift 本地服务；self = 面板自采（Shift 离线时的只读官方查询）。
	Quota         []ShiftQuotaRow `json:"quota,omitempty"`
	QuotaSource   string          `json:"quota_source,omitempty"`    // shift / self
	QuotaSourceAt int64           `json:"quota_source_at,omitempty"` // 毫秒，最近一次成功拉取
}

// ShiftQuotaRow 单个模型的官方免费额度进度（展示层只读）。
type ShiftQuotaRow struct {
	Model            string `json:"model"`
	RemainingPercent int    `json:"remaining_percent"`
	Status           string `json:"status,omitempty"`
	ResetAt          int64  `json:"reset_at,omitempty"` // 毫秒；0 = 无活动窗口
}

// accountView 是 overview 的账户行视图：嵌入 pool.Status 保持既有 JSON 字段完全兼容，
// 额外透出 shift_display 供前端标注来源。仅展示层，pool 状态不被修改。
type accountView struct {
	pool.Status
	ShiftDisplay *ShiftAccountDisplay `json:"shift_display,omitempty"`
}

// isShiftDisplayTarget 判断账户是否用 Shift 展示补充。
// 普通号保持网关自身数据，不受 Shift 快照影响。
func isShiftDisplayTarget(s pool.Status) bool {
	return s.ShiftBorrowed || s.ShiftBorrowVirtual || s.ShiftHeld
}
