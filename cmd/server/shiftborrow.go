// shiftborrow.go 账户池「Shift 凭据只读借用」策略。
//
// 目的：同一账号不要被两个程序各自刷新令牌（RT）。历史掉号复盘显示，Shift 与面板
// 各自登录后持有不同的 RT 代次，任一方用旧 RT 再刷新就会撞 token family revoke，
// 上游把整条 family 撤销 → 两端同时被踢。
//
// 本策略让面板**只借用 Shift 当前访问令牌（AT）**：
//   - 只读扫描 Shift 本地账号库（accounts.json），按 uid 把 AT 注入池内同名账号的
//     Auth.borrowedAT（纯内存），出站请求头自动使用它；
//   - 借用号的 refresh 由 Guard 一律拒绝，零 RT 请求，也不判死/不罚号；
//   - Shift 归属记录里只有「当前唯一活跃的官方客户端账号」（owner=official_client 且非
//     handoff_snapshot，多候选取 updatedAt 最新）才冻结（与其他冻结来源同效果）；
//   - Shift 标记 needs_relogin / owner=revoked 的吊销号不注入失效 AT，冻结并展示
//     「已吊销 · 需重新登录」，重登后下一轮自动恢复；
//   - Shift 里找不到该 uid、或该 uid 的 AT 已过期时清除借用态，回退面板自有凭据；
//   - 从不写 Shift 目录、从不把借来的 AT 写进 auths/。
//
// 实时性与磁盘 I/O：每轮只做 3 次 stat（纳秒级、零读盘）；文件 mtime/size 未变就
// 复用上一轮解析结果，Shift 续期/改归属后 5 秒内被发现。即便文件不变，每轮仍按
// 本地表重新判定 AT 是否到期——过期令牌不会因「文件没动」被继续借用。
//
// 关闭（pool.shift_borrow.enabled=false）时本模块完全不启动，行为与引入前一致。
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/safefile"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

const (
	// statInterval 是「文件是否变化」的探测周期：只 stat 不读盘，开销可忽略。
	// 真正的全量评估仍按 cfg.ScanIntervalSeconds（缺省 30s）跑一遍，保证过期
	// 令牌即使文件没动也会在周期内被清掉。
	statInterval = 5 * time.Second
	// expirySkew 到期提前量：AT 在 30 秒内到期就当已过期，避免请求飞行途中失效。
	expirySkew = 30 * time.Second
)

// shiftBorrowStats 策略运行快照（面板 /panel/api/shift_borrow 只读展示）。
type shiftBorrowStats struct {
	Enabled       bool      `json:"enabled"`
	AccountsFound int       `json:"accounts_found"`
	VirtualSlots  int       `json:"virtual_slots"`
	Borrowed      int       `json:"borrowed"`
	Frozen        int       `json:"frozen"`
	Fallback      int       `json:"fallback"`
	Expired       int       `json:"expired"`
	Revoked       int       `json:"revoked"`
	FilesRead     int       `json:"files_read"`
	LastScan      time.Time `json:"last_scan"`
	LastError     string    `json:"last_error,omitempty"`
}

// shiftFileSig 是「文件是否变化」的轻量指纹：stat 可得，不需要读文件内容。
type shiftFileSig struct {
	exist   bool
	modTime int64
	size    int64
}

func statShiftFile(path string) shiftFileSig {
	st, err := os.Stat(path)
	if err != nil {
		return shiftFileSig{}
	}
	return shiftFileSig{exist: true, modTime: st.ModTime().UnixNano(), size: st.Size()}
}

type shiftBorrower struct {
	cfg  *Config
	pool *pool.Pool

	mu    sync.RWMutex
	stats shiftBorrowStats

	// cacheMu 保护 Shift 侧文件解析缓存。
	// manifestMu 保护借用槽位清单（shift_borrow_accounts.json）的读-改-写，
	// 避免「面板移除」与扫描器重建虚拟槽位交错导致被移除的号又复活。
	manifestMu sync.Mutex
	cacheMu    sync.Mutex
	accSig     shiftFileSig
	accRows    map[string]shiftAccountRow
	accOrder   []string // accounts.json 数组顺序（error.log 的 account=N 是 1-based 下标）
	accErr     error
	ownSig     shiftFileSig
	lnkSig     shiftFileSig
	owners     map[string]shiftOwnerRecord
	errSig     shiftFileSig
	gwSig      shiftFileSig
	audSig     shiftFileSig
	evidence   shiftAuthEvidence
}

// shiftAuthEvidence 是 Shift 自身记录里「当前访问令牌已被上游 401 鉴权拒绝」的证据。
// Shift UI 会据此标异常，但 accounts.json 的 needs_relogin 只在 refresh 失败时才写；
// 只借用不刷新时 AT 被 401 拒绝不会落进 needs_relogin，所以必须单独读这些日志。
type shiftAuthEvidence struct {
	errorLog401   map[int]int64    // error.log: account 序号(1-based) → 最近一次 401 时间(ms)
	gatewayReject map[string]int64 // gateway-rejections.json: accountId → ts(ms)
	auditRevoked  map[int]int64    // refresh-audit.jsonl: account 序号(1-based) → revoked ts(ms)
}

