// shiftdisplay.go Shift 账户信息只读展示供给。
//
// 借用 Shift AT 的号在网关内没有可刷新凭据，自己的状态/余额/模型限流快照
// 经常是空的或过期的；Shift 自己维护的 JSON 更权威。本模块只读这四个文件：
//
//	session_links.json          accountId → uid
//	accounts.json               昵称/域/变体/过期/最近使用
//	credit_usage_snapshots.json 余额
//	rate_limit_state.json       模型限额与恢复时刻
//
// 纯内存缓存 + mtime/size 指纹，文件未变零读盘。不写 Shift 目录、不发上游请求、
// 不写回 pool 状态——只给 /panel/api/overview 展示层覆盖字段。
package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/panel"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

const shiftDisplayMaxRows = 8

type shiftDisplayReader struct {
	dir      string
	links    string
	accounts string
	snaps    string
	rates    string
	maxAge   time.Duration

	mu      sync.Mutex
	sig     string
	byUID   map[string]*panel.ShiftAccountDisplay
	lastErr string

	// ext 外部数据源（P1/P2）：额度进度与面板自采限流行。
	// 写入方是后台循环（main wiring），读取方是 overview 请求 goroutine。
	extMu       sync.Mutex
	extQuota    map[string]shiftQuotaExt
	extHookRows map[string][]pool.RateLimitedModel
}

type shiftQuotaExt struct {
	models []shiftQuotaModel
	source string // shift / self
	at     time.Time
}

// SetQuotaSnapshot 后台循环写入 uid 的额度进度（nil = 清空）。
func (r *shiftDisplayReader) SetQuotaSnapshot(uid string, models []shiftQuotaModel, source string) {
	if r == nil || uid == "" {
		return
	}
	r.extMu.Lock()
	if models == nil {
		delete(r.extQuota, uid)
	} else {
		r.extQuota[uid] = shiftQuotaExt{models: models, source: source, at: time.Now()}
	}
	r.extMu.Unlock()
}

// SetHookRows 后台循环写入 uid 的面板自采限流行（nil = 清空）。
func (r *shiftDisplayReader) SetHookRows(uid string, rows []pool.RateLimitedModel) {
	if r == nil || uid == "" {
		return
	}
	r.extMu.Lock()
	if rows == nil {
		delete(r.extHookRows, uid)
	} else {
		r.extHookRows[uid] = rows
	}
	r.extMu.Unlock()
}

// UIDs 返回当前展示表里的账号 uid（供后台循环按目标拉数据）。
func (r *shiftDisplayReader) UIDs() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.byUID))
	for uid := range r.byUID {
		out = append(out, uid)
	}
	return out
}

// applyExt 把额度进度与自采限流合并进展示副本（uid 维度）：
//   - 额度行进 Quota + tooltip 摘要；剩余 0% 且恢复时刻在未来 → 追加限流行
//     （Reason「来自 官方额度 · 剩余 0%」，与 Shift mergeRateLimitMaps 同口径）；
//   - Shift 离线时 hook 自采行并入限流；
//   - 同模型冲突一律「resetAt 更晚者胜」，排序与截断最后统一做。
func (r *shiftDisplayReader) applyExt(uid string, d *panel.ShiftAccountDisplay) {
	if d == nil {
		return
	}
	now := time.Now()
	r.extMu.Lock()
	quota, hasQuota := r.extQuota[uid]
	hookRows := r.extHookRows[uid]
	r.extMu.Unlock()

	if hasQuota && len(quota.models) > 0 {
		rows := make([]panel.ShiftQuotaRow, 0, len(quota.models))
		for _, m := range quota.models {
			rows = append(rows, panel.ShiftQuotaRow{
				Model:            m.Model,
				RemainingPercent: m.RemainingPercent,
				Status:           m.Status,
				ResetAt:          m.ResetAt,
			})
			// 官方额度用完 → 限流行（来源「官方额度」；resetAt 缺失/已过期不展示）。
			if m.Limited && m.ResetAt > 0 && time.UnixMilli(m.ResetAt).After(now) {
				reset := time.UnixMilli(m.ResetAt)
				d.RateLimited = mergeShiftRateRows(d.RateLimited, []pool.RateLimitedModel{{
					Model:   m.Model,
					Kind:    "rate_limit",
					Until:   reset,
					ResetAt: reset,
					Reason:  "来自 官方额度 · 剩余 0%",
				}})
			}
		}
		if len(rows) > 0 {
			d.Quota = rows
			d.QuotaSource = quota.source
			d.QuotaSourceAt = quota.at.UnixMilli()
		}
	}
	if len(hookRows) > 0 {
		d.RateLimited = mergeShiftRateRows(d.RateLimited, hookRows)
	}
	d.RateLimited = finalizeShiftRateRows(d.RateLimited, now)
}