// shiftAccountRow accounts.json 中本策略真正关心的字段；其余字段一概忽略，
// 尤其 refresh_token 永远不读进内存（防止误用/误写）。
// ExpiresAt 是 Shift 侧的 access token 到期时刻（毫秒 epoch，见 accounts.json）；
// 兼容秒级 epoch 与字符串数字；0/缺失 = 未知（旧数据仍按可借处理，零回归）。
type shiftAccountRow struct {
	UID         string      `json:"uid"`
	ID          string      `json:"id"`       // Shift 账号库 id（与 uid 不同）
	Nickname    string      `json:"nickname"` // 展示名
	Variant     string      `json:"variant"`  // cn / global 等站点变体
	Domain      string      `json:"domain"`   // 用于 BackfillRealm 判定域
	AccessToken string      `json:"access_token"`
	ExpiresAt   json.Number `json:"expiresAt"`
	// NeedsRelogin 是 Shift 自己判定的「已吊销 / 需重新登录」，与归属记录互补。
	NeedsRelogin bool  `json:"needs_relogin"`
	RefreshedAt  int64 `json:"refreshedAt"` // 当前 AT 的签发/刷新时刻(ms)，用于过滤旧的 401 证据
	LastUsedAt   int64 `json:"lastUsedAt"`
	// profile_raw 只取昵称兜底与手机号展示；不读头像/微信 ID 等无关字段。
	ProfileRaw struct {
		Nickname string `json:"nickname"`
		Phone    string `json:"phoneNumber"`
	} `json:"profile_raw"`
}

// expiredAt 把 Shift 的到期时刻换算成本地时间；未知返回零值。
func (r shiftAccountRow) expiredAt() time.Time {
	if r.ExpiresAt == "" {
		return time.Time{}
	}
	n, err := strconv.ParseFloat(string(r.ExpiresAt), 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	ms := int64(n)
	if ms < 1_000_000_000_000 { // 秒级 epoch
		ms *= 1000
	}
	return time.UnixMilli(ms)
}

// tokenExpired 判定令牌是否已过期（含提前量）。未知到期时间不拦截。
func (r shiftAccountRow) tokenExpired(now time.Time) bool {
	t := r.expiredAt()
	return !t.IsZero() && !now.Add(expirySkew).Before(t)
}

func newShiftBorrower(cfg *Config, p *pool.Pool) *shiftBorrower {
	return &shiftBorrower{
		cfg:  cfg,
		pool: p,
		stats: shiftBorrowStats{
			Enabled: cfg != nil && cfg.Pool.ShiftBorrow.Enabled,
		},
	}
}

// Start 启动扫描循环。立即跑第一轮；关闭策略时什么都不做（零回归）。
func (b *shiftBorrower) Start(ctx context.Context) {
	if b == nil || b.cfg == nil || !b.cfg.Pool.ShiftBorrow.Enabled {
		return
	}
	interval := time.Duration(b.cfg.Pool.ShiftBorrow.ScanIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
	}
	log.Printf("Shift 凭据只读借用已启用：全量评估 %s / 变更探测 %s（只读，借用号零刷新请求）", interval, statInterval)
	b.scanOnce()
	go func() {
		fast := time.NewTicker(statInterval)
		full := time.NewTicker(interval)
		defer fast.Stop()
		defer full.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-fast.C:
				// 到期判定走内存缓存（零磁盘读）：令牌在两次全量评估之间过期时，
				// 也在 5 秒内停止借用，不必等下一轮全量评估。
				b.expireCached(time.Now())
				// 只 stat：无变化直接跳过，避免每 5 秒读一遍 KB 级 JSON。
				if b.filesChanged() {
					b.scanOnce()
				}
			case <-full.C:
				b.scanOnce()
			}
		}
	}()
}

// filesChanged 仅比较 stat 指纹，零文件内容读取。
func (b *shiftBorrower) filesChanged() bool {
	if b == nil || b.cfg == nil {
		return false
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if statShiftFile(b.accountsPath()) != b.accSig {
		return true
	}
	// 归属文件始终纳管：即使冻结开关关闭，也要及时发现 revoked 状态变化。
	if statShiftFile(b.ownerPath()) != b.ownSig || statShiftFile(b.linksPath()) != b.lnkSig {
		return true
	}
	// 鉴权失败证据同样 5 秒级探测：Shift 自己采到 401 后不必等 30 秒全量评估。
	return statShiftFile(b.errorLogPath()) != b.errSig ||
		statShiftFile(b.gatewayRejectionsPath()) != b.gwSig ||
		statShiftFile(b.refreshAuditPath()) != b.audSig
}

// Guard 挂在 Client.RefreshGuard 的最前面：借用号一律拒绝刷新。
// 借用态以 Auth 上的借用令牌为准，扫描器更新/清除即时生效。
func (b *shiftBorrower) Guard(uid string, _ string) error {
	if b == nil || b.cfg == nil || !b.cfg.Pool.ShiftBorrow.Enabled || b.pool == nil {
		return nil
	}
	if a := b.pool.AuthByUID(uid); a != nil {
		// 借用槽位没有本地 RT，任何刷新都无意义；即使此刻没借到 AT 也拒绝，
		// 避免把「空 token」送到上游 refresh 端点制造 401 噪音。
		if a.ShiftBorrowVirtual || a.BorrowedAccessTokenValue() != "" {
			return upstream.ErrRefreshBorrowed
		}
	}
	return nil
}

// IsBorrowed 报告该 uid 当前是否正在借用 Shift AT（面板/诊断用）。
func (b *shiftBorrower) IsBorrowed(uid string) bool {
	if b == nil || b.pool == nil {
		return false
	}
	a := b.pool.AuthByUID(uid)
	return a != nil && a.BorrowedAccessTokenValue() != ""
}

// Stats 返回只读快照（拷贝，避免竞态）。
func (b *shiftBorrower) Stats() map[string]any {
	if b == nil {
		return map[string]any{"enabled": false}
	}
	b.mu.RLock()
	s := b.stats
	b.mu.RUnlock()
	return map[string]any{
		"enabled":        s.Enabled,
		"accounts_found": s.AccountsFound,
		"virtual_slots":  s.VirtualSlots,
		"borrowed":       s.Borrowed,
		"frozen":         s.Frozen,
		"fallback":       s.Fallback,
		"expired":        s.Expired,
		"revoked":        s.Revoked,
		"files_read":     s.FilesRead,
		"last_scan":      s.LastScan,
		"last_error":     s.LastError,
	}
}

// shiftAccountView 是面板「添加账号 → Shift 扫描」标签的只读行数据。
// 刻意不含 access_token / refresh_token：面板只展示状态，不接触可刷新凭据。
type shiftAccountView struct {
	UID          string `json:"uid"`
	ID           string `json:"id"`
	Nickname     string `json:"nickname"`
	Phone        string `json:"phone,omitempty"`
	Variant      string `json:"variant"`
	Domain       string `json:"domain"`
	Owner        string `json:"owner,omitempty"`
	ShiftState   string `json:"shift_state"`
	TokenStatus  string `json:"token_status"`
	InPool       bool   `json:"in_pool"`
	Selected     bool   `json:"selected"`
	Virtual      bool   `json:"virtual"`
	Borrowed     bool   `json:"borrowed"`
	Credits      int64  `json:"credits,omitempty"`
	CreditsTotal int64  `json:"credits_total,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
	Paused       bool   `json:"paused,omitempty"`
}

// Accounts 返回 Shift 扫描到的账号清单（脱敏）+ 面板池状态。
// 积分直接取池内缓存，不额外打上游：未入池的号显示「—」，入池后下一次余额刷新自然有值。
func (b *shiftBorrower) Accounts() []map[string]any {
	if b == nil || b.pool == nil {
		return []map[string]any{}
	}
	rows, err, _ := b.readAccounts()
	if err != nil {
		log.Printf("Shift 借用：扫描账号清单失败：%v", err)
	}
	owners := map[string]shiftOwnerRecord{}
	if b.cfg != nil {
		owners, _ = b.readOwners()
	}
	officialUID := activeOfficialUID(owners, rows)
	ev, _, _ := b.readAuthEvidence()
	failedAt := shiftAuthFailedTimes(ev, b.accountOrder(), rows)
	want := b.loadManifest()
	now := time.Now()
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		nickname := shiftRowNickname(row)
		status, inPool := b.pool.Status(row.UID)
		rec := owners[row.UID]
		revoked := row.NeedsRelogin || rec.isRevoked() || shiftEvidenceInvalid(failedAt[row.UID], row)
		tokenStatus := "ready"
		if revoked {
			tokenStatus = "revoked"
		} else if strings.TrimSpace(row.AccessToken) == "" {
			tokenStatus = "missing"
		} else if row.tokenExpired(now) {
			tokenStatus = "expired"
		}
		shiftState := pool.ShiftStateNormal
		if revoked {
			shiftState = pool.ShiftStateRevoked
		} else if row.UID == officialUID {
			shiftState = pool.ShiftStateOfficial
		}
		v := shiftAccountView{
			UID:          row.UID,
			ID:           row.ID,
			Nickname:     nickname,
			Phone:        row.ProfileRaw.Phone,
			Variant:      row.Variant,
			Domain:       row.Domain,
			Owner:        rec.Owner,
			ShiftState:   shiftState,
			TokenStatus:  tokenStatus,
			InPool:       inPool,
			Selected:     want[row.UID],
			Virtual:      inPool && status.ShiftBorrowVirtual,
			Borrowed:     b.IsBorrowed(row.UID),
			Credits:      status.Credits,
			CreditsTotal: status.CreditsTotal,
			Disabled:     status.Disabled,
			Paused:       status.Paused,
		}
		if nickname == "" {
			v.Nickname = row.UID
		}
		// 未入池的账号没有面板余额快照：返回 null，前端显示「—」而不是误导性的 0。
		var credits, creditsTotal any
		if inPool {
			credits, creditsTotal = v.Credits, v.CreditsTotal
		}
		out = append(out, map[string]any{
			"uid": v.UID, "id": v.ID, "nickname": v.Nickname, "phone": v.Phone,
			"variant": v.Variant, "domain": v.Domain, "owner": v.Owner,
			"shift_state": v.ShiftState, "token_status": v.TokenStatus,
			"in_pool": v.InPool, "selected": v.Selected,
			"virtual": v.Virtual, "borrowed": v.Borrowed,
			"credits": credits, "credits_total": creditsTotal,
			"disabled": v.Disabled, "paused": v.Paused,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["uid"]) < fmt.Sprint(out[j]["uid"])
	})
	return out
}

// AddVirtualAccounts 把勾选的 Shift uid 挂进面板池（「借用槽位」）。
// 只写一份 uid 清单，不复制 AT/RT、不写 auths/。入池后由扫描器只读借用 Shift AT。
func (b *shiftBorrower) AddVirtualAccounts(uids []string) map[string]any {
	if b == nil || b.cfg == nil || b.pool == nil {
		return map[string]any{"ok": false, "error": "借用模块未装配"}
	}
	if !b.cfg.Pool.ShiftBorrow.Enabled {
		return map[string]any{"ok": false, "error": "Shift 凭据只读借用已关闭，请先在账户池页开启并重启"}
	}
	rows, err, _ := b.readAccounts()
	if err != nil {
		return map[string]any{"ok": false, "error": "读取 Shift 账号库失败：" + err.Error()}
	}
	owners, _ := b.readOwners()
	ev, _, _ := b.readAuthEvidence()
	failedAt := shiftAuthFailedTimes(ev, b.accountOrder(), rows)
	// 清单以本次勾选为准：取消勾选 = 从池移除借用槽位（不动真实凭证账号）。
	want := map[string]bool{}
	added, already := 0, 0
	unknown := []string{}
	revokedUIDs := []string{}
	for _, raw := range uids {
		uid := strings.TrimSpace(raw)
		if uid == "" {
			continue
		}
		row, ok := rows[uid]
		if !ok {
			unknown = append(unknown, uid)
			continue
		}
		if row.NeedsRelogin || owners[uid].isRevoked() || shiftEvidenceInvalid(failedAt[uid], row) {
			revokedUIDs = append(revokedUIDs, uid)
			continue
		}
		want[uid] = true
		a := b.pool.AuthByUID(uid)
		if a == nil || (a.FilePath == "" && !a.ShiftBorrowVirtual && a.AccessTokenValue() == "" && a.RefreshTokenValue() == "") {
			na := &auth.Auth{
				UID:                uid,
				Nickname:           shiftRowNickname(row),
				Domain:             strings.TrimSpace(row.Domain),
				ShiftBorrowVirtual: true,
			}
			_, _ = na.BackfillRealm()
			b.pool.Add(na)
			added++
		} else {
			// 已有槽位（state 恢复/重启）也要刷新昵称与域，否则旧快照永远显示「未命名」。
			b.pool.RefreshVirtualIdentity(uid, shiftRowNickname(row), row.Domain)
			already++
		}
	}
	if len(unknown) > 0 || len(revokedUIDs) > 0 {
		// 全部无效才算失败；部分有效仍然写入有效部分，并明确告知跳过了谁。
		if added == 0 && already == 0 {
			if len(revokedUIDs) > 0 && len(unknown) == 0 {
				return map[string]any{"ok": false, "error": "这些账号在 Shift 中已吊销/需重新登录，请先重登：" + strings.Join(revokedUIDs, ", ")}
			}
			return map[string]any{"ok": false, "error": "Shift 账号库中找不到这些 uid：" + strings.Join(unknown, ", ")}
		}
	}
	b.manifestMu.Lock()
	err = b.saveManifest(want)
	b.manifestMu.Unlock()
	if err != nil {
		return map[string]any{"ok": false, "error": "保存借用槽位清单失败：" + err.Error()}
	}
	b.scanOnce() // 立即借用，用户点完就能在池里看到状态
	res := map[string]any{
		"ok": true, "added": added, "already": already, "unknown": unknown,
		"total": len(want),
	}
	if len(revokedUIDs) > 0 {
		res["revoked"] = revokedUIDs
	}
	return res
}

// RemoveVirtualAccount 把 uid 从借用槽位清单移除（面板「移除账号」调用）。
// 只改面板自己的 data/shift_borrow_accounts.json，绝不触碰 Shift 目录；
// 同时清掉内存借用态。清单改写与扫描器重建互斥，下一轮扫描不会再把该号加回池。
func (b *shiftBorrower) RemoveVirtualAccount(uid string) map[string]any {
	uid = strings.TrimSpace(uid)
	if b == nil || b.cfg == nil || uid == "" {
		return map[string]any{"ok": false, "removed": false}
	}
	b.manifestMu.Lock()
	defer b.manifestMu.Unlock()
	want := b.loadManifest()
	if !want[uid] {
		return map[string]any{"ok": true, "removed": false}
	}
	delete(want, uid)
	if err := b.saveManifest(want); err != nil {
		return map[string]any{"ok": false, "removed": false, "error": err.Error()}
	}
	if b.pool != nil {
		// 这里不走 clearBorrow：它打印的是「账号库无有效令牌」语义，移除场景会误导。
		if a := b.pool.AuthByUID(uid); a != nil {
			a.ClearBorrowedAccessToken()
		}
		b.pool.SetShiftBorrowed(uid, false)
		b.pool.SetShiftHeld(uid, false)
		b.pool.SetShiftState(uid, "")
	}
	log.Printf("Shift 借用 %s：已从借用槽位清单移除（仅写面板 data 清单，未触碰 Shift 目录）", uid)
	return map[string]any{"ok": true, "removed": true}
}

// manifestPath 借用槽位清单与 state.json 同目录，随数据目录一起持久化。
func (b *shiftBorrower) manifestPath() string {
	if b == nil || b.cfg == nil {
		return "shift_borrow_accounts.json"
	}
	return stateSibling(b.cfg.StateFile, "shift_borrow_accounts.json")
}

func (b *shiftBorrower) loadManifest() map[string]bool {
	out := map[string]bool{}
	raw, err := safefile.Read(b.manifestPath(), json.Valid)
	if err != nil {
		return out
	}
	var doc struct {
		UIDs []string `json:"uids"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}
	for _, uid := range doc.UIDs {
		if uid = strings.TrimSpace(uid); uid != "" {
			out[uid] = true
		}
	}
	return out
}