// mergeShiftRateRows 合并限流行：同模型保留 resetAt 更晚者（Shift merge 口径）。
func mergeShiftRateRows(base, extra []pool.RateLimitedModel) []pool.RateLimitedModel {
	out := make([]pool.RateLimitedModel, 0, len(base)+len(extra))
	byModel := map[string]int{}
	for _, row := range base {
		if row.Model == "" {
			continue
		}
		byModel[row.Model] = len(out)
		out = append(out, row)
	}
	for _, row := range extra {
		if row.Model == "" {
			continue
		}
		if at, ok := byModel[row.Model]; ok {
			if row.ResetAt.After(out[at].ResetAt) {
				out[at] = row
			}
			continue
		}
		byModel[row.Model] = len(out)
		out = append(out, row)
	}
	return out
}

// finalizeShiftRateRows 过滤已过期、按恢复时刻升序、截断上限（与文件路径同口径）。
func finalizeShiftRateRows(rows []pool.RateLimitedModel, now time.Time) []pool.RateLimitedModel {
	kept := rows[:0]
	for _, row := range rows {
		if row.ResetAt.After(now) {
			kept = append(kept, row)
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		if kept[i].ResetAt.Equal(kept[j].ResetAt) {
			return kept[i].Model < kept[j].Model
		}
		return kept[i].ResetAt.Before(kept[j].ResetAt)
	})
	if len(kept) > shiftDisplayMaxRows {
		kept = kept[:shiftDisplayMaxRows]
	}
	return kept
}

func newShiftDisplayReader(cfg *Config) *shiftDisplayReader {
	if cfg == nil || !cfg.Pool.ShiftBorrow.Enabled || !cfg.Pool.ShiftBorrow.CreditSnapshotEnabled {
		return nil
	}
	dir := strings.TrimSpace(cfg.Pool.ShiftBorrow.ShiftDir)
	if dir == "" {
		dir = resolveShiftDir(cfg)
	}
	if dir == "" {
		return nil
	}
	links := strings.TrimSpace(cfg.Pool.ShiftBorrow.LinksFile)
	if links == "" {
		links = filepath.Join(dir, "session_links.json")
	}
	snaps := strings.TrimSpace(cfg.Pool.ShiftBorrow.CreditSnapshotFile)
	if snaps == "" {
		snaps = filepath.Join(dir, "credit_usage_snapshots.json")
	}
	age := time.Duration(cfg.Pool.ShiftBorrow.CreditSnapshotMaxAgeMinutes) * time.Minute
	if age <= 0 {
		age = 30 * time.Minute
	}
	return &shiftDisplayReader{
		dir:      dir,
		links:    links,
		accounts: filepath.Join(dir, "accounts.json"),
		snaps:    snaps,
		rates:    filepath.Join(dir, "rate_limit_state.json"),
		maxAge:   age,
		byUID:    map[string]*panel.ShiftAccountDisplay{},
		extQuota: map[string]shiftQuotaExt{},
	}
}

// Info 返回 uid 的 Shift 展示补充（副本）。nil = 无可用数据，调用方保留网关自身值。
func (r *shiftDisplayReader) Info(uid string) *panel.ShiftAccountDisplay {
	if r == nil || strings.TrimSpace(uid) == "" {
		return nil
	}
	r.mu.Lock()
	if !r.reloadIfChanged() {
		r.mu.Unlock()
		return nil
	}
	d := r.byUID[uid]
	if d == nil {
		r.mu.Unlock()
		return nil
	}
	cp := *d
	cp.RateLimited = append([]pool.RateLimitedModel(nil), d.RateLimited...)
	r.mu.Unlock()
	// P1/P2 外部数据源：额度进度与面板自采限流（读 extMu 短锁，不阻塞 reload）。
	r.applyExt(uid, &cp)
	return &cp
}