func (b *shiftBorrower) saveManifest(want map[string]bool) error {
	uids := make([]string, 0, len(want))
	for uid, on := range want {
		if on {
			uids = append(uids, uid)
		}
	}
	sort.Strings(uids)
	doc := struct {
		Version int      `json:"version"`
		UIDs    []string `json:"uids"`
	}{Version: 1, UIDs: uids}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	path := b.manifestPath()
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return safefile.WriteKeep(path, raw, 0o600)
}

// ensureVirtualAccounts 每轮扫描都按清单对齐借用槽位：
// 覆盖启动恢复（state.json 里只有占位 Auth）、热重载后重建、取消勾选后移除。
// 全程持 manifestMu：与面板「移除账号」的清单改写互斥，避免把刚移除的 uid
// 按旧清单又加回池里。
func (b *shiftBorrower) ensureVirtualAccounts(rows map[string]shiftAccountRow) {
	if b == nil || b.cfg == nil || b.pool == nil || !b.cfg.Pool.ShiftBorrow.Enabled {
		return
	}
	b.manifestMu.Lock()
	defer b.manifestMu.Unlock()
	want := b.loadManifest()
	for _, st := range b.pool.List() {
		a := b.pool.AuthByUID(st.UID)
		if a != nil && a.ShiftBorrowVirtual && !want[st.UID] {
			a.ClearBorrowedAccessToken()
			b.pool.Remove(st.UID)
		}
	}
	for uid := range want {
		row := rows[uid]
		a := b.pool.AuthByUID(uid)
		if a == nil || (a.FilePath == "" && !a.ShiftBorrowVirtual && a.AccessTokenValue() == "" && a.RefreshTokenValue() == "") {
			na := &auth.Auth{
				UID:                uid,
				Nickname:           shiftRowNickname(row),
				Domain:             strings.TrimSpace(row.Domain),
				ShiftBorrowVirtual: true,
			}
			_, _ = na.BackfillRealm()
			b.pool.Add(na)
			continue
		}
		// 槽位已存在（重启从 state 恢复的占位凭证，或 Shift 侧改名/换域）：
		// 昵称与域以账号库为准补齐；不改令牌、不写 auths。
		b.pool.RefreshVirtualIdentity(uid, shiftRowNickname(row), row.Domain)
	}
}

// shiftRowNickname 取 Shift 账号展示名：nickname 优先，缺失时回落 profile_raw.nickname。
// 面板账号列表、槽位注入、重启补齐共用同一口径，避免同一账号三处显示不同名。
func shiftRowNickname(row shiftAccountRow) string {
	if n := strings.TrimSpace(row.Nickname); n != "" {
		return n
	}
	return strings.TrimSpace(row.ProfileRaw.Nickname)
}

func (b *shiftBorrower) shiftDir() string {
	dir := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.ShiftDir)
	if dir != "" {
		return dir
	}
	return resolveShiftDir(b.cfg)
}

func (b *shiftBorrower) accountsPath() string {
	if p := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.AccountsFile); p != "" {
		return p
	}
	return filepath.Join(b.shiftDir(), "accounts.json")
}

func (b *shiftBorrower) ownerPath() string {
	if p := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.OwnerFile); p != "" {
		return p
	}
	return filepath.Join(b.shiftDir(), "credential-owner.json")
}

func (b *shiftBorrower) linksPath() string {
	if p := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.LinksFile); p != "" {
		return p
	}
	return filepath.Join(b.shiftDir(), "session_links.json")
}

// errorLogPath / gatewayRejectionsPath / refreshAuditPath 是 Shift 自己记录鉴权
// 失败的文件（只读）。Shift UI 据此标异常，面板借用判断必须同源才能及时一致。
func (b *shiftBorrower) errorLogPath() string {
	return filepath.Join(b.shiftDir(), "error.log")
}

func (b *shiftBorrower) gatewayRejectionsPath() string {
	return filepath.Join(b.shiftDir(), "gateway-rejections.json")
}

func (b *shiftBorrower) refreshAuditPath() string {
	return filepath.Join(b.shiftDir(), "refresh-audit.jsonl")
}

// expireCached 用上一轮解析结果判到期：纯内存、零磁盘读，让借用在 5 秒内
// 跟上令牌过期，不等全量评估周期。缓存为空（首轮未跑/读取失败）时不动。
func (b *shiftBorrower) expireCached(now time.Time) {
	if b == nil || b.pool == nil {
		return
	}
	b.cacheMu.Lock()
	rows := make(map[string]shiftAccountRow, len(b.accRows))
	for uid, row := range b.accRows {
		rows[uid] = row
	}
	b.cacheMu.Unlock()
	if len(rows) == 0 {
		return
	}
	for _, st := range b.pool.List() {
		row, ok := rows[st.UID]
		if ok && row.tokenExpired(now) && b.IsBorrowed(st.UID) {
			b.clearBorrowOnly(st.UID)
			b.mu.Lock()
			b.stats.Expired++
			b.mu.Unlock()
			log.Printf("Shift 借用 %s：访问令牌已到期，已回退面板自有凭据", st.UID)
		}
	}
}

// readAccounts 读账号库：stat 指纹未变时复用缓存（零磁盘读）。
func (b *shiftBorrower) readAccounts() (map[string]shiftAccountRow, error, bool) {
	path := b.accountsPath()
	sig := statShiftFile(path)
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if sig == b.accSig && b.accRows != nil {
		return b.accRows, b.accErr, false
	}
	rows, order, err := loadShiftAccountsOrdered(path)
	b.accRows, b.accOrder, b.accErr, b.accSig = rows, order, err, sig
	return rows, err, true
}

// accountOrder 返回 accounts.json 的 uid 顺序快照（并发安全，供 error.log 下标映射）。
func (b *shiftBorrower) accountOrder() []string {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	out := make([]string, len(b.accOrder))
	copy(out, b.accOrder)
	return out
}