func (r *shiftDisplayReader) logErr(err error) {
	msg := err.Error()
	if msg != r.lastErr {
		log.Printf("WARN: Shift 展示快照读取失败（只读跳过）: %v", err)
		r.lastErr = msg
	}
}

func statSig(path string) (string, os.FileInfo, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", nil, err
	}
	return strconv.FormatInt(fi.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(fi.Size(), 10), fi, nil
}

// reloadIfChanged 只在四个源文件 mtime/size 变化时重读。返回是否有可用展示表。
func (r *shiftDisplayReader) reloadIfChanged() bool {
	paths := []string{r.links, r.accounts, r.snaps, r.rates}
	sigs := make([]string, 0, len(paths))
	for _, p := range paths {
		s, _, err := statSig(p)
		if err != nil {
			if r.lastErr != "missing:"+p {
				log.Printf("WARN: Shift 展示快照不可用（只读跳过）: %s: %v", p, err)
				r.lastErr = "missing:" + p
			}
			return false
		}
		sigs = append(sigs, s)
	}
	sig := strings.Join(sigs, "|")
	if sig == r.sig {
		return len(r.byUID) > 0
	}

	rawLinks, err := os.ReadFile(r.links)
	if err != nil {
		r.logErr(err)
		return false
	}
	var links struct {
		Groups []struct {
			Members []struct {
				AccountID string `json:"accountId"`
				UID       string `json:"uid"`
			} `json:"members"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(rawLinks, &links); err != nil {
		r.logErr(err)
		return false
	}
	acct2uid := map[string]string{}
	for _, g := range links.Groups {
		for _, m := range g.Members {
			if m.AccountID != "" && m.UID != "" {
				acct2uid[m.AccountID] = m.UID
			}
		}
	}

	// accounts.json 自带 uid 字段，直接用它；accountId 仅用于补齐 links 缺失的旧数据。
	rawAccounts, err := os.ReadFile(r.accounts)
	if err != nil {
		r.logErr(err)
		return false
	}
	var accs []struct {
		ID             string `json:"id"`
		UID            string `json:"uid"`
		Nickname       string `json:"nickname"`
		Domain         string `json:"domain"`
		Variant        string `json:"variant"`
		ExpiresAt      int64  `json:"expiresAt"`
		LastUsedAt     int64  `json:"lastUsedAt"`
		LastUsedClient string `json:"lastUsedClient"`
	}
	if err := json.Unmarshal(rawAccounts, &accs); err != nil {
		r.logErr(err)
		return false
	}
	byUID := map[string]*panel.ShiftAccountDisplay{}
	for _, a := range accs {
		uid := a.UID
		if uid == "" {
			uid = acct2uid[a.ID]
		}
		if uid == "" {
			continue
		}
		byUID[uid] = &panel.ShiftAccountDisplay{
			Nickname:       a.Nickname,
			Domain:         a.Domain,
			Variant:        a.Variant,
			ExpiresAt:      a.ExpiresAt,
			LastUsedAt:     a.LastUsedAt,
			LastUsedClient: a.LastUsedClient,
			Source:         "来自 WorkBuddy",
		}
		if a.ID != "" {
			acct2uid[a.ID] = uid
		}
	}

	// 积分快照：按 accountId→uid 取最新一条，超出 maxAge 的不展示。
	rawSnaps, err := os.ReadFile(r.snaps)
	if err != nil {
		r.logErr(err)
		return false
	}
	var snaps []shiftCreditRow
	if err := json.Unmarshal(rawSnaps, &snaps); err != nil {
		r.logErr(err)
		return false
	}
	creditStamp := map[string]int64{}
	for _, row := range snaps {
		uid := acct2uid[row.AccountID]
		if uid == "" {
			uid = row.AccountID
		}
		d := byUID[uid]
		if d == nil || row.TS <= creditStamp[uid] {
			continue
		}
		if row.TS > 0 && time.Since(time.UnixMilli(row.TS)) > r.maxAge {
			continue
		}
		d.CreditsRemain = nonNegInt64(row.Remaining)
		d.CreditsTotal = nonNegInt64(row.Total)
		creditStamp[uid] = row.TS
	}

	// 模型限额：只展示未到期的 resetAt，按恢复时刻升序，最多 8 行。
	//
	// 对齐 Shift 0.10.21+ 的采集口径（3c87ad9 / ISS-12）：
	//   - `requestAt` 是该 429 请求自身的时刻（requestId UUIDv7 解码），Shift 落盘
	//     一律有值；缺失 = 旧版本写下的「引用句假条目」，Shift 加载时直接丢弃，
	//     这里同样跳过，宁可少显示不显示错的。
	//   - 同账号同模型只留一条，`resetAt` 更晚者胜（与 Shift mergeRateLimitMaps
	//     同口径）；来源不同也合并，展示层标注来源即可。
	//   - 来源标签与 Shift 前端 SOURCE_LABELS 同一套字符串，未知来源不编造品牌。
	rawRates, err := os.ReadFile(r.rates)
	if err != nil {
		r.logErr(err)
		return false
	}
	var rateState struct {
		Events []struct {
			AccountID   string `json:"accountId"`
			Model       string `json:"model"`
			ResetAt     int64  `json:"resetAt"`
			FirstSeenAt int64  `json:"firstSeenAt"`
			HitCount    int    `json:"hitCount"`
			Source      string `json:"source"`
			RequestAt   int64  `json:"requestAt"`
		} `json:"events"`
	}
	if err := json.Unmarshal(rawRates, &rateState); err != nil {
		r.logErr(err)
		return false
	}
	now := time.Now().UnixMilli()
	type rateKey struct{ uid, model string }
	byUIDRates := map[rateKey]*pool.RateLimitedModel{}
	for _, e := range rateState.Events {
		if e.ResetAt <= now || e.Model == "" || e.RequestAt <= 0 {
			continue
		}
		uid := acct2uid[e.AccountID]
		if uid == "" {
			continue
		}
		reset := time.UnixMilli(e.ResetAt)
		row := &pool.RateLimitedModel{
			Model:   e.Model,
			Kind:    "rate_limit",
			Until:   reset,
			ResetAt: reset,
			Reason:  shiftRateReason(e.Source, e.HitCount, e.RequestAt),
		}
		key := rateKey{uid: uid, model: e.Model}
		if prev, ok := byUIDRates[key]; !ok || reset.After(prev.ResetAt) {
			byUIDRates[key] = row
		}
	}
	merged := map[string][]pool.RateLimitedModel{}
	for key, row := range byUIDRates {
		merged[key.uid] = append(merged[key.uid], *row)
	}
	for uid, rows := range merged {
		if d := byUID[uid]; d != nil {
			sort.Slice(rows, func(i, j int) bool {
				if rows[i].ResetAt.Equal(rows[j].ResetAt) {
					return rows[i].Model < rows[j].Model
				}
				return rows[i].ResetAt.Before(rows[j].ResetAt)
			})
			if len(rows) > shiftDisplayMaxRows {
				rows = rows[:shiftDisplayMaxRows]
			}
			d.RateLimited = rows
		}
	}

	r.byUID = byUID
	r.sig = sig
	r.lastErr = ""
	return len(r.byUID) > 0
}

// shiftRateSourceLabel 限流来源标签：与 Shift 前端 SOURCE_LABELS 同一套字符串
// （status-chips.tsx）。未知来源按 Shift 口径显示「其它客户端」，不猜品牌；
// 空来源是旧版状态文件的遗留形态，兜底成「Shift 台账」而不是编造 WorkBuddy。
func shiftRateSourceLabel(source string) string {
	switch source {
	case "workbuddy-cn":
		return "WorkBuddy"
	case "workbuddy-ai":
		return "WorkBuddy 国际版"
	case "codebuddy-cli":
		return "CodeBuddy CLI"
	case "codebuddy-ide":
		return "CodeBuddy IDE"
	case "codebuddy-cn-ide":
		return "CodeBuddy CN IDE"
	case "vscode-ext":
		return "VS Code 插件"
	case "quota-api":
		return "官方额度"
	case "":
		return "Shift 台账"
	default:
		return "其它客户端"
	}
}

// shiftRateReason 组装限流行的来源补充：来源标签 + 命中次数 + 真实 429 请求时刻。
// 只进 tooltip（前端把 reason 拼进 title），不占行内空间。
func shiftRateReason(source string, hitCount int, requestAt int64) string {
	reason := "来自 " + shiftRateSourceLabel(source)
	if hitCount > 1 {
		reason += " · 命中 " + strconv.Itoa(hitCount) + " 次"
	}
	if requestAt > 0 {
		reason += " · 请求 " + time.UnixMilli(requestAt).Format("01-02 15:04")
	}
	return reason
}