// readAuthEvidence 读 Shift 侧鉴权失败证据：stat 指纹都没变时复用缓存（零读盘）。
// 返回值 reads 只计真实读盘的文件数，缺失的文件不读也不计。
func (b *shiftBorrower) readAuthEvidence() (shiftAuthEvidence, int, bool) {
	errPath, gwPath, audPath := b.errorLogPath(), b.gatewayRejectionsPath(), b.refreshAuditPath()
	esig, gsig, asig := statShiftFile(errPath), statShiftFile(gwPath), statShiftFile(audPath)
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if esig == b.errSig && gsig == b.gwSig && asig == b.audSig {
		return b.evidence, 0, false
	}
	ev := shiftAuthEvidence{}
	reads := 0
	if esig.exist {
		ev.errorLog401 = loadShiftErrorLog401(errPath)
		reads++
	}
	if gsig.exist {
		ev.gatewayReject = loadShiftGatewayRejections(gwPath)
		reads++
	}
	if asig.exist {
		ev.auditRevoked = loadShiftRefreshAuditRevoked(audPath)
		reads++
	}
	b.evidence = ev
	b.errSig, b.gwSig, b.audSig = esig, gsig, asig
	return ev, reads, true
}

// readOwners 读归属 + 映射：两份文件指纹都没变时复用缓存。
func (b *shiftBorrower) readOwners() (map[string]shiftOwnerRecord, bool) {
	ownerPath, linksPath := b.ownerPath(), b.linksPath()
	osig, lsig := statShiftFile(ownerPath), statShiftFile(linksPath)
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if osig == b.ownSig && lsig == b.lnkSig && b.owners != nil {
		return b.owners, false
	}
	b.owners = loadShiftOfficialOwners(ownerPath, linksPath)
	b.ownSig, b.lnkSig = osig, lsig
	return b.owners, true
}

// scanOnce 一轮全量评估：对齐借用/冻结/回退/过期/吊销。
// 任何文件缺失或格式异常都只记 LastError 并降级为该号回退自有凭据，不 panic、
// 不碰池内其他账号。
func (b *shiftBorrower) scanOnce() {
	accounts, err, readAcc := b.readAccounts()
	order := b.accountOrder()
	// 清单驱动的借用槽位先对齐：重启/热重载/取消勾选后都能自愈，不依赖 auth 文件。
	// 复用本轮已读到的 rows，避免额外一次读盘污染 files_read 指标。
	b.ensureVirtualAccounts(accounts)
	owners := map[string]shiftOwnerRecord{}
	readOwn := false
	if err == nil {
		// 归属文件始终读取：冻结开关关闭时也要识别 revoked 并阻止借用坏令牌。
		owners, readOwn = b.readOwners()
	}
	ev, readEv, _ := b.readAuthEvidence()
	failedAt := shiftAuthFailedTimes(ev, order, accounts)
	// 官方客户端同一时刻只应有一个账号在用：按归属记录里的最新 switch 判定唯一
	// 活跃号；handoff_snapshot 是切号时留下的快照，绝不算官方占用。
	officialUID := activeOfficialUID(owners, accounts)

	now := time.Now()
	s := shiftBorrowStats{
		Enabled:       true,
		AccountsFound: len(accounts),
		LastScan:      now,
		FilesRead:     boolInt(readAcc) + boolInt(readOwn)*2 + readEv,
	}
	if err != nil {
		s.LastError = err.Error()
	}

	for _, st := range b.pool.List() {
		if a := b.pool.AuthByUID(st.UID); a != nil && a.ShiftBorrowVirtual {
			s.VirtualSlots++
		}
		// 官方持有冻结与 AT 有效性解耦：迁移期该号不自动续期，AT 迟早过期，
		// 但归属仍是官方客户端。必须在这个循环最前面置位，任何后续 continue
		// （令牌缺失/过期/吊销）都不能把冻结撤掉——参与一次调用就可能吊销
		// 整条 token family 和全部 cookie。
		officialFreeze := b.cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner && officialUID != "" && st.UID == officialUID
		if b.pool.SetShiftHeld(st.UID, officialFreeze) {
			if officialFreeze {
				log.Printf("Shift 借用 %s：官方客户端持有（迁移期不自动续期），已冻结全部上游操作", st.UID)
			} else {
				log.Printf("Shift 借用 %s：官方占用解除，已解冻", st.UID)
			}
		}
		if officialFreeze {
			b.pool.SetShiftState(st.UID, pool.ShiftStateOfficial)
			s.Frozen++
		} else if b.pool.ShiftStateOf(st.UID) == pool.ShiftStateOfficial {
			b.pool.SetShiftState(st.UID, "")
		}
		row, ok := accounts[st.UID]
		if !ok || strings.TrimSpace(row.AccessToken) == "" {
			b.clearBorrowOnly(st.UID)
			s.Fallback++
			continue
		}
		rec := owners[st.UID]
		// Shift 已吊销 / 需重新登录 / Shift 日志已有当前 AT 的 401 鉴权拒绝：
		// 不注入已失效的 AT，不参与选号与全部上游任务；面板标「已吊销 · 需重新登录」，
		// 等 Shift 重新登录（refreshedAt 更新）后下一轮自动恢复。
		if row.NeedsRelogin || rec.isRevoked() || shiftEvidenceInvalid(failedAt[st.UID], row) {
			b.clearBorrowOnly(st.UID)
			// 凭据已吊销比「官方占用」更精确：冻结位保留，展示态用 revoked。
			b.pool.SetShiftState(st.UID, pool.ShiftStateRevoked)
			s.Revoked++
			continue
		}
		// 上次网关 401 判失效的 AT 未换新：继续冻结等待 Shift 重登/续期，防同 AT 反复 401。
		if failedAT := b.pool.ShiftFailedAT(st.UID); failedAT != "" {
			if failedAT == row.AccessToken {
				b.clearBorrowOnly(st.UID)
				b.pool.SetShiftState(st.UID, pool.ShiftStateRevoked)
				s.Revoked++
				continue
			}
			b.pool.ClearShiftFailedAT(st.UID) // Shift 已换新 AT：解除隔离，走正常借用
		}
		// 令牌已过期：绝不注入。回退面板自有凭据，等 Shift 续期后下一轮跟上。
		if row.tokenExpired(now) {
			b.clearBorrowOnly(st.UID)
			if !officialFreeze {
				b.pool.SetShiftState(st.UID, pool.ShiftStateRevoked) // 失效 AT 不参与，冻结等待重登/续期
			}
			s.Expired++
			continue
		}
		a := b.pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		if a.SetBorrowedAccessToken(row.AccessToken) {
			log.Printf("Shift 借用 %s：已跟上新的访问令牌（只读，零刷新）", st.UID)
		}
		// 借用态随 AT 同步透出到 Status，面板账号行实时可见。
		b.pool.SetShiftBorrowed(st.UID, true)
		if !officialFreeze {
			b.pool.SetShiftState(st.UID, pool.ShiftStateNormal)
		}
		s.Borrowed++
	}

	b.mu.Lock()
	b.stats = s
	b.mu.Unlock()
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// clearBorrow 清除借用态 + 冻结态，仅用于账号真正移除/解绑。
func (b *shiftBorrower) clearBorrow(uid string) {
	b.clearBorrowOnly(uid)
	b.pool.SetShiftHeld(uid, false)
	b.pool.SetShiftState(uid, "")
}

// clearBorrowOnly 只清借用态，绝不碰冻结态。
//
// 迁移期官方持有号的 AT 不会自动续期：AT 过期/缺失时不能因为「借不到令牌」
// 就解冻——该号仍归官方客户端，参与调用一次就可能撞 family revoke 并吊销
// 整条凭据。冻结由 scanOnce 按 Shift 归属独立同步，与 AT 有效性解耦。
func (b *shiftBorrower) clearBorrowOnly(uid string) {
	a := b.pool.AuthByUID(uid)
	if a != nil && a.BorrowedAccessTokenValue() != "" {
		a.ClearBorrowedAccessToken()
		log.Printf("Shift 借用 %s：账号库无有效令牌（缺失/过期/吊销），已回退面板自有凭据", uid)
	}
	b.pool.SetShiftBorrowed(uid, false)
}

// loadShiftAccounts 只读 accounts.json；兼容顶层数组与 {"accounts":[...]} / {"items":[...]}。
// 重复的 uid 取第一条非空令牌（与 Shift 自己的账号库顺序一致）。
func loadShiftAccounts(path string) (map[string]shiftAccountRow, error) {
	rows, _, err := loadShiftAccountsOrdered(path)
	return rows, err
}

// loadShiftAccountsOrdered 同 loadShiftAccounts，并保留账号在数组中的原始顺序：
// order[i] 是第 i+1 个账号的 uid（空位保留 ""），对应 Shift 日志里 1-based 的
// account=N 序号。error.log / refresh-audit 用该序号定位账号。
func loadShiftAccountsOrdered(path string) (map[string]shiftAccountRow, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]shiftAccountRow{}, nil, nil // 没装 Shift / 未配置：正常回退
		}
		return nil, nil, err
	}
	var rows []shiftAccountRow
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, nil, err
		}
	} else {
		var doc struct {
			Accounts []shiftAccountRow `json:"accounts"`
			Items    []shiftAccountRow `json:"items"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, nil, err
		}
		rows = append(doc.Accounts, doc.Items...)
	}
	out := make(map[string]shiftAccountRow, len(rows))
	order := make([]string, len(rows))
	for i, row := range rows {
		uid := strings.TrimSpace(row.UID)
		if uid == "" {
			continue
		}
		if _, exists := out[uid]; !exists {
			order[i] = uid
			if strings.TrimSpace(row.AccessToken) != "" {
				out[uid] = row
			}
		}
	}
	return out, order, nil
}

// shiftEvidenceInvalid 判定 Shift 日志里的 401/吊销证据是否针对当前 AT：
// 证据时间必须晚于账号最近一次续期 refreshedAt（重登/刷新后旧证据自动失效）。
func shiftEvidenceInvalid(failedAt int64, row shiftAccountRow) bool {
	return failedAt > 0 && failedAt > row.RefreshedAt
}

// shiftAuthFailedTimes 把证据映射成 uid → 最近一次当前 AT 失效时间(ms)。
func shiftAuthFailedTimes(ev shiftAuthEvidence, order []string, rows map[string]shiftAccountRow) map[string]int64 {
	out := map[string]int64{}
	for i, uid := range order {
		if uid == "" {
			continue
		}
		var ts int64
		if t := ev.errorLog401[i+1]; t > ts {
			ts = t
		}
		if t := ev.auditRevoked[i+1]; t > ts {
			ts = t
		}
		if id := strings.TrimSpace(rows[uid].ID); id != "" {
			if t := ev.gatewayReject[id]; t > ts {
				ts = t
			}
		}
		if ts > 0 {
			out[uid] = ts
		}
	}
	return out
}

// loadShiftErrorLog401 解析 Shift error.log（JSONL）：取 detail 里
// "account=N ... http_status=401/response_code=401" 的最近一次时间（ms）。
// 文件缺失/损坏行一律忽略：只作为额外证据，不影响既有判定。
func loadShiftErrorLog401(path string) map[int]int64 {
	out := map[int]int64{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || !bytes.Contains(line, []byte("401")) {
			continue
		}
		var rec struct {
			Ts     int64  `json:"ts"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Ts <= 0 {
			continue
		}
		idx, is401 := 0, false
		for _, fld := range strings.Fields(rec.Detail) {
			if v, ok := strings.CutPrefix(fld, "account="); ok {
				if n, err := strconv.Atoi(v); err == nil {
					idx = n
				}
			}
			if fld == "http_status=401" || fld == "response_code=401" {
				is401 = true
			}
		}
		if idx > 0 && is401 && rec.Ts > out[idx] {
			out[idx] = rec.Ts
		}
	}
	return out
}

// loadShiftGatewayRejections 解析 gateway-rejections.json：accountId → 最近被网关
// 拒绝的时间(ms)。键是 Shift 的 accountId（accounts.json 的 id 字段）。
func loadShiftGatewayRejections(path string) map[string]int64 {
	out := map[string]int64{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var m map[string]int64
	if json.Unmarshal(raw, &m) != nil {
		return out
	}
	for id, ts := range m {
		if id = strings.TrimSpace(id); id != "" && ts > 0 {
			out[id] = ts
		}
	}
	return out
}

// loadShiftRefreshAuditRevoked 解析 refresh-audit.jsonl：outcome=revoked 的
// account 序号 → 最近一次吊销时间(ms)。
func loadShiftRefreshAuditRevoked(path string) map[int]int64 {
	out := map[int]int64{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || !bytes.Contains(line, []byte("revoked")) {
			continue
		}
		var rec struct {
			Ts      int64  `json:"ts"`
			Account int    `json:"account"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Ts <= 0 || rec.Account <= 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(rec.Outcome), "revoked") && rec.Ts > out[rec.Account] {
			out[rec.Account] = rec.Ts
		}
	}
	return out
}

// shiftOwnerRecord 是 Shift credential-owner.json 中一条归属记录（只读元数据）。
// reason/updatedBy/updatedAt 决定官方客户端当前真正在用哪个号；handoff_snapshot
// 只是切号交接时留下的快照，不能当作活跃官方占用。
type shiftOwnerRecord struct {
	Owner     string `json:"owner"`
	Reason    string `json:"reason"`
	UpdatedBy string `json:"updatedBy"`
	UpdatedAt int64  `json:"updatedAt"`
}

func (r shiftOwnerRecord) ownerLower() string {
	return strings.ToLower(strings.TrimSpace(r.Owner))
}

func (r shiftOwnerRecord) isRevoked() bool {
	return r.ownerLower() == "revoked"
}

func (r shiftOwnerRecord) isHandoffSnapshot() bool {
	reason := strings.ToLower(strings.TrimSpace(r.Reason))
	by := strings.ToLower(strings.TrimSpace(r.UpdatedBy))
	return reason == "handoff_snapshot" || by == "switch_handoff" || strings.Contains(reason, "snapshot")
}

func (r shiftOwnerRecord) isOfficialCandidate() bool {
	return r.ownerLower() == "official_client" && !r.isHandoffSnapshot()
}

// activeOfficialUID 在归属记录中选出当前唯一在官方客户端登录的账号。
// 规则：只认 official_client 且不是 handoff_snapshot；多个候选时取 updatedAt
// 最新者（官方客户端切号后旧号的残留记录不应继续冻结），并列时依次比较
// lastUsedAt 较大者、uid 字典序，保证确定性。
func activeOfficialUID(owners map[string]shiftOwnerRecord, rows map[string]shiftAccountRow) string {
	best := ""
	var bestAt, bestLast int64
	for uid, rec := range owners {
		if !rec.isOfficialCandidate() {
			continue
		}
		// 归属记录是冻结的权威源：即使账号行缺失/AT 过期/迁移期不续期，
		// 只要 Shift 记录该号归官方客户端，就必须冻结。账号行只用于并列排序。
		row := rows[uid]
		if best == "" || rec.UpdatedAt > bestAt ||
			(rec.UpdatedAt == bestAt && (row.LastUsedAt > bestLast ||
				(row.LastUsedAt == bestLast && uid < best))) {
			best, bestAt, bestLast = uid, rec.UpdatedAt, row.LastUsedAt
		}
	}
	return best
}

// loadShiftOfficialOwners 返回 uid → 归属记录。Shift 的 credential-owner.json 以
// accountId 为键，accountId→uid 映射来自 session_links.json；两份文件都只读。
func loadShiftOfficialOwners(ownerPath, linksPath string) map[string]shiftOwnerRecord {
	out := map[string]shiftOwnerRecord{}
	ownerRaw, err := os.ReadFile(ownerPath)
	if err != nil {
		return out
	}
	var doc struct {
		Accounts map[string]shiftOwnerRecord `json:"accounts"`
	}
	if err := json.Unmarshal(ownerRaw, &doc); err != nil {
		return out
	}
	aid2uid := map[string]string{}
	if linksRaw, err := os.ReadFile(linksPath); err == nil {
		var links struct {
			Groups []struct {
				Members []struct {
					AccountID string `json:"accountId"`
					UID       string `json:"uid"`
				} `json:"members"`
			} `json:"groups"`
		}
		if err := json.Unmarshal(linksRaw, &links); err == nil {
			for _, g := range links.Groups {
				for _, m := range g.Members {
					if m.AccountID != "" && m.UID != "" {
						aid2uid[m.AccountID] = m.UID
					}
				}
			}
		}
	}
	for aid, entry := range doc.Accounts {
		uid := aid2uid[aid]
		if uid == "" {
			uid = aid // 兼容以 uid 直接作键的部署
		}
		out[uid] = entry
	}
	return out
}

// borrowedUIDs 返回当前借用中的 uid（排序稳定，供自检与面板展示）。
func (b *shiftBorrower) borrowedUIDs() []string {
	if b == nil || b.pool == nil {
		return nil
	}
	out := []string{}
	for _, st := range b.pool.List() {
		if b.IsBorrowed(st.UID) {
			out = append(out, st.UID)
		}
	}
	sort.Strings(out)
	return out
}
